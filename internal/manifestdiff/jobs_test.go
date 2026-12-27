package manifestdiff

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func jobYAML(name, hook, extra string) string {
	annotations := ""
	if hook != "" {
		annotations = "\n  annotations:\n    helm.sh/hook: " + hook
	}
	return "---\napiVersion: batch/v1\nkind: Job\nmetadata:\n  name: " + name + annotations + `
spec:
  template:
    spec:
      serviceAccountName: migrator
      containers:
        - name: job
          image: ghcr.io/org/api:v2
          args: [migrate]
` + extra
}

func TestConvertJobsToHooks(t *testing.T) {
	base, err := ParseYAML([]byte(jobYAML("unchanged", "", "")+jobYAML("removed", "", "")), "staging")
	if err != nil {
		t.Fatal(err)
	}
	head, err := ParseYAML([]byte(
		jobYAML("unchanged", "", "")+
			jobYAML("plain", "", "")+
			jobYAML("migrate", "pre-install,pre-upgrade\n    helm.sh/hook-weight: \"-5\"", "")+
			jobYAML("seed", "post-upgrade", "")+
			jobYAML("smoke", "test", "")+
			jobYAML("mounts", "", "      volumes:\n        - name: data\n          emptyDir: {}\n")), "staging")
	if err != nil {
		t.Fatal(err)
	}
	res, err := ComputeDiff(base, head)
	if err != nil {
		t.Fatal(err)
	}
	ConvertJobsToHooks(head, res)

	names := func(hooks []previewv1alpha1.HookJobSpec) string {
		var out []string
		for _, h := range hooks {
			if !h.FromManifest || h.RunPolicy != "OnUpdate" || h.Image != "ghcr.io/org/api:v2" || h.ServiceAccountName != "" {
				t.Errorf("hook %+v", h)
			}
			out = append(out, h.Name)
		}
		return strings.Join(out, " ")
	}
	if pre, ready := names(res.Hooks.PreProvision), names(res.Hooks.PostReady); pre != "migrate plain" || ready != "seed" {
		t.Fatalf("preProvision %q, postReady %q", pre, ready)
	}
	unsupported := map[string]string{}
	for _, u := range res.Summary.Unsupported {
		unsupported[u.Name] = u.Reason
	}
	if len(unsupported) != 3 || !strings.Contains(unsupported["mounts"], "volumes") || !strings.Contains(unsupported["smoke"], "test") || unsupported["removed"] == "" {
		t.Fatalf("unsupported = %v", unsupported)
	}

	spec := &previewv1alpha1.PreviewEnvironmentSpec{Hooks: &previewv1alpha1.HooksSpec{PreProvision: []previewv1alpha1.HookJobSpec{{Name: "own"}}}}
	ApplyDiffToSpec(spec, res)
	if len(spec.Hooks.PreProvision) != 3 || len(spec.Hooks.PostReady) != 1 {
		t.Fatalf("spec hooks = %+v", spec.Hooks)
	}
}

func TestExclude(t *testing.T) {
	set, err := ParseYAML([]byte(baseChartYAML), "staging")
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Deployments) == 0 || len(set.Services) == 0 || len(set.ConfigMaps) == 0 {
		t.Fatal("fixture has nothing to exclude")
	}
	if err := set.Exclude([]string{"*"}, []string{"*"}); err != nil {
		t.Fatal(err)
	}
	if len(set.Deployments)+len(set.StatefulSets)+len(set.Services)+len(set.ConfigMaps) != 0 {
		t.Fatalf("left over: %+v", set)
	}
	if err := set.Exclude([]string{"["}, nil); err == nil {
		t.Fatal("expected an error for a broken pattern")
	}
}

// The baseline chart depends on a library chart in the same repository that is not packaged in git.
func TestRenderBaselineChartWithLocalDependency(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed")
	}
	repo, err := filepath.EvalSymlinks(t.TempDir()) // git prints the resolved path
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"charts/common/Chart.yaml":             "apiVersion: v2\nname: common\nversion: 1.0.0\ntype: library\n",
		"charts/common/templates/_helpers.tpl": `{{- define "common.name" -}}from-common{{- end -}}`,
		"charts/app/Chart.yaml":                "apiVersion: v2\nname: app\nversion: 1.0.0\ndependencies:\n  - name: common\n    version: 1.0.0\n    repository: file://../common\n",
		"charts/app/templates/cm.yaml":         "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ include \"common.name\" . }}\n",
	} {
		file := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"}, {"add", "."},
		{"-c", "user.name=test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "base"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	t.Chdir(repo)

	out, err := RenderHelmChartAtGitRef(context.Background(), "main", HelmRenderOptions{ChartPath: "charts/app"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "name: from-common") {
		t.Fatalf("got:\n%s", out)
	}
}
