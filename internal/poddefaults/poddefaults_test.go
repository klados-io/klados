package poddefaults

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestApplyAndHelpers(t *testing.T) {
	// Nil safety
	var nilCfg *Config
	nilCfg.Apply(&corev1.PodSpec{})
	(&Config{}).Apply(nil)

	cfg := &Config{
		ImagePullSecrets: []corev1.LocalObjectReference{{Name: ""}, {Name: "existing"}, {Name: "added"}},
		NodeSelector:     map[string]string{"keep": "override-ignored", "new": "val"},
		Tolerations:      []corev1.Toleration{{Key: "k", Operator: corev1.TolerationOpExists}},
	}
	spec := &corev1.PodSpec{
		ImagePullSecrets: []corev1.LocalObjectReference{{Name: "existing"}},
		NodeSelector:     map[string]string{"keep": "original"},
	}
	cfg.Apply(spec)

	if len(spec.ImagePullSecrets) != 2 || spec.ImagePullSecrets[1].Name != "added" {
		t.Fatalf("unexpected pull secrets: %+v", spec.ImagePullSecrets)
	}
	if spec.NodeSelector["keep"] != "original" || spec.NodeSelector["new"] != "val" {
		t.Fatalf("unexpected nodeSelector: %+v", spec.NodeSelector)
	}
	if len(spec.Tolerations) != 1 {
		t.Fatalf("unexpected tolerations: %+v", spec.Tolerations)
	}

	// ParsePullSecrets
	if got := ParsePullSecrets(" a , , b "); len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
		t.Fatalf("unexpected ParsePullSecrets: %+v", got)
	}

	// ParseNodeSelector empty, trailing comma, invalid
	if m, err := ParseNodeSelector("   "); err != nil || m != nil {
		t.Fatalf("expected nil map for empty, got %v %v", m, err)
	}
	if m, err := ParseNodeSelector("a=1,,b=2"); err != nil || m["a"] != "1" || m["b"] != "2" {
		t.Fatalf("unexpected ParseNodeSelector: %v %v", m, err)
	}
	if _, err := ParseNodeSelector("badentry"); err == nil {
		t.Fatal("expected error for invalid nodeSelector")
	}
	if _, err := ParseNodeSelector("=val"); err == nil {
		t.Fatal("expected error for empty key in nodeSelector")
	}

	// ParseTolerationsJSON empty, valid, invalid
	if tols, err := ParseTolerationsJSON(""); err != nil || tols != nil {
		t.Fatalf("expected nil tolerations for empty, got %v %v", tols, err)
	}
	if _, err := ParseTolerationsJSON("{not-json"); err == nil {
		t.Fatal("expected error for invalid tolerations JSON")
	}

	// ApplyHelperSecurityDefaults ensures ALL is dropped even when Capabilities is already non-nil.
	helperSpec := &corev1.PodSpec{
		Containers: []corev1.Container{{
			Name: "helper",
			SecurityContext: &corev1.SecurityContext{
				Capabilities: &corev1.Capabilities{
					Add: []corev1.Capability{"NET_BIND_SERVICE"},
				},
			},
		}},
	}
	ApplyHelperSecurityDefaults(helperSpec)
	foundAll := false
	for _, cap := range helperSpec.Containers[0].SecurityContext.Capabilities.Drop {
		if cap == "ALL" {
			foundAll = true
		}
	}
	if !foundAll {
		t.Fatalf("expected ALL in Capabilities.Drop even when Capabilities was pre-populated: %+v", helperSpec.Containers[0].SecurityContext.Capabilities)
	}
}
