# Architecture and GAMMA mesh

Klados creates isolated preview environments inside a shared baseline Kubernetes cluster by cloning only the changed services and connecting them to databases, caches, and queues of their own, reusing all unchanged baseline services.

---

## High-level architecture

```mermaid
flowchart TD
    Client["Client or coding agent (baggage: klados-preview=<token>)"] --> IngressGW["North-South Gateway (HTTPRoute)"]
    IngressGW -->|"W3C baggage or pr-42.example.com (injects baggage)"| PrevAPI["Service: api-service-pr-42"]
    IngressGW -->|"default"| BaseAPI["Service: api-service"]

    PrevAPI -->|"http://billing-service (propagates baggage)"| MeshBilling["GAMMA Mesh HTTPRoute (parentRef: Service/billing-service)"]
    MeshBilling -->|"baggage: klados-preview=<token>"| PrevBilling["Service: billing-service-pr-42"]
    MeshBilling -->|"default"| BaseBilling["Service: billing-service"]

    PrevAPI --> PrevRedis["Resource cache (cache-pr-42)"]
    PrevBilling --> PrevRedis
    Worker["worker-service-pr-42"] --> PrevRedis

    PrevAPI --> PrevPG["Resource db (db-pr-42)"]
    PrevBilling --> PrevPG
    Worker --> PrevPG
```

---

## Resources: one mechanism for every tool

Klados has no code for PostgreSQL, Redis, or any other tool. A preview lists the [resources](resources.md) it needs, and one engine handles all of them:

```mermaid
flowchart LR
    Class["ResourceClass (postgres, redis, your own)"] --> Plan
    Copy["Copy of a StatefulSet, Deployment, Cluster, or SecretStore"] --> Plan
    Plan["Plan: objects, Jobs, outputs"] --> Engine["Engine: apply, wait, update, delete"]
    Engine -->|"outputs as environment variables"| Services["Services and hooks of the preview"]
```

- **A class or a copy only says what the objects are.** A class is a YAML file with templates. A copy reads the original from the cluster.
- **The engine does everything else, the same way for all tools.** It applies the objects with server-side apply, marks them as belonging to the preview and the resource, waits until they are ready, runs any shared `prepare` Job and the resource's `create` Job, passes on the outputs, and removes objects that a resource no longer has.
- **Cleanup needs only the status.** Klados records each object in `status.resources` before it creates it, and the delete Job before the create Job runs. It can therefore clean up after a class, a profile, or the original of a copy is gone.

To support another tool, add a class. The code of Klados doesn't change.

---

## Separate preview `HTTPRoute` resources, W3C `baggage`, and filter preservation

Klados doesn't modify baseline `HTTPRoute` resources. Instead, it creates dedicated preview `HTTPRoute` resources (`header`, `subdomain`, or `both`, defaulting to `both`) standardized on the **W3C `baggage` header** (`baggage: klados-preview=<token>`):

- **Header route (`<route>-hdr-<preview>`):** Copies every baseline rule that routes to a swapped service—preserving all `Matches`, `Filters`, and `BackendRef` ports—and appends a Gateway API `RegularExpression` match on `baggage` (`klados-preview=<token>`).
- **Subdomain route (`<route>-sub-<preview>` or `<route>-<svc>-sub-<preview>`):** Copies all baseline rules (including deny rules and unswapped backends) onto the preview hostname (`<preview>.<baseDomain>`) and attaches a Gateway API `RequestHeaderModifier` filter setting `baggage: klados-preview=<token>` on every backend-forwarding rule (merging cleanly into any existing `RequestHeaderModifier` filter). Browsers need no extensions, and downstream GAMMA mesh hops automatically receive the preview's W3C `baggage`. Set `routing.unifiedSubdomain: true` (the default when multiple services share one baseline `HTTPRoute`) so frontend and API services share one origin.
- **Sibling routes:** The preview hostname also gets a copy of every other baseline `HTTPRoute` in the same namespace that has the same Gateway and a hostname in common with a copied route. An unswapped `/api`, or a deny rule in a route of its own, therefore works on the preview hostname without extra settings. Klados follows these routes when they change. A route with a wider hostname, such as `*.example.com`, isn't copied, because the Gateway already applies it wherever it covers the preview hostname. Where a sibling has exactly the same match as a copied route, the copied route wins. To add a route of another hostname or Gateway, list it in `routing.extraHttpRouteRefs`.
- **Random tokens by default:** `routing.randomHeaderValue` defaults to `true` (`--random-header=true`), generating an unguessable per-preview routing token stored in `klados.io/header-token` unless you explicitly set `routing.headerValue` or `routing.randomHeaderValue: false`.

