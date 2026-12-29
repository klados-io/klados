package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// RoutingInfo summarizes the external and mesh routing endpoints computed for a preview service.
type RoutingInfo struct {
	PreviewURL    string
	RoutingHeader string
	MeshRouteName string
}

var invalidRouteNameChars = regexp.MustCompile(`[^a-z0-9.-]+`)

func safeRouteName(parts ...string) string {
	raw := strings.ToLower(strings.Join(parts, "-"))
	name := strings.Trim(invalidRouteNameChars.ReplaceAllString(raw, "-"), "-.")
	if name == "" {
		name = "route"
	}
	if len(name) <= 253 {
		return name
	}
	h := sha256.Sum256([]byte(raw))
	suffix := hex.EncodeToString(h[:4])
	return strings.TrimRight(name[:244], "-.") + "-" + suffix
}

func headerRouteName(httpRouteRef, previewName string) string {
	return safeRouteName(httpRouteRef, "hdr", previewName)
}

func unifiedSubdomainRouteName(httpRouteRef, previewName string) string {
	return safeRouteName(httpRouteRef, "sub", previewName)
}

func serviceSubdomainRouteName(httpRouteRef, targetService, previewName string) string {
	return safeRouteName(httpRouteRef, targetService, "sub", previewName)
}

func meshRouteName(targetService, previewName string) string {
	return safeRouteName(targetService, "mesh", previewName)
}

func effectiveHTTPRouteRef(preview *previewv1alpha1.PreviewEnvironment, svc previewv1alpha1.ServiceOverride) string {
	if svc.HTTPRouteRef != "" {
		return svc.HTTPRouteRef
	}
	if preview.Spec.Routing != nil {
		return preview.Spec.Routing.HTTPRouteRef
	}
	return ""
}

func effectiveSubdomainPrefix(preview *previewv1alpha1.PreviewEnvironment, svc previewv1alpha1.ServiceOverride, multiService bool) string {
	if svc.SubdomainPrefix != "" {
		return svc.SubdomainPrefix
	}
	if multiService {
		return preview.WorkloadNameFor(svc.TargetService)
	}
	return preview.Name
}

func effectiveUnifiedSubdomainPrefix(preview *previewv1alpha1.PreviewEnvironment) string {
	if preview.Spec.Routing != nil && preview.Spec.Routing.SubdomainPrefix != "" {
		return preview.Spec.Routing.SubdomainPrefix
	}
	return preview.Name
}

func isUnifiedSubdomain(preview *previewv1alpha1.PreviewEnvironment, groupSvcs []previewv1alpha1.ServiceOverride) bool {
	if preview.Spec.Routing != nil && preview.Spec.Routing.UnifiedSubdomain != nil {
		return *preview.Spec.Routing.UnifiedSubdomain
	}
	// If multiple services share the same baseline HTTPRoute and none sets a per-service subdomainPrefix,
	// default to unified subdomain so paths like / and /api work together on one origin.
	if len(groupSvcs) > 1 {
		for _, s := range groupSvcs {
			if s.SubdomainPrefix != "" {
				return false
			}
		}
		return true
	}
	return false
}

func servicePort(svc *corev1.Service) gatewayv1.PortNumber {
	if svc != nil && len(svc.Spec.Ports) > 0 {
		return gatewayv1.PortNumber(svc.Spec.Ports[0].Port)
	}
	return gatewayv1.PortNumber(80)
}

// deriveScheme inspects the parent Gateway listener protocol (falling back to https).
func deriveScheme(ctx context.Context, c client.Client, preview *previewv1alpha1.PreviewEnvironment, baseRoute *gatewayv1.HTTPRoute) string {
	if preview.Spec.Routing != nil && preview.Spec.Routing.Scheme != "" {
		return preview.Spec.Routing.Scheme
	}
	if baseRoute == nil || len(baseRoute.Spec.ParentRefs) == 0 {
		return "https"
	}

	ns := preview.Spec.BaseNamespace
	for _, pref := range baseRoute.Spec.ParentRefs {
		if pref.Kind != nil && *pref.Kind != "Gateway" {
			continue
		}
		gwNs := ns
		if pref.Namespace != nil && string(*pref.Namespace) != "" {
			gwNs = string(*pref.Namespace)
		}
		gw := &gatewayv1.Gateway{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: gwNs, Name: string(pref.Name)}, gw); err != nil {
			continue
		}
		foundHTTP := false
		for _, l := range gw.Spec.Listeners {
			if pref.SectionName != nil && *pref.SectionName != "" && l.Name != *pref.SectionName {
				continue
			}
			if l.Protocol == gatewayv1.HTTPSProtocolType || l.Protocol == gatewayv1.TLSProtocolType {
				return "https"
			}
			if l.Protocol == gatewayv1.HTTPProtocolType {
				foundHTTP = true
			}
		}
		if foundHTTP {
			return "http"
		}
	}
	return "https"
}

