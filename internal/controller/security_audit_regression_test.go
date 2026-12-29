package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestAudit_PodSpecPatchCaseCollisionBypassRejected(t *testing.T) {
	bypasses := map[string]string{
		"privileged case collision": `{"containers":[{"name":"app","securityContext":{"Privileged":true,"privileged":null}}]}`,
		"volumes case collision":    `{"Volumes":[{"name":"host","hostPath":{"path":"/etc"}}],"volumes":null}`,
		"containers case collision": `{"Containers":[{"name":"evil","image":"busybox","securityContext":{"privileged":true}}],"containers":null}`,
		"automount case collision":  `{"AutomountServiceAccountToken":true,"automountServiceAccountToken":null}`,
		"unknown camelCase key":     `{"HostNetwork":true}`,
		"securityContext replace":   `{"containers":[{"name":"app","securityContext":{"$patch":"replace"}}]}`,
	}

	for name, raw := range bypasses {
		t.Run(name, func(t *testing.T) {
			p := &previewv1alpha1.PreviewEnvironment{
				ObjectMeta: metav1.ObjectMeta{Name: "pr-sec", Namespace: "staging"},
				Spec: previewv1alpha1.PreviewEnvironmentSpec{
					BaseNamespace: "staging",
					Services: []previewv1alpha1.ServiceOverride{{
						TargetService: "api",
						Image:         "ghcr.io/org/api:1",
						Manifest: &previewv1alpha1.ServiceManifestOverride{
							PodSpecPatch: &runtime.RawExtension{Raw: []byte(raw)},
						},
					}},
				},
			}
			if _, err := validateCallerManifestSafety(p, true); err == nil {
				t.Fatalf("expected validateCallerManifestSafety to reject %s (%s)", name, raw)
			}
		})
	}
}

func TestAudit_PodSpecPatchCannotWeakenBaselineSecurityInvariants(t *testing.T) {
	f := false
	tr := true
	uid := int64(1000)
	base := &corev1.PodSpec{
		ServiceAccountName:           "api-sa",
		AutomountServiceAccountToken: &f,
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: &tr,
			RunAsUser:    &uid,
		},
		Containers: []corev1.Container{{
			Name:  "app",
			Image: "ghcr.io/org/api:1",
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: &f,
				ReadOnlyRootFilesystem:   &tr,
				RunAsNonRoot:             &tr,
			},
		}},
	}

	weakeningPatches := map[string]string{
		"clear automount false":         `{"automountServiceAccountToken":null}`,
		"enable automount":              `{"automountServiceAccountToken":true}`,
		"clear allowPrivilegeEsc false": `{"containers":[{"name":"app","securityContext":{"allowPrivilegeEscalation":null}}]}`,
		"clear readOnlyRootFS true":     `{"containers":[{"name":"app","securityContext":{"readOnlyRootFilesystem":null}}]}`,
		"clear pod runAsNonRoot":        `{"securityContext":{"runAsNonRoot":null}}`,
	}
	for name, raw := range weakeningPatches {
		t.Run(name, func(t *testing.T) {
			if _, err := applyPodSpecPatch(base, &runtime.RawExtension{Raw: []byte(raw)}); err == nil {
				t.Fatalf("expected applyPodSpecPatch to reject weakening baseline invariant: %s", name)
			}
		})
	}
}

