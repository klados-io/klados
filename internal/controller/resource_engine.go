package controller

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
	"github.com/klados-io/klados/internal/poddefaults"
)

const (
	// LabelResource names the resource that an object belongs to. The code for services leaves every object
	// with this label alone.
	LabelResource = "klados.io/resource"
	// AnnotationReadyCondition on an object of a ResourceClass names the status condition to wait for.
	// Klados knows by itself when Deployments and StatefulSets are ready.
	AnnotationReadyCondition = "klados.io/ready-condition"
	// AnnotationReplicas remembers the replicas of a workload that sleeps.
	AnnotationReplicas = "klados.io/replicas"

	resourceFieldOwner = client.FieldOwner("klados")
)

// resourceEngine creates, updates and deletes the resources of one preview. It treats all kinds of
// resources alike: a ResourceClass or a copy only says what the objects are (see resourcePlan).
type resourceEngine struct {
	client.Client
	reader     client.Reader // reads past the cache
	scheme     *runtime.Scheme
	defaults   *poddefaults.Config
	now        func() time.Time
	preview    *previewv1alpha1.PreviewEnvironment
	checkImage func(image string) error
	warn       func(reason, message string)
	// persist saves the status. Klados records every object there before it creates it.
	persist func(ctx context.Context) error
	// podSecrets are the baseline Secrets that the services of the preview use.
	podSecrets map[string]struct{}
	asleep     bool
	// wakeExpired stops waiting for workloads that sleep, so that a broken one cannot block deletion.
	wakeExpired bool
}

// resourceResults are the outputs of all resources that are ready.
type resourceResults struct {
	vars     vars                         // "Resource.<name>.<output>"
	env      map[string]map[string]string // default env by resource
	replaces map[string]string
	hosts    map[string]string
	waiting  []string
}

func (e *resourceEngine) namespace() string { return e.preview.Spec.BaseNamespace }

func (e *resourceEngine) labels(resource string) map[string]string {
	l := previewEnvLabels(e.preview.Name)
	l[LabelResource] = resource
	return l
}

func (e *resourceEngine) status(name string) *previewv1alpha1.ResourceStatus {
	for i := range e.preview.Status.Resources {
		if e.preview.Status.Resources[i].Name == name {
			return &e.preview.Status.Resources[i]
		}
	}
	return nil
}

// reconcile brings the resources of the preview in line with the spec. Resources that do not depend on each
// other start at the same time.
func (e *resourceEngine) reconcile(ctx context.Context, resources []resolvedResource) (*resourceResults, error) {
	ordered, err := sortResources(resources)
	if err != nil {
		return nil, err
	}
	res := &resourceResults{vars: vars{}, env: map[string]map[string]string{}, replaces: map[string]string{}, hosts: map[string]string{}}

	// Delete what is gone from the spec or is now made from something else.
	wanted := make(map[string]string, len(ordered))
	for _, r := range ordered {
		wanted[r.Name] = r.Type()
	}
	for _, st := range slices.Clone(e.preview.Status.Resources) {
		if wanted[st.Name] == st.Type {
			continue
		}
		if msg, err := e.deleteResource(ctx, st.Name); err != nil {
			return nil, fmt.Errorf("delete resource %q: %w", st.Name, err)
		} else if msg != "" {
			res.waiting = append(res.waiting, fmt.Sprintf("%s: %s", st.Name, msg))
		}
	}

	ready := map[string]bool{}
	for _, r := range ordered {
		if st := e.status(r.Name); st == nil {
			e.preview.Status.Resources = append(e.preview.Status.Resources, previewv1alpha1.ResourceStatus{Name: r.Name, Type: r.Type()})
		} else if st.Type != r.Type() {
			continue // the old one is still being deleted
		}
		st := e.status(r.Name)
		msg := ""
		for _, dep := range resourceReferences(r) {
			if !ready[dep] {
				msg = "Waiting for resource " + dep
			}
		}
		if msg == "" {
			if msg, err = e.reconcileOne(ctx, r, res); err != nil {
				st.Ready, st.Message = false, err.Error()
				return nil, fmt.Errorf("resource %q: %w", r.Name, err)
			}
			if msg != "" {
				msg += e.podProblem(ctx, r.Name)
			}
		}
		st.Ready, st.Message = msg == "", msg
		ready[r.Name] = st.Ready
		if msg != "" {
			res.waiting = append(res.waiting, fmt.Sprintf("%s: %s", r.Name, msg))
		}
	}
	return res, nil
}

