package manifestdiff

import (
	"encoding/json"
	"strings"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func overridePatchContainerImage(raw []byte, containerName, newImage string) []byte {
	if len(strings.TrimSpace(string(raw))) == 0 || newImage == "" {
		return raw
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw
	}
	ctrs, ok := obj["containers"].([]any)
	if !ok || len(ctrs) == 0 {
		return raw
	}
	changed := false
	for i, item := range ctrs {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := cm["name"].(string)
		if (containerName != "" && name == containerName) || (containerName == "" && i == 0) {
			if _, hasImg := cm["image"]; hasImg {
				cm["image"] = newImage
				changed = true
			}
			break
		}
	}
	if !changed {
		return raw
	}
	updated, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return updated
}

// ApplyDiffToSpec merges a computed DiffResult into a PreviewEnvironmentSpec, preserving explicit
// caller --swap images, routing flags, and env/ConfigMap overrides while attaching manifest diffs.
func ApplyDiffToSpec(spec *previewv1alpha1.PreviewEnvironmentSpec, diff *DiffResult) {
	if spec == nil || diff == nil {
		return
	}

	// Normalize legacy single-service fields into spec.Services before merging.
	if len(spec.Services) == 0 && spec.TargetService != "" {
		var routeRef string
		if spec.Routing != nil {
			routeRef = spec.Routing.HTTPRouteRef
		}
		spec.Services = []previewv1alpha1.ServiceOverride{
			{
				TargetService: spec.TargetService,
				Image:         spec.Image,
				ContainerName: spec.ContainerName,
				HTTPRouteRef:  routeRef,
			},
		}
		spec.TargetService = ""
		spec.Image = ""
		spec.ContainerName = ""
	}

	// Index existing spec.Services by targetService.
	idxByName := make(map[string]int, len(spec.Services))
	for i, s := range spec.Services {
		idxByName[s.TargetService] = i
	}

	for _, diffSvc := range diff.Services {
		if idx, exists := idxByName[diffSvc.TargetService]; exists {
			existing := &spec.Services[idx]
			if existing.WorkloadKind == "" {
				existing.WorkloadKind = diffSvc.WorkloadKind
			}
			if existing.ServiceName == "" {
				existing.ServiceName = diffSvc.ServiceName
			}
			if existing.HTTPRouteRef == "" {
				existing.HTTPRouteRef = diffSvc.HTTPRouteRef
			}
			if diffSvc.Manifest != nil {
				m := diffSvc.Manifest.DeepCopy()
				// If the caller explicitly provided a PR-built image via --swap for a brand-new workload,
				// reflect it in PodTemplate so chart placeholder images don't fail image registry policy checks.
				if existing.Image != "" {
					if m.CreateIfMissing && m.PodTemplate != nil && len(m.PodTemplate.Spec.Containers) > 0 {
						targetIdx := 0
						if existing.ContainerName != "" {
							for ci := range m.PodTemplate.Spec.Containers {
								if m.PodTemplate.Spec.Containers[ci].Name == existing.ContainerName {
									targetIdx = ci
									break
								}
							}
						}
						m.PodTemplate.Spec.Containers[targetIdx].Image = existing.Image
					}
					if m.PodSpecPatch != nil && len(m.PodSpecPatch.Raw) > 0 {
						m.PodSpecPatch.Raw = overridePatchContainerImage(m.PodSpecPatch.Raw, existing.ContainerName, existing.Image)
					}
				}
				existing.Manifest = m
			}
		} else {
			idxByName[diffSvc.TargetService] = len(spec.Services)
			spec.Services = append(spec.Services, *diffSvc.DeepCopy())
		}
	}

	// Merge ConfigMapOverrides (caller-supplied overrides win on key conflicts).
	if len(diff.ConfigMapOverrides) > 0 {
		cmByName := make(map[string]int, len(spec.ConfigMapOverrides))
		for i, cm := range spec.ConfigMapOverrides {
			cmByName[cm.Name] = i
		}
		for _, dcm := range diff.ConfigMapOverrides {
			if idx, exists := cmByName[dcm.Name]; exists {
				existing := &spec.ConfigMapOverrides[idx]
				if existing.Data == nil && len(dcm.Data) > 0 {
					existing.Data = map[string]string{}
				}
				for k, v := range dcm.Data {
					if _, alreadySet := existing.Data[k]; !alreadySet {
						existing.Data[k] = v
					}
				}
				if len(dcm.RemoveKeys) > 0 {
					seen := map[string]struct{}{}
					for _, rk := range existing.RemoveKeys {
						seen[rk] = struct{}{}
					}
					for _, rk := range dcm.RemoveKeys {
						if _, ok := existing.Data[rk]; ok {
							continue
						}
						if _, ok := seen[rk]; !ok {
							existing.RemoveKeys = append(existing.RemoveKeys, rk)
							seen[rk] = struct{}{}
						}
					}
				}
			} else {
				cmByName[dcm.Name] = len(spec.ConfigMapOverrides)
				spec.ConfigMapOverrides = append(spec.ConfigMapOverrides, *dcm.DeepCopy())
			}
		}
	}

	// Merge HTTPRouteOverrides.
	if len(diff.HTTPRouteOverrides) > 0 {
		if spec.Routing == nil {
			spec.Routing = &previewv1alpha1.RoutingSpec{}
		}
		routeByName := make(map[string]int, len(spec.Routing.HTTPRouteOverrides))
		for i, ov := range spec.Routing.HTTPRouteOverrides {
			routeByName[ov.Name] = i
		}
		for _, dov := range diff.HTTPRouteOverrides {
			if _, exists := routeByName[dov.Name]; !exists {
				routeByName[dov.Name] = len(spec.Routing.HTTPRouteOverrides)
				spec.Routing.HTTPRouteOverrides = append(spec.Routing.HTTPRouteOverrides, *dov.DeepCopy())
			}
		}
	}

	if diff.Hooks != nil {
		if spec.Hooks == nil {
			spec.Hooks = &previewv1alpha1.HooksSpec{}
		}
		hooks := diff.Hooks.DeepCopy()
		spec.Hooks.PreProvision = append(spec.Hooks.PreProvision, hooks.PreProvision...)
		spec.Hooks.PostReady = append(spec.Hooks.PostReady, hooks.PostReady...)
	}
}