// buildPreviewHeaderMatch constructs a W3C baggage RegularExpression match
// (for OpenTelemetry auto-propagation across multi-hop GAMMA routes).
func buildPreviewHeaderMatch(preview *previewv1alpha1.PreviewEnvironment) (gatewayv1.HTTPHeaderMatch, string) {
	key := preview.EffectiveBaggageKey()
	val := preview.EffectiveHeaderValue()
	regex := gatewayv1.HeaderMatchRegularExpression
	// Full-string RE2 pattern compatible with Envoy/Cilium safe_regex as well as partial matchers:
	// matches key=val anywhere inside a comma-separated W3C baggage header without matching substrings.
	pattern := fmt.Sprintf(`(?:^|.*,)\s*%s=%s(?:\s*[;,].*|$)`, regexp.QuoteMeta(key), regexp.QuoteMeta(val))
	return gatewayv1.HTTPHeaderMatch{
		Type:  &regex,
		Name:  gatewayv1.HTTPHeaderName("baggage"),
		Value: pattern,
	}, fmt.Sprintf("baggage: %s=%s", key, val)
}

// reconcileAllRouting creates separate preview HTTPRoutes (header, subdomain, and GAMMA mesh)
// without mutating baseline HTTPRoutes, preserving all baseline paths, filters, deny rules, and backend ports.
// It also deletes any stale preview HTTPRoutes left behind by removed services or routing mode changes.
func reconcileAllRouting(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	preview *previewv1alpha1.PreviewEnvironment,
	services []previewv1alpha1.ServiceOverride,
	baselineSvcs map[string]*corev1.Service,
) (map[string]RoutingInfo, error) {
	previewHeaderMatch, routingHeader := buildPreviewHeaderMatch(preview)
	baggageMember := preview.EffectiveBaggageMember()
	mode := preview.EffectiveRoutingMode()
	multiService := len(services) > 1
	ns := preview.Spec.BaseNamespace

	results := make(map[string]RoutingInfo, len(services))
	desiredRoutes := make(map[string]struct{})
	hosts := subdomainHosts{}
	routedServices := map[string]bool{}
	previewBackends := make(map[string]string, len(services))
	for _, svc := range services {
		if baselineSvcs[svc.TargetService] != nil {
			previewBackends[svc.EffectiveServiceName()] = preview.WorkloadNameFor(svc.TargetService)
		}
	}

	// Index any HTTPRouteOverrides supplied via PR manifest diffs.
	routeOverrides := make(map[string]previewv1alpha1.HTTPRouteOverride)
	if preview.Spec.Routing != nil {
		for _, ov := range preview.Spec.Routing.HTTPRouteOverrides {
			if ov.Name != "" {
				routeOverrides[ov.Name] = ov
			}
		}
	}

	// Group services by baseline HTTPRouteRef so shared HTTPRoutes are handled cleanly without collisions.
	routeGroups := make(map[string][]previewv1alpha1.ServiceOverride)
	var routeOrder []string
	for _, svc := range services {
		workloadName := preview.WorkloadNameFor(svc.TargetService)
		bSvc := baselineSvcs[svc.TargetService]
		port := servicePort(bSvc)

		info := RoutingInfo{
			RoutingHeader: routingHeader,
		}
		if bSvc != nil {
			info.PreviewURL = fmt.Sprintf("http://%s.%s.svc:%d", workloadName, ns, port)
		}

		// GAMMA east-west mesh routing targeting the baseline ClusterIP Service.
		if svc.MeshRouting {
			if bSvc == nil {
				return nil, fmt.Errorf("service %q has meshRouting enabled but baseline Service %s/%s was not found",
					svc.TargetService, ns, svc.EffectiveServiceName())
			}
			meshNames, err := reconcileMeshRoutes(ctx, c, scheme, preview, svc, bSvc, previewHeaderMatch)
			if err != nil {
				return nil, err
			}
			if len(meshNames) > 0 {
				info.MeshRouteName = meshNames[0]
				for _, mn := range meshNames {
					desiredRoutes[mn] = struct{}{}
				}
			}
		}

		results[svc.TargetService] = info

		ref := effectiveHTTPRouteRef(preview, svc)
		if ref != "" {
			if _, seen := routeGroups[ref]; !seen {
				routeOrder = append(routeOrder, ref)
			}
			routeGroups[ref] = append(routeGroups[ref], svc)
		}
	}
	// Ensure any HTTPRouteOverride is reconciled even if no service explicitly set httpRouteRef.
	for ovName := range routeOverrides {
		if _, seen := routeGroups[ovName]; !seen {
			routeOrder = append(routeOrder, ovName)
			routeGroups[ovName] = nil
		}
	}
	sort.Strings(routeOrder)

	for _, httpRouteRef := range routeOrder {
		groupSvcs := routeGroups[httpRouteRef]
		ov, hasOverride := routeOverrides[httpRouteRef]

		baseRoute := &gatewayv1.HTTPRoute{}
		getErr := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: httpRouteRef}, baseRoute)
		if getErr != nil {
			if apierrors.IsNotFound(getErr) && hasOverride && ov.CreateIfMissing {
				baseRoute = &gatewayv1.HTTPRoute{
					ObjectMeta: metav1.ObjectMeta{
						Name:      httpRouteRef,
						Namespace: ns,
					},
					Spec: gatewayv1.HTTPRouteSpec{
						CommonRouteSpec: gatewayv1.CommonRouteSpec{
							ParentRefs: append([]gatewayv1.ParentReference(nil), ov.ParentRefs...),
						},
						Hostnames: append([]gatewayv1.Hostname(nil), ov.Hostnames...),
						Rules:     append([]gatewayv1.HTTPRouteRule(nil), ov.Rules...),
					},
				}
			} else {
				return nil, fmt.Errorf("get baseline HTTPRoute %s/%s: %w", ns, httpRouteRef, getErr)
			}
		} else if hasOverride {
			// Overlay PR manifest HTTPRoute changes in-memory without mutating the cluster's baseline HTTPRoute.
			baseRoute = baseRoute.DeepCopy()
			if len(ov.Rules) > 0 {
				baseRoute.Spec.Rules = append([]gatewayv1.HTTPRouteRule(nil), ov.Rules...)
			}
			if len(ov.Hostnames) > 0 {
				baseRoute.Spec.Hostnames = append([]gatewayv1.Hostname(nil), ov.Hostnames...)
			}
			if len(ov.ParentRefs) > 0 {
				baseRoute.Spec.ParentRefs = append([]gatewayv1.ParentReference(nil), ov.ParentRefs...)
			}
		}

		urlScheme := deriveScheme(ctx, c, preview, baseRoute)

		// Map baseline Kubernetes Service name -> preview Service name for every swapped service in this group.
		// When an HTTPRouteOverride is present, also include any other swapped/PR-created service referenced by its rules.
		backendMap := make(map[string]string, len(groupSvcs))
		urlUpdateSvcs := append([]previewv1alpha1.ServiceOverride(nil), groupSvcs...)
		seenUpdateSvc := make(map[string]struct{}, len(groupSvcs))
		for _, svc := range groupSvcs {
			bSvcName := svc.EffectiveServiceName()
			if baselineSvcs[svc.TargetService] == nil {
				return nil, fmt.Errorf("service %q references httpRouteRef %q but baseline Service %s/%s was not found",
					svc.TargetService, httpRouteRef, ns, bSvcName)
			}
			backendMap[bSvcName] = preview.WorkloadNameFor(svc.TargetService)
			seenUpdateSvc[svc.TargetService] = struct{}{}
		}
		if hasOverride {
			referencedBackends := collectRuleBackendServiceNames(baseRoute.Spec.Rules, ns)
			for _, svc := range services {
				bSvcName := svc.EffectiveServiceName()
				if baselineSvcs[svc.TargetService] == nil {
					continue
				}
				if _, ok := backendMap[bSvcName]; !ok {
					if _, referenced := referencedBackends[bSvcName]; referenced {
						backendMap[bSvcName] = preview.WorkloadNameFor(svc.TargetService)
						if _, seen := seenUpdateSvc[svc.TargetService]; !seen {
							urlUpdateSvcs = append(urlUpdateSvcs, svc)
							seenUpdateSvc[svc.TargetService] = struct{}{}
						}
					}
				}
			}
		}

		// 1. Header-based routing (used in header and both modes): create a dedicated preview HTTPRoute
		//    with the same parentRefs & hostnames as baseRoute, copying each matching rule (with ALL filters,
		//    paths, methods, query params, and ports) and adding the preview W3C baggage match. Never mutates baseRoute!
		if mode == previewv1alpha1.RoutingModeHeader || mode == previewv1alpha1.RoutingModeBoth {
			hdrRules := buildHeaderRules(baseRoute.Spec.Rules, ns, backendMap, previewHeaderMatch, baselineSvcs, urlUpdateSvcs)
			if len(hdrRules) > 0 {
				hdrName := headerRouteName(httpRouteRef, preview.Name)
				labels := previewEnvLabels(preview.Name)
				labels["klados.io/route-type"] = "header"
				labels["klados.io/baseline-route"] = httpRouteRef

				desired := &gatewayv1.HTTPRoute{
					ObjectMeta: metav1.ObjectMeta{
						Name:      hdrName,
						Namespace: ns,
						Labels:    labels,
					},
					Spec: gatewayv1.HTTPRouteSpec{
						CommonRouteSpec: *baseRoute.Spec.CommonRouteSpec.DeepCopy(),
						Hostnames:       append([]gatewayv1.Hostname(nil), baseRoute.Spec.Hostnames...),
						Rules:           hdrRules,
					},
				}
				if err := upsertHTTPRoute(ctx, c, scheme, preview, desired); err != nil {
					return nil, fmt.Errorf("reconcile header HTTPRoute %s: %w", hdrName, err)
				}
				desiredRoutes[hdrName] = struct{}{}
			}
		}

		// 2. Direct subdomain-based routing: preserve ALL baseline rules (including auth/CORS/rate-limit filters,
		//    deny rules like /api/v1/internal, and unswapped backends) on the preview hostname(s), injecting the
		//    preview W3C baggage header via RequestHeaderModifier so downstream GAMMA hops route to preview pods.
		hasBaseDomain := preview.Spec.Routing != nil && preview.Spec.Routing.BaseDomain != ""
		unified := isUnifiedSubdomain(preview, urlUpdateSvcs)

		if servesSubdomain(preview) {
			if unified {
				prefix := effectiveUnifiedSubdomainPrefix(preview)
				subName := unifiedSubdomainRouteName(httpRouteRef, preview.Name)
				hostname := gatewayv1.Hostname(fmt.Sprintf("%s.%s", prefix, preview.Spec.Routing.BaseDomain))
				subRules := buildSubdomainRules(baseRoute.Spec.Rules, ns, backendMap, baggageMember, baselineSvcs, urlUpdateSvcs)

				labels := previewEnvLabels(preview.Name)
				labels["klados.io/route-type"] = "subdomain"
				labels["klados.io/baseline-route"] = httpRouteRef

				desired := &gatewayv1.HTTPRoute{
					ObjectMeta: metav1.ObjectMeta{
						Name:      subName,
						Namespace: ns,
						Labels:    labels,
					},
					Spec: gatewayv1.HTTPRouteSpec{
						CommonRouteSpec: *baseRoute.Spec.CommonRouteSpec.DeepCopy(),
						Hostnames:       []gatewayv1.Hostname{hostname},
						Rules:           subRules,
					},
				}
				if err := upsertHTTPRoute(ctx, c, scheme, preview, desired); err != nil {
					return nil, fmt.Errorf("reconcile unified subdomain HTTPRoute %s: %w", subName, err)
				}
				desiredRoutes[subName] = struct{}{}
				hosts.add(httpRouteRef, desired, baseRoute, func(ref string) string { return unifiedSubdomainRouteName(ref, preview.Name) }, previewBackends)

				u := fmt.Sprintf("%s://%s.%s", urlScheme, prefix, preview.Spec.Routing.BaseDomain)
				for _, svc := range urlUpdateSvcs {
					info := results[svc.TargetService]
					info.PreviewURL = u
					results[svc.TargetService] = info
				}
			} else {
				for _, svc := range urlUpdateSvcs {
					prefix := effectiveSubdomainPrefix(preview, svc, multiService)
					subName := serviceSubdomainRouteName(httpRouteRef, svc.TargetService, preview.Name)
					hostname := gatewayv1.Hostname(fmt.Sprintf("%s.%s", prefix, preview.Spec.Routing.BaseDomain))
					singleMap := map[string]string{
						svc.EffectiveServiceName(): preview.WorkloadNameFor(svc.TargetService),
					}
					subRules := buildSubdomainRules(baseRoute.Spec.Rules, ns, singleMap, baggageMember, baselineSvcs, []previewv1alpha1.ServiceOverride{svc})

					labels := previewManagedLabels(preview.Name, svc.TargetService)
					labels["klados.io/route-type"] = "subdomain"
					labels["klados.io/baseline-route"] = httpRouteRef

					desired := &gatewayv1.HTTPRoute{
						ObjectMeta: metav1.ObjectMeta{
							Name:      subName,
							Namespace: ns,
							Labels:    labels,
						},
						Spec: gatewayv1.HTTPRouteSpec{
							CommonRouteSpec: *baseRoute.Spec.CommonRouteSpec.DeepCopy(),
							Hostnames:       []gatewayv1.Hostname{hostname},
							Rules:           subRules,
						},
					}
					if err := upsertHTTPRoute(ctx, c, scheme, preview, desired); err != nil {
						return nil, fmt.Errorf("reconcile subdomain HTTPRoute %s: %w", subName, err)
					}
					desiredRoutes[subName] = struct{}{}
					routedServices[svc.EffectiveServiceName()] = true
					hosts.add(httpRouteRef, desired, baseRoute, func(ref string) string {
						return serviceSubdomainRouteName(ref, svc.TargetService, preview.Name)
					}, singleMap)

					info := results[svc.TargetService]
					info.PreviewURL = fmt.Sprintf("%s://%s.%s", urlScheme, prefix, preview.Spec.Routing.BaseDomain)
					results[svc.TargetService] = info
				}
			}
		} else if hasBaseDomain {
			// Header-only mode with BaseDomain: report base URL using derived scheme.
			u := fmt.Sprintf("%s://%s", urlScheme, preview.Spec.Routing.BaseDomain)
			for _, svc := range urlUpdateSvcs {
				info := results[svc.TargetService]
				info.PreviewURL = u
				results[svc.TargetService] = info
			}
		}
	}

	// Swapped services without their own per-service subdomain still route to the preview on sibling routes.
	for baseSvc, previewSvc := range previewBackends {
		if routedServices[baseSvc] {
			continue
		}
		for _, host := range hosts {
			host.backends[baseSvc] = previewSvc
		}
	}

	// Mount any ExtraHTTPRouteRefs onto the preview subdomain hostname, such as routes of another baseline hostname.
	if servesSubdomain(preview) && len(preview.Spec.Routing.ExtraHTTPRouteRefs) > 0 {
		prefix := effectiveUnifiedSubdomainPrefix(preview)
		if len(services) == 1 && services[0].SubdomainPrefix != "" &&
			(preview.Spec.Routing.UnifiedSubdomain == nil || !*preview.Spec.Routing.UnifiedSubdomain) {
			prefix = services[0].SubdomainPrefix
		}
		hostname := gatewayv1.Hostname(fmt.Sprintf("%s.%s", prefix, preview.Spec.Routing.BaseDomain))
		for _, extraRef := range preview.Spec.Routing.ExtraHTTPRouteRefs {
			if extraRef == "" {
				continue
			}
			if _, alreadyHandled := routeGroups[extraRef]; alreadyHandled {
				continue
			}
			extraBase := &gatewayv1.HTTPRoute{}
			if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: extraRef}, extraBase); err != nil {
				return nil, fmt.Errorf("get extra baseline HTTPRoute %s/%s: %w", ns, extraRef, err)
			}
			subName := unifiedSubdomainRouteName(extraRef, preview.Name)
			labels := previewEnvLabels(preview.Name)
			labels["klados.io/route-type"] = "subdomain"
			labels["klados.io/baseline-route"] = extraRef
			desired := &gatewayv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      subName,
					Namespace: ns,
					Labels:    labels,
				},
				Spec: gatewayv1.HTTPRouteSpec{
					CommonRouteSpec: *extraBase.Spec.CommonRouteSpec.DeepCopy(),
					Hostnames:       []gatewayv1.Hostname{hostname},
					Rules:           buildSubdomainRules(extraBase.Spec.Rules, ns, previewBackends, baggageMember, nil, nil),
				},
			}
			if err := upsertHTTPRoute(ctx, c, scheme, preview, desired); err != nil {
				return nil, fmt.Errorf("reconcile extra subdomain HTTPRoute %s: %w", subName, err)
			}
			desiredRoutes[subName] = struct{}{}
			hosts.add(extraRef, desired, nil, func(ref string) string { return unifiedSubdomainRouteName(ref, preview.Name) }, nil)
		}
	}

	if err := reconcileSiblingRoutes(ctx, c, scheme, preview, hosts, desiredRoutes); err != nil {
		return nil, err
	}

	// Clean up stale preview HTTPRoutes (e.g. removed services or changed routing mode).
	if err := cleanupStaleRoutes(ctx, c, ns, preview.Name, desiredRoutes); err != nil {
		return nil, err
	}

	return results, nil
}