// reconcileOne returns what the resource waits for, or an empty string when it is ready.
func (e *resourceEngine) reconcileOne(ctx context.Context, r resolvedResource, res *resourceResults) (string, error) {
	base := vars{
		"PreviewName":   {text: e.preview.Name},
		"BaseNamespace": {text: e.namespace()},
		"Name":          {text: resourceObjectName(r.Name, e.preview.Name)},
		"Host":          {text: resourceObjectName(r.Name, e.preview.Name) + "." + e.namespace() + ".svc"},
		"SecretName":    {text: resourceSecretName(r.Name, e.preview.Name)},
	}
	maps.Copy(base, res.vars)
	plan, err := e.plan(ctx, r, base)
	if err != nil {
		return "", err
	}
	if err := e.complete(r, plan); err != nil {
		return "", err
	}

	// Record the objects before creating them, so that nothing can be left behind.
	st := e.status(r.Name)
	refs := make([]previewv1alpha1.ResourceObject, 0, len(plan.objects))
	for _, obj := range plan.objects {
		refs = append(refs, objectRef(obj))
	}
	var stale []previewv1alpha1.ResourceObject
	for _, ref := range st.Objects {
		if !slices.Contains(refs, ref) {
			stale = append(stale, ref)
		}
	}
	if all := append(slices.Clone(refs), stale...); len(all) != len(st.Objects) {
		st.Objects = all
		if err := e.persist(ctx); err != nil {
			return "", err
		}
	}

	var waiting []string
	for _, obj := range plan.objects {
		msg, err := e.apply(ctx, r, plan, obj)
		if err != nil {
			return "", err
		}
		if msg != "" {
			waiting = append(waiting, msg)
		}
	}
	if plan.waiting != "" {
		waiting = append(waiting, plan.waiting)
	} else {
		for _, ref := range stale {
			if err := e.deleteObject(ctx, r.Name, ref); err != nil {
				return "", err
			}
		}
		st.Objects = refs
	}
	if len(waiting) > 0 {
		return strings.Join(waiting, "; "), nil
	}

	jobOutputs := map[string]string{}
	for k, v := range plan.secret {
		if key, ok := strings.CutPrefix(k, jobOutputPrefix); ok {
			jobOutputs[key] = string(v)
		}
	}
	// From here on there may be something to undo.
	undo := st.Delete
	if st.Delete = plan.delete; plan.delete != nil && undo == nil {
		if err := e.persist(ctx); err != nil {
			return "", err
		}
	}
	outputs, err := plan.outputs(jobOutputs)
	if plan.create != nil && (!st.Created || err != nil) {
		if plan.prepare != nil {
			if msg, err := e.runPrepare(ctx, *plan.prepare); err != nil || msg != "" {
				return msg, err
			}
		}
		done, fresh, jobErr := e.runJob(ctx, r.Name, "create", *plan.create)
		if jobErr != nil {
			return "", jobErr
		}
		if !done {
			return "Waiting for the create Job", nil
		}
		for k, v := range fresh {
			jobOutputs[k] = v
			plan.secret[jobOutputPrefix+k] = []byte(v)
		}
		secret := e.secretObject(r.Name, plan.secret)
		e.own(r.Name, secret)
		if _, err := e.apply(ctx, r, plan, secret); err != nil {
			return "", err
		}
		if outputs, err = plan.outputs(jobOutputs); err != nil {
			return "", err // the Job runs again when Kubernetes has removed the old one
		}
		st.Created = true
	}
	if err != nil {
		return "", err
	}
	for name, val := range map[string]value{"host": base["Host"], "secretName": base["SecretName"]} {
		if _, ok := outputs[name]; !ok {
			outputs[name] = val
		}
	}
	for name, val := range outputs {
		res.vars["Resource."+r.Name+"."+name] = val
	}
	res.env[r.Name] = plan.env
	maps.Copy(res.replaces, plan.replaces)
	maps.Copy(res.hosts, plan.hosts)
	return "", nil
}

