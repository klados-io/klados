//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// A route that joins the baseline hostname later joins the preview hostname, and leaves it again.
func TestIntegration_SiblingRoutes(t *testing.T) {
	ctx := context.Background()
	ns := createTestNamespace(t, "sibling-routes")
	seedBaselineApp(t, ns, "web")

	route := func(name, path, service string) *gatewayv1.HTTPRoute {
		port := gatewayv1.PortNumber(80)
		return &gatewayv1.HTTPRoute{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: gatewayv1.HTTPRouteSpec{
				CommonRouteSpec: gatewayv1.CommonRouteSpec{ParentRefs: []gatewayv1.ParentReference{{Name: "gw"}}},
				Hostnames:       []gatewayv1.Hostname{"app.example.com"},
				Rules: []gatewayv1.HTTPRouteRule{{
					Matches: []gatewayv1.HTTPRouteMatch{{Path: &gatewayv1.HTTPPathMatch{Value: &path}}},
					BackendRefs: []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{
						BackendObjectReference: gatewayv1.BackendObjectReference{Name: gatewayv1.ObjectName(service), Port: &port},
					}}},
				}},
			},
		}
	}
	if err := k8sClient.Create(ctx, route("web-main", "/", "web")); err != nil {
		t.Fatal(err)
	}
	preview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-sib", Namespace: ns},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: ns,
			Services:      []previewv1alpha1.ServiceOverride{{TargetService: "web", Image: "ghcr.io/org/web:pr", HTTPRouteRef: "web-main"}},
			Routing:       &previewv1alpha1.RoutingSpec{Mode: previewv1alpha1.RoutingModeSubdomain, BaseDomain: "example.com"},
		},
	}
	if err := k8sClient.Create(ctx, preview); err != nil {
		t.Fatal(err)
	}

	copied := &gatewayv1.HTTPRoute{}
	wait := func(name string, want bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, copied)
			if want && err == nil || !want && apierrors.IsNotFound(err) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("route %s: expected present=%v, got %v", name, want, err)
			}
		}
	}
	wait("web-main-web-sub-pr-sib", true)

	api := route("api", "/api", "api")
	if err := k8sClient.Create(ctx, api); err != nil {
		t.Fatal(err)
	}
	wait("api-web-sub-pr-sib", true)
	if h := copied.Spec.Hostnames; len(h) != 1 || h[0] != "pr-sib.example.com" {
		t.Fatalf("hostnames %v", h)
	}

	// The copy settles: the operator doesn't write it again and again.
	version := copied.ResourceVersion
	time.Sleep(2 * time.Second)
	wait("api-web-sub-pr-sib", true)
	if copied.ResourceVersion != version {
		t.Fatalf("the route changed from version %s to %s without a reason", version, copied.ResourceVersion)
	}

	if err := k8sClient.Delete(ctx, api); err != nil {
		t.Fatal(err)
	}
	wait("api-web-sub-pr-sib", false)
}
