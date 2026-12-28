package controller

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8slabels "k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

var volumeSnapshotGVK = schema.GroupVersionKind{Group: "snapshot.storage.k8s.io", Version: "v1", Kind: "VolumeSnapshot"}

func optionalParam(def string) previewv1alpha1.ResourceParam {
	return previewv1alpha1.ResourceParam{Default: &def}
}

// planWorkloadCopy copies a StatefulSet or Deployment with its Services and volumes under new names. The copy
// has none of the labels of the original, so no Service or controller of the baseline selects its pods.
func (e *resourceEngine) planWorkloadCopy(ctx context.Context, r resolvedResource, base vars) (*resourcePlan, error) {
	params, err := renderParams(r, map[string]previewv1alpha1.ResourceParam{
		"replicas":      optionalParam(""),
		"snapshotClass": optionalParam(""),
		"egress":        optionalParam("preview"),
		"isDatabase":    optionalParam("false"),
	}, base)
	if err != nil {
		return nil, err
	}
	egress := params["Param.egress"].text
	if egress != "preview" && egress != "any" {
		return nil, fmt.Errorf("param %q must be preview or any", "egress")
	}
	ns, source, name := e.namespace(), r.From.Name, base["Name"].text
	bw, err := fetchBaselineWorkload(ctx, e.Client, ns, previewv1alpha1.ServiceOverride{TargetService: source, WorkloadKind: previewv1alpha1.WorkloadKind(r.From.Kind)})
	if err != nil {
		return nil, err
	}
	profile := &previewv1alpha1.ServiceProfile{}
	if err := e.Get(ctx, types.NamespacedName{Namespace: ns, Name: source}, profile); err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get ServiceProfile %s: %w", source, err)
	}
	if bw.isUnsafeToClone() || !profile.Spec.IsCloneable() {
		return nil, fmt.Errorf("%s %s is marked unsafe to clone", bw.Kind, source)
	}
	meta, replicas, strategy := metav1.ObjectMeta{}, int32(1), appsv1.DeploymentStrategy{}
	if bw.StatefulSet != nil {
		meta, replicas = bw.StatefulSet.ObjectMeta, replicasOf(bw.StatefulSet.Spec.Replicas)
	} else {
		meta, replicas, strategy = bw.Deployment.ObjectMeta, replicasOf(bw.Deployment.Spec.Replicas), bw.Deployment.Spec.Strategy
	}
	if meta.Labels["app.kubernetes.io/managed-by"] == "klados" {
		return nil, fmt.Errorf("%s %s belongs to a preview", bw.Kind, source)
	}
	replicas = max(replicas, 1)
	if raw := params["Param.replicas"].text; raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || n < 1 {
			return nil, fmt.Errorf("param %q must be a positive number", "replicas")
		}
		replicas = int32(n)
	}

	plan := &resourcePlan{asIs: true, networkPolicy: true, previewOnlyEgress: egress == "preview", hosts: map[string]string{}}
	add := func(objs ...runtime.Object) error {
		for _, obj := range objs {
			u, err := toUnstructured(obj)
			if err != nil {
				return err
			}
			plan.objects = append(plan.objects, u)
		}
		return nil
	}

	// Services.
	governing := ""
	if bw.StatefulSet != nil {
		governing = bw.StatefulSet.Spec.ServiceName
	}
	services := &corev1.ServiceList{}
	if err := e.List(ctx, services, client.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list Services: %w", err)
	}
	selector := map[string]string{"klados.io/environment": e.preview.Name, LabelResource: r.Name}
	self := selfReferences{workload: source, copyName: name, namespace: ns, services: map[string]string{}}
	if governing != "" {
		self.services[governing] = copiedName(governing, source, name)
	}
	var copies []*corev1.Service
	for i := range services.Items {
		svc := &services.Items[i]
		selects := len(svc.Spec.Selector) > 0 && k8slabels.SelectorFromSet(svc.Spec.Selector).Matches(k8slabels.Set(bw.Template.Labels))
		if svc.Labels["app.kubernetes.io/managed-by"] == "klados" || (svc.Name != governing && !selects) {
			continue
		}
		cp := &corev1.Service{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
			ObjectMeta: metav1.ObjectMeta{Name: copiedName(svc.Name, source, name)},
			Spec:       corev1.ServiceSpec{Selector: selector, PublishNotReadyAddresses: svc.Spec.PublishNotReadyAddresses},
		}
		if svc.Spec.ClusterIP == corev1.ClusterIPNone {
			cp.Spec.ClusterIP = corev1.ClusterIPNone
		}
		for _, p := range svc.Spec.Ports {
			cp.Spec.Ports = append(cp.Spec.Ports, corev1.ServicePort{Name: p.Name, Protocol: p.Protocol, Port: p.Port, TargetPort: p.TargetPort, AppProtocol: p.AppProtocol})
		}
		self.services[svc.Name] = cp.Name
		plan.hosts[svc.Name] = cp.Name
		copies = append(copies, cp)
	}
	// Clients use the Service that balances over the pods, and the one named like the workload first.
	slices.SortStableFunc(copies, func(a, b *corev1.Service) int {
		rank := func(s *corev1.Service) int {
			n := 0
			if s.Spec.ClusterIP == corev1.ClusterIPNone {
				n += 2
			}
			if s.Name != name {
				n++
			}
			return n
		}
		return rank(a) - rank(b)
	})

	// Pod template.
	template := *bw.Template.DeepCopy()
	template.ObjectMeta = metav1.ObjectMeta{Annotations: filterPodAnnotations(template.Annotations, e.preview.Spec.ExcludePodAnnotations)}
	template.Spec.TopologySpreadConstraints = nil
	if a := template.Spec.Affinity; a != nil {
		a.PodAffinity, a.PodAntiAffinity = nil, nil // they select pods by the labels of the original
	}
	if err := e.rewriteSelfReferences(ctx, &template.Spec, self, name, add); err != nil {
		return nil, err
	}

	// Volumes.
	snapshotClass := params["Param.snapshotClass"].text
	for i := range template.Spec.Volumes {
		claim := template.Spec.Volumes[i].PersistentVolumeClaim
		if claim == nil {
			continue
		}
		plan.sleep = true
		claimName := safeResourceName(name, template.Spec.Volumes[i].Name)
		if err := e.planVolume(ctx, plan, claim.ClaimName, claimName, r.Data, snapshotClass); err != nil {
			return nil, err
		}
		claim.ClaimName = claimName
	}
	var claims []corev1.PersistentVolumeClaim
	if bw.StatefulSet != nil {
		for _, t := range bw.StatefulSet.Spec.VolumeClaimTemplates {
			plan.sleep = true
			claims = append(claims, corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: t.Name}, Spec: emptyClaimSpec(t.Spec)})
			if r.Data != previewv1alpha1.ResourceDataSnapshot {
				continue
			}
			for i := range replicas {
				// The StatefulSet adopts volumes with these names instead of making empty ones.
				if err := e.planVolume(ctx, plan, fmt.Sprintf("%s-%s-%d", t.Name, source, i), fmt.Sprintf("%s-%s-%d", t.Name, name, i), r.Data, snapshotClass); err != nil {
					return nil, err
				}
			}
		}
	}
	if r.Data == previewv1alpha1.ResourceDataSnapshot && !plan.sleep {
		return nil, fmt.Errorf("%s %s has no volumes to take a snapshot of", bw.Kind, source)
	}
	if plan.waiting != "" {
		return plan, nil // no pod may start before its data is there
	}

	for _, svc := range copies {
		if err := add(svc); err != nil {
			return nil, err
		}
	}
	if bw.StatefulSet != nil {
		err = add(&appsv1.StatefulSet{
			TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "StatefulSet"},
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: appsv1.StatefulSetSpec{
				Replicas:             &replicas,
				ServiceName:          self.services[governing],
				PodManagementPolicy:  bw.StatefulSet.Spec.PodManagementPolicy,
				Selector:             &metav1.LabelSelector{MatchLabels: selector},
				Template:             template,
				VolumeClaimTemplates: claims,
			},
		})
	} else {
		if plan.sleep {
			strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType} // two pods may not share the volume
		}
		err = add(&appsv1.Deployment{
			TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Strategy: strategy,
				Selector: &metav1.LabelSelector{MatchLabels: selector},
				Template: template,
			},
		})
	}
	if err != nil {
		return nil, err
	}

	plan.outputs = func(map[string]string) (map[string]value, error) {
		out := map[string]value{}
		if len(copies) > 0 && len(copies[0].Spec.Ports) > 0 {
			svc := copies[0]
			host, port := svc.Name+"."+ns+".svc", strconv.Itoa(int(svc.Spec.Ports[0].Port))
			out["host"], out["port"], out["address"] = value{text: host}, value{text: port}, value{text: host + ":" + port}
			for _, p := range svc.Spec.Ports {
				if p.Name != "" {
					out["port-"+p.Name] = value{text: strconv.Itoa(int(p.Port))}
				}
			}
		}
		return out, nil
	}
	return plan, nil
}

