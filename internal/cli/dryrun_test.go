package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestDryRunPreview(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = previewv1alpha1.AddToScheme(scheme)
	key := types.NamespacedName{Namespace: "staging", Name: "pr-1"}
	forbidden := false
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "staging"}, Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "reg.io/web:1"}}}},
		}},
		&previewv1alpha1.KladosPolicy{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "staging"}, Spec: previewv1alpha1.KladosPolicySpec{
			AllowedImageRegistries: []string{"reg.io/"}, DeniedServices: []string{"billing"},
		}},
	).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*previewv1alpha1.KladosPolicyList); ok && forbidden {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "kladospolicies"}, "", nil)
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()
	run := func(skip bool, services ...previewv1alpha1.ServiceOverride) (string, error) {
		spec := previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: "staging", TTL: "1h", Services: services}
		if skip {
			spec.OnRefusedService = previewv1alpha1.RefusedServiceSkip
		}
		var out bytes.Buffer
		err := dryRunPreview(ctx, &out, c, key, spec, nil, false)
		return out.String(), err
	}
	web := previewv1alpha1.ServiceOverride{TargetService: "web", Image: "reg.io/web:2"}
	billing := previewv1alpha1.ServiceOverride{TargetService: "billing"}

	if out, err := run(false, web); err != nil || !strings.Contains(out, "no problem found") {
		t.Fatalf("out %q, err %v", out, err)
	}
	if err := c.Get(ctx, key, &previewv1alpha1.PreviewEnvironment{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a dry run must not create the preview: %v", err)
	}
	for want, svc := range map[string]previewv1alpha1.ServiceOverride{
		"ImageNotAllowed":   {TargetService: "web", Image: "evil.io/web:2"},
		"ServiceNotAllowed": billing,
		"BaselineNotFound":  {TargetService: "wbe"},
	} {
		if _, err := run(false, svc); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %s, got %v", want, err)
		}
	}
	if out, err := run(true, web, billing); err != nil || !strings.Contains(out, "Skipped service: billing") {
		t.Errorf("out %q, err %v", out, err)
	}
	forbidden = true
	if out, err := run(false, web); err != nil || !strings.Contains(out, "with your permissions") {
		t.Errorf("out %q, err %v", out, err)
	}
	forbidden = false

	// Invalid TTL and unisolated manifest hooks must be caught by Precheck.
	var out bytes.Buffer
	badTTLSpec := previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: "staging", TTL: "not-a-duration", Services: []previewv1alpha1.ServiceOverride{web}}
	if err := dryRunPreview(ctx, &out, c, key, badTTLSpec, nil, false); err == nil || !strings.Contains(err.Error(), "InvalidTTL") {
		t.Errorf("expected InvalidTTL error, got %v", err)
	}
	out.Reset()
	unisolatedHookSpec := previewv1alpha1.PreviewEnvironmentSpec{
		BaseNamespace: "staging",
		TTL:           "1h",
		Services:      []previewv1alpha1.ServiceOverride{web},
		Hooks: &previewv1alpha1.HooksSpec{
			PreProvision: []previewv1alpha1.HookJobSpec{{Name: "migrate", Image: "reg.io/app:1", FromManifest: true}},
		},
	}
	if err := dryRunPreview(ctx, &out, c, key, unisolatedHookSpec, nil, false); err == nil || !strings.Contains(err.Error(), "HookNotIsolated") {
		t.Errorf("expected HookNotIsolated error, got %v", err)
	}

	// A Forbidden error on one baseline lookup must not swallow a real BaselineNotFound on another.
	partialClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "staging"}, Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "reg.io/web:1"}}}},
		}},
	).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, k client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*appsv1.Deployment); ok && k.Name == "secret-svc" {
				return apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, k.Name, nil)
			}
			return c.Get(ctx, k, obj, opts...)
		},
	}).Build()
	out.Reset()
	mixedSpec := previewv1alpha1.PreviewEnvironmentSpec{
		BaseNamespace: "staging",
		TTL:           "1h",
		Services: []previewv1alpha1.ServiceOverride{
			{TargetService: "secret-svc"},
			{TargetService: "missing-svc"},
		},
	}
	if err := dryRunPreview(ctx, &out, partialClient, key, mixedSpec, nil, false); err == nil || !strings.Contains(err.Error(), "BaselineNotFound") {
		t.Errorf("expected BaselineNotFound to survive alongside Forbidden warning, out=%q err=%v", out.String(), err)
	}
}
