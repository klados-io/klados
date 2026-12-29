package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/managedfields"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const classDir = "../../config/classes"

// shippedClass reads a class that Klados installs. Unknown fields are an error.
func shippedClass(t *testing.T, name string) *previewv1alpha1.ResourceClass {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(classDir, name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	class := &previewv1alpha1.ResourceClass{}
	if err := yaml.UnmarshalStrict(raw, class); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if class.Name != name {
		t.Fatalf("%s.yaml defines class %q", name, class.Name)
	}
	return class
}

// testClass builds a class from YAML.
func testClass(t *testing.T, name, spec string) *previewv1alpha1.ResourceClass {
	t.Helper()
	class := &previewv1alpha1.ResourceClass{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := yaml.UnmarshalStrict([]byte(spec), &class.Spec); err != nil {
		t.Fatal(err)
	}
	return class
}

// testMapper knows every type of a scheme. The mapper of the fake client knows none.
func testMapper(scheme *runtime.Scheme) meta.RESTMapper {
	mapper := meta.NewDefaultRESTMapper(nil)
	for gvk := range scheme.AllKnownTypes() {
		var scope meta.RESTScope = meta.RESTScopeNamespace
		if strings.HasPrefix(gvk.Kind, "Cluster") && gvk != clusterGVK || gvk.Kind == "ResourceClass" || gvk.Kind == "Namespace" {
			scope = meta.RESTScopeRoot
		}
		mapper.Add(gvk, scope)
	}
	return mapper
}

// applyClient is a fake client that can create any object with server-side apply. The default type converter
// fails for NetworkPolicies, so this one works without schemas.
func applyClient(scheme *runtime.Scheme) *fake.ClientBuilder {
	return fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(testMapper(scheme)).
		WithTypeConverters(managedfields.NewDeducedTypeConverter())
}

// resourceFixture reconciles the preview pr-1 of the services api and web, and plays the part of the
// controllers of Kubernetes: ready() makes workloads available, finishJobs() completes Jobs.
type resourceFixture struct {
	t   *testing.T
	c   client.Client
	r   *PreviewEnvironmentReconciler
	req ctrl.Request
	// jobs are the Jobs that ran, as "<phase>:<resource>".
	jobs []string
}

func newResourceFixture(t *testing.T, resources []previewv1alpha1.ResourceSpec, objs ...client.Object) *resourceFixture {
	t.Helper()
	scheme := branchingTestScheme(t)
	snapshots := volumeSnapshotGVK.GroupVersion()
	scheme.AddKnownTypeWithName(volumeSnapshotGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(snapshots.WithKind("VolumeSnapshotList"), &unstructured.UnstructuredList{})
	scheme.AddKnownTypeWithName(clusterGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(clusterGVK.GroupVersion().WithKind("ClusterList"), &unstructured.UnstructuredList{})
	for _, name := range []string{"api", "web"} {
		l := map[string]string{"app": name}
		objs = append(objs, &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "staging"},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: l},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: l},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: name, Image: "app:1"}}},
				},
			},
		})
	}
	objs = append(objs, &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging", Generation: 1},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "staging",
			Services:      []previewv1alpha1.ServiceOverride{{TargetService: "api"}, {TargetService: "web"}},
			Resources:     resources,
		},
	})
	c := applyClient(scheme).
		WithStatusSubresource(&previewv1alpha1.PreviewEnvironment{}, &appsv1.Deployment{}, &appsv1.StatefulSet{}, &batchv1.Job{}).
		WithObjects(objs...).Build()
	return &resourceFixture{
		t: t, c: c, r: &PreviewEnvironmentReconciler{Client: c, Scheme: scheme},
		req: ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "staging", Name: "pr-1"}},
	}
}

func (f *resourceFixture) preview() *previewv1alpha1.PreviewEnvironment {
	f.t.Helper()
	p := &previewv1alpha1.PreviewEnvironment{}
	if err := f.c.Get(context.Background(), f.req.NamespacedName, p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *resourceFixture) reconcile() {
	f.t.Helper()
	if _, err := f.r.Reconcile(context.Background(), f.req); err != nil {
		f.t.Fatalf("reconcile: %v", err)
	}
}

func (f *resourceFixture) edit(change func(*previewv1alpha1.PreviewEnvironment)) {
	f.t.Helper()
	p := f.preview()
	change(p)
	p.Generation++
	if err := f.c.Update(context.Background(), p); err != nil {
		f.t.Fatal(err)
	}
}

func (f *resourceFixture) ready() {
	f.t.Helper()
	ctx := context.Background()
	deployments, statefulSets := &appsv1.DeploymentList{}, &appsv1.StatefulSetList{}
	if err := f.c.List(ctx, deployments); err != nil {
		f.t.Fatal(err)
	}
	for i := range deployments.Items {
		d := &deployments.Items[i]
		n := replicasOf(d.Spec.Replicas)
		d.Status = appsv1.DeploymentStatus{Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n, ObservedGeneration: d.Generation}
		if err := f.c.Status().Update(ctx, d); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.c.List(ctx, statefulSets); err != nil {
		f.t.Fatal(err)
	}
	for i := range statefulSets.Items {
		s := &statefulSets.Items[i]
		n := replicasOf(s.Spec.Replicas)
		s.Status = appsv1.StatefulSetStatus{Replicas: n, UpdatedReplicas: n, CurrentReplicas: n, ReadyReplicas: n, AvailableReplicas: n, ObservedGeneration: s.Generation}
		if err := f.c.Status().Update(ctx, s); err != nil {
			f.t.Fatal(err)
		}
	}
}

// finishJobs completes the Jobs that run, with outputs for the ones of phase "create".
func (f *resourceFixture) finishJobs(outputs string) {
	f.t.Helper()
	ctx := context.Background()
	jobs := &batchv1.JobList{}
	if err := f.c.List(ctx, jobs); err != nil {
		f.t.Fatal(err)
	}
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if j.Status.Succeeded > 0 || isHookJobFailed(j) {
			continue
		}
		phase, _ := hookJobIdentity(j)
		f.jobs = append(f.jobs, phase+":"+j.Labels[LabelResource])
		if phase == "create" && outputs != "" {
			if err := f.c.Create(ctx, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: j.Name + "-x", Namespace: j.Namespace, Labels: map[string]string{"job-name": j.Name}},
				Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "hook", State: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{Message: outputs},
				}}}},
			}); err != nil {
				f.t.Fatal(err)
			}
		}
		j.Status.Succeeded = 1
		if err := f.c.Status().Update(ctx, j); err != nil {
			f.t.Fatal(err)
		}
	}
}

// settle reconciles until the preview is ready.
func (f *resourceFixture) settle(outputs string) {
	f.t.Helper()
	for range 8 {
		f.reconcile()
		f.ready()
		f.finishJobs(outputs)
	}
	f.reconcile()
	if p := f.preview(); p.Status.Phase != previewv1alpha1.PhaseReady {
		f.t.Fatalf("phase %s: %+v", p.Status.Phase, p.Status.Conditions)
	}
}

