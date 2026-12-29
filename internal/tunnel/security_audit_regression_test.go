package tunnel

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAudit_IsClusterInternalHostNoPublicTLDFalsePositives(t *testing.T) {
	cases := []struct {
		host string
		ns   string
		want bool
	}{
		{"api.sentry.io", "io", false},
		{"frontend.vercel.app", "app", false},
		{"auth.clerk.dev", "dev", false},
		{"api.app", "app", true},
		{"billing.staging", "staging", true},
		{"billing.staging.svc", "staging", true},
		{"billing.staging.svc.cluster.local.", "staging", true},
		{"redis-prev-alice", "staging", true},
		{".staging", "staging", false},
		{"localhost", "staging", false},
	}
	for _, tc := range cases {
		if got := IsClusterInternalHost(tc.host, tc.ns); got != tc.want {
			t.Errorf("IsClusterInternalHost(%q, %q) = %v, want %v", tc.host, tc.ns, got, tc.want)
		}
	}
}

func TestAudit_RewriteEnvPGHostDefaultPortAndCommaPassword(t *testing.T) {
	fwd := NewForwarder(func(ctx context.Context, network, address string) (net.Conn, error) {
		return nil, fmt.Errorf("unused")
	})
	defer func() { _ = fwd.Close() }()

	raw := map[string]string{
		"PGHOST":        "pg-prev-alice",
		"DATABASE_URL":  "postgres://user:p,a,s,s@pg-prev-alice:5432/mydb?sslmode=disable",
		"KAFKA_BROKERS": "kafka-0.staging.svc:9092,kafka-1.staging.svc:9092",
	}
	out, err := RewriteEnv(context.Background(), raw, fwd, RewriteEnvOptions{BaseNamespace: "staging"})
	if err != nil {
		t.Fatalf("RewriteEnv: %v", err)
	}
	if out["PGHOST"] != "127.0.0.1" || out["PGPORT"] == "" {
		t.Fatalf("expected PGHOST rewritten and PGPORT populated, got PGHOST=%q PGPORT=%q", out["PGHOST"], out["PGPORT"])
	}
	if !strings.HasPrefix(out["DATABASE_URL"], "postgres://user:") || !strings.Contains(out["DATABASE_URL"], "@127.0.0.1:") || !strings.HasSuffix(out["DATABASE_URL"], "/mydb?sslmode=disable") {
		t.Fatalf("comma-in-password DATABASE_URL corrupted: %q", out["DATABASE_URL"])
	}
	if strings.Contains(out["KAFKA_BROKERS"], "kafka-0") || strings.Contains(out["KAFKA_BROKERS"], "kafka-1") {
		t.Fatalf("expected KAFKA_BROKERS rewritten, got %q", out["KAFKA_BROKERS"])
	}
}

func TestAudit_MaterializeMountFilesBlocksPathTraversal(t *testing.T) {
	// Spin up an in-memory tunnel server/client pair that would serve any requested path if asked.
	a, b := net.Pipe()
	srv, err := NewServer(ServerConfig{
		Service:           "api",
		Mode:              "tunnel",
		ProbeAddr:         "-",
		Token:             "tok",
		AllowedMountPaths: []string{"/etc/app"},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer func() { _ = srv.Close() }()
	go srv.handleControlConn(context.Background(), a)

	cl, err := Connect(context.Background(), b, ClientConfig{Token: "tok"})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = cl.Close() }()

	parentDir := t.TempDir()
	destRoot := filepath.Join(parentDir, "cache")
	evilTarget := filepath.Join(parentDir, "escaped.txt")

	_, err = MaterializeMountFiles(context.Background(), cl, []string{
		"../escaped.txt",
		"/etc/app/../../escaped.txt",
	}, destRoot, map[string]string{})
	if err != nil {
		t.Fatalf("MaterializeMountFiles: %v", err)
	}
	if _, statErr := os.Stat(evilTarget); !os.IsNotExist(statErr) {
		t.Fatalf("path traversal created file outside destRoot: %s", evilTarget)
	}
}

func TestAudit_LocalProxyPlainHTTPKeepAliveNoCrossOriginLeak(t *testing.T) {
	// Track which upstream host received which Authorization header.
	var mu sync.Mutex
	seen := map[string][]string{}

	makeUpstream := func(name string) net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					br := bufio.NewReader(c)
					for {
						req, err := http.ReadRequest(br)
						if err != nil {
							return
						}
						mu.Lock()
						seen[name] = append(seen[name], req.Header.Get("Authorization"))
						mu.Unlock()
						resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(name), name)
						_, _ = io.WriteString(c, resp)
					}
				}(conn)
			}
		}()
		t.Cleanup(func() { _ = ln.Close() })
		return ln
	}

	lnA := makeUpstream("svc-a")
	lnB := makeUpstream("svc-b")

	lp := NewLocalProxy(func(ctx context.Context, network, address string) (net.Conn, error) {
		switch {
		case strings.HasPrefix(address, "svc-a"):
			return net.Dial("tcp", lnA.Addr().String())
		case strings.HasPrefix(address, "svc-b"):
			return net.Dial("tcp", lnB.Addr().String())
		default:
			return nil, fmt.Errorf("unknown target %s", address)
		}
	}, "staging")
	addr, err := lp.Start(context.Background(), "127.0.0.1:0")
	if err != nil {
		t.Fatalf("LocalProxy.Start: %v", err)
	}
	defer func() { _ = lp.Close() }()

	proxyURL, _ := url.Parse("http://" + addr)
	// Use a single HTTP/1.1 keep-alive connection through the proxy to two different origins.
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
		},
	}

	req1, _ := http.NewRequest(http.MethodGet, "http://svc-a.staging.svc:8080/one", nil)
	req1.Header.Set("Authorization", "Bearer token-a")
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("req1: %v", err)
	}
	body1, _ := io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()

	req2, _ := http.NewRequest(http.MethodGet, "http://svc-b.staging.svc:8080/two", nil)
	req2.Header.Set("Authorization", "Bearer token-b")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("req2: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()

	if string(body1) != "svc-a" || string(body2) != "svc-b" {
		t.Fatalf("unexpected responses: body1=%q body2=%q", string(body1), string(body2))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen["svc-a"]) != 1 || seen["svc-a"][0] != "Bearer token-a" {
		t.Fatalf("svc-a received unexpected requests (cross-origin leak?): %v", seen["svc-a"])
	}
	if len(seen["svc-b"]) != 1 || seen["svc-b"][0] != "Bearer token-b" {
		t.Fatalf("svc-b received unexpected requests: %v", seen["svc-b"])
	}
}

func TestAudit_SessionManagerCloseStopsReconnectLoop(t *testing.T) {
	var dials atomic.Int32
	sm := NewSessionManager(func(ctx context.Context) (net.Conn, error) {
		dials.Add(1)
		return nil, fmt.Errorf("dial refused")
	}, ClientConfig{Token: "tok"})

	done := make(chan struct{})
	go func() {
		defer close(done)
		sm.MaintainReconnect(context.Background(), nil)
	}()

	// Wait for at least one dial attempt, then Close() with an uncanceled parent context.
	deadline := time.Now().Add(3 * time.Second)
	for dials.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = sm.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("MaintainReconnect did not exit after SessionManager.Close()")
	}
}
