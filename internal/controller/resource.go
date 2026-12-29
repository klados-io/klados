package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// origin says who wrote a value. The further from the platform team, the less it may decide.
type origin int

const (
	fromPlatform origin = iota // a ResourceClass, or something Klados made
	fromProfile
	fromCaller
)

// value is a rendered string. Secret values may only go into Secrets and outputs.
type value struct {
	text   string
	secret bool
	origin origin
}

// vars holds the values of placeholders by name, for example "Param.size".
type vars map[string]value

// A placeholder is {{.Name}}, or with a function: {{urlquery .Name}} escapes the value for a URL, and
// {{int .Name}} makes a number. That one must be the whole string.
var placeholderRe = regexp.MustCompile(`\{\{\s*(?:(urlquery|int)\s+)?\.([A-Za-z0-9_.-]+)\s*\}\}`)

// render replaces the placeholders in s. An unknown one is an error, so a typo never ends up in an object.
func (v vars) render(s string) (value, error) {
	var out value
	var err error
	out.text = placeholderRe.ReplaceAllStringFunc(s, func(match string) string {
		groups := placeholderRe.FindStringSubmatch(match)
		val, ok := v[groups[2]]
		if !ok {
			if err == nil {
				err = fmt.Errorf("unknown placeholder %s", match)
			}
			return match
		}
		out.secret = out.secret || val.secret
		out.origin = max(out.origin, val.origin)
		if groups[1] == "int" && match != s && err == nil {
			err = fmt.Errorf("%s must be the whole value", match)
		}
		if groups[1] == "urlquery" {
			return strings.ReplaceAll(url.QueryEscape(val.text), "+", "%20")
		}
		return val.text
	})
	return out, err
}

// secretPickers are the fields that choose which Secret or ServiceAccount an object uses.
var secretPickers = map[string]bool{
	"secretKeyRef": true, "secretRef": true, "secretName": true, "secret": true,
	"serviceAccountName": true, "serviceAccount": true, "imagePullSecrets": true,
}

// objectRenderer renders the strings of a Kubernetes object.
type objectRenderer struct {
	vars         vars
	isSecret     bool // the object is a Secret, so it may contain secret values
	rejectCaller bool // no placeholder may come from the preview (shared across previews)
	checkImage   func(image string) error
}

func (r objectRenderer) render(node any, field string, picksSecret bool) (any, error) {
	switch n := node.(type) {
	case string:
		val, err := r.vars.render(n)
		if err != nil {
			return nil, err
		}
		if r.rejectCaller && val.origin == fromCaller {
			return nil, fmt.Errorf("%s uses a value from the preview, but all previews share the result; only a ServiceProfile may set it", field)
		}
		if val.secret && !r.isSecret {
			return nil, fmt.Errorf("%s contains a secret value; use a secretKeyRef to {{.SecretName}} instead", field)
		}
		if picksSecret && val.origin == fromCaller {
			return nil, fmt.Errorf("%s takes the name of a Secret or ServiceAccount from the preview; only a ServiceProfile may choose it", field)
		}
		if (field == "image" || field == "imageName") && val.origin > fromPlatform && r.checkImage != nil {
			if err := r.checkImage(val.text); err != nil {
				return nil, err
			}
		}
		if m := placeholderRe.FindStringSubmatch(n); m != nil && m[1] == "int" {
			number, err := strconv.ParseInt(val.text, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s must be a number, not %q", field, val.text)
			}
			return number, nil
		}
		return val.text, nil
	case map[string]any:
		out := make(map[string]any, len(n))
		for k, v := range n {
			rendered, err := r.render(v, k, picksSecret || secretPickers[k])
			if err != nil {
				return nil, err
			}
			out[k] = rendered
		}
		return out, nil
	case []any:
		out := make([]any, len(n))
		for i, v := range n {
			rendered, err := r.render(v, field, picksSecret)
			if err != nil {
				return nil, err
			}
			out[i] = rendered
		}
		return out, nil
	default:
		return node, nil
	}
}