// copiedName names the copy of a Service after the copy of its workload.
func copiedName(service, workload, copyName string) string {
	if service == workload {
		return copyName
	}
	if suffix, ok := strings.CutPrefix(service, workload+"-"); ok {
		return safeResourceName(copyName, suffix)
	}
	return safeResourceName(copyName, service)
}

// emptyClaimSpec keeps the size and class of a volume, but not what it holds.
func emptyClaimSpec(spec corev1.PersistentVolumeClaimSpec) corev1.PersistentVolumeClaimSpec {
	return corev1.PersistentVolumeClaimSpec{
		AccessModes:      spec.AccessModes,
		StorageClassName: spec.StorageClassName,
		VolumeMode:       spec.VolumeMode,
		Resources:        corev1.VolumeResourceRequirements{Requests: spec.Resources.Requests},
	}
}

// planVolume plans a new volume like an existing one: empty, or restored from a snapshot of it.
func (e *resourceEngine) planVolume(ctx context.Context, plan *resourcePlan, source, name string, data previewv1alpha1.ResourceData, snapshotClass string) error {
	src := &corev1.PersistentVolumeClaim{}
	if err := e.Get(ctx, types.NamespacedName{Namespace: e.namespace(), Name: source}, src); err != nil {
		return fmt.Errorf("get volume %s: %w", source, err)
	}
	claim := &corev1.PersistentVolumeClaim{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       emptyClaimSpec(*src.Spec.DeepCopy()),
	}
	if data == previewv1alpha1.ResourceDataSnapshot {
		ready, size, err := e.planSnapshot(ctx, plan, source, name, snapshotClass)
		if err != nil || !ready {
			return err
		}
		group := volumeSnapshotGVK.Group
		claim.Spec.DataSource = &corev1.TypedLocalObjectReference{APIGroup: &group, Kind: volumeSnapshotGVK.Kind, Name: name}
		// The new volume must not be smaller than the snapshot.
		for _, s := range []resource.Quantity{size, src.Status.Capacity[corev1.ResourceStorage]} {
			if s.Cmp(claim.Spec.Resources.Requests[corev1.ResourceStorage]) > 0 {
				claim.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: s}
			}
		}
	}
	obj, err := toUnstructured(claim)
	if err != nil {
		return err
	}
	plan.objects = append(plan.objects, obj)
	return nil
}

