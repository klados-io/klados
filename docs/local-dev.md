# Local hot-reload development (`klados dev`)

`klados dev` gives you sub-second local hot reload against a real, isolated Klados preview environment—**no Docker builds, no registry pushes, no privileged pods, no `LD_PRELOAD` or macOS SIP patching, and no `sudo` VPN daemons**.

It is designed for **mixed-workload monorepos** (Node/TypeScript frontends and APIs, Go/Python/Rust services, background workers, and Linux-only services) sharing one isolated preview database, the other [resources](resources.md) of the preview, and one shareable preview URL (`https://<preview>.<baseDomain>`).

---

## How it works

Klados supports two unified local development modes inside any `PreviewEnvironment`—and you can mix them freely in the same preview alongside standard in-cluster cloned workloads:

| Mode | Where code runs | How it works | Best for |
| --- | --- | --- | --- |
| **`tunnel` (default)** | **Natively on your laptop** (`pnpm dev`, `vite`, `air`, `uvicorn --reload`, VS Code / GoLand debugger) | Replaces the preview container with the tiny, unprivileged `klados-tunnel` stub pod while preserving all preview env vars, `DATABASE_URL`, `REDIS_URL`, hooks, `ServiceAccount`, `NetworkPolicy`, and routes. `klados dev` opens an authenticated `yamux` tunnel over Kubernetes API `pods/portforward` (`127.0.0.1:49152`), reverses cluster traffic to `localhost`, and rewrites cluster-internal env vars to local loopback forwarders. | APIs, web frontends (Vite/Next HMR), background workers, local IDE breakpoints. |
| **`sync`** | **In-cluster dev container** | Mounts a shared writable workspace (`emptyDir` or `ephemeralPVC` cache) into your dev container and injects `klados-tunnel` as a sidecar. `klados dev` watches your local directory with `fsnotify`, streams atomic incremental file updates over `yamux`, forwards debugger ports (`9229`, `2345`), and tails container logs. Files are uploaded as soon as the pod starts, before the app is ready, and again whenever the pod is replaced. | Linux-only native extensions, SPIFFE/mTLS services, or ultra-chatty DB loops where WAN latency matters. |

```mermaid
flowchart LR
    Browser["Browser / Curl<br/>https://alice.staging.example.com"] --> GW["Gateway API HTTPRoute<br/>(W3C baggage / WebSocket HMR / SSE)"]
    GW --> PrevSvc["Preview Service<br/>api-alice:8080"]
    PrevSvc --> TunnelPod["klados-tunnel Pod<br/>(non-root stub, full preview env & NetworkPolicy)"]

    TunnelPod <-->|"yamux over K8s API port-forward<br/>(127.0.0.1:49152 + 256-bit token)"| CLI["klados dev (laptop)"]

    CLI -->|"reverse TCP + reload-grace retry"| LocalApp["Local Process / IDE<br/>(pnpm dev / air / dlv)"]
    LocalApp -->|"rewritten env -> 127.0.0.1:543xx"| CLI
    TunnelPod -->|"forward dial inside cluster netns"| PrevDB["Resources of the preview (Postgres, Redis, ...)"]
    TunnelPod -->|"forward dial inside cluster netns"| Siblings["Baseline & Preview Services"]
```

---

## Monorepo configuration (`klados.yaml`)

Check a `klados.yaml` into your monorepo root. `klados dev` automatically discovers it from your current directory or any parent directory:

```yaml
namespace: staging
routing:
  mode: both
  baseDomain: staging.example.com
resources:
  - name: db
    class: postgres
  - name: cache
    class: redis

services:
  web:
    mode: tunnel
    dir: apps/web
    command: ["pnpm", "dev", "--port", "5173"]
    ports:
      - remote: 3000
        local: 5173

  api:
    mode: tunnel
    dir: apps/api
    command: ["pnpm", "dev"]
    ports:
      - remote: 8080
        local: 3000
    forwards:
      - name: billing
        host: billing.staging.svc
        port: 8080
    extraEnv:
      LOG_LEVEL: debug
    # Leave these variables exactly as they are in the pod (host allowlists, URLs handed to other pods)
    skipEnvRewrite: [EGRESS_ALLOWED_URLS]

  worker:
    mode: tunnel
    dir: apps/worker
    command: ["go", "run", "./cmd/worker"]
    # No inbound ports required — still gets isolated preview DATABASE_URL & REDIS_URL!

  substrate-backend:
    mode: sync
    dir: apps/substrate-backend
    sync:
      image: ghcr.io/myorg/go-dev:1.26
      workDir: /workspace
      command: ["air"]
      cachePvcSize: 2Gi
      debugPorts: [2345]
      ignore: ["tmp", "*.log"]
```

