package controller

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestSkipRefusedServices(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	if err := f.c.Create(ctx, &previewv1alpha1.KladosPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "staging"},
		Spec:       previewv1alpha1.KladosPolicySpec{DeniedServices: []string{"core"}},
	}); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if p := f.preview(); p.Status.Phase != previewv1alpha1.PhaseFailed {
		t.Fatalf("default must fail the preview, got %s", p.Status.Phase)
	}

	p := f.preview()
	p.Spec.OnRefusedService = previewv1alpha1.RefusedServiceSkip
	p.Generation++
	if err := f.c.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	f.settle()
	f.expectRan("core is skipped, so its hooks must not run")
	p = f.preview()
	if len(p.Status.SkippedServices) != 1 || p.Status.SkippedServices[0].TargetService != "core" || p.Status.SkippedServices[0].Reason != "ServiceNotAllowed" {
		t.Fatalf("skipped = %+v", p.Status.SkippedServices)
	}
	if len(p.Status.Services) != 1 || p.Status.Services[0].TargetService != "web" || len(p.Spec.Services) != 2 {
		t.Fatalf("services = %+v, spec = %+v", p.Status.Services, p.Spec.Services)
	}
	f.delete()
	f.settle()
	f.expectRan("teardown of a service that never ran")
}

func TestAllServicesRefusedFailsThePreview(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	if err := f.c.Create(ctx, &previewv1alpha1.KladosPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "staging"},
		Spec:       previewv1alpha1.KladosPolicySpec{AllowedServices: []string{"other"}},
	}); err != nil {
		t.Fatal(err)
	}
	p := f.preview()
	p.Spec.OnRefusedService = previewv1alpha1.RefusedServiceSkip
	if err := f.c.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	f.settle()
	if p := f.preview(); p.Status.Phase != previewv1alpha1.PhaseFailed || condition(p, "Ready").Reason != "AllServicesSkipped" {
		t.Fatalf("got %s %+v", p.Status.Phase, condition(p, "Ready"))
	}
}

func TestSkipRefusedMemberOfMultiWorkloadProfile(t *testing.T) {
	ctx := context.Background()
	f := newHookFixture(t)
	// Put both "web" and "core" in one shared multi-workload ServiceProfile.
	prof := &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "staging"},
		Spec: previewv1alpha1.ServiceProfileSpec{
			AllowedImageRegistries: []string{"ghcr.io/org/"},
			Workloads: []previewv1alpha1.ServiceProfileWorkload{
				{TargetService: "web"},
				{TargetService: "core"},
			},
		},
	}
	if err := f.c.Create(ctx, prof); err != nil {
		t.Fatal(err)
	}
	// Remove individual "core" profile created by fixture so both workloads belong uniquely to "app".
	_ = f.c.Delete(ctx, &previewv1alpha1.ServiceProfile{ObjectMeta: metav1.ObjectMeta{Name: "core", Namespace: "staging"}})

	p := f.preview()
	p.Spec.OnRefusedService = previewv1alpha1.RefusedServiceSkip
	p.Spec.Services = []previewv1alpha1.ServiceOverride{
		{TargetService: "web", Image: "ghcr.io/org/web:2"},
		{TargetService: "core", Image: "evil.io/core:1"},
	}
	p.Generation++
	if err := f.c.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	f.settle()
	p = f.preview()
	if p.Status.Phase == previewv1alpha1.PhaseFailed {
		t.Fatalf("unexpected Failed phase: %+v", p.Status.Conditions)
	}
	if len(p.Status.SkippedServices) != 1 || p.Status.SkippedServices[0].TargetService != "core" || p.Status.SkippedServices[0].Reason != "ImageNotAllowed" {
		t.Fatalf("expected core in skippedServices (ImageNotAllowed), got %+v", p.Status.SkippedServices)
	}
	if len(p.Status.Services) != 1 || p.Status.Services[0].TargetService != "web" {
		t.Fatalf("skipped sibling core must not be deployed, got services=%+v", p.Status.Services)
	}
}

