package controller

import (
	"context"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// ResolvedPreview holds the expanded workloads, Postgres, Redis, and Hooks produced by merging
// a PreviewEnvironment with any matching platform-owned ServiceProfiles in baseNamespace.
type ResolvedPreview struct {
	Services          []previewv1alpha1.ServiceOverride
	Postgres          *previewv1alpha1.PostgresSpec
	Redis             *previewv1alpha1.RedisSpec
	EphemeralServices []previewv1alpha1.EphemeralServiceSpec
	ExternalSecrets   *previewv1alpha1.ExternalSecretsSpec
	Hooks             *previewv1alpha1.HooksSpec
	MatchedProfiles   map[string]*previewv1alpha1.ServiceProfile
	UnmatchedServices []string
	// LockedEnvOverrides stores mandatory env overrides per expanded targetService from locked
	// ServiceProfiles so they are ALWAYS applied LAST on every container & initContainer,
	// preventing callers from bypassing them via services[].containers[].envOverrides (S7).
	LockedEnvOverrides map[string][]previewv1alpha1.EnvVarOverride
	// ProfileHookNames tracks "<phase>:<hookName>" keys for hooks originating from ServiceProfiles
	// so caller preview.Spec.EnvOverrides are never injected into platform-defined hooks (S9).
	ProfileHookNames map[string]struct{}
	// ProfileEphemeralServiceNames tracks ephemeral service names originating from ServiceProfiles
	// so their InjectEnv outputs are trusted for profile-owned hooks (S9).
	ProfileEphemeralServiceNames map[string]struct{}
	// OptionalMesh names workloads that got meshRouting only because the caller set it for their whole
	// profile. One without a Service, such as a queue worker, has no calls to route.
	OptionalMesh map[string]struct{}
	// CallerHadCustom* track caller-provided fields before profile merge so KladosPolicy rules
	// allow profile-owned definitions while blocking untrusted caller ones.
	CallerHadCustomHooks             bool
	CallerHadCustomVolumes           bool
	CallerHadCustomEphemeralServices bool
	CallerHadCustomExternalSecrets   bool
}

// resolvePreviewWithProfiles looks up ServiceProfiles in baseNamespace for each requested service,
// validates profile cloneability & image allowlists, expands logical apps into 1..N workloads,
// and merges locked/default volume, ConfigMap, env, DB, Redis, and hook definitions.
func resolvePreviewWithProfiles(
	ctx context.Context,
	c client.Client,
	preview *previewv1alpha1.PreviewEnvironment,
) (*ResolvedPreview, string, error) {
	return resolveProfiles(ctx, c, preview, false)
}

// resolvePreviewForTeardown best-effort resolves ServiceProfiles during deletion, ignoring caller
// policy/image/lock validation errors so profile-attached postTeardown hooks and DB/Redis resources
// always tear down cleanly even if the caller mutated the spec into an invalid state before deleting.
func resolvePreviewForTeardown(
	ctx context.Context,
	c client.Client,
	preview *previewv1alpha1.PreviewEnvironment,
) *ResolvedPreview {
	resolved, _, _ := resolveProfiles(ctx, c, preview, true)
	return resolved
}

func resolveProfiles(
	ctx context.Context,
	c client.Client,
	preview *previewv1alpha1.PreviewEnvironment,
	forTeardown bool,
) (*ResolvedPreview, string, error) {
	rawServices := preview.EffectiveServices()
	resolved := &ResolvedPreview{
		MatchedProfiles:              make(map[string]*previewv1alpha1.ServiceProfile),
		LockedEnvOverrides:           make(map[string][]previewv1alpha1.EnvVarOverride),
		OptionalMesh:                 make(map[string]struct{}),
		ProfileHookNames:             make(map[string]struct{}),
		ProfileEphemeralServiceNames: make(map[string]struct{}),
	}

	if preview.Spec.Hooks != nil && (len(preview.Spec.Hooks.PreProvision) > 0 || len(preview.Spec.Hooks.PostReady) > 0 || len(preview.Spec.Hooks.PostTeardown) > 0) {
		resolved.CallerHadCustomHooks = true
	}
	if len(preview.Spec.VolumeOverrides) > 0 {
		resolved.CallerHadCustomVolumes = true
	}
	if len(preview.Spec.EphemeralServices) > 0 {
		resolved.CallerHadCustomEphemeralServices = true
		resolved.EphemeralServices = make([]previewv1alpha1.EphemeralServiceSpec, len(preview.Spec.EphemeralServices))
		for i := range preview.Spec.EphemeralServices {
			preview.Spec.EphemeralServices[i].DeepCopyInto(&resolved.EphemeralServices[i])
		}
	}
	if preview.Spec.ExternalSecrets != nil && preview.Spec.ExternalSecrets.IsEnabled() {
		resolved.CallerHadCustomExternalSecrets = true
	}
	if preview.Spec.ExternalSecrets != nil {
		resolved.ExternalSecrets = preview.Spec.ExternalSecrets.DeepCopy()
	}

	if preview.Spec.Postgres != nil {
		resolved.Postgres = preview.Spec.Postgres.DeepCopy()
	}
	if preview.Spec.Redis != nil {
		resolved.Redis = preview.Spec.Redis.DeepCopy()
	}
	if preview.Spec.Hooks != nil {
		resolved.Hooks = preview.Spec.Hooks.DeepCopy()
	}

	ns := preview.Spec.BaseNamespace
	workloadPriority := make(map[string]int)
	seenLocked := make(map[string]struct{})
	rawServices, workloadEntries, reason, err := groupServicesByProfile(ctx, c, ns, rawServices)
	if err != nil && !forTeardown {
		return nil, reason, err
	}
	for _, entry := range workloadEntries {
		if len(entry.VolumeOverrides) > 0 {
			resolved.CallerHadCustomVolumes = true
		}
	}
	for _, callerSvc := range rawServices {
		if len(callerSvc.VolumeOverrides) > 0 {
			resolved.CallerHadCustomVolumes = true
		}

		profileName := callerSvc.ProfileRef
		if profileName == "" {
			profileName = callerSvc.TargetService
		}

		profile := &previewv1alpha1.ServiceProfile{}
		err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: profileName}, profile)
		forNewWorkload := false
		if apierrors.IsNotFound(err) {
			defaultProfile, polErr := newWorkloadProfileFor(ctx, c, preview, callerSvc)
			if polErr != nil && !forTeardown {
				return nil, "PolicyError", polErr
			}
			if defaultProfile != "" {
				forNewWorkload = true
				profileName = defaultProfile
				err = c.Get(ctx, types.NamespacedName{Namespace: ns, Name: profileName}, profile)
				if apierrors.IsNotFound(err) && !forTeardown {
					return nil, "ProfileNotFound", fmt.Errorf("newWorkloadProfile: ServiceProfile %s/%s not found", ns, profileName)
				}
			}
		}
		if err != nil {
			// Fail CLOSED on RBAC (IsForbidden); only tolerate NotFound or unregistered CRD.
			if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) || runtime.IsNotRegisteredError(err) {
				if !forTeardown && callerSvc.ProfileRef != "" && apierrors.IsNotFound(err) {
					return nil, "ProfileNotFound", fmt.Errorf("ServiceProfile %s/%s not found", ns, callerSvc.ProfileRef)
				}
				resolved.UnmatchedServices = append(resolved.UnmatchedServices, callerSvc.TargetService)
				resolved.Services = append(resolved.Services, callerSvc)
				continue
			}
			if forTeardown {
				resolved.Services = append(resolved.Services, callerSvc)
				continue
			}
			return nil, "ProfileError", fmt.Errorf("get ServiceProfile %s/%s: %w", ns, profileName, err)
		}

		resolved.MatchedProfiles[callerSvc.TargetService] = profile

		// Enforce profile cloneability (X2) and per-profile image allowlist (S1) during normal reconcile.
		if !forTeardown {
			if !profile.Spec.IsCloneable() {
				return nil, "ServiceNotCloneable", fmt.Errorf("ServiceProfile %s/%s marks service %q as not cloneable", ns, profile.Name, callerSvc.TargetService)
			}

			// Enforce per-profile image registry allowlist (S1).
			// Empty callerSvc.Image inherits the baseline workload's existing image.
			if len(profile.Spec.AllowedImageRegistries) > 0 {
				pol := &PolicyConfig{AllowedImageRegistries: profile.Spec.AllowedImageRegistries}
				for _, pw := range profile.Spec.Workloads {
					if entry, ok := workloadEntries[pw.TargetService]; ok {
						if reason, err := checkServiceImages(entry, pol, ns, profile); err != nil {
							return nil, reason, err
						}
					}
				}
				if reason, err := checkServiceImages(callerSvc, pol, ns, profile); err != nil {
					return nil, reason, err
				}
			}
		}

		// Expand into profile workloads (1-to-1 or 1-to-many Nx app -> Deployments mapping - M5).
		workloads := profile.Spec.Workloads
		if len(workloads) == 0 {
			workloads = []previewv1alpha1.ServiceProfileWorkload{{TargetService: callerSvc.TargetService}}
		}
		if forNewWorkload {
			workloads = []previewv1alpha1.ServiceProfileWorkload{newWorkloadEntry(profile, callerSvc.TargetService)}
		}
		locked := profile.Spec.IsLockOverrides()
		expandedTargetNames := make([]string, 0, len(workloads))
		namesWorkload := slices.ContainsFunc(workloads, func(pw previewv1alpha1.ServiceProfileWorkload) bool {
			return pw.TargetService == callerSvc.TargetService
		})
		for _, pw := range workloads {
			entry := workloadEntries[pw.TargetService]
			named := pw.TargetService == callerSvc.TargetService || entry.TargetService != ""
			// Dev mode for one workload keeps its siblings running in-cluster without leaking
			// caller-specific overrides (dev, httpRouteRef, containerName, etc.) onto them.
			isAutoSibling := callerSvc.Dev.IsEnabled() && namesWorkload && !named
			effectiveCaller := callerSvc
			if isAutoSibling {
				effectiveCaller = previewv1alpha1.ServiceOverride{
					TargetService: pw.TargetService,
					ProfileRef:    callerSvc.ProfileRef,
				}
			}
			effectiveCaller = withWorkloadEntry(effectiveCaller, entry)
			merged := mergeServiceWithProfileWorkload(effectiveCaller, pw, locked)
			explicitMesh := pw.MeshRouting || entry.MeshRouting || (pw.TargetService == callerSvc.TargetService && callerSvc.MeshRouting)
			if merged.MeshRouting && !explicitMesh {
				resolved.OptionalMesh[merged.TargetService] = struct{}{}
			} else if explicitMesh {
				delete(resolved.OptionalMesh, merged.TargetService)
			}
			prio := profileWorkloadPriority(named, isAutoSibling)
			resolved.Services = addProfileWorkload(resolved.Services, workloadPriority, merged, prio)
			expandedTargetNames = append(expandedTargetNames, merged.TargetService)
			if locked && len(pw.EnvOverrides) > 0 {
				lockKey := profile.Name + "/" + merged.TargetService
				if _, seen := seenLocked[lockKey]; !seen {
					seenLocked[lockKey] = struct{}{}
					resolved.LockedEnvOverrides[merged.TargetService] = append(
						resolved.LockedEnvOverrides[merged.TargetService],
						pw.EnvOverrides...,
					)
				}
			}
		}

		// Merge profile Postgres databases (auto-scoping to the expanded workloads if DB.Services is empty).
		if profile.Spec.Postgres != nil && profile.Spec.Postgres.IsEnabled() {
			if !forTeardown && locked && preview.Spec.Postgres != nil && preview.Spec.Postgres.Enabled != nil && !*preview.Spec.Postgres.Enabled {
				return nil, "ProfileOverrideLocked", fmt.Errorf("ServiceProfile %s/%s locks Postgres isolation; caller cannot set spec.postgres.enabled=false", ns, profile.Name)
			}
			resolved.Postgres = mergePostgresSpecs(resolved.Postgres, profile.Spec.Postgres, expandedTargetNames, locked)
		}

		// Merge profile Redis settings (e.g. extra envVarNames like JOBS_REDIS_URL).
		if profile.Spec.Redis != nil {
			if !forTeardown && locked && profile.Spec.Redis.IsEnabled() && preview.Spec.Redis != nil && preview.Spec.Redis.Enabled != nil && !*preview.Spec.Redis.Enabled {
				return nil, "ProfileOverrideLocked", fmt.Errorf("ServiceProfile %s/%s locks Redis isolation; caller cannot set spec.redis.enabled=false", ns, profile.Name)
			}
			resolved.Redis = mergeRedisSpecs(resolved.Redis, profile.Spec.Redis, locked)
		}

		// Merge profile EphemeralServices (e.g. OpenBao, Vault, MinIO, Kafka).
		if len(profile.Spec.EphemeralServices) > 0 {
			for _, es := range profile.Spec.EphemeralServices {
				resolved.ProfileEphemeralServiceNames[es.Name] = struct{}{}
			}
			resolved.EphemeralServices = mergeEphemeralServices(resolved.EphemeralServices, profile.Spec.EphemeralServices, locked)
		}

		// Merge profile ExternalSecrets (ESO SecretStore & ExternalSecret branching).
		if profile.Spec.ExternalSecrets != nil && profile.Spec.ExternalSecrets.IsEnabled() {
			if !forTeardown && locked && preview.Spec.ExternalSecrets != nil && preview.Spec.ExternalSecrets.Enabled != nil && !*preview.Spec.ExternalSecrets.Enabled {
				return nil, "ProfileOverrideLocked", fmt.Errorf("ServiceProfile %s/%s locks ExternalSecrets isolation; caller cannot set spec.externalSecrets.enabled=false", ns, profile.Name)
			}
			resolved.ExternalSecrets = mergeExternalSecretsSpecs(resolved.ExternalSecrets, profile.Spec.ExternalSecrets, locked)
		}

		// Merge profile lifecycle hooks (e.g. external resource teardown) and record their names
		// so caller preview.Spec.EnvOverrides cannot tamper with platform hook environments (S9).
		if profile.Spec.Hooks != nil {
			for _, h := range profile.Spec.Hooks.PreProvision {
				resolved.ProfileHookNames["pre:"+h.Name] = struct{}{}
			}
			for _, h := range profile.Spec.Hooks.PostReady {
				resolved.ProfileHookNames["ready:"+h.Name] = struct{}{}
			}
			for _, h := range profile.Spec.Hooks.PostTeardown {
				resolved.ProfileHookNames["post:"+h.Name] = struct{}{}
			}
			resolved.Hooks = mergeHooksSpecs(resolved.Hooks, profile.Spec.Hooks, locked)
		}
	}

	return resolved, "", nil
}

