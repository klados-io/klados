package controller

import (
	"context"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestPinBaseline(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	setPin := func(pin bool, services ...string) {
		p := f.preview()
		p.Spec.PinBaseline = pin
		p.Spec.Services = nil
		for _, s := range services {
			p.Spec.Services = append(p.Spec.Services, previewv1alpha1.ServiceOverride{TargetService: s})
		}
		p.Generation++
		if err := f.c.Update(ctx, p); err != nil {
			t.Fatal(err)
		}
		f.settle()
	}
	imageOf := func(name string) string {
		d := &appsv1.Deployment{}
		if err := f.c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: name}, d); err != nil {
			t.Fatal(err)
		}
		return d.Spec.Template.Spec.Containers[0].Image
	}
	pins := func() int {
		revs := &appsv1.ControllerRevisionList{}
		if err := f.c.List(ctx, revs); err != nil {
			t.Fatal(err)
		}
		return len(revs.Items)
	}

	setPin(true, "web", "core")
	web := &appsv1.Deployment{}
	if err := f.c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: "web"}, web); err != nil {
		t.Fatal(err)
	}
	web.Spec.Template.Spec.Containers[0].Image = "app:2"
	if err := f.c.Update(ctx, web); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if got := imageOf("web-mr-1"); got != "app:1" || pins() != 2 {
		t.Fatalf("a new baseline must not change a pinned preview: image %s, %d pins", got, pins())
	}
	setPin(true, "web")
	if pins() != 1 {
		t.Fatalf("%d pins after core was removed", pins())
	}
	setPin(false, "web")
	if got := imageOf("web-mr-1"); got != "app:2" || pins() != 0 {
		t.Fatalf("without the pin the preview follows the baseline: image %s, %d pins", got, pins())
	}
	setPin(true, "web")
	f.delete()
	f.settle()
	if pins() != 0 {
		t.Fatalf("%d pins left after teardown", pins())
	}
}

// newerReader serves a workload the way a newer API server does, with a field this build does not know.
type newerReader struct{ client.Reader }

func (n newerReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := n.Reader.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	if u, ok := obj.(*unstructured.Unstructured); ok && u.GetName() == "web" {
		return unstructured.SetNestedField(u.Object, "value", "spec", "template", "spec", "futureField")
	}
	if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == "HTTPRoute" {
		return unstructured.SetNestedField(u.Object, "value", "spec", "futureRouteField")
	}
	return nil
}

func TestUnknownBaselineFieldsAreReported(t *testing.T) {
	f := newHookFixture(t)
	f.r.APIReader = newerReader{f.c}
	f.settle()
	c := condition(f.preview(), "BaselineComplete")
	if c.Status != "False" || !strings.Contains(c.Message, "web: spec.template.spec.futureField") || strings.Contains(c.Message, "core") {
		t.Fatalf("got %+v", c)
	}
}

func TestUnknownBaselineFieldsCheckedAfterRecovery(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	f.r.APIReader = newerReader{f.c}

	// Remove "web" so the initial reconcile fails with BaselineNotFound and stamps ObservedGeneration.
	web := &appsv1.Deployment{}
	if err := f.c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: "web"}, web); err != nil {
		t.Fatal(err)
	}
	savedWeb := web.DeepCopy()
	savedWeb.ResourceVersion = ""
	if err := f.c.Delete(ctx, web); err != nil {
		t.Fatal(err)
	}
	p := f.preview()
	p.Spec.PinBaseline = true
	p.Generation = 1
	if err := f.c.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if got := f.preview(); got.Status.Phase != previewv1alpha1.PhaseFailed || got.Status.ObservedGeneration != 1 {
		t.Fatalf("expected Failed with ObservedGeneration=1, got phase=%s obsGen=%d", got.Status.Phase, got.Status.ObservedGeneration)
	}

	// Recreate "web" without changing preview.Generation; recovery must still detect and pin unknown fields.
	if err := f.c.Create(ctx, savedWeb); err != nil {
		t.Fatal(err)
	}
	f.settle()
	c := condition(f.preview(), "BaselineComplete")
	if c.Status != "False" || !strings.Contains(c.Message, "web: spec.template.spec.futureField") {
		t.Fatalf("expected BaselineComplete=False after recovery, got %+v", c)
	}
}

