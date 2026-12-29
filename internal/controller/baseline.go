package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const componentBaseline = "baseline"

// pinnedBaseline is what a ControllerRevision stores for spec.pinBaseline. A ControllerRevision is
// immutable, and the built-in "edit" role cannot write it, unlike a ConfigMap: whoever changes a pinned
// workload decides what the operator runs.
type pinnedBaseline struct {
	Kind        previewv1alpha1.WorkloadKind `json:"kind"`
	Annotations map[string]string            `json:"annotations,omitempty"`
	Template    corev1.PodTemplateSpec       `json:"template"`
	StatefulSet *appsv1.StatefulSet          `json:"statefulSet,omitempty"`
	// UnknownFields are the fields the copy lacks, so later reconciles still report them.
	UnknownFields []string `json:"unknownFields,omitempty"`
}

// reader bypasses the informer cache when the manager provides an uncached reader.
func (r *PreviewEnvironmentReconciler) reader() client.Reader {
	if r.APIReader != nil {
		return r.APIReader
	}
	return r.Client
}

func pinnedBaselineName(previewName, targetService string) string {
	return safeResourceName("prev", previewName, targetService, componentBaseline)
}

// loadPinnedBaseline returns nil when the service has not been pinned yet.
func (r *PreviewEnvironmentReconciler) loadPinnedBaseline(ctx context.Context, preview *previewv1alpha1.PreviewEnvironment, svc previewv1alpha1.ServiceOverride) (*baselineWorkload, []string, error) {
	rev := &appsv1.ControllerRevision{}
	key := types.NamespacedName{Namespace: preview.Spec.BaseNamespace, Name: pinnedBaselineName(preview.Name, svc.TargetService)}
	if err := r.reader().Get(ctx, key, rev); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("get pinned baseline %s: %w", key, err)
	}
	if err := assertOwnedByPreview("ControllerRevision", rev, preview.Name); err != nil {
		return nil, nil, err
	}
	var pinned pinnedBaseline
	if err := json.Unmarshal(rev.Data.Raw, &pinned); err != nil {
		return nil, nil, fmt.Errorf("read pinned baseline %s: %w", key, err)
	}
	return &baselineWorkload{
		Kind:        pinned.Kind,
		Name:        svc.TargetService,
		Annotations: pinned.Annotations,
		Template:    pinned.Template,
		StatefulSet: pinned.StatefulSet,
	}, pinned.UnknownFields, nil
}

func (r *PreviewEnvironmentReconciler) pinBaseline(ctx context.Context, preview *previewv1alpha1.PreviewEnvironment, svc previewv1alpha1.ServiceOverride, bw *baselineWorkload, unknownFields []string) error {
	pinned := pinnedBaseline{Kind: bw.Kind, Annotations: bw.Annotations, Template: bw.Template, UnknownFields: unknownFields}
	if bw.StatefulSet != nil {
		pinned.StatefulSet = bw.StatefulSet.DeepCopy()
		pinned.StatefulSet.ManagedFields = nil
		pinned.StatefulSet.Status = appsv1.StatefulSetStatus{}
	}
	raw, err := json.Marshal(pinned)
	if err != nil {
		return err
	}
	labels := previewManagedLabels(preview.Name, svc.TargetService)
	labels["klados.io/component"] = componentBaseline
	rev := &appsv1.ControllerRevision{
		ObjectMeta: metav1.ObjectMeta{
			Name:      pinnedBaselineName(preview.Name, svc.TargetService),
			Namespace: preview.Spec.BaseNamespace,
			Labels:    labels,
		},
		Data:     runtime.RawExtension{Raw: raw},
		Revision: 1,
	}
	setOwnerRefIfSameNamespace(preview, rev, r.Scheme)
	if err := r.Create(ctx, rev); err != nil {
		return fmt.Errorf("pin baseline of %s: %w", svc.TargetService, err)
	}
	return nil
}

// prunePinnedBaselines deletes the pins of services that are not in keep.
func (r *PreviewEnvironmentReconciler) prunePinnedBaselines(ctx context.Context, preview *previewv1alpha1.PreviewEnvironment, keep []previewv1alpha1.ServiceOverride) error {
	labels := previewEnvLabels(preview.Name)
	labels["klados.io/component"] = componentBaseline
	revs := &appsv1.ControllerRevisionList{}
	if err := r.reader().List(ctx, revs, client.InNamespace(preview.Spec.BaseNamespace), client.MatchingLabels(labels)); err != nil {
		if apierrors.IsForbidden(err) && !preview.Spec.PinBaseline {
			return nil // an operator role from before pinBaseline; nothing can be pinned
		}
		return fmt.Errorf("list pinned baselines: %w", err)
	}
	for i := range revs.Items {
		rev := &revs.Items[i]
		if slices.ContainsFunc(keep, func(svc previewv1alpha1.ServiceOverride) bool {
			return rev.Name == pinnedBaselineName(preview.Name, svc.TargetService)
		}) {
			continue
		}
		if err := r.Delete(ctx, rev); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete pinned baseline %s: %w", rev.Name, err)
		}
	}
	return nil
}