// settleDeletion deletes the preview and reconciles until it is gone.
func (f *resourceFixture) settleDeletion() {
	f.t.Helper()
	if err := f.c.Delete(context.Background(), f.preview()); err != nil {
		f.t.Fatal(err)
	}
	for range 8 {
		f.reconcile()
		f.ready()
		f.finishJobs("")
	}
	if err := f.c.Get(context.Background(), f.req.NamespacedName, &previewv1alpha1.PreviewEnvironment{}); !apierrors.IsNotFound(err) {
		f.t.Fatalf("the preview still exists (err %v)", err)
	}
}

// owned lists what the preview has in the cluster, as "Kind/name".
func (f *resourceFixture) owned(selector client.MatchingLabels) []string {
	f.t.Helper()
	var out []string
	for kind, list := range map[string]client.ObjectList{
		"Deployment": &appsv1.DeploymentList{}, "StatefulSet": &appsv1.StatefulSetList{}, "Job": &batchv1.JobList{},
		"Service": &corev1.ServiceList{}, "Secret": &corev1.SecretList{}, "ConfigMap": &corev1.ConfigMapList{},
		"PersistentVolumeClaim": &corev1.PersistentVolumeClaimList{}, "NetworkPolicy": &networkingv1.NetworkPolicyList{},
	} {
		if err := f.c.List(context.Background(), list, selector); err != nil {
			f.t.Fatal(err)
		}
		items, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(list)
		objs, _, _ := unstructured.NestedSlice(items, "items")
		for _, o := range objs {
			name, _, _ := unstructured.NestedString(o.(map[string]any), "metadata", "name")
			out = append(out, kind+"/"+name)
		}
	}
	slices.Sort(out)
	return out
}

func get[T client.Object](f *resourceFixture, name string, obj T) T {
	f.t.Helper()
	if err := f.c.Get(context.Background(), types.NamespacedName{Namespace: "staging", Name: name}, obj); err != nil {
		f.t.Fatalf("get %T %s: %v", obj, name, err)
	}
	return obj
}

// env returns the value that a service of the preview sees in a variable.
func (f *resourceFixture) env(service, variable string) string {
	f.t.Helper()
	for _, e := range get(f, service+"-pr-1", &appsv1.Deployment{}).Spec.Template.Spec.Containers[0].Env {
		if e.Name != variable {
			continue
		}
		if e.ValueFrom == nil {
			return e.Value
		}
		sec := get(f, e.ValueFrom.SecretKeyRef.Name, &corev1.Secret{})
		if v, ok := sec.StringData[e.ValueFrom.SecretKeyRef.Key]; ok {
			return v
		}
		return string(sec.Data[e.ValueFrom.SecretKeyRef.Key])
	}
	return ""
}

// Every class that Klados ships works from creation to deletion with nothing but its required params.
func TestShippedClasses(t *testing.T) {
	files, err := filepath.Glob(classDir + "/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no classes in %s (err %v)", classDir, err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".yaml")
		t.Run(name, func(t *testing.T) {
			class := shippedClass(t, name)
			res := previewv1alpha1.ResourceSpec{Name: "it", Class: name, Params: map[string]string{}}
			for param, def := range class.Spec.Params {
				if def.Default == nil {
					res.Params[param] = "x"
				}
			}
			// The params without a default are all locked, so they come from a profile.
			profile := &previewv1alpha1.ServiceProfile{
				ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "staging"},
				Spec:       previewv1alpha1.ServiceProfileSpec{Resources: []previewv1alpha1.ResourceSpec{res}},
			}
			f := newResourceFixture(t, nil, class, profile, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "staging"},
				Data:       map[string][]byte{"username": []byte("u"), "password": []byte("p")},
			})
			f.settle("DB=1\nURL=redis://x:6379/1\n")

			if len(class.Spec.Env) == 0 {
				t.Fatal("the class sets no variables by default")
			}
			for variable := range class.Spec.Env {
				if v := f.env("api", variable); v == "" || strings.Contains(v, "{{") {
					t.Errorf("%s = %q", variable, v)
				}
			}
			if v := f.env("web", slices.Collect(maps.Keys(class.Spec.Env))[0]); v != "" {
				t.Errorf("web is not in the profile but got %q", v)
			}
			f.settleDeletion()
			if left := f.owned(client.MatchingLabels{"klados.io/environment": "pr-1"}); len(left) > 0 {
				t.Fatalf("left behind: %v", left)
			}
			var want []string
			if class.Spec.Create != nil {
				want = append(want, "create:it")
			}
			if class.Spec.Delete != nil {
				want = append(want, "delete:it")
			}
			if !slices.Equal(f.jobs, want) {
				t.Fatalf("ran %v, want %v", f.jobs, want)
			}
		})
	}
}

// Klados forgets a shared database only after its delete Job emptied it, and it needs neither the class nor
// the profile for that.
func TestDeleteJobRunsWithoutClassAndProfile(t *testing.T) {
	profile := func() *previewv1alpha1.ServiceProfile {
		return &previewv1alpha1.ServiceProfile{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "staging"},
			Spec: previewv1alpha1.ServiceProfileSpec{Resources: []previewv1alpha1.ResourceSpec{
				{Name: "cache", Class: "redis-shared-db", Params: map[string]string{"host": "redis"}},
			}},
		}
	}
	for name, remove := range map[string]func(*resourceFixture){
		"resource removed from the spec": func(f *resourceFixture) {
			p := get(f, "api", &previewv1alpha1.ServiceProfile{})
			p.Spec.Resources = nil
			if err := f.c.Update(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			f.reconcile()
			if st := f.preview().Status.Resources; len(st) != 1 {
				t.Fatalf("forgotten before the delete Job was done: %+v", st)
			}
			f.settle("")
			if st := f.preview().Status.Resources; len(st) != 0 {
				t.Fatalf("still in the status: %+v", st)
			}
		},
		"preview, class and profile deleted": func(f *resourceFixture) {
			class := &previewv1alpha1.ResourceClass{ObjectMeta: metav1.ObjectMeta{Name: "redis-shared-db"}}
			for _, obj := range []client.Object{profile(), class} {
				if err := f.c.Delete(context.Background(), obj); err != nil {
					t.Fatal(err)
				}
			}
			f.settleDeletion()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResourceFixture(t, nil, shippedClass(t, "redis-shared-db"), profile())
			f.settle("DB=3\nURL=redis://redis:6379/3\n")
			if got := f.env("api", "REDIS_URL"); got != "redis://redis:6379/3" {
				t.Fatalf("REDIS_URL = %q", got)
			}
			remove(f)
			if want := []string{"create:cache", "delete:cache"}; !slices.Equal(f.jobs, want) {
				t.Fatalf("ran %v, want %v", f.jobs, want)
			}
		})
	}
}

