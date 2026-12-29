package controller

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/strategicpatch"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// forbiddenPodAnnotationPrefixes blocks cluster-addon privilege-escalation or mesh-bypass
// annotations from untrusted caller manifest overrides.
var forbiddenPodAnnotationPrefixes = []string{
	"vault.hashicorp.com/",
	"iam.amazonaws.com/",
	"eks.amazonaws.com/",
	"container.apparmor.security.beta.kubernetes.io/",
	"seccomp.security.alpha.kubernetes.io/",
	"sidecar.istio.io/inject",
	"linkerd.io/inject",
	"k8s.v1.cni.cncf.io/",
}

func isForbiddenPodAnnotationKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, pfx := range forbiddenPodAnnotationPrefixes {
		if strings.HasSuffix(pfx, "/") {
			if strings.HasPrefix(lower, pfx) {
				return true
			}
		} else if lower == pfx {
			return true
		}
	}
	return false
}

// isSMPDirective reports whether key is a Kubernetes Strategic Merge Patch directive.
func isSMPDirective(key string) bool {
	return key == "$patch" ||
		key == "$retainKeys" ||
		strings.HasPrefix(key, "$setElementOrder/") ||
		strings.HasPrefix(key, "$deleteFromPrimitiveList/")
}

// structJSONFields returns the exact canonical JSON tag -> field type mapping for a Go struct type,
// flattening inline/embedded struct fields the same way encoding/json does.
func structJSONFields(t reflect.Type) map[string]reflect.Type {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	fields := map[string]reflect.Type{}
	if t.Kind() != reflect.Struct {
		return fields
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		parts := strings.Split(tag, ",")
		name := parts[0]
		inline := false
		for _, opt := range parts[1:] {
			if opt == "inline" {
				inline = true
			}
		}
		if (f.Anonymous && name == "") || inline {
			for k, ft := range structJSONFields(f.Type) {
				if _, exists := fields[k]; !exists {
					fields[k] = ft
				}
			}
			continue
		}
		if name == "" {
			name = f.Name
		}
		fields[name] = f.Type
	}
	return fields
}

