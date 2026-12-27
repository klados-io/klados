package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// previewLevelReasons are refusals and errors that skipping one service does not solve.
var previewLevelReasons = map[string]struct{}{
	"PolicyError":            {},
	"ProfileError":           {},
	"QuotaExceeded":          {},
	"TTLPolicyViolation":     {},
	"CrossNamespaceDenied":   {},
	"ImageAllowlistRequired": {},
}

// skipRefusedServices implements onRefusedService "Skip": it checks every service on its own and removes
// the refused ones from the in-memory spec. The caller still validates the preview that is left.
func (r *PreviewEnvironmentReconciler) skipRefusedServices(ctx context.Context, preview *previewv1alpha1.PreviewEnvironment) {
	previous := preview.Status.SkippedServices
	preview.Status.SkippedServices = nil
	if preview.Spec.OnRefusedService != previewv1alpha1.RefusedServiceSkip {
		return
	}
	var kept []previewv1alpha1.ServiceOverride
	for _, svc := range preview.EffectiveServices() {
		trial := preview.DeepCopy()
		trial.Spec = previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: preview.Spec.BaseNamespace,
			TTL:           preview.Spec.TTL,
			Services:      []previewv1alpha1.ServiceOverride{*svc.DeepCopy()},
		}
		resolved, reason, err := resolvePreviewWithProfiles(ctx, r.Client, trial)
		if err == nil {
			reason, err = r.Policy.ValidateResolved(ctx, r.Client, trial, resolved)
		}
		if _, wholePreview := previewLevelReasons[reason]; err == nil || wholePreview {
			kept = append(kept, svc)
			continue
		}
		skipped := previewv1alpha1.SkippedService{TargetService: svc.TargetService, Reason: reason, Message: err.Error()}
		preview.Status.SkippedServices = append(preview.Status.SkippedServices, skipped)
		if !slices.Contains(previous, skipped) {
			r.recordEvent(preview, corev1.EventTypeWarning, "ServiceSkipped", fmt.Sprintf("%s: %s", svc.TargetService, skipped.Message))
		}
	}
	if len(preview.Status.SkippedServices) > 0 {
		preview.Spec.Services = kept
		preview.Spec.TargetService = ""
	}
}

// dropSkippedServices removes services that never ran, so teardown does not run their cleanup hooks.
func dropSkippedServices(preview *previewv1alpha1.PreviewEnvironment) {
	for _, skipped := range preview.Status.SkippedServices {
		preview.Spec.Services = slices.DeleteFunc(preview.EffectiveServices(), func(svc previewv1alpha1.ServiceOverride) bool {
			return svc.TargetService == skipped.TargetService
		})
		preview.Spec.TargetService = ""
	}
}

// excludeSkippedResolvedServices keeps skipped services out of resolved.Services even when a sibling
// workload pulled in their shared multi-workload ServiceProfile.
func excludeSkippedResolvedServices(resolved *ResolvedPreview, skipped []previewv1alpha1.SkippedService) {
	if resolved == nil || len(skipped) == 0 {
		return
	}
	skipSet := make(map[string]struct{}, len(skipped))
	for _, s := range skipped {
		skipSet[s.TargetService] = struct{}{}
	}
	resolved.Services = slices.DeleteFunc(resolved.Services, func(svc previewv1alpha1.ServiceOverride) bool {
		_, skip := skipSet[svc.TargetService]
		return skip
	})
}

// newWorkloadProfileFor returns the name of the policy's newWorkloadProfile when svc is a workload that
// has no baseline. A workload that exists always needs a profile of its own.
func newWorkloadProfileFor(ctx context.Context, c client.Client, preview *previewv1alpha1.PreviewEnvironment, svc previewv1alpha1.ServiceOverride) (string, error) {
	if svc.ProfileRef != "" || svc.Manifest == nil || !svc.Manifest.CreateIfMissing {
		return "", nil
	}
	specs, err := listPolicySpecs(ctx, c, preview)
	if err != nil {
		return "", err
	}
	name := ""
	for _, spec := range specs {
		if spec.NewWorkloadProfile != "" {
			name = spec.NewWorkloadProfile // namespaced policies come last and win
		}
	}
	if name == "" {
		return "", nil
	}
	// Look for both kinds: svc.workloadKind comes from the caller and may name the wrong one.
	key := types.NamespacedName{Namespace: preview.Spec.BaseNamespace, Name: svc.TargetService}
	for _, baseline := range []client.Object{&appsv1.Deployment{}, &appsv1.StatefulSet{}} {
		if err := c.Get(ctx, key, baseline); !apierrors.IsNotFound(err) {
			return "", err
		}
	}
	return name, nil
}

// newWorkloadEntry turns the first workload of a newWorkloadProfile into the entry for targetService.
func newWorkloadEntry(profile *previewv1alpha1.ServiceProfile, targetService string) previewv1alpha1.ServiceProfileWorkload {
	var entry previewv1alpha1.ServiceProfileWorkload
	if len(profile.Spec.Workloads) > 0 {
		profile.Spec.Workloads[0].DeepCopyInto(&entry)
	}
	entry.TargetService = targetService
	// These name one specific workload and cannot apply to an arbitrary new one.
	entry.WorkloadKind, entry.ServiceName, entry.ContainerName, entry.HTTPRouteRef, entry.SubdomainPrefix = "", "", "", "", ""
	return entry
}

// validateImageEnvVars checks caller values of environment variables that hold an image. It walks the
// whole spec, so env lists in manifests and keys of ConfigMap and Secret overrides are covered too.
func validateImageEnvVars(preview *previewv1alpha1.PreviewEnvironment, names []string, checker *PolicyConfig) error {
	if len(names) == 0 || len(checker.AllowedImageRegistries) == 0 {
		return nil
	}
	raw, err := json.Marshal(preview.Spec)
	if err != nil {
		return err
	}
	var spec any
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	check := func(name string, value any) error {
		if s, ok := value.(string); ok && strings.TrimSpace(s) != "" && !checker.isImageAllowed(s) {
			return fmt.Errorf("%s=%q is not in allowed registries %v", name, s, checker.AllowedImageRegistries)
		}
		return nil
	}
	var walk func(node any) error
	walk = func(node any) error {
		switch n := node.(type) {
		case []any:
			for _, item := range n {
				if err := walk(item); err != nil {
					return err
				}
			}
		case map[string]any:
			if name, _ := n["name"].(string); slices.Contains(names, name) {
				if n["valueFrom"] != nil {
					return fmt.Errorf("%s holds an image and must be a plain value, not valueFrom", name)
				}
				if err := check(name, n["value"]); err != nil {
					return err
				}
			}
			for key, item := range n {
				if slices.Contains(names, key) {
					if err := check(key, item); err != nil {
						return err
					}
				}
				if err := walk(item); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(spec)
}