### Services with a `ServiceProfile`

`--service` takes either a workload name or a `ServiceProfile` name. If the profile runs several workloads, name the one you develop; the others keep running in the cluster:

```yaml
services:
  docs-api:
    profile: docs            # runs docs-api and docs-worker
    targetService: docs-api  # docs-worker stays in-cluster
```

To resolve profile names, `klados dev` needs `get` on `serviceprofiles.klados.io` in the namespace.

---

## Common workflows

### 1. Multi-service monorepo session
Run multiple local and sync services together in one preview environment:

```bash
# Run selected services from klados.yaml
klados dev alice --services web,api,worker

# Run every service in klados.yaml
klados dev alice --all

# Mix local services with an in-cluster baseline/PR service swap
klados dev alice --services api --swap worker=ghcr.io/myorg/worker:pr-42
```

### 2. Ad-hoc single-service session (no `klados.yaml` required)
```bash
klados dev alice -n staging -s api --port 8080:3000 -- pnpm --filter api dev
```

### 3. IDE debugger / attach-only mode
Omit the command and pass `--env-file` to keep the tunnel and DB/Redis forwarders alive while you launch your service from VS Code or GoLand:

```bash
klados dev alice -n staging -s api --port 8080:3000 --env-file apps/api/.env.klados
```

### 4. Incremental multi-terminal attach
By default, `klados dev` **merges** new services into an existing `PreviewEnvironment` instead of overwriting sibling services:

```bash
# Terminal 1
klados dev alice -n staging -s api --port 8080:3000 -- pnpm --filter api dev

# Terminal 2 (attaches worker to the same preview without disrupting api)
klados dev alice -n staging -s worker -- go run ./apps/worker
```

Pass `--replace` to overwrite `spec.services` instead, or `--down` to delete the `PreviewEnvironment` when you press `Ctrl+C` (by default, the preview stays warm so your next `klados dev` re-attaches in ~1 second with your database state intact).

---

## Environment variable rewriting, mounted configs & local proxy

In `tunnel` mode, `klados dev` pulls the **exact resolved environment** from the preview pod (including the variables of its resources, `secretOverrides`, `preProvision` hook outputs, and locked `ServiceProfile` overrides) and automatically:

1. **Rewrites cluster-internal URLs** (`http://`, `https://`, `ws://`, `wss://`, `postgres://`, `postgresql://`, `redis://`, `rediss://`, `mysql://`, `mariadb://`, `mongodb://`, `amqp://`, `amqps://`, `nats://`, `kafka://`, `grpc://`, `grpcs://`, `clickhouse://`, `memcached://`) pointing at single-label service names, `*.<baseNamespace>`, `*.svc`, `*.svc.cluster.local`, or `*.cluster.local` to deduplicated local `127.0.0.1:<port>` forwarders backed by `klados-tunnel`. External internet URLs (such as `https://api.stripe.com`) and wildcard hosts (`https://*:443`) are never touched. List a variable in `skipEnvRewrite` to pass it through unchanged.
2. **Rewrites split host/port variables** (`DB_HOST`/`DB_PORT`, `PGHOST`/`PGPORT`, `REDIS_HOST`/`REDIS_PORT`, etc.) and bare `host:port` / comma-separated broker lists on keys ending in `_ADDR`, `_ADDRESS`, `_ENDPOINT`, `_BROKERS`, `_SERVERS`, or `_HOST_PORT`.
3. **Materializes mounted `ConfigMap` volumes** into a private `0700` temporary directory (cleaned up on exit) and rewrites env vars pointing to those container paths (skip with `--no-mount-files`). Kubernetes `Secret`, projected `ServiceAccountToken`, `emptyDir`, and `PVC` mounts are **never** exported to developer laptops.
4. **Starts a local cluster-aware HTTP `CONNECT` + SOCKS5 proxy** (exposed as `KLADOS_PROXY_ADDR`, and optionally injected into `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY` with `--proxy-env`) that routes cluster-internal hosts (single-label names, `*.<baseNamespace>`, `*.svc`, `*.svc.cluster.local`, and `*.cluster.local`) through the preview pod and public hosts directly.
5. **Buffers hot-reload restarts (`--reload-grace 3s`)** so requests arriving during a 200ms `tsx watch` / `air` restart wait briefly instead of flashing `502`/`503`.
6. **Auto-reconnects seamlessly:** If your laptop sleeps or Wi-Fi drops, `klados dev` transparently reconnects `portforward` + `yamux` while keeping all local `127.0.0.1:<port>` listeners bound on the same ports.