// unknownBaselineFields lists fields of a live baseline workload that this operator was not built with.
func (r *PreviewEnvironmentReconciler) unknownBaselineFields(ctx context.Context, ns string, bw *baselineWorkload) ([]string, error) {
	var typed runtime.Object = &appsv1.Deployment{}
	if bw.Kind == previewv1alpha1.WorkloadKindStatefulSet {
		typed = &appsv1.StatefulSet{}
	}
	return r.unknownFields(ctx, types.NamespacedName{Namespace: ns, Name: bw.Name}, appsv1.SchemeGroupVersion.WithKind(string(bw.Kind)), typed)
}

// unknownRouteFields does the same for the baseline HTTPRoutes that the preview copies.
func (r *PreviewEnvironmentReconciler) unknownRouteFields(ctx context.Context, preview *previewv1alpha1.PreviewEnvironment, services []previewv1alpha1.ServiceOverride) ([]string, error) {
	var refs []string
	baseRefs := map[string]struct{}{}
	for _, svc := range services {
		if ref := effectiveHTTPRouteRef(preview, svc); ref != "" {
			refs = append(refs, ref)
			baseRefs[ref] = struct{}{}
		}
	}
	var overrides map[string]previewv1alpha1.HTTPRouteOverride
	if preview.Spec.Routing != nil {
		refs = append(refs, preview.Spec.Routing.ExtraHTTPRouteRefs...)
		for _, ov := range preview.Spec.Routing.HTTPRouteOverrides {
			if ov.Name != "" {
				if overrides == nil {
					overrides = map[string]previewv1alpha1.HTTPRouteOverride{}
				}
				overrides[ov.Name] = ov
				refs = append(refs, ov.Name)
				baseRefs[ov.Name] = struct{}{}
			}
		}
	}
	if servesSubdomain(preview) && len(baseRefs) > 0 {
		all := &gatewayv1.HTTPRouteList{}
		if err := r.List(ctx, all, client.InNamespace(preview.Spec.BaseNamespace)); err != nil && !meta.IsNoMatchError(err) {
			return nil, fmt.Errorf("list baseline HTTPRoutes: %w", err)
		}
		var baselines []gatewayv1.HTTPRoute
		seen := map[string]bool{}
		for _, route := range all.Items {
			if _, ok := baseRefs[route.Name]; !ok {
				continue
			}
			seen[route.Name] = true
			if ov, hasOv := overrides[route.Name]; hasOv {
				route = *route.DeepCopy()
				if len(ov.Hostnames) > 0 {
					route.Spec.Hostnames = append([]gatewayv1.Hostname(nil), ov.Hostnames...)
				}
				if len(ov.ParentRefs) > 0 {
					route.Spec.ParentRefs = append([]gatewayv1.ParentReference(nil), ov.ParentRefs...)
				}
			}
			baselines = append(baselines, route)
		}
		for name, ov := range overrides {
			if !seen[name] && ov.CreateIfMissing {
				baselines = append(baselines, gatewayv1.HTTPRoute{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: preview.Spec.BaseNamespace},
					Spec: gatewayv1.HTTPRouteSpec{
						CommonRouteSpec: gatewayv1.CommonRouteSpec{ParentRefs: ov.ParentRefs},
						Hostnames:       ov.Hostnames,
					},
				})
			}
		}
		for _, sibling := range siblingRoutes(all.Items, preview.Spec.BaseNamespace, baselines) {
			refs = append(refs, sibling.Name)
		}
	}
	slices.Sort(refs)
	var out []string
	for _, ref := range slices.Compact(refs) {
		if ref == "" {
			continue
		}
		key := types.NamespacedName{Namespace: preview.Spec.BaseNamespace, Name: ref}
		fields, err := r.unknownFields(ctx, key, gatewayv1.SchemeGroupVersion.WithKind("HTTPRoute"), &gatewayv1.HTTPRoute{})
		if err != nil && !meta.IsNoMatchError(err) {
			return nil, fmt.Errorf("check HTTPRoute %s for unknown fields: %w", ref, err)
		}
		for _, field := range fields {
			out = append(out, "HTTPRoute "+ref+": "+field)
		}
	}
	return out, nil
}

// unknownFields compares a live object with its Go type. A copy made through the type drops the
// fields that the type lacks, without an error.
func (r *PreviewEnvironmentReconciler) unknownFields(ctx context.Context, key types.NamespacedName, gvk schema.GroupVersionKind, typed runtime.Object) ([]string, error) {
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(gvk)
	if err := r.reader().Get(ctx, key, live); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	err := runtime.DefaultUnstructuredConverter.FromUnstructuredWithValidation(live.Object, typed, true)
	strict, ok := runtime.AsStrictDecodingError(err)
	if !ok {
		return nil, err
	}
	var fields []string
	for _, e := range strict.Errors() {
		if field, found := strings.CutPrefix(e.Error(), "unknown field "); found && strings.HasPrefix(field, `"spec.`) {
			fields = append(fields, strings.Trim(field, `"`))
		}
	}
	return fields, nil
}

