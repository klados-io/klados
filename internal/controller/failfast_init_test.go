package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// An init container can stay terminated between restarts for a while before it shows CrashLoopBackOff.
func TestInspectPodIssueInitContainerBetweenRestarts(t *testing.T) {
	ctx := context.Background()
	exited := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}
	restarted := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-pr-1", Namespace: "staging", Labels: previewSelectorLabels("pr-1", "api")},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
			{Name: "migrate", RestartCount: 5, State: exited, LastTerminationState: exited},
		}},
	}
	firstCrash := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "first-pr-1", Namespace: "staging", Labels: previewSelectorLabels("pr-1", "first")},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
			{Name: "migrate", RestartCount: 0, State: exited},
		}},
	}
	emptyReason := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "empty-pr-1", Namespace: "staging", Labels: previewSelectorLabels("pr-1", "empty")},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
			{Name: "migrate", RestartCount: 1, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2}}},
		}},
	}
	succeeded := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ok-pr-1", Namespace: "staging", Labels: previewSelectorLabels("pr-1", "ok")},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
			{
				Name:                 "migrate",
				Ready:                true,
				RestartCount:         5,
				State:                corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", ExitCode: 0}},
				LastTerminationState: exited,
			},
		}},
	}
	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(restarted, firstCrash, emptyReason, succeeded).Build()

	want := "container migrate: Error (code 1) after 5 restart(s)"
	if got := inspectPreviewPodIssues(ctx, c, "staging", "pr-1", "api"); !strings.Contains(got, want) {
		t.Errorf("status message = %q, want %q", got, want)
	}
	for limit, fatal := range map[int32]bool{0: false, 5: true, 6: false} {
		if got := inspectPodIssue(ctx, c, "staging", "pr-1", "api", limit, 0, time.Now()); got.Fatal != fatal {
			t.Errorf("maxRestarts %d: fatal = %v, want %v", limit, got.Fatal, fatal)
		}
	}

	if got := inspectPodIssue(ctx, c, "staging", "pr-1", "first", 3, 0, time.Now()); got.Fatal || got.Message != "pod first-pr-1 container migrate: Error (code 1)" {
		t.Errorf("first crash = %+v, want non-fatal without restart count suffix", got)
	}
	if got := inspectPreviewPodIssues(ctx, c, "staging", "pr-1", "empty"); got != "pod empty-pr-1 container migrate: Terminated (code 2) after 1 restart(s)" {
		t.Errorf("empty reason message = %q", got)
	}
	if got := inspectPodIssue(ctx, c, "staging", "pr-1", "ok", 3, 0, time.Now()); got != (podIssue{}) {
		t.Errorf("succeeded init container = %+v, want empty issue", got)
	}
}

func TestReconcileStaysFailedWhileRestartedInitContainerRuns(t *testing.T) {
	ctx := context.Background()
	scheme := buildTestScheme(t)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	replicas := int32(1)
	maxRestarts := int32(3)

	baselineDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "staging"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: "migrate", Image: "ghcr.io/org/api:staging"}},
					Containers:     []corev1.Container{{Name: "api", Image: "ghcr.io/org/api:staging"}},
				},
			},
		},
	}
	baselineSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "staging"},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{"app": "api"},
			Ports:    []corev1.ServicePort{{Name: "http", Port: 80, TargetPort: intstr.FromInt(8080)}},
		},
	}
	preview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "pr-7",
			Namespace:         "staging",
			UID:               "uid-pr-7",
			Generation:        1,
			CreationTimestamp: metav1.NewTime(now),
		},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "staging",
			TargetService: "api",
			Image:         "ghcr.io/org/api:pr-7",
			FailFast:      &previewv1alpha1.FailFastSpec{MaxRestarts: &maxRestarts},
		},
	}

	exited := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "api-pr-7-abc",
			Namespace:         "staging",
			Labels:            previewManagedLabels("pr-7", "api"),
			CreationTimestamp: metav1.NewTime(now),
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name:                 "migrate",
				RestartCount:         3,
				State:                exited,
				LastTerminationState: exited,
			}},
		},
	}

	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&previewv1alpha1.PreviewEnvironment{}).
		WithObjects(baselineDeploy, baselineSvc, preview, pod).
		Build()
	r := &PreviewEnvironmentReconciler{
		Client: c,
		Scheme: scheme,
		Now:    func() time.Time { return now },
	}
	req := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "staging", Name: "pr-7"}}

	// Reconcile 1 adds finalizer; Reconcile 2 reconciles workload and fails on terminated init container.
	for range 2 {
		if _, err := r.Reconcile(ctx, req); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
	}
	got := &previewv1alpha1.PreviewEnvironment{}
	if err := c.Get(ctx, req.NamespacedName, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != previewv1alpha1.PhaseFailed || condition(got, "Ready").Reason != "PodFailed" {
		t.Fatalf("expected PhaseFailed after 3 init restarts, got phase=%s ready=%+v", got.Status.Phase, condition(got, "Ready"))
	}

	// While the init container runs again on its next retry, the preview must stay Failed instead of flapping to Provisioning.
	pod.Status.InitContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	if err := c.Update(ctx, pod); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatalf("reconcile while running: %v", err)
	}
	if err := c.Get(ctx, req.NamespacedName, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != previewv1alpha1.PhaseFailed || condition(got, "Ready").Reason != "PodFailed" {
		t.Fatalf("expected preview to stay Failed while restarted init container runs, got phase=%s ready=%+v", got.Status.Phase, condition(got, "Ready"))
	}
	if len(got.Status.Services) != 1 || !strings.Contains(got.Status.Services[0].Message, "3 restart(s)") {
		t.Fatalf("expected service status message to retain restart failure, got %+v", got.Status.Services)
	}
}