// validateCanonicalJSONKeys walks a decoded JSON AST against the Go type t and rejects any
// unknown or non-canonical-case JSON keys (preventing encoding/json case-insensitive vs
// StrategicMergePatch exact-key parser differentials) and dangerous securityContext $patch directives.
func validateCanonicalJSONKeys(val any, t reflect.Type, path string) error {
	if val == nil || t == nil {
		return nil
	}
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		m, ok := val.(map[string]any)
		if !ok {
			return nil
		}
		allowed := structJSONFields(t)
		seenFold := make(map[string]string, len(m))
		for k, v := range m {
			fold := strings.ToLower(k)
			if prev, dup := seenFold[fold]; dup {
				return fmt.Errorf("%s contains case-colliding keys %q and %q", path, prev, k)
			}
			seenFold[fold] = k

			if isSMPDirective(k) {
				if k == "$patch" && (t == reflect.TypeOf(corev1.SecurityContext{}) || t == reflect.TypeOf(corev1.PodSecurityContext{})) {
					return fmt.Errorf("%s cannot use $patch directive on securityContext", path)
				}
				continue
			}
			ft, exists := allowed[k]
			if !exists {
				return fmt.Errorf("%s contains unknown or non-canonical JSON field %q", path, k)
			}
			if v == nil {
				if t == reflect.TypeOf(corev1.PodSpec{}) && (k == "automountServiceAccountToken" || k == "securityContext") {
					return fmt.Errorf("%s.%s cannot be set to null", path, k)
				}
				if t == reflect.TypeOf(corev1.Container{}) && k == "securityContext" {
					return fmt.Errorf("%s.%s cannot be set to null", path, k)
				}
				if (t == reflect.TypeOf(corev1.SecurityContext{}) || t == reflect.TypeOf(corev1.PodSecurityContext{})) &&
					(k == "runAsNonRoot" || k == "runAsUser" || k == "runAsGroup" || k == "allowPrivilegeEscalation" || k == "readOnlyRootFilesystem" || k == "capabilities" || k == "seccompProfile") {
					return fmt.Errorf("%s.%s cannot be set to null", path, k)
				}
				continue
			}
			if err := validateCanonicalJSONKeys(v, ft, path+"."+k); err != nil {
				return err
			}
		}
	case reflect.Slice:
		arr, ok := val.([]any)
		if !ok {
			return nil
		}
		elemType := t.Elem()
		for i, item := range arr {
			if err := validateCanonicalJSONKeys(item, elemType, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		m, ok := val.(map[string]any)
		if !ok {
			return nil
		}
		valType := t.Elem()
		for k, v := range m {
			if err := validateCanonicalJSONKeys(v, valType, path+"."+k); err != nil {
				return err
			}
		}
	}
	return nil
}

// parsePodSpecPatch parses and structurally validates a raw JSON Strategic Merge Patch targeting corev1.PodSpec.
func parsePodSpecPatch(raw *runtime.RawExtension) (*corev1.PodSpec, map[string]any, error) {
	if raw == nil || len(strings.TrimSpace(string(raw.Raw))) == 0 {
		return nil, nil, nil
	}
	var rawMap map[string]any
	if err := json.Unmarshal(raw.Raw, &rawMap); err != nil {
		return nil, nil, fmt.Errorf("invalid podSpecPatch JSON: %w", err)
	}
	if rawMap == nil {
		return nil, nil, fmt.Errorf("podSpecPatch must be a JSON object")
	}
	if _, hasRootDirective := rawMap["$patch"]; hasRootDirective {
		return nil, nil, fmt.Errorf("podSpecPatch cannot contain a root-level $patch directive")
	}
	if err := validateCanonicalJSONKeys(rawMap, reflect.TypeOf(corev1.PodSpec{}), "podSpecPatch"); err != nil {
		return nil, nil, err
	}
	var spec corev1.PodSpec
	if err := json.Unmarshal(raw.Raw, &spec); err != nil {
		return nil, nil, fmt.Errorf("unmarshal podSpecPatch into PodSpec: %w", err)
	}
	return &spec, rawMap, nil
}

// validateMergedPodSpecInvariants enforces post-merge invariants so a StrategicMergePatch
// can never weaken baseline security posture or introduce disallowed privileges.
func validateMergedPodSpecInvariants(base, merged *corev1.PodSpec) error {
	if base == nil || merged == nil {
		return nil
	}
	if merged.ServiceAccountName != base.ServiceAccountName || merged.DeprecatedServiceAccount != base.DeprecatedServiceAccount {
		return fmt.Errorf("podSpecPatch cannot modify serviceAccountName")
	}
	if base.AutomountServiceAccountToken != nil && !*base.AutomountServiceAccountToken {
		if merged.AutomountServiceAccountToken == nil || *merged.AutomountServiceAccountToken {
			return fmt.Errorf("podSpecPatch cannot weaken baseline automountServiceAccountToken=false")
		}
	}
	if (merged.HostNetwork && !base.HostNetwork) || (merged.HostPID && !base.HostPID) || (merged.HostIPC && !base.HostIPC) {
		return fmt.Errorf("podSpecPatch cannot enable hostNetwork, hostPID, or hostIPC")
	}
	if merged.ShareProcessNamespace != nil && *merged.ShareProcessNamespace && (base.ShareProcessNamespace == nil || !*base.ShareProcessNamespace) {
		return fmt.Errorf("podSpecPatch cannot enable shareProcessNamespace")
	}
	if merged.PriorityClassName != base.PriorityClassName {
		return fmt.Errorf("podSpecPatch cannot modify priorityClassName")
	}
	if base.SecurityContext != nil {
		bsc := base.SecurityContext
		msc := merged.SecurityContext
		if bsc.RunAsNonRoot != nil && *bsc.RunAsNonRoot && (msc == nil || msc.RunAsNonRoot == nil || !*msc.RunAsNonRoot) {
			return fmt.Errorf("podSpecPatch cannot weaken baseline pod securityContext.runAsNonRoot=true")
		}
		if bsc.RunAsUser != nil && *bsc.RunAsUser != 0 && (msc == nil || msc.RunAsUser == nil || *msc.RunAsUser == 0) {
			return fmt.Errorf("podSpecPatch cannot clear or zero baseline pod securityContext.runAsUser")
		}
	}
	checkContainerHardening := func(baseList, mergedList []corev1.Container) error {
		baseByName := make(map[string]corev1.Container, len(baseList))
		for _, c := range baseList {
			baseByName[c.Name] = c
		}
		for _, mc := range mergedList {
			bc, existed := baseByName[mc.Name]
			if !existed {
				if _, err := validateContainerSecurityContext(mc.SecurityContext, "merged.containers["+mc.Name+"]"); err != nil {
					return err
				}
				continue
			}
			if bc.SecurityContext == nil {
				if mc.SecurityContext != nil {
					if _, err := validateContainerSecurityContext(mc.SecurityContext, "merged.containers["+mc.Name+"]"); err != nil {
						return err
					}
				}
				continue
			}
			bsc := bc.SecurityContext
			msc := mc.SecurityContext
			if msc == nil {
				return fmt.Errorf("podSpecPatch cannot remove baseline securityContext on container %q", mc.Name)
			}
			if (bsc.Privileged == nil || !*bsc.Privileged) && msc.Privileged != nil && *msc.Privileged {
				return fmt.Errorf("podSpecPatch cannot enable privileged on container %q", mc.Name)
			}
			if bsc.AllowPrivilegeEscalation != nil && !*bsc.AllowPrivilegeEscalation && (msc.AllowPrivilegeEscalation == nil || *msc.AllowPrivilegeEscalation) {
				return fmt.Errorf("podSpecPatch cannot weaken allowPrivilegeEscalation=false on container %q", mc.Name)
			}
			if bsc.RunAsNonRoot != nil && *bsc.RunAsNonRoot && (msc.RunAsNonRoot == nil || !*msc.RunAsNonRoot) {
				return fmt.Errorf("podSpecPatch cannot weaken runAsNonRoot=true on container %q", mc.Name)
			}
			if bsc.ReadOnlyRootFilesystem != nil && *bsc.ReadOnlyRootFilesystem && (msc.ReadOnlyRootFilesystem == nil || !*msc.ReadOnlyRootFilesystem) {
				return fmt.Errorf("podSpecPatch cannot weaken readOnlyRootFilesystem=true on container %q", mc.Name)
			}
			if bsc.RunAsUser != nil && *bsc.RunAsUser != 0 && (msc.RunAsUser == nil || *msc.RunAsUser == 0) {
				return fmt.Errorf("podSpecPatch cannot clear or zero runAsUser on container %q", mc.Name)
			}
		}
		return nil
	}
	if err := checkContainerHardening(base.Containers, merged.Containers); err != nil {
		return err
	}
	if err := checkContainerHardening(base.InitContainers, merged.InitContainers); err != nil {
		return err
	}
	return nil
}

// applyPodSpecPatch applies a JSON Strategic Merge Patch to a cloned baseline PodSpec.
func applyPodSpecPatch(base *corev1.PodSpec, patch *runtime.RawExtension) (*corev1.PodSpec, error) {
	if base == nil || patch == nil || len(strings.TrimSpace(string(patch.Raw))) == 0 {
		return base, nil
	}
	if _, _, err := parsePodSpecPatch(patch); err != nil {
		return nil, err
	}
	baseJSON, err := json.Marshal(base)
	if err != nil {
		return nil, fmt.Errorf("marshal baseline PodSpec: %w", err)
	}
	mergedJSON, err := strategicpatch.StrategicMergePatch(baseJSON, patch.Raw, corev1.PodSpec{})
	if err != nil {
		return nil, fmt.Errorf("apply podSpecPatch strategic merge patch: %w", err)
	}
	var merged corev1.PodSpec
	if err := json.Unmarshal(mergedJSON, &merged); err != nil {
		return nil, fmt.Errorf("unmarshal merged PodSpec: %w", err)
	}
	if err := validateMergedPodSpecInvariants(base, &merged); err != nil {
		return nil, err
	}
	return &merged, nil
}

// extractManifestImages returns every container and initContainer image referenced in a ServiceManifestOverride.
func extractManifestImages(m *previewv1alpha1.ServiceManifestOverride) ([]string, error) {
	if m == nil {
		return nil, nil
	}
	var images []string
	collect := func(spec *corev1.PodSpec) {
		if spec == nil {
			return
		}
		for _, c := range spec.Containers {
			if c.Image != "" {
				images = append(images, c.Image)
			}
		}
		for _, ic := range spec.InitContainers {
			if ic.Image != "" {
				images = append(images, ic.Image)
			}
		}
		for _, ec := range spec.EphemeralContainers {
			if ec.Image != "" {
				images = append(images, ec.Image)
			}
		}
	}
	if m.PodSpecPatch != nil && len(strings.TrimSpace(string(m.PodSpecPatch.Raw))) > 0 {
		spec, _, err := parsePodSpecPatch(m.PodSpecPatch)
		if err != nil {
			return nil, err
		}
		collect(spec)
	}
	if m.PodTemplate != nil {
		collect(&m.PodTemplate.Spec)
	}
	return images, nil
}

// hasAnyManifestOverrides reports whether a PreviewEnvironment carries caller-supplied manifest overrides
// and whether any entry requests CreateIfMissing (brand-new workloads or HTTPRoutes).
func hasAnyManifestOverrides(preview *previewv1alpha1.PreviewEnvironment) (hasManifest bool, hasNew bool) {
	if preview == nil {
		return false, false
	}
	for _, svc := range preview.Spec.Services {
		if svc.Manifest != nil {
			hasManifest = true
			if svc.Manifest.CreateIfMissing || (svc.Manifest.Service != nil && svc.Manifest.Service.CreateIfMissing) {
				hasNew = true
			}
		}
	}
	if preview.Spec.Routing != nil && len(preview.Spec.Routing.HTTPRouteOverrides) > 0 {
		hasManifest = true
		for _, r := range preview.Spec.Routing.HTTPRouteOverrides {
			if r.CreateIfMissing {
				hasNew = true
			}
		}
	}
	return hasManifest, hasNew
}

// validateCallerManifestSafety enforces unconditional security invariants on all caller-supplied
// ServiceManifestOverride and HTTPRouteOverride entries (no privilege/SA/hostPath/PVC/secret escalation).
func validateCallerManifestSafety(preview *previewv1alpha1.PreviewEnvironment, blockSecretRefs bool) (string, error) {
	if preview == nil {
		return "", nil
	}

	for _, svc := range preview.Spec.Services {
		m := svc.Manifest
		if m == nil {
			continue
		}
		src := fmt.Sprintf("services[%s].manifest", svc.TargetService)

		if m.PodSpecPatch != nil && len(strings.TrimSpace(string(m.PodSpecPatch.Raw))) > 0 {
			spec, rawMap, err := parsePodSpecPatch(m.PodSpecPatch)
			if err != nil {
				return "InvalidManifestPatch", fmt.Errorf("%s.podSpecPatch: %w", src, err)
			}
			if reason, err := validateManifestPodSpecSafety(spec, rawMap, src+".podSpecPatch", blockSecretRefs); err != nil {
				return reason, err
			}
		}
		if m.PodTemplate != nil {
			if reason, err := validateManifestPodSpecSafety(&m.PodTemplate.Spec, nil, src+".podTemplate.spec", blockSecretRefs); err != nil {
				return reason, err
			}
			for annKey := range m.PodTemplate.Annotations {
				if isForbiddenPodAnnotationKey(annKey) {
					return "UnsafeManifestOverride", fmt.Errorf("%s.podTemplate.metadata.annotations[%q] is disallowed", src, annKey)
				}
			}
		}
		for annKey := range m.PodAnnotations {
			if isForbiddenPodAnnotationKey(annKey) {
				return "UnsafeManifestOverride", fmt.Errorf("%s.podAnnotations[%q] is disallowed", src, annKey)
			}
		}
		for _, vct := range m.VolumeClaimTemplates {
			if vct.Spec.DataSource != nil || vct.Spec.DataSourceRef != nil {
				return "UnsafeManifestOverride", fmt.Errorf("%s.volumeClaimTemplates[%s] cannot set dataSource or dataSourceRef", src, vct.Name)
			}
			if strings.TrimSpace(vct.Spec.VolumeName) != "" {
				return "UnsafeManifestOverride", fmt.Errorf("%s.volumeClaimTemplates[%s] cannot bind specific volumeName %q", src, vct.Name, vct.Spec.VolumeName)
			}
		}
		if m.CreateIfMissing && m.PodTemplate == nil {
			return "InvalidSpec", fmt.Errorf("%s sets createIfMissing=true but podTemplate is empty", src)
		}
	}

	if preview.Spec.Routing != nil {
		for _, ov := range preview.Spec.Routing.HTTPRouteOverrides {
			if strings.TrimSpace(ov.Name) == "" {
				return "InvalidSpec", fmt.Errorf("routing.httpRouteOverrides entry requires non-empty name")
			}
			if ov.CreateIfMissing {
				if len(ov.ParentRefs) == 0 {
					return "InvalidSpec", fmt.Errorf("routing.httpRouteOverrides[%s] sets createIfMissing=true but parentRefs is empty", ov.Name)
				}
				if len(ov.Rules) == 0 {
					return "InvalidSpec", fmt.Errorf("routing.httpRouteOverrides[%s] sets createIfMissing=true but rules is empty", ov.Name)
				}
			}
			for _, pref := range ov.ParentRefs {
				if pref.Group != nil && string(*pref.Group) != "" && string(*pref.Group) != "gateway.networking.k8s.io" {
					return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] parentRef group %q is disallowed (only gateway.networking.k8s.io is permitted)", ov.Name, *pref.Group)
				}
				if pref.Kind != nil && string(*pref.Kind) != "" && string(*pref.Kind) != "Gateway" {
					return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] parentRef kind %q is disallowed (only Gateway is permitted)", ov.Name, *pref.Kind)
				}
			}
			for _, rule := range ov.Rules {
				for _, f := range rule.Filters {
					if f.ExtensionRef != nil {
						return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] rule filter extensionRef is disallowed", ov.Name)
					}
					if f.RequestMirror != nil {
						mb := f.RequestMirror.BackendRef
						if mb.Group != nil && string(*mb.Group) != "" {
							return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] requestMirror backendRef group %q is disallowed", ov.Name, *mb.Group)
						}
						if mb.Kind != nil && string(*mb.Kind) != "" && string(*mb.Kind) != "Service" {
							return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] requestMirror backendRef kind %q is disallowed", ov.Name, *mb.Kind)
						}
						if mb.Namespace != nil && string(*mb.Namespace) != "" && string(*mb.Namespace) != preview.Spec.BaseNamespace {
							return "CrossNamespaceDenied", fmt.Errorf("routing.httpRouteOverrides[%s] requestMirror backendRef namespace %q differs from baseNamespace %q", ov.Name, *mb.Namespace, preview.Spec.BaseNamespace)
						}
					}
				}
				for _, bref := range rule.BackendRefs {
					if bref.Group != nil && string(*bref.Group) != "" {
						return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] backendRef group %q is disallowed (only core Service is permitted)", ov.Name, *bref.Group)
					}
					if bref.Kind != nil && string(*bref.Kind) != "" && string(*bref.Kind) != "Service" {
						return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] backendRef kind %q is disallowed (only Service is permitted)", ov.Name, *bref.Kind)
					}
					if bref.Namespace != nil && string(*bref.Namespace) != "" && string(*bref.Namespace) != preview.Spec.BaseNamespace {
						return "CrossNamespaceDenied", fmt.Errorf("routing.httpRouteOverrides[%s] backendRef namespace %q differs from baseNamespace %q", ov.Name, *bref.Namespace, preview.Spec.BaseNamespace)
					}
					for _, f := range bref.Filters {
						if f.ExtensionRef != nil {
							return "UnsafeManifestOverride", fmt.Errorf("routing.httpRouteOverrides[%s] backendRef filter extensionRef is disallowed", ov.Name)
						}
						if f.RequestMirror != nil {
							mb := f.RequestMirror.BackendRef
							if mb.Namespace != nil && string(*mb.Namespace) != "" && string(*mb.Namespace) != preview.Spec.BaseNamespace {
								return "CrossNamespaceDenied", fmt.Errorf("routing.httpRouteOverrides[%s] backendRef requestMirror namespace %q differs from baseNamespace %q", ov.Name, *mb.Namespace, preview.Spec.BaseNamespace)
							}
						}
					}
				}
			}
		}
	}

	return "", nil
}

