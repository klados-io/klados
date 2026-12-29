<p align="center">
  <img src="site/logo.svg" alt="Klad — Klados Axolotl mascot" width="320" />
</p>

<h1 align="center">klados</h1>

<p align="center">
  <strong>Branch your cluster. Never clone it.</strong><br />
  Ephemeral preview environments for Kubernetes.
</p>

<p align="center">
  <a href="https://klados.io">Website</a> ·
  <a href="https://klados.io/docs/">Documentation</a> ·
  <a href="https://klados.io/docs/ci.html">CI/CD</a> ·
  <a href="docs/architecture.md">Architecture</a> ·
  <a href="docs/crd-and-cli.md">CLI &amp; CRD Reference</a>
</p>

---

## What it does

**Klados** is an open-source Kubernetes operator (`klados-operator`) and CLI (`klados`) for spinning up isolated multi-service preview environments inside your existing staging cluster:

- **Local hot-reload development (`klados dev`)** — Run mixed-workload monorepo services natively on your laptop (`tunnel` mode via unprivileged `klados-tunnel`) or with in-cluster file sync (`sync` mode), sharing your preview's isolated database, cache, and URL with zero Docker builds.
- **Swap only changed services** — Clones only the modified Deployments/StatefulSets while reusing all unchanged staging workloads.
- **Helm chart & manifest diff support** — Diffs PR Helm charts or Kubernetes manifests against baseline (`klados diff` / `klados up --helm-chart` / `--manifests`) to apply PodSpec patches, ConfigMaps, Service ports, HTTPRoutes, and brand-new PR workloads safely.
- **Standard Gateway API & GAMMA routing** — Routes north-south and east-west preview traffic via W3C `baggage` and preview subdomains (with Gateway API `RequestHeaderModifier` injecting `baggage` automatically) with zero agents on live pods.
- **Isolated state per preview** — Gives each preview its own databases, caches, and queues. Classes for PostgreSQL, Redis, MySQL, MongoDB, Kafka, MinIO, Vault, and others are included. Add your own in YAML, or copy a `StatefulSet` with its data.
- **Platform guardrails & self-cleaning lifecycle** — Platform-owned `ServiceProfile`, `ResourceClass`, `KladosPolicy`, and `KladosClusterPolicy` CRDs with automatic TTL cleanup.

## Installation

### 1. Install the operator

**kubectl (single manifest):**

```bash
kubectl apply -f https://klados.io/install.yaml
kubectl apply -f https://klados.io/classes.yaml
```

**Helm:**

```bash
helm install klados oci://ghcr.io/klados-io/charts/klados \
  --namespace klados-system --create-namespace \
  --set 'policy.allowedImageRegistries={ghcr.io/myorg/}'
```

The operator fails closed until an image registry allowlist is configured (via `policy.allowedImageRegistries`, a `KladosPolicy`, or a `KladosClusterPolicy`). The chart installs the resource classes too. `helm upgrade` doesn't update CRDs, so before you upgrade the chart, update them with `helm show crds oci://ghcr.io/klados-io/charts/klados | kubectl apply --server-side -f -`.

To set up the services that previews can swap (along with a namespace policy and optional PostgreSQL server), use the [`klados-previews` chart](docs/previews-chart.md).

### 2. Install the CLI

```bash
# Pass --operator to install both the CLI and operator
curl -fsSL https://klados.io/install.sh | sh
```

### 3. Spin up a preview

```bash
klados up pr-42 -n staging \
  --swap api=ghcr.io/org/api:pr-42 \
  --resource db=postgres \
  --wait
```

## Documentation

Full multi-page docs and live simulator are available at **[klados.io/docs/](https://klados.io/docs/)**.

In-repo Markdown guides:

- [Comparison: mirrord, Signadot, vCluster & Telepresence](docs/comparison.md)
- [Architecture, `ServiceProfile` & GAMMA Mesh](docs/architecture.md)
- [Set Up Previews with Helm](docs/previews-chart.md)
- [Local Hot-Reload Development (`klados dev`)](docs/local-dev.md)
- [Helm Chart & Manifest Diff Support](docs/helm-and-manifests.md)
- [Resources: Databases, Caches, Queues & Your Own Classes](docs/resources.md)
- [PostgreSQL](docs/postgres.md)
- [Redis](docs/redis.md)
- [Vault, OpenBao & External Secrets Operator](docs/vault-and-openbao.md)
- [MinIO & S3 Object Storage](docs/minio.md)
- [StatefulSets](docs/statefulsets.md)
- [Zero-Code Service Integration](docs/zero-code-integration.md)
- [Runtimes & CRDs Overview](docs/runtimes.md)
- [Agent Substrate Integration](docs/agent-substrate.md)
- [GitHub Actions CI Integration](docs/ci-github.md)
- [GitLab CI Integration](docs/ci-gitlab.md)
- [Monorepo Previews](docs/monorepo.md)
- [Nx Monorepo Integration](docs/monorepo-nx.md)
- [CRDs & CLI Reference](docs/crd-and-cli.md)

## License

Apache-2.0 — see [LICENSE](LICENSE).