func (e *resourceEngine) plan(ctx context.Context, r resolvedResource, base vars) (*resourcePlan, error) {
	if r.From == nil {
		return e.planClass(ctx, r, base)
	}
	switch r.From.Kind {
	case "StatefulSet", "Deployment":
		return e.planWorkloadCopy(ctx, r, base)
	case "Cluster":
		return e.planClusterCopy(ctx, r, base)
	case "SecretStore", "ClusterSecretStore":
		return e.planSecretStoreCopy(ctx, r, base)
	}
	return nil, fmt.Errorf("cannot copy a %s (supported: StatefulSet, Deployment, Cluster, SecretStore, ClusterSecretStore)", r.From.Kind)
}

func objectRef(obj *unstructured.Unstructured) previewv1alpha1.ResourceObject {
	return previewv1alpha1.ResourceObject{APIVersion: obj.GetAPIVersion(), Kind: obj.GetKind(), Name: obj.GetName()}
}

func (e *resourceEngine) secretObject(resource string, data map[string][]byte) *unstructured.Unstructured {
	encoded := make(map[string]any, len(data))
	sec, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&corev1.Secret{Data: data}) // encodes the values
	if d, ok := sec["data"].(map[string]any); ok {
		encoded = d
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": resourceSecretName(resource, e.preview.Name)},
		"data":       encoded,
	}}
}

// own puts an object into the namespace of the preview's objects and marks who it belongs to.
func (e *resourceEngine) own(resource string, obj *unstructured.Unstructured) {
	obj.SetNamespace(e.namespace())
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, e.labels(resource))
	obj.SetLabels(labels)
	setOwnerRefIfSameNamespace(e.preview, obj, e.scheme)
}

// complete adds what every resource needs to the objects of a plan: the Secret with generated values,
// ownership, pod defaults and a NetworkPolicy.
func (e *resourceEngine) complete(r resolvedResource, plan *resourcePlan) error {
	if plan.secret != nil {
		plan.objects = append([]*unstructured.Unstructured{e.secretObject(r.Name, plan.secret)}, plan.objects...)
	}
	hasPods := false
	for _, obj := range plan.objects {
		if obj.GetName() == "" || obj.GetKind() == "" || obj.GetAPIVersion() == "" {
			return fmt.Errorf("an object has no apiVersion, kind or metadata.name")
		}
		if obj.GetKind() == "Job" {
			return fmt.Errorf("a Job runs once and cannot be updated; use create or delete instead of objects")
		}
		namespaced, err := e.IsObjectNamespaced(obj)
		if meta.IsNoMatchError(err) {
			return fmt.Errorf("the cluster has no %s in %s", obj.GetKind(), obj.GetAPIVersion())
		} else if err != nil {
			return fmt.Errorf("look up %s: %w", obj.GetKind(), err)
		}
		if !namespaced {
			return fmt.Errorf("%s %s is cluster-scoped; a preview can only have namespaced objects", obj.GetKind(), obj.GetName())
		}
		e.own(r.Name, obj)
		if _, ok, _ := unstructured.NestedMap(obj.Object, "spec", "template", "spec"); ok && isBuiltinWorkload(obj) {
			hasPods = true
			if err := e.completePodTemplate(r.Name, obj, plan.asIs); err != nil {
				return err
			}
		}
	}
	if plan.networkPolicy && hasPods {
		np, err := e.networkPolicy(r.Name, plan)
		if err != nil {
			return err
		}
		plan.objects = append(plan.objects, np)
	}
	return nil
}