// buildHeaderRules clones every baseline rule that targets a swapped service, preserving all
// baseline Matches (paths, methods, queryParams, headers), Filters, Timeouts, and BackendRef ports,
// and appending the preview header/baggage match to every Match entry.
func buildHeaderRules(
	baseRules []gatewayv1.HTTPRouteRule,
	baseNamespace string,
	backendMap map[string]string,
	previewHeader gatewayv1.HTTPHeaderMatch,
	baselineSvcs map[string]*corev1.Service,
	groupSvcs []previewv1alpha1.ServiceOverride,
) []gatewayv1.HTTPRouteRule {

	var out []gatewayv1.HTTPRouteRule
	for _, rule := range baseRules {
		cloned := rule.DeepCopy()
		matched := rewriteRuleBackends(cloned, baseNamespace, backendMap)
		if !matched {
			continue
		}
		if len(cloned.Matches) == 0 {
			cloned.Matches = []gatewayv1.HTTPRouteMatch{
				{Headers: []gatewayv1.HTTPHeaderMatch{previewHeader}},
			}
		} else {
			for i := range cloned.Matches {
				cloned.Matches[i].Headers = upsertHeaderMatch(cloned.Matches[i].Headers, previewHeader)
			}
		}
		out = append(out, *cloned)
	}

	// Fallback if baseline route had no rules referencing any swapped backend explicitly
	// (for example, a route with empty rules in a test fixture): emit a single rule per swapped service.
	if len(out) == 0 && len(baseRules) == 0 {
		for _, svc := range groupSvcs {
			port := servicePort(baselineSvcs[svc.TargetService])
			out = append(out, gatewayv1.HTTPRouteRule{
				Matches: []gatewayv1.HTTPRouteMatch{
					{Headers: []gatewayv1.HTTPHeaderMatch{previewHeader}},
				},
				BackendRefs: []gatewayv1.HTTPBackendRef{
					{
						BackendRef: gatewayv1.BackendRef{
							BackendObjectReference: gatewayv1.BackendObjectReference{
								Name: gatewayv1.ObjectName(backendMap[svc.EffectiveServiceName()]),
								Port: &port,
							},
						},
					},
				},
			})
		}
	}

	return out
}