// A second database changes nothing about the first one, also when both set the same variable.
func TestSecondDatabaseLeavesTheFirstAlone(t *testing.T) {
	orders := previewv1alpha1.ResourceSpec{Name: "orders", Class: "postgres", Services: []string{"api"}}
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{orders}, shippedClass(t, "postgres"), shippedClass(t, "mysql"))
	f.settle("")
	before := f.env("api", "DATABASE_URL")
	objects := f.owned(client.MatchingLabels{LabelResource: "orders"})
	if !strings.HasPrefix(before, "postgresql://") {
		t.Fatalf("DATABASE_URL = %q", before)
	}

	f.edit(func(p *previewv1alpha1.PreviewEnvironment) {
		p.Spec.Resources = append(p.Spec.Resources, previewv1alpha1.ResourceSpec{Name: "users", Class: "mysql", Services: []string{"web"}})
	})
	f.settle("")
	if after := f.env("api", "DATABASE_URL"); after != before {
		t.Fatalf("the first database moved from %q to %q", before, after)
	}
	if after := f.owned(client.MatchingLabels{LabelResource: "orders"}); !slices.Equal(after, objects) {
		t.Fatalf("the objects changed from %v to %v", objects, after)
	}
	if got := f.env("web", "DATABASE_URL"); !strings.HasPrefix(got, "mysql://") {
		t.Fatalf("DATABASE_URL of web = %q", got)
	}
	// Hooks load the whole Secret. It must not pick one of two databases for them.
	if v, ok := get(f, f.preview().SecretName(), &corev1.Secret{}).Data["DATABASE_URL"]; ok {
		t.Fatalf("the shared Secret has DATABASE_URL %q", v)
	}
}

// Two resources may not fight over a variable of one service.
func TestResourceSaysWhyItsPodDoesNotStart(t *testing.T) {
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "cache", Class: "redis"}}, shippedClass(t, "redis"))
	f.reconcile()
	f.reconcile()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "cache-pr-1-x", Namespace: "staging", Labels: get(f, "cache-pr-1", &appsv1.Deployment{}).Spec.Template.Labels},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "redis", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "not found"}},
		}}},
	}
	if err := f.c.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	if msg := f.preview().Status.Resources[0].Message; !strings.Contains(msg, "ImagePullBackOff (not found)") {
		t.Fatalf("message = %q", msg)
	}
}

// Kubernetes waits until a pod of a StatefulSet is ready before it replaces it, so a pod with a wrong image
// would stay forever after the image is corrected.
func TestCorrectedResourceReplacesThePodThatCannotStart(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "db", Class: "postgres"}}, shippedClass(t, "postgres"))
	f.reconcile()
	f.reconcile()
	sts := get(f, "db-pr-1", &appsv1.StatefulSet{})
	sts.Status.UpdateRevision = "new"
	if err := f.c.Status().Update(ctx, sts); err != nil {
		t.Fatal(err)
	}
	badImage := &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}
	starting := &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}
	for name, pod := range map[string]struct {
		revision string
		waiting  *corev1.ContainerStateWaiting
	}{
		"old-stuck": {"old", badImage}, "old-starting": {"old", starting}, "new-stuck": {"new", badImage},
	} {
		labels := maps.Clone(sts.Spec.Template.Labels)
		labels[appsv1.ControllerRevisionHashLabelKey] = pod.revision
		if err := f.c.Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "staging", Labels: labels, UID: types.UID(name),
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(sts, appsv1.SchemeGroupVersion.WithKind("StatefulSet"))},
			},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "postgres", State: corev1.ContainerState{Waiting: pod.waiting}}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.reconcile()
	pods := &corev1.PodList{}
	if err := f.c.List(ctx, pods); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, pod := range pods.Items {
		left = append(left, pod.Name)
	}
	slices.Sort(left)
	if !slices.Equal(left, []string{"new-stuck", "old-starting"}) {
		t.Fatalf("pods left: %v", left)
	}
}

func TestResourcesMayNotSetTheSameVariable(t *testing.T) {
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "orders", Class: "postgres"}, {Name: "users", Class: "mysql"}},
		shippedClass(t, "postgres"), shippedClass(t, "mysql"))
	for range 4 {
		f.reconcile()
		f.ready()
	}
	if c := condition(f.preview(), "ResourcesReady"); c.Status != "False" || !strings.Contains(c.Message, "both set DATABASE_URL") {
		t.Fatalf("condition %+v", c)
	}
}

// What a class no longer has is deleted, for example its NetworkPolicy.
func TestClassChangeDeletesWhatIsGone(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "cache", Class: "redis"}}, shippedClass(t, "redis"))
	f.settle("")
	policy := "NetworkPolicy/cache-pr-1"
	mine := client.MatchingLabels{LabelResource: "cache"}
	if !slices.Contains(f.owned(mine), policy) {
		t.Fatalf("no %s in %v", policy, f.owned(mine))
	}
	class := &previewv1alpha1.ResourceClass{}
	if err := f.c.Get(ctx, types.NamespacedName{Name: "redis"}, class); err != nil {
		t.Fatal(err)
	}
	off := false
	class.Spec.NetworkPolicy = &off
	if err := f.c.Update(ctx, class); err != nil {
		t.Fatal(err)
	}
	f.settle("")
	if owned := f.owned(mine); slices.Contains(owned, policy) || !slices.Contains(owned, "Deployment/cache-pr-1") {
		t.Fatalf("the preview has %v", owned)
	}
}

// A deletion that has begun ends before the resource comes back: its delete Job may have emptied it already.
func TestResourceAddedBackDuringDeletionIsMadeAnew(t *testing.T) {
	class := testClass(t, "bucket", `
create: {name: create, image: "cli:1"}
delete: {name: delete, image: "cli:1"}
outputs: {name: "{{.Name}}"}
env: {BUCKET: name}
`)
	bucket := []previewv1alpha1.ResourceSpec{{Name: "files", Class: "bucket"}}
	f := newResourceFixture(t, bucket, class)
	f.settle("")
	f.edit(func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Resources = nil })
	f.reconcile() // starts the delete Job
	f.edit(func(p *previewv1alpha1.PreviewEnvironment) { p.Spec.Resources = bucket })
	f.settle("")
	if want := []string{"create:files", "delete:files", "create:files"}; !slices.Equal(f.jobs, want) {
		t.Fatalf("ran %v, want %v", f.jobs, want)
	}
}

// Klados never takes over an object that something else made.
func TestResourceRefusesObjectsOfOthers(t *testing.T) {
	theirs := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "cache-pr-1", Namespace: "staging"}, Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.1"}}
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "cache", Class: "redis"}}, shippedClass(t, "redis"), theirs)
	for range 3 {
		f.reconcile()
		f.ready()
	}
	if c := condition(f.preview(), "ResourcesReady"); !strings.Contains(c.Message, "not owned by preview") {
		t.Fatalf("condition %+v", c)
	}
	f.settleDeletion()
	if svc := get(f, "cache-pr-1", &corev1.Service{}); svc.Spec.ClusterIP != "10.0.0.1" || len(svc.Labels) != 0 {
		t.Fatalf("the Service changed: %+v", svc)
	}
}

