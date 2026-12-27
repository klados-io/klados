package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestEphemeralPostgresStorageTLSAndSleep(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&appsv1.Deployment{}, &batchv1.Job{}).Build()
	preview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
		Spec: previewv1alpha1.PreviewEnvironmentSpec{
			BaseNamespace: "staging",
			Postgres:      &previewv1alpha1.PostgresSpec{Mode: previewv1alpha1.PostgresModeEphemeralSchema},
		},
	}
	provision := func(opts Options) Result {
		t.Helper()
		res, err := ProvisionAll(ctx, c, preview, opts)
		if err != nil {
			t.Fatal(err)
		}
		preview.Status.PostgresDatabases = []previewv1alpha1.PostgresDatabaseStatus{{Mode: res[0].Mode, Database: res[0].DatabaseName, Ready: res[0].Ready}}
		return res[0]
	}
	server := func() *appsv1.Deployment {
		t.Helper()
		d := &appsv1.Deployment{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: "pg-ephem-pr-1"}, d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	setAvailable := func(n int32) {
		t.Helper()
		d := server()
		d.Status.AvailableReplicas = n
		if err := c.Status().Update(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	// settle finishes the init Job when there is one, and reports whether there was.
	settle := func() (Result, bool) {
		t.Helper()
		setAvailable(1)
		if res := provision(Options{}); res.Ready {
			return res, false
		}
		job := &batchv1.Job{}
		if err := c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: "prev-pg-init-pr-1"}, job); err != nil {
			t.Fatal(err)
		}
		job.Status.Succeeded = 1
		if err := c.Status().Update(ctx, job); err != nil {
			t.Fatal(err)
		}
		return provision(Options{}), true
	}

	provision(Options{})
	if res, _ := settle(); !res.Ready || strings.Contains(res.ConnectionURL, "sslmode") {
		t.Fatalf("got %+v", res)
	}
	provision(Options{Asleep: true})
	if *server().Spec.Replicas != 1 {
		t.Fatal("without a volume the pod must keep running, or its data is lost")
	}

	preview.Spec.Postgres.Storage = &previewv1alpha1.PostgresStorageSpec{Size: "1Gi"}
	preview.Spec.Postgres.TLS = &previewv1alpha1.PostgresTLSSpec{Enabled: true}
	if provision(Options{}).Ready {
		t.Fatal("the pod with the new volume is not up yet")
	}
	pvc := &corev1.PersistentVolumeClaim{}
	pvcKey := types.NamespacedName{Namespace: "staging", Name: "pg-ephem-pr-1"}
	if err := c.Get(ctx, pvcKey, pvc); err != nil {
		t.Fatal(err)
	}
	res, initialized := settle()
	if !initialized || !res.Ready {
		t.Fatalf("a new volume is empty, so the database needs a new init Job: %+v", res)
	}
	if !strings.HasSuffix(res.ConnectionURL, "?sslmode=require") || res.EnvVars["DATABASE_URL"] != res.ConnectionURL {
		t.Fatalf("got URL %q, env %v", res.ConnectionURL, res.EnvVars)
	}
	d := server()
	args := d.Spec.Template.Spec.Containers[0].Args
	if d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || slices.Contains(args, "fsync=off") || !slices.Contains(args, "ssl=on") {
		t.Fatalf("strategy %q, args %v", d.Spec.Strategy.Type, args)
	}
	sec := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "staging", Name: "pg-ephem-tls-pr-1"}, sec); err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(sec.Data["tls.crt"], sec.Data["tls.key"])
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.VerifyHostname("pg-ephem-pr-1.staging.svc") != nil {
		t.Fatalf("certificate does not cover the Service: %v", err)
	}

	if !provision(Options{Asleep: true}).Ready || *server().Spec.Replicas != 0 {
		t.Fatal("with a volume the pod sleeps and still counts as ready")
	}
	setAvailable(0)
	if provision(Options{}).Ready || *server().Spec.Replicas != 1 {
		t.Fatal("waking must wait for the pod")
	}
	if res, initialized := settle(); initialized || !res.Ready {
		t.Fatalf("the data survived, so no init Job may run: %+v", res)
	}

	preview.Spec.Postgres.Storage.Size = "2Gi"
	provision(Options{})
	if err := c.Get(ctx, pvcKey, pvc); err != nil || pvc.Spec.Resources.Requests.Storage().String() != "2Gi" {
		t.Fatalf("size %s, err %v", pvc.Spec.Resources.Requests.Storage(), err)
	}
	if done, err := TeardownAll(ctx, c, preview); err != nil || !done {
		t.Fatalf("teardown: done=%v err=%v", done, err)
	}
	for _, obj := range []client.Object{pvc, sec} {
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err == nil {
			t.Errorf("%s left after teardown", obj.GetName())
		}
	}
}