// buildSubdomainRules clones ALL baseline rules (preserving every path, filter, deny rule,
// and unswapped backend), replaces BackendRefs targeting swapped services, and attaches a
// RequestHeaderModifier setting "baggage: <baggageMember>" on backend-forwarding rules so
// browser requests to preview subdomains automatically propagate W3C baggage to GAMMA mesh hops.
func buildSubdomainRules(
	baseRules []gatewayv1.HTTPRouteRule,
	baseNamespace string,
	backendMap map[string]string,
	baggageMember string,
	baselineSvcs map[string]*corev1.Service,
	groupSvcs []previewv1alpha1.ServiceOverride,
) []gatewayv1.HTTPRouteRule {
	if len(baseRules) == 0 {
		var out []gatewayv1.HTTPRouteRule
		for _, svc := range groupSvcs {
			port := servicePort(baselineSvcs[svc.TargetService])
			rule := gatewayv1.HTTPRouteRule{
				BackendRefs: []gatewayv1.HTTPBackendRef{
					{
						BackendRef: gatewayv1.BackendRef{
							BackendObjectReference: gatewayv1.BackendObjectReference{
								Name: gatewayv1.ObjectName(backendMap[svc.EffectiveServiceName()]),
								Port: &port,
							},
						},
					},
				},
			}
			applyBaggageHeaderFilter(&rule, baggageMember)
			out = append(out, rule)
		}
		return out
	}

	out := make([]gatewayv1.HTTPRouteRule, 0, len(baseRules))
	for _, rule := range baseRules {
		cloned := rule.DeepCopy()
		rewriteRuleBackends(cloned, baseNamespace, backendMap)
		if len(cloned.BackendRefs) > 0 && !hasRequestRedirectFilter(cloned) {
			applyBaggageHeaderFilter(cloned, baggageMember)
		}
		out = append(out, *cloned)
	}
	return out
}