// planSnapshot plans a snapshot of a volume and reports whether it is ready, and its size.
func (e *resourceEngine) planSnapshot(ctx context.Context, plan *resourcePlan, volume, name, class string) (bool, resource.Quantity, error) {
	snapshot := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"source": map[string]any{"persistentVolumeClaimName": volume}},
	}}
	snapshot.SetGroupVersionKind(volumeSnapshotGVK)
	snapshot.SetName(name)
	if class != "" {
		_ = unstructured.SetNestedField(snapshot.Object, class, "spec", "volumeSnapshotClassName")
	}
	plan.objects = append(plan.objects, snapshot)

	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(volumeSnapshotGVK)
	if err := e.reader.Get(ctx, types.NamespacedName{Namespace: e.namespace(), Name: name}, live); err != nil && !apierrors.IsNotFound(err) {
		return false, resource.Quantity{}, fmt.Errorf("get VolumeSnapshot %s: %w", name, err)
	}
	if ready, _, _ := unstructured.NestedBool(live.Object, "status", "readyToUse"); !ready {
		msg := "Waiting for the snapshot of volume " + volume
		if problem, _, _ := unstructured.NestedString(live.Object, "status", "error", "message"); problem != "" {
			msg += ": " + problem
		}
		if plan.waiting != "" {
			msg = plan.waiting + "; " + msg
		}
		plan.waiting = msg
		return false, resource.Quantity{}, nil
	}
	size := resource.Quantity{}
	if raw, _, _ := unstructured.NestedString(live.Object, "status", "restoreSize"); raw != "" {
		size, _ = resource.ParseQuantity(raw) // only a hint; the request of the original still applies
	}
	return true, size, nil
}