## Platform-owned `ServiceProfile`, `KladosPolicy`, and stateful hooks

- **`ServiceProfile` (`serviceprofiles.klados.io`):** Platform teams define each logical service once—mapping Nx apps to one or more `Deployment` or `StatefulSet` resources, locking mandatory `volumeOverrides`, `configMapOverrides` and `secretOverrides` (with placeholders such as `{{.PreviewName}}`, `{{.BaseNamespace}}`, `{{.WorkloadName}}`, `{{.TargetService}}`, `{{.PreviewSecretName}}`, `{{.HookOutput.<KEY>}}`, `{{.Resource.<name>.<output>}}`, and in-place baseline edits via `{{ .Baseline | replace / regexReplace / jq }}`), environment variables that turn off background sweeps (always applied last so per-container overrides cannot bypass them), resources such as databases and caches, and `preProvision`, `postReady`, and `postTeardown` hooks—or setting `cloneable: false` for unsafe services.
- **`KladosPolicy`, `KladosClusterPolicy`, and CEL `ValidatingAdmissionPolicy`:** Enforce `requireServiceProfile`, `blockCustomHooks`, `blockCustomResources`, `blockCustomVolumeOverrides`, `blockCallerSecretRefs`, `blockManifestOverrides`, `blockNewWorkloads`, `newWorkloadProfile`, `imageEnvVars`, dev-mode guardrails (`allowDevMode`, `blockDevSyncMode`, `blockDevFileExport`, `redactDevEnvKeys`), image registry allowlists (required by default via `--require-image-allowlist=true` across workloads, init containers, hooks, and images in the params of resources), service allowlists and denylists, `allowedResources`, `maxTtl`, `maxPreviewsPerNamespace`, and same-namespace isolation at both admission and reconcile time.
- **Stateful resource-plugin hooks:** Klados pre-creates `ephemeralPVC` volumes before `preProvision` hooks run (exposing `KLADOS_PVC_<VOL>=<pvcName>` to `preProvision`, `postReady`, and `postTeardown` hook pods). Platform hooks defined in `ServiceProfile` never receive caller `preview.Spec.EnvOverrides`, and reserved built-in variables (`PREVIEW_ID`, `BASE_NAMESPACE`, `KLADOS_PVC_*`, `KLADOS_OUTPUT_FILE`, etc.) cannot be overwritten or removed by callers or hooks. `preProvision` hook `Job` resources can write `KEY=VALUE` or JSON outputs to `$KLADOS_OUTPUT_FILE` (using Kubernetes `terminationMessagePath: /klados/outputs`, requiring no RBAC) or `$KLADOS_OUTPUT_SECRET`. Klados records completed hooks in `status.completedHooks` so `Once` hooks never re-run after Job TTL expiry, merges outputs into the preview `Secret` and `configMapOverrides`, and injects them into all preview workloads, init containers, and `postTeardown` jobs. `postReady` hooks run once workloads are ready (and before the preview transitions to `Ready`).

---

## GAMMA service mesh requirements

Your cluster needs a GAMMA-compliant service mesh only if you enable `meshRouting: true` for east-west (service-to-service) multi-hop preview routing.

> [!IMPORTANT]
> East-west GAMMA routing requires both a GAMMA-compliant service mesh installed in the cluster and outbound forwarding of the W3C `baggage` header by every application in the request path. Klados supplies neither.
>
> **Mesh-free alternative (`routing.rewriteServiceUrls: true`):** If your cluster doesn't run a GAMMA mesh or your applications don't propagate headers, set `routing.rewriteServiceUrls: true` (or pass `--rewrite-service-urls`). Klados rewrites plain environment variables and `configMapOverrides` values in preview pods that point to swapped baseline services (for example, `http://api:8080` or `api.app.svc`) so they connect directly to the preview `Service` (`api-pr-42`).

