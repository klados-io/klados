package manifestdiff

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestAudit_LiveBaselineStripsDeprecatedServiceAccountAndProbesOther(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = appsv1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)

	liveDep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "staging"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "api"}},
				Spec: corev1.PodSpec{
					ServiceAccountName:       "api-sa",
					DeprecatedServiceAccount: "api-sa", // Kubernetes apiserver populates this automatically
					Containers: []corev1.Container{{
						Name:  "api",
						Image: "ghcr.io/org/api:1",
					}},
				},
			},
		},
	}
	liveSA := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "api-sa", Namespace: "staging"},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(liveDep, liveSA).Build()

	headYAML := `
apiVersion: v1
kind: ServiceAccount
metadata:
  name: api-sa
  namespace: staging
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
  namespace: staging
spec:
  selector:
    matchLabels:
      app: api
  template:
    metadata:
      labels:
        app: api
    spec:
      serviceAccountName: api-sa
      containers:
        - name: api
          image: ghcr.io/org/api:2
`
	head := NewManifestSet()
	if err := head.AddYAML([]byte(headYAML), "staging"); err != nil {
		t.Fatalf("AddYAML: %v", err)
	}
	base, err := FetchLiveBaseline(context.Background(), c, "staging", head)
	if err != nil {
		t.Fatalf("FetchLiveBaseline: %v", err)
	}
	res, err := ComputeDiff(base, head)
	if err != nil {
		t.Fatalf("ComputeDiff: %v", err)
	}
	if len(res.Services) != 1 || res.Services[0].Manifest == nil || res.Services[0].Manifest.PodSpecPatch == nil {
		t.Fatalf("expected patched api service, got %+v", res.Services)
	}
	patchStr := string(res.Services[0].Manifest.PodSpecPatch.Raw)
	if strings.Contains(patchStr, `"serviceAccount"`) {
		t.Fatalf("PodSpecPatch must not emit deprecated serviceAccount:null: %s", patchStr)
	}
	for _, u := range res.Summary.Unsupported {
		if u.Kind == "ServiceAccount" && u.Name == "api-sa" && u.Action == "added" {
			t.Fatalf("pre-existing live ServiceAccount/api-sa should not be reported as [added]: %+v", u)
		}
	}
}

func TestAudit_SecondaryServiceDoesNotOverwritePrimaryServiceName(t *testing.T) {
	baseYAML := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: api
  namespace: staging
spec:
  selector:
    matchLabels:
      app: api
  template:
    metadata:
      labels:
        app: api
    spec:
      containers:
        - name: api
          image: ghcr.io/org/api:1
---
apiVersion: v1
kind: Service
metadata:
  name: api
  namespace: staging
spec:
  selector:
    app: api
  ports:
    - port: 80
---
apiVersion: v1
kind: Service
metadata:
  name: api-metrics
  namespace: staging
spec:
  selector:
    app: api
  ports:
    - port: 9090
`
	headYAML := strings.Replace(baseYAML, "ghcr.io/org/api:1", "ghcr.io/org/api:2", 1)

	base := NewManifestSet()
	head := NewManifestSet()
	if err := base.AddYAML([]byte(baseYAML), "staging"); err != nil {
		t.Fatal(err)
	}
	if err := head.AddYAML([]byte(headYAML), "staging"); err != nil {
		t.Fatal(err)
	}
	res, err := ComputeDiff(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Services) != 1 {
		t.Fatalf("expected 1 patched service, got %+v", res.Services)
	}
	if res.Services[0].EffectiveServiceName() != "api" {
		t.Fatalf("secondary Service 'api-metrics' overwrote primary ServiceName: got ServiceName=%q EffectiveServiceName=%q", res.Services[0].ServiceName, res.Services[0].EffectiveServiceName())
	}
}

func TestAudit_HelmOptionFlagInjectionRejected(t *testing.T) {
	if _, err := RenderHelmChart(context.Background(), HelmRenderOptions{
		ChartPath:   "./chart",
		ReleaseName: "--post-renderer=/tmp/evil",
	}); err == nil {
		t.Fatalf("expected leading-dash ReleaseName to be rejected")
	}
	if _, err := RenderHelmChartAtGitRef(context.Background(), "--output=/tmp/pwn", HelmRenderOptions{
		ChartPath: "./chart",
	}); err == nil {
		t.Fatalf("expected leading-dash gitRef to be rejected")
	}
}

func TestAudit_ApplyDiffToSpecUpdatesPatchImageWithSwap(t *testing.T) {
	spec := &previewv1alpha1.PreviewEnvironmentSpec{
		Services: []previewv1alpha1.ServiceOverride{{
			TargetService: "api",
			Image:         "ghcr.io/org/api:pr-99",
		}},
	}
	diff := &DiffResult{
		Services: []previewv1alpha1.ServiceOverride{{
			TargetService: "api",
			Manifest: &previewv1alpha1.ServiceManifestOverride{
				PodSpecPatch: &runtime.RawExtension{
					Raw: []byte(`{"containers":[{"name":"api","image":"ghcr.io/org/api:pr-1","env":[{"name":"FOO","value":"bar"}]}]}`),
				},
			},
		}},
	}
	ApplyDiffToSpec(spec, diff)
	patchStr := string(spec.Services[0].Manifest.PodSpecPatch.Raw)
	if !strings.Contains(patchStr, "ghcr.io/org/api:pr-99") || strings.Contains(patchStr, "ghcr.io/org/api:pr-1") {
		t.Fatalf("expected --swap image to replace stale PodSpecPatch container image, got %s", patchStr)
	}
}
