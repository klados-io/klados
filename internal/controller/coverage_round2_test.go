package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestWorkloadAndRoutingAndProfile_RemainingBehavioralBranches(t *testing.T) {
	ctx := context.Background()
	scheme := buildTestScheme(t)
	ns := "staging"

	preview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-r2", Namespace: ns, UID: types.UID("uid-r2")},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: ns,
			TargetService: "api",
			Image:         "ghcr.io/org/api:pr",
		},
	}

	// 1) buildPreviewPodTemplate: empty containers error, missing ContainerName error, matching ContainerName
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	arts := newWorkloadArtifacts()
	if _, err := buildPreviewPodTemplate(ctx, c, scheme, preview, previewv1alpha1.ServiceOverride{TargetService: "api", Image: "img:1"}, corev1.PodTemplateSpec{}, nil, nil, nil, nil, arts); err == nil {
		t.Fatal("expected error for baseline workload with no containers")
	}
	baseTmpl := corev1.PodTemplateSpec{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "sidecar", Image: "sc:1"}, {Name: "main", Image: "app:base"}},
		},
	}
	if _, err := buildPreviewPodTemplate(ctx, c, scheme, preview, previewv1alpha1.ServiceOverride{TargetService: "api", Image: "img:1", ContainerName: "missing"}, baseTmpl, nil, nil, nil, nil, arts); err == nil {
		t.Fatal("expected error for missing ContainerName")
	}
	gotTmpl, err := buildPreviewPodTemplate(ctx, c, scheme, preview, previewv1alpha1.ServiceOverride{TargetService: "api", Image: "img:pr", ContainerName: "main"}, baseTmpl, nil, nil, nil, nil, arts)
	if err != nil || gotTmpl.Spec.Containers[1].Image != "img:pr" {
		t.Fatalf("explicit ContainerName swap failed: err=%v containers=%+v", err, gotTmpl.Spec.Containers)
	}

	// 2) reconcileNetworkPolicies: peer NetworkPolicy with Egress To PodSelector matching baseline pod labels
	egressNP := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "caller-to-api", Namespace: ns},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "frontend"}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress: []networkingv1.NetworkPolicyEgressRule{
				{
					To: []networkingv1.NetworkPolicyPeer{
						{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}},
					},
				},
			},
		},
	}
	npClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(egressNP).Build()
	if err := reconcileNetworkPolicies(ctx, npClient, scheme, preview, previewv1alpha1.ServiceOverride{TargetService: "api", Image: "img:1"}, map[string]string{"app": "api"}, arts); err != nil {
		t.Fatalf("reconcileNetworkPolicies egress peer failed: %v", err)
	}
	npList := &networkingv1.NetworkPolicyList{}
	_ = npClient.List(ctx, npList)
	var peerClone *networkingv1.NetworkPolicy
	for i := range npList.Items {
		if strings.Contains(npList.Items[i].Name, "peer") {
			peerClone = &npList.Items[i]
			break
		}
	}
	if peerClone == nil || len(peerClone.Spec.Egress) != 1 || len(peerClone.Spec.Egress[0].To) != 1 ||
		peerClone.Spec.Egress[0].To[0].PodSelector.MatchLabels["klados.io/environment"] != "pr-r2" ||
		peerClone.Spec.Egress[0].To[0].PodSelector.MatchLabels["klados.io/service"] != "api" {
		t.Fatalf("cloned peer egress NetworkPolicy did not target preview pod selector: %+v", peerClone)
	}

	// 3) mergeServiceWithProfileWorkload with locked=false (caller overrides take precedence over profile)
	mergedUnlocked := mergeServiceWithProfileWorkload(
		previewv1alpha1.ServiceOverride{
			TargetService: "api",
			Image:         "img:caller",
			EnvOverrides:  []previewv1alpha1.EnvVarOverride{{Name: "K", Value: "caller"}},
		},
		previewv1alpha1.ServiceProfileWorkload{
			TargetService: "api",
			EnvOverrides:  []previewv1alpha1.EnvVarOverride{{Name: "K", Value: "profile"}},
		},
		false,
	)
	if len(mergedUnlocked.EnvOverrides) != 2 || mergedUnlocked.EnvOverrides[1].Value != "caller" {
		t.Fatalf("unlocked profile merge should put caller last, got %+v", mergedUnlocked.EnvOverrides)
	}

	// 4) reconcileAllRouting: header-only mode with BaseDomain sets PreviewURL + buildSubdomainRules filters unrelated backends
	port80 := gatewayv1.PortNumber(80)
	baseRoute := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{Name: "api-route", Namespace: ns},
		Spec: gatewayv1.HTTPRouteSpec{
			CommonRouteSpec: gatewayv1.CommonRouteSpec{ParentRefs: []gatewayv1.ParentReference{{Name: "gw"}}},
			Rules: []gatewayv1.HTTPRouteRule{
				{
					BackendRefs: []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "api", Port: &port80}}}},
				},
				{
					BackendRefs: []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{BackendObjectReference: gatewayv1.BackendObjectReference{Name: "other-svc", Port: &port80}}}},
				},
			},
		},
	}
	hdrPreview := preview.DeepCopy()
	hdrPreview.Spec.Routing = &previewv1alpha1.RoutingSpec{
		Mode:         previewv1alpha1.RoutingModeHeader,
		HTTPRouteRef: "api-route",
		BaseDomain:   "staging.example.com",
	}
	rtClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(baseRoute).Build()
	svcs := []previewv1alpha1.ServiceOverride{{TargetService: "api", Image: "img:1", HTTPRouteRef: "api-route"}}
	baseSvcs := map[string]*corev1.Service{"api": {ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: ns}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}}}}
	res, err := reconcileAllRouting(ctx, rtClient, scheme, hdrPreview, svcs, baseSvcs)
	if err != nil || res["api"].PreviewURL != "https://staging.example.com" {
		t.Fatalf("header-only BaseDomain routing = %+v err=%v", res, err)
	}
	subRules := buildSubdomainRules(baseRoute.Spec.Rules, ns, map[string]string{"api": "api-pr-r2"}, "klados-preview=tok-r2", baseSvcs, svcs)
	if len(subRules) != 2 {
		t.Fatalf("expected buildSubdomainRules to preserve both rules (swapped + unswapped baseline), got %d", len(subRules))
	}
	if string(subRules[0].BackendRefs[0].Name) != "api-pr-r2" || string(subRules[1].BackendRefs[0].Name) != "other-svc" {
		t.Fatalf("expected swapped backend rewritten and unswapped preserved, got %q and %q",
			subRules[0].BackendRefs[0].Name, subRules[1].BackendRefs[0].Name)
	}
	for i, r := range subRules {
		if len(r.Filters) != 1 || r.Filters[0].Type != gatewayv1.HTTPRouteFilterRequestHeaderModifier ||
			len(r.Filters[0].RequestHeaderModifier.Set) != 1 ||
			r.Filters[0].RequestHeaderModifier.Set[0].Name != "baggage" ||
			r.Filters[0].RequestHeaderModifier.Set[0].Value != "klados-preview=tok-r2" {
			t.Fatalf("rule %d missing baggage RequestHeaderModifier filter: %+v", i, r.Filters)
		}
	}

	// Verify applyBaggageHeaderFilter merges cleanly with existing RequestHeaderModifier.
	existingModRule := gatewayv1.HTTPRouteRule{
		Filters: []gatewayv1.HTTPRouteFilter{
			{
				Type: gatewayv1.HTTPRouteFilterRequestHeaderModifier,
				RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{
					Set:    []gatewayv1.HTTPHeader{{Name: "X-Tenant-Id", Value: "acme"}, {Name: "Baggage", Value: "old=1"}},
					Add:    []gatewayv1.HTTPHeader{{Name: "baggage", Value: "dup=1"}, {Name: "X-Trace", Value: "1"}},
					Remove: []string{"baggage", "X-Internal"},
				},
			},
		},
	}
	applyBaggageHeaderFilter(&existingModRule, "klados-preview=tok-new")
	mod := existingModRule.Filters[0].RequestHeaderModifier
	if len(existingModRule.Filters) != 1 || len(mod.Set) != 2 || mod.Set[0].Name != "X-Tenant-Id" || mod.Set[1].Value != "klados-preview=tok-new" {
		t.Fatalf("unexpected merged Set headers: %+v", mod.Set)
	}
	if len(mod.Add) != 1 || mod.Add[0].Name != "X-Trace" {
		t.Fatalf("expected baggage stripped from Add: %+v", mod.Add)
	}
	if len(mod.Remove) != 1 || mod.Remove[0] != "X-Internal" {
		t.Fatalf("expected baggage stripped from Remove: %+v", mod.Remove)
	}
}

