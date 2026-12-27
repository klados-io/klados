package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
	"github.com/klados-io/klados/internal/controller"
	"github.com/klados-io/klados/internal/manifestdiff"
)

type dryRunResult struct {
	Diff            *manifestdiff.DiffResult         `json:"diff,omitempty"`
	SkippedServices []previewv1alpha1.SkippedService `json:"skippedServices,omitempty"`
	Warnings        []string                         `json:"warnings,omitempty"`
	Problem         string                           `json:"problem,omitempty"`
}

func splitForbiddenErrors(err error) (forbidden, other []error) {
	if err == nil {
		return nil, nil
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		for _, sub := range multi.Unwrap() {
			f, o := splitForbiddenErrors(sub)
			forbidden = append(forbidden, f...)
			other = append(other, o...)
		}
		return forbidden, other
	}
	if apierrors.IsForbidden(err) {
		return []error{err}, nil
	}
	return nil, []error{err}
}

// dryRunPreview prints what klados up would do and returns the error that the preview would run into.
func dryRunPreview(ctx context.Context, w io.Writer, c client.Client, key types.NamespacedName, spec previewv1alpha1.PreviewEnvironmentSpec, diff *manifestdiff.DiffResult, asJSON bool) error {
	res := dryRunResult{Diff: diff}
	preview := &previewv1alpha1.PreviewEnvironment{}
	err := c.Get(ctx, key, preview)
	if client.IgnoreNotFound(err) != nil {
		return err
	}

	// The API server checks the schema and its admission policies without storing anything.
	dry := client.NewDryRunClient(c)
	switch {
	case err != nil:
		preview = &previewv1alpha1.PreviewEnvironment{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Spec: spec}
		err = dry.Create(ctx, preview.DeepCopy())
	case !preview.DeletionTimestamp.IsZero():
		preview.Spec, preview.Status = spec, previewv1alpha1.PreviewEnvironmentStatus{}
		res.Warnings = append(res.Warnings, "the preview is being deleted, so the API server did not check the new one")
		err = nil
	default:
		preview.Spec = spec
		err = dry.Update(ctx, preview.DeepCopy())
	}
	if err != nil {
		err = fmt.Errorf("the API server refuses the preview: %w", err)
	} else {
		res.SkippedServices, err = controller.Precheck(ctx, c, preview)
		if forbidden, other := splitForbiddenErrors(err); len(forbidden) > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("could not check profiles, policies and baselines with your permissions: %v", errors.Join(forbidden...)))
			err = errors.Join(other...)
		}
	}
	res.Warnings = append(res.Warnings, "limits set with operator flags are not checked")

	if asJSON {
		if err != nil {
			res.Problem = err.Error()
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if encErr := enc.Encode(res); encErr != nil {
			return encErr
		}
		return err
	}
	if diff != nil {
		if printErr := printDiffResult(w, diff, false); printErr != nil {
			return printErr
		}
	}
	for _, s := range res.SkippedServices {
		fmt.Fprintf(w, "Skipped service: %s (%s: %s)\n", s.TargetService, s.Reason, s.Message)
	}
	for _, warning := range res.Warnings {
		fmt.Fprintf(w, "Note: %s\n", warning)
	}
	if err == nil {
		fmt.Fprintf(w, "Dry run: no problem found for preview %s, nothing was changed.\n", key)
	}
	return err
}
