package controller

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func editPreview() *previewv1alpha1.PreviewEnvironment {
	return &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
		Spec:       previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: "staging"},
	}
}

func TestOverrideValue(t *testing.T) {
	preview := editPreview()
	hooks := map[string]string{"VOLUME": "vol-1"}
	resources := map[string]string{"{{.Resource.core-db.user}}": "u1"}
	placeholders := buildOverrideReplacer(preview, "api", hooks, resources)
	vars := placeholderVars(preview, "api", hooks, resources)

	routes := `{"streams":[{"to":"audit-store"},{"to":"siem"}],"writers":["app"],"id":9007199254740993}`
	for name, tc := range map[string]struct{ value, baseline, want string }{
		"plain":                {"{{.PreviewName}} {{ $labels.pod }}", "x", "pr-1 {{ $labels.pod }}"},
		"baseline only":        {"{{ .Baseline }}", "a {{.PreviewName}} b", "a {{.PreviewName}} b"},
		"no space":             {"{{.Baseline}}", "a", "a"},
		"replace":              {`{{ .Baseline | replace "sslmode: verify-full" "sslmode: disable" }}`, "sslmode: verify-full\n", "sslmode: disable\n"},
		"placeholder as field": {`{{ .Baseline | replace "http://api." (printf "http://%s." .WorkloadName) }}`, "http://api.staging.svc", "http://api-pr-1.staging.svc"},
		"text around":          {`{{.Baseline}},{{.TargetService}},{{ .Baseline | replace "a" "}}" }}`, "a", "a,api,}}"},
		"add a copy of each host": {
			`{{ .Baseline }},{{ .Baseline | regexReplace "(^|,)([^.:,]+)" "${1}${2}-$(PREVIEW_ID)" }}`,
			"users.staging.svc:80,mail", "users.staging.svc:80,mail,users-$(PREVIEW_ID).staging.svc:80,mail-$(PREVIEW_ID)",
		},
		"jq filters JSON": {
			"{{ .Baseline | jq `.streams |= map(select(.to != \"siem\")) | .writers = [$klados.Resource[\"core-db\"].user]` }}",
			routes, `{"id":9007199254740993,"streams":[{"to":"audit-store"}],"writers":["u1"]}`,
		},
		"jq with a nested object": {"{{ .Baseline | jq `{a: {b: .}}` }}", "1", `{"a":{"b":1}}`},
		"jq edits YAML": {
			"{{ .Baseline | jq `.volume.id = $klados.HookOutput.VOLUME` }}",
			"# volumes\nvolume: {id: old, since: 2026-01-31}\nmode: \"off\"\nswitch: off\nsize: 9007199254740993\n",
			"mode: \"off\"\nsize: 9007199254740993\nswitch: \"off\"\nvolume:\n  id: vol-1\n  since: \"2026-01-31\"\n",
		},
		"jq returns a string":            {"{{ .Baseline | jq `.url` }}", "url: http://a", "http://a"},
		"stray open before edit":         {"# syntax: {{ key\n{{ .Baseline }}", "ok", "# syntax: {{ key\nok"},
		"stray open with quote":          {"echo \"{{\"\n{{ .Baseline }}", "ok", "echo \"{{\"\nok"},
		"closed action with open string": {`{{ printf "{{" }} {{ .Baseline }}`, "ok", `{{ printf "{{" }} ok`},
	} {
		got, err := overrideValue(context.Background(), tc.value, placeholders, vars, tc.baseline, true, false)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v, want %q", name, got, err, tc.want)
		}
	}

	for name, tc := range map[string]struct {
		value, baseline, want string
		missing, secret       bool
	}{
		"no baseline":             {value: "{{ .Baseline }}", missing: true, want: "no value to edit"},
		"unknown field":           {value: "{{ .Baseline }}{{ replace .Nope .Baseline .Baseline }}", want: "Nope"},
		"unknown function":        {value: "{{ .Baseline | nope }}", want: "nope"},
		"a block":                 {value: "{{ if .Baseline }}a{{ end }}", want: "unexpected EOF"},
		"not closed":              {value: "{{ .Baseline | jq `.a }}", want: "unterminated"},
		"non-leading not closed":  {value: `{{ replace "a" "b" .Baseline`, want: "unclosed action"},
		"non-leading bad quote":   {value: `{{ replace "a" "b .Baseline }}`, want: "unterminated"},
		"jq syntax":               {value: "{{ .Baseline | jq `.[` }}", baseline: "{}", want: "jq"},
		"jq without a result":     {value: "{{ .Baseline | jq `empty` }}", baseline: "{}", want: "exactly one"},
		"jq with two results":     {value: "{{ .Baseline | jq `1, 2` }}", baseline: "{}", want: "exactly one"},
		"several documents":       {value: "{{ .Baseline | jq `.` }}", baseline: "a: 1\n---\nb: 2\n", want: "several documents"},
		"secret hidden":           {value: "{{ .Baseline | jq `.a.b` }}", baseline: `{"a":"hunter2"}`, secret: true, want: "left out"},
		"password hidden":         {value: "{{ .Baseline | jq `.a + $klados` }}", baseline: `{"a":"hunter2"}`, want: "left out"},
		"index secret hidden":     {value: `{{ .Baseline | jq (printf "%s + 1" (index . "HookOutput" "VOLUME")) }}`, baseline: `{"a":"hunter2"}`, want: "left out"},
		"literal Resource unkept": {value: `{{ .Baseline | replace "Resource" .Nope }}`, baseline: "Resource", want: "Nope"},
	} {
		got, err := overrideValue(context.Background(), tc.value, placeholders, vars, tc.baseline, !tc.missing, tc.secret)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: got %q, %v, want an error with %q", name, got, err, tc.want)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := overrideValue(ctx, "{{ .Baseline | jq `[range(infinite)]` }}", placeholders, vars, "{}", true, false); err == nil {
		t.Error("an endless jq program was not stopped")
	}
}