func profileWorkloadPriority(named, isAutoSibling bool) int {
	if named {
		return 2
	}
	if !isAutoSibling {
		return 1
	}
	return 0
}

// addProfileWorkload adds an expanded profile workload, keeping one entry per workload when several
// services use the same profile. Explicitly named workloads take precedence over profile-level
// expansions, which in turn take precedence over auto-expanded siblings; the winner inherits
// missing overrides (image, env, containers, manifest, resources) from the other entry so e.g.
// klados dev attaching to a CI preview preserves the CI overrides regardless of service order.
func addProfileWorkload(
	services []previewv1alpha1.ServiceOverride,
	priorities map[string]int,
	svc previewv1alpha1.ServiceOverride,
	prio int,
) []previewv1alpha1.ServiceOverride {
	i := slices.IndexFunc(services, func(s previewv1alpha1.ServiceOverride) bool {
		return s.TargetService == svc.TargetService
	})
	if i < 0 {
		priorities[svc.TargetService] = prio
		return append(services, svc)
	}
	existingPrio := priorities[svc.TargetService]
	winner, other := services[i], svc
	if prio > existingPrio || (prio == existingPrio && svc.Dev.IsEnabled() && !services[i].Dev.IsEnabled()) {
		winner, other = svc, services[i]
		priorities[svc.TargetService] = prio
	}
	if winner.Image == "" {
		winner.Image = other.Image
	}
	if len(winner.Containers) == 0 && len(other.Containers) > 0 {
		winner.Containers = other.Containers
	}
	if winner.Manifest == nil && other.Manifest != nil {
		winner.Manifest = other.Manifest.DeepCopy()
	}
	if winner.Resources == nil && other.Resources != nil {
		winner.Resources = other.Resources.DeepCopy()
	}
	if len(other.EnvOverrides) > 0 {
		have := make(map[string]struct{}, len(winner.EnvOverrides))
		for _, e := range winner.EnvOverrides {
			have[e.Name] = struct{}{}
		}
		var inherited []previewv1alpha1.EnvVarOverride
		for _, e := range other.EnvOverrides {
			if _, ok := have[e.Name]; !ok {
				inherited = append(inherited, e)
			}
		}
		if len(inherited) > 0 {
			winner.EnvOverrides = append(inherited, winner.EnvOverrides...)
		}
	}
	services[i] = winner
	return services
}

