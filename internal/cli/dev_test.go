package cli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestLoadDevConfigAndPlanGeneration(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "apps", "api")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}

	cfgYAML := `
namespace: staging
routing:
  mode: both
  baseDomain: preview.example.com
  baggageKey: klados-preview
resources:
  - name: bus
    from: {kind: StatefulSet, name: kafka}
    data: snapshot
    env: {KAFKA_BROKERS: address}
  - name: db
    class: postgres
    params: {version: "17"}
    services: [api, web]
  - name: search
    class: opensearch
    services: [web]
services:
  web:
    dir: apps/web
    command: ["pnpm", "dev"]
    ports:
      - remote: 3000
        local: 5173
  api:
    dir: apps/api
    meshRouting: true
    meshPorts: [8080]
    command: ["pnpm", "dev"]
    ports:
      - remote: 8080
        local: 3000
    forwards:
      - name: billing
        host: billing.staging.svc
        port: 8080
    extraEnv:
      LOG_LEVEL: debug
    skipEnvRewrite: [EGRESS_ALLOWED]
  substrate-backend:
    mode: sync
    dir: apps/substrate-backend
    sync:
      image: ghcr.io/org/go-dev:1.26
      workDir: /workspace
      command: ["air"]
      cachePvcSize: 2Gi
      debugPorts: [2345]
      ignore: ["tmp"]
`
	cfgPath := filepath.Join(root, "klados.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	found := FindDevConfigFile(nested)
	if found != cfgPath {
		t.Fatalf("expected FindDevConfigFile to locate %q, got %q", cfgPath, found)
	}

	cfg, err := LoadDevConfig(found)
	if err != nil {
		t.Fatalf("LoadDevConfig: %v", err)
	}
	if cfg.Namespace != "staging" || len(cfg.Services) != 3 {
		t.Fatalf("unexpected loaded config: ns=%q services=%d", cfg.Namespace, len(cfg.Services))
	}

	plans, err := buildDevServicePlans(devPlanInputs{
		devCfg:       cfg,
		serviceNames: []string{"api,substrate-backend"},
	})
	if err != nil {
		t.Fatalf("buildDevServicePlans: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 plans, got %d", len(plans))
	}
	if plans[0].Override.Dev.EffectiveMode() != previewv1alpha1.DevModeTunnel || plans[0].PortMap[8080] != 3000 {
		t.Fatalf("unexpected api plan: %+v", plans[0])
	}
	if !plans[0].Override.MeshRouting || len(plans[0].Override.MeshPorts) != 1 || plans[0].Override.MeshPorts[0] != 8080 {
		t.Fatalf("unexpected mesh config on api override: routing=%v ports=%v", plans[0].Override.MeshRouting, plans[0].Override.MeshPorts)
	}
	if got := plans[0].Config.SkipEnvRewrite; len(got) != 1 || got[0] != "EGRESS_ALLOWED" {
		t.Fatalf("unexpected skipEnvRewrite: %v", got)
	}
	if plans[0].WorkDir != nested {
		t.Fatalf("expected resolved dir %q, got %q", nested, plans[0].WorkDir)
	}
	if plans[1].Override.Dev.EffectiveMode() != previewv1alpha1.DevModeSync || plans[1].Override.Dev.Sync.Image != "ghcr.io/org/go-dev:1.26" {
		t.Fatalf("unexpected sync plan: %+v", plans[1])
	}

	spec := buildDevPreviewSpec(devSpecInputs{
		baseNS: "staging",
		devCfg: cfg,
		plans:  plans,
	})
	if spec.Routing == nil || spec.Routing.Mode != previewv1alpha1.RoutingModeBoth || spec.Routing.BaseDomain != "preview.example.com" || spec.Routing.BaggageKey != "klados-preview" {
		t.Fatalf("unexpected routing spec: %+v", spec.Routing)
	}
	// Without web, which is not part of this session.
	want := []previewv1alpha1.ResourceSpec{
		{Name: "bus", From: &previewv1alpha1.ResourceSource{Kind: "StatefulSet", Name: "kafka"}, Data: previewv1alpha1.ResourceDataSnapshot, Env: map[string]string{"KAFKA_BROKERS": "address"}},
		{Name: "db", Class: "postgres", Params: map[string]string{"version": "17"}, Services: []string{"api"}},
	}
	if !reflect.DeepEqual(spec.Resources, want) {
		t.Fatalf("resources\n got %+v\nwant %+v", spec.Resources, want)
	}

	// A misspelled key must not leave the services on the shared database.
	if err := os.WriteFile(cfgPath, []byte("resource: [{name: db, class: postgres}]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDevConfig(cfgPath); err == nil || !strings.Contains(err.Error(), "resource") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpsertDevPreviewIncrementalMergeVsReplace(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	_ = previewv1alpha1.AddToScheme(scheme)

	existing := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alice", Namespace: "app"},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "app",
			Services: []previewv1alpha1.ServiceOverride{
				{
					TargetService: "api",
					Dev:           &previewv1alpha1.ServiceDevSpec{Enabled: true, Mode: previewv1alpha1.DevModeTunnel},
				},
			},
			Resources: []previewv1alpha1.ResourceSpec{{Name: "db", Class: "postgres", Services: []string{"api"}}, {Name: "bus", Class: "kafka"}},
		},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).Build()
	key := types.NamespacedName{Namespace: "app", Name: "alice"}

	// Second terminal attaches "worker" without --replace -> must preserve "api"!
	desired := previewv1alpha1.PreviewEnvironmentSpec{
		BaseNamespace: "app",
		Services: []previewv1alpha1.ServiceOverride{
			{
				TargetService: "worker",
				Dev:           &previewv1alpha1.ServiceDevSpec{Enabled: true, Mode: previewv1alpha1.DevModeTunnel},
			},
		},
		Resources: []previewv1alpha1.ResourceSpec{
			{Name: "db", Class: "mysql", Services: []string{"worker"}}, {Name: "bus", Class: "kafka", Services: []string{"worker"}}, {Name: "cache", Class: "redis"},
		},
	}
	updated, err := upsertDevPreview(ctx, c, key, desired, false, 10*time.Second)
	if err != nil {
		t.Fatalf("upsertDevPreview merge: %v", err)
	}
	if len(updated.Spec.Services) != 2 || updated.Spec.Services[0].TargetService != "api" || updated.Spec.Services[1].TargetService != "worker" {
		t.Fatalf("expected merged services [api, worker], got %+v", updated.Spec.Services)
	}

	// The database that api uses stays as it is; worker only joins it.
	wantResources := []previewv1alpha1.ResourceSpec{{Name: "db", Class: "postgres", Services: []string{"api", "worker"}}, {Name: "bus", Class: "kafka"}, {Name: "cache", Class: "redis"}}
	if !reflect.DeepEqual(updated.Spec.Resources, wantResources) {
		t.Fatalf("merged resources %+v", updated.Spec.Resources)
	}

	// With replace=true -> replaces spec.services cleanly.
	replaced, err := upsertDevPreview(ctx, c, key, desired, true, 10*time.Second)
	if err != nil {
		t.Fatalf("upsertDevPreview replace: %v", err)
	}
	if len(replaced.Spec.Services) != 1 || replaced.Spec.Services[0].TargetService != "worker" {
		t.Fatalf("expected replaced services [worker], got %+v", replaced.Spec.Services)
	}
}