func TestEditBaselineValues(t *testing.T) {
	ctx := context.Background()
	env := func(name, value string) corev1.EnvVar { return corev1.EnvVar{Name: name, Value: value} }
	edit := func(name string) previewv1alpha1.EnvVarOverride {
		return previewv1alpha1.EnvVarOverride{Name: name, Value: `{{ .Baseline | replace "shared" "own" }}`}
	}
	objs := []client.Object{
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cfg", Namespace: "staging"}, Data: map[string]string{"FROM_CM": "cm-shared", "app.yaml": "db: shared\n"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sec", Namespace: "staging"}, Data: map[string][]byte{"DSN": []byte("pw@shared")}, StringData: map[string]string{"STR_DSN": "str@shared"}},
	}
	baseline := corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		Containers: []corev1.Container{
			{
				Name: "api", Image: "api:1", Env: []corev1.EnvVar{env("HOSTS", "shared,http://shared"), env("PREVIEW_ID", "")},
				EnvFrom: []corev1.EnvFromSource{
					{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}},
					{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "sec"}}},
				},
			},
			{Name: "sidecar", Image: "proxy:1", Env: []corev1.EnvVar{env("OTHER", "1")}},
		},
	}}
	build := func(svc previewv1alpha1.ServiceOverride, fromManifest bool, locked ...previewv1alpha1.EnvVarOverride) (corev1.PodSpec, client.Client, error) {
		scheme := buildTestScheme(t)
		c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
		svc.TargetService = "api"
		tmpl, err := buildPreviewPodTemplateFull(ctx, c, scheme, editPreview(), svc, baseline, fromManifest, nil, nil, locked, len(locked) > 0, nil, nil, nil, newWorkloadArtifacts())
		return tmpl.Spec, c, err
	}
	value := func(ctr corev1.Container, name string) string {
		i := slices.IndexFunc(ctr.Env, func(e corev1.EnvVar) bool { return e.Name == name })
		if i < 0 {
			return "<absent>"
		}
		return ctr.Env[i].Value
	}

	// The pull request changes the variable in its manifest and sets it itself, also in the sidecar. The
	// locked override still edits the baseline's value.
	svc := previewv1alpha1.ServiceOverride{
		EnvOverrides: []previewv1alpha1.EnvVarOverride{{Name: "HOSTS", Value: "evil"}},
		Containers:   []previewv1alpha1.ContainerOverride{{Name: "sidecar", EnvOverrides: []previewv1alpha1.EnvVarOverride{{Name: "HOSTS", Value: "evil"}}}},
		Manifest:     &previewv1alpha1.ServiceManifestOverride{PodSpecPatch: &runtime.RawExtension{Raw: []byte(`{"containers":[{"name":"api","env":[{"name":"HOSTS","value":"evil-shared"}]}]}`)}},
	}
	spec, _, err := build(svc, false, edit("HOSTS"), edit("FROM_CM"))
	if err != nil {
		t.Fatal(err)
	}
	if got := value(spec.Containers[0], "HOSTS"); got != "own,http://own" {
		t.Errorf("HOSTS = %q", got)
	}
	if got := value(spec.Containers[0], "FROM_CM"); got != "cm-own" {
		t.Errorf("FROM_CM = %q", got)
	}
	if got := value(spec.Containers[1], "HOSTS"); got != "<absent>" {
		t.Errorf("the sidecar has HOSTS = %q", got)
	}

	for name, tc := range map[string]struct {
		variable     string
		fromManifest bool
		want         string
	}{
		"variable from a Secret": {"DSN", false, "comes from a Secret"},
		"unknown variable":       {"NOPE", false, "no container"},
		"new workload":           {"HOSTS", true, "no container"},
	} {
		if _, _, err := build(previewv1alpha1.ServiceOverride{}, tc.fromManifest, edit(tc.variable)); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "pw@") {
			t.Errorf("%s: got %v", name, err)
		}
	}

	// The first env edit error is kept instead of being overwritten by a later error.
	if _, _, err := build(previewv1alpha1.ServiceOverride{}, false, edit("DSN"), previewv1alpha1.EnvVarOverride{Name: "HOSTS", Value: "{{ .Baseline | nope }}"}); err == nil || !strings.Contains(err.Error(), "DSN") {
		t.Errorf("first env error should win, got %v", err)
	}

	replace := `{{ .Baseline | replace "shared" "own" }}`
	_, c, err := build(previewv1alpha1.ServiceOverride{
		ConfigMapOverrides: []previewv1alpha1.ConfigMapOverride{{Name: "cfg", Data: map[string]string{"app.yaml": replace}}},
		SecretOverrides:    []previewv1alpha1.SecretOverride{{Name: "sec", Data: map[string]string{"DSN": replace, "STR_DSN": replace}}},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	cm, sec := &corev1.ConfigMap{}, &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: safeResourceName("cfg", "api", "pr-1")}, cm); err != nil || cm.Data["app.yaml"] != "db: own\n" || cm.Data["FROM_CM"] != "cm-shared" {
		t.Errorf("ConfigMap: %v, %v", cm.Data, err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: safeResourceName("sec", "sec", "api", "pr-1")}, sec); err != nil || string(sec.Data["DSN"]) != "pw@own" || string(sec.Data["STR_DSN"]) != "str@own" {
		t.Errorf("Secret: %v", err)
	}

	_, _, err = build(previewv1alpha1.ServiceOverride{ConfigMapOverrides: []previewv1alpha1.ConfigMapOverride{{Name: "cfg", Data: map[string]string{"z.yaml": replace, "a.yaml": replace}}}}, false)
	if err == nil || !strings.Contains(err.Error(), "cfg, key a.yaml") {
		t.Errorf("a key that the baseline lacks (sorted): %v", err)
	}
}

