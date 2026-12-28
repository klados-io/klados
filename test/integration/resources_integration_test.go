//go:build integration

package integration

import (
	"context"
	"fmt"
	"maps"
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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

// runWorkloads plays the controllers that envtest does not have, until the test ends: workloads become ready,
// and Jobs succeed after writing DB and URL as outputs.
func runWorkloads(t *testing.T, ns string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	step := func() {
		deployments, statefulSets, jobs := &appsv1.DeploymentList{}, &appsv1.StatefulSetList{}, &batchv1.JobList{}
		_ = k8sClient.List(ctx, deployments, client.InNamespace(ns))
		for i := range deployments.Items {
			d := &deployments.Items[i]
			if n := *d.Spec.Replicas; d.Status.ObservedGeneration != d.Generation {
				d.Status = appsv1.DeploymentStatus{Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n, ObservedGeneration: d.Generation}
				_ = k8sClient.Status().Update(ctx, d)
			}
		}
		_ = k8sClient.List(ctx, statefulSets, client.InNamespace(ns))
		for i := range statefulSets.Items {
			s := &statefulSets.Items[i]
			if n := *s.Spec.Replicas; s.Status.ObservedGeneration != s.Generation {
				s.Status = appsv1.StatefulSetStatus{Replicas: n, UpdatedReplicas: n, CurrentReplicas: n, ReadyReplicas: n, AvailableReplicas: n, ObservedGeneration: s.Generation}
				_ = k8sClient.Status().Update(ctx, s)
			}
		}
		_ = k8sClient.List(ctx, jobs, client.InNamespace(ns))
		for i := range jobs.Items {
			j := &jobs.Items[i]
			if j.Status.Succeeded > 0 {
				continue
			}
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: j.Name, Namespace: ns, Labels: map[string]string{"job-name": j.Name}},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "hook", Image: "x"}}},
			}
			if err := k8sClient.Create(ctx, pod); err != nil && !apierrors.IsAlreadyExists(err) {
				continue
			}
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "hook", State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{Message: "DB=1\nURL=redis://x:6379/1\n"},
			}}}
			_ = k8sClient.Status().Update(ctx, pod)
			j.Status.Succeeded = 1
			_ = k8sClient.Status().Update(ctx, j)
		}
	}
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
				step()
			}
		}
	}()
}

func createPreview(t *testing.T, ns, name string, resources ...previewv1alpha1.ResourceSpec) {
	t.Helper()
	if err := k8sClient.Create(context.Background(), &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: ns, Services: []previewv1alpha1.ServiceOverride{{TargetService: "api"}}, Resources: resources,
		},
	}); err != nil {
		t.Fatalf("create preview %s: %v", name, err)
	}
}

// waitPreviewReady waits until the controller is done with the current spec of a preview.
func waitPreviewReady(t *testing.T, ns, name string) *previewv1alpha1.PreviewEnvironment {
	t.Helper()
	p := &previewv1alpha1.PreviewEnvironment{}
	eventually(t, 30*time.Second, func() error {
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, p); err != nil {
			return err
		}
		if p.Status.Phase != previewv1alpha1.PhaseReady || p.Status.ObservedGeneration != p.Generation {
			return fmt.Errorf("phase %s, conditions %+v", p.Status.Phase, p.Status.Conditions)
		}
		return nil
	})
	return p
}

// deletePreview deletes a preview and checks that nothing of its resources stays.
func deletePreview(t *testing.T, ns, name string) {
	t.Helper()
	ctx := context.Background()
	p := &previewv1alpha1.PreviewEnvironment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	if err := k8sClient.Delete(ctx, p); err != nil {
		t.Fatalf("delete preview %s: %v", name, err)
	}
	eventually(t, 30*time.Second, func() error {
		if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p); !apierrors.IsNotFound(err) {
			return fmt.Errorf("preview %s still exists (err %v, conditions %+v)", name, err, p.Status.Conditions)
		}
		return nil
	})
	for _, list := range []client.ObjectList{
		&appsv1.StatefulSetList{}, &appsv1.DeploymentList{}, &corev1.ServiceList{}, &corev1.SecretList{},
		&corev1.PersistentVolumeClaimList{}, &networkingv1.NetworkPolicyList{},
	} {
		// The API server keeps some objects for a moment because of finalizers.
		eventually(t, 10*time.Second, func() error {
			if err := k8sClient.List(ctx, list, client.InNamespace(ns), client.MatchingLabels{"klados.io/environment": name}, client.HasLabels{"klados.io/resource"}); err != nil {
				return err
			}
			if n := meta.LenList(list); n > 0 {
				return fmt.Errorf("%d left in %T", n, list)
			}
			return nil
		})
	}
}