// resolvedResource is a resource after its ServiceProfile and PreviewEnvironment definitions are merged.
type resolvedResource struct {
	previewv1alpha1.ResourceSpec
	origin       origin            // who chose the class or the source
	paramOrigins map[string]origin // who set each param
	bindings     []resourceBinding
}

// resourceBinding gives the outputs of a resource to services as environment variables.
type resourceBinding struct {
	services []string          // empty = all services of the preview
	env      map[string]string // empty = the default of the class
	profile  bool              // hooks of ServiceProfiles get the variables too
	hookOnly bool              // only those hooks get them, because the preview chose others for the services
}

// profileResources are the resources of one ServiceProfile that applies to a preview.
type profileResources struct {
	profile   string
	locked    bool
	workloads []string
	resources []previewv1alpha1.ResourceSpec
}

// mergeResources combines the resources of the matched ServiceProfiles with those of the preview, by name.
// A preview may change what an unlocked profile defines, but only add services to what a locked one defines.
func mergeResources(caller []previewv1alpha1.ResourceSpec, profiles []profileResources) ([]resolvedResource, string, error) {
	var out []*resolvedResource
	find := func(name string) *resolvedResource {
		for _, r := range out {
			if r.Name == name {
				return r
			}
		}
		return nil
	}
	definedBy := map[string]profileResources{}
	for _, p := range profiles {
		for _, spec := range p.resources {
			if !spec.IsEnabled() {
				continue
			}
			binding := resourceBinding{services: spec.Services, env: spec.Env, profile: true}
			if len(binding.services) == 0 {
				binding.services = p.workloads
			}
			if other := find(spec.Name); other != nil {
				if other.Type() != spec.Type() || !maps.Equal(other.Params, spec.Params) {
					return nil, "InvalidSpec", fmt.Errorf("ServiceProfiles %s and %s define resource %q differently", definedBy[spec.Name].profile, p.profile, spec.Name)
				}
				if !slices.ContainsFunc(other.bindings, func(b resourceBinding) bool { return reflect.DeepEqual(b, binding) }) {
					other.bindings = append(other.bindings, binding)
				}
				if p.locked {
					definedBy[spec.Name] = p
				}
				continue
			}
			r := &resolvedResource{ResourceSpec: *spec.DeepCopy(), origin: fromProfile, paramOrigins: map[string]origin{}, bindings: []resourceBinding{binding}}
			for k := range spec.Params {
				r.paramOrigins[k] = fromProfile
			}
			out = append(out, r)
			definedBy[spec.Name] = p
		}
	}

	seen := map[string]bool{}
	for _, spec := range caller {
		if seen[spec.Name] {
			return nil, "InvalidSpec", fmt.Errorf("resource %q is listed twice", spec.Name)
		}
		seen[spec.Name] = true
		r := find(spec.Name)
		if r != nil && definedBy[spec.Name].locked {
			if !spec.IsEnabled() || spec.Class != "" || spec.From != nil || spec.Data != "" || len(spec.Params) > 0 || len(spec.Env) > 0 {
				return nil, "ProfileOverrideLocked", fmt.Errorf("ServiceProfile %s locks resource %q; a preview can only add services to it", definedBy[spec.Name].profile, spec.Name)
			}
			if len(spec.Services) > 0 {
				r.bindings = append(r.bindings, resourceBinding{services: spec.Services, env: r.Env})
			}
			continue
		}
		if !spec.IsEnabled() {
			out = slices.DeleteFunc(out, func(r *resolvedResource) bool { return r.Name == spec.Name })
			continue
		}
		if r == nil {
			r = &resolvedResource{ResourceSpec: *spec.DeepCopy(), origin: fromCaller, paramOrigins: map[string]origin{}}
			out = append(out, r)
		} else if spec.Class != "" || spec.From != nil {
			if spec.Type() != r.Type() {
				// The params and variables of another kind of resource make no sense for this one.
				r.Params, r.Env, r.origin = nil, nil, fromCaller
				r.paramOrigins = map[string]origin{}
				for i := range r.bindings {
					r.bindings[i].env, r.bindings[i].profile = spec.Env, false
				}
			}
			r.Class, r.From, r.Data = spec.Class, spec.From.DeepCopy(), spec.Data
		}
		for k, v := range spec.Params {
			if r.Params == nil {
				r.Params = map[string]string{}
			}
			r.Params[k] = v
			r.paramOrigins[k] = fromCaller
		}
		if len(spec.Env) > 0 {
			r.Env = spec.Env
			for i, b := range r.bindings {
				r.bindings[i].env, r.bindings[i].profile = spec.Env, false
				if b.profile {
					b.hookOnly = true
					r.bindings = append(r.bindings, b)
				}
			}
		}
		if len(r.bindings) == 0 || len(spec.Services) > 0 {
			r.bindings = append(r.bindings, resourceBinding{services: spec.Services, env: r.Env})
		}
	}

	resolved := make([]resolvedResource, 0, len(out))
	for _, r := range out {
		if (r.Class == "") == (r.From == nil) {
			return nil, "InvalidSpec", fmt.Errorf("resource %q must set either class or from", r.Name)
		}
		if r.Data != "" && r.From == nil {
			return nil, "InvalidSpec", fmt.Errorf("resource %q sets data, which only works with from", r.Name)
		}
		resolved = append(resolved, *r)
	}
	return resolved, "", nil
}