func isBuiltinWorkload(obj *unstructured.Unstructured) bool {
	return obj.GroupVersionKind().Group == "apps" && (obj.GetKind() == "Deployment" || obj.GetKind() == "StatefulSet")
}

func (e *resourceEngine) completePodTemplate(resource string, obj *unstructured.Unstructured, asIs bool) error {
	labels, _, err := unstructured.NestedStringMap(obj.Object, "spec", "template", "metadata", "labels")
	if err != nil {
		return fmt.Errorf("%s %s: %w", obj.GetKind(), obj.GetName(), err)
	}
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, e.labels(resource))
	if err := unstructured.SetNestedStringMap(obj.Object, labels, "spec", "template", "metadata", "labels"); err != nil {
		return err
	}

	raw, _, _ := unstructured.NestedMap(obj.Object, "spec", "template", "spec")
	pod := &corev1.PodSpec{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructuredWithValidation(raw, pod, true); err != nil {
		return fmt.Errorf("%s %s: pod template: %w", obj.GetKind(), obj.GetName(), err)
	}
	if !asIs {
		e.defaults.Apply(pod)
		poddefaults.ApplyHelperSecurityDefaults(pod)
	}
	spec, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	if err != nil {
		return err
	}
	if err := unstructured.SetNestedMap(obj.Object, spec, "spec", "template", "spec"); err != nil {
		return err
	}

	if obj.GetKind() != "StatefulSet" {
		return nil
	}
	if _, ok, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "persistentVolumeClaimRetentionPolicy"); !ok {
		if err := unstructured.SetNestedStringMap(obj.Object, map[string]string{"whenDeleted": "Delete", "whenScaled": "Retain"}, "spec", "persistentVolumeClaimRetentionPolicy"); err != nil {
			return err
		}
	}
	claims, ok, err := unstructured.NestedSlice(obj.Object, "spec", "volumeClaimTemplates")
	if err != nil || !ok {
		return err
	}
	for i := range claims {
		claim, ok := claims[i].(map[string]any)
		if !ok {
			return fmt.Errorf("StatefulSet %s: volumeClaimTemplates[%d] is not an object", obj.GetName(), i)
		}
		u := &unstructured.Unstructured{Object: claim}
		claimLabels := u.GetLabels()
		if claimLabels == nil {
			claimLabels = map[string]string{}
		}
		maps.Copy(claimLabels, e.labels(resource))
		u.SetLabels(claimLabels)
	}
	return unstructured.SetNestedSlice(obj.Object, claims, "spec", "volumeClaimTemplates")
}

// networkPolicy lets only pods of the same preview reach the resource. A copy may also only talk to its own
// preview, so that it can never join the original.
func (e *resourceEngine) networkPolicy(resource string, plan *resourcePlan) (*unstructured.Unstructured, error) {
	samePreview := networkingv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"klados.io/environment": e.preview.Name}}}
	ingress := []networkingv1.NetworkPolicyPeer{samePreview}
	for _, ns := range plan.allowedNamespaces {
		ingress = append(ingress, networkingv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": ns}}})
	}
	np := &networkingv1.NetworkPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{Name: resourceObjectName(resource, e.preview.Name)},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"klados.io/environment": e.preview.Name, LabelResource: resource}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: ingress}},
		},
	}
	if plan.previewOnlyEgress {
		udp, tcp, dns := corev1.ProtocolUDP, corev1.ProtocolTCP, intstr.FromInt32(53)
		np.Spec.PolicyTypes = append(np.Spec.PolicyTypes, networkingv1.PolicyTypeEgress)
		np.Spec.Egress = []networkingv1.NetworkPolicyEgressRule{
			{To: []networkingv1.NetworkPolicyPeer{samePreview}},
			{Ports: []networkingv1.NetworkPolicyPort{{Protocol: &udp, Port: &dns}, {Protocol: &tcp, Port: &dns}}},
		}
	}
	obj, err := toUnstructured(np)
	if err != nil {
		return nil, err
	}
	e.own(resource, obj)
	return obj, nil
}