| Capability | Requires GAMMA mesh | Handled by |
| --- | --- | --- |
| North-south ingress (`httpRouteRef`, header or subdomain routing) | No | Any Gateway API controller (Envoy Gateway, Cilium, NGINX Gateway Fabric, Traefik, or Istio Ingress) |
| Databases, caches, and other resources | No | Klados |
| Background workers (`worker-service` with no HTTP routing or `Service`) | No | Direct connection to the resources of the preview through environment variables |
| Direct preview-to-preview calls (`routing.rewriteServiceUrls: true`) | No | Rewritten service URLs in preview pod environment variables |
| East-west multi-hop routing (`meshRouting: true`, for example, `api` to `http://billing` to `billing-pr-42`) | Yes | A GAMMA-compliant service mesh and application header forwarding |

Without a GAMMA mesh installed, Kubernetes accepts the `HTTPRoute` resource when Gateway API CRDs exist, but no proxy enforces it—internal calls from `api-pr-42` to `http://billing` route directly to the baseline `billing` service.

### Supported GAMMA meshes

Any service mesh implementing the Gateway API GAMMA specification (`HTTPRoute` with `parentRefs: [{ group: "", kind: "Service", name: "<svc>" }]`) works directly:

- **Istio:** Classic sidecar mode or sidecar-less Ambient mode with L7 Waypoint proxies.
- **Cilium:** eBPF-based and sidecar-less; provides CNI, north-south Gateway API, and east-west GAMMA routing in one stack.
- **Linkerd:** Version 2.14 or later with lightweight Rust proxy sidecars.

### Which Service ports are routed

Klados routes one port of each `Service`: the first one. To route another port, set `meshPorts` next to `meshRouting` in the `ServiceProfile` or the `services[]` entry:

```yaml
workloads:
  - targetService: api-service
    meshRouting: true
    meshPorts: [8080]
```

