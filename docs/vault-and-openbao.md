# Vault, OpenBao, and the External Secrets Operator

Each preview can have secrets of its own, without giving Klados admin rights on your Vault. Pick what fits:

| Your services read secrets | Use |
| --- | --- |
| From Vault or OpenBao with an SDK | [A Vault or OpenBao per preview](#a-vault-or-openbao-per-preview), or [a namespace per preview](#a-namespace-per-preview-on-a-shared-server) |
| From Kubernetes Secrets that the External Secrets Operator (ESO) fills | [A copy of the SecretStore](#external-secrets-operator), usually together with one of the above |
| From Kubernetes Secrets, and only a few keys must differ | [`secretOverrides`](#change-a-few-keys-secretoverrides) |

Vaults and copies of stores are [resources](resources.md) like databases.

---

## A Vault or OpenBao per preview

```yaml
resources:
  - name: vault
    class: openbao # or vault
```

Klados runs one pod in dev mode: unsealed, with a random root token, and with an empty KV version 2 store at `secret/`. Services get `VAULT_ADDR` and `VAULT_TOKEN`, and with `openbao` also `BAO_ADDR` and `BAO_TOKEN`. Params are `image` (default `hashicorp/vault:1.18` or `openbao/openbao:2.2.0`) and `memory` (default `256Mi`). Outputs are `url`, `token`, `host`, and `secretName`.

Other pods can't connect, except those of the preview and of the namespace `external-secrets`. If ESO runs in another namespace, copy the class and change `allowedNamespaces`.

### Fill it

Copy the class under a new name, and add a Job that loads what your services expect. It runs once, before any service or hook starts:

```yaml
# In a copy of config/classes/vault.yaml
spec:
  create:
    image: hashicorp/vault:1.18
    env:
      - {name: VAULT_ADDR, value: "http://{{.Host}}:8200"}
      - name: VAULT_TOKEN
        valueFrom: {secretKeyRef: {name: "{{.SecretName}}", key: token}}
    command: ["sh", "-eu", "-c"]
    args:
      - |
        vault secrets enable transit || true
        vault write -f transit/keys/payments-pii
        vault kv put secret/billing stripe_key=sk_test_123
```

If the data in the memory of the pod is lost, for example when its node restarts, the Job doesn't run again. For that case, use a setup file.

### Let OpenBao set itself up

OpenBao can [initialize itself](https://openbao.org/docs/configuration/self-init/) from its configuration file on every start, with no Job. [examples/classes/openbao-payments.yaml](../examples/classes/openbao-payments.yaml) is a complete class that does this. It has a KV store, a Transit key, and a Database engine that hands out users for the preview's own Postgres:

```hcl
initialize "setup" {
  request "kv" {
    operation = "update"
    path      = "sys/mounts/secret"
    data      = { type = "kv", options = { version = "2" } }
  }
  request "transit" {
    operation = "update"
    path      = "sys/mounts/transit"
    data      = { type = "transit" }
  }
  request "transit-key" {
    operation = "update"
    path      = "transit/keys/payments-pii"
    data      = { type = "aes256-gcm96" }
  }
  request "database" {
    operation = "update"
    path      = "sys/mounts/database"
    data      = { type = "database" }
  }
  request "database-config" {
    operation = "update"
    path      = "database/config/postgres"
    data = {
      plugin_name       = "postgresql-database-plugin"
      allowed_roles     = ["app-rw"]
      connection_url    = "postgresql://{{username}}:{{password}}@{{.Param.dbHost}}:5432/{{.Param.dbName}}?sslmode=disable"
      username          = "{{.Param.dbUser}}"
      password          = "{{.Param.dbPassword}}"
    }
  }
  request "token" {
    operation = "update"
    path      = "auth/token/create"
    data      = { id = "{{.Secret.token}}", policies = ["root"], no_parent = true }
  }
}
```

The database comes from another resource of the preview. Klados creates it first:

```yaml
resources:
  - name: db
    class: postgres
  - name: vault
    class: openbao-payments
    params:
      dbHost: "{{.Resource.db.host}}"
      dbPassword: "{{.Resource.db.password}}"
```

The configuration file is in a `Secret` and not in a `ConfigMap`, because it holds a password and a token. Klados refuses a class that puts a secret value anywhere else.

---

## A namespace per preview on a shared server

OpenBao 2.3 and later and Vault Enterprise have namespaces. A class with only two Jobs creates one for each preview and deletes it again. The Jobs run with a ServiceAccount of yours, which needs rights on the server. Klados needs none.

```yaml
apiVersion: klados.io/v1alpha1
kind: ResourceClass
metadata:
  name: vault-namespace
spec:
  create:
    image: ghcr.io/myorg/bao-namespace-helper:v1
    serviceAccountName: vault-namespace-admin
    # Writes VAULT_NAMESPACE=... and VAULT_TOKEN=... to $KLADOS_OUTPUT_FILE
  delete:
    image: ghcr.io/myorg/bao-namespace-helper:v1
    serviceAccountName: vault-namespace-admin
    args: ["delete"]
  outputs:
    url: https://vault.example.com
    namespace: "{{.JobOutput.VAULT_NAMESPACE}}"
    token: "{{.JobOutput.VAULT_TOKEN}}"
  env:
    VAULT_ADDR: url
    VAULT_NAMESPACE: namespace
    VAULT_TOKEN: token
```

---

## External Secrets Operator

Copy the store that your ExternalSecrets use, and point the copy at the Vault of the preview:

```yaml
apiVersion: klados.io/v1alpha1
kind: ServiceProfile
metadata:
  name: payments
  namespace: staging
spec:
  workloads:
    - targetService: payments
  resources:
    - name: vault
      class: openbao-payments
      params:
        dbHost: "{{.Resource.db.host}}"
        dbPassword: "{{.Resource.db.password}}"
    - name: db
      class: postgres
    - name: secrets
      from: {kind: ClusterSecretStore, name: vault-backend}
      params:
        server: "{{.Resource.vault.url}}"
        path: secret
        version: v2
        tokenSecretName: "{{.Resource.vault.secretName}}"
        tokenSecretKey: token
```

Klados does this:

1. It creates a `SecretStore` for the preview from the settings of the original, with your `params` on top (exporting the new store's name as the `name` output). It is always a namespaced store, even when the original is a `ClusterSecretStore`, so Klados needs only read-only (`get`/`list`/`watch`) rights on cluster-wide stores, never write rights.
2. It finds the ExternalSecrets that use the original store and fill a Secret that the preview's pods read, and copies them. The copies read the same keys (`remoteRef`) from the new store. To choose them yourself, set `externalSecrets: "a,b"`. They must use the original store, and only a `ServiceProfile` can choose one that no service of the preview uses.
3. It waits until the new store and each copy are `Ready`, and gives the pods of the preview the new Secrets instead of the old ones.

Without params, the copy uses the same backend as the original, and only the Secrets are separate. The params `server`, `path`, `version`, `namespace`, `tokenSecretName`, and `tokenSecretKey` work with Vault and OpenBao providers. Only a `ServiceProfile` can set `tokenSecretName` to an existing Secret. A preview can use the `secretName` output of its own resources, and must set it to change `server`, `path`, or `namespace`. Only a `ServiceProfile` can copy a `ClusterSecretStore` that has `conditions`.

Fill the Vault in its class, not in a `preProvision` hook: ESO reads it before the hooks run.

For the [namespace class](#a-namespace-per-preview-on-a-shared-server) above, use `namespace: "{{.Resource.vault.namespace}}"` and `tokenSecretKey: output.VAULT_TOKEN`.

---

## Change a few keys: `secretOverrides`

```yaml
spec:
  secretOverrides:
    - name: app-secrets
      data:
        DATABASE_URL: "{{.Resource.db.url}}"
        REDIS_URL: "{{.Resource.cache.url}}"
```

Klados copies the Secret `app-secrets`, changes these keys, and gives the preview's containers and init containers the copy wherever they use the original: in volumes, `envFrom`, and `secretKeyRef`. If ESO also fills `app-secrets` through a copied store, the override applies on top of that Secret. In a `ServiceProfile`, you can also edit a baseline key in place with [`{{ .Baseline | replace ... }}` / `regexReplace` / `jq`](crd-and-cli.md#edit-a-baseline-value).

---

## Policy

- `blockCustomResources: true` lets only a `ServiceProfile` add Vaults and copied stores.
- `blockCallerSecretRefs: true` blocks `secretOverrides` and references to existing Secrets in previews.
- Previews can't refer to the Secrets that Klados generates (`klados-resource-*`), except through the outputs of their own resources.
