package proxy

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	previewv1alpha1 "github.com/klados-io/klados/api/v1alpha1"
)

const (
	AnnotationLastActiveAt = "klados.io/last-active-at"
	maxLastTouchedEntries  = 1024
)

var errAmbiguousSubdomain = errors.New("ambiguous preview subdomain across multiple namespaces")

// Config configures the klados-proxy share-ingress reverse proxy.
type Config struct {
	// ProxyBaseDomain is the wildcard base domain handled by klados-proxy (e.g. "preview.staging.example.com").
	ProxyBaseDomain string

	// UpstreamURL is the real staging Gateway URL (e.g. "http://cilium-gateway-staging.staging.svc").
	UpstreamURL string

	// UpstreamHost is the Host header sent to the real staging Gateway (e.g. "staging.example.com").
	// Defaults to UpstreamURL's host if empty.
	UpstreamHost string

	// Namespace optionally restricts PreviewEnvironment lookup to one namespace (empty = all namespaces).
	Namespace string

	// WakeTimeout is the maximum time to hold a request while waking a sleeping preview. Defaults to 60s.
	WakeTimeout time.Duration

	// WakePollInterval is how often to poll PreviewEnvironment readiness during wake-up. Defaults to 1s.
	WakePollInterval time.Duration

	// ActivityTouchInterval throttles klados.io/last-active-at annotation updates per preview. Defaults to 1m.
	ActivityTouchInterval time.Duration

	// AuthBearerToken requires "Authorization: Bearer <token>" on all proxied requests when non-empty.
	AuthBearerToken string

	// AuthBasic requires HTTP Basic Auth matching "username:password" on all proxied requests when non-empty.
	AuthBasic string

	// AuthHeader optionally names a second header that may carry the bearer token or Basic credential,
	// for clients that need Authorization for the previewed application itself.
	AuthHeader string

	// AuthCookie optionally names a cookie set after a successful bearer or Basic login. It replaces the
	// credential on later requests, so the application in the browser can use Authorization itself.
	AuthCookie string

	// AuthForwardURL forwards request credentials (Cookie/Authorization/X-Forwarded-*) to an external
	// auth service (e.g. oauth2-proxy /oauth2/auth); only 2xx responses are allowed through.
	AuthForwardURL string

	// AuthClient optionally overrides the HTTP client used for AuthForwardURL checks.
	AuthClient *http.Client

	// Transport optionally overrides the ReverseProxy HTTP RoundTripper.
	Transport http.RoundTripper

	// Now optionally overrides time.Now for testing.
	Now func() time.Time
}

// Handler is an http.Handler that terminates <preview>.<ProxyBaseDomain>, injects the preview's
// routing header or W3C baggage member, wakes sleeping previews on demand, and proxies through
// the real staging Gateway so all external SecurityPolicy/WAF/JWT filters apply automatically.
type Handler struct {
	Client   client.Client
	Cfg      Config
	upstream *url.URL
	proxy    *httputil.ReverseProxy

	mu          sync.Mutex
	lastTouched map[string]time.Time
}

