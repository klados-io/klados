package controller

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// subdomainHost collects what a preview hostname serves, so that the other routes of the baseline hostname can join it.
type subdomainHost struct {
	routeName func(baselineRoute string) string
	backends  map[string]string // baseline Service name -> preview Service name
	baselines []gatewayv1.HTTPRoute
	mounted   map[string]*gatewayv1.HTTPRoute // baseline route name -> its copy
}

type subdomainHosts map[gatewayv1.Hostname]*subdomainHost

// add records that copied, a copy of the route ref, serves a preview hostname. A nil baseline is a route the user
// listed by name: it doesn't bring its siblings.
func (h subdomainHosts) add(ref string, copied, baseline *gatewayv1.HTTPRoute, routeName func(string) string, backends map[string]string) {
	hostname := copied.Spec.Hostnames[0]
	host := h[hostname]
	if host == nil {
		host = &subdomainHost{routeName: routeName, backends: map[string]string{}, mounted: map[string]*gatewayv1.HTTPRoute{}}
		h[hostname] = host
	}
	maps.Copy(host.backends, backends)
	host.mounted[ref] = copied
	if baseline != nil {
		host.baselines = append(host.baselines, *baseline)
	}
}

func servesSubdomain(preview *previewv1alpha1.PreviewEnvironment) bool {
	mode := preview.EffectiveRoutingMode()
	return (mode == previewv1alpha1.RoutingModeSubdomain || mode == previewv1alpha1.RoutingModeBoth) &&
		preview.Spec.Routing != nil && preview.Spec.Routing.BaseDomain != ""
}

// reconcileSiblingRoutes copies the baseline routes that share a gateway and a hostname with the routes of the
// swapped services onto the preview hostname. Without them, the preview hostname answers differently from the
// baseline: a path of an unswapped service reaches a shorter prefix, and a deny rule in a route of its own is missing.
func reconcileSiblingRoutes(
	ctx context.Context,
	c client.Client,
	scheme *runtime.Scheme,
	preview *previewv1alpha1.PreviewEnvironment,
	hosts subdomainHosts,
	desiredRoutes map[string]struct{},
) error {
	if len(hosts) == 0 {
		return nil
	}
	ns := preview.Spec.BaseNamespace
	all := &gatewayv1.HTTPRouteList{}
	if err := c.List(ctx, all, client.InNamespace(ns)); err != nil {
		return fmt.Errorf("list baseline HTTPRoutes: %w", err)
	}
	for _, hostname := range slices.Sorted(maps.Keys(hosts)) {
		host := hosts[hostname]
		for _, sibling := range siblingRoutes(all.Items, ns, host.baselines) {
			if host.mounted[sibling.Name] != nil {
				continue
			}
			name := host.routeName(sibling.Name)
			labels := previewEnvLabels(preview.Name)
			labels[labelRouteType] = "subdomain"
			if len(sibling.Name) <= 63 { // the limit of a label value
				labels["klados.io/baseline-route"] = sibling.Name
			}
			parentRefs := sharedParentRefs(ns, host.baselines, &sibling)
			desired := &gatewayv1.HTTPRoute{Spec: *sibling.Spec.DeepCopy()}
			desired.Name, desired.Namespace, desired.Labels = name, ns, labels
			desired.Spec.ParentRefs = parentRefs
			desired.Spec.Hostnames = []gatewayv1.Hostname{hostname}
			desired.Spec.Rules = buildSubdomainRules(withoutMountedMatches(desired, ns, host.mounted), ns, host.backends, preview.EffectiveBaggageMember(), nil, nil)
			if len(desired.Spec.Rules) == 0 {
				continue
			}
			if err := upsertHTTPRoute(ctx, c, scheme, preview, desired); err != nil {
				return fmt.Errorf("reconcile sibling subdomain HTTPRoute %s: %w", name, err)
			}
			desiredRoutes[name] = struct{}{}
		}
	}
	return nil
}

