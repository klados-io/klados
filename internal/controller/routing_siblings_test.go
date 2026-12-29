package controller

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// siblingRoute is a route of the Gateway "gw" that sends path to a Service, or blocks it without one.
func siblingRoute(name, host, path, service string) *gatewayv1.HTTPRoute {
	port := gatewayv1.PortNumber(80)
	prefix := gatewayv1.PathMatchPathPrefix
	rule := gatewayv1.HTTPRouteRule{Matches: []gatewayv1.HTTPRouteMatch{{Path: &gatewayv1.HTTPPathMatch{Type: &prefix, Value: &path}}}}
	if service != "" {
		rule.BackendRefs = []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{
			BackendObjectReference: gatewayv1.BackendObjectReference{Name: gatewayv1.ObjectName(service), Port: &port},
		}}}
	}
	route := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "staging"}}
	route.Spec.ParentRefs = []gatewayv1.ParentReference{{Name: "gw"}}
	route.Spec.Rules = []gatewayv1.HTTPRouteRule{rule}
	if host != "" {
		route.Spec.Hostnames = []gatewayv1.Hostname{gatewayv1.Hostname(host)}
	}
	return route
}

func siblingPreview(unified bool, services ...previewv1alpha1.ServiceOverride) *previewv1alpha1.PreviewEnvironment {
	return &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "staging",
			Services:      services,
			Routing: &previewv1alpha1.RoutingSpec{
				Mode: previewv1alpha1.RoutingModeSubdomain, BaseDomain: "example.com", Scheme: "https",
				UnifiedSubdomain: &unified, HeaderValue: "tok",
			},
		},
	}
}

// served reconciles the preview and lists "hostname path -> service" for its subdomain routes.
func served(t *testing.T, c client.Client, preview *previewv1alpha1.PreviewEnvironment) []string {
	t.Helper()
	svcs := map[string]*corev1.Service{}
	for _, s := range preview.Spec.Services {
		svcs[s.TargetService] = &corev1.Service{Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}}
	}
	if _, err := reconcileAllRouting(context.Background(), c, buildTestScheme(t), preview, preview.Spec.Services, svcs); err != nil {
		t.Fatal(err)
	}
	routes := &gatewayv1.HTTPRouteList{}
	if err := c.List(context.Background(), routes, client.MatchingLabels(previewEnvLabels(preview.Name))); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, route := range routes.Items {
		if route.Labels[labelRouteType] != "subdomain" {
			continue
		}
		for _, rule := range route.Spec.Rules {
			backend := "none"
			if len(rule.BackendRefs) > 0 {
				backend = string(rule.BackendRefs[0].Name)
				if last := rule.Filters[len(rule.Filters)-1]; last.RequestHeaderModifier.Set[0].Name != "baggage" {
					t.Errorf("%s: no baggage header", route.Name)
				}
			}
			for _, m := range rule.Matches {
				out = append(out, string(route.Spec.Hostnames[0])+" "+*m.Path.Value+" -> "+backend)
			}
		}
	}
	slices.Sort(out)
	return out
}