// rewriteSelfReferences points everything in the pod that names its own pods or Services at the copy. A
// member of a cluster would join the original otherwise. ConfigMaps and Secrets that change are copied.
func (e *resourceEngine) rewriteSelfReferences(ctx context.Context, pod *corev1.PodSpec, self selfReferences, name string, add func(...runtime.Object) error) error {
	configMaps, secrets := podReferences(pod)
	renamed := map[string]string{}
	for _, ref := range configMaps {
		src := &corev1.ConfigMap{}
		if err := e.Get(ctx, types.NamespacedName{Namespace: e.namespace(), Name: ref}, src); apierrors.IsNotFound(err) {
			continue // optional, or the pod reports it
		} else if err != nil {
			return fmt.Errorf("get ConfigMap %s: %w", ref, err)
		}
		data := make(map[string]string, len(src.Data))
		for k, v := range src.Data {
			data[k] = self.rewrite(v)
		}
		if maps.Equal(data, src.Data) {
			continue
		}
		renamed[ref] = safeResourceName(name, ref)
		if err := add(&corev1.ConfigMap{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{Name: renamed[ref]},
			Data:       data, BinaryData: src.BinaryData,
		}); err != nil {
			return err
		}
	}
	rewireConfigMapReferences(pod, renamed)

	renamed = map[string]string{}
	for _, ref := range secrets {
		src := &corev1.Secret{}
		if err := e.Get(ctx, types.NamespacedName{Namespace: e.namespace(), Name: ref}, src); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return fmt.Errorf("get Secret %s: %w", ref, err)
		}
		data, changed := make(map[string][]byte, len(src.Data)), false
		for k, v := range src.Data {
			data[k] = []byte(self.rewrite(string(v)))
			changed = changed || string(data[k]) != string(v)
		}
		if !changed {
			continue
		}
		renamed[ref] = safeResourceName(resourceSecretPrefix+name, ref)
		if err := add(&corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: renamed[ref]},
			Type:       src.Type, Data: data,
		}); err != nil {
			return err
		}
	}
	rewireSecretReferences(pod, renamed)

	for _, containers := range [][]corev1.Container{pod.Containers, pod.InitContainers} {
		for i := range containers {
			c := &containers[i]
			for j := range c.Env {
				c.Env[j].Value = self.rewrite(c.Env[j].Value)
			}
			for j := range c.Command {
				c.Command[j] = self.rewrite(c.Command[j])
			}
			for j := range c.Args {
				c.Args[j] = self.rewrite(c.Args[j])
			}
		}
	}
	return nil
}