// What a class and a preview may do. Every refusal must name its own reason, so that no case passes because
// of another check.
func TestClassLimits(t *testing.T) {
	const pod = `
objects:
  - apiVersion: apps/v1
    kind: Deployment
    metadata: {name: "{{.Name}}"}
    spec:
      selector: {matchLabels: {app: "{{.Name}}"}}
      template:
        metadata: {labels: {app: "{{.Name}}"}}
        spec: {containers: [{name: a, image: "%s", env: [%s]}]}
`
	params := `
params:
  image: {default: "docker.io/library/redis:7"}
  size: {default: "1"}
  host: {locked: true, default: none}
secrets: [{name: password}]
`
	caller := func(params map[string]string) []previewv1alpha1.ResourceSpec {
		return []previewv1alpha1.ResourceSpec{{Name: "it", Class: "c", Params: params}}
	}
	for name, tc := range map[string]struct {
		class     string
		resources []previewv1alpha1.ResourceSpec
		want      string
	}{
		"image of the class is trusted": {params + fmt.Sprintf(pod, "{{.Param.image}}", ""), caller(nil), ""},
		"image of the preview is not":   {params + fmt.Sprintf(pod, "{{.Param.image}}", ""), caller(map[string]string{"image": "evil.io/x:1"}), `image "evil.io/x:1" is not in allowed registries`},
		"locked param":                  {params + fmt.Sprintf(pod, "a", ""), caller(map[string]string{"host": "db"}), "can only be set in a ServiceProfile"},
		"unknown param":                 {params + fmt.Sprintf(pod, "a", ""), caller(map[string]string{"siez": "2"}), `unknown param "siez" (accepted: host, image, size)`},
		"required param":                {"params: {size: {}}\n" + fmt.Sprintf(pod, "a", ""), caller(nil), `param "size" is required`},
		"shell in a param":              {params + fmt.Sprintf(pod, "a", ""), caller(map[string]string{"size": "$(id)"}), "may only contain letters"},
		"unknown placeholder":           {params + fmt.Sprintf(pod, "a", `{name: A, value: "{{.Prama.size}}"}`), caller(nil), "unknown placeholder {{.Prama.size}}"},
		"unknown output":                {`outputs: {url: "{{.Param.url}}"}`, caller(nil), "unknown placeholder {{.Param.url}}"},
		"secret in a pod":               {params + fmt.Sprintf(pod, "a", `{name: A, value: "{{.Secret.password}}"}`), caller(nil), "value contains a secret value"},
		"Secret chosen by the preview":  {params + fmt.Sprintf(pod, "a", `{name: A, valueFrom: {secretKeyRef: {name: "{{.Param.size}}", key: k}}}`), caller(map[string]string{"size": "admin"}), "only a ServiceProfile may choose it"},
		"Secret spelled by names":       {params + fmt.Sprintf(pod, "a", `{name: A, valueFrom: {secretKeyRef: {name: "{{.Param.size}}", key: k}}}`), caller(map[string]string{"size": "{{.Name}}"}), "only a ServiceProfile may choose it"},
		"image spelled by names":        {params + fmt.Sprintf(pod, "{{.Param.image}}", ""), caller(map[string]string{"image": "{{.PreviewName}}"}), "is not in allowed registries"},
		"Secret read for the preview":   {"params: {size: {}}\nsecrets: [{name: s, from: {name: \"{{.Param.size}}\", key: k}}]", caller(map[string]string{"size": "admin"}), "reads a Secret that the preview chose"},
		"not a number":                  {params + strings.Replace(fmt.Sprintf(pod, "a", ""), "containers:", `terminationGracePeriodSeconds: "{{int .Param.size}}", containers:`, 1), caller(map[string]string{"size": "ten"}), `must be a number, not "ten"`},
		"typo in a pod":                 {params + strings.Replace(fmt.Sprintf(pod, "a", ""), "containers:", "restartPolcy: Always, containers:", 1), caller(nil), "restartPolcy"},
		"Job as an object":              {"objects: [{apiVersion: batch/v1, kind: Job, metadata: {name: x}}]", caller(nil), "use create or delete instead"},
		"no such class":                 {params, []previewv1alpha1.ResourceSpec{{Name: "it", Class: "nope"}}, `ResourceClass "nope" does not exist`},
		"resource that is not there":    {params, caller(map[string]string{"size": "{{.Resource.db.host}}"}), `uses resource "db", which the preview does not have`},
		"circle":                        {params, caller(map[string]string{"size": "{{.Resource.it.host}}"}), "depends on itself"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResourceFixture(t, tc.resources, testClass(t, "c", tc.class))
			f.r.Policy = &PolicyConfig{AllowedImageRegistries: []string{"docker.io/myorg/", "app:1"}}
			// The services of the fixture use the image of the baseline, which is always allowed.
			f.reconcile()
			f.reconcile()
			c := condition(f.preview(), "ResourcesReady")
			if tc.want == "" {
				if c.Reason != "Provisioning" {
					t.Fatalf("condition %+v", c)
				}
				return
			}
			if c.Reason != "Failed" || !strings.Contains(c.Message, tc.want) {
				t.Fatalf("condition %+v, want %q", c, tc.want)
			}
		})
	}
}

// A resource can use the outputs of another one. A secret output stays a secret.
func TestResourceUsesAnotherResource(t *testing.T) {
	class := testClass(t, "proxy", `
params: {upstream: {}}
objects:
  - apiVersion: v1
    kind: Secret
    metadata: {name: "{{.Name}}-cfg"}
    stringData: {url: "{{.Param.upstream}}"}
outputs: {url: "{{.Param.upstream}}?via=proxy"}
env: {PROXY_URL: url}
`)
	leak := testClass(t, "leak", `
params: {upstream: {}}
objects: [{apiVersion: v1, kind: ConfigMap, metadata: {name: "{{.Name}}"}, data: {url: "{{.Param.upstream}}"}}]
`)
	// Listed before what it depends on.
	proxy := previewv1alpha1.ResourceSpec{Name: "proxy", Class: "proxy", Params: map[string]string{"upstream": "{{.Resource.cache.url}}"}}
	cache := previewv1alpha1.ResourceSpec{Name: "cache", Class: "redis"}
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{proxy, cache}, class, leak, shippedClass(t, "redis"))
	f.settle("")
	if got, want := f.env("api", "PROXY_URL"), f.env("api", "REDIS_URL")+"?via=proxy"; got != want {
		t.Fatalf("PROXY_URL = %q, want %q", got, want)
	}

	proxy.Class = "leak"
	f.edit(func(p *previewv1alpha1.PreviewEnvironment) {
		p.Spec.Resources = []previewv1alpha1.ResourceSpec{proxy, cache}
	})
	for range 4 {
		f.reconcile()
		f.ready()
	}
	if c := condition(f.preview(), "ResourcesReady"); !strings.Contains(c.Message, "contains a secret value") {
		t.Fatalf("condition %+v", c)
	}
}

