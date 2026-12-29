package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/itchyny/gojq"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// maxJQTime stops a jq program that never ends, because it would block the operator.
const maxJQTime = 5 * time.Second

var (
	baselineFieldRe = regexp.MustCompile(`\.Baseline\b`)
	// secretFieldRe finds the fields that can hold a password, also when jq gets all of $klados.
	secretFieldRe = regexp.MustCompile(`\.(Resource|HookOutput)\b|\bindex\s+\.\s+"(Resource|HookOutput)"|\$klados([^.\w]|$)`)
)

// splitEdits cuts value into plain text (even indexes) and the {{ ... }} expressions that use .Baseline
// (odd indexes). All other {{ ... }} stay plain text, because configuration files have their own templates.
func splitEdits(value string) []string {
	var parts []string
	text := 0
	for i := 0; ; {
		open := strings.Index(value[i:], "{{")
		if open < 0 {
			return append(parts, value[text:])
		}
		open += i
		end, closed := expressionEnd(value, open+2)
		if !baselineFieldRe.MatchString(value[open:end]) {
			if closed {
				i = end
			} else {
				i = open + 2
			}
			continue
		}
		parts = append(parts, value[text:open], value[open:end])
		i, text = end, end
	}
}

// expressionEnd returns where the {{ action starting at i ends and whether it closed with }}.
// A }} in a string doesn't close it: jq programs have them. An unquoted {{ or a newline inside a
// double-quoted string ends the candidate without closing so stray {{ in surrounding text don't
// swallow a later .Baseline expression.
func expressionEnd(s string, i int) (int, bool) {
	for ; i < len(s); i++ {
		switch s[i] {
		case '}':
			if strings.HasPrefix(s[i:], "}}") {
				return i + 2, true
			}
		case '{':
			if strings.HasPrefix(s[i:], "{{") {
				return i, false
			}
		case '`':
			n := strings.IndexByte(s[i+1:], '`')
			if n < 0 {
				return len(s), false
			}
			i += n + 1
		case '"':
			for i++; i < len(s); i++ {
				if s[i] == '"' {
					break
				}
				if s[i] == '\n' {
					return i, false
				}
				if s[i] == '\\' && i+1 < len(s) && s[i+1] != '\n' {
					i++
				}
			}
			if i >= len(s) {
				return len(s), false
			}
		}
	}
	return len(s), false
}

func editsBaseline(value string) bool { return len(splitEdits(value)) > 1 }

// overrideValue renders the value of an override. Only the text around the expressions gets the
// placeholders, so nothing in the baseline's value is taken for one. Errors can quote the values that an
// expression works on and end up in the status, so secret says to leave the details out.
func overrideValue(ctx context.Context, value string, placeholders *strings.Replacer, vars map[string]any, baseline string, found, secret bool) (string, error) {
	parts := splitEdits(value)
	if len(parts) > 1 && !found {
		return "", errors.New("the baseline has no value to edit")
	}
	for i, part := range parts {
		if i%2 == 0 {
			parts[i] = placeholders.Replace(part)
			continue
		}
		tmpl, err := template.New("edit").Option("missingkey=error").Funcs(template.FuncMap{
			"replace": func(old, with, s string) string { return strings.ReplaceAll(s, old, with) },
			"regexReplace": func(pattern, with, s string) (string, error) {
				re, err := regexp.Compile(pattern)
				if err != nil {
					return "", err
				}
				return re.ReplaceAllString(s, with), nil
			},
			"jq": func(program, s string) (string, error) { return runJQ(ctx, program, s, vars) },
		}).Parse(part)
		if err != nil {
			return "", err
		}
		data := maps.Clone(vars)
		data["Baseline"] = baseline
		var out strings.Builder
		if err := tmpl.Execute(&out, data); err != nil {
			if secret || secretFieldRe.MatchString(part) {
				err = errors.New("the expression failed; the details can hold secret values, so they are left out")
			}
			return "", err
		}
		parts[i] = out.String()
	}
	return strings.Join(parts, ""), nil
}