// groupServicesByProfile lets callers name a workload of a multi-workload or renamed ServiceProfile
// directly, as manifest diffs do: they know Deployment names ("api-server"), not profile names ("api").
// It returns the services to resolve by profile name, adding the profile of each such workload when the
// caller did not request it, plus the caller's entry per workload.
func groupServicesByProfile(
	ctx context.Context,
	c client.Client,
	ns string,
	services []previewv1alpha1.ServiceOverride,
) ([]previewv1alpha1.ServiceOverride, map[string]previewv1alpha1.ServiceOverride, string, error) {
	profiles := &previewv1alpha1.ServiceProfileList{}
	if err := c.List(ctx, profiles, client.InNamespace(ns)); err != nil {
		if meta.IsNoMatchError(err) || runtime.IsNotRegisteredError(err) || apierrors.IsNotFound(err) {
			return services, nil, "", nil
		}
		return services, nil, "ProfileError", fmt.Errorf("list ServiceProfiles in %s: %w", ns, err)
	}
	names := make(map[string]struct{}, len(profiles.Items))
	owners := map[string][]string{}
	for i := range profiles.Items {
		p := &profiles.Items[i]
		names[p.Name] = struct{}{}
		for _, w := range p.Spec.Workloads {
			owners[w.TargetService] = append(owners[w.TargetService], p.Name)
		}
	}

	requested := map[string]struct{}{}
	for _, svc := range services {
		name := svc.ProfileRef
		if name == "" {
			name = svc.TargetService
		}
		requested[name] = struct{}{}
	}

	var grouped []previewv1alpha1.ServiceOverride
	entries := map[string]previewv1alpha1.ServiceOverride{}
	for _, svc := range services {
		_, isProfile := names[svc.TargetService]
		owner := owners[svc.TargetService]
		isNew := svc.Manifest != nil && svc.Manifest.CreateIfMissing
		if svc.ProfileRef != "" || isProfile || isNew || len(owner) == 0 {
			grouped = append(grouped, svc)
			continue
		}
		if len(owner) > 1 {
			slices.Sort(owner)
			return services, nil, "AmbiguousProfile", fmt.Errorf("workload %q belongs to several ServiceProfiles %v; set profileRef", svc.TargetService, owner)
		}
		entries[svc.TargetService] = svc
		if _, ok := requested[owner[0]]; !ok {
			requested[owner[0]] = struct{}{}
			grouped = append(grouped, previewv1alpha1.ServiceOverride{TargetService: owner[0]})
		}
	}
	return grouped, entries, "", nil
}