func TestMergeResources(t *testing.T) {
	off := false
	type specs = []previewv1alpha1.ResourceSpec
	db := previewv1alpha1.ResourceSpec{Name: "db", Class: "postgres-copy", Params: map[string]string{"sourceHost": "pg", "copy": "schema"}}
	from := func(name string, locked bool, resources ...previewv1alpha1.ResourceSpec) profileResources {
		return profileResources{profile: name, locked: locked, workloads: []string{name}, resources: resources}
	}
	for name, tc := range map[string]struct {
		caller   specs
		profiles []profileResources
		reason   string
		want     string // class, params and the services of every binding
		changed  bool
	}{
		"profile alone":                       {nil, []profileResources{from("api", true, db)}, "", "postgres-copy copy=schema sourceHost=pg [api]", false},
		"two profiles share a resource":       {nil, []profileResources{from("api", true, db), from("web", false, db)}, "", "postgres-copy copy=schema sourceHost=pg [api] [web]", false},
		"two profiles disagree":               {nil, []profileResources{from("api", true, db), from("web", true, previewv1alpha1.ResourceSpec{Name: "db", Class: "mysql"})}, "InvalidSpec", "", false},
		"locked: preview adds a service":      {specs{{Name: "db", Services: []string{"jobs"}}}, []profileResources{from("api", true, db)}, "", "postgres-copy copy=schema sourceHost=pg [api] [jobs]", false},
		"locked: preview drops it":            {specs{{Name: "db", Enabled: &off}}, []profileResources{from("api", true, db)}, "ProfileOverrideLocked", "", false},
		"locked: preview changes a param":     {specs{{Name: "db", Params: map[string]string{"copy": "data"}}}, []profileResources{from("api", true, db)}, "ProfileOverrideLocked", "", false},
		"locked: preview changes the class":   {specs{{Name: "db", Class: "postgres-shared"}}, []profileResources{from("api", true, db)}, "ProfileOverrideLocked", "", false},
		"locked by the second profile only":   {specs{{Name: "db", Enabled: &off}}, []profileResources{from("api", false, db), from("web", true, db)}, "ProfileOverrideLocked", "", false},
		"unlocked: preview drops it":          {specs{{Name: "db", Enabled: &off}}, []profileResources{from("api", false, db)}, "", "", false},
		"unlocked: preview changes a param":   {specs{{Name: "db", Params: map[string]string{"copy": "data"}}}, []profileResources{from("api", false, db)}, "", "postgres-copy copy=data sourceHost=pg [api]", true},
		"unlocked: preview changes the class": {specs{{Name: "db", Class: "mysql"}}, []profileResources{from("api", false, db)}, "", "mysql [api]", true},
		"preview alone":                       {specs{{Name: "db", Class: "mysql"}}, nil, "", "mysql []", true},
		"listed twice":                        {specs{{Name: "db", Class: "mysql"}, {Name: "db", Class: "mysql"}}, nil, "InvalidSpec", "", false},
		"class and from":                      {specs{{Name: "db", Class: "mysql", From: &previewv1alpha1.ResourceSource{Kind: "StatefulSet", Name: "db"}}}, nil, "InvalidSpec", "", false},
		"data without from":                   {specs{{Name: "db", Class: "mysql", Data: previewv1alpha1.ResourceDataSnapshot}}, nil, "InvalidSpec", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			merged, reason, err := mergeResources(tc.caller, tc.profiles)
			if reason != tc.reason || (err != nil) != (tc.reason != "") {
				t.Fatalf("reason %q, err %v, want reason %q", reason, err, tc.reason)
			}
			got, changed := "", false
			for _, r := range merged {
				got = r.Type()
				for _, k := range slices.Sorted(maps.Keys(r.Params)) {
					got += " " + k + "=" + r.Params[k]
				}
				for _, b := range r.bindings {
					got += " " + fmt.Sprint(b.services)
				}
				changed = r.changedByCaller()
			}
			if got != tc.want || changed != tc.changed {
				t.Fatalf("got %q changed=%v, want %q changed=%v", got, changed, tc.want, tc.changed)
			}
		})
	}
	if db.Params["copy"] != "schema" {
		t.Fatal("merging changed the profile")
	}
}

// Services get the variables that the preview chose. Hooks of a ServiceProfile get the ones of the profile, and
// none that two profiles use for different resources.
func TestVariablesOfServicesAndProfileHooks(t *testing.T) {
	res := &resourceResults{
		vars: vars{"Resource.db.url": {text: "db"}, "Resource.db2.url": {text: "db2"}},
		env:  map[string]map[string]string{"db": {"DATABASE_URL": "url"}, "db2": {"DATABASE_URL": "url"}},
	}
	services := []previewv1alpha1.ServiceOverride{{TargetService: "api"}, {TargetService: "web"}}
	from := func(service, resource string) profileResources {
		return profileResources{profile: service, workloads: []string{service}, resources: []previewv1alpha1.ResourceSpec{{Name: resource, Class: "postgres"}}}
	}
	for name, tc := range map[string]struct {
		caller    []previewv1alpha1.ResourceSpec
		profiles  []profileResources
		byService map[string]map[string]string
		hooks     map[string]string
	}{
		"the preview renames a variable": {
			[]previewv1alpha1.ResourceSpec{{Name: "db", Env: map[string]string{"PG_URL": "url"}}}, []profileResources{from("api", "db")},
			map[string]map[string]string{"api": {"PG_URL": "db__url"}},
			map[string]string{"DATABASE_URL": "db", "db__url": "db"},
		},
		"the preview renames it and adds a service": {
			[]previewv1alpha1.ResourceSpec{{Name: "db", Env: map[string]string{"PG_URL": "url"}, Services: []string{"web"}}}, []profileResources{from("api", "db")},
			map[string]map[string]string{"api": {"PG_URL": "db__url"}, "web": {"PG_URL": "db__url"}},
			map[string]string{"DATABASE_URL": "db", "db__url": "db"},
		},
		"two profiles use one name": {
			nil, []profileResources{from("api", "db"), from("web", "db2")},
			map[string]map[string]string{"api": {"DATABASE_URL": "db__url"}, "web": {"DATABASE_URL": "db2__url"}},
			map[string]string{"db__url": "db", "db2__url": "db2"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			merged, _, err := mergeResources(tc.caller, tc.profiles)
			if err != nil {
				t.Fatal(err)
			}
			env, err := bindResourceEnv(merged, res, services)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(env.byService, tc.byService) {
				t.Errorf("services get %v, want %v", env.byService, tc.byService)
			}
			if !reflect.DeepEqual(env.profile, tc.hooks) {
				t.Errorf("profile hooks get %v, want %v", env.profile, tc.hooks)
			}
		})
	}
}

func TestResourcePolicy(t *testing.T) {
	kafka := &previewv1alpha1.ResourceSource{Kind: "StatefulSet", Name: "kafka"}
	for name, tc := range map[string]struct {
		policy  previewv1alpha1.KladosPolicySpec
		res     previewv1alpha1.ResourceSpec
		profile bool
		want    string
	}{
		"class not in the list":     {previewv1alpha1.KladosPolicySpec{AllowedResources: []string{"redis"}}, previewv1alpha1.ResourceSpec{Class: "mysql"}, false, "ResourceNotAllowed"},
		"applies to profiles too":   {previewv1alpha1.KladosPolicySpec{AllowedResources: []string{"redis"}}, previewv1alpha1.ResourceSpec{Class: "mysql"}, true, "ResourceNotAllowed"},
		"kind in the list":          {previewv1alpha1.KladosPolicySpec{AllowedResources: []string{"StatefulSet"}}, previewv1alpha1.ResourceSpec{From: kafka}, false, ""},
		"name in the list":          {previewv1alpha1.KladosPolicySpec{AllowedResources: []string{"StatefulSet/kafka"}}, previewv1alpha1.ResourceSpec{From: kafka}, false, ""},
		"another name in the list":  {previewv1alpha1.KladosPolicySpec{AllowedResources: []string{"StatefulSet/redis"}}, previewv1alpha1.ResourceSpec{From: kafka}, false, "ResourceNotAllowed"},
		"only profiles may define":  {previewv1alpha1.KladosPolicySpec{BlockCustomResources: true}, previewv1alpha1.ResourceSpec{Class: "redis"}, false, "CustomResourcesDenied"},
		"a profile may":             {previewv1alpha1.KladosPolicySpec{BlockCustomResources: true}, previewv1alpha1.ResourceSpec{Class: "redis"}, true, ""},
		"denied service":            {previewv1alpha1.KladosPolicySpec{DeniedServices: []string{"kafka"}}, previewv1alpha1.ResourceSpec{From: kafka}, false, "ServiceNotAllowed"},
		"copies need a profile":     {previewv1alpha1.KladosPolicySpec{RequireServiceProfile: true}, previewv1alpha1.ResourceSpec{From: kafka}, false, "ServiceProfileRequired"},
		"classes need no profile":   {previewv1alpha1.KladosPolicySpec{RequireServiceProfile: true}, previewv1alpha1.ResourceSpec{Class: "redis"}, false, ""},
		"copy from a profile is ok": {previewv1alpha1.KladosPolicySpec{RequireServiceProfile: true}, previewv1alpha1.ResourceSpec{From: kafka}, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tc.res.Name = "it"
			r := resolvedResource{ResourceSpec: tc.res, origin: fromCaller}
			if tc.profile {
				r.origin = fromProfile
			}
			if reason, err := checkResourcePolicy(tc.policy, "staging", []resolvedResource{r}); reason != tc.want || (err != nil) != (tc.want != "") {
				t.Fatalf("reason %q, err %v, want %q", reason, err, tc.want)
			}
		})
	}
}