// NewHandler constructs a validated klados-proxy Handler.
func NewHandler(c client.Client, cfg Config) (*Handler, error) {
	if cfg.ProxyBaseDomain == "" {
		return nil, fmt.Errorf("ProxyBaseDomain is required")
	}
	if cfg.UpstreamURL == "" {
		return nil, fmt.Errorf("UpstreamURL is required")
	}
	u, err := url.Parse(cfg.UpstreamURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid UpstreamURL %q", cfg.UpstreamURL)
	}
	if cfg.WakeTimeout <= 0 {
		cfg.WakeTimeout = 60 * time.Second
	}
	if cfg.WakePollInterval <= 0 {
		cfg.WakePollInterval = 1 * time.Second
	}
	if cfg.ActivityTouchInterval <= 0 {
		cfg.ActivityTouchInterval = time.Minute
	}
	cfg.ProxyBaseDomain = strings.ToLower(strings.TrimPrefix(cfg.ProxyBaseDomain, "."))

	if cfg.AuthBasic != "" && !strings.Contains(cfg.AuthBasic, ":") {
		return nil, fmt.Errorf("invalid AuthBasic format: expected username:password")
	}
	if (cfg.AuthHeader != "" || cfg.AuthCookie != "") && cfg.AuthBearerToken == "" && cfg.AuthBasic == "" {
		return nil, fmt.Errorf("AuthHeader and AuthCookie need AuthBearerToken or AuthBasic")
	}
	if cfg.AuthForwardURL != "" {
		au, parseErr := url.Parse(cfg.AuthForwardURL)
		if parseErr != nil || au.Scheme == "" || au.Host == "" {
			return nil, fmt.Errorf("invalid AuthForwardURL %q", cfg.AuthForwardURL)
		}
	}
	if cfg.AuthClient == nil {
		cfg.AuthClient = &http.Client{
			Timeout:   10 * time.Second,
			Transport: newUpstreamTransport(),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	h := &Handler{
		Client:      c,
		Cfg:         cfg,
		upstream:    u,
		lastTouched: map[string]time.Time{},
	}

	targetHost := cfg.UpstreamHost
	if targetHost == "" {
		targetHost = u.Host
	}
	rp := &httputil.ReverseProxy{
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			pr.SetXForwarded()
			pr.Out.Host = targetHost
			pr.Out.Header.Set("X-Forwarded-Host", pr.In.Host)
		},
	}
	if cfg.Transport != nil {
		rp.Transport = cfg.Transport
	} else {
		rp.Transport = newUpstreamTransport()
	}
	h.proxy = rp
	return h, nil
}

// newUpstreamTransport returns an HTTP transport sized for high-concurrency traffic to a single
// host (the upstream gateway or forward-auth service). Go's default of 2 idle connections per host
// makes a dev-server page (thousands of modules) use up the pod's ephemeral ports.
func newUpstreamTransport() *http.Transport {
	var t *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t = dt.Clone()
	} else {
		t = &http.Transport{}
	}
	t.MaxIdleConns = 512
	t.MaxIdleConnsPerHost = 512
	return t
}

func (h *Handler) now() time.Time {
	if h.Cfg.Now != nil {
		return h.Cfg.Now()
	}
	return time.Now().UTC()
}

// ServeHTTP handles health probes and preview subdomain proxying.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
		return
	}

	// Authenticate before preview lookup/wake-up so unauthenticated callers cannot enumerate or wake previews.
	if !h.authenticate(w, r) {
		return
	}

	subdomain, ok := extractSubdomain(r.Host, h.Cfg.ProxyBaseDomain)
	if !ok {
		http.Error(w, fmt.Sprintf("host %q does not match preview domain *.%s", r.Host, h.Cfg.ProxyBaseDomain), http.StatusNotFound)
		return
	}

	preview, err := h.findPreview(r.Context(), subdomain)
	if err != nil {
		if errors.Is(err, errAmbiguousSubdomain) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, fmt.Sprintf("lookup preview: %v", err), http.StatusBadGateway)
		return
	}
	if preview == nil {
		http.Error(w, fmt.Sprintf("preview environment %q not found", subdomain), http.StatusNotFound)
		return
	}

	// Touch last-active-at (and wake if sleeping). Also hold concurrent requests while an
	// idle-sleep-enabled preview is mid-wake in Provisioning so they don't hit 0 ready endpoints.
	needsWake := preview.Status.Sleeping || preview.Status.Phase == previewv1alpha1.PhaseSleeping
	needsWait := needsWake || (preview.Spec.IdleSleepAfter != "" && preview.Status.Phase == previewv1alpha1.PhaseProvisioning)
	if err := h.touchActivity(r.Context(), preview, needsWake); err != nil && needsWake {
		http.Error(w, fmt.Sprintf("failed to wake sleeping preview %q: %v", preview.Name, err), http.StatusServiceUnavailable)
		return
	}

	if needsWait {
		if err := h.waitUntilReady(r.Context(), types.NamespacedName{Namespace: preview.Namespace, Name: preview.Name}); err != nil {
			http.Error(w, fmt.Sprintf("preview %q is waking up; timed out waiting for Ready: %v", preview.Name, err), http.StatusServiceUnavailable)
			return
		}
	}

	// Clone request headers before mutating so we never mutate the caller's original map in place.
	outReq := r.Clone(r.Context())
	h.stripCredentials(outReq.Header)
	// Inject the preview routing header or append W3C baggage member (preserving existing baggage).
	injectRoutingHeader(outReq.Header, preview)
	stop := h.keepActive(r.Context(), preview)
	defer stop()
	h.proxy.ServeHTTP(w, outReq)
}

