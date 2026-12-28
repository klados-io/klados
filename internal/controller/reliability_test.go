package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func (f *hookFixture) preview() *previewv1alpha1.PreviewEnvironment {
	f.t.Helper()
	p := &previewv1alpha1.PreviewEnvironment{}
	if err := f.c.Get(context.Background(), f.req.NamespacedName, p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func condition(p *previewv1alpha1.PreviewEnvironment, condType string) previewv1alpha1.PreviewCondition {
	for _, c := range p.Status.Conditions {
		if c.Type == condType {
			return c
		}
	}
	return previewv1alpha1.PreviewCondition{}
}

func previewPod(name, preview, service, revision string, age time.Duration, waiting string) *corev1.Pod {
	labels := previewManagedLabels(preview, service)
	labels["pod-template-hash"] = revision
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "staging", Labels: labels, CreationTimestamp: metav1.NewTime(time.Now().Add(-age))},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waiting}},
		}}},
	}
}

func TestPodIssuesComeFromTheNewestRevisionOnly(t *testing.T) {
	ctx := context.Background()
	old := previewPod("old", "pr-1", "api", "r1", time.Hour, "CrashLoopBackOff")
	stopping := previewPod("stopping", "pr-1", "api", "r2", time.Second, "ImagePullBackOff")
	stopping.Finalizers = []string{"test/hold"}
	now := metav1.Now()
	stopping.DeletionTimestamp = &now
	fresh := previewPod("fresh", "pr-1", "api", "r2", time.Minute, "ContainerCreating")

	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(old, stopping, fresh).Build()
	if msg := inspectPreviewPodIssues(ctx, c, "staging", "pr-1", "api"); msg != "" {
		t.Fatalf("the new revision has no issue, got %q", msg)
	}
	c = fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(old).Build()
	if msg := inspectPreviewPodIssues(ctx, c, "staging", "pr-1", "api"); !strings.Contains(msg, "CrashLoopBackOff") {
		t.Fatalf("the only revision crashes, got %q", msg)
	}
}

func TestTeardownWaitsForAppPods(t *testing.T) {
	f := newHookFixture(t)
	f.settle()
	f.expectRan("create", "pre:platform:1")
	if err := f.c.Create(context.Background(), previewPod("core-pod", "mr-1", "core", "r1", time.Minute, "")); err != nil {
		t.Fatal(err)
	}
	f.delete()
	f.settle()
	f.expectRan("app pod still running")

	f.r.Now = func() time.Time { return time.Now().Add(podStopTimeout + time.Second) }
	f.settle()
	f.expectRan("gave up waiting", "post:platform:1")
}

func TestFailedTeardownHookIsReportedInStatus(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	f.settle()
	f.delete()
	f.reconcile()

	job := &batchv1.Job{}
	key := types.NamespacedName{Namespace: "staging", Name: hookJobName("post", "mr-1", "cleanup", 1, "")}
	if err := f.c.Get(ctx, key, job); err != nil {
		t.Fatal(err)
	}
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
	if err := f.c.Status().Update(ctx, job); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Reconcile(ctx, f.req); err == nil {
		t.Fatal("a failed cleanup hook must keep the preview")
	}
	got := condition(f.preview(), "HooksReady")
	if got.Reason != "PostTeardownFailed" || !strings.Contains(got.Message, `"cleanup"`) || !strings.Contains(got.Message, key.Name) {
		t.Fatalf("the condition must name the hook and its Job, got %+v", got)
	}
}

func TestReaddedServiceWaitsForItsCleanup(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	f.settle()
	f.expectRan("create", "pre:platform:1")
	f.edit([]string{"web"}, "")
	f.reconcile() // starts the cleanup Job, which is left running
	f.edit([]string{"web", "core"}, "")
	f.reconcile()

	setup := types.NamespacedName{Namespace: "staging", Name: hookJobName("pre", "mr-1", "setup", 1, "")}
	if err := f.c.Get(ctx, setup, &batchv1.Job{}); !apierrors.IsNotFound(err) {
		t.Fatalf("setup must not start while cleanup runs: %v", err)
	}
	if got := condition(f.preview(), "HooksReady"); got.Reason != "TeardownRunning" {
		t.Fatalf("got %+v", got)
	}
	f.settle()
	f.expectRan("re-add core", "post:platform:1", "pre:platform:1")
	f.delete()
	f.settle()
	f.expectRan("delete", "post:platform:1")
}

