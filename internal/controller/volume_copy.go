package controller

import (
	"context"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
	"github.com/klados-io/klados/internal/poddefaults"
)

// volumeCopyAnnotation is set on a claim when it is created, so a claim that already holds files of a
// preview is never copied over.
const (
	volumeCopyAnnotation = "klados.io/volume-copy"
	volumeCopyPending    = "pending"
	volumeCopyDone       = "done"
)

// copyPreviewVolumes fills the new claims that set pvc.data to copy with the files of the baseline's
// volume. It returns a message while a copy is still running.
func copyPreviewVolumes(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	defaults *poddefaults.Config,
	preview *previewv1alpha1.PreviewEnvironment,
	services []previewv1alpha1.ServiceOverride,
	baselines map[string]*baselineWorkload,
) (string, error) {
	sources := map[string]string{}
	var running []string
	for _, svc := range services {
		for _, ov := range mergeVolumeOverrides(preview.Spec.VolumeOverrides, svc.VolumeOverrides) {
			if ov.Mode != previewv1alpha1.VolumeOverrideEphemeralPVC || ov.PVC == nil || ov.PVC.Data != previewv1alpha1.VolumeDataCopy {
				continue
			}
			template := &baselines[svc.TargetService].Template.Spec
			source := claimOfVolume(template, ov.Name)
			if source == "" {
				return "", fmt.Errorf("volume %q of service %q cannot start with a copy: the baseline mounts no PersistentVolumeClaim under that name", ov.Name, svc.TargetService)
			}
			name := ephemeralPVCName(preview.Name, svc.TargetService, ov)
			if other, seen := sources[name]; seen {
				if other != source {
					return "", fmt.Errorf("shared volume %s cannot start with a copy of both %s and %s", name, other, source)
				}
				continue
			}
			sources[name] = source

			claim := &corev1.PersistentVolumeClaim{}
			if err := c.Get(ctx, types.NamespacedName{Namespace: preview.Spec.BaseNamespace, Name: name}, claim); apierrors.IsNotFound(err) {
				running = append(running, source) // created a moment ago
				continue
			} else if err != nil {
				return "", err
			}
			if claim.Annotations[volumeCopyAnnotation] != volumeCopyPending {
				continue
			}
			done, err := copyVolume(ctx, c, scheme, defaults, preview, template, ov.Name, source, claim)
			if err != nil {
				return "", err
			}
			if !done {
				running = append(running, source)
			}
		}
	}
	if len(running) > 0 {
		return "Copying the files of " + strings.Join(running, ", "), nil
	}
	return "", nil
}

func copyVolume(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	defaults *poddefaults.Config,
	preview *previewv1alpha1.PreviewEnvironment,
	template *corev1.PodSpec,
	volume, source string,
	claim *corev1.PersistentVolumeClaim,
) (bool, error) {
	// The UID keeps the Job of an earlier preview with the same name from counting for this claim.
	name := safeResourceName("prev-copy", claim.Name, string(claim.UID))
	job := &batchv1.Job{}
	err := c.Get(ctx, types.NamespacedName{Namespace: claim.Namespace, Name: name}, job)
	switch {
	case apierrors.IsNotFound(err):
		job = buildVolumeCopyJob(name, preview, template, volume, source, claim.Name, defaults)
		job.Namespace = claim.Namespace
		setOwnerRefIfSameNamespace(preview, job, scheme)
		if err := c.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
			return false, fmt.Errorf("create the Job that copies volume %s: %w", source, err)
		}
		return false, nil
	case err != nil:
		return false, err
	case job.Status.Succeeded > 0:
		claim.Annotations[volumeCopyAnnotation] = volumeCopyDone
		return true, c.Update(ctx, claim)
	case isHookJobFailed(job):
		return false, fmt.Errorf("could not copy the files of volume %s: Job %s failed", source, name)
	}
	return false, nil
}

func buildVolumeCopyJob(name string, preview *previewv1alpha1.PreviewEnvironment, template *corev1.PodSpec, volume, source, target string, defaults *poddefaults.Config) *batchv1.Job {
	backoff, deadline, ttl := int32(2), int64(3600), int32(300)
	labels := previewEnvLabels(preview.Name)
	labels["klados.io/component"] = "volume-copy"

	// The copy runs in the image of the baseline, because that image may be what sets the user. The files
	// then belong to the user who writes them in the preview. An init container brings the program.
	mounting := containerOfVolume(template, volume)
	noToken := false
	pod := corev1.PodSpec{
		RestartPolicy:                corev1.RestartPolicyNever,
		ServiceAccountName:           template.ServiceAccountName,
		AutomountServiceAccountToken: &noToken,
		ImagePullSecrets:             template.ImagePullSecrets,
		SecurityContext:              template.SecurityContext.DeepCopy(),
		InitContainers: []corev1.Container{{
			Name:         "install",
			Image:        defaults.EffectiveTunnelImage(DefaultTunnelImage),
			Command:      []string{"/klados-tunnel", "install", "/klados"},
			VolumeMounts: []corev1.VolumeMount{{Name: "klados", MountPath: "/klados"}},
		}},
		Containers: []corev1.Container{{
			Name:                     "copy",
			Image:                    mounting.Image,
			ImagePullPolicy:          mounting.ImagePullPolicy,
			Command:                  []string{"/klados/klados-tunnel", "copy", "/from", "/to"},
			SecurityContext:          mounting.SecurityContext,
			TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
			VolumeMounts: []corev1.VolumeMount{
				{Name: "klados", MountPath: "/klados", ReadOnly: true},
				{Name: "from", MountPath: "/from", ReadOnly: true},
				{Name: "to", MountPath: "/to"},
			},
		}},
		Volumes: []corev1.Volume{
			claimVolume("from", source), claimVolume("to", target),
			{Name: "klados", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		},
	}
	defaults.Apply(&pod)
	poddefaults.ApplyHelperSecurityDefaults(&pod)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: &ttl,
			Template:                corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: pod},
		},
	}
}

func claimVolume(name, claim string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{
		PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
	}}
}

func claimOfVolume(pod *corev1.PodSpec, volume string) string {
	for _, v := range pod.Volumes {
		if v.Name == volume && v.PersistentVolumeClaim != nil {
			return v.PersistentVolumeClaim.ClaimName
		}
	}
	return ""
}

// containerOfVolume returns the image and the user of the first container that mounts a volume.
func containerOfVolume(pod *corev1.PodSpec, volume string) corev1.Container {
	containers := append(append([]corev1.Container{}, pod.Containers...), pod.InitContainers...)
	for _, container := range containers {
		for _, m := range container.VolumeMounts {
			if m.Name != volume {
				continue
			}
			found := corev1.Container{Image: container.Image, ImagePullPolicy: container.ImagePullPolicy}
			if sc := container.SecurityContext; sc != nil {
				found.SecurityContext = &corev1.SecurityContext{RunAsUser: sc.RunAsUser, RunAsGroup: sc.RunAsGroup, RunAsNonRoot: sc.RunAsNonRoot}
			}
			return found
		}
	}
	return corev1.Container{Image: containers[0].Image}
}