// toUnstructured converts an object that sets its TypeMeta. It leaves out the status and empty metadata.
func toUnstructured(obj runtime.Object) (*unstructured.Unstructured, error) {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, err
	}
	delete(content, "status")
	unstructured.RemoveNestedField(content, "metadata", "creationTimestamp")
	return &unstructured.Unstructured{Object: content}, nil
}

// apply creates or updates an object and returns why it is not ready yet.
func (e *resourceEngine) apply(ctx context.Context, r resolvedResource, plan *resourcePlan, obj *unstructured.Unstructured) (string, error) {
	what := obj.GetKind() + " " + obj.GetName()
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(obj.GroupVersionKind())
	err := e.reader.Get(ctx, client.ObjectKeyFromObject(obj), live)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("get %s: %w", what, err)
	}
	desired := obj.DeepCopy()
	if err == nil {
		if err := e.assertOwned(r.Name, live); err != nil {
			return "", err
		}
		if live.GetDeletionTimestamp() != nil {
			return "Waiting for the old " + what + " to be deleted", nil
		}
		switch obj.GetKind() {
		case "PersistentVolumeClaim", "VolumeSnapshot":
			return "", nil // they cannot change once they exist
		case "StatefulSet":
			keepImmutableStatefulSetFields(desired, live)
		}
	}
	if st := e.status(r.Name); isBuiltinWorkload(obj) && plan.sleep && e.asleep && (plan.create == nil || st.Created) {
		if err := stopWorkload(desired); err != nil {
			return "", err
		}
	}
	if err := e.Apply(ctx, client.ApplyConfigurationFromUnstructured(desired), resourceFieldOwner, client.ForceOwnership); err != nil {
		return "", fmt.Errorf("apply %s: %w", what, err)
	}
	msg, err := objectNotReady(desired, obj.GetAnnotations()[AnnotationReadyCondition])
	if err == nil && msg != "" && isBuiltinWorkload(desired) && desired.GetKind() == "StatefulSet" {
		err = e.replaceStuckPods(ctx, r.Name, desired)
	}
	return msg, err
}

// replaceStuckPods deletes the pods of a StatefulSet that have an old spec and cannot start. Kubernetes would
// wait forever for them to become ready before it replaces them. It leaves pods that are still starting.
func (e *resourceEngine) replaceStuckPods(ctx context.Context, resource string, statefulSet *unstructured.Unstructured) error {
	revision, _, _ := unstructured.NestedString(statefulSet.Object, "status", "updateRevision")
	pods := &corev1.PodList{}
	if err := e.List(ctx, pods, client.InNamespace(e.namespace()), client.MatchingLabels(e.labels(resource))); err != nil {
		return fmt.Errorf("list the pods of %s: %w", statefulSet.GetName(), err)
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if revision == "" || pod.Labels[appsv1.ControllerRevisionHashLabelKey] == revision || !metav1.IsControlledBy(pod, statefulSet) ||
			!pod.DeletionTimestamp.IsZero() || isPodReady(pod) || worstPodIssue([]*corev1.Pod{pod}, 0, 0, time.Time{}).Message == "" {
			continue
		}
		if err := client.IgnoreNotFound(e.Delete(ctx, pod, client.Preconditions{UID: &pod.UID})); err != nil {
			return fmt.Errorf("replace pod %s: %w", pod.Name, err)
		}
	}
	return nil
}