func TestFailFastLimits(t *testing.T) {
	ctx := context.Background()
	crash := previewPod("crash", "pr-1", "api", "r1", time.Minute, "CrashLoopBackOff")
	crash.Status.ContainerStatuses[0].RestartCount = 5
	crash.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}
	pull := previewPod("pull", "pr-1", "web", "r1", 3*time.Minute, "ImagePullBackOff")
	full := previewPod("full", "pr-1", "worker", "r1", time.Hour, "")
	full.Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available: 3 Insufficient cpu."}}}
	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(crash, pull, full).Build()

	for _, tc := range []struct {
		service     string
		maxRestarts int32
		pullTimeout time.Duration
		want        podIssue
		text        string
	}{
		{"api", 5, 0, podIssue{Fatal: true}, "after 5 restart(s), last exit: OOMKilled (code 137)"},
		{"api", 6, 0, podIssue{}, "CrashLoopBackOff"},
		{"api", 0, 0, podIssue{}, "CrashLoopBackOff"},
		{"web", 0, 2 * time.Minute, podIssue{Fatal: true}, "ImagePullBackOff"},
		{"web", 0, 5 * time.Minute, podIssue{}, "ImagePullBackOff"},
		{"worker", 5, time.Minute, podIssue{NoCapacity: true}, "waiting for capacity"},
	} {
		got := inspectPodIssue(ctx, c, "staging", "pr-1", tc.service, tc.maxRestarts, tc.pullTimeout, time.Now())
		if got.Fatal != tc.want.Fatal || got.NoCapacity != tc.want.NoCapacity || !strings.Contains(got.Message, tc.text) {
			t.Errorf("%s restarts=%d pull=%s: got %+v", tc.service, tc.maxRestarts, tc.pullTimeout, got)
		}
	}
}

func TestPostReadyHookRunsAfterWorkloadsAndHoldsBackReady(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	p := f.preview()
	p.Spec.Hooks = &previewv1alpha1.HooksSpec{PostReady: []previewv1alpha1.HookJobSpec{{Name: "seed", Image: "caller:1"}}}
	if err := f.c.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.expectRan("workloads not ready", "pre:platform:1")

	deploys := &appsv1.DeploymentList{}
	if err := f.c.List(ctx, deploys, client.MatchingLabels(previewEnvLabels("mr-1"))); err != nil {
		t.Fatal(err)
	}
	for i := range deploys.Items {
		d := &deploys.Items[i]
		d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
		if err := f.c.Status().Update(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	f.reconcile()
	f.reconcile()
	if p := f.preview(); p.Status.Phase == previewv1alpha1.PhaseReady || condition(p, "Ready").Reason != "HooksRunning" {
		t.Fatalf("preview is %s (%+v) while postReady still runs", p.Status.Phase, condition(p, "Ready"))
	}
	f.settle()
	f.expectRan("workloads ready", "ready:caller:1")
	if p := f.preview(); p.Status.Phase != previewv1alpha1.PhaseReady {
		t.Fatalf("phase %s after postReady finished", p.Status.Phase)
	}
}

func TestManifestHooksOnlyReachPreviewData(t *testing.T) {
	data := map[string]string{"ConnectionStrings__Default": "preview-db", "orders__DATABASE_URL": "orders-db", "users__DATABASE_URL": "users-db"}
	global := map[string]string{"ConnectionStrings__Default": "ConnectionStrings__Default"}
	orders := map[string]string{"DATABASE_URL": "orders__DATABASE_URL"}
	users := map[string]string{"DATABASE_URL": "users__DATABASE_URL"}
	hooks := func() []previewv1alpha1.HookJobSpec {
		return []previewv1alpha1.HookJobSpec{
			{Name: "migrate", Image: "app:1", FromManifest: true, Env: []previewv1alpha1.EnvVarOverride{{Name: "ConnectionStrings__Default", Value: "shared-db"}}},
			{Name: "own", Image: "app:1"},
		}
	}

	pre := hooks()
	if err := isolateManifestHooks("prev-secret", data, []map[string]string{global, orders}, true, pre); err != nil {
		t.Fatal(err)
	}
	p := &previewv1alpha1.PreviewEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"}}
	job := buildHookJob("staging", "job", "pre", p, pre[0], true, false, nil, nil, nil)
	got := map[string]string{}
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		if e.ValueFrom != nil {
			got[e.Name] = e.ValueFrom.SecretKeyRef.Key
		} else if e.Value == "shared-db" {
			t.Fatalf("%s still points at the baseline", e.Name)
		}
	}
	if got["ConnectionStrings__Default"] != "ConnectionStrings__Default" || got["DATABASE_URL"] != "orders__DATABASE_URL" || len(pre[1].Env) != 0 {
		t.Fatalf("got %v, own hook env %v", got, pre[1].Env)
	}

	if err := isolateManifestHooks("s", nil, nil, false, hooks()); err == nil {
		t.Fatal("a chart Job must not run when the preview has no data of its own")
	}
	if err := isolateManifestHooks("s", map[string]string{"REDIS_URL": "redis://prev"}, []map[string]string{{"REDIS_URL": "REDIS_URL"}}, false, hooks()); err == nil {
		t.Fatal("a chart Job must not run when the preview has a cache but no database of its own")
	}
	if err := isolateManifestHooks("s", data, []map[string]string{global}, false, hooks()); err == nil {
		t.Fatal("a chart Job must not run against a shared database")
	}
	if err := isolateManifestHooks("s", data, []map[string]string{orders, users}, true, hooks()); err == nil {
		t.Fatal("two databases behind one variable must be refused")
	}
}

func TestInspectPodIssuePrefersFatalAcrossContainersAndOOMRestarts(t *testing.T) {
	ctx := context.Background()

	// Container 1 has a non-fatal waiting reason; container 2 hit maxRestarts.
	multi := previewPod("multi", "pr-1", "api", "r1", time.Minute, "CreateContainerConfigError")
	multi.Status.ContainerStatuses = append(multi.Status.ContainerStatuses, corev1.ContainerStatus{
		Name:         "worker",
		RestartCount: 5,
		State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1},
		},
	})

	// OOMKilled container currently running (not Waiting: CrashLoopBackOff) after maxRestarts.
	oom := previewPod("oom", "pr-1", "web", "r1", time.Minute, "")
	oom.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:         "app",
		Ready:        false,
		RestartCount: 5,
		State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		LastTerminationState: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137},
		},
	}}

	// Two revisions created in the same second; higher ResourceVersion is newer and healthy.
	ts := metav1.NewTime(time.Now().Truncate(time.Second))
	oldSameSec := previewPod("old", "pr-1", "tie", "r1", 0, "CrashLoopBackOff")
	oldSameSec.CreationTimestamp = ts
	oldSameSec.ResourceVersion = "10"
	newSameSec := previewPod("new", "pr-1", "tie", "r2", 0, "ContainerCreating")
	newSameSec.CreationTimestamp = ts
	newSameSec.ResourceVersion = "20"

	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(multi, oom, oldSameSec, newSameSec).Build()

	if got := inspectPodIssue(ctx, c, "staging", "pr-1", "api", 5, 0, time.Now()); !got.Fatal || !strings.Contains(got.Message, "worker") {
		t.Fatalf("expected fatal worker CrashLoopBackOff to beat non-fatal container, got %+v", got)
	}
	if got := inspectPodIssue(ctx, c, "staging", "pr-1", "web", 5, 0, time.Now()); !got.Fatal || !strings.Contains(got.Message, "OOMKilled") {
		t.Fatalf("expected OOMKilled at maxRestarts to be fatal, got %+v", got)
	}
	if got := inspectPodIssue(ctx, c, "staging", "pr-1", "tie", 5, 0, time.Now()); got.Message != "" {
		t.Fatalf("expected newer same-second revision by ResourceVersion to win, got %+v", got)
	}
}