// podReferences returns the ConfigMaps and Secrets that a pod uses.
func podReferences(pod *corev1.PodSpec) (configMaps, secrets []string) {
	configMap := func(name string) { configMaps = append(configMaps, name) }
	secret := func(name string) { secrets = append(secrets, name) }
	for _, vol := range pod.Volumes {
		if vol.ConfigMap != nil {
			configMap(vol.ConfigMap.Name)
		}
		if vol.Secret != nil {
			secret(vol.Secret.SecretName)
		}
		if vol.Projected != nil {
			for _, src := range vol.Projected.Sources {
				if src.ConfigMap != nil {
					configMap(src.ConfigMap.Name)
				}
				if src.Secret != nil {
					secret(src.Secret.Name)
				}
			}
		}
	}
	for _, c := range slices.Concat(pod.Containers, pod.InitContainers) {
		for _, from := range c.EnvFrom {
			if from.ConfigMapRef != nil {
				configMap(from.ConfigMapRef.Name)
			}
			if from.SecretRef != nil {
				secret(from.SecretRef.Name)
			}
		}
		for _, env := range c.Env {
			if env.ValueFrom == nil {
				continue
			}
			if ref := env.ValueFrom.ConfigMapKeyRef; ref != nil {
				configMap(ref.Name)
			}
			if ref := env.ValueFrom.SecretKeyRef; ref != nil {
				secret(ref.Name)
			}
		}
	}
	slices.Sort(configMaps)
	slices.Sort(secrets)
	return slices.Compact(configMaps), slices.Compact(secrets)
}

// selfReferences finds the places where a workload names its own pods and Services.
type selfReferences struct {
	workload, copyName, namespace string
	services                      map[string]string // Service of the original -> Service of the copy
}

// rewrite replaces pod names such as kafka-0 and kafka-${i}, and Service names where they are clearly a host:
// before a port or the namespace, after a pod name, or in a URL. A bare "kafka" can also be a path or a
// user, so it stays.
func (s selfReferences) rewrite(text string) string {
	const before, after = `(^|[^A-Za-z0-9_-])`, `($|[^A-Za-z0-9_-])`
	workload, copyName := regexp.QuoteMeta(s.workload), strings.ReplaceAll(s.copyName, "$", "$$")
	replace := func(pattern, with string) {
		re := regexp.MustCompile(pattern)
		// Twice, because neighbours such as "a:1,a:2" share the character between them.
		text = re.ReplaceAllString(re.ReplaceAllString(text, with), with)
	}
	replace(before+workload+`-([0-9]+)`+after, `${1}`+copyName+`-${2}${3}`)
	replace(before+workload+`-(\$[A-Za-z0-9_{(])`, `${1}`+copyName+`-${2}`)

	// Longest first, so that "kafka" does not match inside "kafka.kafka-headless".
	names := slices.SortedFunc(maps.Keys(s.services), func(a, b string) int { return len(b) - len(a) })
	for _, old := range names {
		to, q := s.services[old], regexp.QuoteMeta(old)
		if strings.HasPrefix(old, s.workload+"-") {
			replace(before+q+after, `${1}`+to+`${2}`) // a name like kafka-headless is nothing but the Service
			continue
		}
		// Not after a slash: apache/kafka:3.9 is an image. URLs are below.
		replace(`(^|[^A-Za-z0-9_/-])`+q+`(:[0-9]|\.`+regexp.QuoteMeta(s.namespace)+after+`)`, `${1}`+to+`${2}`)
		replace(`([})]|\$[A-Za-z0-9_]+|`+regexp.QuoteMeta(s.copyName)+`-[0-9]+)\.`+q+after, `${1}.`+to+`${2}`)
		replace(`(://(?:[^/@\s"']*@)?)`+q+after, `${1}`+to+`${2}`)
	}
	return text
}