// changedByCaller reports whether the preview defines the resource or changes its settings. Using it from
// more services is not a change.
func (r resolvedResource) changedByCaller() bool {
	return r.origin == fromCaller || slices.Contains(slices.Collect(maps.Values(r.paramOrigins)), fromCaller)
}

func (r resolvedResource) isWorkloadCopy() bool {
	return r.From != nil && (r.From.Kind == "StatefulSet" || r.From.Kind == "Deployment")
}

// checkResources rejects resources that name a service that is not in the preview, that would use the same
// object names as one that is, or that set variables Klados or the shell needs.
func checkResources(resources []resolvedResource, services []previewv1alpha1.ServiceOverride, skipped []previewv1alpha1.SkippedService) error {
	known := make(map[string]bool, len(services))
	for _, svc := range services {
		known[svc.TargetService] = true
	}
	for _, r := range resources {
		if known[r.Name] {
			return fmt.Errorf("resource %q has the same name as a service of the preview", r.Name)
		}
	}
	for _, svc := range skipped {
		known[svc.TargetService] = true
	}
	for _, r := range resources {
		for _, b := range r.bindings {
			for _, svc := range b.services {
				if !b.profile && !known[svc] {
					return fmt.Errorf("resource %q lists service %q, which is not in the preview", r.Name, svc)
				}
			}
			for env := range b.env {
				if isUnsafeInjectedEnvName(env) {
					return fmt.Errorf("resource %q sets %q, which is a reserved or unsafe environment variable name", r.Name, env)
				}
			}
		}
	}
	return nil
}

