package manifestdiff

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"sigs.k8s.io/yaml"
)

// HelmRenderOptions configures invoking `helm template` for a local Helm chart.
type HelmRenderOptions struct {
	ChartPath   string
	ReleaseName string
	Namespace   string
	ValuesFiles []string
	SetValues   []string
	ExtraArgs   []string
	HelmBinary  string
}

// RenderHelmChart executes `helm template` and returns the rendered multi-document YAML.
func RenderHelmChart(ctx context.Context, opts HelmRenderOptions) ([]byte, error) {
	if strings.TrimSpace(opts.ChartPath) == "" {
		return nil, fmt.Errorf("helm chart path is required")
	}
	bin := opts.HelmBinary
	if bin == "" {
		bin = "helm"
	}
	release := opts.ReleaseName
	if release == "" {
		release = filepath.Base(filepath.Clean(opts.ChartPath))
		if release == "" || release == "." || release == "/" {
			release = "release"
		}
	}

	args := []string{"template", release, opts.ChartPath}
	if opts.Namespace != "" {
		args = append(args, "--namespace", opts.Namespace)
	}
	for _, vf := range opts.ValuesFiles {
		vf = strings.TrimSpace(vf)
		if vf != "" {
			args = append(args, "-f", vf)
		}
	}
	for _, sv := range opts.SetValues {
		sv = strings.TrimSpace(sv)
		if sv != "" {
			args = append(args, "--set", sv)
		}
	}
	args = append(args, opts.ExtraArgs...)

	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return nil, fmt.Errorf("helm template %q failed: %w: %s", opts.ChartPath, err, errMsg)
		}
		return nil, fmt.Errorf("helm template %q failed: %w", opts.ChartPath, err)
	}
	return stdout.Bytes(), nil
}

// RenderHelmChartAtGitRef archives the chart (and any repo-relative values files) from the
// specified Git ref into a temporary directory and renders it with `helm template`.
func RenderHelmChartAtGitRef(ctx context.Context, gitRef string, opts HelmRenderOptions) ([]byte, error) {
	if strings.TrimSpace(gitRef) == "" {
		return nil, fmt.Errorf("git ref is required")
	}
	if strings.TrimSpace(opts.ChartPath) == "" {
		return nil, fmt.Errorf("helm chart path is required")
	}

	// Determine repository root so relative paths map cleanly into git archive.
	topCmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	topOut, err := topCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("resolve git repository root for --helm-base-ref %q: %w", gitRef, err)
	}
	repoRoot := strings.TrimSpace(string(topOut))

	relPath := func(p string) (string, bool) {
		abs, absErr := filepath.Abs(p)
		if absErr != nil {
			return "", false
		}
		rel, relErr := filepath.Rel(repoRoot, abs)
		if relErr != nil || strings.HasPrefix(rel, "..") {
			return "", false
		}
		return filepath.ToSlash(rel), true
	}

	chartRel, ok := relPath(opts.ChartPath)
	if !ok {
		return nil, fmt.Errorf("helm chart path %q must be inside git repository %q when using --helm-base-ref", opts.ChartPath, repoRoot)
	}

	tmpDir, err := os.MkdirTemp("", "klados-helm-base-*")
	if err != nil {
		return nil, fmt.Errorf("create temp dir for base helm chart: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	localCharts, needsBuild, err := localChartDependencies(ctx, repoRoot, gitRef, chartRel)
	if err != nil {
		return nil, err
	}
	archivePaths := append([]string{chartRel}, localCharts...)
	mappedValues := make([]string, 0, len(opts.ValuesFiles))
	for _, vf := range opts.ValuesFiles {
		vf = strings.TrimSpace(vf)
		if vf == "" {
			continue
		}
		if vfRel, inside := relPath(vf); inside {
			archivePaths = append(archivePaths, vfRel)
			mappedValues = append(mappedValues, filepath.Join(tmpDir, filepath.FromSlash(vfRel)))
		} else {
			// External values file outside repo: reuse as-is.
			mappedValues = append(mappedValues, vf)
		}
	}

	// Extract only the chart and values files from gitRef without touching the working tree.
	gitArgs := append([]string{"-C", repoRoot, "archive", "--format=tar", gitRef, "--"}, archivePaths...)
	gitCmd := exec.CommandContext(ctx, "git", gitArgs...)
	tarCmd := exec.CommandContext(ctx, "tar", "-xf", "-", "-C", tmpDir)

	pipe, err := gitCmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pipe git archive: %w", err)
	}
	var gitStderr, tarStderr bytes.Buffer
	gitCmd.Stderr = &gitStderr
	tarCmd.Stdin = pipe
	tarCmd.Stderr = &tarStderr

	if err := tarCmd.Start(); err != nil {
		return nil, fmt.Errorf("start tar extract: %w", err)
	}
	if err := gitCmd.Run(); err != nil {
		_ = tarCmd.Wait()
		return nil, fmt.Errorf("git archive %q failed: %w: %s", gitRef, err, strings.TrimSpace(gitStderr.String()))
	}
	if err := tarCmd.Wait(); err != nil {
		return nil, fmt.Errorf("extract git archive %q failed: %w: %s", gitRef, err, strings.TrimSpace(tarStderr.String()))
	}

	// Charts are usually committed without their packaged dependencies, so fetch those first.
	for _, chart := range needsBuild {
		if err := helmDependencyBuild(ctx, opts.HelmBinary, filepath.Join(tmpDir, filepath.FromSlash(chart))); err != nil {
			return nil, err
		}
	}

	baseOpts := opts
	baseOpts.ChartPath = filepath.Join(tmpDir, filepath.FromSlash(chartRel))
	baseOpts.ValuesFiles = mappedValues
	return RenderHelmChart(ctx, baseOpts)
}

