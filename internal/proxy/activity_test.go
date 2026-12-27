package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestLongStreamKeepsPreviewActive(t *testing.T) {
	s := runtime.NewScheme()
	_ = previewv1alpha1.AddToScheme(s)
	p := &previewv1alpha1.PreviewEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "app"}}
	p.Status.Phase = previewv1alpha1.PhaseReady
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(p).WithStatusSubresource(p).Build()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 30; i++ {
			_, _ = io.WriteString(w, "data: x\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	}))
	defer up.Close()
	h, err := NewHandler(c, Config{ProxyBaseDomain: "p.example", UpstreamURL: up.URL, ActivityTouchInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL, nil)
	req.Host = "pr-1.p.example"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	got := &previewv1alpha1.PreviewEnvironment{}
	_ = c.Get(context.Background(), types.NamespacedName{Namespace: "app", Name: "pr-1"}, got)
	last, _ := time.Parse(time.RFC3339, got.Annotations[AnnotationLastActiveAt])
	if time.Since(last) > 2*time.Second {
		t.Fatal("activity was not refreshed while the stream was open")
	}
}
