package v1alpha1

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RoutingMode defines how preview traffic is routed to the ephemeral workload.
type RoutingMode string

const (
	RoutingModeHeader    RoutingMode = "header"
	RoutingModeSubdomain RoutingMode = "subdomain"
	RoutingModeBoth      RoutingMode = "both"
	// RoutingModeProxy routes preview subdomains through klados-proxy (share-ingress pattern),
	// injecting the preview header/baggage and forwarding through the real staging Gateway so
	// all external SecurityPolicy/WAF/JWT filters apply without cloning subdomain HTTPRoutes.
	RoutingModeProxy RoutingMode = "proxy"
)

// WorkloadKind selects the Kubernetes workload controller type to clone.
type WorkloadKind string

const (
	WorkloadKindDeployment  WorkloadKind = "Deployment"
	WorkloadKindStatefulSet WorkloadKind = "StatefulSet"
)

// PreviewPhase represents the lifecycle phase of a PreviewEnvironment.
type PreviewPhase string

const (
	PhasePending      PreviewPhase = "Pending"
	PhaseProvisioning PreviewPhase = "Provisioning"
	PhaseReady        PreviewPhase = "Ready"
	PhaseSleeping     PreviewPhase = "Sleeping"
	PhaseFailed       PreviewPhase = "Failed"
	PhaseTerminating  PreviewPhase = "Terminating"
)

// VolumeOverrideMode defines how a baseline volume is isolated or replaced.
type VolumeOverrideMode string

const (
	VolumeOverrideEmptyDir     VolumeOverrideMode = "emptyDir"
	VolumeOverrideEphemeralPVC VolumeOverrideMode = "ephemeralPVC"
	VolumeOverrideSubPath      VolumeOverrideMode = "subPath"
	VolumeOverrideConfigMap    VolumeOverrideMode = "configMap"
	VolumeOverrideSecret       VolumeOverrideMode = "secret"
	VolumeOverrideReplace      VolumeOverrideMode = "replace"
)