func TestPortAndForwardParsersAndDotEnv(t *testing.T) {
	pm, err := parsePortMapping("8080:3000")
	if err != nil || pm.Remote != 8080 || pm.Local != 3000 {
		t.Fatalf("unexpected port mapping: %+v err=%v", pm, err)
	}
	pmSame, err := parsePortMapping("5173")
	if err != nil || pmSame.Remote != 5173 || pmSame.Local != 5173 {
		t.Fatalf("unexpected single port mapping: %+v err=%v", pmSame, err)
	}
	if _, err := parsePortMapping("bad"); err == nil {
		t.Fatalf("expected invalid port mapping error")
	}

	fw, err := parseForwardFlag("18080:billing.app.svc:8080")
	if err != nil || fw.LocalPort != 18080 || fw.Host != "billing.app.svc" || fw.Port != 8080 {
		t.Fatalf("unexpected forward: %+v err=%v", fw, err)
	}
	fwAuto, err := parseForwardFlag("redis-prev:6379")
	if err != nil || fwAuto.LocalPort != 0 || fwAuto.Host != "redis-prev" || fwAuto.Port != 6379 {
		t.Fatalf("unexpected auto forward: %+v err=%v", fwAuto, err)
	}

	envPath := filepath.Join(t.TempDir(), ".env.klados")
	if err := writeDotEnvFile(envPath, map[string]string{
		"DATABASE_URL": "postgres://u:p@127.0.0.1:54321/app",
		"GREETING":     "hello world",
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "DATABASE_URL=postgres://u:p@127.0.0.1:54321/app\n") || !strings.Contains(content, `GREETING="hello world"`) {
		t.Fatalf("unexpected .env content:\n%s", content)
	}

	merged := mergeHostAndPreviewEnv([]string{"PATH=/usr/local/bin", "DATABASE_URL=old"}, map[string]string{
		"PATH":         "/pod/bin",
		"DATABASE_URL": "postgres://127.0.0.1:54321/preview",
	})
	joined := strings.Join(merged, "\n")
	if !strings.Contains(joined, "PATH=/usr/local/bin") || !strings.Contains(joined, "DATABASE_URL=postgres://127.0.0.1:54321/preview") {
		t.Fatalf("unexpected merged env:\n%s", joined)
	}
}

func devPlan(name, target string, mode previewv1alpha1.DevMode) devServicePlan {
	return devServicePlan{LogicalName: name, Override: previewv1alpha1.ServiceOverride{
		TargetService: target,
		Dev:           &previewv1alpha1.ServiceDevSpec{Enabled: true, Mode: mode},
	}}
}

func TestResolveDevTargets(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = previewv1alpha1.AddToScheme(scheme)
	profile := func(name string, targets ...string) *previewv1alpha1.ServiceProfile {
		p := &previewv1alpha1.ServiceProfile{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "app"}}
		for _, tg := range targets {
			p.Spec.Workloads = append(p.Spec.Workloads, previewv1alpha1.ServiceProfileWorkload{TargetService: tg})
		}
		return p
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		profile("shop", "shop-api"),
		profile("docs", "docs-api", "docs-worker"),
	).Build()

	plans := []devServicePlan{
		devPlan("shop", "shop", previewv1alpha1.DevModeTunnel),
		devPlan("plain", "plain", previewv1alpha1.DevModeTunnel),
		devPlan("docs", "docs-worker", previewv1alpha1.DevModeTunnel),
	}
	plans[2].Override.ProfileRef = "docs"
	if err := resolveDevTargets(context.Background(), c, "app", plans); err != nil {
		t.Fatal(err)
	}
	if got := plans[0].Override; got.TargetService != "shop-api" || got.ProfileRef != "shop" {
		t.Errorf("profile name not resolved: %+v", got)
	}
	if got := plans[1].Override; got.TargetService != "plain" || got.ProfileRef != "" {
		t.Errorf("service without profile changed: %+v", got)
	}
	if got := plans[2].Override.TargetService; got != "docs-worker" {
		t.Errorf("explicit workload changed to %q", got)
	}

	err := resolveDevTargets(context.Background(), c, "app", []devServicePlan{devPlan("docs", "docs", previewv1alpha1.DevModeTunnel)})
	if err == nil || !strings.Contains(err.Error(), "profile: docs") || !strings.Contains(err.Error(), "docs-api, docs-worker") {
		t.Errorf("expected an error listing profile and workloads, got %v", err)
	}
}

