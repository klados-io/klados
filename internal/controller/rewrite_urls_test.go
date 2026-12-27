package controller

import "testing"

func TestRewriteServiceURLsInCommaSeparatedLists(t *testing.T) {
	hosts := map[string]string{"api": "api-pr-1", "docs": "docs-pr-1"}
	for in, want := range map[string]string{
		"docs.app.svc.cluster.local,api.app.svc.cluster.local,web.app.svc": "docs-pr-1.app.svc.cluster.local,api-pr-1.app.svc.cluster.local,web.app.svc",
		"api.app.svc,api.app.svc,api.app.svc":                              "api-pr-1.app.svc,api-pr-1.app.svc,api-pr-1.app.svc",
		"http://api,http://docs:80/x,http://web":                           "http://api-pr-1,http://docs-pr-1:80/x,http://web",
		"api,docs":                                                         "api,docs",
	} {
		if got := rewriteStringServiceURLs(in, "app", hosts); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
