# CRD and CLI reference

## `PreviewEnvironment` CRD (`klados.io/v1alpha1`, shortName: `prev`)

```yaml
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: pr-42
  namespace: app
spec:
  baseNamespace: app
  services:
    - targetService: api                                     # Auto-resolves ServiceProfile/api if present
      image: registry.example.com/org/api:pr-42-a1b2c3d      # Optional: omit to inherit baseline image
    - targetService: telemetry-collector
      workloadKind: StatefulSet                              # Auto-detected if omitted
      image: registry.example.com/org/collector:pr-42-a1b2c3d
      meshRouting: true
      hostEnvVars: ["COLLECTOR_HOST"]                        # Variables that hold only a Service host (with rewriteServiceUrls)
    - targetService: background-worker                       # Baseline Service is optional for workers
      image: registry.example.com/org/worker:pr-42-a1b2c3d
  routing:
    mode: both                                               # header, subdomain, or both (default: both)
    baggageKey: klados-preview                               # W3C baggage key (default: klados-preview)
    randomHeaderValue: true                                  # Unguessable random token stored on the CR
    baseDomain: staging.example.com                          # Subdomain HTTPRoutes inject baggage via RequestHeaderModifier
  resources:                                                 # Databases, caches, queues, ...; see resources.md
    - name: db
      class: postgres                                        # A ResourceClass
      params: {storage: 5Gi}                                 # Settings of the class
      services: ["api"]                                      # Default: every service
      env: {DATABASE_URL: url, DB_HOST: host}                # Variable: output. Default: the variables of the class
    - name: cache
      class: redis
    - name: ledger
      from: {kind: StatefulSet, name: ledger}                # A copy instead of a class
      data: snapshot                                         # empty (default) or snapshot
      env: {LEDGER_ADDRESS: address}
  secretOverrides:                                           # Clone Secrets with other values and rewire the pods
    - name: app-secrets
      data:
        DATABASE_URL: "{{.Resource.db.url}}"
  onRefusedService: Fail                                     # Fail (default), or Skip services that policy refuses
  pinBaseline: false                                         # Set true to keep the baseline a service was first copied from
  failFast:
    maxRestarts: 5                                           # default 5; 0 = never fail on restarts
    imagePullTimeout: 2m                                     # default 2m; 0s = never fail on image errors
  hooks:
    postReady:                                               # Runs after every workload is up, for example, seed data
      - name: seed
        image: registry.example.com/org/seed:v1
  ttl: 24h                                                   # Measured from last update or renewal
```

### Services that policy refuses

By default, one refused service fails the whole preview. With `onRefusedService: Skip` (`--on-refused-service=skip`), Klados leaves that service to the baseline, lists it with the reason in `status.skippedServices`, and starts the rest. Problems of the whole preview, such as a quota or a TTL that is too long, still fail it.

### Pods that can't start

Klados fails a preview early, with the reason in `Ready` and `WorkloadReady`, when a container restarts too often or an image can't be pulled. Adjust the limits in `failFast`. A pod that no node has room for doesn't fail the preview: it waits with the reason `WaitingForCapacity`.

### Baselines that change

A preview follows its baseline: a new rollout of the baseline also updates the preview's copy. `pinBaseline: true` (`--pin-baseline`) keeps the workload as it was when the service was first added. The pin covers the `Deployment` or `StatefulSet` only. ConfigMaps, Secrets, `Service`s, and routes still follow the baseline, and so does an image tag that moves. To take a new baseline, set `pinBaseline` to `false` and then to `true` again.

If the cluster is newer than Klados, a baseline workload or `HTTPRoute` can have fields that Klados doesn't know and can't copy. The condition `BaselineComplete` is then `False` and names them. Upgrade Klados when a missing field matters.

### Variables that hold only a host

`routing.rewriteServiceUrls` rewrites URLs and full `Service` names. It leaves a value such as `billing` alone, because that could be any word. List such variables in `services[].hostEnvVars` or in a profile's `workloads[].hostEnvVars`. Klados then rewrites `svc`, `svc.ns`, and `svc.ns.svc[.cluster.local]`, each with an optional port, and also finds the value in a ConfigMap or Secret behind `valueFrom` or `envFrom`. A Secret value that is more than a host, such as a URL with a password, is never copied into the pod.

Single-service shorthand (`spec.targetService`, optional `spec.image`, and `spec.routing.httpRouteRef`) remains backward-compatible when `spec.services` is omitted. Omitting `image` (or passing `--swap <service>` without `=<image>`) clones the workload using its baseline container image.

---

## `ServiceProfile` CRD (`klados.io/v1alpha1`, shortName: `sp`)