func isPodReady(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

func (e *resourceEngine) assertOwned(resource string, live *unstructured.Unstructured) error {
	if err := assertOwnedByPreview(live.GetKind(), live, e.preview.Name); err != nil {
		return err
	}
	if owner := live.GetLabels()[LabelResource]; owner != resource {
		return fmt.Errorf("%s %s already belongs to resource %q of this preview; put {{.Name}} into the names of the objects", live.GetKind(), live.GetName(), owner)
	}
	return nil
}

// keepImmutableStatefulSetFields keeps the fields that Kubernetes refuses to change after creation.
func keepImmutableStatefulSetFields(desired, live *unstructured.Unstructured) {
	for _, field := range []string{"volumeClaimTemplates", "serviceName", "selector", "podManagementPolicy"} {
		if v, ok, _ := unstructured.NestedFieldCopy(live.Object, "spec", field); ok {
			_ = unstructured.SetNestedField(desired.Object, v, "spec", field)
		} else {
			unstructured.RemoveNestedField(desired.Object, "spec", field)
		}
	}
}

// stopWorkload sets the replicas to 0 and remembers how many to start again.
func stopWorkload(obj *unstructured.Unstructured) error {
	replicas, ok, err := unstructured.NestedFieldNoCopy(obj.Object, "spec", "replicas")
	if err != nil {
		return err
	}
	if !ok {
		replicas = int64(1)
	}
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[AnnotationReplicas] = fmt.Sprint(replicas)
	obj.SetAnnotations(annotations)
	return unstructured.SetNestedField(obj.Object, int64(0), "spec", "replicas")
}

// objectNotReady returns why a live object is not ready, or an empty string when it is.
func objectNotReady(live *unstructured.Unstructured, condition string) (string, error) {
	what := live.GetKind() + " " + live.GetName()
	if condition != "" {
		if msg := conditionNotTrue(live, condition); msg != "" {
			return "Waiting for " + what + ": " + msg, nil
		}
		return "", nil
	}
	ready := true
	switch {
	case !isBuiltinWorkload(live):
	case live.GetKind() == "Deployment":
		d := &appsv1.Deployment{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(live.Object, d); err != nil {
			return "", err
		}
		ready = replicasOf(d.Spec.Replicas) == 0 || isDeploymentRolloutComplete(d, replicasOf(d.Spec.Replicas))
	case live.GetKind() == "StatefulSet":
		s := &appsv1.StatefulSet{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(live.Object, s); err != nil {
			return "", err
		}
		ready = replicasOf(s.Spec.Replicas) == 0 || isStatefulSetRolloutComplete(s, replicasOf(s.Spec.Replicas))
	}
	if !ready {
		return "Waiting for " + what, nil
	}
	return "", nil
}

func replicasOf(n *int32) int32 {
	if n == nil {
		return 1
	}
	return *n
}

// conditionNotTrue describes the state of a status condition that is not True.
func conditionNotTrue(live *unstructured.Unstructured, condition string) string {
	conditions, _, _ := unstructured.NestedSlice(live.Object, "status", "conditions")
	for _, raw := range conditions {
		c, _ := raw.(map[string]any)
		if c["type"] != condition {
			continue
		}
		if c["status"] == "True" {
			return ""
		}
		reason, _ := c["reason"].(string)
		msg, _ := c["message"].(string)
		return cmp.Or(strings.Trim(reason+": "+msg, ": "), condition+" is not True")
	}
	return "no " + condition + " condition yet"
}

// runJob runs the create or delete Job of a resource and returns its outputs once it is done.
func (e *resourceEngine) runJob(ctx context.Context, resource, phase string, spec previewv1alpha1.HookJobSpec) (bool, map[string]string, error) {
	spec.Name = resource
	raw, err := json.Marshal(spec)
	if err != nil {
		return false, nil, err
	}
	// The spec comes from the platform team, so it is built like the hook of a ServiceProfile.
	job := buildHookJob(e.namespace(), safeResourceName("klados", phase, resource, e.preview.Name), phase, e.preview, spec, false, true, nil, e.defaults, e.scheme)
	job.Labels = maps.Clone(job.Labels)
	job.Labels[LabelResource] = resource
	job.Spec.Template.Labels = job.Labels
	job.Annotations = map[string]string{AnnotationTemplateHash: hashOf(raw)}

	live := &batchv1.Job{}
	err = e.reader.Get(ctx, client.ObjectKeyFromObject(job), live)
	if apierrors.IsNotFound(err) {
		if err := e.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
			return false, nil, fmt.Errorf("create the %s Job: %w", phase, err)
		}
		return false, nil, nil
	}
	if err != nil {
		return false, nil, fmt.Errorf("get the %s Job: %w", phase, err)
	}
	if err := assertOwnedByPreview("Job", live, e.preview.Name); err != nil {
		return false, nil, err
	}
	if live.DeletionTimestamp != nil {
		return false, nil, nil
	}
	if live.Status.Succeeded > 0 {
		return true, collectHookJobOutputs(ctx, e.Client, e.namespace(), live.Name, phase, resource, true), nil
	}
	if !isHookJobFailed(live) {
		return false, nil, nil
	}
	if live.Annotations[AnnotationTemplateHash] != job.Annotations[AnnotationTemplateHash] {
		background := metav1.DeletePropagationBackground // try again with the new spec
		return false, nil, client.IgnoreNotFound(e.Delete(ctx, live, &client.DeleteOptions{PropagationPolicy: &background}))
	}
	if spec.ContinueOnFailure {
		e.warn("ResourceJobFailed", fmt.Sprintf("The %s Job %s of resource %s failed; Klados continues without it", phase, live.Name, resource))
		return true, nil, nil
	}
	// Kubernetes removes the failed Job after a few minutes, and then Klados tries again.
	return false, nil, fmt.Errorf("the %s Job %s failed; see its logs", phase, live.Name)
}

// podProblem says why a pod of the resource does not start, such as an image that does not exist.
func (e *resourceEngine) podProblem(ctx context.Context, resource string) string {
	return e.podProblemFor(ctx, e.labels(resource))
}

func (e *resourceEngine) podProblemFor(ctx context.Context, labels map[string]string) string {
	list := &corev1.PodList{}
	if err := e.List(ctx, list, client.InNamespace(e.namespace()), client.MatchingLabels(labels)); err != nil {
		return ""
	}
	var pods []*corev1.Pod
	for i := range list.Items {
		if list.Items[i].DeletionTimestamp.IsZero() {
			pods = append(pods, &list.Items[i])
		}
	}
	if issue := worstPodIssue(pods, 0, 0, time.Time{}); issue.Message != "" {
		return ": " + issue.Message
	}
	return ""
}

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// deletingSuffix marks the type of a resource in the status once its deletion has begun.
const deletingSuffix = " (deleting)"

// deleteResource deletes a resource from its record in the status, and drops the record when it is gone.
// It returns what it waits for.
func (e *resourceEngine) deleteResource(ctx context.Context, name string) (string, error) {
	st := e.status(name)
	if st == nil {
		return "", nil
	}
	if !strings.HasSuffix(st.Type, deletingSuffix) {
		// Finish the deletion even when the resource comes back: its delete Job may have run by then.
		st.Type += deletingSuffix
		if err := e.persist(ctx); err != nil {
			return "", err
		}
	}
	st.Ready, st.Message = false, "Being deleted"
	if st.Delete != nil {
		if awake, err := e.wake(ctx, name); err != nil {
			return "", err
		} else if !awake && !e.wakeExpired {
			return "Starting it for the delete Job", nil
		}
		done, _, err := e.runJob(ctx, name, "delete", *st.Delete)
		if err != nil {
			st.Message = err.Error()
			return "", err
		}
		if !done {
			st.Message = "Waiting for the delete Job" + e.podProblem(ctx, name)
			return st.Message, nil
		}
		// Forget the Job before deleting anything, so that it cannot run again against nothing.
		st.Delete = nil
		if err := e.persist(ctx); err != nil {
			return "", err
		}
	}
	for _, ref := range slices.Backward(st.Objects) {
		if err := e.deleteObject(ctx, name, ref); err != nil {
			return "", err
		}
	}
	// Objects that others made for the resource, such as the volumes of a StatefulSet.
	selector := []client.ListOption{client.InNamespace(e.namespace()), client.MatchingLabels(e.labels(name))}
	background := metav1.DeletePropagationBackground
	jobs := &batchv1.JobList{}
	if err := e.List(ctx, jobs, selector...); err != nil {
		return "", err
	}
	for i := range jobs.Items {
		if err := client.IgnoreNotFound(e.Delete(ctx, &jobs.Items[i], &client.DeleteOptions{PropagationPolicy: &background})); err != nil {
			return "", err
		}
	}
	claims := &corev1.PersistentVolumeClaimList{}
	if err := e.List(ctx, claims, selector...); err != nil {
		return "", err
	}
	for i := range claims.Items {
		if err := client.IgnoreNotFound(e.Delete(ctx, &claims.Items[i])); err != nil {
			return "", err
		}
	}
	e.preview.Status.Resources = slices.DeleteFunc(e.preview.Status.Resources, func(s previewv1alpha1.ResourceStatus) bool { return s.Name == name })
	return "", nil
}

// deleteObject deletes an object, unless it belongs to someone else.
func (e *resourceEngine) deleteObject(ctx context.Context, resource string, ref previewv1alpha1.ResourceObject) error {
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind))
	err := e.reader.Get(ctx, client.ObjectKey{Namespace: e.namespace(), Name: ref.Name}, live)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get %s %s: %w", ref.Kind, ref.Name, err)
	}
	if e.assertOwned(resource, live) != nil {
		return nil
	}
	background := metav1.DeletePropagationBackground
	if err := client.IgnoreNotFound(e.Delete(ctx, live, &client.DeleteOptions{PropagationPolicy: &background})); err != nil {
		return fmt.Errorf("delete %s %s: %w", ref.Kind, ref.Name, err)
	}
	return nil
}