// withWorkloadEntry layers the caller's entry for one workload over its entry for the whole profile.
func withWorkloadEntry(svc previewv1alpha1.ServiceOverride, entry previewv1alpha1.ServiceOverride) previewv1alpha1.ServiceOverride {
	if entry.TargetService == "" {
		return svc
	}
	out := *entry.DeepCopy()
	if out.WorkloadKind == "" {
		out.WorkloadKind = svc.WorkloadKind
	}
	if out.ServiceName == "" {
		out.ServiceName = svc.ServiceName
	}
	if out.Image == "" {
		out.Image = svc.Image
	}
	if out.ContainerName == "" {
		out.ContainerName = svc.ContainerName
	}
	if out.HTTPRouteRef == "" {
		out.HTTPRouteRef = svc.HTTPRouteRef
	}
	if out.SubdomainPrefix == "" {
		out.SubdomainPrefix = svc.SubdomainPrefix
	}
	if out.UpdateInitContainers == nil {
		out.UpdateInitContainers = svc.UpdateInitContainers
	}
	if out.Resources == nil {
		out.Resources = svc.Resources
	}
	if out.Dev == nil {
		out.Dev = svc.Dev
	}
	if out.Manifest == nil {
		out.Manifest = svc.Manifest
	}
	out.MeshRouting = out.MeshRouting || svc.MeshRouting
	if len(out.MeshPorts) == 0 {
		out.MeshPorts = slices.Clone(svc.MeshPorts)
	}
	out.HostEnvVars = mergeUniqueStrings(svc.HostEnvVars, out.HostEnvVars)
	out.EnvOverrides = append(append([]previewv1alpha1.EnvVarOverride(nil), svc.EnvOverrides...), out.EnvOverrides...)
	out.VolumeOverrides = mergeVolumeOverrides(svc.VolumeOverrides, out.VolumeOverrides)
	out.ConfigMapOverrides = mergeConfigMapOverrides(svc.ConfigMapOverrides, out.ConfigMapOverrides)
	out.SecretOverrides = mergeSecretOverrides(svc.SecretOverrides, out.SecretOverrides)
	out.Containers = mergeContainerOverrides(svc.Containers, out.Containers)
	return out
}

