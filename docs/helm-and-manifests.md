# Helm chart & manifest diff support

When a pull request modifies both application code and Kubernetes manifests (Helm charts, Kustomize overlays, or plain YAML), Klados diffs the PR's rendered manifests against the baseline and applies the changes safely inside the branched preview environment—without mutating any baseline staging resource and without requiring Git credentials or Helm inside the cluster.

---

## How it works

1. **Render & diff in CI or locally (`klados diff` / `klados up`):**
   `klados` renders or reads the PR manifests (`--helm-chart` or `--manifests`) and diffs them against the baseline (`--helm-base-ref`, `--helm-base-chart`, `--base-manifests`, or the live cluster baseline when omitted).
2. **Structured overrides stored on `PreviewEnvironment`:**
   - **Modified `Deployment` / `StatefulSet`:** Computed as a Kubernetes Strategic Merge Patch (`services[].manifest.podSpecPatch`) plus pod annotation diffs (`podAnnotations` / `removePodAnnotations`).
   - **Brand-new `Deployment` / `StatefulSet`:** Stored with `services[].manifest.createIfMissing: true` and `podTemplate` (plus `volumeClaimTemplates` for `StatefulSet`s).
   - **Modified or new `ConfigMap`:** Stored as `configMapOverrides` (`data` + `removeKeys`), cloned with preview-scoped names, and automatically rewired into preview pods (`volumes`, `projected`, `envFrom`, `configMapKeyRef`). Any workload referencing a modified `ConfigMap` is automatically included in the preview even if its `Deployment` YAML did not change.
   - **Modified or new `Service`:** Stored in `services[].manifest.service` (`ports`, `headless`, `publishNotReadyAddresses`, `createIfMissing`), applied to `<svc>-<preview>` while leaving the baseline `Service` untouched.
   - **Modified or new `HTTPRoute`:** Stored in `routing.httpRouteOverrides`, applied to preview header and subdomain `HTTPRoute`s with `BackendRefs` automatically rewritten to `<svc>-<preview>` (baseline `HTTPRoute`s are never modified).
3. **Isolation & locked `ServiceProfile` guardrails applied last:**
   The operator applies PR manifest patches to the cloned baseline *before* setting the variables of the preview's resources, such as `DATABASE_URL`, and `PREVIEW_ID`, preview selector labels, and locked `ServiceProfile` overrides (`envOverrides`, `volumeOverrides`, `configMapOverrides`). A PR chart can never disable platform guardrails or hijack baseline traffic.

---

## CLI usage

### 1. Preview changes with `klados diff`

```bash
# Diff a local Helm chart against origin/main (uses git archive, never touches your working tree)
klados diff \
  --helm-chart ./charts/app \
  --helm-base-ref origin/main \
  -f ./charts/app/values-staging.yaml \
  --namespace staging

# Diff pre-rendered manifests (Helm, Kustomize, Jsonnet, CDK8s, or plain YAML)
helm template app ./charts/app -f values-staging.yaml > pr.yaml
klados diff --base-manifests base.yaml --manifests pr.yaml --json

# Fail CI if the PR touches unsupported cluster/RBAC/Secret resources
klados diff \
  --base-manifests base.yaml \
  --manifests pr.yaml \
  --on-unsupported-diff fail
```

### 2. Deploy a branched preview with `klados up`

```bash
# Combine PR-built container image(s) with PR Helm chart changes
klados up pr-42 \
  --namespace staging \
  --swap api=ghcr.io/org/api:pr-42 \
  --helm-chart ./charts/app \
  --helm-base-ref origin/main \
  -f ./charts/app/values-staging.yaml \
  --base-domain staging.example.com \
  --unified-subdomain \
  --rewrite-service-urls \
  --on-unsupported-diff warn \
  --wait

# Or pipe rendered YAML directly and diff against live staging baseline
helm template app ./charts/app -f values-staging.yaml | \
  klados up pr-42 -n staging --swap api=ghcr.io/org/api:pr-42 --manifests - --wait
```

> [!TIP]
> If a PR only changes Helm manifests (for example, ConfigMap values, probes, args, ports, or a brand-new workload using an existing image), you can omit `--swap` completely—`klados up` automatically creates preview workloads for every changed or added service detected in the diff.

### 3. Control what a diff adds