func validateManifestPodSpecSafety(spec *corev1.PodSpec, rawMap map[string]any, source string, blockSecretRefs bool) (string, error) {
	if spec == nil {
		return "", nil
	}

	// 1. ServiceAccount / token impersonation checks.
	if rawMap != nil {
		if _, has := rawMap["serviceAccountName"]; has {
			return "ManifestServiceAccountDenied", fmt.Errorf("%s cannot modify serviceAccountName", source)
		}
		if _, has := rawMap["serviceAccount"]; has {
			return "ManifestServiceAccountDenied", fmt.Errorf("%s cannot modify serviceAccount", source)
		}
	}
	if strings.TrimSpace(spec.ServiceAccountName) != "" || strings.TrimSpace(spec.DeprecatedServiceAccount) != "" {
		return "ManifestServiceAccountDenied", fmt.Errorf("%s cannot specify serviceAccountName (baseline ServiceAccount is inherited; new workloads use default ServiceAccount)", source)
	}
	if spec.AutomountServiceAccountToken != nil && *spec.AutomountServiceAccountToken {
		return "ManifestServiceAccountDenied", fmt.Errorf("%s cannot set automountServiceAccountToken=true", source)
	}

	// 2. Host namespace, process sharing, priority, node pinning, runtimeClass, and ephemeralContainers checks.
	if spec.HostNetwork || spec.HostPID || spec.HostIPC {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot enable hostNetwork, hostPID, or hostIPC", source)
	}
	if spec.ShareProcessNamespace != nil && *spec.ShareProcessNamespace {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot enable shareProcessNamespace", source)
	}
	if strings.TrimSpace(spec.PriorityClassName) != "" || spec.Priority != nil {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set priorityClassName or priority", source)
	}
	if strings.TrimSpace(spec.NodeName) != "" {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set nodeName", source)
	}
	if spec.RuntimeClassName != nil && strings.TrimSpace(*spec.RuntimeClassName) != "" {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot override runtimeClassName", source)
	}
	if len(spec.EphemeralContainers) > 0 {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot define ephemeralContainers", source)
	}

	// 3. Pod-level SecurityContext checks.
	if sc := spec.SecurityContext; sc != nil {
		if sc.RunAsNonRoot != nil && !*sc.RunAsNonRoot {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.runAsNonRoot=false", source)
		}
		if sc.RunAsUser != nil && *sc.RunAsUser == 0 {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.runAsUser=0", source)
		}
		if sc.RunAsGroup != nil && *sc.RunAsGroup == 0 {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.runAsGroup=0", source)
		}
		if sc.FSGroup != nil && *sc.FSGroup == 0 {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.fsGroup=0", source)
		}
		for _, g := range sc.SupplementalGroups {
			if g == 0 {
				return "UnsafeManifestOverride", fmt.Errorf("%s cannot add GID 0 to securityContext.supplementalGroups", source)
			}
		}
		if sc.SeccompProfile != nil && sc.SeccompProfile.Type == corev1.SeccompProfileTypeUnconfined {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.seccompProfile.type=Unconfined", source)
		}
		if sc.AppArmorProfile != nil && sc.AppArmorProfile.Type == corev1.AppArmorProfileTypeUnconfined {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.appArmorProfile.type=Unconfined", source)
		}
		if sc.SELinuxOptions != nil {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.seLinuxOptions", source)
		}
		if sc.WindowsOptions != nil && sc.WindowsOptions.HostProcess != nil && *sc.WindowsOptions.HostProcess {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.windowsOptions.hostProcess=true", source)
		}
		if len(sc.Sysctls) > 0 {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.sysctls", source)
		}
	}

	// 4. Container and initContainer checks (ports, securityContext, secret refs).
	checkContainers := func(containers []corev1.Container, kind string) (string, error) {
		for _, c := range containers {
			cSrc := fmt.Sprintf("%s.%s[%s]", source, kind, c.Name)
			for _, p := range c.Ports {
				if p.HostPort != 0 || strings.TrimSpace(p.HostIP) != "" {
					return "UnsafeManifestOverride", fmt.Errorf("%s cannot set hostPort or hostIP", cSrc)
				}
			}
			if reason, err := validateContainerSecurityContext(c.SecurityContext, cSrc); err != nil {
				return reason, err
			}
			for _, e := range c.Env {
				if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && e.ValueFrom.SecretKeyRef.Name != "" {
					secName := e.ValueFrom.SecretKeyRef.Name
					if isProtectedSecretName(secName) {
						return "ProtectedSecretDenied", fmt.Errorf("%s cannot reference protected secret %q", cSrc, secName)
					}
					if blockSecretRefs {
						return "CallerSecretRefDenied", fmt.Errorf("KladosPolicy forbids caller secretKeyRef %q in %s", secName, cSrc)
					}
				}
			}
			for _, ef := range c.EnvFrom {
				if ef.SecretRef != nil && ef.SecretRef.Name != "" {
					secName := ef.SecretRef.Name
					if isProtectedSecretName(secName) {
						return "ProtectedSecretDenied", fmt.Errorf("%s cannot reference protected secret %q", cSrc, secName)
					}
					if blockSecretRefs {
						return "CallerSecretRefDenied", fmt.Errorf("KladosPolicy forbids caller secretRef %q in %s", secName, cSrc)
					}
				}
			}
		}
		return "", nil
	}
	if reason, err := checkContainers(spec.Containers, "containers"); err != nil {
		return reason, err
	}
	if reason, err := checkContainers(spec.InitContainers, "initContainers"); err != nil {
		return reason, err
	}

	// 5. Volume checks: reject hostPath/node volumes, arbitrary PVC mounts, and protected/disallowed secrets.
	for _, v := range spec.Volumes {
		if isEmptyVolumeSource(&v.VolumeSource) {
			// Strategic merge patch delete marker (e.g. {"name":"foo","$patch":"delete"}) has an empty VolumeSource.
			continue
		}
		vSrc := fmt.Sprintf("%s.volumes[%s]", source, v.Name)
		if !isSafeCallerVolumeSource(&v.VolumeSource) {
			return "UnsafeManifestOverride", fmt.Errorf("%s uses a disallowed node/infrastructure volumeSource", vSrc)
		}
		if v.VolumeSource.PersistentVolumeClaim != nil {
			return "UnsafeManifestOverride", fmt.Errorf("%s cannot mount arbitrary persistentVolumeClaim %q via manifest override (use volumeOverrides with mode=ephemeralPVC instead)", vSrc, v.VolumeSource.PersistentVolumeClaim.ClaimName)
		}
		if v.VolumeSource.Secret != nil && v.VolumeSource.Secret.SecretName != "" {
			secName := v.VolumeSource.Secret.SecretName
			if isProtectedSecretName(secName) {
				return "ProtectedSecretDenied", fmt.Errorf("%s cannot reference protected secret %q", vSrc, secName)
			}
			if blockSecretRefs {
				return "CallerSecretRefDenied", fmt.Errorf("KladosPolicy forbids caller secret volume %q in %s", secName, vSrc)
			}
		}
		if v.VolumeSource.Projected != nil {
			for _, ps := range v.VolumeSource.Projected.Sources {
				if ps.ServiceAccountToken != nil {
					return "ManifestServiceAccountDenied", fmt.Errorf("%s cannot mount projected serviceAccountToken volume", vSrc)
				}
				if ps.ClusterTrustBundle != nil {
					return "UnsafeManifestOverride", fmt.Errorf("%s cannot mount projected clusterTrustBundle volume", vSrc)
				}
				if ps.Secret != nil && ps.Secret.Name != "" {
					secName := ps.Secret.Name
					if isProtectedSecretName(secName) {
						return "ProtectedSecretDenied", fmt.Errorf("%s cannot reference protected secret %q", vSrc, secName)
					}
					if blockSecretRefs {
						return "CallerSecretRefDenied", fmt.Errorf("KladosPolicy forbids caller projected secret %q in %s", secName, vSrc)
					}
				}
			}
		}
	}

	return "", nil
}