// checkServiceImages enforces a profile's image registry allowlist on every image a caller entry names (S1).
// An empty image inherits the baseline workload's existing one.
func checkServiceImages(
	callerSvc previewv1alpha1.ServiceOverride,
	pol *PolicyConfig,
	ns string,
	profile *previewv1alpha1.ServiceProfile,
) (string, error) {
	if callerSvc.Image != "" && !pol.isImageAllowed(callerSvc.Image) {
		return "ImageNotAllowed", fmt.Errorf("image %q violates ServiceProfile %s/%s allowedImageRegistries %v",
			callerSvc.Image, ns, profile.Name, profile.Spec.AllowedImageRegistries)
	}
	for _, co := range callerSvc.Containers {
		if co.Image != "" && !pol.isImageAllowed(co.Image) {
			return "ImageNotAllowed", fmt.Errorf("container %q image %q violates ServiceProfile %s/%s allowedImageRegistries %v",
				co.Name, co.Image, ns, profile.Name, profile.Spec.AllowedImageRegistries)
		}
	}
	if callerSvc.Manifest != nil {
		manifestImgs, imgErr := extractManifestImages(callerSvc.Manifest)
		if imgErr != nil {
			return "InvalidManifestPatch", fmt.Errorf("service %q manifest images: %w", callerSvc.TargetService, imgErr)
		}
		for _, img := range manifestImgs {
			if !pol.isImageAllowed(img) {
				return "ImageNotAllowed", fmt.Errorf("manifest image %q violates ServiceProfile %s/%s allowedImageRegistries %v",
					img, ns, profile.Name, profile.Spec.AllowedImageRegistries)
			}
		}
	}
	if callerSvc.Dev.IsEnabled() && callerSvc.Dev.Sync != nil && callerSvc.Dev.Sync.Image != "" {
		if !pol.isImageAllowed(callerSvc.Dev.Sync.Image) {
			return "ImageNotAllowed", fmt.Errorf("dev.sync.image %q violates ServiceProfile %s/%s allowedImageRegistries %v",
				callerSvc.Dev.Sync.Image, ns, profile.Name, profile.Spec.AllowedImageRegistries)
		}
	}
	return "", nil
}

