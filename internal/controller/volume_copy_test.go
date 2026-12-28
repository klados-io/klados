package controller

import (
	"context"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
	"github.com/klados-io/klados/internal/poddefaults"
)

func copyOverride(volume, shared string) previewv1alpha1.ServiceOverride {
	return previewv1alpha1.ServiceOverride{TargetService: volume + "-svc", VolumeOverrides: []previewv1alpha1.VolumeOverride{{
		Name: volume, Mode: previewv1alpha1.VolumeOverrideEphemeralPVC,
		PVC: &previewv1alpha1.PVCVolumeOverride{SharedName: shared, Data: previewv1alpha1.VolumeDataCopy},
	}}}
}

func baselineWithClaim(volume, claim string) *baselineWorkload {
	uid, group := int64(1000), int64(2000)
	return &baselineWorkload{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		SecurityContext: &corev1.PodSecurityContext{FSGroup: &group},
		Containers: []corev1.Container{
			{Name: "sidecar"},
			{
				Name: "app", Image: "app:1", SecurityContext: &corev1.SecurityContext{RunAsUser: &uid},
				VolumeMounts: []corev1.VolumeMount{{Name: volume, MountPath: "/data"}},
			},
		},
		Volumes: []corev1.Volume{claimVolume(volume, claim)},
	}}}
}

func TestCopyPreviewVolumes(t *testing.T) {
	ctx := context.Background()
	scheme := buildTestScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&batchv1.Job{}).Build()
	preview := round3Preview()
	services := []previewv1alpha1.ServiceOverride{copyOverride("files", "")}
	baselines := map[string]*baselineWorkload{"files-svc": baselineWithClaim("files", "main-files")}
	run := func() string {
		t.Helper()
		if _, err := preCreatePreviewPVCs(ctx, c, scheme, preview, services); err != nil {
			t.Fatal(err)
		}
		msg, err := copyPreviewVolumes(ctx, c, scheme, nil, preview, services, baselines)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	jobs := func() []batchv1.Job {
		t.Helper()
		list := &batchv1.JobList{}
		if err := c.List(ctx, list, client.InNamespace(preview.Spec.BaseNamespace)); err != nil {
			t.Fatal(err)
		}
		return list.Items
	}

	if msg := run(); !strings.Contains(msg, "main-files") {
		t.Fatalf("the preview must wait for the copy, got %q", msg)
	}
	list := jobs()
	if len(list) != 1 {
		t.Fatalf("expected one Job, got %d", len(list))
	}
	pod := list[0].Spec.Template.Spec
	target := ephemeralPVCName(preview.Name, "files-svc", services[0].VolumeOverrides[0])
	if from, to := pod.Volumes[0].PersistentVolumeClaim.ClaimName, pod.Volumes[1].PersistentVolumeClaim.ClaimName; from != "main-files" || to != target {
		t.Fatalf("copies %q to %q", from, to)
	}
	if !pod.Containers[0].VolumeMounts[1].ReadOnly || pod.Containers[0].VolumeMounts[2].ReadOnly {
		t.Fatalf("the baseline must be mounted read-only: %+v", pod.Containers[0].VolumeMounts)
	}
	if pod.Containers[0].Image != "app:1" || *pod.Containers[0].SecurityContext.RunAsUser != 1000 || *pod.SecurityContext.FSGroup != 2000 {
		t.Fatal("the copy must run with the image and user of the baseline container that mounts the volume")
	}

	list[0].Status.Failed = 3
	if err := c.Status().Update(ctx, &list[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := copyPreviewVolumes(ctx, c, scheme, nil, preview, services, baselines); err == nil || !strings.Contains(err.Error(), "main-files") {
		t.Fatalf("a failed copy must fail the preview, got %v", err)
	}

	list[0].Status.Failed, list[0].Status.Succeeded = 0, 1
	if err := c.Status().Update(ctx, &list[0]); err != nil {
		t.Fatal(err)
	}
	if msg := run(); msg != "" {
		t.Fatalf("the copy is done, got %q", msg)
	}
	// The Job expires, and the files of the preview must survive the next reconcile.
	if err := c.Delete(ctx, &list[0]); err != nil {
		t.Fatal(err)
	}
	if msg := run(); msg != "" || len(jobs()) != 0 {
		t.Fatalf("a filled volume must not be copied over again: %q, %d Jobs", msg, len(jobs()))
	}
}

// Asking for a copy later must not overwrite what the preview has written since.
func TestCopyPreviewVolumesLeavesExistingClaims(t *testing.T) {
	ctx := context.Background()
	scheme := buildTestScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	preview := round3Preview()
	services := []previewv1alpha1.ServiceOverride{copyOverride("files", "")}
	services[0].VolumeOverrides[0].PVC.Data = previewv1alpha1.VolumeDataEmpty
	if _, err := preCreatePreviewPVCs(ctx, c, scheme, preview, services); err != nil {
		t.Fatal(err)
	}
	services[0].VolumeOverrides[0].PVC.Data = previewv1alpha1.VolumeDataCopy
	msg, err := copyPreviewVolumes(ctx, c, scheme, nil, preview, services, map[string]*baselineWorkload{"files-svc": baselineWithClaim("files", "main-files")})
	if err != nil || msg != "" {
		t.Fatalf("got %q, %v", msg, err)
	}
	claim := &corev1.PersistentVolumeClaim{}
	name := ephemeralPVCName(preview.Name, "files-svc", services[0].VolumeOverrides[0])
	if err := c.Get(ctx, types.NamespacedName{Namespace: preview.Spec.BaseNamespace, Name: name}, claim); err != nil || claim.Annotations[volumeCopyAnnotation] != "" {
		t.Fatalf("the claim must stay as it was: %v, %v", claim.Annotations, err)
	}
}

func TestCopyPreviewVolumesErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		services  []previewv1alpha1.ServiceOverride
		baselines map[string]*baselineWorkload
		want      string
	}{
		"not a claim": {
			[]previewv1alpha1.ServiceOverride{copyOverride("files", "")},
			map[string]*baselineWorkload{"files-svc": baselineWithClaim("other", "x")},
			"mounts no PersistentVolumeClaim",
		},
		"two sources for one claim": {
			[]previewv1alpha1.ServiceOverride{copyOverride("a", "shared"), copyOverride("b", "shared")},
			map[string]*baselineWorkload{"a-svc": baselineWithClaim("a", "one"), "b-svc": baselineWithClaim("b", "two")},
			"copy of both one and two",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			scheme := buildTestScheme(t)
			c := fake.NewClientBuilder().WithScheme(scheme).Build()
			preview := round3Preview()
			if _, err := preCreatePreviewPVCs(ctx, c, scheme, preview, tc.services); err != nil {
				t.Fatal(err)
			}
			_, err := copyPreviewVolumes(ctx, c, scheme, nil, preview, tc.services, tc.baselines)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			jobs := &batchv1.JobList{}
			if err := c.List(ctx, jobs, client.InNamespace(preview.Spec.BaseNamespace)); err != nil {
				t.Fatal(err)
			}
			if len(jobs.Items) != 0 {
				t.Fatalf("expected no copy Jobs when validation fails, got %d", len(jobs.Items))
			}
		})
	}

	mixed := []previewv1alpha1.ServiceOverride{copyOverride("a", "shared"), copyOverride("b", "shared")}
	mixed[1].VolumeOverrides[0].PVC.Data = ""
	if err := validateSharedEphemeralPVCs(round3Preview(), mixed); err == nil || !strings.Contains(err.Error(), "same pvc.data") {
		t.Fatalf("services that share a claim must agree on its data, got %v", err)
	}
}