// hostEnvResolver points environment variables that hold nothing but a Service host at the preview's copy.
type hostEnvResolver struct {
	client     client.Client
	namespace  string
	hosts      map[string]string // baseline Service -> preview Service
	configMaps []previewv1alpha1.ConfigMapOverride
	secrets    []previewv1alpha1.SecretOverride
}

// rewriteHost rewrites "svc", "svc.ns" and "svc.ns.svc[.cluster.local]", each with an optional port.
func (h hostEnvResolver) rewriteHost(value string) (string, bool) {
	name, rest := value, ""
	if i := strings.IndexAny(value, ".:"); i >= 0 {
		name, rest = value[:i], value[i:]
	}
	previewHost, swapped := h.hosts[name]
	if !swapped {
		return value, false
	}
	suffix := `^(\.` + regexp.QuoteMeta(h.namespace) + `(\.svc(\.cluster\.local\.?)?)?)?(:[0-9]+)?$`
	if !regexp.MustCompile(suffix).MatchString(rest) {
		return value, false
	}
	return previewHost + rest, true
}

// configMapValue and secretValue return what a pod of the preview would read, so they apply the overrides.
func (h hostEnvResolver) configMapValue(ctx context.Context, name, key string) (string, bool, error) {
	for _, ov := range h.configMaps {
		if ov.Name != name {
			continue
		}
		if v, ok := ov.Data[key]; ok {
			return v, true, nil
		}
		if slices.Contains(ov.RemoveKeys, key) {
			return "", false, nil
		}
	}
	cm := &corev1.ConfigMap{}
	if err := h.client.Get(ctx, types.NamespacedName{Namespace: h.namespace, Name: name}, cm); err != nil {
		return "", false, client.IgnoreNotFound(err)
	}
	v, ok := cm.Data[key]
	return v, ok, nil
}

func (h hostEnvResolver) secretValue(ctx context.Context, name, key string) (string, bool, error) {
	for _, ov := range h.secrets {
		if v, ok := ov.Data[key]; ok && ov.Name == name {
			return v, true, nil
		}
	}
	sec := &corev1.Secret{}
	if err := h.client.Get(ctx, types.NamespacedName{Namespace: h.namespace, Name: name}, sec); err != nil {
		return "", false, client.IgnoreNotFound(err)
	}
	v, ok := sec.Data[key]
	return string(v), ok, nil
}

// lookup returns the value of a variable in one container, and whether it comes from a Secret.
func (h hostEnvResolver) lookup(ctx context.Context, name string, envs []corev1.EnvVar, envFrom []corev1.EnvFromSource) (value string, found, secret bool, err error) {
	if i := slices.IndexFunc(envs, func(e corev1.EnvVar) bool { return e.Name == name }); i >= 0 {
		switch src := envs[i].ValueFrom; {
		case src == nil:
			value, found = envs[i].Value, true
		case src.ConfigMapKeyRef != nil:
			value, found, err = h.configMapValue(ctx, src.ConfigMapKeyRef.Name, src.ConfigMapKeyRef.Key)
		case src.SecretKeyRef != nil:
			secret = true
			value, found, err = h.secretValue(ctx, src.SecretKeyRef.Name, src.SecretKeyRef.Key)
		}
		return value, found, secret, err
	}
	// The last source that has the key wins, as in the kubelet.
	for j := len(envFrom) - 1; j >= 0 && !found && err == nil; j-- {
		key, hasPrefix := strings.CutPrefix(name, envFrom[j].Prefix)
		switch {
		case !hasPrefix:
		case envFrom[j].ConfigMapRef != nil:
			secret = false
			value, found, err = h.configMapValue(ctx, envFrom[j].ConfigMapRef.Name, key)
		case envFrom[j].SecretRef != nil:
			secret = true
			value, found, err = h.secretValue(ctx, envFrom[j].SecretRef.Name, key)
		}
	}
	return value, found, secret, err
}

// apply rewrites the named variables of one container. A value from a ConfigMap or Secret is only
// replaced when it is a plain host, so nothing else from a Secret ends up in the pod spec.
func (h hostEnvResolver) apply(ctx context.Context, names []string, envs []corev1.EnvVar, envFrom []corev1.EnvFromSource) ([]corev1.EnvVar, error) {
	envs = slices.Clone(envs)
	for _, name := range names {
		value, found, _, err := h.lookup(ctx, name, envs, envFrom)
		if err != nil {
			return nil, fmt.Errorf("hostEnvVars %s: %w", name, err)
		}
		if host, ok := h.rewriteHost(value); found && ok {
			envs = upsertEnvVar(envs, corev1.EnvVar{Name: name, Value: host})
		}
	}
	return envs, nil
}
