package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const (
	// LabelPrepare marks a prepare Job with its class. No preview owns the Job, so it outlives them all.
	LabelPrepare = "klados.io/prepare"
	// prepareRetryDelay is how long a failed prepare Job stays, so that someone can read its logs.
	prepareRetryDelay = 5 * time.Minute
	// maxPrepareAge caps maxAge so TTLSecondsAfterFinished never overflows int32.
	maxPrepareAge = time.Duration(math.MaxInt32) * time.Second
)

// preparePlan is a rendered ResourcePrepare.
type preparePlan struct {
	class  string
	key    string
	maxAge time.Duration
	job    previewv1alpha1.HookJobSpec
}

// planPrepare renders the prepare Job of a class. It returns nil when there is nothing to run.
func (e *resourceEngine) planPrepare(class *previewv1alpha1.ResourceClass, params vars) (*preparePlan, error) {
	p := class.Spec.Prepare
	if p == nil {
		return nil, nil
	}
	v := vars{"BaseNamespace": {text: e.namespace()}}
	maps.Copy(v, params)
	rawAge, err := v.render(p.MaxAge)
	if err != nil {
		return nil, fmt.Errorf("maxAge: %w", err)
	}
	if rawAge.origin == fromCaller {
		return nil, fmt.Errorf("maxAge uses a value from the preview, but all previews share the result; only a ServiceProfile may set it")
	}
	if rawAge.text == "" {
		return nil, nil
	}
	maxAge, err := time.ParseDuration(rawAge.text)
	if err != nil || maxAge < time.Minute || maxAge > maxPrepareAge {
		return nil, fmt.Errorf("maxAge must be a duration of at least 1m, such as 24h, not %q", rawAge.text)
	}

	key, err := v.render(p.Key)
	if err != nil {
		return nil, fmt.Errorf("key: %w", err)
	}
	if key.origin == fromCaller {
		return nil, fmt.Errorf("key uses a value from the preview, but all previews share the result; only a ServiceProfile may set it")
	}
	job, err := e.renderJobWith(&p.Job, v, true)
	if err != nil {
		return nil, err
	}
	return &preparePlan{class: class.Name, key: key.text, maxAge: maxAge, job: *job}, nil
}

// runPrepare returns what it waits for, or an empty string when the shared result is there and young enough.
// The finished Job is the record of that: Kubernetes removes it after maxAge, and then Klados runs a new one.
func (e *resourceEngine) runPrepare(ctx context.Context, p preparePlan) (string, error) {
	raw, err := json.Marshal(p.job)
	if err != nil {
		return "", err
	}
	hash := hashOf(append(raw, p.maxAge.String()...))
	name := safeResourceName("klados-prepare", p.class, hashOf([]byte(p.class + "/" + p.key))[:10])
	waiting := "Waiting for the prepare Job " + name

	live := &batchv1.Job{}
	err = e.reader.Get(ctx, client.ObjectKey{Namespace: e.namespace(), Name: name}, live)
	if apierrors.IsNotFound(err) {
		if err := e.Create(ctx, e.prepareJob(p, name, hash)); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("create the prepare Job: %w", err)
		}
		return waiting, nil
	}
	if err != nil {
		return "", fmt.Errorf("get the prepare Job: %w", err)
	}
	if live.Labels[LabelPrepare] == "" {
		return "", fmt.Errorf("the Job %s exists and is not from Klados", name)
	}
	if live.DeletionTimestamp != nil {
		return waiting, nil
	}

	failedAt, failed := prepareFailedAt(live)
	if live.Status.Succeeded == 0 && !failed {
		return waiting + e.podProblemFor(ctx, map[string]string{"job-name": name}), nil
	}
	changed := live.Annotations[AnnotationTemplateHash] != hash
	if !failed && !changed {
		return "", nil
	}
	if changed || e.now().Sub(failedAt) > prepareRetryDelay {
		background := metav1.DeletePropagationBackground
		opts := &client.DeleteOptions{PropagationPolicy: &background}
		if live.UID != "" {
			uid := live.UID
			opts.Preconditions = &metav1.Preconditions{UID: &uid}
		}
		if err := e.Delete(ctx, live, opts); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return "", err
		}
		return waiting, nil
	}
	if p.job.ContinueOnFailure {
		e.warn("ResourceJobFailed", fmt.Sprintf("The prepare Job %s failed; Klados continues with what an earlier run made", name))
		return "", nil
	}
	return "", fmt.Errorf("the prepare Job %s failed; see its logs. Klados tries again after %s", name, prepareRetryDelay)
}

func (e *resourceEngine) prepareJob(p preparePlan, name, hash string) *batchv1.Job {
	spec := p.job
	spec.Name = p.class
	nobody := &previewv1alpha1.PreviewEnvironment{Spec: previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: e.namespace()}}
	job := buildHookJob(e.namespace(), name, "prepare", nobody, spec, false, true, nil, e.defaults, nil)
	c := &job.Spec.Template.Spec.Containers[0]
	c.Env = slices.DeleteFunc(c.Env, func(v corev1.EnvVar) bool {
		return v.Name == "PREVIEW_ID" || v.Name == "PREVIEW_NAMESPACE" || v.Name == "KLADOS_OUTPUT_SECRET"
	})
	job.Labels = map[string]string{"app.kubernetes.io/managed-by": "klados", LabelPrepare: safeResourceName(p.class)}
	job.Annotations = map[string]string{AnnotationTemplateHash: hash, "klados.io/prepare-key": p.key}
	job.Spec.Template.Labels = maps.Clone(job.Labels)
	ttl := int32(p.maxAge.Seconds())
	job.Spec.TTLSecondsAfterFinished = &ttl
	return job
}

// prepareFailedAt reports whether Kubernetes has marked the Job Failed and when that happened.
// Waiting for the JobFailed condition avoids killing a Job that is still running its last retry.
func prepareFailedAt(job *batchv1.Job) (time.Time, bool) {
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			if !c.LastTransitionTime.IsZero() {
				return c.LastTransitionTime.Time, true
			}
			return job.CreationTimestamp.Time, true
		}
	}
	return time.Time{}, false
}
