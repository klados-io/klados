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
		svc   *corev1.Service
		ports []int32
		want  []gatewayv1.PortNumber
		fails bool
	}{
		{name: "first port by default", svc: svc, want: []gatewayv1.PortNumber{8000}},
		{name: "chosen port", svc: svc, ports: []int32{9465}, want: []gatewayv1.PortNumber{9465}},
		{name: "each port once", svc: svc, ports: []int32{9465, 8000, 9465}, want: []gatewayv1.PortNumber{9465, 8000}},
		{name: "unknown port", svc: svc, ports: []int32{1}, fails: true},
		{name: "portless service", svc: &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "empty"}}, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := meshRoutePorts(tc.svc, tc.ports)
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
		{name: "whole profile with worker image override", services: []previewv1alpha1.ServiceOverride{{TargetService: "shop", MeshRouting: true}, {TargetService: "shop-worker", Image: "img:pr-1"}}},
		{name: "worker by name", services: []previewv1alpha1.ServiceOverride{{TargetService: "shop"}, {TargetService: "shop-worker", MeshRouting: true}}, wantFailed: true},
		{name: "whole profile plus explicit worker profileRef mesh", services: []previewv1alpha1.ServiceOverride{{TargetService: "shop", MeshRouting: true}, {TargetService: "shop-worker", ProfileRef: "shop", MeshRouting: true}}, wantFailed: true},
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

func TestMeshBaseRouteDriftRepairAndOwnership(t *testing.T) {
	ctx := context.Background()
	scheme := buildTestScheme(t)
	profile := &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "staging", UID: "uid-1"},
		Spec: previewv1alpha1.ServiceProfileSpec{Workloads: []previewv1alpha1.ServiceProfileWorkload{
			{TargetService: "shop-api", MeshRouting: true},
		}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(profile, twoPortService("shop-api")).Build()
	r := &MeshBaseRouteReconciler{Client: c, Scheme: scheme}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(profile)}
	routeKey := types.NamespacedName{Namespace: "staging", Name: "shop-api-meshbase-p8000-shop"}

	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}

	// Simulate Gateway API defaults (PathPrefix "/", Weight 1, Group "", Kind "Service") -> must NOT rewrite.
	route := &gatewayv1.HTTPRoute{}
	if err := c.Get(ctx, routeKey, route); err != nil {
		t.Fatal(err)
	}
	prefix := gatewayv1.PathMatchPathPrefix
	rootPath := "/"
	weightOne := int32(1)
	coreGroup := gatewayv1.Group("")
	svcKind := gatewayv1.Kind("Service")
	route.Spec.Rules[0].Matches = []gatewayv1.HTTPRouteMatch{{Path: &gatewayv1.HTTPPathMatch{Type: &prefix, Value: &rootPath}}}
	route.Spec.Rules[0].BackendRefs[0].Group = &coreGroup
	route.Spec.Rules[0].BackendRefs[0].Kind = &svcKind
	route.Spec.Rules[0].BackendRefs[0].Weight = &weightOne
	if err := c.Update(ctx, route); err != nil {
		t.Fatal(err)
	}
	defaultedRV := route.ResourceVersion
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, routeKey, route); err != nil || route.ResourceVersion != defaultedRV {
		t.Fatalf("Gateway API defaults triggered spurious update (err %v, rv %s vs %s)", err, route.ResourceVersion, defaultedRV)
	}

	// Drift (hostnames, restrictive path, zero weight) MUST be repaired back to the pass-through spec.
	brokenPath := "/broken"
	weightZero := int32(0)
	route.Spec.Hostnames = []gatewayv1.Hostname{"wrong.local"}
	route.Spec.Rules[0].Matches[0].Path.Value = &brokenPath
	route.Spec.Rules[0].BackendRefs[0].Weight = &weightZero
	if err := c.Update(ctx, route); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, routeKey, route); err != nil {
		t.Fatal(err)
	}
	if len(route.Spec.Hostnames) != 0 || len(route.Spec.Rules[0].Matches) != 0 || route.Spec.Rules[0].BackendRefs[0].Weight != nil {
		t.Fatalf("drifted permanent route was not repaired: %+v", route.Spec)
	}

	// Pre-existing unowned HTTPRoute with a colliding name must be refused without modification.
	unowned := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Name: "other-meshbase-p8000-other", Namespace: "staging"},
		Spec:       gatewayv1.HTTPRouteSpec{Hostnames: []gatewayv1.Hostname{"keep.example.com"}},
	}
	otherProfile := &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "staging", UID: "uid-2"},
		Spec: previewv1alpha1.ServiceProfileSpec{Workloads: []previewv1alpha1.ServiceProfileWorkload{
			{TargetService: "other", MeshRouting: true},
		}},
	}
	if err := c.Create(ctx, twoPortService("other")); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, unowned); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, otherProfile); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(otherProfile)}); err == nil {
		t.Fatal("expected error refusing to adopt unowned HTTPRoute")
	}
	gotUnowned := &gatewayv1.HTTPRoute{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(unowned), gotUnowned); err != nil {
		t.Fatal(err)
	}
	if len(gotUnowned.Spec.Hostnames) != 1 || gotUnowned.Spec.Hostnames[0] != "keep.example.com" {
		t.Fatalf("unowned HTTPRoute was modified: %+v", gotUnowned.Spec)
	}
}