// siblingRoutes returns the routes, sorted by name, that serve the same gateway and hostname as one of baselines.
// A route with a wider hostname, such as a wildcard, is left out: the gateway already uses it for the preview
// hostname where it covers it, with the same lower priority as on the baseline hostname. A copy would raise that.
func siblingRoutes(all []gatewayv1.HTTPRoute, ns string, baselines []gatewayv1.HTTPRoute) []gatewayv1.HTTPRoute {
	var out []gatewayv1.HTTPRoute
	for _, route := range all {
		if route.Labels["app.kubernetes.io/managed-by"] == "klados" || route.Labels[labelRouteType] != "" || !route.DeletionTimestamp.IsZero() {
			continue // made by Klados, or on its way out
		}
		if slices.ContainsFunc(baselines, func(b gatewayv1.HTTPRoute) bool {
			return isSiblingOf(ns, b, route)
		}) {
			out = append(out, route)
		}
	}
	slices.SortFunc(out, func(a, b gatewayv1.HTTPRoute) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func isSiblingOf(ns string, baseline, candidate gatewayv1.HTTPRoute) bool {
	if baseline.Name == candidate.Name || !sharesHostname(baseline.Spec.Hostnames, candidate.Spec.Hostnames) {
		return false
	}
	// Without hostnames on either route, listeners are what separate apps on a shared Gateway.
	sameListener := len(baseline.Spec.Hostnames) == 0 && len(candidate.Spec.Hostnames) == 0
	return sharesGateway(ns, baseline.Spec.ParentRefs, candidate.Spec.ParentRefs, sameListener)
}

// sharedParentRefs keeps only the parentRefs of sibling that attach to a Gateway (and listener, when neither
// route sets hostnames) shared with one of baselines, so a multi-Gateway sibling doesn't attach to unrelated Gateways.
func sharedParentRefs(ns string, baselines []gatewayv1.HTTPRoute, sibling *gatewayv1.HTTPRoute) []gatewayv1.ParentReference {
	var out []gatewayv1.ParentReference
	for _, ref := range sibling.Spec.ParentRefs {
		if slices.ContainsFunc(baselines, func(b gatewayv1.HTTPRoute) bool {
			if b.Name == sibling.Name || !sharesHostname(b.Spec.Hostnames, sibling.Spec.Hostnames) {
				return false
			}
			sameListener := len(b.Spec.Hostnames) == 0 && len(sibling.Spec.Hostnames) == 0
			return sharesGateway(ns, b.Spec.ParentRefs, []gatewayv1.ParentReference{ref}, sameListener)
		}) {
			out = append(out, *ref.DeepCopy())
		}
	}
	return out
}

func sharesHostname(a, b []gatewayv1.Hostname) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	return slices.ContainsFunc(a, func(x gatewayv1.Hostname) bool {
		return slices.ContainsFunc(b, func(y gatewayv1.Hostname) bool { return strings.EqualFold(string(x), string(y)) })
	})
}

// sharesGateway reports whether two routes attach to the same Gateway, and with sameListener to a common listener.
func sharesGateway(ns string, a, b []gatewayv1.ParentReference, sameListener bool) bool {
	return slices.ContainsFunc(a, func(x gatewayv1.ParentReference) bool {
		return slices.ContainsFunc(b, func(y gatewayv1.ParentReference) bool {
			if gatewayKey(ns, x) == "" || gatewayKey(ns, x) != gatewayKey(ns, y) {
				return false
			}
			return !sameListener ||
				(x.SectionName == nil || *x.SectionName == "" || y.SectionName == nil || *y.SectionName == "" || *x.SectionName == *y.SectionName) &&
					(x.Port == nil || y.Port == nil || *x.Port == *y.Port)
		})
	})
}

func gatewayKey(ns string, ref gatewayv1.ParentReference) string {
	if ref.Group != nil && *ref.Group != "" && *ref.Group != gatewayv1.GroupName {
		return ""
	}
	if ref.Kind != nil && *ref.Kind != "" && *ref.Kind != "Gateway" {
		return ""
	}
	if ref.Namespace != nil && *ref.Namespace != "" {
		ns = string(*ref.Namespace)
	}
	return ns + "/" + string(ref.Name)
}

// withoutMountedMatches returns the rules of a sibling without the matches that a mounted route already has. One
// preview hostname can join several baseline hostnames, and the "/" of an unswapped service must not compete with
// the "/" of a swapped one.
func withoutMountedMatches(sibling *gatewayv1.HTTPRoute, ns string, mounted map[string]*gatewayv1.HTTPRoute) []gatewayv1.HTTPRouteRule {
	var taken []gatewayv1.HTTPRouteMatch
	for _, m := range mounted {
		if sharesGateway(ns, m.Spec.ParentRefs, sibling.Spec.ParentRefs, true) {
			for _, rule := range m.Spec.Rules {
				taken = append(taken, defaultedMatches(rule)...)
			}
		}
	}
	var out []gatewayv1.HTTPRouteRule
	for _, rule := range sibling.Spec.Rules {
		rule.Matches = slices.DeleteFunc(defaultedMatches(rule), func(m gatewayv1.HTTPRouteMatch) bool {
			return slices.ContainsFunc(taken, func(t gatewayv1.HTTPRouteMatch) bool { return equality.Semantic.DeepEqual(m, t) })
		})
		if len(rule.Matches) > 0 {
			out = append(out, rule)
		}
	}
	return out
}

// defaultedMatches returns a copy of the matches of a rule with the Gateway API defaults filled in.
func defaultedMatches(rule gatewayv1.HTTPRouteRule) []gatewayv1.HTTPRouteMatch {
	matches := rule.DeepCopy().Matches
	if len(matches) == 0 {
		matches = []gatewayv1.HTTPRouteMatch{{}}
	}
	for i := range matches {
		prefix, root := gatewayv1.PathMatchPathPrefix, "/"
		if matches[i].Path == nil {
			matches[i].Path = &gatewayv1.HTTPPathMatch{}
		}
		if matches[i].Path.Type == nil {
			matches[i].Path.Type = &prefix
		}
		if matches[i].Path.Value == nil {
			matches[i].Path.Value = &root
		}
		for j := range matches[i].Headers {
			if matches[i].Headers[j].Type == nil {
				exact := gatewayv1.HeaderMatchExact
				matches[i].Headers[j].Type = &exact
			}
		}
		for j := range matches[i].QueryParams {
			if matches[i].QueryParams[j].Type == nil {
				exact := gatewayv1.QueryParamMatchExact
				matches[i].QueryParams[j].Type = &exact
			}
		}
	}
	return matches
}
