package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// An init container can stay terminated between restarts for a while before it shows CrashLoopBackOff.
func TestInspectPodIssueInitContainerBetweenRestarts(t *testing.T) {
	exited := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1}}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-pr-1", Namespace: "staging", Labels: previewSelectorLabels("pr-1", "api")},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{
			{Name: "migrate", RestartCount: 5, State: exited, LastTerminationState: exited},
		}},
	}
	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(pod).Build()

	want := "container migrate: Error (code 1) after 5 restart(s)"
	if got := inspectPreviewPodIssues(context.Background(), c, "staging", "pr-1", "api"); !strings.Contains(got, want) {
		t.Errorf("status message = %q, want %q", got, want)
	}
	for limit, fatal := range map[int32]bool{0: false, 5: true, 6: false} {
		if got := inspectPodIssue(context.Background(), c, "staging", "pr-1", "api", limit, 0, time.Now()); got.Fatal != fatal {
			t.Errorf("maxRestarts %d: fatal = %v, want %v", limit, got.Fatal, fatal)
		}
	}
}
