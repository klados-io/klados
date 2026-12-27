package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

func TestAuthHeaderAndCookieLeaveAuthorizationToTheApp(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = previewv1alpha1.AddToScheme(scheme)
	preview := &previewv1alpha1.PreviewEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "pr-1", Namespace: "staging"},
		Status:     previewv1alpha1.PreviewEnvironmentStatus{Phase: previewv1alpha1.PhaseReady},
	}
	var upstreamHeader http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { upstreamHeader = r.Header }))
	defer upstream.Close()
	h, err := NewHandler(fake.NewClientBuilder().WithScheme(scheme).WithObjects(preview).Build(), Config{
		ProxyBaseDomain: "preview.example.com", UpstreamURL: upstream.URL,
		AuthBasic: "dev:pass", AuthHeader: "X-Klados-Authorization", AuthCookie: "klados_auth",
	})
	if err != nil {
		t.Fatal(err)
	}
	do := func(hdr map[string]string) *httptest.ResponseRecorder {
		upstreamHeader = nil
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "pr-1.preview.example.com"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	const login = "Basic ZGV2OnBhc3M=" // dev:pass

	rec := do(map[string]string{"Authorization": login, "X-Forwarded-Proto": "https"})
	cookies := rec.Result().Cookies()
	if rec.Code != 200 || upstreamHeader.Get("Authorization") != "" || len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("login: code %d, upstream %v, cookies %v", rec.Code, upstreamHeader, cookies)
	}
	rec = do(map[string]string{"Authorization": "Bearer app-token", "Cookie": "a=1; klados_auth=" + cookies[0].Value + "; b=2"})
	if rec.Code != 200 || upstreamHeader.Get("Authorization") != "Bearer app-token" || upstreamHeader.Get("Cookie") != "a=1; b=2" {
		t.Fatalf("cookie: code %d, upstream %v", rec.Code, upstreamHeader)
	}
	rec = do(map[string]string{"Authorization": "Bearer app-token", "X-Klados-Authorization": login})
	if rec.Code != 200 || upstreamHeader.Get("Authorization") != "Bearer app-token" || upstreamHeader.Get("X-Klados-Authorization") != "" {
		t.Fatalf("header: code %d, upstream %v", rec.Code, upstreamHeader)
	}
	for _, hdr := range []map[string]string{
		{"Authorization": "Bearer app-token"},
		{"Cookie": "klados_auth=" + login},
		{"Cookie": "klados_auth="},
		{"X-Klados-Authorization": "Basic d3Jvbmc6d3Jvbmc="},
	} {
		if rec := do(hdr); rec.Code != http.StatusUnauthorized || upstreamHeader != nil {
			t.Errorf("%v: code %d", hdr, rec.Code)
		}
	}
	if _, err := NewHandler(nil, Config{ProxyBaseDomain: "x.y", UpstreamURL: "http://u", AuthCookie: "c"}); err == nil {
		t.Error("a login cookie without a credential must be refused")
	}
}
