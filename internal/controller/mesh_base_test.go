package controller

import (
	"context"
	"slices"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func twoPortService(name string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "staging"},
		Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "http", Port: 8000}, {Name: "metrics", Port: 9465}}},
	}
}

func TestMeshRoutePorts(t *testing.T) {
	svc := twoPortService("api")
	for _, tc := range []struct {
		name  string
		ports []int32
		want  []gatewayv1.PortNumber
		fails bool
	}{
		{name: "first port by default", want: []gatewayv1.PortNumber{8000}},
		{name: "chosen port", ports: []int32{9465}, want: []gatewayv1.PortNumber{9465}},
		{name: "each port once", ports: []int32{9465, 8000, 9465}, want: []gatewayv1.PortNumber{9465, 8000}},
		{name: "unknown port", ports: []int32{1}, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := meshRoutePorts(svc, tc.ports)
			if (err != nil) != tc.fails || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, %v; want %v (error: %v)", got, err, tc.want, tc.fails)
			}
		})
	}
}

func TestProfileMeshPorts(t *testing.T) {
	pw := previewv1alpha1.ServiceProfileWorkload{TargetService: "api", MeshPorts: []int32{8000}}
	caller := previewv1alpha1.ServiceOverride{TargetService: "api", MeshPorts: []int32{9465}}
	if got := mergeServiceWithProfileWorkload(caller, pw, true).MeshPorts; !slices.Equal(got, []int32{8000}) {
		t.Fatalf("locked profile: got %v", got)
	}
	if got := mergeServiceWithProfileWorkload(caller, pw, false).MeshPorts; !slices.Equal(got, []int32{9465}) {
		t.Fatalf("unlocked profile: got %v", got)
	}
}

// A mesh flag for a whole profile must not fail its workers, which have no Service. Asking for it on the
// worker itself, or in the profile, still fails.
func TestMeshForWholeProfileSkipsWorkers(t *testing.T) {
	deploy := func(name string) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "staging"},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "img:base"}}},
				},
			},
		}
	}
	for _, tc := range []struct {
		name       string
		services   []previewv1alpha1.ServiceOverride
		workerMesh bool
		wantFailed bool
	}{
		{name: "whole profile", services: []previewv1alpha1.ServiceOverride{{TargetService: "shop", MeshRouting: true}}},
		{name: "worker by name", services: []previewv1alpha1.ServiceOverride{{TargetService: "shop"}, {TargetService: "shop-worker", MeshRouting: true}}, wantFailed: true},
		{name: "worker in profile", services: []previewv1alpha1.ServiceOverride{{TargetService: "shop"}}, workerMesh: true, wantFailed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			scheme := buildTestScheme(t)
			profile := &previewv1alpha1.ServiceProfile{
				ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "staging"},
				Spec: previewv1alpha1.ServiceProfileSpec{Workloads: []previewv1alpha1.ServiceProfileWorkload{
					{TargetService: "shop-api"}, {TargetService: "shop-worker", MeshRouting: tc.workerMesh},
				}},
			}
			preview := &previewv1alpha1.PreviewEnvironment{
				ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
				Spec: previewv1alpha1.PreviewEnvironmentSpec{
					BaseNamespace: "staging",
					Services:      tc.services,
				},
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&previewv1alpha1.PreviewEnvironment{}).
				WithObjects(profile, preview, deploy("shop-api"), deploy("shop-worker"), twoPortService("shop-api")).Build()
			r := &PreviewEnvironmentReconciler{Client: c, Scheme: scheme}
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(preview)}
			for range 4 {
				if _, err := r.Reconcile(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			got := &previewv1alpha1.PreviewEnvironment{}
			if err := c.Get(ctx, req.NamespacedName, got); err != nil {
				t.Fatal(err)
			}
			if failed := got.Status.Phase == previewv1alpha1.PhaseFailed; failed != tc.wantFailed {
				t.Fatalf("phase %s, conditions %+v", got.Status.Phase, got.Status.Conditions)
			}
			if tc.wantFailed {
				return
			}
			routes := &gatewayv1.HTTPRouteList{}
			if err := c.List(ctx, routes); err != nil {
				t.Fatal(err)
			}
			if len(routes.Items) != 1 || routes.Items[0].Name != "shop-api-mesh-pr-1" {
				t.Fatalf("got routes %v", routes.Items)
			}
		})
	}
}