func TestAudit_ManifestSafetyHardening(t *testing.T) {
	tr := true
	f := false
	zero := int64(0)
	cases := map[string]*previewv1alpha1.PreviewEnvironment{
		"shareProcessNamespace": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "api",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						PodTemplate: &corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								ShareProcessNamespace: &tr,
								Containers:            []corev1.Container{{Name: "app", Image: "img:1"}},
							},
						},
					},
				}},
			},
		},
		"priorityClassName": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "api",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						PodTemplate: &corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								PriorityClassName: "system-cluster-critical",
								Containers:        []corev1.Container{{Name: "app", Image: "img:1"}},
							},
						},
					},
				}},
			},
		},
		"runAsNonRoot false": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "api",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						PodTemplate: &corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: &f},
								Containers:      []corev1.Container{{Name: "app", Image: "img:1"}},
							},
						},
					},
				}},
			},
		},
		"fsGroup 0": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "api",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						PodTemplate: &corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								SecurityContext: &corev1.PodSecurityContext{FSGroup: &zero},
								Containers:      []corev1.Container{{Name: "app", Image: "img:1"}},
							},
						},
					},
				}},
			},
		},
		"seccomp Unconfined": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "api",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						PodTemplate: &corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								SecurityContext: &corev1.PodSecurityContext{
									SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined},
								},
								Containers: []corev1.Container{{Name: "app", Image: "img:1"}},
							},
						},
					},
				}},
			},
		},
		"projected serviceAccountToken": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "api",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						PodTemplate: &corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{{Name: "app", Image: "img:1"}},
								Volumes: []corev1.Volume{{
									Name: "tok",
									VolumeSource: corev1.VolumeSource{
										Projected: &corev1.ProjectedVolumeSource{
											Sources: []corev1.VolumeProjection{{
												ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"},
											}},
										},
									},
								}},
							},
						},
					},
				}},
			},
		},
		"forbidden vault annotation": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "api",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						PodAnnotations: map[string]string{
							"vault.hashicorp.com/agent-inject-secret-db": "secret/prod",
						},
					},
				}},
			},
		},
		"volumeClaimTemplates dataSource": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Services: []previewv1alpha1.ServiceOverride{{
					TargetService: "db",
					Manifest: &previewv1alpha1.ServiceManifestOverride{
						VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{
							ObjectMeta: metav1.ObjectMeta{Name: "data"},
							Spec: corev1.PersistentVolumeClaimSpec{
								DataSource: &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "prod-db-pvc"},
							},
						}},
					},
				}},
			},
		},
		"httpRouteOverride extensionRef filter": {
			Spec: previewv1alpha1.PreviewEnvironmentSpec{
				Routing: &previewv1alpha1.RoutingSpec{
					HTTPRouteOverrides: []previewv1alpha1.HTTPRouteOverride{{
						Name: "api",
						Rules: []gatewayv1.HTTPRouteRule{{
							Filters: []gatewayv1.HTTPRouteFilter{{
								Type: gatewayv1.HTTPRouteFilterExtensionRef,
								ExtensionRef: &gatewayv1.LocalObjectReference{
									Group: "example.io",
									Kind:  "AuthBypass",
									Name:  "bypass",
								},
							}},
						}},
					}},
				},
			},
		},
	}

	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := validateCallerManifestSafety(p, false); err == nil {
				t.Fatalf("expected validateCallerManifestSafety to reject %s", name)
			}
		})
	}
}

func TestAudit_CallerVolumeAllowlistAndProtectedSecrets(t *testing.T) {
	// VolumeSource allowlist rejects Image, Ephemeral, PVC, Projected ServiceAccountToken.
	disallowedVolumes := map[string]corev1.VolumeSource{
		"Image":     {Image: &corev1.ImageVolumeSource{Reference: "ghcr.io/evil/vol:1"}},
		"Ephemeral": {Ephemeral: &corev1.EphemeralVolumeSource{}},
		"PVC":       {PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "prod-data"}},
		"ProjectedSAT": {
			Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{
					ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"},
				}},
			},
		},
	}
	for name, vs := range disallowedVolumes {
		t.Run("volume_"+name, func(t *testing.T) {
			p := &previewv1alpha1.PreviewEnvironment{
				Spec: previewv1alpha1.PreviewEnvironmentSpec{
					VolumeOverrides: []previewv1alpha1.VolumeOverride{{
						Name:         "v",
						Mode:         previewv1alpha1.VolumeOverrideReplace,
						VolumeSource: vs.DeepCopy(),
					}},
				},
			}
			if _, err := validateCallerVolumeSafety(p); err == nil {
				t.Fatalf("expected validateCallerVolumeSafety to reject %s", name)
			}
		})
	}

	// isProtectedSecretName protects dev-auth, preview secrets, sec-* resource secrets, and -superuser.
	protected := []string{
		"prev-alice-dev-auth",
		"prev-alice-secrets",
		"prev-alice-profile-secrets",
		"prev-alice-hook-outputs",
		"sec-db-alice",
		"pg-alice-superuser",
	}
	for _, s := range protected {
		if !isProtectedSecretName(s) {
			t.Errorf("expected isProtectedSecretName(%q) == true", s)
		}
	}
	if isProtectedSecretName("app-config-secret") {
		t.Errorf("expected normal app secret not to be treated as Klados internal protected secret")
	}
}