// resourceReferences returns the resources whose outputs the params of r use.
func resourceReferences(r resolvedResource) []string {
	var out []string
	for _, p := range r.Params {
		for _, m := range placeholderRe.FindAllStringSubmatch(p, -1) {
			if rest, ok := strings.CutPrefix(m[2], "Resource."); ok {
				name, _, _ := strings.Cut(rest, ".")
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// sortResources puts every resource after the ones whose outputs it uses.
func sortResources(resources []resolvedResource) ([]resolvedResource, error) {
	byName := make(map[string]resolvedResource, len(resources))
	for _, r := range resources {
		byName[r.Name] = r
	}
	out := make([]resolvedResource, 0, len(resources))
	state := map[string]int{} // 1 = being visited, 2 = done
	var visit func(r resolvedResource) error
	visit = func(r resolvedResource) error {
		switch state[r.Name] {
		case 1:
			return fmt.Errorf("resource %q depends on itself", r.Name)
		case 2:
			return nil
		}
		state[r.Name] = 1
		for _, dep := range resourceReferences(r) {
			other, ok := byName[dep]
			if !ok {
				return fmt.Errorf("resource %q uses resource %q, which the preview does not have", r.Name, dep)
			}
			if err := visit(other); err != nil {
				return err
			}
		}
		state[r.Name] = 2
		out = append(out, r)
		return nil
	}
	for _, r := range resources {
		if err := visit(r); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// callerParamRe limits what a preview can write in a param. Classes put params into commands and
// configuration, so quotes, spaces and shell characters are not allowed.
var callerParamRe = regexp.MustCompile(`^[A-Za-z0-9._:/@+,=-]*$`)

// ownSecretRe matches a param that is the name of a resource's Secret, which anyone may use. All other names
// belong to who wrote the param: a preview that is called like a Secret must not get at it with {{.PreviewName}}.
var ownSecretRe = regexp.MustCompile(`^\{\{\s*\.Resource\.[a-z0-9-]+\.secretName\s*\}\}$`)

// renderParams resolves the params of a resource against the ones it accepts.
func renderParams(r resolvedResource, accepted map[string]previewv1alpha1.ResourceParam, base vars) (vars, error) {
	for name := range r.Params {
		if _, ok := accepted[name]; !ok {
			return nil, fmt.Errorf("unknown param %q (accepted: %s)", name, strings.Join(slices.Sorted(maps.Keys(accepted)), ", "))
		}
	}
	out := vars{}
	for name, param := range accepted {
		raw, set := r.Params[name]
		who := fromPlatform
		if set {
			who = r.paramOrigins[name]
		} else if param.Default == nil {
			return nil, fmt.Errorf("param %q is required", name)
		} else {
			raw = *param.Default
		}
		if who == fromCaller && param.Locked {
			return nil, fmt.Errorf("param %q can only be set in a ServiceProfile", name)
		}
		literal := placeholderRe.ReplaceAllString(raw, "")
		if who == fromCaller && !callerParamRe.MatchString(literal) {
			return nil, fmt.Errorf("param %q may only contain letters, digits and . _ : / @ + , = -", name)
		}
		val, err := base.render(raw)
		if err != nil {
			return nil, fmt.Errorf("param %q: %w", name, err)
		}
		if !ownSecretRe.MatchString(raw) {
			val.origin = max(val.origin, who)
		}
		out["Param."+name] = val
	}
	return out, nil
}

// resourcePlan is everything that Klados should create for one resource right now.
type resourcePlan struct {
	objects []*unstructured.Unstructured
	// secret holds the generated values of the resource. The engine keeps it in the Secret {{.SecretName}}.
	secret         map[string][]byte
	create, delete *previewv1alpha1.HookJobSpec
	prepare        *preparePlan
	// outputs is called once the objects are ready and the create Job is done.
	outputs func(jobOutputs map[string]string) (map[string]value, error)
	env     map[string]string
	// replaces maps Secrets of the baseline to the ones that services of the preview use instead.
	replaces map[string]string
	// hosts maps Services of the baseline to their copies.
	hosts map[string]string
	// waiting says what must happen before the rest of the objects can be planned.
	waiting           string
	sleep             bool
	networkPolicy     bool
	previewOnlyEgress bool
	// asIs keeps the pod settings of a copy, which run in this namespace already.
	asIs              bool
	allowedNamespaces []string
}

// resourceObjectName is the name of the objects of a resource. Pod names and labels of a StatefulSet add up
// to 11 characters to it and must stay within 63.
func resourceObjectName(resource, preview string) string {
	name := safeResourceName(resource, preview)
	if len(name) <= 52 {
		return name
	}
	h := sha256.Sum256([]byte(resource + "/" + preview))
	return strings.TrimRight(name[:43], "-") + "-" + hex.EncodeToString(h[:4])
}

// resourceSecretPrefix starts the name of every Secret with generated values, so that policy can recognize them.
const resourceSecretPrefix = "klados-resource-"

func resourceSecretName(resource, preview string) string {
	return safeResourceName(resourceSecretPrefix+resource, preview)
}

// jobOutputPrefix marks the keys of a resource Secret that came from its create Job.
const jobOutputPrefix = "output."

// planClass renders a ResourceClass for one resource.
func (e *resourceEngine) planClass(ctx context.Context, r resolvedResource, base vars) (*resourcePlan, error) {
	class := &previewv1alpha1.ResourceClass{}
	if err := e.Get(ctx, types.NamespacedName{Name: r.Class}, class); apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("ResourceClass %q does not exist", r.Class)
	} else if err != nil {
		return nil, fmt.Errorf("get ResourceClass %q: %w", r.Class, err)
	}
	params, err := renderParams(r, class.Spec.Params, base)
	if err != nil {
		return nil, err
	}
	all := vars{}
	for k, v := range base {
		if !strings.HasPrefix(k, "Resource.") { // a class takes other resources through its params
			all[k] = v
		}
	}
	maps.Copy(all, params)

	plan := &resourcePlan{
		env:               class.Spec.Env,
		sleep:             class.Spec.Sleep,
		networkPolicy:     class.Spec.NetworkPolicy == nil || *class.Spec.NetworkPolicy,
		allowedNamespaces: class.Spec.AllowedNamespaces,
	}
	generated, err := e.classSecrets(ctx, r, class.Spec.Secrets, all)
	if err != nil {
		return nil, err
	}
	if len(generated) > 0 || class.Spec.Create != nil {
		plan.secret = generated
	}

	for i, raw := range class.Spec.Objects {
		var node map[string]any
		if err := json.Unmarshal(raw.Raw, &node); err != nil {
			return nil, fmt.Errorf("ResourceClass %q: objects[%d]: %w", r.Class, i, err)
		}
		kind, _ := node["kind"].(string)
		rendered, err := objectRenderer{vars: all, isSecret: kind == "Secret", checkImage: e.checkImage}.render(node, "", false)
		if err != nil {
			return nil, fmt.Errorf("ResourceClass %q: objects[%d] (%s): %w", r.Class, i, kind, err)
		}
		plan.objects = append(plan.objects, &unstructured.Unstructured{Object: rendered.(map[string]any)})
	}
	if plan.prepare, err = e.planPrepare(class, params); err != nil {
		return nil, fmt.Errorf("ResourceClass %q: prepare: %w", r.Class, err)
	}
	if plan.create, err = e.renderJob(class.Spec.Create, all); err != nil {
		return nil, fmt.Errorf("ResourceClass %q: create: %w", r.Class, err)
	}
	if plan.delete, err = e.renderJob(class.Spec.Delete, all); err != nil {
		return nil, fmt.Errorf("ResourceClass %q: delete: %w", r.Class, err)
	}
	plan.outputs = func(jobOutputs map[string]string) (map[string]value, error) {
		withJob := maps.Clone(all)
		for k, v := range jobOutputs {
			withJob["JobOutput."+k] = value{text: v, secret: true}
		}
		out := make(map[string]value, len(class.Spec.Outputs))
		for name, raw := range class.Spec.Outputs {
			val, err := withJob.render(raw)
			if err != nil {
				return nil, fmt.Errorf("ResourceClass %q: output %q: %w", r.Class, name, err)
			}
			out[name] = val
		}
		return out, nil
	}
	return plan, nil
}

// classSecrets adds the secret values of a class to v, and returns the ones that Klados generates. A value
// that exists is never changed: a database keeps the password it was created with.
func (e *resourceEngine) classSecrets(ctx context.Context, r resolvedResource, secrets []previewv1alpha1.ResourceSecret, v vars) (map[string][]byte, error) {
	stored, err := e.storedSecret(ctx, r.Name)
	if err != nil {
		return nil, err
	}
	generated := map[string][]byte{}
	for _, s := range secrets {
		switch {
		case s.From != nil:
			name, err := v.render(s.From.Name)
			if err != nil {
				return nil, fmt.Errorf("secret %q: %w", s.Name, err)
			}
			key, err := v.render(s.From.Key)
			if err != nil {
				return nil, fmt.Errorf("secret %q: %w", s.Name, err)
			}
			if name.origin == fromCaller || key.origin == fromCaller {
				return nil, fmt.Errorf("secret %q reads a Secret that the preview chose; only a ServiceProfile may choose it", s.Name)
			}
			source := &corev1.Secret{}
			if err := e.Get(ctx, types.NamespacedName{Namespace: e.namespace(), Name: name.text}, source); err != nil {
				return nil, fmt.Errorf("read Secret %s: %w", name.text, err)
			}
			data, ok := source.Data[key.text]
			if !ok {
				return nil, fmt.Errorf("Secret %s has no key %q", name.text, key.text)
			}
			v["Secret."+s.Name] = value{text: string(data), secret: true}
		case s.Certificate:
			crt, key := s.Name+".crt", s.Name+".key"
			generated[crt], generated[key] = stored[crt], stored[key]
			if len(stored[crt]) == 0 || len(stored[key]) == 0 {
				host := resourceObjectName(r.Name, e.preview.Name)
				if generated[crt], generated[key], err = selfSignedCertificate(e.now(), host, host+"."+e.namespace(), host+"."+e.namespace()+".svc", host+"."+e.namespace()+".svc.cluster.local"); err != nil {
					return nil, fmt.Errorf("create certificate %q: %w", s.Name, err)
				}
			}
			v["Secret."+crt] = value{text: string(generated[crt]), secret: true}
			v["Secret."+key] = value{text: string(generated[key]), secret: true}
		default:
			generated[s.Name] = stored[s.Name]
			if len(generated[s.Name]) == 0 {
				token, err := generateHeaderToken()
				if err != nil {
					return nil, fmt.Errorf("generate secret %q: %w", s.Name, err)
				}
				generated[s.Name] = []byte(token)
			}
			v["Secret."+s.Name] = value{text: string(generated[s.Name]), secret: true}
		}
	}
	for k, data := range stored {
		if strings.HasPrefix(k, jobOutputPrefix) {
			generated[k] = data
		}
	}
	return generated, nil
}

// storedSecret returns the generated values that a resource already has. It skips the cache: acting on a
// stale "not found" would replace the password of a database that is already running.
func (e *resourceEngine) storedSecret(ctx context.Context, resource string) (map[string][]byte, error) {
	sec := &corev1.Secret{}
	err := e.reader.Get(ctx, types.NamespacedName{Namespace: e.namespace(), Name: resourceSecretName(resource, e.preview.Name)}, sec)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the Secret of the resource: %w", err)
	}
	if err := assertOwnedByPreview("Secret", sec, e.preview.Name); err != nil {
		return nil, err
	}
	return sec.Data, nil
}

func (e *resourceEngine) renderJob(job *previewv1alpha1.HookJobSpec, v vars) (*previewv1alpha1.HookJobSpec, error) {
	return e.renderJobWith(job, v, false)
}

func (e *resourceEngine) renderJobWith(job *previewv1alpha1.HookJobSpec, v vars, rejectCaller bool) (*previewv1alpha1.HookJobSpec, error) {
	if job == nil {
		return nil, nil
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return nil, err
	}
	var node any
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, err
	}
	rendered, err := objectRenderer{vars: v, rejectCaller: rejectCaller, checkImage: e.checkImage}.render(node, "", false)
	if err != nil {
		return nil, err
	}
	if raw, err = json.Marshal(rendered); err != nil {
		return nil, err
	}
	out := &previewv1alpha1.HookJobSpec{}
	return out, json.Unmarshal(raw, out)
}

// ownsItsDatabases reports whether the preview has a database, and shares none with the baseline.
func ownsItsDatabases(ctx context.Context, c client.Client, resources []resolvedResource) (bool, error) {
	own := false
	for _, r := range resources {
		var kind previewv1alpha1.ResourceDatabase
		if r.From != nil {
			if r.From.Kind == "Cluster" || r.Params["isDatabase"] == "true" {
				kind = previewv1alpha1.ResourceDatabaseOwn
			}
		} else {
			class := &previewv1alpha1.ResourceClass{}
			if err := c.Get(ctx, types.NamespacedName{Name: r.Class}, class); apierrors.IsNotFound(err) {
				return false, fmt.Errorf("resource %q: ResourceClass %q does not exist", r.Name, r.Class)
			} else if err != nil {
				return false, fmt.Errorf("get ResourceClass %q: %w", r.Class, err)
			}
			kind = class.Spec.Database
		}
		switch kind {
		case previewv1alpha1.ResourceDatabaseShared:
			return false, nil
		case previewv1alpha1.ResourceDatabaseOwn:
			own = true
		}
	}
	return own, nil
}

// resourceEnv says which environment variables the resources of a preview set, and where.
type resourceEnv struct {
	secret     map[string]string            // the data of the preview Secret
	profile    map[string]string            // the part of it that hooks of ServiceProfiles get
	byService  map[string]map[string]string // service -> variable -> key in secret
	references map[string]string            // "{{.Resource.<name>.<output>}}" -> value
}

// bindResourceEnv gives the outputs of the resources to the services that want them. The Secret holds each
// output once, as <resource>__<output>. Hooks load the whole Secret, so it also has every variable under its
// own name, unless services disagree about the value.
func bindResourceEnv(resources []resolvedResource, res *resourceResults, services []previewv1alpha1.ServiceOverride) (*resourceEnv, error) {
	out := &resourceEnv{secret: map[string]string{}, profile: map[string]string{}, byService: map[string]map[string]string{}, references: map[string]string{}}
	for name, val := range res.vars {
		out.references["{{."+name+"}}"] = val.text
	}
	setBy := map[string]string{} // service/variable -> resource
	// variable -> key, or "" when services disagree
	sharedKey, profileKey := map[string]string{}, map[string]string{}
	share := func(keys map[string]string, name, key string) {
		if other, ok := keys[name]; ok && other != key {
			key = ""
		}
		keys[name] = key
	}
	for _, r := range resources {
		for _, b := range r.bindings {
			env := b.env
			if len(env) == 0 {
				env = res.env[r.Name]
			}
			for _, name := range slices.Sorted(maps.Keys(env)) {
				if isUnsafeInjectedEnvName(name) {
					return nil, fmt.Errorf("resource %q sets %q, which is a reserved or unsafe environment variable name", r.Name, name)
				}
				val, ok := res.vars["Resource."+r.Name+"."+env[name]]
				if !ok {
					return nil, fmt.Errorf("resource %q has no output %q for %s", r.Name, env[name], name)
				}
				key := strings.ReplaceAll(r.Name, "-", "_") + "__" + env[name]
				used := false
				for _, svc := range services {
					if len(b.services) > 0 && !slices.Contains(b.services, svc.TargetService) {
						continue
					}
					used = true
					if b.hookOnly {
						continue
					}
					id := svc.TargetService + "/" + name
					if other, taken := setBy[id]; taken && other != r.Name {
						return nil, fmt.Errorf("resources %q and %q both set %s for service %q", other, r.Name, name, svc.TargetService)
					}
					setBy[id] = r.Name
					if out.byService[svc.TargetService] == nil {
						out.byService[svc.TargetService] = map[string]string{}
					}
					out.byService[svc.TargetService][name] = key
				}
				if !used {
					continue
				}
				out.secret[key] = val.text
				if b.profile && val.origin < fromCaller {
					out.profile[key] = val.text
					share(profileKey, name, key)
				}
			}
		}
	}
	for _, vars := range out.byService {
		for name, key := range vars {
			share(sharedKey, name, key)
		}
	}
	for name, key := range sharedKey {
		if key != "" {
			out.secret[name] = out.secret[key]
		}
	}
	for name, key := range profileKey {
		if key != "" {
			out.profile[name] = out.profile[key]
		}
	}
	return out, nil
}