// keepActive records activity until the returned function is called, so a preview does not go to sleep
// under a long-lived connection such as a WebSocket or an event stream.
func (h *Handler) keepActive(ctx context.Context, preview *previewv1alpha1.PreviewEnvironment) context.CancelFunc {
	ctx, cancel := context.WithCancel(ctx)
	interval := h.Cfg.ActivityTouchInterval / 2
	if interval < time.Millisecond {
		interval = time.Millisecond
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = h.touchActivity(ctx, preview, false)
			}
		}
	}()
	return cancel
}

func (h *Handler) isBearerCredential(value string) bool {
	token, ok := strings.CutPrefix(value, "Bearer ")
	return ok && h.Cfg.AuthBearerToken != "" &&
		subtle.ConstantTimeCompare([]byte(token), []byte(h.Cfg.AuthBearerToken)) == 1
}

func (h *Handler) isBasicCredential(value string) bool {
	expectedUser, expectedPass, _ := strings.Cut(h.Cfg.AuthBasic, ":")
	user, pass, ok := (&http.Request{Header: http.Header{"Authorization": {value}}}).BasicAuth()
	return ok && h.Cfg.AuthBasic != "" &&
		subtle.ConstantTimeCompare([]byte(user), []byte(expectedUser)) == 1 &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(expectedPass)) == 1
}