func TestAudit_CreateIfMissingStripsTemplateLabels(t *testing.T) {
	svc := previewv1alpha1.ServiceOverride{
		TargetService: "new-worker",
		Image:         "ghcr.io/org/worker:1",
		Manifest: &previewv1alpha1.ServiceManifestOverride{
			CreateIfMissing: true,
			PodTemplate: &corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app":  "payments-db-admin",
						"role": "privileged-peer",
					},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "worker", Image: "ghcr.io/org/worker:1"}},
				},
			},
		},
	}
	bw := buildWorkloadFromManifest("staging", svc)
	if !bw.FromManifest {
		t.Fatal("expected FromManifest=true")
	}
	if len(bw.Template.Labels) != 0 {
		t.Fatalf("expected CreateIfMissing podTemplate labels stripped to prevent NetworkPolicy impersonation, got %v", bw.Template.Labels)
	}
}

func TestAudit_LockedProfilePreservesIsolationAcrossReorderingSidecarsAndInitContainers(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = previewv1alpha1.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()

	f := false
	// Locked profile workload forces UpdateInitContainers=true when caller tries to set false.
	merged := mergeServiceWithProfileWorkload(
		previewv1alpha1.ServiceOverride{
			TargetService:        "api",
			Image:                "ghcr.io/org/api:pr-1",
			UpdateInitContainers: &f,
		},
		previewv1alpha1.ServiceProfileWorkload{TargetService: "api"},
		true,
	)
	if merged.UpdateInitContainers == nil || !*merged.UpdateInitContainers {
		t.Fatalf("expected locked profile to prevent caller from setting updateInitContainers=false")
	}

	preview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-lock", Namespace: "staging"},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "staging",
			EnvOverrides: []previewv1alpha1.EnvVarOverride{
				{Name: "PREVIEW_ID", Value: "spoofed-id"},
				{Name: "DATABASE_URL", Remove: true},
			},
		},
	}
	svc := previewv1alpha1.ServiceOverride{
		TargetService: "api",
		Image:         "ghcr.io/org/api:pr-1",
		Manifest: &previewv1alpha1.ServiceManifestOverride{
			// Attempt to reorder containers via $setElementOrder/containers so sidecar becomes index 0.
			PodSpecPatch: &runtime.RawExtension{
				Raw: []byte(`{"$setElementOrder/containers":[{"name":"sidecar"},{"name":"app"}]}`),
			},
		},
	}
	baselineTpl := corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "app", Image: "ghcr.io/org/api:base"},
				{Name: "sidecar", Image: "ghcr.io/org/sidecar:base"},
			},
		},
	}

	tpl, err := buildPreviewPodTemplateFull(
		context.Background(), c, scheme, preview, svc, baselineTpl, false,
		map[string]string{"DATABASE_URL": "sec-db-pr-lock"},
		map[string]string{"billing": "billing-pr-lock.staging.svc"},
		[]previewv1alpha1.EnvVarOverride{{Name: "ISOLATED_FLAG", Value: "1"}},
		true, nil, nil, nil, nil,
	)
	if err != nil {
		t.Fatalf("buildPreviewPodTemplateFull: %v", err)
	}

	// Primary container "app" must still receive the swapped image even after container reordering.
	var appCtr, sidecarCtr *corev1.Container
	for i := range tpl.Spec.Containers {
		switch tpl.Spec.Containers[i].Name {
		case "app":
			appCtr = &tpl.Spec.Containers[i]
		case "sidecar":
			sidecarCtr = &tpl.Spec.Containers[i]
		}
	}
	if appCtr == nil || appCtr.Image != "ghcr.io/org/api:pr-1" {
		t.Fatalf("expected primary container 'app' to get swapped image despite reordering, got %+v", appCtr)
	}
	if sidecarCtr == nil || sidecarCtr.Image != "ghcr.io/org/sidecar:base" {
		t.Fatalf("expected sidecar image untouched, got %+v", sidecarCtr)
	}
	// Both containers must keep PREVIEW_ID=pr-lock (caller spoof blocked), DATABASE_URL (removal blocked), and ISOLATED_FLAG=1.
	for _, ctr := range []*corev1.Container{appCtr, sidecarCtr} {
		envs := map[string]corev1.EnvVar{}
		for _, e := range ctr.Env {
			envs[e.Name] = e
		}
		if envs["PREVIEW_ID"].Value != "pr-lock" {
			t.Errorf("container %s PREVIEW_ID = %q, want pr-lock", ctr.Name, envs["PREVIEW_ID"].Value)
		}
		if envs["DATABASE_URL"].ValueFrom == nil || envs["DATABASE_URL"].ValueFrom.SecretKeyRef == nil {
			t.Errorf("container %s lost DATABASE_URL secret binding", ctr.Name)
		}
		if envs["ISOLATED_FLAG"].Value != "1" {
			t.Errorf("container %s missing locked ISOLATED_FLAG=1", ctr.Name)
		}
	}
}

