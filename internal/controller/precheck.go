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
	r.skipRefusedServices(ctx, preview)
	skipped := preview.Status.SkippedServices
	if len(skipped) > 0 && len(preview.Spec.Services) == 0 {
		return skipped, fmt.Errorf("policy refuses every service; first: %s", skipped[0].Message)
	}
	resolved, reason, err := resolvePreviewWithProfiles(ctx, c, preview)
	if err != nil {
		return skipped, fmt.Errorf("%s: %w", reason, err)
	}
	if reason, err := r.Policy.ValidateResolved(ctx, c, preview, resolved); err != nil {
		return skipped, fmt.Errorf("%s: %w", reason, err)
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