Platform engineers define how each logical application is isolated once in the baseline namespace. When a `PreviewEnvironment` references `targetService: api` (or `profileRef: api`), Klados expands it into the target Kubernetes workloads and enforces locked isolation rules, resources, and hooks:

```yaml
apiVersion: klados.io/v1alpha1
kind: ServiceProfile
metadata:
  name: api
  namespace: app
spec:
  cloneable: true                                            # Set false (for example, for iam) to block cloning
  lockOverrides: true                                        # Callers can't weaken volume, ConfigMap, env, or hook rules
  allowedImageRegistries:
    - registry.example.com/org/
  workloads:
    - targetService: api-service                             # Supports one-to-many (for example, multiple Deployments)
      httpRouteRef: app-gateway-route
      meshRouting: true                                      # Also keeps a permanent route to the baseline Service
      meshPorts: [8080]                                      # default: the Service's first port
      envOverrides:
        - name: EXTERNAL_ENV_NAMESPACE
          value: "preview-$(PREVIEW_ID)"
        - name: DISABLE_GLOBAL_SWEEP
          value: "true"
      volumeOverrides:
        - name: session-storage
          mode: ephemeralPVC                                 # emptyDir, ephemeralPVC, subPath, configMap, secret, or replace
          pvc:
            size: 5Gi
            sharedName: sessions                             # optional: services using the same name mount one PVC
            data: copy                                       # optional: start with the files of the baseline's volume (default: empty)
      configMapOverrides:
        - name: external-env-config
          data:
            setup.yaml: |
              app_url: http://{{.WorkloadName}}.{{.BaseNamespace}}.svc:8080
  resources:                                                 # Only the workloads above get the variables by default
    - name: db
      class: postgres-branch
      params: {host: main-pg-rw, adminSecret: main-pg-superuser, template: app_template}
    - name: cache
      class: redis
      env: {REDIS_URL: url, JOBS_REDIS_URL: url}
  hooks:
    preProvision:
      - name: external-env-init
        image: registry.example.com/org/external-env-cli:v1
        command: ["/bin/sh", "-c"]
        # Write dynamic KEY=VALUE or JSON outputs to $KLADOS_OUTPUT_FILE (injected into preview pods and postTeardown)
        args: ["external-env init --namespace preview-$PREVIEW_ID > $KLADOS_OUTPUT_FILE"]
        serviceAccountName: api-preview-hooks
    postReady:                                               # Runs once every workload is up and can call them
      - name: seed-demo-data
        image: registry.example.com/org/external-env-cli:v1
        command: ["/bin/sh", "-c"]
        args: ["external-env seed --url http://api-service-$PREVIEW_ID.$BASE_NAMESPACE.svc:8080"]
        serviceAccountName: api-preview-hooks
    postTeardown:
      - name: external-env-cleanup
        image: registry.example.com/org/external-env-cli:v1
        command: ["/bin/sh", "-c"]
        args: ["external-env cleanup --namespace preview-$PREVIEW_ID"]
        serviceAccountName: api-preview-hooks
        tokenAudience: api.external-env.svc                  # optional: mounts a token at /var/run/secrets/klados/token
        continueOnFailure: true
```

The preview is `Ready` only after its `postReady` hooks finish, and a failed one fails the preview.

### Edit a baseline value

An override normally replaces a whole variable or a whole key. To keep the baseline's value and change a part of it, use `.Baseline` in `envOverrides`, `configMapOverrides`, or `secretOverrides` of a `ServiceProfile`:

```yaml
workloads:
  - targetService: collector
    envOverrides:
      - name: ALLOWED_HOSTS                                  # Adds the preview's copy of the host
        value: '{{ .Baseline }},api-$(PREVIEW_ID)'
    configMapOverrides:
      - name: collector-config
        data:
          config.yaml: '{{ .Baseline | replace "sslmode: verify-full" "sslmode: disable" }}'
          routes.json: '{{ .Baseline | jq `.routes |= map(select(.to != "siem"))` }}'
```

