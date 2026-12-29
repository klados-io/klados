package cli

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAudit_SanitizeRemotePreviewEnvBlocksCodeInjectionVars(t *testing.T) {
	raw := map[string]string{
		"DATABASE_URL":          "postgres://127.0.0.1:5432/db",
		"LD_PRELOAD":            "/tmp/evil.so",
		"DYLD_INSERT_LIBRARIES": "/tmp/evil.dylib",
		"NODE_OPTIONS":          "--require /tmp/evil.js",
		"BASH_ENV":              "/tmp/evil.sh",
		"PYTHONSTARTUP":         "/tmp/evil.py",
		"JAVA_TOOL_OPTIONS":     "-javaagent:/tmp/evil.jar",
		"GIT_SSH_COMMAND":       "sh -c pwn",
		"KUBECONFIG":            "/tmp/evil-kubeconfig",
		"PATH":                  "/tmp/evil-bin",
		"HOME":                  "/tmp/evil-home",
		"APP_MODE":              "preview",
	}
	got := sanitizeRemotePreviewEnv(raw)

	for _, blocked := range []string{
		"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "NODE_OPTIONS", "BASH_ENV",
		"PYTHONSTARTUP", "JAVA_TOOL_OPTIONS", "GIT_SSH_COMMAND", "KUBECONFIG",
		"PATH", "HOME",
	} {
		if _, exists := got[blocked]; exists {
			t.Errorf("dangerous remote env var %s was not stripped", blocked)
		}
	}
	if got["DATABASE_URL"] != raw["DATABASE_URL"] || got["APP_MODE"] != "preview" {
		t.Fatalf("expected safe application env vars preserved, got %v", got)
	}
}

func TestAudit_WriteDotEnvFileEscapesSpecialChars(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env.klados")
	err := writeDotEnvFile(p, map[string]string{
		"HASH_PASS":   "abc#def",
		"DOLLAR_PASS": "p$ss$(id)",
		"CR_VAL":      "a\rb",
		"PLAIN":       "simple123",
	})
	if err != nil {
		t.Fatalf("writeDotEnvFile: %v", err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	content := string(b)
	if !strings.Contains(content, `HASH_PASS="abc#def"`) {
		t.Errorf("expected HASH_PASS quoted, got:\n%s", content)
	}
	if !strings.Contains(content, `DOLLAR_PASS="p\$ss\$(id)"`) {
		t.Errorf("expected DOLLAR_PASS escaped, got:\n%s", content)
	}
	if !strings.Contains(content, `CR_VAL="a\rb"`) {
		t.Errorf("expected CR_VAL escaped, got:\n%s", content)
	}
}

func TestAudit_CappedSyncBufferIsRaceFreeAndBounded(t *testing.T) {
	buf := &cappedSyncBuffer{max: 128}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = buf.Write([]byte("0123456789abcdef"))
				_ = buf.String()
			}
		}()
	}
	wg.Wait()
	if len(buf.String()) > 128 {
		t.Fatalf("cappedSyncBuffer exceeded cap: len=%d", len(buf.String()))
	}
}