// The API server accepts every object of every class that Klados ships, and applying it again changes nothing.
func TestIntegration_ShippedClasses(t *testing.T) {
	ctx := context.Background()
	classes := &previewv1alpha1.ResourceClassList{}
	if err := k8sClient.List(ctx, classes); err != nil || len(classes.Items) == 0 {
		t.Fatalf("%d classes, err %v", len(classes.Items), err)
	}
	for _, class := range classes.Items {
		t.Run(class.Name, func(t *testing.T) {
			t.Parallel()
			ns := createTestNamespace(t, "class")
			seedBaselineApp(t, ns, "api")
			runWorkloads(t, ns)
			if err := k8sClient.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: ns},
				StringData: map[string]string{"username": "u", "password": "p"},
			}); err != nil {
				t.Fatal(err)
			}
			res := previewv1alpha1.ResourceSpec{Name: "it", Class: class.Name, Params: map[string]string{}}
			for param, def := range class.Spec.Params {
				if def.Default == nil {
					res.Params[param] = "x"
				}
			}
			if err := k8sClient.Create(ctx, &previewv1alpha1.ServiceProfile{
				ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: ns},
				Spec:       previewv1alpha1.ServiceProfileSpec{Resources: []previewv1alpha1.ResourceSpec{res}},
			}); err != nil {
				t.Fatal(err)
			}
			createPreview(t, ns, "pr-1")
			p := waitPreviewReady(t, ns, "pr-1")

			versions := func() map[string]string {
				out := map[string]string{}
				for _, o := range p.Status.Resources[0].Objects {
					u := &unstructured.Unstructured{}
					u.SetAPIVersion(o.APIVersion)
					u.SetKind(o.Kind)
					if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: o.Name}, u); err != nil {
						t.Fatalf("%s %s: %v", o.Kind, o.Name, err)
					}
					out[o.Kind+"/"+o.Name] = u.GetResourceVersion()
				}
				return out
			}
			before := versions()
			p.Spec.EnvOverrides = []previewv1alpha1.EnvVarOverride{{Name: "A", Value: "b"}}
			if err := k8sClient.Update(ctx, p); err != nil {
				t.Fatal(err)
			}
			waitPreviewReady(t, ns, "pr-1")
			if after := versions(); !maps.Equal(before, after) {
				t.Errorf("the second reconcile changed objects:\nbefore %v\nafter  %v", before, after)
			}
			deletePreview(t, ns, "pr-1")
		})
	}
}

// Kubernetes refuses changes to most fields of a StatefulSet. A preview that runs must survive a class whose
// volumes change, and still get the changes that are possible.
func TestIntegration_ClassChangesWhileAPreviewRuns(t *testing.T) {
	ctx := context.Background()
	ns := createTestNamespace(t, "class-edit")
	seedBaselineApp(t, ns, "api")
	runWorkloads(t, ns)
	class := &previewv1alpha1.ResourceClass{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: "postgres"}, class); err != nil {
		t.Fatal(err)
	}
	class.ObjectMeta = metav1.ObjectMeta{Name: "postgres-edited"}
	if err := k8sClient.Create(ctx, class); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, class) })
	createPreview(t, ns, "pr-1", previewv1alpha1.ResourceSpec{Name: "db", Class: class.Name})
	waitPreviewReady(t, ns, "pr-1")

	param := func(name, value string) {
		p := class.Spec.Params[name]
		p.Default = &value
		class.Spec.Params[name] = p
	}
	param("storage", "7Gi")
	param("image", "docker.io/library/postgres:17-alpine")
	if err := k8sClient.Update(ctx, class); err != nil {
		t.Fatal(err)
	}
	sts := &appsv1.StatefulSet{}
	eventually(t, 20*time.Second, func() error {
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "db-pr-1"}, sts); err != nil {
			return err
		}
		if image := sts.Spec.Template.Spec.Containers[0].Image; image != "docker.io/library/postgres:17-alpine" {
			return fmt.Errorf("image %s", image)
		}
		return nil
	})
	if size := sts.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests.Storage().String(); size == "7Gi" {
		t.Fatal("the volumes changed, which Kubernetes does not allow: this test proves nothing")
	}
	waitPreviewReady(t, ns, "pr-1")
	deletePreview(t, ns, "pr-1")
}