// RoutingSpec configures Gateway API HTTPRoute generation for the preview.
type RoutingSpec struct {
	// Mode controls whether routing uses HTTP headers, subdomains, or both.
	// Defaults to "both".
	// +optional
	Mode RoutingMode `json:"mode,omitempty"`

	// HeaderName is the HTTP header matched for header-based routing.
	// Defaults to "x-preview-id".
	// +optional
	HeaderName string `json:"headerName,omitempty"`

	// HeaderValue is the header value matched for header-based routing.
	// Defaults to metadata.name (unless RandomHeaderValue is true).
	// +optional
	HeaderValue string `json:"headerValue,omitempty"`

	// UseBaggage matches and propagates the preview routing token via the standard W3C "baggage" header
	// (e.g. "baggage: klados-preview=<token>") using Gateway API RegularExpression header matching,
	// enabling automatic propagation with OpenTelemetry SDKs.
	// +optional
	UseBaggage bool `json:"useBaggage,omitempty"`

	// BaggageKey is the W3C baggage member key used when UseBaggage is true.
	// Defaults to "klados-preview".
	// +optional
	BaggageKey string `json:"baggageKey,omitempty"`

	// RandomHeaderValue generates a cryptographically random token for the routing header value
	// instead of using the guessable preview name (persisted across reconciles).
	// Defaults to true when HeaderValue is omitted (S3).
	// +optional
	RandomHeaderValue *bool `json:"randomHeaderValue,omitempty"`

	// ExtraHTTPRouteRefs lists additional baseline HTTPRoutes whose rules should also be mounted
	// on the preview subdomain hostname (routing unswapped backends to staging so e.g. /api works
	// on a web-only preview subdomain) (R8).
	// +optional
	ExtraHTTPRouteRefs []string `json:"extraHttpRouteRefs,omitempty"`

	// BaseDomain is the base domain used for subdomain routing (e.g. staging.example.com).
	// +optional
	BaseDomain string `json:"baseDomain,omitempty"`

	// ProxyBaseDomain is the wildcard base domain served by klados-proxy in "proxy" routing mode
	// (e.g. preview.staging.example.com -> https://<preview>.preview.staging.example.com).
	// Defaults to BaseDomain when omitted in proxy mode.
	// +optional
	ProxyBaseDomain string `json:"proxyBaseDomain,omitempty"`

	// Scheme overrides the URL scheme ("http" or "https") reported in status.previewUrl.
	// When omitted, Klados derives it from the parent Gateway listener (defaulting to "https").
	// +optional
	Scheme string `json:"scheme,omitempty"`

	// UnifiedSubdomain routes all swapped services under one preview hostname (<subdomainPrefix>.<baseDomain>)
	// preserving all baseline paths, filters, and unswapped backends on that origin.
	// When unset, defaults to true whenever multiple services share a baseline HTTPRoute.
	// +optional
	UnifiedSubdomain *bool `json:"unifiedSubdomain,omitempty"`

	// SubdomainPrefix sets the hostname prefix (<prefix>.<baseDomain>) in unified subdomain mode.
	// Defaults to metadata.name.
	// +optional
	SubdomainPrefix string `json:"subdomainPrefix,omitempty"`

	// HTTPRouteRef is the name of the existing Gateway API HTTPRoute in baseNamespace to clone rules from
	// for single-service previews (or as a fallback when a ServiceOverride omits httpRouteRef).
	// +optional
	HTTPRouteRef string `json:"httpRouteRef,omitempty"`

	// RewriteServiceURLs rewrites plain-value environment variables in preview pods that reference
	// swapped baseline services (e.g. http://<svc> or <svc>.<ns>.svc) to point directly at the
	// preview Service, enabling service-to-service preview routing without a GAMMA mesh.
	// +optional
	RewriteServiceURLs bool `json:"rewriteServiceUrls,omitempty"`

	// HTTPRouteOverrides overrides or supplies Gateway API HTTPRoute rules from a PR Helm/manifest diff
	// when generating preview header and subdomain HTTPRoutes (never mutates baseline HTTPRoutes).
	// +optional
	HTTPRouteOverrides []HTTPRouteOverride `json:"httpRouteOverrides,omitempty"`
}

// EnvVarOverride represents an environment variable override (plain value, valueFrom, or removal).
type EnvVarOverride struct {
	Name string `json:"name"`
	// +optional
	Value string `json:"value,omitempty"`
	// +optional
	ValueFrom *corev1.EnvVarSource `json:"valueFrom,omitempty"`
	// Remove unsets the environment variable from the container when true.
	// +optional
	Remove bool `json:"remove,omitempty"`
}

// PVCVolumeOverride configures a per-preview PersistentVolumeClaim created for a volume override.
type PVCVolumeOverride struct {
	// +optional
	StorageClassName *string `json:"storageClassName,omitempty"`
	// Size is a Kubernetes quantity string (e.g. "1Gi"). Defaults to "1Gi".
	// +optional
	Size string `json:"size,omitempty"`
	// AccessModes defaults to [ReadWriteOnce].
	// +optional
	AccessModes []corev1.PersistentVolumeAccessMode `json:"accessModes,omitempty"`
	// SharedName makes every ephemeralPVC override in the preview with the same sharedName mount one PVC,
	// for services that exchange files through a volume. Set the same size, storage class and access modes
	// on each, with ReadWriteMany when the pods can run on different nodes.
	// +optional
	SharedName string `json:"sharedName,omitempty"`
	// Data says what a new claim starts with: "empty" (the default), or "copy" for the files the baseline's
	// volume of the same name holds when the preview is created. A claim that already exists keeps its files.
	// +kubebuilder:validation:Enum=empty;copy
	// +optional
	Data VolumeData `json:"data,omitempty"`
}

// VolumeData says what a preview volume starts with.
type VolumeData string

const (
	VolumeDataEmpty VolumeData = "empty"
	VolumeDataCopy  VolumeData = "copy"
)

