# Set up previews with Helm

The `klados` chart installs the operator, once per cluster. The `klados-previews` chart installs what a namespace needs so that its services can be previewed, all from one values file:

- a [`ServiceProfile`](crd-and-cli.md#serviceprofile-crd-kladosiov1alpha1-shortname-sp) for each service
- a [`KladosPolicy`](crd-and-cli.md#kladospolicy-and-kladosclusterpolicy-crds-kpol-and-kcpol) with safe defaults
- a PostgreSQL server for the databases of all previews (optional)
- other objects that your profiles need (optional)

---

## Install

1. Install the [`klados` chart](../README.md#installation).

2. Describe your services in `previews.yaml`. The names under `profiles` are the names that you pass to `--swap`:

   ```yaml
   profiles:
     web:
       workloads:
         - targetService: web
           httpRouteRef: web-route
     api:
       workloads:                      # one service can have several Deployments
         - targetService: api
           httpRouteRef: api-route
         - targetService: worker
           envOverrides:
             - {name: SCHEDULES_ENABLED, value: "false"}
       resources:
         - {name: db, class: postgres}
         - {name: cache, class: redis}

   policy:
     allowedImageRegistries: [ghcr.io/myorg/]
   ```

3. Install the chart in the namespace where the services run:

   ```bash
   helm upgrade --install previews oci://ghcr.io/klados-io/charts/klados-previews \
     --namespace staging -f previews.yaml
   ```

4. Start a preview, for example [from CI](ci-github.md):

   ```bash
   klados up pr-42 -n staging --swap api=ghcr.io/myorg/api:pr-42 --wait
   ```

To add a service later, add a profile and run `helm upgrade` again. Previews that exist get the change too.

---

## Values

| Value | Default | Meaning |
| --- | --- | --- |
| `profiles` | `{}` | Name and `spec` of each `ServiceProfile` |
| `policy` | See below | `spec` of the `KladosPolicy`. `null` for no policy |
| `postgres` | Off | [The PostgreSQL server](#one-postgresql-server-for-all-previews) |
| `extraObjects` | `[]` | Complete Kubernetes objects, such as a `ServiceAccount` for hooks or a [`ResourceClass` of your own](resources.md#write-a-class) |

- **Klados expressions work as they are.** The chart doesn't run templates in `profiles`, `policy`, and `extraObjects`, so you can write `{{.PreviewName}}` or [`{{ .Baseline }}`](crd-and-cli.md#edit-a-baseline-value). Helm expressions such as `{{ .Release.Name }}` don't work there.
- **Several clusters:** Put the profiles in one file and the differences in a second one, with `-f previews.yaml -f staging.yaml`. Helm merges maps, but it replaces lists such as `workloads` completely. To leave out a service, set its profile to `null`.
- **Look for warnings:** Kubernetes ignores a misspelled field in a profile or in the policy. Helm then prints `unknown field` and continues.
- **As a dependency:** You can also add `klados-previews` to the `dependencies` of a chart of your own, and set its values under the key `klados-previews`.

### The default policy

Previews can swap only services with a profile. A pull request can't bring its own resources, hooks, volumes, or references to Secrets. A namespace can have 10 previews, for up to 7 days each.

`allowedImageRegistries` is empty by default, and Klados then refuses every preview, unless the `klados` chart sets the list. Add an entry for the images of your hooks, and for images that you set in the `params` of a resource.

To loosen a rule, set it to `false`. For example, `--jobs-as-hooks` needs `blockCustomHooks: false`.

---

## One PostgreSQL server for all previews

By default, a preview with the class `postgres` runs a server of its own. With the class [`postgres-branch`](postgres.md#a-branch-of-a-template-database-postgres-branch), previews share one server, and each gets a copy of a template database. The chart can run that server:

1. Create the Secret of the admin user:

   ```bash
   kubectl create secret generic previews-postgres-superuser -n staging \
     --from-literal=username=postgres --from-literal=password="$(openssl rand -hex 24)"
   ```

2. Turn on the server, and use it in your profiles:

   ```yaml
   postgres:
     enabled: true
     storage: 50Gi
     storageClass: fast-xfs             # optional

   profiles:
     api:
       resources:
         - name: db
           class: postgres-branch
           params:
             host: previews-postgres
             adminSecret: previews-postgres-superuser
             template: app_template
             templateMaxAge: 24h        # Klados makes the template from this source
             sourceHost: main-pg-ro
             sourceDatabase: app
             sourceSecret: main-pg-app
   ```

- **Speed:** A copy takes about a second if the volume uses XFS with `reflink=1`, Btrfs, or ZFS. On another file system, PostgreSQL copies every block.
- **PostgreSQL 17 or older:** Set `postgres.parameters.file_copy_method` to `null`, because the server doesn't know the setting.
- **Other images:** Set `image` and `uid`. For TimescaleDB, also set these parameters, because PostgreSQL can't copy a template that a background worker is connected to:

  ```yaml
  postgres:
    parameters:
      shared_preload_libraries: timescaledb
      timescaledb.max_background_workers: 0
  ```

- **Other defaults:** `postgres.name` defaults to `previews-postgres`, `secret` to `previews-postgres-superuser`, `image` to `postgres:18-alpine`, `uid` to `70` (`999` for Debian), `storage` to `10Gi`, `parameters.max_connections` to `500`, and `resources` to `100m`/`256Mi` requests (`2Gi` memory limit). You can also set `imagePullSecrets`, `nodeSelector`, and `tolerations`.
- **Access:** A `NetworkPolicy` lets only previews and the Jobs of Klados connect.
- **The data is temporary.** If you uninstall the chart or turn off `postgres`, the volume with all databases of the previews is deleted. Delete the previews first.