A chart change can reach many workloads at once: a new value in a shared ConfigMap adds every workload that reads it. Use these flags with `klados diff` and `klados up`:

| Flag | Effect |
| --- | --- |
| `--exclude-workload <name or glob>` | Leaves matching workloads and their `Service`s out of the diff (repeatable) |
| `--ignore-configmap <name or glob>` | Leaves matching ConfigMaps out, and with them the workloads that only those ConfigMaps would add (repeatable) |
| `--max-diff-workloads <n>` | Fails when the diff adds more than `n` workloads that `--swap` doesn't name |
| `--jobs-as-hooks` | Runs new and changed `Job`s as preview hooks |

Try the result first with `klados up ... --dry-run`.

With `--jobs-as-hooks`, Helm `post-install` and `post-upgrade` `Job`s become `postReady` hooks, and Helm `pre-install` and `pre-upgrade` `Job`s (as well as plain `Job`s) become `preProvision` hooks. Other Helm hook types (such as `test` or `pre-delete`) are left reported as unsupported. Before you turn it on:

- **`--helm-chart` passes `--no-hooks` to `helm template`**, so `--helm-chart` / `--helm-base-ref` / `--helm-base-chart` only see plain `Job`s. To convert `helm.sh/hook` `Job`s too, render both versions yourself with `helm template` and pass `--manifests` and `--base-manifests`.
- A converted `Job` must have a single container and no `initContainers`, `volumes`, or `workingDir`; any `serviceAccountName` is stripped (with a warning) so it runs with the default `ServiceAccount`.
- The `Job` must read its database from the variables that Klados sets, such as `DATABASE_URL`. Klados refuses to run it when the preview has no database of its own, so a migration can't reach the baseline's data.
- Render the baseline with `--helm-base-ref`, `--helm-base-chart`, or `--base-manifests`. Finished `Job`s are often gone from a live cluster, so against a live baseline every `Job` counts as new.

Additional Helm flags on `klados diff` and `klados up`: `--helm-release`, `--helm-base-values`, `--helm-base-set`, and (on `klados diff`) `--base-namespace`. `--helm-base-ref` also builds the dependencies of the baseline chart when they are charts in the same repository.

---

## Supported vs. unsupported manifest changes

| Resource / change | Supported | Behavior in branched preview |
| --- | --- | --- |
| `Deployment` / `StatefulSet` `PodSpec` (args, command, probes, ports, env, envFrom, volumes, volumeMounts, resources, sidecars, initContainers, safe `securityContext`, pod annotations) | **Yes** | Applied via Strategic Merge Patch (`podSpecPatch`) before Klados isolation and locked `ServiceProfile` overrides |
| Brand-new `Deployment` / `StatefulSet` + `Service` in PR | **Yes** | Created as `<svc>-<preview>` with `createIfMissing: true`, wired to the preview's resources and `rewriteServiceUrls`, deleted on teardown |
| Modified or new `ConfigMap` (added/changed/removed keys) | **Yes** | Cloned/created as preview-scoped ConfigMap and rewired into preview pods; referencing workloads are auto-included |
| Modified `Service` ports, headless setting, or `publishNotReadyAddresses` | **Yes** | Applied to preview `Service` `<svc>-<preview>`; baseline `Service` untouched |
| Modified or new Gateway API `HTTPRoute` rules | **Yes** | Applied to preview header/subdomain `HTTPRoute`s with preview header/baggage match and rewritten `BackendRefs`; baseline `HTTPRoute` untouched |
| Unchanged `Role`, `ServiceAccount`, `HPA`, `PDB`, etc. in the same chart | **Ignored cleanly** | Filtered out when unchanged (including `helm.sh/chart` and `app.kubernetes.io/version` label bumps) |
| New or changed `Job` | **With `--jobs-as-hooks`** | Runs as a `preProvision` or `postReady` hook against the preview's own database |
| Modified/added `Secret`, `Role`, `ClusterRole`, `RoleBinding`, `ServiceAccount`, `CRD`, `Ingress`, `Job`, `CronJob`, standalone `PVC`, or deleted baseline resources | **Reported as unsupported** | Controlled by `--on-unsupported-diff=warn\|fail\|ignore` (default `warn`) |

---

## Security guardrails & `KladosPolicy`