func validateContainerSecurityContext(sc *corev1.SecurityContext, source string) (string, error) {
	if sc == nil {
		return "", nil
	}
	if sc.Privileged != nil && *sc.Privileged {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.privileged=true", source)
	}
	if sc.AllowPrivilegeEscalation != nil && *sc.AllowPrivilegeEscalation {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.allowPrivilegeEscalation=true", source)
	}
	if sc.RunAsNonRoot != nil && !*sc.RunAsNonRoot {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.runAsNonRoot=false", source)
	}
	if sc.RunAsUser != nil && *sc.RunAsUser == 0 {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.runAsUser=0", source)
	}
	if sc.RunAsGroup != nil && *sc.RunAsGroup == 0 {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.runAsGroup=0", source)
	}
	if sc.SeccompProfile != nil && sc.SeccompProfile.Type == corev1.SeccompProfileTypeUnconfined {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.seccompProfile.type=Unconfined", source)
	}
	if sc.AppArmorProfile != nil && sc.AppArmorProfile.Type == corev1.AppArmorProfileTypeUnconfined {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.appArmorProfile.type=Unconfined", source)
	}
	if sc.ProcMount != nil && *sc.ProcMount != corev1.DefaultProcMount {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.procMount=%s", source, *sc.ProcMount)
	}
	if sc.SELinuxOptions != nil {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.seLinuxOptions", source)
	}
	if sc.WindowsOptions != nil && sc.WindowsOptions.HostProcess != nil && *sc.WindowsOptions.HostProcess {
		return "UnsafeManifestOverride", fmt.Errorf("%s cannot set securityContext.windowsOptions.hostProcess=true", source)
	}
	if sc.Capabilities != nil {
		for _, capName := range sc.Capabilities.Add {
			if strings.ToUpper(string(capName)) != "NET_BIND_SERVICE" {
				return "UnsafeManifestOverride", fmt.Errorf("%s cannot add Linux capability %q", source, capName)
			}
		}
	}
	return "", nil
}

func isEmptyVolumeSource(src *corev1.VolumeSource) bool {
	if src == nil {
		return true
	}
	b, err := json.Marshal(src)
	if err != nil {
		return false
	}
	return string(b) == "{}"
}