func TestIntegration_CopyStatefulSetWithItsData(t *testing.T) {
	ctx := context.Background()
	ns := createTestNamespace(t, "copy")
	seedBaselineApp(t, ns, "api")
	runWorkloads(t, ns)
	labels := map[string]string{"app": "kafka"}
	replicas := int32(2)
	claim := corev1.PersistentVolumeClaimSpec{
		AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}},
	}
	objs := []client.Object{
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "kafka", Namespace: ns},
			Spec:       corev1.ServiceSpec{ClusterIP: "None", Selector: labels, Ports: []corev1.ServicePort{{Name: "client", Port: 9092}}},
		},
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "kafka", Namespace: ns},
			Spec: appsv1.StatefulSetSpec{
				Replicas: &replicas, ServiceName: "kafka", Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name: "kafka", Image: "apache/kafka:3.9.0",
						Env:          []corev1.EnvVar{{Name: "VOTERS", Value: "0@kafka-0.kafka:9093,1@kafka-1.kafka:9093"}},
						VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
					}}},
				},
				VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}, Spec: claim}},
			},
		},
	}
	for i := range replicas {
		objs = append(objs, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("data-kafka-%d", i), Namespace: ns}, Spec: claim})
	}
	for _, o := range objs {
		if err := k8sClient.Create(ctx, o); err != nil {
			t.Fatalf("create %T: %v", o, err)
		}
	}
	createPreview(t, ns, "pr-1", previewv1alpha1.ResourceSpec{
		Name: "bus", From: &previewv1alpha1.ResourceSource{Kind: "StatefulSet", Name: "kafka"},
		Data: previewv1alpha1.ResourceDataSnapshot, Env: map[string]string{"KAFKA_BROKERS": "address"},
	})
	snapshots := &unstructured.UnstructuredList{}
	snapshots.SetGroupVersionKind(schema.GroupVersionKind{Group: "snapshot.storage.k8s.io", Version: "v1", Kind: "VolumeSnapshotList"})
	eventually(t, 20*time.Second, func() error {
		if err := k8sClient.List(ctx, snapshots, client.InNamespace(ns)); err != nil || len(snapshots.Items) != 2 {
			return fmt.Errorf("%d snapshots, err %v", len(snapshots.Items), err)
		}
		return nil
	})
	for i := range snapshots.Items {
		snapshots.Items[i].Object["status"] = map[string]any{"readyToUse": true, "restoreSize": "10Gi"}
		if err := k8sClient.Status().Update(ctx, &snapshots.Items[i]); err != nil {
			t.Fatal(err)
		}
	}
	waitPreviewReady(t, ns, "pr-1")

	sts := &appsv1.StatefulSet{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "bus-pr-1"}, sts); err != nil {
		t.Fatal(err)
	}
	if voters := sts.Spec.Template.Spec.Containers[0].Env[0].Value; voters != "0@bus-pr-1-0.bus-pr-1:9093,1@bus-pr-1-1.bus-pr-1:9093" {
		t.Errorf("VOTERS = %q", voters)
	}
	for i := range replicas {
		pvc := &corev1.PersistentVolumeClaim{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: fmt.Sprintf("data-bus-pr-1-%d", i)}, pvc); err != nil {
			t.Fatal(err)
		}
		if pvc.Spec.DataSource == nil || pvc.Spec.DataSource.Kind != "VolumeSnapshot" {
			t.Errorf("%s starts empty", pvc.Name)
		}
	}
	// The pvc-protection finalizer has no controller in envtest.
	go func() {
		for range 100 {
			pvcs := &corev1.PersistentVolumeClaimList{}
			_ = k8sClient.List(ctx, pvcs, client.InNamespace(ns))
			for i := range pvcs.Items {
				if pvc := &pvcs.Items[i]; !pvc.DeletionTimestamp.IsZero() {
					pvc.Finalizers = nil
					_ = k8sClient.Update(ctx, pvc)
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	deletePreview(t, ns, "pr-1")
	if err := k8sClient.List(ctx, snapshots, client.InNamespace(ns)); err != nil || len(snapshots.Items) != 0 {
		t.Fatalf("%d snapshots left, err %v", len(snapshots.Items), err)
	}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "data-kafka-0"}, &corev1.PersistentVolumeClaim{}); err != nil {
		t.Fatalf("the volume of the original: %v", err)
	}
}