func hasRequestRedirectFilter(rule *gatewayv1.HTTPRouteRule) bool {
	for _, f := range rule.Filters {
		if f.Type == gatewayv1.HTTPRouteFilterRequestRedirect || f.RequestRedirect != nil {
			return true
		}
	}
	return false
}

// applyBaggageHeaderFilter sets "baggage: <baggageMember>" via Gateway API RequestHeaderModifier.
// If the rule already has a RequestHeaderModifier filter, the header is merged into it so the
// rule remains compliant with Gateway API's single RequestHeaderModifier-per-rule requirement.
func applyBaggageHeaderFilter(rule *gatewayv1.HTTPRouteRule, baggageMember string) {
	if baggageMember == "" {
		return
	}
	target := gatewayv1.HTTPHeader{
		Name:  gatewayv1.HTTPHeaderName("baggage"),
		Value: baggageMember,
	}
	for i := range rule.Filters {
		f := &rule.Filters[i]
		if f.Type == gatewayv1.HTTPRouteFilterRequestHeaderModifier {
			if f.RequestHeaderModifier == nil {
				f.RequestHeaderModifier = &gatewayv1.HTTPHeaderFilter{}
			}
			mod := f.RequestHeaderModifier
			replaced := false
			for j := range mod.Set {
				if strings.EqualFold(string(mod.Set[j].Name), "baggage") {
					mod.Set[j] = target
					replaced = true
					break
				}
			}
			if !replaced {
				mod.Set = append(mod.Set, target)
			}
			if len(mod.Add) > 0 {
				filtered := mod.Add[:0]
				for _, h := range mod.Add {
					if !strings.EqualFold(string(h.Name), "baggage") {
						filtered = append(filtered, h)
					}
				}
				mod.Add = filtered
			}
			if len(mod.Remove) > 0 {
				filtered := mod.Remove[:0]
				for _, name := range mod.Remove {
					if !strings.EqualFold(name, "baggage") {
						filtered = append(filtered, name)
					}
				}
				mod.Remove = filtered
			}
			return
		}
	}
	rule.Filters = append(rule.Filters, gatewayv1.HTTPRouteFilter{
		Type: gatewayv1.HTTPRouteFilterRequestHeaderModifier,
		RequestHeaderModifier: &gatewayv1.HTTPHeaderFilter{
			Set: []gatewayv1.HTTPHeader{target},
		},
	})
}