func TestDevAttachable(t *testing.T) {
	tun, syn := previewv1alpha1.DevModeTunnel, previewv1alpha1.DevModeSync
	st := func(name string, mode previewv1alpha1.DevMode, ready bool) previewv1alpha1.ServiceStatus {
		return previewv1alpha1.ServiceStatus{TargetService: name, DevMode: mode, Ready: ready}
	}
	cond := func(typ, status string) previewv1alpha1.PreviewCondition {
		return previewv1alpha1.PreviewCondition{Type: typ, Status: status}
	}
	plans := []devServicePlan{devPlan("api", "api", syn), devPlan("web", "web", tun)}
	for _, tc := range []struct {
		name  string
		phase previewv1alpha1.PreviewPhase
		svcs  []previewv1alpha1.ServiceStatus
		conds []previewv1alpha1.PreviewCondition
		want  bool
	}{
		{"ready", previewv1alpha1.PhaseReady, nil, nil, true},
		{"only sync unready", previewv1alpha1.PhaseProvisioning, []previewv1alpha1.ServiceStatus{st("api", syn, false), st("web", tun, true)}, []previewv1alpha1.PreviewCondition{cond("ResourcesReady", "True"), cond("WorkloadReady", "False")}, true},
		{"resources provisioning with stale services", previewv1alpha1.PhaseProvisioning, []previewv1alpha1.ServiceStatus{st("api", syn, false), st("web", tun, true)}, []previewv1alpha1.PreviewCondition{cond("ResourcesReady", "False")}, false},
		{"prereq hooks running with stale services", previewv1alpha1.PhaseProvisioning, []previewv1alpha1.ServiceStatus{st("api", syn, true), st("web", tun, true)}, []previewv1alpha1.PreviewCondition{cond("HooksReady", "False")}, false},
		{"postReady hooks running after workloads ready", previewv1alpha1.PhaseProvisioning, []previewv1alpha1.ServiceStatus{st("api", syn, true), st("web", tun, true)}, []previewv1alpha1.PreviewCondition{{Type: "HooksReady", Status: "False", Reason: "Running"}, {Type: "Ready", Status: "False", Reason: "HooksRunning"}}, true},
		{"tunnel unready", previewv1alpha1.PhaseProvisioning, []previewv1alpha1.ServiceStatus{st("api", syn, false), st("web", tun, false)}, nil, false},
		{"other service unready", previewv1alpha1.PhaseProvisioning, []previewv1alpha1.ServiceStatus{st("api", syn, false), st("web", tun, true), st("db", "", false)}, nil, false},
		{"stale status", previewv1alpha1.PhaseProvisioning, []previewv1alpha1.ServiceStatus{st("api", "", true), st("web", tun, true)}, nil, false},
		{"before workloads", previewv1alpha1.PhaseProvisioning, nil, nil, false},
	} {
		cur := &previewv1alpha1.PreviewEnvironment{}
		cur.Status.Phase, cur.Status.Services, cur.Status.Conditions = tc.phase, tc.svcs, tc.conds
		if got := devAttachable(cur, plans); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