PR manifest overrides are **strict by default** at both Kubernetes admission (`ValidatingAdmissionPolicy`) and operator reconciliation:

- **Image registry allowlists:** Every container and `initContainer` image in `podSpecPatch` and `podTemplate` (including newly added sidecars) is enforced against `KladosPolicy.spec.allowedImageRegistries`, `--allowed-image-registries`, and `ServiceProfile.spec.allowedImageRegistries`.
- **No ServiceAccount, pod-annotation, or privilege escalation:** Caller manifests cannot change `serviceAccountName`, set `automountServiceAccountToken: true`, enable `hostNetwork`/`hostPID`/`hostIPC`/`shareProcessNamespace`, set `nodeName`, `priorityClassName`/`priority`, `runtimeClassName`, `hostPort`, `ephemeralContainers`, `privileged: true`, `allowPrivilegeEscalation: true`, `runAsNonRoot: false`, `runAsUser: 0`, `runAsGroup: 0`, `fsGroup: 0`, `supplementalGroups` containing `0`, `Unconfined` `seccompProfile`/`appArmorProfile`, non-`Default` `procMount`, `windowsOptions.hostProcess`, custom `seLinuxOptions`, `sysctls`, Linux capabilities other than `NET_BIND_SERVICE`, or privileged/injection pod annotations (`vault.hashicorp.com/*`, `iam.amazonaws.com/*`, `eks.amazonaws.com/*`, `sidecar.istio.io/inject`, `linkerd.io/inject`, `k8s.v1.cni.cncf.io/*`, AppArmor/seccomp annotations). `podSpecPatch` also rejects unknown/non-canonical JSON keys, root or `securityContext` `$patch` directives, nulling `securityContext`/`automountServiceAccountToken`, and weakening baseline pod hardening. Safe hardening (`runAsNonRoot: true`, `runAsUser > 0`, `readOnlyRootFilesystem: true`, `capabilities.drop: ["ALL"]`) is permitted.
- **No `hostPath`, CSI, or baseline PVC hijacking:** Volumes in `podSpecPatch` and `podTemplate` are restricted to safe pod-scoped sources (`emptyDir`, `configMap`, `secret`, `downwardAPI`, `projected` without `serviceAccountToken` or `clusterTrustBundle`); `hostPath`, node/CSI volumes, arbitrary `persistentVolumeClaim` mounts, and `volumeClaimTemplates` setting `dataSource`/`dataSourceRef`/`volumeName` are blocked.
- **Protected secrets & `blockCallerSecretRefs`:** References to operator/superuser secrets are always denied, and all caller secret references are blocked when `KladosPolicy.spec.blockCallerSecretRefs: true`.
- **HTTPRoute isolation:** Cross-namespace `BackendRefs`, non-Gateway `ParentRefs`, `extensionRef` filters, and non-Service or cross-namespace `requestMirror` backends are rejected; header routes always enforce the preview header/baggage match.
- **Policy controls:**
  - `KladosPolicy.spec.blockManifestOverrides: true` — disable all caller manifest and `HTTPRoute` overrides.
  - `KladosPolicy.spec.blockNewWorkloads: true` — allow patching existing baseline services only; block `createIfMissing: true` workloads and routes.
  - `KladosPolicy.spec.newWorkloadProfile` — assign a default `ServiceProfile` to brand-new PR workloads so `requireServiceProfile: true` and `createIfMissing: true` work together.

---

## GitHub Actions example

```yaml
- name: Check out base and PR commits
  uses: actions/checkout@v4
  with:
    fetch-depth: 0 # Needed so origin/${{ github.base_ref }} is available for --helm-base-ref

- name: Deploy preview with Helm chart diff
  run: |
    IMAGE="ghcr.io/${{ github.repository }}:pr-${{ github.event.pull_request.number }}-${{ github.sha }}"
    klados up "pr-${{ github.event.pull_request.number }}" \
      --namespace staging \
      --swap "api-service=${IMAGE}" \
      --helm-chart ./charts/app \
      --helm-base-ref "origin/${{ github.base_ref }}" \
      -f ./charts/app/values-staging.yaml \
      --base-domain staging.example.com \
      --unified-subdomain \
      --rewrite-service-urls \
      --on-unsupported-diff warn \
      --wait \
      --json
```