func mergeServiceWithProfileWorkload(
	caller previewv1alpha1.ServiceOverride,
	pw previewv1alpha1.ServiceProfileWorkload,
	locked bool,
) previewv1alpha1.ServiceOverride {
	out := *caller.DeepCopy()
	out.TargetService = pw.TargetService

	if pw.WorkloadKind != "" && (locked || out.WorkloadKind == "") {
		out.WorkloadKind = pw.WorkloadKind
	}
	if pw.ServiceName != "" && (locked || out.ServiceName == "") {
		out.ServiceName = pw.ServiceName
	}
	if pw.ContainerName != "" && (locked || out.ContainerName == "") {
		out.ContainerName = pw.ContainerName
	}
	if pw.HTTPRouteRef != "" && (locked || out.HTTPRouteRef == "") {
		out.HTTPRouteRef = pw.HTTPRouteRef
	}
	if pw.MeshRouting {
		out.MeshRouting = true
	}
	if len(pw.MeshPorts) > 0 && (locked || len(out.MeshPorts) == 0) {
		out.MeshPorts = slices.Clone(pw.MeshPorts)
	}
	if pw.SubdomainPrefix != "" && (locked || out.SubdomainPrefix == "") {
		out.SubdomainPrefix = pw.SubdomainPrefix
	}
	if pw.UpdateInitContainers != nil && (locked || out.UpdateInitContainers == nil) {
		v := *pw.UpdateInitContainers
		out.UpdateInitContainers = &v
	}
	if pw.Resources != nil && (locked || out.Resources == nil) {
		out.Resources = pw.Resources.DeepCopy()
	}
	if pw.Dev != nil && out.Dev.IsEnabled() {
		out.Dev = mergeServiceDevSpec(out.Dev, pw.Dev, locked)
	}

	out.HostEnvVars = mergeUniqueStrings(caller.HostEnvVars, pw.HostEnvVars)

	// Merge EnvOverrides, VolumeOverrides, ConfigMapOverrides, and Containers.
	// When locked=true, profile entries come LAST so they override/enforce over caller entries.
	if locked {
		out.EnvOverrides = append(append([]previewv1alpha1.EnvVarOverride(nil), caller.EnvOverrides...), pw.EnvOverrides...)
		out.VolumeOverrides = mergeVolumeOverrides(caller.VolumeOverrides, pw.VolumeOverrides)
		out.ConfigMapOverrides = mergeConfigMapOverrides(caller.ConfigMapOverrides, pw.ConfigMapOverrides)
		out.SecretOverrides = mergeSecretOverrides(caller.SecretOverrides, pw.SecretOverrides)
		out.Containers = mergeContainerOverrides(caller.Containers, pw.Containers)
	} else {
		out.EnvOverrides = append(append([]previewv1alpha1.EnvVarOverride(nil), pw.EnvOverrides...), caller.EnvOverrides...)
		out.VolumeOverrides = mergeVolumeOverrides(pw.VolumeOverrides, caller.VolumeOverrides)
		out.ConfigMapOverrides = mergeConfigMapOverrides(pw.ConfigMapOverrides, caller.ConfigMapOverrides)
		out.SecretOverrides = mergeSecretOverrides(pw.SecretOverrides, caller.SecretOverrides)
		out.Containers = mergeContainerOverrides(pw.Containers, caller.Containers)
	}
	return out
}

func mergeServiceDevSpec(caller, prof *previewv1alpha1.ServiceDevSpec, locked bool) *previewv1alpha1.ServiceDevSpec {
	if caller == nil {
		return nil
	}
	out := caller.DeepCopy()
	if prof == nil {
		return out
	}
	if prof.Mode != "" && (locked || out.Mode == "") {
		out.Mode = prof.Mode
	}
	if len(prof.Ports) > 0 && (locked || len(out.Ports) == 0) {
		out.Ports = append([]int32(nil), prof.Ports...)
	}
	if len(prof.Forwards) > 0 {
		out.Forwards = append(append([]previewv1alpha1.DevForwardSpec(nil), prof.Forwards...), out.Forwards...)
	}
	if prof.Sync != nil {
		if out.Sync == nil {
			out.Sync = prof.Sync.DeepCopy()
		} else {
			if prof.Sync.Image != "" && (locked || out.Sync.Image == "") {
				out.Sync.Image = prof.Sync.Image
			}
			if prof.Sync.WorkDir != "" && (locked || out.Sync.WorkDir == "") {
				out.Sync.WorkDir = prof.Sync.WorkDir
			}
			if len(prof.Sync.Command) > 0 && (locked || len(out.Sync.Command) == 0) {
				out.Sync.Command = append([]string(nil), prof.Sync.Command...)
			}
			if len(prof.Sync.Args) > 0 && (locked || len(out.Sync.Args) == 0) {
				out.Sync.Args = append([]string(nil), prof.Sync.Args...)
			}
			if prof.Sync.CachePVCSize != "" && (locked || out.Sync.CachePVCSize == "") {
				out.Sync.CachePVCSize = prof.Sync.CachePVCSize
			}
			if prof.Sync.StorageClassName != nil && (locked || out.Sync.StorageClassName == nil) {
				s := *prof.Sync.StorageClassName
				out.Sync.StorageClassName = &s
			}
			if len(prof.Sync.DebugPorts) > 0 && len(out.Sync.DebugPorts) == 0 {
				out.Sync.DebugPorts = append([]int32(nil), prof.Sync.DebugPorts...)
			}
		}
	}
	return out
}