// VolumeOverride isolates or replaces a baseline Pod volume for a preview workload.
type VolumeOverride struct {
	// Name is the volume name in the baseline PodSpec to override.
	Name string `json:"name"`

	// Mode selects how the volume is isolated: emptyDir, ephemeralPVC, subPath, configMap, secret, or replace.
	Mode VolumeOverrideMode `json:"mode"`

	// EmptyDir configures the emptyDir volume when Mode is "emptyDir".
	// +optional
	EmptyDir *corev1.EmptyDirVolumeSource `json:"emptyDir,omitempty"`

	// PVC configures a per-preview PVC when Mode is "ephemeralPVC".
	// +optional
	PVC *PVCVolumeOverride `json:"pvc,omitempty"`

	// SubPathPrefix prefixes VolumeMount.SubPath with "<subPathPrefix>/<previewName>" (or "<previewName>") when Mode is "subPath".
	// +optional
	SubPathPrefix string `json:"subPathPrefix,omitempty"`

	// ConfigMapName replaces the volume with the specified ConfigMap when Mode is "configMap".
	// +optional
	ConfigMapName string `json:"configMapName,omitempty"`

	// SecretName replaces the volume with the specified Secret when Mode is "secret".
	// +optional
	SecretName string `json:"secretName,omitempty"`

	// VolumeSource provides a full corev1.VolumeSource replacement when Mode is "replace".
	// +optional
	VolumeSource *corev1.VolumeSource `json:"volumeSource,omitempty"`
}

// ConfigMapOverride clones a baseline ConfigMap with overridden data keys into a per-preview ConfigMap
// and rewires all volume, envFrom, and configMapKeyRef references in the preview pod.
type ConfigMapOverride struct {
	// Name is the name of the baseline ConfigMap in baseNamespace (or a new ConfigMap name from a PR manifest).
	Name string `json:"name"`

	// Data contains keys to add or override in the per-preview cloned ConfigMap.
	// +optional
	Data map[string]string `json:"data,omitempty"`

	// RemoveKeys deletes the listed keys from the cloned baseline ConfigMap.
	// +optional
	RemoveKeys []string `json:"removeKeys,omitempty"`
}

// SecretOverride clones a baseline Kubernetes Secret with overridden data keys into a per-preview Secret
// and rewires all volume, envFrom, and secretKeyRef references in the preview pod.
type SecretOverride struct {
	// Name is the name of the baseline Secret in baseNamespace.
	Name string `json:"name"`

	// Data contains keys to add or override in the per-preview cloned Secret.
	// Values support placeholders: {{.PreviewName}}, {{.BaseNamespace}}, {{.WorkloadName}},
	// {{.TargetService}}, {{.HookOutput.<KEY>}} and {{.Resource.<NAME>.<OUTPUT>}}.
	Data map[string]string `json:"data"`
}