func collectRuleBackendServiceNames(rules []gatewayv1.HTTPRouteRule, baseNamespace string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, rule := range rules {
		for _, ref := range rule.BackendRefs {
			if ref.Kind != nil && *ref.Kind != "" && *ref.Kind != "Service" {
				continue
			}
			if ref.Namespace != nil && string(*ref.Namespace) != "" && string(*ref.Namespace) != baseNamespace {
				continue
			}
			out[string(ref.Name)] = struct{}{}
		}
	}
	return out
}

// rewriteRuleBackends rewrites any same-namespace Service BackendRef matching a key in backendMap
// to the preview Service name, preserving Port, Weight, Filters, Group, Kind, and Namespace.
// Cross-namespace BackendRefs are left untouched so traffic to foreign namespaces is never corrupted.
func rewriteRuleBackends(rule *gatewayv1.HTTPRouteRule, baseNamespace string, backendMap map[string]string) bool {
	matched := false
	for i := range rule.BackendRefs {
		ref := &rule.BackendRefs[i]
		// Only rewrite Service backends (empty Kind or "Service").
		if ref.Kind != nil && *ref.Kind != "" && *ref.Kind != "Service" {
			continue
		}
		// Never rewrite BackendRefs targeting a different namespace.
		if ref.Namespace != nil && string(*ref.Namespace) != "" && string(*ref.Namespace) != baseNamespace {
			continue
		}
		if previewName, ok := backendMap[string(ref.Name)]; ok {
			ref.Name = gatewayv1.ObjectName(previewName)
			matched = true
		}
	}
	return matched
}

