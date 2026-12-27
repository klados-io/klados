//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// The API server fills in route defaults, and the reconciler must not write the route again because of them.
func TestIntegration_PermanentMeshRoute(t *testing.T) {
	ctx := context.Background()
	ns := createTestNamespace(t, "mesh-base")
	profile := &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: ns},
		Spec: previewv1alpha1.ServiceProfileSpec{Workloads: []previewv1alpha1.ServiceProfileWorkload{
			{TargetService: "billing", MeshRouting: true, MeshPorts: []int32{80}},
		}},
	}
	if err := k8sClient.Create(ctx, profile); err != nil {
		t.Fatal(err)
	}
	seedBaselineApp(t, ns, "billing") // The Service comes after the profile.

	key := types.NamespacedName{Namespace: ns, Name: "billing-meshbase-p80-billing"}
	route := &gatewayv1.HTTPRoute{}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err := k8sClient.Get(ctx, key, route)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no permanent route: %v", err)
		}
	}
	if len(route.Spec.Rules[0].Matches) == 0 {
		t.Fatal("expected the API server to default the path match")
	}

	// An unrelated change reconciles the profile without a new route version.
	version := route.ResourceVersion
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "billing"}, profile); err != nil {
		t.Fatal(err)
	}
	if got := profile.Spec.Workloads[0].MeshPorts; len(got) != 1 || got[0] != 80 {
		t.Fatalf("the CRD dropped meshPorts: %v", got)
	}
	profile.Labels = map[string]string{"touched": "yes"}
	if err := k8sClient.Update(ctx, profile); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if err := k8sClient.Get(ctx, key, route); err != nil || route.ResourceVersion != version {
		t.Fatalf("the route was written again (err %v)", err)
	}
}