func TestReconciler_ErrorPathsConflictsAndTeardown(t *testing.T) {
	ctx := context.Background()
	scheme := buildTestScheme(t)
	ns := "staging"
	replicas := int32(1)

	baseDeploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: ns},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "api", Image: "ghcr.io/org/api:base"}}},
			},
		},
	}
	baseSvc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: ns},
		Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "api"}, Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt(8080)}}},
	}

	// 1) reconcileDelete: postTeardown hook failure (ContinueOnFailure=false)
	delNow := metav1.NewTime(time.Now().UTC().Add(-10 * time.Minute))
	deletingPrev := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "pr-del",
			Namespace:         ns,
			Finalizers:        []string{FinalizerName},
			DeletionTimestamp: &delNow,
		},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: ns,
			TargetService: "api",
			Image:         "ghcr.io/org/api:pr",
			Hooks: &previewv1alpha1.HooksSpec{
				PostTeardown: []previewv1alpha1.HookJobSpec{
					{Name: "cleanup", Image: "img:h"},
				},
			},
		},
	}
	failedPostJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: hookJobName("post", "pr-del", "cleanup", 0, "Once"), Namespace: ns},
		Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}},
	}
	cDel := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&previewv1alpha1.PreviewEnvironment{}).
		WithObjects(deletingPrev, failedPostJob).Build()
	recDel := &PreviewEnvironmentReconciler{Client: cDel, Scheme: scheme, Recorder: record.NewFakeRecorder(20)}
	if _, err := recDel.reconcileDelete(ctx, deletingPrev.DeepCopy()); err == nil || !strings.Contains(err.Error(), "postTeardown hooks") {
		t.Fatalf("expected postTeardown hook failure error, got %v", err)
	}

	// 2) Conflict & error injection via controller-runtime interceptor (verifies conflict requeues on Deployment/Service/Secret)
	conflictErr := apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "api-pr-c", errors.New("conflict"))
	cConflict := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&previewv1alpha1.PreviewEnvironment{}).
		WithObjects(baseDeploy, baseSvc, &previewv1alpha1.PreviewEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "pr-c", Namespace: ns, Finalizers: []string{FinalizerName}, Annotations: map[string]string{AnnotationHeaderToken: "tok3"}},
			Spec:       previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: ns, TargetService: "api", Image: "ghcr.io/org/api:pr"},
		}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*appsv1.Deployment); ok {
					return conflictErr
				}
				return cl.Create(ctx, obj, opts...)
			},
		}).Build()
	recConf := &PreviewEnvironmentReconciler{Client: cConflict, Scheme: scheme, Recorder: record.NewFakeRecorder(10)}
	if _, err := recConf.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "pr-c"}}); !apierrors.IsConflict(err) {
		t.Fatalf("expected conflict error propagated for requeue, got %v", err)
	}

	// Non-conflict error on Deployment creation marks preview Failed
	cErr := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&previewv1alpha1.PreviewEnvironment{}).
		WithObjects(baseDeploy, baseSvc, &previewv1alpha1.PreviewEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "pr-err", Namespace: ns, Finalizers: []string{FinalizerName}, Annotations: map[string]string{AnnotationHeaderToken: "tok4"}},
			Spec:       previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: ns, TargetService: "api", Image: "ghcr.io/org/api:pr"},
		}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if _, ok := obj.(*appsv1.Deployment); ok {
					return errors.New("apiserver boom")
				}
				return cl.Create(ctx, obj, opts...)
			},
		}).Build()
	recErr := &PreviewEnvironmentReconciler{Client: cErr, Scheme: scheme, Recorder: record.NewFakeRecorder(10)}
	if _, err := recErr.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: "pr-err"}}); err != nil {
		t.Fatalf("expected failPreview to swallow non-conflict workload error and record Failed, got %v", err)
	}
	failedCur := &previewv1alpha1.PreviewEnvironment{}
	_ = cErr.Get(ctx, types.NamespacedName{Namespace: ns, Name: "pr-err"}, failedCur)
	if failedCur.Status.Phase != previewv1alpha1.PhaseFailed || !strings.Contains(failedCur.Status.Conditions[len(failedCur.Status.Conditions)-1].Message, "apiserver boom") {
		t.Fatalf("expected Failed phase with boom message, got %+v", failedCur.Status)
	}
}