func upsertHeaderMatch(headers []gatewayv1.HTTPHeaderMatch, target gatewayv1.HTTPHeaderMatch) []gatewayv1.HTTPHeaderMatch {
	for i := range headers {
		if strings.EqualFold(string(headers[i].Name), string(target.Name)) {
			headers[i] = target
			return headers
		}
	}
	return append(headers, target)
}

func upsertHTTPRoute(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	preview *previewv1alpha1.PreviewEnvironment,
	desired *gatewayv1.HTTPRoute,
) error {
	setOwnerRefIfSameNamespace(preview, desired, scheme)

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing := &gatewayv1.HTTPRoute{}
		err := c.Get(ctx, types.NamespacedName{Namespace: desired.Namespace, Name: desired.Name}, existing)
		if apierrors.IsNotFound(err) {
			return c.Create(ctx, desired.DeepCopy())
		}
		if err != nil {
			return err
		}
		if ownerErr := assertOwnedByPreview("HTTPRoute", existing, preview.Name); ownerErr != nil {
			return ownerErr
		}
		existing.Labels = desired.Labels
		existing.Spec = desired.Spec
		setOwnerRefIfSameNamespace(preview, existing, scheme)
		return c.Update(ctx, existing)
	})
}

// meshRoutePorts returns the Service ports to route through the mesh: ports, or the Service's first port when
// ports is empty. It never defaults to every port, because Cilium ignores parentRefs[].port and merges the
// routes of one Service, which sends calls for one port to another (https://github.com/cilium/cilium/pull/49327).
func meshRoutePorts(svc *corev1.Service, ports []int32) ([]gatewayv1.PortNumber, error) {
	if svc == nil || len(svc.Spec.Ports) == 0 {
		name := ""
		if svc != nil {
			name = svc.Name
		}
		return nil, fmt.Errorf("meshRouting: Service %s has no ports", name)
	}
	if len(ports) == 0 {
		return []gatewayv1.PortNumber{gatewayv1.PortNumber(svc.Spec.Ports[0].Port)}, nil
	}
	out := make([]gatewayv1.PortNumber, 0, len(ports))
	for _, p := range ports {
		if !slices.ContainsFunc(svc.Spec.Ports, func(sp corev1.ServicePort) bool { return sp.Port == p }) {
			return nil, fmt.Errorf("meshPorts: Service %s has no port %d", svc.Name, p)
		}
		if !slices.Contains(out, gatewayv1.PortNumber(p)) {
			out = append(out, gatewayv1.PortNumber(p))
		}
	}
	return out, nil
}