func wantServed(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("got\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func siblingClient(t *testing.T, objs ...client.Object) client.Client {
	return fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(objs...).Build()
}

func TestSiblingRoutesJoinTheUnifiedHostname(t *testing.T) {
	otherGateway := siblingRoute("other-gateway", "app.example.com", "/og", "og")
	otherGateway.Spec.ParentRefs[0].Name = "internal"
	otherPreview := siblingRoute("web-hdr-pr-2", "app.example.com", "/pr-2", "web-pr-2")
	otherPreview.Labels = previewEnvLabels("pr-2")
	otherPreview.Labels[labelRouteType] = "header"
	orders := siblingRoute("orders-"+strings.Repeat("x", 80), "APP.example.com", "/api/orders", "orders")

	c := siblingClient(t,
		siblingRoute("web", "app.example.com", "/", "web"),
		siblingRoute("api", "app.example.com", "/api", "api"),
		orders,
		siblingRoute("deny-internal", "app.example.com", "/api/internal", ""),
		siblingRoute("jobs", "app.example.com", "/jobs", "worker"),
		siblingRoute("other-host", "admin.example.com", "/admin", "admin"),
		siblingRoute("wildcard", "*.example.com", "/any", "any"),
		siblingRoute("no-host", "", "/none", "nohost"),
		otherGateway, otherPreview,
	)
	// The worker is swapped too, but its profile names no route.
	preview := siblingPreview(true,
		previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web"},
		previewv1alpha1.ServiceOverride{TargetService: "api", HTTPRouteRef: "api"},
		previewv1alpha1.ServiceOverride{TargetService: "worker"},
	)
	want := []string{
		"pr-1.example.com / -> web-pr-1",
		"pr-1.example.com /api -> api-pr-1",
		"pr-1.example.com /api/orders -> orders",
		"pr-1.example.com /api/internal -> none",
		"pr-1.example.com /jobs -> worker-pr-1",
	}
	wantServed(t, served(t, c, preview), want...)

	// A route that leaves the baseline leaves the preview.
	if err := c.Delete(context.Background(), orders); err != nil {
		t.Fatal(err)
	}
	wantServed(t, served(t, c, preview), slices.DeleteFunc(slices.Clone(want), func(s string) bool { return strings.HasSuffix(s, "orders") })...)

	preview.Spec.Routing.Mode = previewv1alpha1.RoutingModeHeader
	wantServed(t, served(t, c, preview))
}

func TestSiblingRoutesJoinEachServiceHostname(t *testing.T) {
	c := siblingClient(t,
		siblingRoute("web", "app.example.com", "/", "web"),
		siblingRoute("api", "app.example.com", "/api", "api"),
		siblingRoute("deny-internal", "app.example.com", "/api/internal", ""),
	)
	preview := siblingPreview(false,
		previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web"},
		previewv1alpha1.ServiceOverride{TargetService: "api", HTTPRouteRef: "api"},
	)
	wantServed(t, served(t, c, preview),
		"web-pr-1.example.com / -> web-pr-1",
		"web-pr-1.example.com /api -> api",
		"web-pr-1.example.com /api/internal -> none",
		"api-pr-1.example.com / -> web",
		"api-pr-1.example.com /api -> api-pr-1",
		"api-pr-1.example.com /api/internal -> none",
	)
}

// Two baseline hostnames join one preview hostname, so both can have a route for "/".
func TestSiblingRoutesDoNotCompeteWithSwappedOnes(t *testing.T) {
	docs := siblingRoute("api-docs", "api.example.com", "/", "docs")
	docs.Spec.Rules = append(docs.Spec.Rules, siblingRoute("", "", "/docs", "docs").Spec.Rules...)
	http, https := gatewayv1.SectionName("http"), gatewayv1.SectionName("https")
	web := siblingRoute("web", "app.example.com", "/", "web")
	web.Spec.ParentRefs[0].SectionName = &https
	redirect := siblingRoute("redirect", "app.example.com", "/", "")
	redirect.Spec.ParentRefs[0].SectionName = &http

	c := siblingClient(t, web, siblingRoute("api", "api.example.com", "/v1", "api"), docs, redirect)
	preview := siblingPreview(true,
		previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web"},
		previewv1alpha1.ServiceOverride{TargetService: "api", HTTPRouteRef: "api"},
	)
	wantServed(t, served(t, c, preview),
		"pr-1.example.com / -> web-pr-1",
		"pr-1.example.com / -> none", // the other listener redirects to https
		"pr-1.example.com /v1 -> api-pr-1",
		"pr-1.example.com /docs -> docs",
	)
}

// A route listed by name keeps working, sends swapped services to the preview, and doesn't bring its own siblings.
func TestExtraRoutesDoNotBringSiblings(t *testing.T) {
	c := siblingClient(t,
		siblingRoute("web", "app.example.com", "/", "web"),
		siblingRoute("admin", "admin.example.com", "/admin", "admin"),
		siblingRoute("admin-users", "admin.example.com", "/users", "users"),
	)
	preview := siblingPreview(true,
		previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web"},
		previewv1alpha1.ServiceOverride{TargetService: "admin"},
	)
	preview.Spec.Routing.ExtraHTTPRouteRefs = []string{"admin"}
	wantServed(t, served(t, c, preview), "pr-1.example.com / -> web-pr-1", "pr-1.example.com /admin -> admin-pr-1")
}

func TestSiblingRoutesAreWatchedAndChecked(t *testing.T) {
	preview := siblingPreview(true, previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web"})
	deny := siblingRoute("deny-internal", "app.example.com", "/api/internal", "")
	c := siblingClient(t, preview, siblingRoute("web", "app.example.com", "/", "web"), deny)
	r := &PreviewEnvironmentReconciler{Client: c, APIReader: newerReader{c}}

	if got := r.mapBaselineRouteToPreviews(context.Background(), deny); len(got) != 1 || got[0].Name != "pr-1" {
		t.Errorf("a change of a sibling route reconciles %v", got)
	}
	fields, err := r.unknownRouteFields(context.Background(), preview, preview.Spec.Services)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range fields {
		got[strings.Fields(f)[1]] = true
	}
	if want := []string{"deny-internal:", "web:"}; !slices.Equal(slices.Sorted(maps.Keys(got)), want) {
		t.Errorf("checked %v", fields)
	}
}

func TestRoutelessSwappedServiceInPerServiceMode(t *testing.T) {
	c := siblingClient(t,
		siblingRoute("web", "app.example.com", "/", "web"),
		siblingRoute("api", "app.example.com", "/api", "api"),
		siblingRoute("jobs", "app.example.com", "/jobs", "worker"),
		siblingRoute("admin", "admin.example.com", "/admin", "admin"),
	)
	preview := siblingPreview(false,
		previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web", SubdomainPrefix: "pr-1"},
		previewv1alpha1.ServiceOverride{TargetService: "api", HTTPRouteRef: "api"},
		previewv1alpha1.ServiceOverride{TargetService: "worker"},
	)
	// admin lands on pr-1.example.com (same hostname as web) and must not leak api-pr-1 into web's siblings.
	preview.Spec.Routing.ExtraHTTPRouteRefs = []string{"admin"}
	wantServed(t, served(t, c, preview),
		"pr-1.example.com / -> web-pr-1",
		"pr-1.example.com /api -> api",
		"pr-1.example.com /jobs -> worker-pr-1",
		"pr-1.example.com /admin -> admin",
		"api-pr-1.example.com / -> web",
		"api-pr-1.example.com /api -> api-pr-1",
		"api-pr-1.example.com /jobs -> worker-pr-1",
	)
}

func TestEmptyHostnameSiblingsRespectListenersAndMultiGatewayParentRefs(t *testing.T) {
	appSec, adminSec := gatewayv1.SectionName("app"), gatewayv1.SectionName("admin")
	web := siblingRoute("web", "", "/", "web")
	web.Spec.ParentRefs[0].SectionName = &appSec
	api := siblingRoute("api", "", "/api", "api")
	api.Spec.ParentRefs[0].SectionName = &appSec
	admin := siblingRoute("admin", "", "/admin", "admin")
	admin.Spec.ParentRefs[0].SectionName = &adminSec

	c := siblingClient(t, web, api, admin)
	preview := siblingPreview(true, previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web"})
	wantServed(t, served(t, c, preview),
		"pr-1.example.com / -> web-pr-1",
		"pr-1.example.com /api -> api",
	)

	// Multi-Gateway sibling keeps only parentRefs for the shared Gateway.
	multi := siblingRoute("multi", "app.example.com", "/multi", "multi")
	multi.Spec.ParentRefs = append(multi.Spec.ParentRefs, gatewayv1.ParentReference{Name: "internal"})
	managed := siblingRoute("managed-no-type", "app.example.com", "/managed", "managed")
	managed.Labels = map[string]string{"app.kubernetes.io/managed-by": "klados"}
	c2 := siblingClient(t, siblingRoute("web", "app.example.com", "/", "web"), multi, managed)
	preview2 := siblingPreview(true, previewv1alpha1.ServiceOverride{TargetService: "web", HTTPRouteRef: "web"})
	wantServed(t, served(t, c2, preview2),
		"pr-1.example.com / -> web-pr-1",
		"pr-1.example.com /multi -> multi",
	)
	copied := &gatewayv1.HTTPRoute{}
	if err := c2.Get(context.Background(), client.ObjectKey{Namespace: "staging", Name: "multi-sub-pr-1"}, copied); err != nil {
		t.Fatal(err)
	}
	if len(copied.Spec.ParentRefs) != 1 || copied.Spec.ParentRefs[0].Name != "gw" {
		t.Fatalf("expected only shared gateway parentRef, got %+v", copied.Spec.ParentRefs)
	}
}

func TestGatewayDefaultsAndOverrideSiblings(t *testing.T) {
	otherGroup := gatewayv1.Group("example.com")
	emptyKind := gatewayv1.Kind("")
	emptySec := gatewayv1.SectionName("")
	httpsSec := gatewayv1.SectionName("https")
	if k := gatewayKey("staging", gatewayv1.ParentReference{Group: &otherGroup, Name: "gw"}); k != "" {
		t.Fatalf("non-Gateway group returned key %q", k)
	}
	if k := gatewayKey("staging", gatewayv1.ParentReference{Kind: &emptyKind, Name: "gw"}); k != "staging/gw" {
		t.Fatalf("empty kind returned key %q", k)
	}
	if !sharesGateway("staging",
		[]gatewayv1.ParentReference{{Name: "gw", SectionName: &emptySec}},
		[]gatewayv1.ParentReference{{Name: "gw", SectionName: &httpsSec}},
		true,
	) {
		t.Fatal("empty sectionName should match any listener")
	}

	// Header/query match with defaulted Exact type deduplicates against explicit Exact.
	exactHdr := gatewayv1.HeaderMatchExact
	web := siblingRoute("web", "app.example.com", "/", "web")
	web.Spec.Rules[0].Matches[0].Headers = []gatewayv1.HTTPHeaderMatch{{Name: "x-env", Value: "1"}}
	sib := siblingRoute("other", "other.example.com", "/", "other")
	sib.Spec.Rules[0].Matches[0].Headers = []gatewayv1.HTTPHeaderMatch{{Type: &exactHdr, Name: "x-env", Value: "1"}}
	if got := withoutMountedMatches(sib, "staging", map[string]*gatewayv1.HTTPRoute{"web": web}); len(got) != 0 {
		t.Fatalf("expected defaulted Exact header match to deduplicate, got %+v", got)
	}

	// HTTPRouteOverride with CreateIfMissing discovers and checks its siblings.
	deny := siblingRoute("deny-internal", "app.example.com", "/api/internal", "")
	preview := siblingPreview(true, previewv1alpha1.ServiceOverride{TargetService: "web"})
	preview.Spec.Routing.HTTPRouteOverrides = []previewv1alpha1.HTTPRouteOverride{{
		Name:            "new-web",
		CreateIfMissing: true,
		ParentRefs:      []gatewayv1.ParentReference{{Name: "gw"}},
		Hostnames:       []gatewayv1.Hostname{"app.example.com"},
		Rules:           siblingRoute("new-web", "app.example.com", "/", "web").Spec.Rules,
	}}
	c := siblingClient(t, preview, deny)
	wantServed(t, served(t, c, preview),
		"pr-1.example.com / -> web-pr-1",
		"pr-1.example.com /api/internal -> none",
	)
	r := &PreviewEnvironmentReconciler{Client: c, APIReader: newerReader{c}}
	fields, err := r.unknownRouteFields(context.Background(), preview, preview.Spec.Services)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) == 0 || !strings.Contains(strings.Join(fields, ","), "deny-internal:") {
		t.Fatalf("expected deny-internal in checked fields, got %v", fields)
	}
}