// cookieValue proves a login without containing the credential. Changing the credential revokes it.
func (h *Handler) cookieValue() string {
	mac := hmac.New(sha256.New, []byte(h.Cfg.AuthBearerToken+"\x00"+h.Cfg.AuthBasic))
	mac.Write([]byte("klados-proxy login"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) hasLoginCookie(r *http.Request) bool {
	if h.Cfg.AuthCookie == "" {
		return false
	}
	for _, c := range r.CookiesNamed(h.Cfg.AuthCookie) {
		if hmac.Equal([]byte(c.Value), []byte(h.cookieValue())) {
			return true
		}
	}
	return false
}

// stripCredentials removes the proxy's own secrets, and leaves the application's Authorization alone.
func (h *Handler) stripCredentials(hdr http.Header) {
	if v := hdr.Get("Authorization"); h.isBearerCredential(v) || h.isBasicCredential(v) {
		hdr.Del("Authorization")
	}
	if h.Cfg.AuthHeader != "" && !strings.EqualFold(h.Cfg.AuthHeader, "Authorization") {
		hdr.Del(h.Cfg.AuthHeader)
	}
	if h.Cfg.AuthCookie == "" {
		return
	}
	var kept []string
	for _, line := range hdr.Values("Cookie") {
		for _, part := range strings.Split(line, ";") {
			part = strings.TrimSpace(part)
			if name, _, _ := strings.Cut(part, "="); part != "" && name != h.Cfg.AuthCookie {
				kept = append(kept, part)
			}
		}
	}
	hdr.Del("Cookie")
	if len(kept) > 0 {
		hdr.Set("Cookie", strings.Join(kept, "; "))
	}
}

func (h *Handler) authenticate(w http.ResponseWriter, r *http.Request) bool {
	loggedIn := h.hasLoginCookie(r)
	credentials := []string{r.Header.Get("Authorization")}
	if h.Cfg.AuthHeader != "" {
		credentials = append(credentials, r.Header.Get(h.Cfg.AuthHeader))
	}

	if h.Cfg.AuthBearerToken != "" && !loggedIn {
		if !slices.ContainsFunc(credentials, h.isBearerCredential) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="klados-proxy"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
	}

	if h.Cfg.AuthBasic != "" && !loggedIn {
		if !slices.ContainsFunc(credentials, h.isBasicCredential) {
			w.Header().Set("WWW-Authenticate", `Basic realm="klados-proxy"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return false
		}
	}

	if h.Cfg.AuthForwardURL != "" {
		authReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, h.Cfg.AuthForwardURL, nil)
		if err != nil {
			http.Error(w, "auth check misconfigured", http.StatusBadGateway)
			return false
		}
		if cookies := r.Header.Values("Cookie"); len(cookies) > 0 {
			authReq.Header.Set("Cookie", strings.Join(cookies, "; "))
		}
		if authz := r.Header.Get("Authorization"); authz != "" {
			authReq.Header.Set("Authorization", authz)
		}
		proto := "http"
		if r.TLS != nil {
			proto = "https"
		}
		authReq.Header.Set("X-Forwarded-Method", r.Method)
		authReq.Header.Set("X-Forwarded-Proto", proto)
		authReq.Header.Set("X-Forwarded-Host", r.Host)
		authReq.Header.Set("X-Forwarded-Uri", r.URL.RequestURI())

		resp, err := h.Cfg.AuthClient.Do(authReq)
		if err != nil {
			http.Error(w, fmt.Sprintf("auth forward request failed: %v", err), http.StatusBadGateway)
			return false
		}
		defer func() {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
			_ = resp.Body.Close()
		}()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			for _, hdrName := range []string{"Location", "WWW-Authenticate", "Set-Cookie"} {
				for _, v := range resp.Header.Values(hdrName) {
					w.Header().Add(hdrName, v)
				}
			}
			status := resp.StatusCode
			if status != http.StatusUnauthorized && status != http.StatusForbidden && status != http.StatusFound && status != http.StatusTemporaryRedirect {
				status = http.StatusUnauthorized
			}
			http.Error(w, "unauthorized", status)
			return false
		}
	}

	if h.Cfg.AuthCookie != "" && !loggedIn {
		http.SetCookie(w, &http.Cookie{
			Name:     h.Cfg.AuthCookie,
			Value:    h.cookieValue(),
			Path:     "/",
			HttpOnly: true,
			Secure:   r.TLS != nil || isForwardedHTTPS(r.Header.Get("X-Forwarded-Proto")),
			SameSite: http.SameSiteLaxMode,
		})
	}

	return true
}

func isForwardedHTTPS(header string) bool {
	first, _, _ := strings.Cut(header, ",")
	return strings.EqualFold(strings.TrimSpace(first), "https")
}

// extractSubdomain extracts the single left-most subdomain label from "<sub >.<baseDomain>[:port]".
func extractSubdomain(hostHeader, baseDomain string) (string, bool) {
	host := strings.ToLower(strings.TrimSpace(hostHeader))
	if idx := strings.LastIndex(host, ":"); idx > 0 {
		host = host[:idx]
	}
	suffix := "." + baseDomain
	if !strings.HasSuffix(host, suffix) {
		return "", false
	}
	sub := strings.TrimSuffix(host, suffix)
	if sub == "" || strings.Contains(sub, ".") {
		return "", false
	}
	return sub, true
}

func (h *Handler) findPreview(ctx context.Context, subdomain string) (*previewv1alpha1.PreviewEnvironment, error) {
	list := &previewv1alpha1.PreviewEnvironmentList{}
	var opts []client.ListOption
	if h.Cfg.Namespace != "" {
		opts = append(opts, client.InNamespace(h.Cfg.Namespace))
	}
	if err := h.Client.List(ctx, list, opts...); err != nil {
		return nil, err
	}
	var matched *previewv1alpha1.PreviewEnvironment
	for i := range list.Items {
		p := &list.Items[i]
		if !p.DeletionTimestamp.IsZero() {
			continue
		}
		prefix := p.Name
		if p.Spec.Routing != nil && p.Spec.Routing.SubdomainPrefix != "" {
			prefix = p.Spec.Routing.SubdomainPrefix
		}
		if strings.EqualFold(prefix, subdomain) {
			if matched != nil {
				return nil, fmt.Errorf("%w: %q matches both %s/%s and %s/%s (configure --watch-namespace or unique subdomainPrefix)",
					errAmbiguousSubdomain, subdomain, matched.Namespace, matched.Name, p.Namespace, p.Name)
			}
			matched = p
		}
	}
	return matched, nil
}

func (h *Handler) touchActivity(ctx context.Context, preview *previewv1alpha1.PreviewEnvironment, force bool) error {
	keyStr := preview.Namespace + "/" + preview.Name
	now := h.now()
	if !force {
		h.mu.Lock()
		last := h.lastTouched[keyStr]
		h.mu.Unlock()
		if !last.IsZero() && now.Sub(last) < h.Cfg.ActivityTouchInterval {
			return nil
		}
	}

	nn := types.NamespacedName{Namespace: preview.Namespace, Name: preview.Name}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &previewv1alpha1.PreviewEnvironment{}
		if err := h.Client.Get(ctx, nn, latest); err != nil {
			return err
		}
		base := latest.DeepCopy()
		if latest.Annotations == nil {
			latest.Annotations = map[string]string{}
		}
		latest.Annotations[AnnotationLastActiveAt] = now.UTC().Format(time.RFC3339)
		return h.Client.Patch(ctx, latest, client.MergeFrom(base))
	})
	if err != nil {
		return err
	}

	h.mu.Lock()
	if len(h.lastTouched) >= maxLastTouchedEntries {
		cutoff := now.Add(-2 * h.Cfg.ActivityTouchInterval)
		for k, ts := range h.lastTouched {
			if ts.Before(cutoff) {
				delete(h.lastTouched, k)
			}
		}
		if len(h.lastTouched) >= maxLastTouchedEntries {
			clear(h.lastTouched)
		}
	}
	h.lastTouched[keyStr] = now
	h.mu.Unlock()
	return nil
}

func runsPostReadyHooks(p *previewv1alpha1.PreviewEnvironment) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "False" && c.Reason == "HooksRunning"
		}
	}
	return false
}

func (h *Handler) waitUntilReady(ctx context.Context, key types.NamespacedName) error {
	waitCtx, cancel := context.WithTimeout(ctx, h.Cfg.WakeTimeout)
	defer cancel()
	ticker := time.NewTicker(h.Cfg.WakePollInterval)
	defer ticker.Stop()

	for {
		latest := &previewv1alpha1.PreviewEnvironment{}
		if err := h.Client.Get(waitCtx, key, latest); err != nil {
			return err
		}
		if latest.Status.Phase == previewv1alpha1.PhaseReady && !latest.Status.Sleeping {
			return nil
		}
		// The workloads already serve traffic while postReady hooks run, and those hooks may call them.
		if runsPostReadyHooks(latest) {
			return nil
		}
		if latest.Status.Phase == previewv1alpha1.PhaseFailed {
			return fmt.Errorf("preview entered Failed phase")
		}
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-ticker.C:
		}
	}
}

// injectRoutingHeader strips any spoofed preview routing headers (across both custom-header and
// W3C baggage modes) and injects only the resolved preview's routing token.
func injectRoutingHeader(hdr http.Header, preview *previewv1alpha1.PreviewEnvironment) {
	val := preview.EffectiveHeaderValue()
	existingBaggage := strings.Join(hdr.Values("baggage"), ",")

	// Always strip any client-spoofed default/configured preview header before injecting.
	hdr.Del("x-preview-id")
	hdr.Del(preview.EffectiveHeaderName())

	if preview.EffectiveUseBaggage() {
		baggageKey := preview.EffectiveBaggageKey()
		hdr.Set("baggage", upsertBaggageMember(existingBaggage, baggageKey, val))
		return
	}

	// In custom-header mode, also strip any client-spoofed klados baggage member while keeping other OTel entries.
	if strings.TrimSpace(existingBaggage) != "" {
		cleaned := removeBaggageMember(existingBaggage, preview.EffectiveBaggageKey())
		if cleaned == "" {
			hdr.Del("baggage")
		} else {
			hdr.Set("baggage", cleaned)
		}
	}
	hdr.Set(preview.EffectiveHeaderName(), val)
}

func removeBaggageMember(existing, key string) string {
	parts := strings.Split(existing, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		eq := strings.Index(trimmed, "=")
		if eq > 0 && strings.TrimSpace(trimmed[:eq]) == key {
			continue
		}
		out = append(out, trimmed)
	}
	return strings.Join(out, ",")
}

// upsertBaggageMember inserts or replaces key=val inside a comma-separated W3C baggage header value.
func upsertBaggageMember(existing, key, val string) string {
	member := fmt.Sprintf("%s=%s", key, val)
	if strings.TrimSpace(existing) == "" {
		return member
	}
	parts := strings.Split(existing, ",")
	out := make([]string, 0, len(parts)+1)
	replaced := false
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		eq := strings.Index(trimmed, "=")
		if eq > 0 && strings.TrimSpace(trimmed[:eq]) == key {
			if !replaced {
				out = append(out, member)
				replaced = true
			}
			continue
		}
		out = append(out, trimmed)
	}
	if !replaced {
		out = append(out, member)
	}
	return strings.Join(out, ",")
}
