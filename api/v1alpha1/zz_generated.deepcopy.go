package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// DeepCopyInto copies the receiver, writing into out.
func (in *ConfigMapOverride) DeepCopyInto(out *ConfigMapOverride) {
	*out = *in
	if in.Data != nil {
		in, out := &in.Data, &out.Data
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
	if in.RemoveKeys != nil {
		in, out := &in.RemoveKeys, &out.RemoveKeys
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
}

// DeepCopy creates a new ConfigMapOverride.
func (in *ConfigMapOverride) DeepCopy() *ConfigMapOverride {
	if in == nil {
		return nil
	}
	out := new(ConfigMapOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ContainerOverride) DeepCopyInto(out *ContainerOverride) {
	*out = *in
	if in.EnvOverrides != nil {
		in, out := &in.EnvOverrides, &out.EnvOverrides
		*out = make([]EnvVarOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Resources != nil {
		in, out := &in.Resources, &out.Resources
		*out = new(corev1.ResourceRequirements)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new ContainerOverride.
func (in *ContainerOverride) DeepCopy() *ContainerOverride {
	if in == nil {
		return nil
	}
	out := new(ContainerOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *DevForwardSpec) DeepCopyInto(out *DevForwardSpec) {
	*out = *in
}

// DeepCopy creates a new DevForwardSpec.
func (in *DevForwardSpec) DeepCopy() *DevForwardSpec {
	if in == nil {
		return nil
	}
	out := new(DevForwardSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *DevSyncSpec) DeepCopyInto(out *DevSyncSpec) {
	*out = *in
	if in.Command != nil {
		in, out := &in.Command, &out.Command
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Args != nil {
		in, out := &in.Args, &out.Args
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.StorageClassName != nil {
		in, out := &in.StorageClassName, &out.StorageClassName
		*out = new(string)
		**out = **in
	}
	if in.DebugPorts != nil {
		in, out := &in.DebugPorts, &out.DebugPorts
		*out = make([]int32, len(*in))
		copy(*out, *in)
	}
}

// DeepCopy creates a new DevSyncSpec.
func (in *DevSyncSpec) DeepCopy() *DevSyncSpec {
	if in == nil {
		return nil
	}
	out := new(DevSyncSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *EnvVarOverride) DeepCopyInto(out *EnvVarOverride) {
	*out = *in
	if in.ValueFrom != nil {
		in, out := &in.ValueFrom, &out.ValueFrom
		*out = new(corev1.EnvVarSource)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new EnvVarOverride.
func (in *EnvVarOverride) DeepCopy() *EnvVarOverride {
	if in == nil {
		return nil
	}
	out := new(EnvVarOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *FailFastSpec) DeepCopyInto(out *FailFastSpec) {
	*out = *in
	if in.MaxRestarts != nil {
		in, out := &in.MaxRestarts, &out.MaxRestarts
		*out = new(int32)
		**out = **in
	}
}

// DeepCopy creates a new FailFastSpec.
func (in *FailFastSpec) DeepCopy() *FailFastSpec {
	if in == nil {
		return nil
	}
	out := new(FailFastSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *HTTPRouteOverride) DeepCopyInto(out *HTTPRouteOverride) {
	*out = *in
	if in.ParentRefs != nil {
		in, out := &in.ParentRefs, &out.ParentRefs
		*out = make([]gatewayv1.ParentReference, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Hostnames != nil {
		in, out := &in.Hostnames, &out.Hostnames
		*out = make([]gatewayv1.Hostname, len(*in))
		copy(*out, *in)
	}
	if in.Rules != nil {
		in, out := &in.Rules, &out.Rules
		*out = make([]gatewayv1.HTTPRouteRule, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new HTTPRouteOverride.
func (in *HTTPRouteOverride) DeepCopy() *HTTPRouteOverride {
	if in == nil {
		return nil
	}
	out := new(HTTPRouteOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *HookJobSpec) DeepCopyInto(out *HookJobSpec) {
	*out = *in
	if in.Command != nil {
		in, out := &in.Command, &out.Command
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Args != nil {
		in, out := &in.Args, &out.Args
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Env != nil {
		in, out := &in.Env, &out.Env
		*out = make([]EnvVarOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.EnvFrom != nil {
		in, out := &in.EnvFrom, &out.EnvFrom
		*out = make([]corev1.EnvFromSource, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.TimeoutSeconds != nil {
		in, out := &in.TimeoutSeconds, &out.TimeoutSeconds
		*out = new(int64)
		**out = **in
	}
	if in.BackoffLimit != nil {
		in, out := &in.BackoffLimit, &out.BackoffLimit
		*out = new(int32)
		**out = **in
	}
}

// DeepCopy creates a new HookJobSpec.
func (in *HookJobSpec) DeepCopy() *HookJobSpec {
	if in == nil {
		return nil
	}
	out := new(HookJobSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *HooksSpec) DeepCopyInto(out *HooksSpec) {
	*out = *in
	if in.PreProvision != nil {
		in, out := &in.PreProvision, &out.PreProvision
		*out = make([]HookJobSpec, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.PostReady != nil {
		in, out := &in.PostReady, &out.PostReady
		*out = make([]HookJobSpec, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.PostTeardown != nil {
		in, out := &in.PostTeardown, &out.PostTeardown
		*out = make([]HookJobSpec, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new HooksSpec.
func (in *HooksSpec) DeepCopy() *HooksSpec {
	if in == nil {
		return nil
	}
	out := new(HooksSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *KladosClusterPolicy) DeepCopyInto(out *KladosClusterPolicy) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
}

// DeepCopy creates a new KladosClusterPolicy.
func (in *KladosClusterPolicy) DeepCopy() *KladosClusterPolicy {
	if in == nil {
		return nil
	}
	out := new(KladosClusterPolicy)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *KladosClusterPolicy) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *KladosClusterPolicyList) DeepCopyInto(out *KladosClusterPolicyList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]KladosClusterPolicy, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new KladosClusterPolicyList.
func (in *KladosClusterPolicyList) DeepCopy() *KladosClusterPolicyList {
	if in == nil {
		return nil
	}
	out := new(KladosClusterPolicyList)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *KladosClusterPolicyList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *KladosPolicy) DeepCopyInto(out *KladosPolicy) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
}

// DeepCopy creates a new KladosPolicy.
func (in *KladosPolicy) DeepCopy() *KladosPolicy {
	if in == nil {
		return nil
	}
	out := new(KladosPolicy)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *KladosPolicy) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *KladosPolicyList) DeepCopyInto(out *KladosPolicyList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]KladosPolicy, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new KladosPolicyList.
func (in *KladosPolicyList) DeepCopy() *KladosPolicyList {
	if in == nil {
		return nil
	}
	out := new(KladosPolicyList)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *KladosPolicyList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *KladosPolicySpec) DeepCopyInto(out *KladosPolicySpec) {
	*out = *in
	if in.AllowedImageRegistries != nil {
		in, out := &in.AllowedImageRegistries, &out.AllowedImageRegistries
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.AllowedServices != nil {
		in, out := &in.AllowedServices, &out.AllowedServices
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.DeniedServices != nil {
		in, out := &in.DeniedServices, &out.DeniedServices
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.AllowCrossNamespace != nil {
		in, out := &in.AllowCrossNamespace, &out.AllowCrossNamespace
		*out = new(bool)
		**out = **in
	}
	if in.AllowedResources != nil {
		in, out := &in.AllowedResources, &out.AllowedResources
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.ImageEnvVars != nil {
		in, out := &in.ImageEnvVars, &out.ImageEnvVars
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.AllowDevMode != nil {
		in, out := &in.AllowDevMode, &out.AllowDevMode
		*out = new(bool)
		**out = **in
	}
	if in.RedactDevEnvKeys != nil {
		in, out := &in.RedactDevEnvKeys, &out.RedactDevEnvKeys
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
}

// DeepCopy creates a new KladosPolicySpec.
func (in *KladosPolicySpec) DeepCopy() *KladosPolicySpec {
	if in == nil {
		return nil
	}
	out := new(KladosPolicySpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *PVCVolumeOverride) DeepCopyInto(out *PVCVolumeOverride) {
	*out = *in
	if in.StorageClassName != nil {
		in, out := &in.StorageClassName, &out.StorageClassName
		*out = new(string)
		**out = **in
	}
	if in.AccessModes != nil {
		in, out := &in.AccessModes, &out.AccessModes
		*out = make([]corev1.PersistentVolumeAccessMode, len(*in))
		copy(*out, *in)
	}
}

// DeepCopy creates a new PVCVolumeOverride.
func (in *PVCVolumeOverride) DeepCopy() *PVCVolumeOverride {
	if in == nil {
		return nil
	}
	out := new(PVCVolumeOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *PreviewCondition) DeepCopyInto(out *PreviewCondition) {
	*out = *in
	in.LastTransitionTime.DeepCopyInto(&out.LastTransitionTime)
}

// DeepCopy creates a new PreviewCondition.
func (in *PreviewCondition) DeepCopy() *PreviewCondition {
	if in == nil {
		return nil
	}
	out := new(PreviewCondition)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *PreviewEnvironment) DeepCopyInto(out *PreviewEnvironment) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
	in.Status.DeepCopyInto(&out.Status)
}

// DeepCopy creates a new PreviewEnvironment.
func (in *PreviewEnvironment) DeepCopy() *PreviewEnvironment {
	if in == nil {
		return nil
	}
	out := new(PreviewEnvironment)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *PreviewEnvironment) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *PreviewEnvironmentList) DeepCopyInto(out *PreviewEnvironmentList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]PreviewEnvironment, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new PreviewEnvironmentList.
func (in *PreviewEnvironmentList) DeepCopy() *PreviewEnvironmentList {
	if in == nil {
		return nil
	}
	out := new(PreviewEnvironmentList)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *PreviewEnvironmentList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *PreviewEnvironmentSpec) DeepCopyInto(out *PreviewEnvironmentSpec) {
	*out = *in
	if in.Services != nil {
		in, out := &in.Services, &out.Services
		*out = make([]ServiceOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Routing != nil {
		in, out := &in.Routing, &out.Routing
		*out = new(RoutingSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Resources != nil {
		in, out := &in.Resources, &out.Resources
		*out = make([]ResourceSpec, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.EnvOverrides != nil {
		in, out := &in.EnvOverrides, &out.EnvOverrides
		*out = make([]EnvVarOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.VolumeOverrides != nil {
		in, out := &in.VolumeOverrides, &out.VolumeOverrides
		*out = make([]VolumeOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.ConfigMapOverrides != nil {
		in, out := &in.ConfigMapOverrides, &out.ConfigMapOverrides
		*out = make([]ConfigMapOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.SecretOverrides != nil {
		in, out := &in.SecretOverrides, &out.SecretOverrides
		*out = make([]SecretOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.ContainerResources != nil {
		in, out := &in.ContainerResources, &out.ContainerResources
		*out = new(corev1.ResourceRequirements)
		(*in).DeepCopyInto(*out)
	}
	if in.CloneNetworkPolicies != nil {
		in, out := &in.CloneNetworkPolicies, &out.CloneNetworkPolicies
		*out = new(bool)
		**out = **in
	}
	if in.ExcludePodAnnotations != nil {
		in, out := &in.ExcludePodAnnotations, &out.ExcludePodAnnotations
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Hooks != nil {
		in, out := &in.Hooks, &out.Hooks
		*out = new(HooksSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.FailFast != nil {
		in, out := &in.FailFast, &out.FailFast
		*out = new(FailFastSpec)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new PreviewEnvironmentSpec.
func (in *PreviewEnvironmentSpec) DeepCopy() *PreviewEnvironmentSpec {
	if in == nil {
		return nil
	}
	out := new(PreviewEnvironmentSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *PreviewEnvironmentStatus) DeepCopyInto(out *PreviewEnvironmentStatus) {
	*out = *in
	if in.Resources != nil {
		in, out := &in.Resources, &out.Resources
		*out = make([]ResourceStatus, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.LastDeployedAt != nil {
		in, out := &in.LastDeployedAt, &out.LastDeployedAt
		*out = (*in).DeepCopy()
	}
	if in.LastActiveAt != nil {
		in, out := &in.LastActiveAt, &out.LastActiveAt
		*out = (*in).DeepCopy()
	}
	if in.HookOutputKeys != nil {
		in, out := &in.HookOutputKeys, &out.HookOutputKeys
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.CompletedHooks != nil {
		in, out := &in.CompletedHooks, &out.CompletedHooks
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.RegisteredTeardownHooks != nil {
		in, out := &in.RegisteredTeardownHooks, &out.RegisteredTeardownHooks
		*out = make([]RegisteredTeardownHook, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Services != nil {
		in, out := &in.Services, &out.Services
		*out = make([]ServiceStatus, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.SkippedServices != nil {
		in, out := &in.SkippedServices, &out.SkippedServices
		*out = make([]SkippedService, len(*in))
		copy(*out, *in)
	}
	if in.Conditions != nil {
		in, out := &in.Conditions, &out.Conditions
		*out = make([]PreviewCondition, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new PreviewEnvironmentStatus.
func (in *PreviewEnvironmentStatus) DeepCopy() *PreviewEnvironmentStatus {
	if in == nil {
		return nil
	}
	out := new(PreviewEnvironmentStatus)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *RegisteredTeardownHook) DeepCopyInto(out *RegisteredTeardownHook) {
	*out = *in
	in.Hook.DeepCopyInto(&out.Hook)
	if in.PVCEnvVars != nil {
		in, out := &in.PVCEnvVars, &out.PVCEnvVars
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
}

// DeepCopy creates a new RegisteredTeardownHook.
func (in *RegisteredTeardownHook) DeepCopy() *RegisteredTeardownHook {
	if in == nil {
		return nil
	}
	out := new(RegisteredTeardownHook)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceClass) DeepCopyInto(out *ResourceClass) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
}

// DeepCopy creates a new ResourceClass.
func (in *ResourceClass) DeepCopy() *ResourceClass {
	if in == nil {
		return nil
	}
	out := new(ResourceClass)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *ResourceClass) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceClassList) DeepCopyInto(out *ResourceClassList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]ResourceClass, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new ResourceClassList.
func (in *ResourceClassList) DeepCopy() *ResourceClassList {
	if in == nil {
		return nil
	}
	out := new(ResourceClassList)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *ResourceClassList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceClassSpec) DeepCopyInto(out *ResourceClassSpec) {
	*out = *in
	if in.Prepare != nil {
		in, out := &in.Prepare, &out.Prepare
		*out = new(ResourcePrepare)
		(*in).DeepCopyInto(*out)
	}
	if in.Params != nil {
		in, out := &in.Params, &out.Params
		*out = make(map[string]ResourceParam, len(*in))
		for key, val := range *in {
			(*out)[key] = *val.DeepCopy()
		}
	}
	if in.Secrets != nil {
		in, out := &in.Secrets, &out.Secrets
		*out = make([]ResourceSecret, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Objects != nil {
		in, out := &in.Objects, &out.Objects
		*out = make([]runtime.RawExtension, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Create != nil {
		in, out := &in.Create, &out.Create
		*out = new(HookJobSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Delete != nil {
		in, out := &in.Delete, &out.Delete
		*out = new(HookJobSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.Outputs != nil {
		in, out := &in.Outputs, &out.Outputs
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
	if in.Env != nil {
		in, out := &in.Env, &out.Env
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
	if in.NetworkPolicy != nil {
		in, out := &in.NetworkPolicy, &out.NetworkPolicy
		*out = new(bool)
		**out = **in
	}
	if in.AllowedNamespaces != nil {
		in, out := &in.AllowedNamespaces, &out.AllowedNamespaces
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
}

// DeepCopyInto copies the receiver into out.
func (in *ResourcePrepare) DeepCopyInto(out *ResourcePrepare) {
	*out = *in
	in.Job.DeepCopyInto(&out.Job)
}

// DeepCopy creates a new ResourcePrepare.
func (in *ResourcePrepare) DeepCopy() *ResourcePrepare {
	if in == nil {
		return nil
	}
	out := new(ResourcePrepare)
	in.DeepCopyInto(out)
	return out
}

// DeepCopy creates a new ResourceClassSpec.
func (in *ResourceClassSpec) DeepCopy() *ResourceClassSpec {
	if in == nil {
		return nil
	}
	out := new(ResourceClassSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceObject) DeepCopyInto(out *ResourceObject) {
	*out = *in
}

// DeepCopy creates a new ResourceObject.
func (in *ResourceObject) DeepCopy() *ResourceObject {
	if in == nil {
		return nil
	}
	out := new(ResourceObject)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceParam) DeepCopyInto(out *ResourceParam) {
	*out = *in
	if in.Default != nil {
		in, out := &in.Default, &out.Default
		*out = new(string)
		**out = **in
	}
}

// DeepCopy creates a new ResourceParam.
func (in *ResourceParam) DeepCopy() *ResourceParam {
	if in == nil {
		return nil
	}
	out := new(ResourceParam)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceSecret) DeepCopyInto(out *ResourceSecret) {
	*out = *in
	if in.From != nil {
		in, out := &in.From, &out.From
		*out = new(ResourceSecretSource)
		**out = **in
	}
}

// DeepCopy creates a new ResourceSecret.
func (in *ResourceSecret) DeepCopy() *ResourceSecret {
	if in == nil {
		return nil
	}
	out := new(ResourceSecret)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceSecretSource) DeepCopyInto(out *ResourceSecretSource) {
	*out = *in
}

// DeepCopy creates a new ResourceSecretSource.
func (in *ResourceSecretSource) DeepCopy() *ResourceSecretSource {
	if in == nil {
		return nil
	}
	out := new(ResourceSecretSource)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceSource) DeepCopyInto(out *ResourceSource) {
	*out = *in
}

// DeepCopy creates a new ResourceSource.
func (in *ResourceSource) DeepCopy() *ResourceSource {
	if in == nil {
		return nil
	}
	out := new(ResourceSource)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceSpec) DeepCopyInto(out *ResourceSpec) {
	*out = *in
	if in.From != nil {
		in, out := &in.From, &out.From
		*out = new(ResourceSource)
		**out = **in
	}
	if in.Params != nil {
		in, out := &in.Params, &out.Params
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
	if in.Env != nil {
		in, out := &in.Env, &out.Env
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
	if in.Services != nil {
		in, out := &in.Services, &out.Services
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Enabled != nil {
		in, out := &in.Enabled, &out.Enabled
		*out = new(bool)
		**out = **in
	}
}

// DeepCopy creates a new ResourceSpec.
func (in *ResourceSpec) DeepCopy() *ResourceSpec {
	if in == nil {
		return nil
	}
	out := new(ResourceSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ResourceStatus) DeepCopyInto(out *ResourceStatus) {
	*out = *in
	if in.Objects != nil {
		in, out := &in.Objects, &out.Objects
		*out = make([]ResourceObject, len(*in))
		copy(*out, *in)
	}
	if in.Delete != nil {
		in, out := &in.Delete, &out.Delete
		*out = new(HookJobSpec)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new ResourceStatus.
func (in *ResourceStatus) DeepCopy() *ResourceStatus {
	if in == nil {
		return nil
	}
	out := new(ResourceStatus)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *RoutingSpec) DeepCopyInto(out *RoutingSpec) {
	*out = *in
	if in.RandomHeaderValue != nil {
		in, out := &in.RandomHeaderValue, &out.RandomHeaderValue
		*out = new(bool)
		**out = **in
	}
	if in.ExtraHTTPRouteRefs != nil {
		in, out := &in.ExtraHTTPRouteRefs, &out.ExtraHTTPRouteRefs
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.UnifiedSubdomain != nil {
		in, out := &in.UnifiedSubdomain, &out.UnifiedSubdomain
		*out = new(bool)
		**out = **in
	}
	if in.HTTPRouteOverrides != nil {
		in, out := &in.HTTPRouteOverrides, &out.HTTPRouteOverrides
		*out = make([]HTTPRouteOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new RoutingSpec.
func (in *RoutingSpec) DeepCopy() *RoutingSpec {
	if in == nil {
		return nil
	}
	out := new(RoutingSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *SecretOverride) DeepCopyInto(out *SecretOverride) {
	*out = *in
	if in.Data != nil {
		in, out := &in.Data, &out.Data
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
}

// DeepCopy creates a new SecretOverride.
func (in *SecretOverride) DeepCopy() *SecretOverride {
	if in == nil {
		return nil
	}
	out := new(SecretOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceDevSpec) DeepCopyInto(out *ServiceDevSpec) {
	*out = *in
	if in.Ports != nil {
		in, out := &in.Ports, &out.Ports
		*out = make([]int32, len(*in))
		copy(*out, *in)
	}
	if in.Forwards != nil {
		in, out := &in.Forwards, &out.Forwards
		*out = make([]DevForwardSpec, len(*in))
		copy(*out, *in)
	}
	if in.Sync != nil {
		in, out := &in.Sync, &out.Sync
		*out = new(DevSyncSpec)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new ServiceDevSpec.
func (in *ServiceDevSpec) DeepCopy() *ServiceDevSpec {
	if in == nil {
		return nil
	}
	out := new(ServiceDevSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceManifestOverride) DeepCopyInto(out *ServiceManifestOverride) {
	*out = *in
	if in.PodSpecPatch != nil {
		in, out := &in.PodSpecPatch, &out.PodSpecPatch
		*out = new(runtime.RawExtension)
		(*in).DeepCopyInto(*out)
	}
	if in.PodTemplate != nil {
		in, out := &in.PodTemplate, &out.PodTemplate
		*out = new(corev1.PodTemplateSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.PodAnnotations != nil {
		in, out := &in.PodAnnotations, &out.PodAnnotations
		*out = make(map[string]string, len(*in))
		for key, val := range *in {
			(*out)[key] = val
		}
	}
	if in.RemovePodAnnotations != nil {
		in, out := &in.RemovePodAnnotations, &out.RemovePodAnnotations
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Service != nil {
		in, out := &in.Service, &out.Service
		*out = new(ServiceManifestSpec)
		(*in).DeepCopyInto(*out)
	}
	if in.VolumeClaimTemplates != nil {
		in, out := &in.VolumeClaimTemplates, &out.VolumeClaimTemplates
		*out = make([]corev1.PersistentVolumeClaim, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new ServiceManifestOverride.
func (in *ServiceManifestOverride) DeepCopy() *ServiceManifestOverride {
	if in == nil {
		return nil
	}
	out := new(ServiceManifestOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceManifestSpec) DeepCopyInto(out *ServiceManifestSpec) {
	*out = *in
	if in.Ports != nil {
		in, out := &in.Ports, &out.Ports
		*out = make([]corev1.ServicePort, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Headless != nil {
		in, out := &in.Headless, &out.Headless
		*out = new(bool)
		**out = **in
	}
	if in.PublishNotReadyAddresses != nil {
		in, out := &in.PublishNotReadyAddresses, &out.PublishNotReadyAddresses
		*out = new(bool)
		**out = **in
	}
}

// DeepCopy creates a new ServiceManifestSpec.
func (in *ServiceManifestSpec) DeepCopy() *ServiceManifestSpec {
	if in == nil {
		return nil
	}
	out := new(ServiceManifestSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceOverride) DeepCopyInto(out *ServiceOverride) {
	*out = *in
	if in.Containers != nil {
		in, out := &in.Containers, &out.Containers
		*out = make([]ContainerOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.UpdateInitContainers != nil {
		in, out := &in.UpdateInitContainers, &out.UpdateInitContainers
		*out = new(bool)
		**out = **in
	}
	if in.MeshPorts != nil {
		in, out := &in.MeshPorts, &out.MeshPorts
		*out = make([]int32, len(*in))
		copy(*out, *in)
	}
	if in.EnvOverrides != nil {
		in, out := &in.EnvOverrides, &out.EnvOverrides
		*out = make([]EnvVarOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.VolumeOverrides != nil {
		in, out := &in.VolumeOverrides, &out.VolumeOverrides
		*out = make([]VolumeOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.ConfigMapOverrides != nil {
		in, out := &in.ConfigMapOverrides, &out.ConfigMapOverrides
		*out = make([]ConfigMapOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.SecretOverrides != nil {
		in, out := &in.SecretOverrides, &out.SecretOverrides
		*out = make([]SecretOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.HostEnvVars != nil {
		in, out := &in.HostEnvVars, &out.HostEnvVars
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Resources != nil {
		in, out := &in.Resources, &out.Resources
		*out = new(corev1.ResourceRequirements)
		(*in).DeepCopyInto(*out)
	}
	if in.Manifest != nil {
		in, out := &in.Manifest, &out.Manifest
		*out = new(ServiceManifestOverride)
		(*in).DeepCopyInto(*out)
	}
	if in.Dev != nil {
		in, out := &in.Dev, &out.Dev
		*out = new(ServiceDevSpec)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new ServiceOverride.
func (in *ServiceOverride) DeepCopy() *ServiceOverride {
	if in == nil {
		return nil
	}
	out := new(ServiceOverride)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceProfile) DeepCopyInto(out *ServiceProfile) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	in.Spec.DeepCopyInto(&out.Spec)
}

// DeepCopy creates a new ServiceProfile.
func (in *ServiceProfile) DeepCopy() *ServiceProfile {
	if in == nil {
		return nil
	}
	out := new(ServiceProfile)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *ServiceProfile) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceProfileList) DeepCopyInto(out *ServiceProfileList) {
	*out = *in
	out.TypeMeta = in.TypeMeta
	in.ListMeta.DeepCopyInto(&out.ListMeta)
	if in.Items != nil {
		in, out := &in.Items, &out.Items
		*out = make([]ServiceProfile, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
}

// DeepCopy creates a new ServiceProfileList.
func (in *ServiceProfileList) DeepCopy() *ServiceProfileList {
	if in == nil {
		return nil
	}
	out := new(ServiceProfileList)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyObject copies the receiver, creating a new runtime.Object.
func (in *ServiceProfileList) DeepCopyObject() runtime.Object {
	if c := in.DeepCopy(); c != nil {
		return c
	}
	return nil
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceProfileSpec) DeepCopyInto(out *ServiceProfileSpec) {
	*out = *in
	if in.Cloneable != nil {
		in, out := &in.Cloneable, &out.Cloneable
		*out = new(bool)
		**out = **in
	}
	if in.LockOverrides != nil {
		in, out := &in.LockOverrides, &out.LockOverrides
		*out = new(bool)
		**out = **in
	}
	if in.AllowedImageRegistries != nil {
		in, out := &in.AllowedImageRegistries, &out.AllowedImageRegistries
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Workloads != nil {
		in, out := &in.Workloads, &out.Workloads
		*out = make([]ServiceProfileWorkload, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Resources != nil {
		in, out := &in.Resources, &out.Resources
		*out = make([]ResourceSpec, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.Hooks != nil {
		in, out := &in.Hooks, &out.Hooks
		*out = new(HooksSpec)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new ServiceProfileSpec.
func (in *ServiceProfileSpec) DeepCopy() *ServiceProfileSpec {
	if in == nil {
		return nil
	}
	out := new(ServiceProfileSpec)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceProfileWorkload) DeepCopyInto(out *ServiceProfileWorkload) {
	*out = *in
	if in.Containers != nil {
		in, out := &in.Containers, &out.Containers
		*out = make([]ContainerOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.UpdateInitContainers != nil {
		in, out := &in.UpdateInitContainers, &out.UpdateInitContainers
		*out = new(bool)
		**out = **in
	}
	if in.MeshPorts != nil {
		in, out := &in.MeshPorts, &out.MeshPorts
		*out = make([]int32, len(*in))
		copy(*out, *in)
	}
	if in.EnvOverrides != nil {
		in, out := &in.EnvOverrides, &out.EnvOverrides
		*out = make([]EnvVarOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.VolumeOverrides != nil {
		in, out := &in.VolumeOverrides, &out.VolumeOverrides
		*out = make([]VolumeOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.ConfigMapOverrides != nil {
		in, out := &in.ConfigMapOverrides, &out.ConfigMapOverrides
		*out = make([]ConfigMapOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.SecretOverrides != nil {
		in, out := &in.SecretOverrides, &out.SecretOverrides
		*out = make([]SecretOverride, len(*in))
		for i := range *in {
			(*in)[i].DeepCopyInto(&(*out)[i])
		}
	}
	if in.HostEnvVars != nil {
		in, out := &in.HostEnvVars, &out.HostEnvVars
		*out = make([]string, len(*in))
		copy(*out, *in)
	}
	if in.Resources != nil {
		in, out := &in.Resources, &out.Resources
		*out = new(corev1.ResourceRequirements)
		(*in).DeepCopyInto(*out)
	}
	if in.Dev != nil {
		in, out := &in.Dev, &out.Dev
		*out = new(ServiceDevSpec)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new ServiceProfileWorkload.
func (in *ServiceProfileWorkload) DeepCopy() *ServiceProfileWorkload {
	if in == nil {
		return nil
	}
	out := new(ServiceProfileWorkload)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *ServiceStatus) DeepCopyInto(out *ServiceStatus) {
	*out = *in
	if in.DevPorts != nil {
		in, out := &in.DevPorts, &out.DevPorts
		*out = make([]int32, len(*in))
		copy(*out, *in)
	}
}

// DeepCopy creates a new ServiceStatus.
func (in *ServiceStatus) DeepCopy() *ServiceStatus {
	if in == nil {
		return nil
	}
	out := new(ServiceStatus)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *SkippedService) DeepCopyInto(out *SkippedService) {
	*out = *in
}

// DeepCopy creates a new SkippedService.
func (in *SkippedService) DeepCopy() *SkippedService {
	if in == nil {
		return nil
	}
	out := new(SkippedService)
	in.DeepCopyInto(out)
	return out
}

// DeepCopyInto copies the receiver, writing into out.
func (in *VolumeOverride) DeepCopyInto(out *VolumeOverride) {
	*out = *in
	if in.EmptyDir != nil {
		in, out := &in.EmptyDir, &out.EmptyDir
		*out = new(corev1.EmptyDirVolumeSource)
		(*in).DeepCopyInto(*out)
	}
	if in.PVC != nil {
		in, out := &in.PVC, &out.PVC
		*out = new(PVCVolumeOverride)
		(*in).DeepCopyInto(*out)
	}
	if in.VolumeSource != nil {
		in, out := &in.VolumeSource, &out.VolumeSource
		*out = new(corev1.VolumeSource)
		(*in).DeepCopyInto(*out)
	}
}

// DeepCopy creates a new VolumeOverride.
func (in *VolumeOverride) DeepCopy() *VolumeOverride {
	if in == nil {
		return nil
	}
	out := new(VolumeOverride)
	in.DeepCopyInto(out)
	return out
}