List more than one port only if your mesh keeps the routes of each port apart. Cilium doesn't: it ignores `parentRefs[].port` and merges all routes of a `Service`, so a call to one port can reach another, also for callers that aren't part of a preview ([cilium/cilium#49288](https://github.com/cilium/cilium/issues/49288)).

Calls to the other ports of the `Service` always reach the baseline.

### Permanent routes

For every workload with `meshRouting: true` in a cloneable `ServiceProfile`, Klados also keeps a route that sends all calls to the baseline `Service`, named `<service>-meshbase-p<port>-<profile>`. A mesh such as Cilium starts to proxy a `Service` at its first route and stops at its last, and cuts the open connections to it both times. With the permanent route, that happens when you add or remove `meshRouting` in the profile, not each time a preview comes or goes. A preview that turns on `meshRouting` for a service without a profile, or with `--swap <service>,mesh`, has no such route.

### Cilium

- Calls to a routed `Service` pass through the node's Envoy, also outside previews. A call without any data for 300 seconds is cut. Send keep-alives on long streams, or raise `envoy.streamIdleTimeoutDurationSeconds` in the Cilium Helm chart.
- Traffic that enters through a `Gateway` doesn't use mesh routes. Set `httpRouteRef` for it.

### Combine mesh routing with URL rewriting

Mesh routing follows the header of an incoming request. Work that a copy starts by itself, such as a timer or a startup task, has no header and calls the baseline services. Set `routing.rewriteServiceUrls: true` as well, so the copies call each other directly, and the mesh covers the calls that go through services without a copy.

> [!WARNING]
> Services that forward `baggage` should do so only for hosts inside the cluster. OpenTelemetry's baggage propagator adds the header to every outgoing request, so third parties also receive the preview's token.

---

## Safety: background sweeps, shared systems, and security guardrails

### Background sweeps and non-cloneable services

A cloned workload runs all background loops from the baseline image. If a service runs a periodic sweep that reconciles a shared external system (such as object storage, Vault, IAM, or an external control plane) against its isolated preview database, it might treat the baseline environment's live state as orphaned and delete or suspend baseline resources.

- **Turn off sweeps in previews:** Pass `envOverrides` (including `remove: true` or `valueFrom`) to turn off background sweepers on cloned services.
- **Mark services unsafe to clone:** Annotate a baseline `Deployment` or `StatefulSet` with `klados.io/cloneable: "false"` (or `klados.io/unsafe-to-clone: "true"`). Klados refuses to clone it and marks the preview failed with `ServiceNotCloneable`.
- **Isolate shared volumes, `ConfigMap` resources, and external control planes:** Use `volumeOverrides` (`emptyDir`, `ephemeralPVC`, `subPath`, `configMap`, `secret`, or `replace`), `configMapOverrides`, `secretOverrides`, and `hooks.preProvision`, `hooks.postReady`, and `hooks.postTeardown` jobs to provision and clean up external state.

### Operator security and RBAC scope

- **Policy enforcement for `klados-agent`:** Configure `--allowed-image-registries`, `--allowed-services` or `--denied-services`, and `--max-previews-per-namespace` (or `policy.*` in the Helm chart) whenever you grant CI pipelines or AI agents the `klados-agent` role, so untrusted images can't inherit baseline `ServiceAccount` or `Secret` resources.
- **Same-namespace enforcement:** Cross-namespace references where `spec.baseNamespace` differs from `metadata.namespace` are denied by default (`--allow-cross-namespace=false`).
- **Who can create classes:** Klados creates the objects of a `ResourceClass` with its own permissions, and trusts the images in it. Classes are cluster-scoped for this reason. Let only cluster administrators change them.
- **Operator `Secret` access:** The operator `Role` requires `Secret` access in its watched namespace to read the Secrets that resource classes and copies name, and to manage the ones of previews (`prev-*-secrets`, `klados-resource-*`, `prev-*-dev-auth`, and cloned `sec-*` Secrets). Scope the operator with `--watch-namespace=<namespace>` in multi-tenant clusters.

---

## Unsupported workload types

Klados clones `Deployment` and `StatefulSet` resources (`workloadKind: Deployment` or `StatefulSet`, auto-detected when omitted). Baseline `CronJob` and `Job` resources aren't cloned as workloads—use `spec.hooks.preProvision`, `spec.hooks.postReady`, and `spec.hooks.postTeardown` (or `--jobs-as-hooks` for PR manifest `Job`s) for one-off tasks.

---

## Why databases and caches don't use GAMMA mesh routing

Klados connects preview workloads to databases and caches with environment variables such as `DATABASE_URL` and `REDIS_URL`, and not with mesh routing, for three reasons:

1. **No HTTP headers in database or Redis wire protocols:** GAMMA `HTTPRoute` resources match HTTP L7 headers (such as W3C `baggage`). The PostgreSQL wire protocol and Redis RESP are raw TCP protocols without HTTP headers, so a mesh proxy can't inspect a SQL query or Redis command to determine its preview.
2. **Persistent connection pools and background workers have no request context:** ORMs and Redis clients (`pg`, Prisma, TypeORM, and `ioredis`) maintain long-lived TCP connection pools. Background workers (BullMQ, Redis Streams `XREADGROUP`, and Redis Pub/Sub `SUBSCRIBE`) run pull or subscription loops outside any inbound HTTP request, so no routing header is attached to a queue poll.
3. **Unchanged baseline services can't safely multiplex databases:** When `api-pr-42` calls an unchanged baseline service (for example, `auth`), that baseline pod serves baseline traffic and all other previews at the same time, so its connection pool stays on the baseline database and Redis instance. If a preview needs an unchanged service to read and write the preview database and Redis, include it in `spec.services` with its baseline image and `meshRouting: true`.

---

## Comparison with mirrord, Signadot, vCluster, and Telepresence

See the dedicated [Comparison guide](comparison.md) for a full feature matrix and architecture-level breakdown comparing Klados with **mirrord**, **Signadot**, **vCluster**, and **Telepresence**.
