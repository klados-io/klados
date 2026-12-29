# PostgreSQL isolation

Each preview can have a PostgreSQL database of its own, which all its services share. PostgreSQL is a [resource](resources.md) like any other, and there are five ways to get one:

| Way | Data | Works with | Time to create |
| --- | --- | --- | --- |
| [`postgres`](#an-empty-database-postgres) | Empty, for your migrations to fill | Any application | A few seconds |
| [`postgres-copy`](#a-copy-with-pg_dump-postgres-copy) | The schema of a baseline database, or its rows too | Any PostgreSQL, including RDS | Depends on the size |
| [`postgres-branch`](#a-branch-of-a-template-database-postgres-branch) | All data of a template database | PostgreSQL 15 or later that you run | About a second on PostgreSQL 18 with copy-on-write storage |
| [Copy of a `Cluster`](#copy-a-cloudnativepg-cluster) | All data, from a volume snapshot | CloudNativePG and a CSI driver with snapshots | 15 to 30 seconds with a snapshot that exists |
| [`postgres-shared`](#the-baseline-database-postgres-shared) | The live baseline database | Previews that only read | None |

Every way gives the outputs `url`, `host`, `port`, `user`, `password`, and `database`, and sets `DATABASE_URL`. To use other variables, split connection settings, or several databases, see [Choose the variables](resources.md#choose-the-variables).

---

## An empty database: `postgres`

```yaml
resources:
  - name: db
    class: postgres
    params:
      storage: 5Gi           # default 1Gi
      sslmode: require       # default disable
```

Klados runs one pod with a volume, a random password, and a `NetworkPolicy` that lets only the preview connect.

| Param | Default | Meaning |
| --- | --- | --- |
| `image` | `postgres:18-alpine` | Any image with the variables of the official one, for example `pgvector/pgvector:pg18` with `uid: "999"` |
| `uid` | `70` | The user ID of `postgres` in the image: `70` for Alpine, `999` for Debian, `26` for CloudNativePG images |
| `database` | `app` | Name of the database |
| `storage`, `memory` | `1Gi`, `512Mi` | Size of the volume, and the memory limit |
| `sslmode` | `disable` | Added to the URL. The server accepts TLS with a self-signed certificate, so `require` works and `verify-full` doesn't. For node-postgres, use `no-verify`. |

For a new major version of PostgreSQL, create a new preview: a server can't open the volume of an older version.

---

## A copy with `pg_dump`: `postgres-copy`

The same pod, filled from a database of the baseline. It works with any PostgreSQL that the cluster can reach. The params that name the source or say what to copy are locked, so they belong in a `ServiceProfile`:

```yaml
apiVersion: klados.io/v1alpha1
kind: ServiceProfile
metadata:
  name: api
  namespace: staging
spec:
  resources:
    - name: db
      class: postgres-copy
      params:
        sourceHost: main-pg-ro
        sourceDatabase: app
        sourceSecret: main-pg-app      # keys username and password; a user that can only read is enough
        copy: schema                   # schema (default) or data
```

- **`copy: schema`** copies the tables without their rows. It keeps the rows of the tables where migration tools remember what they did (Prisma, Drizzle, Knex, TypeORM, Flyway, Alembic, Goose, Django, Rails, Sequelize, and others), so your migrations continue from there. Name others in `migrationTables`, separated by commas.
- **`copy: data`** copies the rows too. Limit it to specific tables (schema and rows) with `tables: tenants,plans`.

It also has the params of `postgres`. Klados loads the data under a temporary name and renames the database at the end, so your services never see half of it.

---

## A branch of a template database: `postgres-branch`

Use this for full data in about a second. Each preview gets a copy of a template database on a server that you already run, with a user of its own.

It's fast when PostgreSQL can share blocks between the copies. That needs:

- PostgreSQL 18 or later on a copy-on-write file system (XFS with `reflink=1`, Btrfs, or OpenEBS ZFS).
- `file_copy_method: "clone"`. For CloudNativePG:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: main-pg
  namespace: app
spec:
  instances: 2
  enableSuperuserAccess: true # creates the Secret main-pg-superuser
  imageName: ghcr.io/cloudnative-pg/postgresql:18
  postgresql:
    parameters:
      file_copy_method: "clone"
```

Without these, the class works from PostgreSQL 15 on, but it copies every block. The log of the create Job then has a warning.

Every param except `image` (default `postgres:18-alpine`) is locked—and when `templateMaxAge` is set, preview callers can't override `image` either—so configure them in a `ServiceProfile`:

```yaml
resources: # in a ServiceProfile
  - name: db
    class: postgres-branch
    params:
      host: main-pg-rw
      adminSecret: main-pg-superuser   # keys username and password; may create databases and users
      template: app_template           # default: app
```

Nothing may be connected to the template while Klados copies it, so don't use the live database. You can make the template yourself, for example at the end of your deployment, or let Klados make it.

### Let Klados make the template

Set `templateMaxAge` and say what to copy:

```yaml
resources: # in a ServiceProfile
  - name: db
    class: postgres-branch
    params:
      host: main-pg-rw
      adminSecret: main-pg-superuser
      template: app_template
      templateMaxAge: 24h
      sourceHost: main-pg-ro
      sourceDatabase: app
      sourceSecret: main-pg-app        # keys username and password; a user that can only read is enough
      emptyTables: public.schedules,public.outbox
```

Klados makes the template when the first preview needs it, and again for the next new preview once it is older than that. Previews that exist keep their data. A new template replaces the old one in one step, so previews can start at any time.

| Param | Default | Meaning |
| --- | --- | --- |
| `templateMaxAge` | empty | How old the template may get, as a duration such as `24h`. Empty means that you make the template yourself |
| `sourceHost`, `sourceDatabase`, `sourceSecret` | empty, `app`, `none` | The database to copy. Without `sourceHost`, the template has no tables, only the `extensions` |
| `dataTables` | empty | Copy the rows of these tables only, for example `public.plans,catalog.*`. Include the table where your migration tool remembers what it did. Empty copies all rows |
| `emptyTables` | empty | Tables to copy without their rows |
| `extensions` | empty | Extensions to add, for those that the preview's user may not create |
| `roles` | empty | Roles to create on the server, for migrations that grant rights to them |

- **All tables are copied, with or without rows.** `dataTables` and `emptyTables` choose the rows. Separate names with commas. They can be patterns of `pg_dump`.
- **A failure stops new previews.** This happens, for example, when a table in `dataTables` or `emptyTables` was renamed. The old template stays, and Klados tries again after five minutes. The preview's status names the Job with the logs.
- **Klados replaces only templates that it made.** If a database with the name of the template exists already, the Job fails and changes nothing.
- **One template, one content.** Profiles that use the same `host` and `template` must set the same params. Give another content another name.
- **The admin user** in `adminSecret` must be allowed to create the extensions and roles. Many extensions need a superuser.
- **`image`** needs a `pg_dump` that is not older than the source.
- **Not for hypertables.** TimescaleDB needs its own steps to restore them, so make a template with hypertable data yourself. A template with only the `timescaledb` extension works.

To make the template again now, delete the Job. The next new preview then waits for a new one:

```bash
kubectl delete job -n app -l klados.io/prepare=postgres-branch
```

Klados never deletes a template. Drop the database yourself when you no longer need it.

### What to leave out of the template

A branch has every row of its template, and the preview acts on them as if they were its own:

- **Rows that make the application do something**, such as schedules, queued jobs, outbox events, and webhooks. A preview with a copied schedule runs it too, a second time. Leave these rows out of the template with `dataTables` or `emptyTables`, or with `pg_dump --exclude-table-data` when you make it yourself.
- **Rows that point to data outside the database**, such as object storage keys and secrets in a vault. The preview has the same IDs, so it changes or deletes the original. Give the preview its own store ([MinIO](minio.md), [Vault or OpenBao](vault-and-openbao.md)), or credentials that can only read and add. For files on a volume, use [`data: copy`](statefulsets.md#start-with-the-files-of-the-baseline).

When a preview starts, a Job does three things:

1. It checks that the template exists and that nothing is connected to it. With `terminateConnections: "true"` (default `"false"`) it disconnects the others first. If the template uses TimescaleDB, set `timescaledb.max_background_workers=0` on the server so its background workers don't stay connected to the template.
2. It creates a user with a random password and without special rights, so the preview never sees the admin password.
3. It copies the database and makes the user the owner of everything in it except what belongs to an extension, so migrations such as `ALTER TABLE` work.

Another Job drops the database and the user when the preview is deleted.

---

## Copy a CloudNativePG cluster

Use this when a preview needs a whole PostgreSQL server like the one in the baseline, with its extensions and settings.

```yaml
resources:
  - name: db
    from: {kind: Cluster, name: main-pg}
    data: snapshot
    params:
      latestSnapshot: "true"
```

Klados makes a `Cluster` with one instance. It keeps the image, the PostgreSQL settings, the storage (including a volume for the WAL), resources, and scheduling of the original, but not its backups. With `data: empty` (the default), it starts with an empty database.

With `data: snapshot`, you need a CSI driver that supports `VolumeSnapshot`, such as AWS EBS, Google Persistent Disk, Azure Disk, Longhorn, Ceph, or OpenEBS ZFS. The params say which snapshot:

| Params | Snapshot |
| --- | --- |
| None | Klados takes one of the current primary, and deletes it with the preview |
| `latestSnapshot: "true"` | The newest ready one with the label `cnpg.io/cluster: <name>`. A CloudNativePG `ScheduledBackup` with `method: volumeSnapshot` makes these. Backups to object storage don't. |
| `snapshot`, `walSnapshot` | The ones you name |

`database` (default `app`) sets the database name in the URL, and `snapshotClass` the class of a new snapshot. With `data: empty`, CloudNativePG generates fresh credentials for the copy (`<copy>-app`); with `data: snapshot`, Klados prefers the copy's or original's `-app` Secret (only a `ServiceProfile`-defined resource may fall back to the original's `-superuser` Secret).

---

## The baseline database: `postgres-shared`

Connects the preview to the database of the baseline, without a copy. The preview can see and change live data, so use it for services that only read. The params `host`, `name`, and `secret` are locked:

```yaml
resources: # in a ServiceProfile
  - name: db
    class: postgres-shared
    params: {host: main-pg-ro, name: app, secret: main-pg-readonly}
```

Klados doesn't run migration Jobs from a Helm chart in a preview with such a database.