// wake starts the sleeping workloads of a resource, or of all resources when the name is empty, and reports
// whether they are up. Hooks and delete Jobs may need them.
func (e *resourceEngine) wake(ctx context.Context, resource string) (bool, error) {
	selector := []client.ListOption{client.InNamespace(e.namespace()), client.MatchingLabels(previewEnvLabels(e.preview.Name)), client.HasLabels{LabelResource}}
	if resource != "" {
		selector[1] = client.MatchingLabels(e.labels(resource))
	}
	deployments, statefulSets := &appsv1.DeploymentList{}, &appsv1.StatefulSetList{}
	if err := e.List(ctx, deployments, selector...); err != nil {
		return false, err
	}
	if err := e.List(ctx, statefulSets, selector...); err != nil {
		return false, err
	}
	awake := true
	start := func(obj client.Object, replicas **int32, available int32) error {
		n, err := strconv.ParseInt(obj.GetAnnotations()[AnnotationReplicas], 10, 32)
		if err != nil {
			return nil // it was not asleep
		}
		if *replicas != nil && **replicas == 0 {
			base := obj.DeepCopyObject().(client.Object)
			want := int32(n)
			*replicas = &want
			if err := e.Patch(ctx, obj, client.MergeFrom(base)); err != nil {
				return err
			}
		}
		awake = awake && available >= replicasOf(*replicas)
		return nil
	}
	for i := range deployments.Items {
		d := &deployments.Items[i]
		if err := start(d, &d.Spec.Replicas, d.Status.AvailableReplicas); err != nil {
			return false, err
		}
	}
	for i := range statefulSets.Items {
		s := &statefulSets.Items[i]
		if err := start(s, &s.Spec.Replicas, s.Status.AvailableReplicas); err != nil {
			return false, err
		}
	}
	return awake, nil
}