func TestNewWorkloadProfile(t *testing.T) {
	ctx := context.Background()
	tmpl := &previewv1alpha1.ServiceProfile{
		ObjectMeta: metav1.ObjectMeta{Name: "new-service", Namespace: "staging"},
		Spec: previewv1alpha1.ServiceProfileSpec{Workloads: []previewv1alpha1.ServiceProfileWorkload{{
			TargetService: "template", ServiceName: "template-svc",
			EnvOverrides: []previewv1alpha1.EnvVarOverride{{Name: "PREVIEW", Value: "yes"}},
		}}},
	}
	policy := &previewv1alpha1.KladosPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "staging"},
		Spec:       previewv1alpha1.KladosPolicySpec{RequireServiceProfile: true, NewWorkloadProfile: "new-service"},
	}
	existing := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "existing", Namespace: "staging"}}
	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects(tmpl, policy, existing).Build()

	resolve := func(target string, kind previewv1alpha1.WorkloadKind) (*ResolvedPreview, string) {
		p := &previewv1alpha1.PreviewEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
			Spec: previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: "staging", Services: []previewv1alpha1.ServiceOverride{{
				TargetService: target, WorkloadKind: kind,
				Manifest: &previewv1alpha1.ServiceManifestOverride{CreateIfMissing: true, PodTemplate: &corev1.PodTemplateSpec{}},
			}}},
		}
		resolved, reason, err := resolvePreviewWithProfiles(ctx, c, p)
		if err == nil {
			reason, _ = (&PolicyConfig{}).ValidateResolved(ctx, c, p, resolved)
		}
		return resolved, reason
	}

	resolved, reason := resolve("brand-new", "")
	if reason != "" || len(resolved.Services) != 1 {
		t.Fatalf("reason %q, resolved %+v", reason, resolved)
	}
	if svc := resolved.Services[0]; svc.TargetService != "brand-new" || svc.ServiceName != "" || len(svc.EnvOverrides) != 1 {
		t.Fatalf("got %+v", svc)
	}
	for _, kind := range []previewv1alpha1.WorkloadKind{"", previewv1alpha1.WorkloadKindStatefulSet} {
		if _, reason := resolve("existing", kind); reason != "ServiceProfileRequired" {
			t.Fatalf("a workload with a baseline (kind %q) needs its own profile, got %q", kind, reason)
		}
	}
}

func TestImageEnvVars(t *testing.T) {
	ctx := context.Background()
	policy := &previewv1alpha1.KladosPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "staging"},
		Spec:       previewv1alpha1.KladosPolicySpec{AllowedImageRegistries: []string{"ghcr.io/org"}, ImageEnvVars: []string{"SANDBOX_IMAGE"}},
	}
	c := fake.NewClientBuilder().WithScheme(buildTestScheme(t)).WithObjects([]client.Object{policy}...).Build()
	env := func(value string) []previewv1alpha1.EnvVarOverride {
		return []previewv1alpha1.EnvVarOverride{{Name: "SANDBOX_IMAGE", Value: value}}
	}
	patch := func(raw string) *previewv1alpha1.ServiceManifestOverride {
		return &previewv1alpha1.ServiceManifestOverride{PodSpecPatch: &runtime.RawExtension{Raw: []byte(raw)}}
	}
	for name, tc := range map[string]struct {
		svc    previewv1alpha1.ServiceOverride
		denied bool
	}{
		"allowed":         {previewv1alpha1.ServiceOverride{EnvOverrides: env("ghcr.io/org/sandbox:1")}, false},
		"removed":         {previewv1alpha1.ServiceOverride{EnvOverrides: []previewv1alpha1.EnvVarOverride{{Name: "SANDBOX_IMAGE", Remove: true}}}, false},
		"other variable":  {previewv1alpha1.ServiceOverride{EnvOverrides: []previewv1alpha1.EnvVarOverride{{Name: "MODE", Value: "docker.io/x"}}}, false},
		"env":             {previewv1alpha1.ServiceOverride{EnvOverrides: env("docker.io/evil")}, true},
		"container env":   {previewv1alpha1.ServiceOverride{Containers: []previewv1alpha1.ContainerOverride{{Name: "app", EnvOverrides: env("docker.io/evil")}}}, true},
		"manifest patch":  {previewv1alpha1.ServiceOverride{Manifest: patch(`{"containers":[{"name":"app","env":[{"name":"SANDBOX_IMAGE","value":"docker.io/evil"}]}]}`)}, true},
		"configmap key":   {previewv1alpha1.ServiceOverride{ConfigMapOverrides: []previewv1alpha1.ConfigMapOverride{{Name: "cfg", Data: map[string]string{"SANDBOX_IMAGE": "docker.io/evil"}}}}, true},
		"value reference": {previewv1alpha1.ServiceOverride{Manifest: patch(`{"containers":[{"name":"app","env":[{"name":"SANDBOX_IMAGE","valueFrom":{"configMapKeyRef":{"name":"cfg","key":"x"}}}]}]}`)}, true},
	} {
		tc.svc.TargetService = "api"
		p := &previewv1alpha1.PreviewEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
			Spec:       previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: "staging", Services: []previewv1alpha1.ServiceOverride{tc.svc}},
		}
		reason, err := (&PolicyConfig{}).Validate(ctx, c, p)
		if denied := err != nil; denied != tc.denied || (denied && (reason != "ImageNotAllowed" || !strings.Contains(err.Error(), "SANDBOX_IMAGE"))) {
			t.Errorf("%s: reason %q err %v", name, reason, err)
		}
	}
}