func TestMeshBaseRoutes(t *testing.T) {
	ctx := context.Background()
	scheme := buildTestScheme(t)
	profile := &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "staging", UID: "uid-1"},
		Spec: previewv1alpha1.ServiceProfileSpec{Workloads: []previewv1alpha1.ServiceProfileWorkload{
			{TargetService: "shop-api", MeshRouting: true},
			{TargetService: "shop-db", ServiceName: "shop-db-headless", MeshRouting: true},
			{TargetService: "shop-web"},
		}},
	}
	previewRoute := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{
		Name: "shop-api-mesh-pr-1", Namespace: "staging",
		Labels: map[string]string{"app.kubernetes.io/managed-by": "klados", labelRouteType: "gamma-mesh"},
	}}
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(profile, previewRoute, twoPortService("shop-api"), twoPortService("shop-web")).Build()
	r := &MeshBaseRouteReconciler{Client: c, Scheme: scheme}
	key := client.ObjectKeyFromObject(profile)
	names := func() []string {
		t.Helper()
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
		routes := &gatewayv1.HTTPRouteList{}
		if err := c.List(ctx, routes); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, route := range routes.Items {
			if route.Name != previewRoute.Name {
				out = append(out, route.Name)
			}
		}
		return out
	}

	// shop-db has no Service yet, and shop-web does not use the mesh.
	if got := names(); !slices.Equal(got, []string{"shop-api-meshbase-p8000-shop"}) {
		t.Fatalf("got %v", got)
	}
	route := &gatewayv1.HTTPRoute{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: "shop-api-meshbase-p8000-shop"}, route); err != nil {
		t.Fatal(err)
	}
	parent := route.Spec.ParentRefs[0]
	if parent.Name != "shop-api" || *parent.Port != 8000 || len(route.Spec.Rules) != 1 ||
		len(route.Spec.Rules[0].Matches) != 0 || route.Spec.Rules[0].BackendRefs[0].Name != "shop-api" {
		t.Fatalf("not a pass-through route: %+v", route.Spec)
	}
	if len(route.OwnerReferences) != 1 || route.OwnerReferences[0].Name != "shop" {
		t.Fatalf("owner references: %+v", route.OwnerReferences)
	}
	version := route.ResourceVersion

	if err := c.Create(ctx, twoPortService("shop-db-headless")); err != nil {
		t.Fatal(err)
	}
	if reqs := r.mapServiceToProfiles(ctx, twoPortService("shop-db-headless")); len(reqs) != 1 || reqs[0].NamespacedName != key {
		t.Fatalf("a new Service must bring back its profile, got %v", reqs)
	}
	if reqs := r.mapServiceToProfiles(ctx, twoPortService("shop-web")); len(reqs) != 0 {
		t.Fatalf("got %v", reqs)
	}
	if got := names(); !slices.Equal(got, []string{"shop-api-meshbase-p8000-shop", "shop-db-headless-meshbase-p8000-shop"}) {
		t.Fatalf("got %v", got)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(route), route); err != nil || route.ResourceVersion != version {
		t.Fatalf("an unchanged route was written again (err %v)", err)
	}

	if err := c.Get(ctx, key, profile); err != nil {
		t.Fatal(err)
	}
	profile.Spec.Workloads[0].MeshPorts = []int32{9465}
	profile.Spec.Workloads[1].MeshRouting = false
	if err := c.Update(ctx, profile); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"shop-api-meshbase-p9465-shop"}) {
		t.Fatalf("got %v", got)
	}

	profile.Spec.Workloads[0].MeshPorts = []int32{1}
	if err := c.Update(ctx, profile); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, []string{"shop-api-meshbase-p9465-shop"}) {
		t.Fatalf("an unknown port removed the route in use, got %v", got)
	}

	profile.Spec.Workloads[0].MeshRouting = false
	if err := c.Update(ctx, profile); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(previewRoute), previewRoute); err != nil {
		t.Fatalf("a preview's own route must stay (deleted: %v): %v", apierrors.IsNotFound(err), err)
	}
}