// runJQ runs a jq program on a JSON or YAML document and returns its one result in the same format. A
// string is returned as it is. The program gets vars as $klados.
func runJQ(ctx context.Context, program, doc string, vars map[string]any) (string, error) {
	query, err := gojq.Parse(program)
	if err != nil {
		return "", fmt.Errorf("jq: %w", err)
	}
	code, err := gojq.Compile(query, gojq.WithVariables([]string{"$klados"}))
	if err != nil {
		return "", fmt.Errorf("jq: %w", err)
	}
	isJSON := json.Valid([]byte(doc))
	raw := []byte(doc)
	if !isJSON {
		if raw, err = yamlToJSON(doc); err != nil {
			return "", fmt.Errorf("jq: %w", err)
		}
	}
	var input any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keeps large numbers exact
	if err := dec.Decode(&input); err != nil {
		return "", fmt.Errorf("jq: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, maxJQTime)
	defer cancel()
	iter := code.RunWithContext(ctx, input, vars)
	var results []any
	for {
		v, ok := iter.Next()
		if !ok {
			break
		}
		if err, isErr := v.(error); isErr {
			return "", fmt.Errorf("jq: %w", err)
		}
		if results = append(results, v); len(results) > 1 {
			break
		}
	}
	if len(results) != 1 {
		return "", errors.New("jq: the program must return exactly one result")
	}
	if s, ok := results[0].(string); ok {
		return s, nil
	}
	out, err := gojq.Marshal(results[0])
	if err != nil || isJSON {
		return string(out), err
	}
	return jsonToYAML(out)
}

// yamlToJSON converts one document. It refuses what JSON has no type for, or would lose without an error.
func yamlToJSON(doc string) ([]byte, error) {
	dec := yaml.NewDecoder(strings.NewReader(doc))
	var node, next yaml.Node
	if err := dec.Decode(&node); err != nil {
		return nil, err
	}
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return nil, errors.New("a YAML file with several documents is not supported")
	}
	timestampsToStrings(&node)
	var v any
	if err := node.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// timestampsToStrings keeps a date such as 2026-01-31 as it is written.
func timestampsToStrings(n *yaml.Node) {
	if n.ShortTag() == "!!timestamp" {
		n.Tag = "!!str"
	}
	for _, child := range n.Content {
		timestampsToStrings(child)
	}
}

func jsonToYAML(raw []byte) (string, error) {
	var v any
	if err := yaml.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// placeholderVars returns the placeholders as fields for expressions: {{.Resource.db.url}} becomes
// .Resource.db.url.
func placeholderVars(preview *previewv1alpha1.PreviewEnvironment, targetService string, hookOutputs, resourceVars map[string]string) map[string]any {
	outputs := map[string]any{}
	for k, v := range hookOutputs {
		outputs[k] = v
	}
	resources := map[string]any{}
	for placeholder, v := range resourceVars {
		name, output, ok := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(placeholder, "{{.Resource."), "}}"), ".")
		if !ok || !strings.HasPrefix(placeholder, "{{.Resource.") {
			continue
		}
		if resources[name] == nil {
			resources[name] = map[string]any{}
		}
		resources[name].(map[string]any)[output] = v
	}
	return map[string]any{
		"PreviewName":       preview.Name,
		"BaseNamespace":     preview.Spec.BaseNamespace,
		"WorkloadName":      preview.WorkloadNameFor(targetService),
		"TargetService":     targetService,
		"PreviewSecretName": preview.SecretName(),
		"HookOutput":        outputs,
		"Resource":          resources,
	}
}

type envEditKey struct {
	container, name, value string
}

type envEditResult struct {
	ov  previewv1alpha1.EnvVarOverride
	err error
}

// envEditor renders env overrides that edit the baseline's value of the variable.
type envEditor struct {
	baseline   hostEnvResolver     // without overrides, so it reads what the baseline reads
	containers []corev1.Container  // those of the baseline, before the changes of the pull request
	vars       map[string]any      // no hook or resource outputs: they can be secret, and a pod spec isn't
	unmatched  map[string]struct{} // edited variables that no container has
	matched    map[string]struct{}
	cache      map[envEditKey]envEditResult // avoids rendering locked overrides twice on the same container
}

func newEnvEditor(c client.Client, preview *previewv1alpha1.PreviewEnvironment, targetService string, baseline *corev1.PodSpec) *envEditor {
	e := &envEditor{
		baseline:  hostEnvResolver{client: c, namespace: preview.Spec.BaseNamespace},
		vars:      placeholderVars(preview, targetService, nil, nil),
		unmatched: map[string]struct{}{},
		matched:   map[string]struct{}{},
		cache:     map[envEditKey]envEditResult{},
	}
	delete(e.vars, "HookOutput")
	delete(e.vars, "Resource")
	if baseline != nil {
		e.containers = slices.Concat(baseline.Containers, baseline.InitContainers)
	}
	return e
}

// render returns the override with its final value. In a container where the baseline doesn't have the
// variable, it is removed: a pull request must not choose what a locked override edits.
func (e *envEditor) render(ctx context.Context, container string, ov previewv1alpha1.EnvVarOverride) (previewv1alpha1.EnvVarOverride, error) {
	if ov.Remove || ov.ValueFrom != nil || !editsBaseline(ov.Value) {
		return ov, nil
	}
	key := envEditKey{container: container, name: ov.Name, value: ov.Value}
	if cached, ok := e.cache[key]; ok {
		return cached.ov, cached.err
	}
	res := e.renderUncached(ctx, container, ov)
	e.cache[key] = res
	return res.ov, res.err
}

func (e *envEditor) renderUncached(ctx context.Context, container string, ov previewv1alpha1.EnvVarOverride) envEditResult {
	var value string
	var found, secret bool
	if i := slices.IndexFunc(e.containers, func(c corev1.Container) bool { return c.Name == container }); i >= 0 {
		var err error
		value, found, secret, err = e.baseline.lookup(ctx, ov.Name, e.containers[i].Env, e.containers[i].EnvFrom)
		if err != nil {
			return envEditResult{ov: ov, err: fmt.Errorf("envOverrides %s: %w", ov.Name, err)}
		}
	}
	if !found {
		e.unmatched[ov.Name] = struct{}{}
		return envEditResult{ov: previewv1alpha1.EnvVarOverride{Name: ov.Name, Remove: true}}
	}
	e.matched[ov.Name] = struct{}{}
	if secret {
		return envEditResult{ov: ov, err: fmt.Errorf("envOverrides %s: the baseline's value comes from a Secret, so it can't be edited here; use secretOverrides", ov.Name)}
	}
	var err error
	// An env override has no {{...}} placeholders, only $(VARIABLES).
	if ov.Value, err = overrideValue(ctx, ov.Value, strings.NewReplacer(), e.vars, value, true, false); err != nil {
		return envEditResult{ov: ov, err: fmt.Errorf("envOverrides %s: %w", ov.Name, err)}
	}
	return envEditResult{ov: ov}
}

// check fails when an edited variable is in no container, because the override then does nothing.
func (e *envEditor) check(targetService string) error {
	for _, name := range slices.Sorted(maps.Keys(e.unmatched)) {
		if _, ok := e.matched[name]; !ok {
			return fmt.Errorf("envOverrides %s: no container of the baseline %q has this variable, so there is no value to edit", name, targetService)
		}
	}
	return nil
}

// validateNoCallerEdits allows .Baseline only in ServiceProfiles: the operator runs the expressions.
func validateNoCallerEdits(preview *previewv1alpha1.PreviewEnvironment) (string, error) {
	deny := func(where string) (string, error) {
		return "BaselineEditDenied", fmt.Errorf("%s uses .Baseline, which only a ServiceProfile may do", where)
	}
	checkEnvs := func(list []previewv1alpha1.EnvVarOverride) string {
		for _, ov := range list {
			if editsBaseline(ov.Value) {
				return "envOverrides " + ov.Name
			}
		}
		return ""
	}
	checkData := func(source, name string, values map[string]string) string {
		for _, key := range slices.Sorted(maps.Keys(values)) {
			if editsBaseline(values[key]) {
				return fmt.Sprintf("%s %s, key %s", source, name, key)
			}
		}
		return ""
	}
	checkObjects := func(configMaps []previewv1alpha1.ConfigMapOverride, secrets []previewv1alpha1.SecretOverride) string {
		for _, ov := range configMaps {
			if where := checkData("configMapOverrides", ov.Name, ov.Data); where != "" {
				return where
			}
		}
		for _, ov := range secrets {
			if where := checkData("secretOverrides", ov.Name, ov.Data); where != "" {
				return where
			}
		}
		return ""
	}
	if where := checkEnvs(preview.Spec.EnvOverrides); where != "" {
		return deny(where)
	}
	if where := checkObjects(preview.Spec.ConfigMapOverrides, preview.Spec.SecretOverrides); where != "" {
		return deny(where)
	}
	for _, svc := range preview.Spec.Services {
		if where := checkEnvs(svc.EnvOverrides); where != "" {
			return deny(where)
		}
		if where := checkObjects(svc.ConfigMapOverrides, svc.SecretOverrides); where != "" {
			return deny(where)
		}
		for _, co := range svc.Containers {
			if where := checkEnvs(co.EnvOverrides); where != "" {
				return deny(where)
			}
		}
	}
	return "", nil
}