// Migrations of a chart run in a preview whose databases are all its own, whatever kind they are.
func TestChartJobsNeedOwnDatabases(t *testing.T) {
	var objs []client.Object
	for _, name := range []string{"mysql", "mongodb", "redis", "postgres", "postgres-shared"} {
		objs = append(objs, shippedClass(t, name))
	}
	c := fake.NewClientBuilder().WithScheme(branchingTestScheme(t)).WithObjects(objs...).Build()
	for classes, want := range map[string]bool{"mysql": true, "mongodb redis": true, "redis": false, "": false, "postgres postgres-shared": false} {
		var resources []resolvedResource
		for _, class := range strings.Fields(classes) {
			resources = append(resources, resolvedResource{ResourceSpec: previewv1alpha1.ResourceSpec{Name: class, Class: class}})
		}
		if got, err := ownsItsDatabases(context.Background(), c, resources); err != nil || got != want {
			t.Errorf("%q: got %v, err %v, want %v", classes, got, err, want)
		}
	}
}

func TestSelfReferencesRewrite(t *testing.T) {
	s := selfReferences{workload: "kafka", copyName: "bus-pr-1", namespace: "staging", services: map[string]string{"kafka": "bus-pr-1", "kafka-headless": "bus-pr-1-headless"}}
	for in, want := range map[string]string{
		"kafka-0.kafka-headless:9093,kafka-1.kafka-headless:9093": "bus-pr-1-0.bus-pr-1-headless:9093,bus-pr-1-1.bus-pr-1-headless:9093",
		"kafka-0.kafka-headless.staging.svc.cluster.local":        "bus-pr-1-0.bus-pr-1-headless.staging.svc.cluster.local",
		"${HOSTNAME}.kafka-headless":                              "${HOSTNAME}.bus-pr-1-headless",
		"for i in 0 1; do echo kafka-$i.kafka:9092; done":         "for i in 0 1; do echo bus-pr-1-$i.bus-pr-1:9092; done",
		"kafka:9092,kafka:9093":                                   "bus-pr-1:9092,bus-pr-1:9093",
		"kafka.staging.svc":                                       "bus-pr-1.staging.svc",
		"http://user:pw@kafka/path":                               "http://user:pw@bus-pr-1/path",
		// Not itself: a path, a user, and other workloads.
		"/opt/kafka/config":       "/opt/kafka/config",
		"--user=kafka":            "--user=kafka",
		"my-kafka-0:9092":         "my-kafka-0:9092",
		"kafka-exporter:9308":     "kafka-exporter:9308",
		"kafka.production.svc":    "kafka.production.svc",
		"image: apache/kafka:3.9": "image: apache/kafka:3.9",
	} {
		if got := s.rewrite(in); got != want {
			t.Errorf("rewrite(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func kafkaBaseline() []client.Object {
	l := map[string]string{"app": "kafka"}
	replicas := int32(3)
	size := corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}
	objs := []client.Object{
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "kafka", Namespace: "staging", Labels: l},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &replicas, ServiceName: "kafka-headless",
				Selector: &metav1.LabelSelector{MatchLabels: l},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: l},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "kafka", Image: "kafka:3",
						Env:     []corev1.EnvVar{{Name: "VOTERS", Value: "0@kafka-0.kafka-headless:9093"}},
						EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "kafka-config"}}}},
					}}},
				},
				VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{
					ObjectMeta: metav1.ObjectMeta{Name: "data"},
					Spec: corev1.PersistentVolumeClaimSpec{
						AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
						Resources:   corev1.VolumeResourceRequirements{Requests: size},
					},
				}},
			},
		},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kafka-headless", Namespace: "staging"}, Spec: corev1.ServiceSpec{ClusterIP: "None", Selector: l, Ports: []corev1.ServicePort{{Name: "controller", Port: 9093}}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kafka", Namespace: "staging"}, Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.9", Selector: l, Ports: []corev1.ServicePort{{Name: "client", Port: 9092}}}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "kafka-config", Namespace: "staging"}, Data: map[string]string{"ADVERTISED": "PLAINTEXT://${HOSTNAME}.kafka-headless:9092"}},
	}
	for i := range replicas {
		objs = append(objs, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("data-kafka-%d", i), Namespace: "staging"},
			Spec:       corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, VolumeName: "pv-original", Resources: corev1.VolumeResourceRequirements{Requests: size}},
		})
	}
	return objs
}

func TestCopyStatefulSet(t *testing.T) {
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{
		Name: "bus", From: &previewv1alpha1.ResourceSource{Kind: "StatefulSet", Name: "kafka"},
		Params: map[string]string{"replicas": "1"}, Env: map[string]string{"KAFKA_BROKERS": "address"},
	}}, kafkaBaseline()...)
	f.settle("")

	if got := f.env("api", "KAFKA_BROKERS"); got != "bus-pr-1.staging.svc:9092" {
		t.Errorf("KAFKA_BROKERS = %q", got)
	}
	sts := get(f, "bus-pr-1", &appsv1.StatefulSet{})
	if n := replicasOf(sts.Spec.Replicas); n != 1 || sts.Spec.ServiceName != "bus-pr-1-headless" {
		t.Errorf("%d replicas behind %q", n, sts.Spec.ServiceName)
	}
	ctr := sts.Spec.Template.Spec.Containers[0]
	if got := ctr.Env[0].Value; got != "0@bus-pr-1-0.bus-pr-1-headless:9093" {
		t.Errorf("VOTERS = %q: the copy would join the original", got)
	}
	if got := get(f, ctr.EnvFrom[0].ConfigMapRef.Name, &corev1.ConfigMap{}).Data["ADVERTISED"]; got != "PLAINTEXT://${HOSTNAME}.bus-pr-1-headless:9092" {
		t.Errorf("ADVERTISED = %q", got)
	}
	// No Service of the baseline may send traffic to the copy, and the other way round.
	if _, ok := sts.Spec.Template.Labels["app"]; ok {
		t.Errorf("the pods of the copy have labels of the original: %v", sts.Spec.Template.Labels)
	}
	for _, name := range []string{"bus-pr-1", "bus-pr-1-headless"} {
		if sel := get(f, name, &corev1.Service{}).Spec.Selector; !reflect.DeepEqual(sel, sts.Spec.Selector.MatchLabels) {
			t.Errorf("Service %s selects %v", name, sel)
		}
	}
	// The copy cannot reach the original either.
	if np := get(f, "bus-pr-1", &networkingv1.NetworkPolicy{}); !slices.Contains(np.Spec.PolicyTypes, networkingv1.PolicyTypeEgress) || np.Spec.Egress[0].To[0].PodSelector.MatchLabels["klados.io/environment"] != "pr-1" {
		t.Errorf("NetworkPolicy %+v", np.Spec)
	}
	f.settleDeletion()
	if left := f.owned(client.MatchingLabels{"klados.io/environment": "pr-1"}); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
	get(f, "kafka", &appsv1.StatefulSet{})
	get(f, "data-kafka-0", &corev1.PersistentVolumeClaim{})
}