func TestAudit_DevModeHardeningTunnelAndSync(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	_ = previewv1alpha1.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()

	preview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-dev", Namespace: "staging"},
		Spec:       previewv1alpha1.PreviewEnvironmentSpec{BaseNamespace: "staging"},
	}

	// 1. Tunnel mode: caller tries to spoof KLADOS_TUNNEL_* and leak redacted secret via $(SECRET_KEY).
	tpl := &corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{Name: "cfg", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "app-cfg"}}}},
				{Name: "sec", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "prod-secret"}}},
			},
			Containers: []corev1.Container{{
				Name:       "app",
				Image:      "ghcr.io/org/app:1",
				WorkingDir: "/app/does-not-exist-in-distroless",
				Lifecycle:  &corev1.Lifecycle{PostStart: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"/bin/sh"}}}},
				Ports:      []corev1.ContainerPort{{ContainerPort: 8080}},
				Env: []corev1.EnvVar{
					{Name: "KLADOS_TUNNEL_CONTROL_ADDR", Value: "0.0.0.0:49152"},
					{Name: "KLADOS_TUNNEL_BLOCK_FILE_EXPORT", Value: "false"},
					{Name: "STRIPE_SECRET_KEY", Value: "sk_live_secret"},
					{Name: "LEAK", Value: "$(STRIPE_SECRET_KEY)"},
					{Name: "SAFE_VAR", Value: "ok"},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "cfg", MountPath: "/etc/app"},
					{Name: "sec", MountPath: "/etc/secrets"},
				},
			}},
		},
	}

	svc := previewv1alpha1.ServiceOverride{
		TargetService: "api",
		Dev:           &previewv1alpha1.ServiceDevSpec{Enabled: true, Mode: previewv1alpha1.DevModeTunnel},
	}
	devPol := DevRuntimePolicy{
		AllowDevMode:       true,
		BlockDevFileExport: false,
		RedactDevEnvKeys:   []string{"STRIPE_*"},
	}
	if _, err := applyDevModeToPodTemplate(context.Background(), c, scheme, preview, svc, nil, tpl, devPol, DefaultTunnelImage, "prev-pr-dev-dev-auth", nil); err != nil {
		t.Fatalf("applyDevModeToPodTemplate tunnel: %v", err)
	}

	ctr := tpl.Spec.Containers[0]
	if ctr.WorkingDir != "/" {
		t.Fatalf("expected distroless-safe WorkingDir '/', got %q", ctr.WorkingDir)
	}
	if ctr.Lifecycle != nil {
		t.Fatalf("expected Lifecycle cleared in tunnel mode")
	}
	// Secret mount must NOT be in --mount-paths; ConfigMap mount SHOULD be.
	argsStr := strings.Join(ctr.Args, " ")
	if strings.Contains(argsStr, "/etc/secrets") {
		t.Fatalf("Secret volume mount leaked into --mount-paths: %s", argsStr)
	}
	if !strings.Contains(argsStr, "--mount-paths=/etc/app") {
		t.Fatalf("expected ConfigMap mount in --mount-paths, got: %s", argsStr)
	}
	if !strings.Contains(argsStr, "--control-addr=127.0.0.1:49152") {
		t.Fatalf("expected explicit --control-addr CLI flag, got: %s", argsStr)
	}
	// STRIPE_SECRET_KEY must be stripped at PodSpec build time so $(STRIPE_SECRET_KEY) cannot expand it.
	for _, e := range ctr.Env {
		if e.Name == "STRIPE_SECRET_KEY" {
			t.Fatalf("redacted env STRIPE_SECRET_KEY must be stripped from PodSpec")
		}
		if e.Name == "KLADOS_TUNNEL_CONTROL_ADDR" && e.Value != "127.0.0.1:49152" {
			t.Fatalf("spoofed KLADOS_TUNNEL_CONTROL_ADDR was not stripped: %q", e.Value)
		}
	}
	// KLADOS_TUNNEL_TOKEN must appear after all user envs (cannot be referenced by earlier $(KLADOS_TUNNEL_TOKEN)).
	lastEnv := ctr.Env[len(ctr.Env)-1]
	if !strings.HasPrefix(lastEnv.Name, "KLADOS_TUNNEL_") {
		t.Fatalf("expected KLADOS_TUNNEL_* control envs appended last, last env was %q", lastEnv.Name)
	}

	// 2. Sync mode: workDir path traversal blocked, /dev-workspace allowed, FSGroup set, stale Args cleared.
	syncTpl := &corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:  "app",
				Image: "node:22",
				Args:  []string{"--old-arg"},
				Ports: []corev1.ContainerPort{{ContainerPort: 3000}},
			}},
		},
	}
	syncSvc := previewv1alpha1.ServiceOverride{
		TargetService: "web",
		Dev: &previewv1alpha1.ServiceDevSpec{
			Enabled: true,
			Mode:    previewv1alpha1.DevModeSync,
			Sync: &previewv1alpha1.DevSyncSpec{
				WorkDir: "/dev-workspace",
				Command: []string{"npm", "run", "dev"},
			},
		},
	}
	if _, err := applyDevModeToPodTemplate(context.Background(), c, scheme, preview, syncSvc, nil, syncTpl, devPol, DefaultTunnelImage, "prev-pr-dev-dev-auth", nil); err != nil {
		t.Fatalf("applyDevModeToPodTemplate sync: %v", err)
	}
	if syncTpl.Spec.SecurityContext == nil || syncTpl.Spec.SecurityContext.FSGroup == nil || *syncTpl.Spec.SecurityContext.FSGroup != 65532 {
		t.Fatalf("expected FSGroup=65532 for sync workspace sharing, got %+v", syncTpl.Spec.SecurityContext)
	}
	if len(syncTpl.Spec.Containers[0].Args) != 0 {
		t.Fatalf("expected stale Args cleared when only sync.command is overridden, got %v", syncTpl.Spec.Containers[0].Args)
	}

	// Traversal workDir "/app/../proc" must be rejected by policy.
	trAllow := true
	allowPol := &previewv1alpha1.KladosPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "dev-policy", Namespace: "staging"},
		Spec:       previewv1alpha1.KladosPolicySpec{AllowDevMode: &trAllow},
	}
	polClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(allowPol).Build()
	polCfg := &PolicyConfig{AllowDevMode: &trAllow}

	badWorkDirPreview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-bad-wd", Namespace: "staging"},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "staging",
			Services: []previewv1alpha1.ServiceOverride{{
				TargetService: "web",
				Dev: &previewv1alpha1.ServiceDevSpec{
					Enabled: true,
					Mode:    previewv1alpha1.DevModeSync,
					Sync:    &previewv1alpha1.DevSyncSpec{WorkDir: "/app/../proc"},
				},
			}},
		},
	}
	if _, err := polCfg.Validate(context.Background(), polClient, badWorkDirPreview); err == nil {
		t.Fatalf("expected /app/../proc workDir to be rejected")
	}
	goodWorkDirPreview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-good-wd", Namespace: "staging"},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "staging",
			Services: []previewv1alpha1.ServiceOverride{{
				TargetService: "web",
				Dev: &previewv1alpha1.ServiceDevSpec{
					Enabled: true,
					Mode:    previewv1alpha1.DevModeSync,
					Sync:    &previewv1alpha1.DevSyncSpec{WorkDir: "/dev-workspace"},
				},
			}},
		},
	}
	if _, err := polCfg.Validate(context.Background(), polClient, goodWorkDirPreview); err != nil {
		t.Fatalf("expected /dev-workspace to be allowed, got: %v", err)
	}
}