// localChartDependencies reads Chart.yaml at gitRef and returns the charts it references by file://,
// also indirectly, and the charts with dependencies in the order they have to be built.
func localChartDependencies(ctx context.Context, repoRoot, gitRef, chartRel string) (local, needsBuild []string, err error) {
	seen := map[string]bool{}
	var visit func(chart string) error
	visit = func(chart string) error {
		if seen[chart] {
			return nil
		}
		seen[chart] = true
		raw, err := exec.CommandContext(ctx, "git", "-C", repoRoot, "show", gitRef+":"+path.Join(chart, "Chart.yaml")).Output()
		if err != nil {
			return nil // helm reports a missing chart better than git does
		}
		var meta struct {
			Dependencies []struct {
				Repository string `json:"repository"`
			} `json:"dependencies"`
		}
		if err := yaml.Unmarshal(raw, &meta); err != nil {
			return fmt.Errorf("parse %s at %q: %w", path.Join(chart, "Chart.yaml"), gitRef, err)
		}
		for _, dep := range meta.Dependencies {
			rel, isLocal := strings.CutPrefix(dep.Repository, "file://")
			if !isLocal {
				continue
			}
			depPath := path.Join(chart, rel)
			if path.IsAbs(rel) || strings.HasPrefix(depPath, "..") {
				return fmt.Errorf("chart dependency %q is outside the git repository", dep.Repository)
			}
			if !seen[depPath] {
				local = append(local, depPath)
			}
			if err := visit(depPath); err != nil {
				return err
			}
		}
		if len(meta.Dependencies) > 0 {
			needsBuild = append(needsBuild, chart)
		}
		return nil
	}
	err = visit(chartRel)
	return local, needsBuild, err
}

func chartDependenciesPresent(chartDir string) bool {
	raw, err := os.ReadFile(filepath.Join(chartDir, "Chart.yaml"))
	if err != nil {
		return false
	}
	var meta struct {
		Dependencies []struct {
			Name string `json:"name"`
		} `json:"dependencies"`
	}
	if err := yaml.Unmarshal(raw, &meta); err != nil || len(meta.Dependencies) == 0 {
		return true
	}
	entries, err := os.ReadDir(filepath.Join(chartDir, "charts"))
	if err != nil {
		return false
	}
	for _, dep := range meta.Dependencies {
		found := false
		for _, e := range entries {
			name := e.Name()
			if name == dep.Name || (strings.HasPrefix(name, dep.Name+"-") && strings.HasSuffix(name, ".tgz")) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// helmDependencyBuild fetches the dependencies of a chart unless they are already present under charts/.
func helmDependencyBuild(ctx context.Context, bin, chartDir string) error {
	if bin == "" {
		bin = "helm"
	}
	if chartDependenciesPresent(chartDir) {
		return nil
	}
	if out, err := exec.CommandContext(ctx, bin, "dependency", "build", chartDir).CombinedOutput(); err != nil {
		return fmt.Errorf("helm dependency build for the baseline chart failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