func TestCopyJobPrefersWritableContainerAndClonesPullSecrets(t *testing.T) {
	sidecarUID, appUID := int64(101), int64(1000)
	pullSecrets := make([]corev1.LocalObjectReference, 1, 4)
	pullSecrets[0] = corev1.LocalObjectReference{Name: "app-pull"}
	template := &corev1.PodSpec{
		ImagePullSecrets: pullSecrets,
		Containers: []corev1.Container{
			{
				Name: "nginx", Image: "nginx:1", SecurityContext: &corev1.SecurityContext{RunAsUser: &sidecarUID},
				VolumeMounts: []corev1.VolumeMount{{Name: "uploads", MountPath: "/var/www", ReadOnly: true}},
			},
			{
				Name: "app", Image: "app:1", ImagePullPolicy: corev1.PullAlways,
				SecurityContext: &corev1.SecurityContext{RunAsUser: &appUID},
				VolumeMounts:    []corev1.VolumeMount{{Name: "uploads", MountPath: "/data"}},
			},
		},
		Volumes: []corev1.Volume{claimVolume("uploads", "main-uploads")},
	}
	defaults := &poddefaults.Config{
		ImagePullSecrets: []corev1.LocalObjectReference{{Name: "helper-pull"}},
	}

	job := buildVolumeCopyJob("copy-job", round3Preview(), template, "uploads", "main-uploads", "prev-uploads", defaults)
	copyCtr := job.Spec.Template.Spec.Containers[0]
	if copyCtr.Image != "app:1" || copyCtr.ImagePullPolicy != corev1.PullAlways || *copyCtr.SecurityContext.RunAsUser != appUID {
		t.Fatalf("expected writable app container, got image=%q pullPolicy=%q uid=%v", copyCtr.Image, copyCtr.ImagePullPolicy, copyCtr.SecurityContext.RunAsUser)
	}
	if len(job.Spec.Template.Spec.ImagePullSecrets) != 2 {
		t.Fatalf("expected both app and helper pull secrets, got %+v", job.Spec.Template.Spec.ImagePullSecrets)
	}
	if len(template.ImagePullSecrets) != 1 || pullSecrets[:2][1].Name != "" {
		t.Fatalf("baseline ImagePullSecrets backing array was mutated: %+v", pullSecrets[:2])
	}
}