func mergeContainerOverrides(base, override []previewv1alpha1.ContainerOverride) []previewv1alpha1.ContainerOverride {
	if len(base) == 0 {
		return override
	}
	if len(override) == 0 {
		return base
	}
	byName := make(map[string]previewv1alpha1.ContainerOverride, len(base)+len(override))
	var order []string
	add := func(co previewv1alpha1.ContainerOverride) {
		if existing, ok := byName[co.Name]; ok {
			if co.Image != "" {
				existing.Image = co.Image
			}
			existing.EnvOverrides = append(existing.EnvOverrides, co.EnvOverrides...)
			if co.Resources != nil {
				existing.Resources = co.Resources.DeepCopy()
			}
			byName[co.Name] = existing
			return
		}
		order = append(order, co.Name)
		byName[co.Name] = *co.DeepCopy()
	}
	for _, c := range base {
		add(c)
	}
	for _, c := range override {
		add(c)
	}
	out := make([]previewv1alpha1.ContainerOverride, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out
}

func mergePostgresSpecs(existing, profilePG *previewv1alpha1.PostgresSpec, targetSvcs []string, locked bool) *previewv1alpha1.PostgresSpec {
	if profilePG == nil {
		return existing
	}
	// Respect explicit enabled: false on caller when not locked (locked case is already rejected above).
	if !locked && existing != nil && existing.Enabled != nil && !*existing.Enabled {
		return existing
	}
	if existing == nil {
		cp := profilePG.DeepCopy()
		enabled := true
		cp.Enabled = &enabled
		return cp
	}

	out := existing.DeepCopy()
	if locked {
		enabled := true
		out.Enabled = &enabled
		if profilePG.Image != "" {
			out.Image = profilePG.Image
		}
		if profilePG.Resources != nil {
			out.Resources = profilePG.Resources.DeepCopy()
		}
	}

	if profilePG.Storage != nil && (locked || out.Storage == nil) {
		out.Storage = profilePG.Storage.DeepCopy()
	}
	if profilePG.TLS != nil && (locked || out.TLS == nil) {
		out.TLS = profilePG.TLS.DeepCopy()
	}

	// Normalize existing databases list before merging profile databases.
	existingDBs := out.EffectiveDatabases()
	idxByKey := make(map[string]int, len(existingDBs))
	for i, d := range existingDBs {
		idxByKey[pgDBMergeKey(d)] = i
	}

	profDBs := profilePG.EffectiveDatabases()
	for _, pd := range profDBs {
		if len(pd.Services) == 0 {
			pd.Services = append([]string(nil), targetSvcs...)
		}
		key := pgDBMergeKey(pd)
		if idx, exists := idxByKey[key]; exists {
			if locked {
				// Locked profile database isolation MUST win over caller entry (prevents downgrading to mode=shared).
				existingDBs[idx] = pd
			}
			continue
		}
		idxByKey[key] = len(existingDBs)
		existingDBs = append(existingDBs, pd)
	}
	out.Databases = existingDBs
	return out
}

func pgDBMergeKey(d previewv1alpha1.PostgresDatabaseSpec) string {
	name := d.Name
	if name == "" {
		name = d.TemplateDatabase
	}
	return name + "@" + d.ClusterRef
}

func mergeRedisSpecs(existing, profileRedis *previewv1alpha1.RedisSpec, locked bool) *previewv1alpha1.RedisSpec {
	if profileRedis == nil {
		return existing
	}
	if !locked && existing != nil && existing.Enabled != nil && !*existing.Enabled {
		return existing
	}
	if existing == nil {
		if !profileRedis.IsEnabled() {
			return nil
		}
		return profileRedis.DeepCopy()
	}

	// When locked=true, profile isolation controls (Mode, Auth, NetworkPolicy, Image, ServiceRef,
	// TLS, Resources, MaxMemory, ExtraArgs) win over caller overrides while preserving safe extra env names.
	var base, extra *previewv1alpha1.RedisSpec
	if locked && profileRedis.IsEnabled() {
		base = profileRedis.DeepCopy()
		extra = existing
	} else {
		base = existing.DeepCopy()
		extra = profileRedis
	}

	seen := map[string]struct{}{}
	if base.EnvVarName != "" {
		seen[base.EnvVarName] = struct{}{}
	}
	for _, n := range base.EnvVarNames {
		seen[n] = struct{}{}
	}
	addEnv := func(name string) {
		if name == "" || isUnsafeInjectedEnvName(name) {
			return
		}
		if _, ok := seen[name]; !ok {
			base.EnvVarNames = append(base.EnvVarNames, name)
			seen[name] = struct{}{}
		}
	}
	addEnv(extra.EnvVarName)
	for _, n := range extra.EnvVarNames {
		addEnv(n)
	}
	return base
}

func mergeHooksSpecs(callerHooks, profileHooks *previewv1alpha1.HooksSpec, locked bool) *previewv1alpha1.HooksSpec {
	if profileHooks == nil {
		return callerHooks
	}
	out := &previewv1alpha1.HooksSpec{}
	if callerHooks != nil {
		out = callerHooks.DeepCopy()
	}

	appendUnique := func(dst []previewv1alpha1.HookJobSpec, src []previewv1alpha1.HookJobSpec) []previewv1alpha1.HookJobSpec {
		seen := make(map[string]struct{}, len(dst))
		for _, h := range dst {
			seen[h.Name] = struct{}{}
		}
		for _, h := range src {
			if _, ok := seen[h.Name]; !ok {
				dst = append(dst, *h.DeepCopy())
				seen[h.Name] = struct{}{}
			}
		}
		return dst
	}

	// Profile preProvision and postReady always run first (and cannot be shadowed by a same-named caller hook).
	out.PostReady = appendUnique(append([]previewv1alpha1.HookJobSpec(nil), profileHooks.PostReady...), out.PostReady)
	out.PreProvision = appendUnique(append([]previewv1alpha1.HookJobSpec(nil), profileHooks.PreProvision...), out.PreProvision)

	if locked {
		// When locked, profile postTeardown hooks MUST NEVER be shadowed by a caller hook of the same name.
		// Keep non-colliding caller teardown hooks first, followed by all profile teardown hooks.
		profNames := make(map[string]struct{}, len(profileHooks.PostTeardown))
		for _, h := range profileHooks.PostTeardown {
			profNames[h.Name] = struct{}{}
		}
		filteredCaller := make([]previewv1alpha1.HookJobSpec, 0, len(out.PostTeardown))
		for _, h := range out.PostTeardown {
			if _, collides := profNames[h.Name]; !collides {
				filteredCaller = append(filteredCaller, h)
			}
		}
		out.PostTeardown = appendUnique(filteredCaller, profileHooks.PostTeardown)
	} else {
		out.PostTeardown = appendUnique(out.PostTeardown, profileHooks.PostTeardown)
	}
	return out
}

func mergeEphemeralServices(existing, profileSvcs []previewv1alpha1.EphemeralServiceSpec, locked bool) []previewv1alpha1.EphemeralServiceSpec {
	if len(profileSvcs) == 0 {
		return existing
	}
	byName := make(map[string]previewv1alpha1.EphemeralServiceSpec, len(existing)+len(profileSvcs))
	order := make([]string, 0, len(existing)+len(profileSvcs))
	add := func(s previewv1alpha1.EphemeralServiceSpec, overwrite bool) {
		if _, exists := byName[s.Name]; exists {
			if overwrite {
				byName[s.Name] = *s.DeepCopy()
			}
			return
		}
		order = append(order, s.Name)
		byName[s.Name] = *s.DeepCopy()
	}
	for _, s := range existing {
		add(s, true)
	}
	for _, s := range profileSvcs {
		add(s, locked)
	}
	out := make([]previewv1alpha1.EphemeralServiceSpec, 0, len(order))
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out
}

func mergeExternalSecretsSpecs(existing, profileES *previewv1alpha1.ExternalSecretsSpec, locked bool) *previewv1alpha1.ExternalSecretsSpec {
	if profileES == nil {
		return existing
	}
	if !locked && existing != nil && existing.Enabled != nil && !*existing.Enabled {
		return existing
	}
	if existing == nil {
		return profileES.DeepCopy()
	}

	var base, extra *previewv1alpha1.ExternalSecretsSpec
	if locked {
		base = profileES.DeepCopy()
		extra = existing
	} else {
		base = existing.DeepCopy()
		extra = profileES
	}
	if base.Store == nil && extra.Store != nil {
		base.Store = extra.Store.DeepCopy()
	}
	if base.APIVersion == "" {
		base.APIVersion = extra.APIVersion
	}
	if base.StoreName == "" {
		base.StoreName = extra.StoreName
	}
	if base.WaitTimeout == "" {
		base.WaitTimeout = extra.WaitTimeout
	}
	if extra.AutoDiscover {
		base.AutoDiscover = true
	}
	seenRefs := make(map[string]struct{}, len(base.Refs))
	for _, r := range base.Refs {
		seenRefs[r] = struct{}{}
	}
	for _, r := range extra.Refs {
		if _, ok := seenRefs[r]; !ok {
			base.Refs = append(base.Refs, r)
			seenRefs[r] = struct{}{}
		}
	}
	return base
}
