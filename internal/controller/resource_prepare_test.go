package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const prepareClass = `
params:
  template: {locked: true}
  tables: {default: "", locked: true}
  maxAge: {default: 24h, locked: true}
  image: {default: "tool:1"}
prepare:
  key: "{{.Param.template}}"
  maxAge: "{{.Param.maxAge}}"
  job: {image: "{{.Param.image}}", args: ["{{.Param.tables}}"]}
create: {image: "tool:1"}
outputs: {url: "db://{{.Name}}"}
env: {DATABASE_URL: url}
`

func prepareProfile(params map[string]string) *previewv1alpha1.ServiceProfile {
	return &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "staging"},
		Spec: previewv1alpha1.ServiceProfileSpec{Resources: []previewv1alpha1.ResourceSpec{
			{Name: "db", Class: "tpl", Params: params},
		}},
	}
}

func (f *resourceFixture) prepareJobs() []batchv1.Job {
	f.t.Helper()
	list := &batchv1.JobList{}
	if err := f.c.List(context.Background(), list, client.HasLabels{LabelPrepare}); err != nil {
		f.t.Fatal(err)
	}
	return list.Items
}

// addPreview adds a second preview of the same services and makes the fixture reconcile that one.
func (f *resourceFixture) addPreview(name string) {
	f.t.Helper()
	p := f.preview()
	other := &previewv1alpha1.PreviewEnvironment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "staging", Generation: 1}, Spec: p.Spec}
	if err := f.c.Create(context.Background(), other); err != nil {
		f.t.Fatal(err)
	}
	f.req = ctrl.Request{NamespacedName: client.ObjectKeyFromObject(other)}
}

func TestPrepareRunsOnceForAllPreviews(t *testing.T) {
	f := newResourceFixture(t, nil, testClass(t, "tpl", prepareClass), prepareProfile(map[string]string{"template": "app"}))
	f.settle("")
	if want := []string{"prepare:", "create:db"}; !slices.Equal(f.jobs, want) {
		t.Fatalf("ran %v, want %v", f.jobs, want)
	}
	jobs := f.prepareJobs()
	if len(jobs) != 1 {
		t.Fatalf("%d prepare Jobs, want 1", len(jobs))
	}
	job := jobs[0]
	if len(job.OwnerReferences) > 0 || job.Labels["klados.io/environment"] != "" {
		t.Errorf("the Job belongs to a preview: %v %v", job.OwnerReferences, job.Labels)
	}
	if ttl := job.Spec.TTLSecondsAfterFinished; ttl == nil || *ttl != 24*3600 {
		t.Errorf("ttlSecondsAfterFinished = %v, want maxAge", ttl)
	}

	f.addPreview("pr-2")
	f.settle("")
	if want := []string{"prepare:", "create:db", "create:db"}; !slices.Equal(f.jobs, want) {
		t.Fatalf("ran %v, want %v", f.jobs, want)
	}

	f.settleDeletion()
	if len(f.prepareJobs()) != 1 {
		t.Fatal("deleting a preview removed the Job that others share")
	}
}

func TestPrepareRunsAgain(t *testing.T) {
	ctx := context.Background()
	for name, change := range map[string]func(*testing.T, *resourceFixture){
		"when Kubernetes has removed the old Job": func(t *testing.T, f *resourceFixture) {
			if err := f.c.Delete(ctx, &f.prepareJobs()[0]); err != nil {
				t.Fatal(err)
			}
		},
		"when the Job changes": func(t *testing.T, f *resourceFixture) {
			p := get(f, "api", &previewv1alpha1.ServiceProfile{})
			p.Spec.Resources[0].Params["tables"] = "plans"
			if err := f.c.Update(ctx, p); err != nil {
				t.Fatal(err)
			}
		},
		"when maxAge changes": func(t *testing.T, f *resourceFixture) {
			p := get(f, "api", &previewv1alpha1.ServiceProfile{})
			p.Spec.Resources[0].Params["maxAge"] = "1h"
			if err := f.c.Update(ctx, p); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResourceFixture(t, nil, testClass(t, "tpl", prepareClass), prepareProfile(map[string]string{"template": "app"}))
			f.settle("")
			change(t, f)
			f.reconcile() // a preview that has its database does not need the template any more
			f.finishJobs("")
			if want := []string{"prepare:", "create:db"}; !slices.Equal(f.jobs, want) {
				t.Fatalf("ran %v, want %v", f.jobs, want)
			}
			f.addPreview("pr-2")
			f.settle("")
			if want := []string{"prepare:", "create:db", "prepare:", "create:db"}; !slices.Equal(f.jobs, want) {
				t.Fatalf("ran %v, want %v", f.jobs, want)
			}
		})
	}
}