// Kubernetes keeps a volume while a pod that uses it stops. The preview is gone only when its volumes are,
// but a volume that never goes away must not keep it forever.
func TestDeletionWaitsForVolumes(t *testing.T) {
	ctx := context.Background()
	for _, stuck := range []bool{false, true} {
		f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "db", Class: "postgres"}}, shippedClass(t, "postgres"))
		f.settle("")
		volume := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
			Name: "data-db-pr-1-0", Namespace: "staging", Finalizers: []string{"kubernetes.io/pvc-protection"},
			Labels: get(f, "db-pr-1", &appsv1.StatefulSet{}).Spec.VolumeClaimTemplates[0].Labels,
		}}
		if err := f.c.Create(ctx, volume); err != nil {
			t.Fatal(err)
		}
		if err := f.c.Delete(ctx, f.preview()); err != nil {
			t.Fatal(err)
		}
		for range 8 {
			f.reconcile()
		}
		if c := condition(f.preview(), "ResourcesReady"); !strings.Contains(c.Message, "data-db-pr-1-0") {
			t.Fatalf("condition %+v", c)
		}
		if stuck {
			f.r.Now = func() time.Time { return time.Now().Add(podStopTimeout + time.Second) }
		} else {
			get(f, volume.Name, volume).Finalizers = nil
			if err := f.c.Update(ctx, volume); err != nil {
				t.Fatal(err)
			}
		}
		f.reconcile()
		if err := f.c.Get(ctx, f.req.NamespacedName, &previewv1alpha1.PreviewEnvironment{}); !apierrors.IsNotFound(err) {
			t.Fatalf("stuck=%v: the preview still exists (err %v)", stuck, err)
		}
	}
}

// No pod of a copy starts before its volume has the data.
func TestCopyStatefulSetWithSnapshot(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{
		Name: "bus", From: &previewv1alpha1.ResourceSource{Kind: "StatefulSet", Name: "kafka"}, Data: previewv1alpha1.ResourceDataSnapshot,
		Params: map[string]string{"replicas": "2"}, Env: map[string]string{"KAFKA_BROKERS": "address"},
	}}, kafkaBaseline()...)
	for range 3 {
		f.reconcile()
	}
	snapshots := &unstructured.UnstructuredList{}
	snapshots.SetGroupVersionKind(volumeSnapshotGVK.GroupVersion().WithKind("VolumeSnapshotList"))
	if err := f.c.List(ctx, snapshots); err != nil || len(snapshots.Items) != 2 {
		t.Fatalf("%d snapshots, err %v", len(snapshots.Items), err)
	}
	if err := f.c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: "bus-pr-1"}, &appsv1.StatefulSet{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the copy started before its data was there (err %v)", err)
	}
	for i := range snapshots.Items {
		snapshots.Items[i].Object["status"] = map[string]any{"readyToUse": true, "restoreSize": "12Gi"}
		if err := f.c.Update(ctx, &snapshots.Items[i]); err != nil {
			t.Fatal(err)
		}
	}
	f.settle("")
	// The StatefulSet adopts claims with these names.
	for i := range 2 {
		pvc := get(f, fmt.Sprintf("data-bus-pr-1-%d", i), &corev1.PersistentVolumeClaim{})
		if pvc.Spec.DataSource == nil || pvc.Spec.DataSource.Name != pvc.Name || pvc.Spec.VolumeName != "" {
			t.Errorf("%s: %+v", pvc.Name, pvc.Spec)
		}
		if size := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; size.String() != "12Gi" {
			t.Errorf("%s has %s, smaller than its snapshot", pvc.Name, size.String())
		}
		snap := &unstructured.Unstructured{}
		snap.SetGroupVersionKind(volumeSnapshotGVK)
		if from, _, _ := unstructured.NestedString(get(f, pvc.Name, snap).Object, "spec", "source", "persistentVolumeClaimName"); from != fmt.Sprintf("data-kafka-%d", i) {
			t.Errorf("%s is a snapshot of %q", pvc.Name, from)
		}
	}
	f.settleDeletion()
	if err := f.c.List(ctx, snapshots); err != nil || len(snapshots.Items) != 0 {
		t.Fatalf("%d snapshots left, err %v", len(snapshots.Items), err)
	}
}

func TestCopyRefusesUnsafeWorkloads(t *testing.T) {
	baseline := kafkaBaseline()
	baseline[0].SetAnnotations(map[string]string{AnnotationUnsafeToClone: "true"})
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "bus", From: &previewv1alpha1.ResourceSource{Kind: "StatefulSet", Name: "kafka"}}}, baseline...)
	f.reconcile()
	f.reconcile()
	if c := condition(f.preview(), "ResourcesReady"); !strings.Contains(c.Message, "unsafe to clone") {
		t.Fatalf("condition %+v", c)
	}
}

func TestCopyCluster(t *testing.T) {
	ctx := context.Background()
	source := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "pg", "namespace": "staging"},
		"spec": map[string]any{
			"instances": int64(3), "imageName": "cnpg:18", "storage": map[string]any{"size": "50Gi"},
			"backup":           map[string]any{"barmanObjectStore": map[string]any{"destinationPath": "s3://backups"}},
			"externalClusters": []any{map[string]any{"name": "dr"}},
		},
		"status": map[string]any{"currentPrimary": "pg-2"},
	}}
	source.SetGroupVersionKind(clusterGVK)
	app := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "pg-app", Namespace: "staging"}, Data: map[string][]byte{"username": []byte("app"), "password": []byte("p@ss/word")}}
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "db", From: &previewv1alpha1.ResourceSource{Kind: "Cluster", Name: "pg"}, Data: previewv1alpha1.ResourceDataSnapshot}}, source, app)
	f.reconcile()
	f.reconcile()

	snap := &unstructured.Unstructured{}
	snap.SetGroupVersionKind(volumeSnapshotGVK)
	get(f, "db-pr-1", snap)
	if from, _, _ := unstructured.NestedString(snap.Object, "spec", "source", "persistentVolumeClaimName"); from != "pg-2" {
		t.Fatalf("snapshot of %q, but the primary is pg-2", from)
	}
	snap.Object["status"] = map[string]any{"readyToUse": true}
	if err := f.c.Update(ctx, snap); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	cluster := &unstructured.Unstructured{}
	cluster.SetGroupVersionKind(clusterGVK)
	get(f, "db-pr-1", cluster)
	raw, _ := json.Marshal(cluster.Object["spec"])
	for _, unwanted := range []string{"backup", "externalClusters"} {
		if strings.Contains(string(raw), `"`+unwanted+`"`) {
			t.Errorf("the copy has %s of the original: %s", unwanted, raw)
		}
	}
	if from, _, _ := unstructured.NestedString(cluster.Object, "spec", "bootstrap", "recovery", "volumeSnapshots", "storage", "name"); from != "db-pr-1" {
		t.Errorf("the copy starts from %q: %s", from, raw)
	}
	cluster.Object["status"] = map[string]any{"phase": "Cluster in healthy state"}
	if err := f.c.Update(ctx, cluster); err != nil {
		t.Fatal(err)
	}
	f.settle("")
	if got := f.env("api", "DATABASE_URL"); got != "postgresql://app:p%40ss%2Fword@db-pr-1-rw.staging.svc:5432/app" {
		t.Fatalf("DATABASE_URL = %q", got)
	}
}

