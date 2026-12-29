# GitHub Actions integration

Deploy isolated Klados preview environments on every pull request with GitHub Actions, GitHub Container Registry (GHCR), GitHub Environments, sticky PR comments, and automatic teardown when a PR closes or merges.

---

## Prerequisites & repository secrets

1. **Create a least-privilege CI kubeconfig:** Bind a `ServiceAccount` in your staging namespace to the `klados-agent` `ClusterRole` installed by the Helm chart / `install.yaml` (or namespace `Role` in [config/rbac/rbac.yaml](../config/rbac/rbac.yaml)) and save the base64-encoded kubeconfig as the repository secret `PREVIEW_KUBECONFIG` (or authenticate via AWS/GCP/Azure OIDC).
2. **Enforce policy guardrails & service profiles:** Apply a `KladosPolicy` (and optional `ServiceProfile`s, or install the [`klados-previews` chart](previews-chart.md)) in the target namespace with `allowedImageRegistries: ["ghcr.io/<your-org>/"]`, `blockCustomHooks: true`, `maxPreviewsPerNamespace`, and `maxTtl`.
3. **Grant `GITHUB_TOKEN` permissions:** Your workflow needs `contents: read`, `packages: write`, and `pull-requests: write`.

---

## Complete pull request workflow

Save as `.github/workflows/preview.yml` (if you don't use a `ServiceProfile` that sets `httpRouteRef`, append `,route=${TARGET_SERVICE}-route` to `--swap`):

```yaml
name: Preview Environment

on:
  pull_request:
    types: [opened, synchronize, reopened, closed]

concurrency:
  group: preview-pr-${{ github.event.pull_request.number }}
  cancel-in-progress: true

env:
  PREVIEW_NAMESPACE: staging
  TARGET_SERVICE: api-service
  BASE_DOMAIN: staging.example.com

jobs:
  deploy-preview:
    if: github.event.action != 'closed'
    runs-on: ubuntu-latest
    permissions:
      contents: read
      packages: write
      pull-requests: write
    environment:
      name: preview/pr-${{ github.event.pull_request.number }}
      url: ${{ steps.preview.outputs.url }}
    steps:
      - uses: actions/checkout@v4

      - name: Log in to GHCR
        uses: docker/login-action@v3
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}

      - name: Build and push preview image
        uses: docker/build-push-action@v6
        with:
          context: .
          push: true
          tags: ghcr.io/${{ github.repository }}:pr-${{ github.event.pull_request.number }}-${{ github.sha }}

      - name: Install klados CLI
        run: curl -fsSL https://klados.io/install.sh | sh

      - name: Configure kubeconfig
        run: |
          mkdir -p ~/.kube
          echo "${{ secrets.PREVIEW_KUBECONFIG }}" | base64 -d > ~/.kube/config
          chmod 600 ~/.kube/config

      - name: Deploy preview and wait until Ready
        id: preview
        run: |
          IMAGE="ghcr.io/${{ github.repository }}:pr-${{ github.event.pull_request.number }}-${{ github.sha }}"
          OUT=$(klados up "pr-${{ github.event.pull_request.number }}" \
            --namespace "${PREVIEW_NAMESPACE}" \
            --swap "${TARGET_SERVICE}=${IMAGE}" \
            --base-domain "${BASE_DOMAIN}" \
            --resource db=postgres \
            --resource cache=redis \
            --ttl 24h \
            --wait \
            --json)
          echo "${OUT}"
          {
            echo "url=$(echo "${OUT}" | jq -r '.previewUrl')"
            echo "header=$(echo "${OUT}" | jq -r '.routingHeader')"
            echo "resources=$(echo "${OUT}" | jq -r '[.resources[]? | "\(.name) (\(.type))"] | join(", ")')"
            echo "expires=$(echo "${OUT}" | jq -r '.expiresAt // "-"')"
          } >> "$GITHUB_OUTPUT"

      - name: Post or update sticky PR comment
        uses: actions/github-script@v7
        env:
          PREVIEW_URL: ${{ steps.preview.outputs.url }}
          PREVIEW_HEADER: ${{ steps.preview.outputs.header }}
          PREVIEW_RESOURCES: ${{ steps.preview.outputs.resources }}
          PREVIEW_EXPIRES: ${{ steps.preview.outputs.expires }}
        with:
          script: |
            const marker = '<!-- klados-preview -->';
            const body = [
              marker,
              `### Preview environment ready (\`pr-${context.issue.number}\`)`,
              '',
              `| Resource | Value |`,
              `| --- | --- |`,
              `| **URL** | ${process.env.PREVIEW_URL} |`,
              `| **Routing header** | \`${process.env.PREVIEW_HEADER}\` |`,
              `| **Resources** | ${process.env.PREVIEW_RESOURCES} |`,
              `| **Expires** | \`${process.env.PREVIEW_EXPIRES}\` |`,
            ].join('\n');

            const { data: comments } = await github.rest.issues.listComments({
              owner: context.repo.owner,
              repo: context.repo.repo,
              issue_number: context.issue.number,
            });
            const existing = comments.find((c) => c.body && c.body.includes(marker));
            if (existing) {
              await github.rest.issues.updateComment({
                owner: context.repo.owner,
                repo: context.repo.repo,
                comment_id: existing.id,
                body,
              });
            } else {
              await github.rest.issues.createComment({
                owner: context.repo.owner,
                repo: context.repo.repo,
                issue_number: context.issue.number,
                body,
              });
            }

  teardown-preview:
    if: github.event.action == 'closed'
    runs-on: ubuntu-latest
    steps:
      - name: Install klados CLI
        run: curl -fsSL https://klados.io/install.sh | sh

      - name: Configure kubeconfig
        run: |
          mkdir -p ~/.kube
          echo "${{ secrets.PREVIEW_KUBECONFIG }}" | base64 -d > ~/.kube/config
          chmod 600 ~/.kube/config

      - name: Tear down preview environment
        run: |
          klados down "pr-${{ github.event.pull_request.number }}" \
            --namespace "${PREVIEW_NAMESPACE}" \
            --wait
```

---

## Helm chart & manifest diffs

If pull requests also modify Helm charts or Kubernetes manifests (probes, args, sidecars, ConfigMaps, Service ports, HTTPRoutes, or brand-new services), pass `--helm-chart` and `--helm-base-ref "origin/${{ github.base_ref }}"` (with `fetch-depth: 0` on `actions/checkout`) or `--base-manifests` / `--manifests` to `klados up`. See the dedicated [Helm chart & manifest diff guide](helm-and-manifests.md).

---

## Monorepos & Nx

For multi-service monorepo path filtering and Nx affected workflows, see the dedicated [Monorepo guide](monorepo.md) and [Nx guide](monorepo-nx.md).

---

## Container image & security notes

- **Container image alternative:** Jobs that only run `klados` (such as `teardown-preview`) can use `container: ghcr.io/klados-io/klados-cli:latest`, which bundles `klados`, `jq`, `curl`, and `bash`.
- **Fork pull requests:** Keep previews on `pull_request` (not `pull_request_target`) so repository secrets are never exposed to untrusted fork code.
