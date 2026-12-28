package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// resourceFlags are the --resource and --no-resource flags of up and dev.
type resourceFlags struct {
	set  []string
	drop []string
}

func (f *resourceFlags) addFlags(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&f.set, "resource", nil, "Give the preview its own resource: <name>=<class>[,<param>=<value>][,env.<VAR>=<output>][,service=<service>], or copy one from the baseline: <name>=StatefulSet/<name>[,data=snapshot] (repeatable)")
	cmd.Flags().StringArrayVar(&f.drop, "no-resource", nil, "Do without a resource that a ServiceProfile or klados.yaml defines (repeatable)")
}

// apply adds the resources of the flags to base. They replace the ones with the same name.
func (f *resourceFlags) apply(base []previewv1alpha1.ResourceSpec) ([]previewv1alpha1.ResourceSpec, error) {
	out := slices.Clone(base)
	put := func(r previewv1alpha1.ResourceSpec) {
		out = slices.DeleteFunc(out, func(o previewv1alpha1.ResourceSpec) bool { return o.Name == r.Name })
		out = append(out, r)
	}
	for _, raw := range f.set {
		r, err := parseResourceSpec(raw)
		if err != nil {
			return nil, err
		}
		put(r)
	}
	for _, name := range f.drop {
		off := false
		put(previewv1alpha1.ResourceSpec{Name: name, Enabled: &off})
	}
	return out, nil
}

// parseResourceSpec parses a --resource flag. Without "=<class>" the resource must come from a ServiceProfile.
func parseResourceSpec(raw string) (previewv1alpha1.ResourceSpec, error) {
	invalid := func(why string) (previewv1alpha1.ResourceSpec, error) {
		return previewv1alpha1.ResourceSpec{}, fmt.Errorf("invalid --resource %q: %s (expected <name>=<class>[,<param>=<value>])", raw, why)
	}
	parts := strings.Split(raw, ",")
	name, class, hasClass := strings.Cut(strings.TrimSpace(parts[0]), "=")
	out := previewv1alpha1.ResourceSpec{Name: name}
	if name == "" || hasClass && class == "" {
		return invalid("name and class must be non-empty")
	}
	if kind, source, ok := strings.Cut(class, "/"); ok {
		out.From = &previewv1alpha1.ResourceSource{Kind: kind, Name: source}
	} else {
		out.Class = class
	}
	for _, opt := range parts[1:] {
		key, value, ok := strings.Cut(strings.TrimSpace(opt), "=")
		if !ok || key == "" {
			return invalid(fmt.Sprintf("%q is not <key>=<value>", opt))
		}
		if env, ok := strings.CutPrefix(key, "env."); ok {
			if out.Env == nil {
				out.Env = map[string]string{}
			}
			out.Env[env] = value
			continue
		}
		switch key {
		case "service":
			out.Services = append(out.Services, value)
		case "data":
			out.Data = previewv1alpha1.ResourceData(value)
		default:
			if out.Params == nil {
				out.Params = map[string]string{}
			}
			out.Params[key] = value
		}
	}
	return out, nil
}

// resourcesOfSession leaves out what klados.yaml defines for services that are not part of this session.
func resourcesOfSession(resources []previewv1alpha1.ResourceSpec, services []previewv1alpha1.ServiceOverride) []previewv1alpha1.ResourceSpec {
	var out []previewv1alpha1.ResourceSpec
	for _, r := range resources {
		if len(r.Services) > 0 {
			r.Services = slices.DeleteFunc(slices.Clone(r.Services), func(name string) bool {
				return !slices.ContainsFunc(services, func(s previewv1alpha1.ServiceOverride) bool { return s.TargetService == name })
			})
			if len(r.Services) == 0 {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// mergeDevResources adds the resources of another dev session. One that the preview already has only gets the
// services of the new session.
func mergeDevResources(existing, incoming []previewv1alpha1.ResourceSpec) []previewv1alpha1.ResourceSpec {
	out := slices.Clone(existing)
	for _, r := range incoming {
		i := slices.IndexFunc(out, func(o previewv1alpha1.ResourceSpec) bool { return o.Name == r.Name })
		if i < 0 {
			out = append(out, r)
			continue
		}
		if len(out[i].Services) == 0 {
			continue // all services have it
		}
		if len(r.Services) == 0 {
			out[i].Services = nil
			continue
		}
		for _, svc := range r.Services {
			if !slices.Contains(out[i].Services, svc) {
				out[i].Services = append(slices.Clone(out[i].Services), svc)
			}
		}
	}
	return out
}