func TestPrepareFailureBlocksUntilTheRetry(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, nil, testClass(t, "tpl", prepareClass), prepareProfile(map[string]string{"template": "app"}))
	now := time.Now()
	f.r.Now = func() time.Time { return now }
	f.reconcile()
	f.reconcile()
	job := f.prepareJobs()[0]
	job.CreationTimestamp = metav1.NewTime(now)
	job.Status.Failed = *job.Spec.BackoffLimit
	if err := f.c.Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
	if err := f.c.Status().Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
	// Still running its final retry without a JobFailed condition: keep waiting even past prepareRetryDelay.
	now = now.Add(prepareRetryDelay + time.Minute)
	f.reconcile()
	if got := f.prepareJobs(); len(got) != 1 || got[0].UID != job.UID {
		t.Fatalf("prepare Job was replaced before Kubernetes marked it Failed: %v", got)
	}
	if msg := f.preview().Status.Resources[0].Message; !strings.Contains(msg, "Waiting for the prepare Job "+job.Name) {
		t.Fatalf("message = %q, want waiting", msg)
	}

	// Once Kubernetes sets JobFailed, block new previews until prepareRetryDelay has elapsed since LastTransitionTime.
	job = f.prepareJobs()[0]
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(now)}}
	if err := f.c.Status().Update(ctx, &job); err != nil {
		t.Fatal(err)
	}
	_, _ = f.r.Reconcile(ctx, f.req)
	if msg := f.preview().Status.Resources[0].Message; !strings.Contains(msg, job.Name+" failed") {
		t.Fatalf("message = %q", msg)
	}
	now = now.Add(prepareRetryDelay + time.Second)
	f.settle("")
	if want := []string{"prepare:", "create:db"}; !slices.Equal(f.jobs, want) {
		t.Fatalf("ran %v, want %v", f.jobs, want)
	}
}

func TestPreparePodProblemAndContinueOnFailure(t *testing.T) {
	ctx := context.Background()

	t.Run("surfaces pod startup problem while waiting", func(t *testing.T) {
		f := newResourceFixture(t, nil, testClass(t, "tpl", prepareClass), prepareProfile(map[string]string{"template": "app"}))
		f.reconcile()
		f.reconcile()
		job := f.prepareJobs()[0]
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: job.Name + "-abc", Namespace: job.Namespace, Labels: map[string]string{"job-name": job.Name}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "hook",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "pull failed"}},
			}}},
		}
		if err := f.c.Create(ctx, pod); err != nil {
			t.Fatal(err)
		}
		f.reconcile()
		if msg := f.preview().Status.Resources[0].Message; !strings.Contains(msg, "ImagePullBackOff") {
			t.Fatalf("message = %q, want pod problem", msg)
		}
	})

	t.Run("continueOnFailure proceeds until retry delay", func(t *testing.T) {
		class := strings.Replace(prepareClass, `job: {image: "{{.Param.image}}", args: ["{{.Param.tables}}"]}`, `job: {image: "{{.Param.image}}", args: ["{{.Param.tables}}"], continueOnFailure: true}`, 1)
		f := newResourceFixture(t, nil, testClass(t, "tpl", class), prepareProfile(map[string]string{"template": "app"}))
		now := time.Now()
		f.r.Now = func() time.Time { return now }
		f.reconcile()
		f.reconcile()
		job := f.prepareJobs()[0]
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(now)}}
		if err := f.c.Status().Update(ctx, &job); err != nil {
			t.Fatal(err)
		}
		f.settle("")
		if want := []string{"create:db"}; !slices.Equal(f.jobs, want) {
			t.Fatalf("ran %v, want %v", f.jobs, want)
		}
		now = now.Add(prepareRetryDelay + time.Second)
		f.addPreview("pr-2")
		f.settle("")
		if want := []string{"create:db", "prepare:", "create:db"}; !slices.Equal(f.jobs, want) {
			t.Fatalf("ran %v, want %v", f.jobs, want)
		}
	})

	t.Run("refuses existing non-Klados Job with the same name", func(t *testing.T) {
		name := safeResourceName("klados-prepare", "tpl", hashOf([]byte("tpl/app"))[:10])
		foreign := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "staging"}}
		f := newResourceFixture(t, nil, foreign, testClass(t, "tpl", prepareClass), prepareProfile(map[string]string{"template": "app"}))
		for range 3 {
			_, _ = f.r.Reconcile(ctx, f.req)
		}
		if msg := f.preview().Status.Resources[0].Message; !strings.Contains(msg, "is not from Klados") {
			t.Fatalf("message = %q, want non-Klados error", msg)
		}
	})
}