// reconcileMeshRoutes creates or updates a GAMMA east-west HTTPRoute for each port from meshRoutePorts.
// The first port uses "<target>-mesh-<preview>", the others "<target>-mesh-p<port>-<preview>".
func reconcileMeshRoutes(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	preview *previewv1alpha1.PreviewEnvironment,
	svc previewv1alpha1.ServiceOverride,
	baselineSvc *corev1.Service,
	previewHeader gatewayv1.HTTPHeaderMatch,
) ([]string, error) {
	ports, err := meshRoutePorts(baselineSvc, svc.MeshPorts)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(ports))
	for i, p := range ports {
		routeName := meshRouteName(svc.TargetService, preview.Name)
		if i > 0 {
			routeName = safeRouteName(svc.TargetService, "mesh", fmt.Sprintf("p%d", p), preview.Name)
		}
		if err := reconcileMeshRouteForPort(ctx, c, scheme, preview, svc, routeName, p, previewHeader); err != nil {
			return nil, err
		}
		names = append(names, routeName)
	}
	return names, nil
}

func reconcileMeshRouteForPort(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	preview *previewv1alpha1.PreviewEnvironment,
	svc previewv1alpha1.ServiceOverride,
	name string,
	port gatewayv1.PortNumber,
	previewHeader gatewayv1.HTTPHeaderMatch,
) error {
	ns := preview.Spec.BaseNamespace
	workloadName := preview.WorkloadNameFor(svc.TargetService)
	baselineSvcName := svc.EffectiveServiceName()

	labels := previewManagedLabels(preview.Name, svc.TargetService)
	labels[labelRouteType] = "gamma-mesh"

	desired := &gatewayv1.HTTPRoute{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels:    labels,
		},
		Spec: meshRouteSpec(baselineSvcName, workloadName, port, &previewHeader),
	}

	if err := upsertHTTPRoute(ctx, c, scheme, preview, desired); err != nil {
		return fmt.Errorf("reconcile GAMMA mesh HTTPRoute %s: %w", name, err)
	}
	return nil
}

// meshRouteSpec routes a baseline Service's port to itself, and calls with previewHeader, if set, to previewSvc.
func meshRouteSpec(baselineSvc, previewSvc string, port gatewayv1.PortNumber, previewHeader *gatewayv1.HTTPHeaderMatch) gatewayv1.HTTPRouteSpec {
	coreGroup := gatewayv1.Group("")
	serviceKind := gatewayv1.Kind("Service")
	backend := func(name string) []gatewayv1.HTTPBackendRef {
		return []gatewayv1.HTTPBackendRef{{BackendRef: gatewayv1.BackendRef{
			BackendObjectReference: gatewayv1.BackendObjectReference{Name: gatewayv1.ObjectName(name), Port: &port},
		}}}
	}
	rules := []gatewayv1.HTTPRouteRule{{BackendRefs: backend(baselineSvc)}}
	if previewHeader != nil {
		rules = append([]gatewayv1.HTTPRouteRule{{
			Matches:     []gatewayv1.HTTPRouteMatch{{Headers: []gatewayv1.HTTPHeaderMatch{*previewHeader}}},
			BackendRefs: backend(previewSvc),
		}}, rules...)
	}
	return gatewayv1.HTTPRouteSpec{
		CommonRouteSpec: gatewayv1.CommonRouteSpec{ParentRefs: []gatewayv1.ParentReference{{
			Group: &coreGroup,
			Kind:  &serviceKind,
			Name:  gatewayv1.ObjectName(baselineSvc),
			Port:  &port,
		}}},
		Rules: rules,
	}
}

func cleanupStaleRoutes(ctx context.Context, c client.Client, ns, previewName string, desired map[string]struct{}) error {
	routes := &gatewayv1.HTTPRouteList{}
	if err := c.List(ctx, routes, client.InNamespace(ns), client.MatchingLabels(previewEnvLabels(previewName))); err != nil {
		return fmt.Errorf("list preview HTTPRoutes: %w", err)
	}
	for i := range routes.Items {
		r := &routes.Items[i]
		if _, keep := desired[r.Name]; keep {
			continue
		}
		if err := c.Delete(ctx, r); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete stale HTTPRoute %s: %w", r.Name, err)
		}
	}
	return nil
}

// cleanupRouting deletes ONLY Klados-managed HTTPRoutes labeled for this preview environment.
// It never modifies or strips rules from baseline staging HTTPRoutes (R11).
func cleanupRouting(ctx context.Context, c client.Client, preview *previewv1alpha1.PreviewEnvironment) error {
	ns := preview.Spec.BaseNamespace

	routes := &gatewayv1.HTTPRouteList{}
	if err := c.List(ctx, routes, client.InNamespace(ns), client.MatchingLabels(previewEnvLabels(preview.Name))); err != nil {
		return fmt.Errorf("list preview HTTPRoutes: %w", err)
	}
	for i := range routes.Items {
		if delErr := c.Delete(ctx, &routes.Items[i]); delErr != nil && !apierrors.IsNotFound(delErr) {
			return fmt.Errorf("delete preview HTTPRoute %s: %w", routes.Items[i].Name, delErr)
		}
	}

	return nil
}