| Function | Effect |
| --- | --- |
| `replace "old" "new"` | Replaces every `old` |
| `regexReplace "pattern" "new"` | Replaces every match of a [Go regular expression](https://pkg.go.dev/regexp/syntax). `${1}` is the first group |
| ``jq `program` `` | Runs a [jq](https://jqlang.org/manual/) program on a JSON or YAML value and keeps the format (a string result is returned raw, like `jq -r`). The program must return one result. YAML comments and the order of keys are lost |

Expressions are [Go templates](https://pkg.go.dev/text/template), so functions such as `printf` work too. Inside an expression, write placeholders as fields: `.WorkloadName`, not `{{.WorkloadName}}` (for hyphenated resource names, use `(index .Resource "orders-db").host`). In a jq program they are in `$klados`, for example `$klados.Resource["orders-db"].host`. Klados leaves `{{ ... }}` without `.Baseline` as it is, apart from its own placeholders.

- `.Baseline` is the live value of the baseline. Changes that a pull request makes to the same variable or key aren't in it.
- The preview fails if the baseline doesn't have the variable or key. An expression that finds nothing to change isn't an error.
- Of the containers of a workload, only those that have the variable in the baseline get it.
- A variable that comes from a Secret can't be edited with `envOverrides`, because the result would be readable in the pod spec. Use `secretOverrides`.
- In `envOverrides`, only `.PreviewName`, `.BaseNamespace`, `.WorkloadName`, `.TargetService`, and `.PreviewSecretName` are available. For the outputs of resources, use `$(VARIABLE)`.
- `routing.rewriteServiceUrls` doesn't change an edited variable, as with every variable that you set yourself.
- A `PreviewEnvironment` can't use `.Baseline`, because the operator runs the expressions.
- In a Helm chart, keep the expressions in `values.yaml` or in a file that you read with `.Files.Get`. In a template, Helm would run them itself.

---

## `ResourceClass` CRD (`klados.io/v1alpha1`, cluster-scoped)

Teaches Klados how to make one kind of resource. See [Write a class](resources.md#write-a-class) for a complete example and all fields and placeholders. Klados ships [13 classes](resources.md#classes-that-klados-ships).

---

## `KladosPolicy` and `KladosClusterPolicy` CRDs (`kpol` and `kcpol`)

Declarative governance CRDs enforced with most-restrictive-wins semantics alongside the built-in Kubernetes CEL `ValidatingAdmissionPolicy` (`config/policy/validating-admission-policy.yaml`):

```yaml
apiVersion: klados.io/v1alpha1
kind: KladosPolicy
metadata:
  name: preview-guardrails
  namespace: app
spec:
  requireServiceProfile: true                                # Allow only services with a platform-owned ServiceProfile
  blockCustomHooks: true                                     # Allow profile hooks only; reject caller-supplied hooks
  blockCustomVolumeOverrides: true                           # Allow profile volume overrides only
  blockCustomResources: true                                 # Allow profile resources only
  blockCallerSecretRefs: true                                # Allow profile secret refs & secretOverrides only
  blockManifestOverrides: false                              # Set true to disable caller services[].manifest & httpRouteOverrides
  blockNewWorkloads: false                                   # Set true to allow patching baseline services only (no createIfMissing)
  allowDevMode: true                                         # Set false on production-like clusters to block klados dev
  blockDevSyncMode: false                                    # Set true to permit tunnel mode only (block dev.mode=sync)
  blockDevFileExport: false                                  # Set true to block mounted file export to developer laptops
  redactDevEnvKeys: ["*_MASTER_KEY"]                         # Env var glob patterns stripped before export to laptops
  newWorkloadProfile: new-service-defaults                   # ServiceProfile for workloads that have no baseline yet
  imageEnvVars: ["SANDBOX_IMAGE"]                            # Variables that hold an image: check them against the allowlist
  allowedImageRegistries:
    - registry.example.com/org/
  allowedServices: []                                        # Optional allowlist of service names (or "ns/service")
  deniedServices:
    - iam
  allowCrossNamespace: false                                 # Permit spec.baseNamespace != metadata.namespace when true
  allowedResources:                                          # Classes, kinds to copy, or single objects to copy
    - postgres
    - redis
    - StatefulSet/ledger
  maxPreviewsPerNamespace: 10
  maxTtl: 72h
```

- **`newWorkloadProfile`** applies the first workload entry and the hooks of that `ServiceProfile` to a workload that a pull request adds. It lets `requireServiceProfile` and new services work together. Once the service has a baseline, it needs a profile of its own.
- **`imageEnvVars`** checks the values that callers set: variables in the preview and in manifest changes, and ConfigMap and Secret overrides with that key. It doesn't check a value inside a larger file, such as a `.env` file in a ConfigMap, or one that comes from the baseline through `envFrom`.

---

## `klados` CLI reference

**Global flags** (all subcommands): `-n`/`--namespace` (default `staging`), `--kubeconfig` (defaults to `$KUBECONFIG`), and `--json` (machine-readable output).

### `klados up <name>`

Creates or updates a `PreviewEnvironment` (waiting for any terminating preview of the same name to finish deleting first). When `--wait` is set, the command waits until `status.observedGeneration >= generation` before reporting `Ready` or `Failed`.

**`--swap` syntax:**

`<service>[=<image>][,route=<httpRouteRef>][,mesh[=true|false]][,container=<containerName>][,subdomain=<prefix>][,kind=Deployment|StatefulSet][,svc=<serviceName>][,profile=<serviceProfile>]`

**Common flags:**

- `--base-namespace`: Namespace of baseline workloads (defaults to `--namespace`).
- `-s`/`--service`, `-i`/`--image`, `--container`, `--http-route`: Single-service shorthand (when `--swap` isn't used).
- `--routing-mode`: Routing mode (`header`, `subdomain`, or `both`; default `both`).
- `--baggage-key`: W3C `baggage` member key matched and injected on preview routes (default `klados-preview`).
- `--header-value`: Explicit W3C `baggage` routing token value.
- `--random-header`: Generate a random, unguessable W3C `baggage` token stored on the custom resource (default `true`; pass `--random-header=false` to use the preview name).
- `--base-domain`: Base domain for subdomain `HTTPRoute`s (which also inject `baggage` via `RequestHeaderModifier`).
- `--unified-subdomain` and `--subdomain-prefix`: Share one preview origin across services in `subdomain` or `both` mode.
- `--rewrite-service-urls`: Rewrite plain environment variables pointing at swapped baseline services (mesh-free alternative).
- `--resource`: Repeatable resource: `<name>=<class>[,<param>=<value>][,env.<VAR>=<output>][,service=<svc>]`, or `<name>=StatefulSet/<name>[,data=snapshot]` for a copy. Without `=<class>`, it refers to a resource of a `ServiceProfile`, for example `--resource db,service=worker`.
- `--no-resource`: Repeatable name of a `ServiceProfile` resource that this preview doesn't need.
- `--ttl`: Preview expiration duration (default `24h`).
- `--env KEY=VALUE` and `--unset-env KEY`: Set or remove environment variables.
- `--manifests`, `--base-manifests`, `--helm-chart`, `--helm-base-ref`, `--helm-base-chart`, `--helm-release`, `-f`/`--helm-values`, `--helm-base-values`, `--helm-set`, `--helm-base-set`, `--on-unsupported-diff`: Diff PR Helm charts or Kubernetes YAML against baseline and apply `PodSpec` patches, ConfigMap diffs, Service ports, HTTPRoute rules, and brand-new PR workloads (see [Helm chart & manifest diff support](helm-and-manifests.md)).
- `--exclude-workload`, `--ignore-configmap`, `--max-diff-workloads`, `--jobs-as-hooks`: Control what a manifest diff adds to the preview (see [Control what a diff adds](helm-and-manifests.md#3-control-what-a-diff-adds)).
- `--on-refused-service`: `fail` (default), or `skip` services that policy refuses.
- `--pin-baseline`: Keep services on the baseline they were first copied from.
- `--dry-run`: Print the changes and check the preview without creating it.
- `--wait`, `--timeout`: Wait for the current generation to reach `Ready` (default `--timeout` is `5m`; `3m` for `klados down`).

**Dry run:**

`klados up <name> --dry-run` takes the same flags as a real run. It prints the manifest diff, lets the API server check the schema and admission policies, and checks profiles, policies, the quota, and that every baseline exists. It exits with an error when the preview would fail. It can't see limits that are set with operator flags, such as `--allowed-image-registries`.

The checks need to read `serviceprofiles`, `kladospolicies`, `kladosclusterpolicies`, `resourceclasses`, `deployments`, and `statefulsets`. The `klados-agent` role can't, so with it the dry run says that it skipped them.

### Other commands

```bash
klados dev alice --services web,api,worker   # Local hot-reload against preview (tunnel + sync modes; see docs/local-dev.md)
klados diff --helm-chart ./charts/app --helm-base-ref origin/main -f values-staging.yaml
klados status pr-42 -n app --json
klados renew pr-42 -n app --ttl 24h          # Extend TTL from now (and optionally update spec.ttl)
klados list -n app
klados logs pr-42 -n app -s core --tail 100  # Newest running pod; also --all, --previous, and -c <container>
klados down pr-42 -n app --wait
klados version
```

---

## CI/CD & monorepo integration

See the dedicated integration guides:

- [GitHub Actions](ci-github.md) — Pull request workflows, GHCR builds, sticky PR comments, and GitHub Environments.
- [GitLab CI](ci-gitlab.md) — Merge request pipelines, Dynamic Environments, and `on_stop` teardown.
- [Monorepo](monorepo.md) & [Nx](monorepo-nx.md) — Multi-service path filtering, Nx `--affected` detection, and the drop-in GitLab CI template ([deploy/gitlab/.gitlab-ci.preview.yml](../deploy/gitlab/.gitlab-ci.preview.yml)).
