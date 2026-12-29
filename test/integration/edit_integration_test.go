//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestIntegration_EditBaselineValues(t *testing.T) {
	ctx := context.Background()
	ns := createTestNamespace(t, "edit")
	seedBaselineApp(t, ns, "api") // reads LOG_LEVEL=info and FEATURE=off from the ConfigMap api-cfg

	profile := &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: ns},
		Spec: previewv1alpha1.ServiceProfileSpec{Workloads: []previewv1alpha1.ServiceProfileWorkload{{
			TargetService:      "api",
			EnvOverrides:       []previewv1alpha1.EnvVarOverride{{Name: "LOG_LEVEL", Value: "{{ .Baseline }},$(PREVIEW_ID)"}},
			ConfigMapOverrides: []previewv1alpha1.ConfigMapOverride{{Name: "api-cfg", Data: map[string]string{"FEATURE": `{{ .Baseline | replace "off" .PreviewName }}`}}},
		}}},
	}
	if err := k8sClient.Create(ctx, profile); err != nil {
		t.Fatal(err)
	}
	create := func(name string, svc previewv1alpha1.ServiceOverride) {
		t.Helper()
		svc.TargetService, svc.Image = "api", "ghcr.io/org/api:"+name
		if err := k8sClient.Create(ctx, &previewv1alpha1.PreviewEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: ns, Services: []previewv1alpha1.ServiceOverride{svc}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out: %s", what)
			}
		}
	}

	create("pr-edit", previewv1alpha1.ServiceOverride{})
	eventually("the copy has the edited values", func() bool {
		dep, cm := &appsv1.Deployment{}, &corev1.ConfigMap{}
		if k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "api-pr-edit"}, dep) != nil {
			return false
		}
		ctr := dep.Spec.Template.Spec.Containers[0]
		if k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: ctr.EnvFrom[0].ConfigMapRef.Name}, cm) != nil || cm.Data["FEATURE"] != "pr-edit" {
			return false
		}
		for _, e := range ctr.Env {
			if e.Name == "LOG_LEVEL" {
				return e.Value == "info,$(PREVIEW_ID)"
			}
		}
		return false
	})

	create("pr-caller", previewv1alpha1.ServiceOverride{EnvOverrides: []previewv1alpha1.EnvVarOverride{{Name: "A", Value: "{{ .Baseline }}"}}})
	eventually("the expression of a caller is refused", func() bool {
		preview := &previewv1alpha1.PreviewEnvironment{}
		_ = k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "pr-caller"}, preview)
		for _, c := range preview.Status.Conditions {
			if strings.Contains(c.Reason+c.Message, "only a ServiceProfile") {
				return true
			}
		}
		return false
	})
}