---

## Multi-developer concurrency on a shared cluster

Multiple developers can run `klados dev` simultaneously against the same shared staging cluster without stepping on each other:

- **Isolated preview slice per developer:** When Alice runs `klados dev alice -s api` and Bob runs `klados dev bob -s api`, Klados creates separate stub Deployments/Services (`api-alice` vs `api-bob`), separate auth Secrets (`prev-alice-dev-auth` vs `prev-bob-dev-auth`), separate URLs (`https://alice.staging.example.com` vs `https://bob.staging.example.com`), separate random W3C `baggage` tokens, and separate branched Postgres/Redis instances. Baseline `api` is never modified.
- **No laptop port conflicts:** Local ports bind only on each developer's own laptop, so Alice and Bob can both run `api` on `localhost:3000` at the same time.
- **Per-developer preview naming:** Each `klados-tunnel` pod holds one active `yamux` client session (new authenticated connections replace stale ones for instant reconnect), so give each developer or branch its own preview name (`alice`, `bob-billing`). Two developers *can* intentionally share one preview when attaching to *different* services (`api` vs `web`).

---

## Security & governance (`KladosPolicy`)

Local dev mode enforces the same zero-privilege, fail-closed security model as the rest of Klados:

- **Non-root, read-only stub container:** `klados-tunnel` runs on `gcr.io/distroless/static:nonroot` (`USER 65532:65532`, `readOnlyRootFilesystem: true`, `allowPrivilegeEscalation: false`, all capabilities dropped).
- **Loopback-only control plane + 256-bit token:** The control port (`127.0.0.1:49152`) is never bound on `0.0.0.0` or exposed on a Kubernetes `Service`. Attaching requires Kubernetes `pods/portforward` RBAC **and** the per-preview 256-bit token from `Secret/prev-<name>-dev-auth`.
- **Operator-controlled tunnel image & validated sync paths:** Callers cannot override `--tunnel-image` (`helperPodDefaults.tunnelImage` in Helm); `dev.sync.image` is validated against `allowedImageRegistries` and `ServiceProfile.spec.allowedImageRegistries`, and `dev.sync.workDir` rejects `/` and system/secret paths (`/proc`, `/sys`, `/dev`, `/run/secrets`, `/var/run/secrets`).
- **Pod-level redaction & ConfigMap-only export:** Variables matching `redactDevEnvKeys` are stripped from the stub PodSpec itself (so kubelet `$(VAR)` expansion cannot leak them or the tunnel auth token), and only `ConfigMap` volumes are ever exported (`blockDevFileExport: true` disables even those).
- **Policy controls** in `KladosPolicy` / `KladosClusterPolicy` and operator flags:

```yaml
apiVersion: klados.io/v1alpha1
kind: KladosPolicy
metadata:
  name: staging-dev-guardrails
  namespace: staging
spec:
  allowDevMode: true              # Set false in production-like clusters
  blockDevSyncMode: false         # Set true to permit tunnel mode only
  blockDevFileExport: false       # Set true to block reading mounted ConfigMap files onto laptops
  redactDevEnvKeys:               # Strip sensitive env vars from the stub pod and laptop export
    - "*_MASTER_KEY"
    - "AWS_SECRET_*"
```