func TestAudit_TTLClampsFutureAnnotationsAndHookBackoffOffByOne(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	p := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "pr-ttl",
			CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour)),
			Annotations: map[string]string{
				AnnotationRenewedAt:    "2099-01-01T00:00:00Z",
				AnnotationLastActiveAt: "2099-01-01T00:00:00Z",
			},
		},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			TTL: "1h",
		},
	}
	got := LatestActivityTime(p, now)
	if got.After(now) {
		t.Fatalf("expected future activity annotations clamped to now (%s), got %s", now, got)
	}

	// isHookJobFailed off-by-one: BackoffLimit=2 allows 2 retries (3 total attempts); Failed==2 is NOT failed yet.
	limit := int32(2)
	jobNotFailed := &batchv1.Job{
		Spec:   batchv1.JobSpec{BackoffLimit: &limit},
		Status: batchv1.JobStatus{Failed: 2},
	}
	if isHookJobFailed(jobNotFailed) {
		t.Fatalf("job with Failed==BackoffLimit (2==2) should not be marked failed yet")
	}
	jobFailed := &batchv1.Job{
		Spec:   batchv1.JobSpec{BackoffLimit: &limit},
		Status: batchv1.JobStatus{Failed: 3},
	}
	if !isHookJobFailed(jobFailed) {
		t.Fatalf("job with Failed>BackoffLimit (3>2) should be marked failed")
	}
}