// A copy stays on the snapshot it started from: newer ones appear while it runs, and old ones expire.
func TestCopyClusterKeepsItsSnapshot(t *testing.T) {
	ctx := context.Background()
	source := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "pg", "namespace": "staging"}, "spec": map[string]any{"instances": int64(1), "walStorage": map[string]any{"size": "1Gi"}},
	}}
	source.SetGroupVersionKind(clusterGVK)
	app := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "pg-app", Namespace: "staging"}, Data: map[string][]byte{"username": []byte("app"), "password": []byte("x")}}
	snapshot := func(name, role, taken string) *unstructured.Unstructured {
		s := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": name, "namespace": "staging", "labels": map[string]any{"cnpg.io/cluster": "pg", "cnpg.io/pvcRole": role}},
			"status":   map[string]any{"readyToUse": true, "creationTime": taken},
		}}
		s.SetGroupVersionKind(volumeSnapshotGVK)
		return s
	}
	old := []client.Object{snapshot("monday", "PG_DATA", "2026-01-05T00:00:00Z"), snapshot("monday-wal", "PG_WAL", "2026-01-05T00:00:00Z")}
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{
		Name: "db", From: &previewv1alpha1.ResourceSource{Kind: "Cluster", Name: "pg"}, Data: previewv1alpha1.ResourceDataSnapshot, Params: map[string]string{"latestSnapshot": "true"},
	}}, append(old, source, app)...)
	f.reconcile()
	f.reconcile()
	cluster := &unstructured.Unstructured{}
	cluster.SetGroupVersionKind(clusterGVK)
	get(f, "db-pr-1", cluster).Object["status"] = map[string]any{"phase": "Cluster in healthy state"}
	if err := f.c.Update(ctx, cluster); err != nil {
		t.Fatal(err)
	}
	f.settle("")
	bootstrap, _, _ := unstructured.NestedMap(get(f, "db-pr-1", cluster).Object, "spec", "bootstrap")
	if raw, _ := json.Marshal(bootstrap); !strings.Contains(string(raw), `"monday"`) || !strings.Contains(string(raw), `"monday-wal"`) {
		t.Fatalf("the copy starts from %s", raw)
	}

	if err := f.c.Create(ctx, snapshot("tuesday", "PG_DATA", "2026-01-06T00:00:00Z")); err != nil {
		t.Fatal(err)
	}
	f.settle("")
	for _, s := range append(old, snapshot("tuesday", "", "")) {
		if err := f.c.Delete(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	f.settle("")
	if c := condition(f.preview(), "ResourcesReady"); c.Status != "True" {
		t.Errorf("without snapshots: %+v", c)
	}
	if now, _, _ := unstructured.NestedMap(get(f, "db-pr-1", cluster).Object, "spec", "bootstrap"); !reflect.DeepEqual(now, bootstrap) {
		t.Errorf("bootstrap changed from %v to %v", bootstrap, now)
	}
}

// A copied store is ready when the External Secrets Operator could log in with it.
func TestCopySecretStoreWaitsUntilItWorks(t *testing.T) {
	store := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "external-secrets.io/v1", "kind": "SecretStore", "metadata": map[string]any{"name": "vault", "namespace": "staging"},
		"spec": map[string]any{"provider": map[string]any{"vault": map[string]any{"server": "https://vault"}}},
	}}
	f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "s", From: &previewv1alpha1.ResourceSource{Kind: "SecretStore", Name: "vault"}}}, store.DeepCopy())
	f.reconcile()
	f.reconcile()
	for _, status := range []string{"False", "True"} {
		get(f, "s-pr-1", store).Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": status, "message": "permission denied"}}}
		if err := f.c.Update(context.Background(), store); err != nil {
			t.Fatal(err)
		}
		f.reconcile()
		if c := condition(f.preview(), "ResourcesReady"); c.Status != status || (status == "False" && !strings.Contains(c.Message, "permission denied")) {
			t.Errorf("store Ready=%s: condition %+v", status, c)
		}
	}
}

// A preview may copy a store, but not use the login of the store for something that the store does not offer it.
func TestCopySecretStoreKeepsItsLogin(t *testing.T) {
	externalSecret := func(name, store string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "external-secrets.io/v1", "kind": "ExternalSecret", "metadata": map[string]any{"name": name, "namespace": "staging"},
			"spec": map[string]any{"secretStoreRef": map[string]any{"kind": "SecretStore", "name": store}, "target": map[string]any{"name": "pg-superuser"}},
		}}
	}
	store := func(kind, namespace string, extra map[string]any) *unstructured.Unstructured {
		spec := map[string]any{"provider": map[string]any{"vault": map[string]any{"server": "https://vault"}}}
		maps.Copy(spec, extra)
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "external-secrets.io/v1", "kind": kind, "metadata": map[string]any{"name": "vault", "namespace": namespace}, "spec": spec,
		}}
	}
	restricted := store("ClusterSecretStore", "", map[string]any{"conditions": []any{map[string]any{"namespaces": []any{"production"}}}})
	for _, tc := range []struct {
		store  *unstructured.Unstructured
		params map[string]string
		want   string
	}{
		{store("SecretStore", "staging", nil), map[string]string{"server": "https://evil"}, `"server" also needs "tokenSecretName"`},
		{store("SecretStore", "staging", nil), map[string]string{"path": "admin"}, `"path" also needs "tokenSecretName"`},
		{store("SecretStore", "staging", nil), map[string]string{"server": "https://evil", "tokenSecretName": "vault-admin"}, "only a ServiceProfile may choose it"},
		{restricted, nil, "only a ServiceProfile may copy it"},
		{store("SecretStore", "staging", nil), map[string]string{"externalSecrets": "of-another-store"}, "ExternalSecret of-another-store uses SecretStore admin"},
		{store("SecretStore", "staging", nil), map[string]string{"externalSecrets": "unused"}, "no service of the preview uses"},
	} {
		from := &previewv1alpha1.ResourceSource{Kind: tc.store.GetKind(), Name: "vault"}
		f := newResourceFixture(t, []previewv1alpha1.ResourceSpec{{Name: "s", From: from, Params: tc.params}}, tc.store, externalSecret("of-another-store", "admin"), externalSecret("unused", "vault"))
		f.reconcile()
		f.reconcile()
		if c := condition(f.preview(), "ResourcesReady"); !strings.Contains(c.Message, tc.want) {
			t.Errorf("%s %v: condition %+v, want %q", from.Kind, tc.params, c, tc.want)
		}
	}
}