func TestPrepareLimits(t *testing.T) {
	caller := []previewv1alpha1.ResourceSpec{{Name: "db", Class: "tpl", Params: map[string]string{"image": "mine:1"}}}
	unlockedMaxAgeClass := strings.Replace(prepareClass, `maxAge: {default: 24h, locked: true}`, `maxAge: {default: 24h}`, 1)
	for name, tc := range map[string]struct {
		class   string
		params  map[string]string
		caller  []previewv1alpha1.ResourceSpec
		message string
	}{
		"a preview cannot decide what others get": {class: prepareClass, params: map[string]string{"template": "app"}, caller: caller, message: "only a ServiceProfile may set it"},
		"tabbed placeholder from preview":         {class: strings.Replace(prepareClass, `"{{.Param.image}}"`, "\"{{\t.Param.image}}\"", 1), params: map[string]string{"template": "app"}, caller: caller, message: "only a ServiceProfile may set it"},
		"preview cannot clear unlocked maxAge":    {class: unlockedMaxAgeClass, params: map[string]string{"template": "app"}, caller: []previewv1alpha1.ResourceSpec{{Name: "db", Class: "tpl", Params: map[string]string{"maxAge": ""}}}, message: "only a ServiceProfile may set it"},
		"the name of the preview":                 {class: strings.Replace(prepareClass, `args: ["{{.Param.tables}}"]`, `args: ["{{.PreviewName}}"]`, 1), params: map[string]string{"template": "app"}, message: "unknown placeholder"},
		"an age that is not one":                  {class: prepareClass, params: map[string]string{"template": "app", "maxAge": "daily"}, message: "maxAge must be a duration"},
		"an age shorter than 1m":                  {class: prepareClass, params: map[string]string{"template": "app", "maxAge": "30s"}, message: "maxAge must be a duration"},
		"an age that overflows int32":             {class: prepareClass, params: map[string]string{"template": "app", "maxAge": "1000000h"}, message: "maxAge must be a duration"},
	} {
		t.Run(name, func(t *testing.T) {
			p := prepareProfile(tc.params)
			p.Spec.LockOverrides = new(bool)
			f := newResourceFixture(t, tc.caller, testClass(t, "tpl", tc.class), p)
			for range 3 {
				_, _ = f.r.Reconcile(context.Background(), f.req)
			}
			if msg := f.preview().Status.Resources[0].Message; !strings.Contains(msg, tc.message) {
				t.Fatalf("message = %q, want %q", msg, tc.message)
			}
			if len(f.prepareJobs()) > 0 {
				t.Fatal("the Job runs anyway")
			}
		})
	}
	t.Run("no maxAge, no Job", func(t *testing.T) {
		f := newResourceFixture(t, nil, testClass(t, "tpl", prepareClass), prepareProfile(map[string]string{"template": "app", "maxAge": ""}))
		f.settle("")
		if want := []string{"create:db"}; !slices.Equal(f.jobs, want) {
			t.Fatalf("ran %v, want %v", f.jobs, want)
		}
	})
}