// A sleeping preview stops the resources of classes that set sleep too, and starts them again for its cleanup hooks.
func TestResourcesSleepAndWakeForCleanup(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	now := time.Now()
	f.r.Now = func() time.Time { return now }
	p := f.preview()
	p.Spec.IdleSleepAfter = "1h"
	p.Spec.TTL = "100h"
	// Not a database that Klados knows by name: any class that sets sleep must stop.
	class := shippedClass(t, "vault")
	class.Spec.Sleep = true
	if err := f.c.Create(ctx, class); err != nil {
		t.Fatal(err)
	}
	p.Spec.Resources = []previewv1alpha1.ResourceSpec{{Name: "store", Class: "vault"}}
	if err := f.c.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	storeReplicas := func() int32 {
		t.Helper()
		deploys := &appsv1.DeploymentList{}
		if err := f.c.List(ctx, deploys, client.MatchingLabels{LabelResource: "store"}); err != nil || len(deploys.Items) != 1 {
			t.Fatalf("%d Deployments, err %v", len(deploys.Items), err)
		}
		return *deploys.Items[0].Spec.Replicas
	}
	setAllAvailable := func() {
		deploys := &appsv1.DeploymentList{}
		if err := f.c.List(ctx, deploys, client.MatchingLabels(previewEnvLabels("mr-1"))); err != nil {
			t.Fatal(err)
		}
		for i := range deploys.Items {
			d := &deploys.Items[i]
			n := *d.Spec.Replicas
			d.Status = appsv1.DeploymentStatus{Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n, ObservedGeneration: d.Generation}
			if err := f.c.Status().Update(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.settle()
	setAllAvailable()
	f.settle()
	setAllAvailable()
	f.settle()
	if phase := f.preview().Status.Phase; phase != previewv1alpha1.PhaseReady {
		t.Fatalf("phase %s: %+v", phase, f.preview().Status.Conditions)
	}

	now = now.Add(2 * time.Hour)
	f.reconcile()
	if !f.preview().Status.Sleeping || storeReplicas() != 1 {
		t.Fatal("the workloads must stop before the resource does")
	}
	f.reconcile()
	setAllAvailable()
	f.reconcile()
	if storeReplicas() != 0 || !f.preview().Status.Sleeping {
		t.Fatalf("the resource has %d replicas, sleeping=%v", storeReplicas(), f.preview().Status.Sleeping)
	}

	f.ran = nil
	f.r.Now = time.Now // the fake client stamps deletions with the real time
	f.delete()
	f.settle()
	if len(f.ran) != 0 || storeReplicas() != 1 {
		t.Fatalf("cleanup must wait for the resource: hooks ran %v, %d replicas", f.ran, storeReplicas())
	}
	setAllAvailable()
	f.reconcile()
	jobs := &batchv1.JobList{}
	if err := f.c.List(ctx, jobs); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(jobs.Items, func(j batchv1.Job) bool { return j.Status.Succeeded == 0 }) {
		t.Fatal("the cleanup hook did not start once the resource was up")
	}
}
