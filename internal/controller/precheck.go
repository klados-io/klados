package controller

import (
	"context"
	"errors"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// Precheck runs the operator's checks on a preview without creating anything: ServiceProfiles, policies,
// the quota and whether every baseline exists. It cannot see limits set with operator flags. It returns
// the services that onRefusedService "Skip" leaves out.
func Precheck(ctx context.Context, c client.Client, preview *previewv1alpha1.PreviewEnvironment) ([]previewv1alpha1.SkippedService, error) {
	preview = preview.DeepCopy()
	// Only a policy can be checked here, and it can only forbid cross-namespace previews.
	r := &PreviewEnvironmentReconciler{Client: c, Policy: &PolicyConfig{AllowCrossNamespace: true}}
	if _, _, _, err := EvaluateTTL(preview, r.now()); err != nil {
		return nil, fmt.Errorf("InvalidTTL: %w", err)
	}
	if _, _, err := EvaluateIdleSleep(preview, r.now()); err != nil {
		return nil, fmt.Errorf("InvalidIdleSleepAfter: %w", err)
	}
	if _, err := preview.Spec.FailFast.EffectiveImagePullTimeout(); err != nil {
		return nil, fmt.Errorf("InvalidSpec: invalid failFast.imagePullTimeout: %w", err)
	}
	r.skipRefusedServices(ctx, preview)
	skipped := preview.Status.SkippedServices
	if len(skipped) > 0 && len(preview.Spec.Services) == 0 {
		return skipped, fmt.Errorf("policy refuses every service; first: %s", skipped[0].Message)
	}
	resolved, reason, err := resolvePreviewWithProfiles(ctx, c, preview)
	if err != nil {
		return skipped, fmt.Errorf("%s: %w", reason, err)
	}
	excludeSkippedResolvedServices(resolved, skipped)
	if len(skipped) > 0 && len(resolved.Services) == 0 {
		return skipped, fmt.Errorf("policy refuses every service; first: %s", skipped[0].Message)
	}
	if reason, err := r.Policy.ValidateResolved(ctx, c, preview, resolved); err != nil {
		return skipped, fmt.Errorf("%s: %w", reason, err)
	}
	if len(resolved.Services) == 0 {
		return skipped, fmt.Errorf("InvalidSpec: at least one service must be specified via spec.targetService or spec.services")
	}
	ownDatabases, err := ownsItsDatabases(ctx, c, resolved.Resources)
	if err != nil {
		return skipped, fmt.Errorf("InvalidSpec: %w", err)
	}
	if resolved.Hooks != nil && !ownDatabases {
		for _, list := range [][]previewv1alpha1.HookJobSpec{resolved.Hooks.PreProvision, resolved.Hooks.PostReady} {
			for _, h := range list {
				if h.FromManifest {
					return skipped, fmt.Errorf("HookNotIsolated: job %q from the manifests would run against baseline data: the preview has no database of its own", h.Name)
				}
			}
		}
	}
	var problems []error
	for _, svc := range resolved.Services {
		bw, err := fetchBaselineWorkload(ctx, c, preview.Spec.BaseNamespace, svc)
		if err != nil {
			problems = append(problems, fmt.Errorf("BaselineNotFound: %w", err))
		} else if bw.isUnsafeToClone() {
			problems = append(problems, fmt.Errorf("ServiceNotCloneable: %s %s is marked unsafe to clone", bw.Kind, bw.Name))
		}
	}
	return skipped, errors.Join(problems...)
}