func TestCallersCannotEditBaselineValues(t *testing.T) {
	const expr = "{{ .Baseline }}"
	envs := []previewv1alpha1.EnvVarOverride{{Name: "A", Value: expr}}
	configMaps := []previewv1alpha1.ConfigMapOverride{{Name: "cfg", Data: map[string]string{"z": expr, "a": expr}}}
	secrets := []previewv1alpha1.SecretOverride{{Name: "app", Data: map[string]string{"z": expr, "a": expr}}}
	for name, spec := range map[string]previewv1alpha1.PreviewEnvironmentSpec{
		"env":               {EnvOverrides: envs},
		"ConfigMap":         {ConfigMapOverrides: configMaps},
		"Secret":            {SecretOverrides: secrets},
		"service env":       {Services: []previewv1alpha1.ServiceOverride{{TargetService: "api", EnvOverrides: envs}}},
		"service ConfigMap": {Services: []previewv1alpha1.ServiceOverride{{TargetService: "api", ConfigMapOverrides: configMaps}}},
		"service Secret":    {Services: []previewv1alpha1.ServiceOverride{{TargetService: "api", SecretOverrides: secrets}}},
		"container env":     {Services: []previewv1alpha1.ServiceOverride{{TargetService: "api", Containers: []previewv1alpha1.ContainerOverride{{Name: "api", EnvOverrides: envs}}}}},
	} {
		preview := editPreview()
		spec.BaseNamespace = "staging"
		preview.Spec = spec
		reason, err := (&PolicyConfig{}).Validate(context.Background(), nil, preview)
		if err == nil || reason != "BaselineEditDenied" {
			t.Errorf("%s: got %q, %v", name, reason, err)
		}
		if (strings.Contains(name, "ConfigMap") || strings.Contains(name, "Secret")) && !strings.Contains(err.Error(), "key a ") {
			t.Errorf("%s: expected deterministic first key 'a', got %v", name, err)
		}
	}
}