// ContainerOverride overrides image, env vars, or resources for a specific container or initContainer.
type ContainerOverride struct {
	// Name is the container or initContainer name in the baseline PodSpec.
	Name string `json:"name"`
	// +optional
	Image string `json:"image,omitempty"`
	// +optional
	EnvOverrides []EnvVarOverride `json:"envOverrides,omitempty"`
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`
}

// HookJobSpec defines a Kubernetes Job run during preview provisioning or teardown.
type HookJobSpec struct {
	// Name uniquely identifies this hook within its phase.
	Name string `json:"name"`

	// Image is the container image to run for the hook Job.
	Image string `json:"image"`

	// +optional
	Command []string `json:"command,omitempty"`
	// +optional
	Args []string `json:"args,omitempty"`
	// +optional
	Env []EnvVarOverride `json:"env,omitempty"`
	// +optional
	EnvFrom []corev1.EnvFromSource `json:"envFrom,omitempty"`
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
	// TokenAudience mounts a token for the hook's ServiceAccount with this audience at
	// /var/run/secrets/klados/token. Only hooks defined in a ServiceProfile may set it.
	// +optional
	TokenAudience string `json:"tokenAudience,omitempty"`
	// TimeoutSeconds sets activeDeadlineSeconds on the hook Job. Defaults to 300.
	// +optional
	TimeoutSeconds *int64 `json:"timeoutSeconds,omitempty"`
	// BackoffLimit sets backoffLimit on the hook Job. Defaults to 2.
	// +optional
	BackoffLimit *int32 `json:"backoffLimit,omitempty"`
	// ContinueOnFailure allows teardown (or provision) to proceed even if this hook Job fails.
	// +optional
	ContinueOnFailure bool `json:"continueOnFailure,omitempty"`
	// RunPolicy controls whether preProvision and postReady hooks run "Once" (default) or "OnUpdate" (every spec generation).
	// +optional
	RunPolicy string `json:"runPolicy,omitempty"`
	// FromManifest marks a hook made from a Job in a manifest diff. The variables of the preview's own
	// resources then win over the variables the Job defines, so it cannot reach baseline data.
	// +optional
	FromManifest bool `json:"fromManifest,omitempty"`
}

// HooksSpec configures lifecycle hook Jobs for integrating external systems (e.g. object storage, Vault, IAM, external control planes).
type HooksSpec struct {
	// PreProvision Jobs run once the preview's resources are ready, before preview workloads are created.
	// +optional
	PreProvision []HookJobSpec `json:"preProvision,omitempty"`

	// PostReady Jobs run once the preview's workloads are ready (e.g. to seed data through the app's API).
	// The preview becomes Ready only when they finish. Their outputs are not collected.
	// +optional
	PostReady []HookJobSpec `json:"postReady,omitempty"`

	// PostTeardown Jobs run during finalizer teardown, before the preview's Secrets and resources are deleted.
	// +optional
	PostTeardown []HookJobSpec `json:"postTeardown,omitempty"`
}

// ServiceOverride describes one baseline workload to swap inside a PreviewEnvironment.
type ServiceOverride struct {
	// TargetService is the name of the baseline Deployment, StatefulSet, or ServiceProfile to swap.
	TargetService string `json:"targetService"`

	// ProfileRef optionally names a platform-owned ServiceProfile in baseNamespace to expand and enforce.
	// When omitted, Klados automatically checks for a ServiceProfile named TargetService.
	// +optional
	ProfileRef string `json:"profileRef,omitempty"`

	// WorkloadKind selects "Deployment" or "StatefulSet". When empty, Klados checks Deployment first then StatefulSet.
	// +optional
	WorkloadKind WorkloadKind `json:"workloadKind,omitempty"`

	// ServiceName optionally specifies the baseline Kubernetes Service name if it differs from TargetService.
	// Baseline Services are optional for worker workloads that have no HTTPRoute or MeshRouting.
	// +optional
	ServiceName string `json:"serviceName,omitempty"`

	// Image is the optional container image tag or digest built for the PR/MR.
	// When omitted, the cloned preview workload inherits the baseline workload's current container image.
	// +optional
	Image string `json:"image,omitempty"`

	// ContainerName optionally selects the primary container to replace in multi-container pods.
	// +optional
	ContainerName string `json:"containerName,omitempty"`

	// Containers allows overriding images, env vars, and resources on multiple containers or initContainers in one pod.
	// +optional
	Containers []ContainerOverride `json:"containers,omitempty"`

	// UpdateInitContainers controls whether initContainers using the baseline image receive the preview image and env vars.
	// Defaults to true so schema migration init containers run with the PR's image against the preview database.
	// +optional
	UpdateInitContainers *bool `json:"updateInitContainers,omitempty"`

	// HTTPRouteRef is the existing Gateway API HTTPRoute in baseNamespace to clone preview rules from.
	// +optional
	HTTPRouteRef string `json:"httpRouteRef,omitempty"`

	// MeshRouting enables east-west Gateway API Mesh (GAMMA) routing by creating an HTTPRoute
	// whose parentRef targets the baseline ClusterIP Service.
	// +optional
	MeshRouting bool `json:"meshRouting,omitempty"`

	// MeshPorts lists the Service ports that meshRouting routes. Defaults to the Service's first port.
	// List more than one only with a mesh that keeps the routes of each port apart. Cilium does not:
	// it merges them, and calls for one port reach another.
	// +optional
	MeshPorts []int32 `json:"meshPorts,omitempty"`

	// SubdomainPrefix optionally sets the subdomain label (<prefix>.<baseDomain>).
	// +optional
	SubdomainPrefix string `json:"subdomainPrefix,omitempty"`

	// EnvOverrides injects per-service environment variables (merged on top of top-level envOverrides).
	// +optional
	EnvOverrides []EnvVarOverride `json:"envOverrides,omitempty"`

	// VolumeOverrides isolates or replaces baseline volumes for this service (merged with top-level volumeOverrides).
	// +optional
	VolumeOverrides []VolumeOverride `json:"volumeOverrides,omitempty"`

	// ConfigMapOverrides clones baseline ConfigMaps with modified keys for this service (merged with top-level configMapOverrides).
	// +optional
	ConfigMapOverrides []ConfigMapOverride `json:"configMapOverrides,omitempty"`

	// SecretOverrides clones baseline Secrets with modified keys for this service (merged with top-level secretOverrides).
	// +optional
	SecretOverrides []SecretOverride `json:"secretOverrides,omitempty"`

	// HostEnvVars names environment variables whose whole value is a Service host, or host:port, of another
	// workload. With routing.rewriteServiceURLs they are pointed at the preview's copy of that workload,
	// also when the value comes from a ConfigMap or a Secret.
	// +optional
	HostEnvVars []string `json:"hostEnvVars,omitempty"`

	// Resources overrides CPU/memory requests and limits for the target container.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// Manifest carries structured Helm/manifest diff overrides (PodSpec Strategic Merge Patch,
	// pod annotations, Service port overrides, or a brand-new PR workload definition).
	// +optional
	Manifest *ServiceManifestOverride `json:"manifest,omitempty"`

	// Dev enables local hot-reload development for this workload ("tunnel" stub pod or "sync" sidecar).
	// +optional
	Dev *ServiceDevSpec `json:"dev,omitempty"`
}

// EffectiveServiceName returns the baseline Kubernetes Service name for this override.
func (s ServiceOverride) EffectiveServiceName() string {
	if s.ServiceName != "" {
		return s.ServiceName
	}
	return s.TargetService
}

// EffectiveUpdateInitContainers returns whether init containers should inherit the preview image & env (default true).
func (s ServiceOverride) EffectiveUpdateInitContainers() bool {
	if s.UpdateInitContainers == nil {
		return true
	}
	return *s.UpdateInitContainers
}

// RefusedServiceAction says what happens to the preview when policy refuses one of its services.
type RefusedServiceAction string

const (
	RefusedServiceFail RefusedServiceAction = "Fail"
	RefusedServiceSkip RefusedServiceAction = "Skip"
)

const (
	defaultMaxRestarts      = 5
	defaultImagePullTimeout = 2 * time.Minute
)

// FailFastSpec decides when pods that cannot start mark the preview Failed.
type FailFastSpec struct {
	// MaxRestarts is how often a container may restart before it becomes ready. Defaults to 5; 0 never fails on restarts.
	// +optional
	MaxRestarts *int32 `json:"maxRestarts,omitempty"`

	// ImagePullTimeout is how long a pod may fail to pull an image, as a Go duration. Defaults to "2m"; "0s" never fails on image errors.
	// +optional
	ImagePullTimeout string `json:"imagePullTimeout,omitempty"`
}

// EffectiveMaxRestarts returns the restart limit (0 = no limit).
func (f *FailFastSpec) EffectiveMaxRestarts() int32 {
	if f == nil || f.MaxRestarts == nil {
		return defaultMaxRestarts
	}
	return *f.MaxRestarts
}

// EffectiveImagePullTimeout returns the image pull limit (0 = no limit).
func (f *FailFastSpec) EffectiveImagePullTimeout() (time.Duration, error) {
	if f == nil || f.ImagePullTimeout == "" {
		return defaultImagePullTimeout, nil
	}
	return time.ParseDuration(f.ImagePullTimeout)
}

// PreviewEnvironmentSpec defines the desired state of PreviewEnvironment.
type PreviewEnvironmentSpec struct {
	// BaseNamespace is the namespace containing the baseline staging workloads.
	BaseNamespace string `json:"baseNamespace"`

	// TargetService is the name of the baseline Deployment/StatefulSet to swap (single-service shorthand).
	// Ignored when Services is non-empty.
	// +optional
	TargetService string `json:"targetService,omitempty"`

	// Image is the container image tag or digest built for the PR or branch (single-service shorthand).
	// Ignored when Services is non-empty.
	// +optional
	Image string `json:"image,omitempty"`

	// ContainerName optionally selects the container to replace in multi-container pods (single-service shorthand).
	// +optional
	ContainerName string `json:"containerName,omitempty"`

	// Services lists one or more baseline services to swap in this preview environment (ideal for Nx monorepo MRs).
	// +optional
	Services []ServiceOverride `json:"services,omitempty"`

	// Routing configures how incoming HTTP traffic is routed to this preview.
	// +optional
	Routing *RoutingSpec `json:"routing,omitempty"`

	// Resources are the databases, caches and other dependencies that the preview gets for itself.
	// +optional
	Resources []ResourceSpec `json:"resources,omitempty"`

	// TTL is a Go duration string (e.g. "24h", "2h30m") before automatic deletion.
	// Defaults to "24h".
	// +optional
	TTL string `json:"ttl,omitempty"`

	// IdleSleepAfter is a Go duration string (e.g. "30m") after which an inactive preview's workloads
	// are automatically scaled to 0 replicas (woken on demand by klados-proxy or klados renew).
	// +optional
	IdleSleepAfter string `json:"idleSleepAfter,omitempty"`

	// EnvOverrides injects additional environment variables into all preview workloads.
	// +optional
	EnvOverrides []EnvVarOverride `json:"envOverrides,omitempty"`

	// VolumeOverrides isolates or replaces baseline volumes across all preview workloads.
	// +optional
	VolumeOverrides []VolumeOverride `json:"volumeOverrides,omitempty"`

	// ConfigMapOverrides clones baseline ConfigMaps with modified keys across all preview workloads.
	// +optional
	ConfigMapOverrides []ConfigMapOverride `json:"configMapOverrides,omitempty"`

	// SecretOverrides clones baseline Secrets with modified keys across all preview workloads.
	// +optional
	SecretOverrides []SecretOverride `json:"secretOverrides,omitempty"`

	// ContainerResources sets default CPU/memory resource overrides for preview containers.
	// +optional
	ContainerResources *corev1.ResourceRequirements `json:"containerResources,omitempty"`

	// CloneNetworkPolicies clones baseline NetworkPolicies matching cloned workloads so preview pods
	// retain both network protection and access to downstream dependencies. Defaults to true.
	// +optional
	CloneNetworkPolicies *bool `json:"cloneNetworkPolicies,omitempty"`

	// ExcludePodAnnotations lists additional pod template annotation keys or prefixes (ending in "*")
	// to strip when copying baseline pod annotations.
	// +optional
	ExcludePodAnnotations []string `json:"excludePodAnnotations,omitempty"`

	// Hooks configures preProvision, postReady and postTeardown Jobs for external systems.
	// +optional
	Hooks *HooksSpec `json:"hooks,omitempty"`

	// FailFast decides when pods that cannot start mark the preview Failed.
	// +optional
	FailFast *FailFastSpec `json:"failFast,omitempty"`

	// OnRefusedService says what happens when policy refuses a service: "Fail" the preview (default), or
	// "Skip" the service and list it in status.skippedServices. Traffic to it then goes to the baseline.
	// +optional
	OnRefusedService RefusedServiceAction `json:"onRefusedService,omitempty"`

	// PinBaseline keeps every service on the baseline workload it was first copied from, so a later
	// baseline deployment does not change or restart the preview. ConfigMaps and Secrets are not pinned.
	// +optional
	PinBaseline bool `json:"pinBaseline,omitempty"`
}

// EffectiveCloneNetworkPolicies returns whether NetworkPolicy cloning is enabled (defaults to true).
func (s *PreviewEnvironmentSpec) EffectiveCloneNetworkPolicies() bool {
	if s == nil || s.CloneNetworkPolicies == nil {
		return true
	}
	return *s.CloneNetworkPolicies
}

// PreviewCondition describes the state of a sub-component of the PreviewEnvironment.
type PreviewCondition struct {
	Type               string      `json:"type"`
	Status             string      `json:"status"`
	Reason             string      `json:"reason,omitempty"`
	Message            string      `json:"message,omitempty"`
	LastTransitionTime metav1.Time `json:"lastTransitionTime,omitempty"`
}

// ServiceStatus tracks the live state and URL of an individual swapped service.
type ServiceStatus struct {
	TargetService       string       `json:"targetService"`
	WorkloadKind        WorkloadKind `json:"workloadKind,omitempty"`
	WorkloadName        string       `json:"workloadName"`
	Image               string       `json:"image"`
	Ready               bool         `json:"ready"`
	Message             string       `json:"message,omitempty"`
	PreviewURL          string       `json:"previewUrl,omitempty"`
	MeshRouteName       string       `json:"meshRouteName,omitempty"`
	ManifestPatched     bool         `json:"manifestPatched,omitempty"`
	CreatedFromManifest bool         `json:"createdFromManifest,omitempty"`
	DevMode             DevMode      `json:"devMode,omitempty"`
	DevPorts            []int32      `json:"devPorts,omitempty"`
	DevSecretName       string       `json:"devSecretName,omitempty"`
}

// SkippedService is a service that policy refused in a preview with onRefusedService "Skip".
type SkippedService struct {
	TargetService string `json:"targetService"`
	Reason        string `json:"reason"`
	Message       string `json:"message,omitempty"`
}

// RegisteredTeardownHook records a postTeardown hook (along with whether it originated from a
// ServiceProfile and its PVC env vars) in status so removing a service from spec.services or
// deleting its ServiceProfile can never skip teardown cleanup (L11).
type RegisteredTeardownHook struct {
	FromProfile bool              `json:"fromProfile,omitempty"`
	Hook        HookJobSpec       `json:"hook"`
	PVCEnvVars  map[string]string `json:"pvcEnvVars,omitempty"`
}

// PreviewEnvironmentStatus defines the observed state of PreviewEnvironment.
type PreviewEnvironmentStatus struct {
	ObservedGeneration      int64                    `json:"observedGeneration,omitempty"`
	Phase                   PreviewPhase             `json:"phase,omitempty"`
	PreviewURL              string                   `json:"previewUrl,omitempty"`
	RoutingHeader           string                   `json:"routingHeader,omitempty"`
	Resources               []ResourceStatus         `json:"resources,omitempty"`
	LastDeployedAt          *metav1.Time             `json:"lastDeployedAt,omitempty"`
	LastActiveAt            *metav1.Time             `json:"lastActiveAt,omitempty"`
	Sleeping                bool                     `json:"sleeping,omitempty"`
	HookOutputKeys          []string                 `json:"hookOutputKeys,omitempty"`
	CompletedHooks          []string                 `json:"completedHooks,omitempty"`
	RegisteredTeardownHooks []RegisteredTeardownHook `json:"registeredTeardownHooks,omitempty"`
	ExpiresAt               string                   `json:"expiresAt,omitempty"`
	Services                []ServiceStatus          `json:"services,omitempty"`
	SkippedServices         []SkippedService         `json:"skippedServices,omitempty"`
	Conditions              []PreviewCondition       `json:"conditions,omitempty"`
}

// PreviewEnvironment is the Schema for the previewenvironments API.
type PreviewEnvironment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PreviewEnvironmentSpec   `json:"spec,omitempty"`
	Status PreviewEnvironmentStatus `json:"status,omitempty"`
}

// PreviewEnvironmentList contains a list of PreviewEnvironment.
type PreviewEnvironmentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []PreviewEnvironment `json:"items"`
}

func init() {
	SchemeBuilder.Register(&PreviewEnvironment{}, &PreviewEnvironmentList{})
}

// Helper methods for effective defaults.

func (p *PreviewEnvironment) EffectiveRoutingMode() RoutingMode {
	if p.Spec.Routing == nil || p.Spec.Routing.Mode == "" {
		return RoutingModeBoth
	}
	return p.Spec.Routing.Mode
}

func (p *PreviewEnvironment) EffectiveHeaderName() string {
	if p.Spec.Routing == nil || p.Spec.Routing.HeaderName == "" {
		return "x-preview-id"
	}
	return p.Spec.Routing.HeaderName
}

func (p *PreviewEnvironment) EffectiveHeaderValue() string {
	if p.Spec.Routing != nil && p.Spec.Routing.HeaderValue != "" {
		return p.Spec.Routing.HeaderValue
	}
	if p.Annotations != nil {
		if tok := p.Annotations["klados.io/header-token"]; tok != "" {
			return tok
		}
	}
	return p.Name
}

// EffectiveRandomHeaderValue returns whether a random routing token should be generated when HeaderValue is empty.
// Defaults to true (S3) so preview headers are unguessable by default.
func (p *PreviewEnvironment) EffectiveRandomHeaderValue() bool {
	if p.Spec.Routing == nil || p.Spec.Routing.RandomHeaderValue == nil {
		return true
	}
	return *p.Spec.Routing.RandomHeaderValue
}

func (p *PreviewEnvironment) EffectiveBaggageKey() string {
	if p.Spec.Routing != nil && p.Spec.Routing.BaggageKey != "" {
		return p.Spec.Routing.BaggageKey
	}
	return "klados-preview"
}

func (p *PreviewEnvironment) EffectiveUseBaggage() bool {
	return p.Spec.Routing != nil && p.Spec.Routing.UseBaggage
}

func (p *PreviewEnvironment) EffectiveTTL() string {
	if p.Spec.TTL == "" {
		return "24h"
	}
	return p.Spec.TTL
}

// EffectiveServices returns the normalized list of services to swap.
// If Spec.Services is populated, it is returned directly; otherwise the legacy
// TargetService/Image fields are wrapped as a single-element slice.
func (p *PreviewEnvironment) EffectiveServices() []ServiceOverride {
	if len(p.Spec.Services) > 0 {
		out := make([]ServiceOverride, len(p.Spec.Services))
		for i := range p.Spec.Services {
			p.Spec.Services[i].DeepCopyInto(&out[i])
		}
		return out
	}
	if p.Spec.TargetService == "" {
		return nil
	}
	var routeRef string
	if p.Spec.Routing != nil {
		routeRef = p.Spec.Routing.HTTPRouteRef
	}
	return []ServiceOverride{
		{
			TargetService: p.Spec.TargetService,
			Image:         p.Spec.Image,
			ContainerName: p.Spec.ContainerName,
			HTTPRouteRef:  routeRef,
		},
	}
}

func truncateKubeLabelName(name string) string {
	if len(name) <= 63 {
		return name
	}
	h := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(h[:4])
	return strings.TrimRight(name[:54], "-") + "-" + suffix
}

func (p *PreviewEnvironment) WorkloadNameFor(targetService string) string {
	return truncateKubeLabelName(targetService + "-" + p.Name)
}

func (p *PreviewEnvironment) PreviewWorkloadName() string {
	svcs := p.EffectiveServices()
	if len(svcs) > 0 {
		return p.WorkloadNameFor(svcs[0].TargetService)
	}
	return truncateKubeLabelName(p.Spec.TargetService + "-" + p.Name)
}

func (p *PreviewEnvironment) SecretName() string {
	return truncateKubeLabelName("prev-" + p.Name + "-secrets")
}

func (p *PreviewEnvironment) DevAuthSecretName() string {
	return truncateKubeLabelName("prev-" + p.Name + "-dev-auth")
}
