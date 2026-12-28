package v1alpha1

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func boolPtr(v bool) *bool    { return &v }
func strPtr(v string) *string { return &v }
func i32Ptr(v int32) *int32   { return &v }
func i64Ptr(v int64) *int64   { return &v }

func TestDeepCopy_AllTypesPopulatedAndNil(t *testing.T) {
	now := metav1.Now()
	resReq := &corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
	}

	// Nil receivers for every generated DeepCopy / DeepCopyObject
	var nilCM *ConfigMapOverride
	if nilCM.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilCO *ContainerOverride
	if nilCO.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilEnv *EnvVarOverride
	if nilEnv.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilHook *HookJobSpec
	if nilHook.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilHooks *HooksSpec
	if nilHooks.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilPVC *PVCVolumeOverride
	if nilPVC.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilCP *KladosClusterPolicy
	if nilCP.DeepCopy() != nil || nilCP.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilCPL *KladosClusterPolicyList
	if nilCPL.DeepCopy() != nil || nilCPL.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilP *KladosPolicy
	if nilP.DeepCopy() != nil || nilP.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilPL *KladosPolicyList
	if nilPL.DeepCopy() != nil || nilPL.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilPS *KladosPolicySpec
	if nilPS.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilCond *PreviewCondition
	if nilCond.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilPE *PreviewEnvironment
	if nilPE.DeepCopy() != nil || nilPE.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilPEL *PreviewEnvironmentList
	if nilPEL.DeepCopy() != nil || nilPEL.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilPES *PreviewEnvironmentSpec
	if nilPES.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilPESt *PreviewEnvironmentStatus
	if nilPESt.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilRouting *RoutingSpec
	if nilRouting.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilSO *ServiceOverride
	if nilSO.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilSP *ServiceProfile
	if nilSP.DeepCopy() != nil || nilSP.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilSPL *ServiceProfileList
	if nilSPL.DeepCopy() != nil || nilSPL.DeepCopyObject() != nil {
		t.Fatal("expected nil")
	}
	var nilSPS *ServiceProfileSpec
	if nilSPS.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilSPW *ServiceProfileWorkload
	if nilSPW.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilSS *ServiceStatus
	if nilSS.DeepCopy() != nil {
		t.Fatal("expected nil")
	}
	var nilVO *VolumeOverride
	if nilVO.DeepCopy() != nil {
		t.Fatal("expected nil")
	}

	// Populated objects exercising every slice, map, and pointer field
	cm := &ConfigMapOverride{Name: "cfg", Data: map[string]string{"k": "v"}}
	cmCopy := cm.DeepCopy()
	cmCopy.Data["k"] = "mutated"
	if cm.Data["k"] != "v" {
		t.Fatal("ConfigMapOverride not deep-copied")
	}

	ev := &EnvVarOverride{
		Name: "E",
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "s"}, Key: "k"},
		},
	}
	if ev.DeepCopy().ValueFrom.SecretKeyRef.Name != "s" {
		t.Fatal("EnvVarOverride not deep-copied")
	}

	co := &ContainerOverride{
		Name:         "app",
		Image:        "img:1",
		EnvOverrides: []EnvVarOverride{*ev},
		Resources:    resReq,
	}
	if co.DeepCopy().Resources == resReq {
		t.Fatal("ContainerOverride resources pointer shared")
	}

	hook := &HookJobSpec{
		Name:           "h",
		Image:          "img:h",
		Command:        []string{"sh"},
		Args:           []string{"-c", "echo"},
		Env:            []EnvVarOverride{*ev},
		EnvFrom:        []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "sec"}}}},
		TimeoutSeconds: i64Ptr(60),
		BackoffLimit:   i32Ptr(1),
	}
	if len(hook.DeepCopy().Command) != 1 || *hook.DeepCopy().TimeoutSeconds != 60 {
		t.Fatal("HookJobSpec not deep-copied")
	}

	hooks := &HooksSpec{PreProvision: []HookJobSpec{*hook}, PostTeardown: []HookJobSpec{*hook}}
	if len(hooks.DeepCopy().PostTeardown) != 1 {
		t.Fatal("HooksSpec not deep-copied")
	}

	pvcOverride := &PVCVolumeOverride{
		StorageClassName: strPtr("fast"),
		Size:             "1Gi",
		AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
	}
	if pvcOverride.DeepCopy().StorageClassName == pvcOverride.StorageClassName {
		t.Fatal("PVCVolumeOverride not deep-copied")
	}

	vo := &VolumeOverride{
		Name:          "data",
		Mode:          VolumeOverrideEmptyDir,
		EmptyDir:      &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory},
		PVC:           pvcOverride,
		ConfigMapName: "cm",
		SecretName:    "sec",
		VolumeSource:  &corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
	}
	if vo.DeepCopy().PVC == pvcOverride {
		t.Fatal("VolumeOverride not deep-copied")
	}

	res := &ResourceSpec{
		Name:     "bus",
		From:     &ResourceSource{Kind: "StatefulSet", Name: "kafka"},
		Params:   map[string]string{"replicas": "1"},
		Env:      map[string]string{"KAFKA_BROKERS": "address"},
		Services: []string{"api"},
		Enabled:  boolPtr(true),
	}
	resCopy := res.DeepCopy()
	resCopy.From.Name, resCopy.Params["replicas"], resCopy.Env["KAFKA_BROKERS"], resCopy.Services[0], *resCopy.Enabled = "x", "x", "x", "x", false
	if res.From.Name != "kafka" || res.Params["replicas"] != "1" || res.Env["KAFKA_BROKERS"] != "address" || res.Services[0] != "api" || !*res.Enabled {
		t.Fatal("ResourceSpec not deep-copied")
	}

	class := &ResourceClass{Spec: ResourceClassSpec{
		Params:  map[string]ResourceParam{"size": {Default: strPtr("1Gi")}},
		Objects: []runtime.RawExtension{{Raw: []byte(`{"kind":"Service"}`)}},
		Create:  hook,
	}}
	classCopy := class.DeepCopy()
	*classCopy.Spec.Params["size"].Default, classCopy.Spec.Objects[0].Raw[0], classCopy.Spec.Create.Command[0] = "x", 'x', "x"
	if *class.Spec.Params["size"].Default != "1Gi" || class.Spec.Objects[0].Raw[0] != '{' || hook.Command[0] != "sh" {
		t.Fatal("ResourceClass not deep-copied")
	}

	routing := &RoutingSpec{
		Mode:               RoutingModeBoth,
		RandomHeaderValue:  boolPtr(true),
		ExtraHTTPRouteRefs: []string{"extra-rt"},
		UnifiedSubdomain:   boolPtr(true),
	}
	if len(routing.DeepCopy().ExtraHTTPRouteRefs) != 1 {
		t.Fatal("RoutingSpec not deep-copied")
	}

	svcOverride := &ServiceOverride{
		TargetService:        "api",
		Image:                "img:1",
		Containers:           []ContainerOverride{*co},
		UpdateInitContainers: boolPtr(true),
		EnvOverrides:         []EnvVarOverride{*ev},
		VolumeOverrides:      []VolumeOverride{*vo},
		ConfigMapOverrides:   []ConfigMapOverride{*cm},
		Resources:            resReq,
	}
	if len(svcOverride.DeepCopy().Containers) != 1 {
		t.Fatal("ServiceOverride not deep-copied")
	}

	cond := &PreviewCondition{Type: "Ready", Status: "True", LastTransitionTime: now}
	if cond.DeepCopy().Type != "Ready" {
		t.Fatal("PreviewCondition not deep-copied")
	}

	svcStatus := &ServiceStatus{TargetService: "api", Ready: true}
	if !svcStatus.DeepCopy().Ready {
		t.Fatal("ServiceStatus not deep-copied")
	}

	pe := &PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
		Spec: PreviewEnvironmentSpec{
			BaseNamespace:         "staging",
			Services:              []ServiceOverride{*svcOverride},
			Routing:               routing,
			Resources:             []ResourceSpec{*res},
			Hooks:                 hooks,
			EnvOverrides:          []EnvVarOverride{*ev},
			VolumeOverrides:       []VolumeOverride{*vo},
			ConfigMapOverrides:    []ConfigMapOverride{*cm},
			ExcludePodAnnotations: []string{"vault.hashicorp.com/*"},
			CloneNetworkPolicies:  boolPtr(true),
			ContainerResources:    resReq,
		},
		Status: PreviewEnvironmentStatus{
			Phase:          PhaseReady,
			Resources:      []ResourceStatus{{Name: "bus", Objects: []ResourceObject{{Kind: "Service", Name: "bus-pr-1"}}, Delete: hook}},
			LastDeployedAt: &now,
			LastActiveAt:   &now,
			HookOutputKeys: []string{"OUT"},
			CompletedHooks: []string{"h"},
			Services:       []ServiceStatus{*svcStatus},
			Conditions:     []PreviewCondition{*cond},
		},
	}
	if pe.DeepCopyObject() == nil || pe.Spec.DeepCopy() == nil || pe.Status.DeepCopy() == nil {
		t.Fatal("PreviewEnvironment DeepCopy failed")
	}
	peList := &PreviewEnvironmentList{Items: []PreviewEnvironment{*pe}}
	if peList.DeepCopyObject() == nil {
		t.Fatal("PreviewEnvironmentList DeepCopyObject failed")
	}

	ps := &KladosPolicySpec{
		AllowedImageRegistries: []string{"ghcr.io/"},
		AllowedServices:        []string{"api"},
		DeniedServices:         []string{"iam"},
		AllowCrossNamespace:    boolPtr(false),
		AllowedResources:       []string{"redis"},
	}
	if ps.DeepCopy().AllowCrossNamespace == ps.AllowCrossNamespace {
		t.Fatal("KladosPolicySpec not deep-copied")
	}
	pol := &KladosPolicy{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "staging"}, Spec: *ps}
	if pol.DeepCopyObject() == nil {
		t.Fatal("KladosPolicy DeepCopyObject failed")
	}
	polList := &KladosPolicyList{Items: []KladosPolicy{*pol}}
	if polList.DeepCopyObject() == nil {
		t.Fatal("KladosPolicyList DeepCopyObject failed")
	}
	cpol := &KladosClusterPolicy{ObjectMeta: metav1.ObjectMeta{Name: "cp"}, Spec: *ps}
	if cpol.DeepCopyObject() == nil {
		t.Fatal("KladosClusterPolicy DeepCopyObject failed")
	}
	cpolList := &KladosClusterPolicyList{Items: []KladosClusterPolicy{*cpol}}
	if cpolList.DeepCopyObject() == nil {
		t.Fatal("KladosClusterPolicyList DeepCopyObject failed")
	}

	spw := &ServiceProfileWorkload{
		TargetService:        "api",
		Containers:           []ContainerOverride{*co},
		UpdateInitContainers: boolPtr(true),
		EnvOverrides:         []EnvVarOverride{*ev},
		VolumeOverrides:      []VolumeOverride{*vo},
		ConfigMapOverrides:   []ConfigMapOverride{*cm},
		Resources:            resReq,
	}
	if spw.DeepCopy().Resources == resReq {
		t.Fatal("ServiceProfileWorkload not deep-copied")
	}
	sps := &ServiceProfileSpec{
		Cloneable:              boolPtr(true),
		LockOverrides:          boolPtr(true),
		AllowedImageRegistries: []string{"ghcr.io/"},
		Workloads:              []ServiceProfileWorkload{*spw},
		Resources:              []ResourceSpec{*res},
		Hooks:                  hooks,
	}
	if &sps.DeepCopy().Resources[0] == &sps.Resources[0] {
		t.Fatal("ServiceProfileSpec not deep-copied")
	}
	sp := &ServiceProfile{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "staging"}, Spec: *sps}
	if sp.DeepCopyObject() == nil {
		t.Fatal("ServiceProfile DeepCopyObject failed")
	}
	spList := &ServiceProfileList{Items: []ServiceProfile{*sp}}
	if spList.DeepCopyObject() == nil {
		t.Fatal("ServiceProfileList DeepCopyObject failed")
	}
}

