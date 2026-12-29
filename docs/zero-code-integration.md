# Zero-code service integration

You don't need to rewrite application business logic to adopt Klados.

---

## Your own variable names

Your services don't need to hardcode `DATABASE_URL` or `REDIS_URL`. In a `PreviewEnvironment` or `ServiceProfile`, `env` maps any variable to an output of a [resource](resources.md):

```yaml
spec:
  resources:
    - name: db
      class: postgres
      services: ["api-service"]
      env:
        DATABASE_URL: url
        MIGRATION_DATABASE_URL: url
        DB_HOST: host
        DB_PORT: port
        DB_USER: user
        DB_PASSWORD: password
        DB_NAME: database
    - name: cache
      class: redis
      env:
        REDIS_URL: url
        BULLMQ_REDIS_URL: url
        JOBS_REDIS_URL: url
```

The variables of resources and hook outputs apply automatically to init containers as well as the main application container, so schema migration init containers run against the preview database. You can also unset baseline variables (`remove: true`) or inject `Secret` or `ConfigMap` references (`valueFrom`) with `envOverrides`.

---

## W3C `baggage` and header propagation for multi-hop GAMMA routing

For east-west multi-hop routing (`web` to `api` to an unchanged service to a preview service) with Cilium, Istio, or Linkerd GAMMA, your services must forward the preview routing context across outbound HTTP and gRPC calls.

### Recommended: W3C `baggage` with OpenTelemetry auto-instrumentation

Klados standardizes on the W3C `baggage` header (`baggage: klados-preview=<token>`):

- North-south header `HTTPRoute` resources and GAMMA `HTTPRoute` resources match `baggage: klados-preview=<token>` using Gateway API `RegularExpression` matching while preserving other baggage items.
- Subdomain `HTTPRoute` resources automatically inject `baggage: klados-preview=<token>` via a Gateway API `RequestHeaderModifier` filter on every backend-forwarding rule, so browsers need no extensions and every downstream hop in the GAMMA mesh routes to the matching preview `Service`.
- OpenTelemetry SDKs (Node.js, Python, Go, Java, and .NET) and the OpenTelemetry Kubernetes Operator propagate `traceparent` and W3C `baggage` automatically when the composite `TraceContextPropagator` and `W3CBaggagePropagator` are enabled (`OTEL_PROPAGATORS=tracecontext,baggage`).

Forward the header only to hosts inside the cluster: the baggage propagator also adds it to calls to third parties. Work that starts without a request has no header, so [combine mesh routing with URL rewriting](architecture.md#combine-mesh-routing-with-url-rewriting).

### Alternative: mesh-free service URL rewriting

If your cluster doesn't run a GAMMA mesh or a subset of services doesn't propagate headers, set `routing.rewriteServiceUrls: true` (`--rewrite-service-urls`). Klados rewrites plain environment variables, comma-separated host lists, `configMapOverrides`, `secretOverrides`, and bare hostnames declared in `hostEnvVars` (including from ConfigMaps or Secrets) that reference swapped baseline `Service` resources (for example, `http://api-service:8080` or `api-service.app.svc`) directly to their preview `Service` (`api-service-pr-42`).

### Alternative: Node.js `NODE_OPTIONS` preload script

For Node.js services without OpenTelemetry, mount a preload script from a `ConfigMap` and set `NODE_OPTIONS="--require /etc/klados/propagate.cjs"` on your baseline `Deployment` resources (inherited automatically when Klados clones them). Forward `baggage` only to cluster-internal hosts so third-party APIs don't receive preview tokens:

```js
// /etc/klados/propagate.cjs
const { AsyncLocalStorage } = require('node:async_hooks');
const http = require('node:http');
const https = require('node:https');

const HEADER = 'baggage';
const als = new AsyncLocalStorage();

function isClusterHost(host) {
  if (!host) return false;
  const h = host.replace(/:\d+$/, '').toLowerCase();
  return !h.includes('.') || h.endsWith('.svc') || h.endsWith('.svc.cluster.local') || h.endsWith('.cluster.local');
}

const origEmit = http.Server.prototype.emit;
http.Server.prototype.emit = function (event, req, res) {
  if (event === 'request' && req && req.headers && req.headers[HEADER]) {
    return als.run(String(req.headers[HEADER]), () => origEmit.call(this, event, req, res));
  }
  return origEmit.apply(this, arguments);
};

for (const mod of [http, https]) {
  const origRequest = mod.request;
  mod.request = function (...args) {
    const val = als.getStore();
    const req = origRequest.apply(this, args);
    const host = req.getHeader('host') || req.host;
    if (val && isClusterHost(String(host || '')) && !req.getHeader(HEADER)) {
      req.setHeader(HEADER, val);
    }
    return req;
  };
}
```