func TestUnknownRouteFields(t *testing.T) {
	route := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Name: "web-route", Namespace: "staging"}}
	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(route).Build()
	r := &PreviewEnvironmentReconciler{Client: c, APIReader: newerReader{c}}
	preview := &previewv1alpha1.PreviewEnvironment{Spec: previewv1alpha1.PreviewEnvironmentSpec{
		BaseNamespace: "staging",
		Routing:       &previewv1alpha1.RoutingSpec{HTTPRouteRef: "web-route", ExtraHTTPRouteRefs: []string{"missing", "web-route"}},
	}}
	got, err := r.unknownRouteFields(context.Background(), preview, []previewv1alpha1.ServiceOverride{{TargetService: "web"}, {TargetService: "api"}})
	if err != nil || len(got) != 1 || got[0] != "HTTPRoute web-route: spec.futureRouteField" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestHostEnvVars(t *testing.T) {
	ctx := context.Background()
	objs := []client.Object{
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: "staging"}, Data: map[string]string{"HOST": "users.staging.svc", "GONE": "users"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sec", Namespace: "staging"}, Data: map[string][]byte{"HOST": []byte("users:5000"), "URL": []byte("http://me:secret@users")}},
	}
	h := hostEnvResolver{
		client:     fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(objs...).Build(),
		namespace:  "staging",
		hosts:      map[string]string{"users": "users-pr-1"},
		configMaps: []previewv1alpha1.ConfigMapOverride{{Name: "cfg", RemoveKeys: []string{"GONE"}}},
	}
	for in, want := range map[string]string{
		"users": "users-pr-1", "users:80": "users-pr-1:80", "users.staging": "users-pr-1.staging",
		"users.staging.svc.cluster.local:80": "users-pr-1.staging.svc.cluster.local:80",
		"users.other.svc":                    "users.other.svc", "users-db": "users-db", "users.example.com": "users.example.com", "": "",
	} {
		if got, _ := h.rewriteHost(in); got != want {
			t.Errorf("rewriteHost(%q) = %q, want %q", in, got, want)
		}
	}

	cmRef := func(key string) *corev1.EnvVarSource {
		return &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}, Key: key}}
	}
	secRef := &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "sec"}, Key: "URL"}}
	envs := []corev1.EnvVar{{Name: "PLAIN", Value: "users"}, {Name: "FROM_CM", ValueFrom: cmRef("HOST")}, {Name: "REMOVED", ValueFrom: cmRef("GONE")}, {Name: "FROM_SECRET", ValueFrom: secRef}, {Name: "NOT_LISTED", Value: "users"}}
	envFrom := []corev1.EnvFromSource{{Prefix: "USERS_", SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "sec"}}}}
	got, err := h.apply(ctx, []string{"PLAIN", "FROM_CM", "REMOVED", "FROM_SECRET", "USERS_HOST", "MISSING"}, envs, envFrom)
	if err != nil {
		t.Fatal(err)
	}
	value := func(name string) string {
		i := slices.IndexFunc(got, func(e corev1.EnvVar) bool { return e.Name == name })
		if i < 0 {
			return "<absent>"
		}
		return got[i].Value
	}
	for name, want := range map[string]string{
		"PLAIN": "users-pr-1", "FROM_CM": "users-pr-1.staging.svc", "USERS_HOST": "users-pr-1:5000",
		"REMOVED": "", "FROM_SECRET": "", "NOT_LISTED": "users", "MISSING": "<absent>",
	} {
		if value(name) != want {
			t.Errorf("%s = %q, want %q", name, value(name), want)
		}
	}
	if envs[0].Value != "users" {
		t.Error("the baseline's own env was modified")
	}
}