func TestHelperMethods(t *testing.T) {
	if (ServiceOverride{TargetService: "api"}).EffectiveServiceName() != "api" {
		t.Fatal("expected TargetService fallback")
	}
	if (ServiceOverride{TargetService: "api", ServiceName: "api-svc"}).EffectiveServiceName() != "api-svc" {
		t.Fatal("expected explicit ServiceName")
	}

	pe := &PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-9", Annotations: map[string]string{"klados.io/header-token": "tok-abc"}},
		Spec:       PreviewEnvironmentSpec{TargetService: "api", Image: "img:1"},
	}
	if pe.EffectiveHeaderValue() != "tok-abc" {
		t.Fatalf("expected annotation token, got %q", pe.EffectiveHeaderValue())
	}
	if pe.PreviewWorkloadName() != "api-pr-9" {
		t.Fatalf("PreviewWorkloadName = %q", pe.PreviewWorkloadName())
	}
	peNoTarget := &PreviewEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "pr-empty"}}
	if len(peNoTarget.EffectiveServices()) != 0 {
		t.Fatal("expected 0 EffectiveServices")
	}
	if peNoTarget.PreviewWorkloadName() != "-pr-empty" {
		t.Fatalf("expected -pr-empty, got %q", peNoTarget.PreviewWorkloadName())
	}
}
