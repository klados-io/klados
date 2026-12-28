# Resources: databases, caches, queues, and everything else

A preview often needs more than its services: a database, a cache, a queue, a Vault. Klados calls each of these a **resource**. All of them work the same way, whatever the tool.

A resource comes from one of two places:

- **A `ResourceClass`** makes something new. Klados ships classes for the usual tools, and you can add your own without changing Klados.
- **A copy** of something that already runs in your baseline namespace, such as a `StatefulSet`.

```yaml
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: pr-42
  namespace: staging
spec:
  baseNamespace: staging
  services:
    - targetService: api
      image: ghcr.io/org/api:pr-42
  resources:
    - name: db
      class: postgres
    - name: cache
      class: redis
      params:
        maxmemory: 64mb
    - name: ledger
      from: {kind: StatefulSet, name: ledger}
      env: {LEDGER_ADDRESS: address}
```

The same with the CLI:

```bash
klados up pr-42 -n staging --swap api=ghcr.io/org/api:pr-42 \
  --resource db=postgres \
  --resource cache=redis,maxmemory=64mb \
  --resource ledger=StatefulSet/ledger,env.LEDGER_ADDRESS=address
```

Klados creates the resources, waits until they are ready, passes their addresses and passwords to the services as environment variables, and deletes them with the preview.

---

## Classes that Klados ships

| Class | What a preview gets | Variables | Stops while the preview sleeps |
| --- | --- | --- | --- |
| `postgres` | An empty PostgreSQL | `DATABASE_URL` | Yes |
| `postgres-copy` | A PostgreSQL filled with `pg_dump` from another one | `DATABASE_URL` | Yes |
| `postgres-branch` | A copy of a template database on a server that you run | `DATABASE_URL` | Doesn't apply |
| `postgres-shared` | The database that the baseline uses | `DATABASE_URL` | Doesn't apply |
| `redis` | A Redis with a password | `REDIS_URL` | No, its data is in memory |
| `redis-shared-db` | A numbered database on a Redis that you run | `REDIS_URL` | Doesn't apply |
| `mysql` | An empty MySQL | `DATABASE_URL` | Yes |
| `mongodb` | An empty MongoDB | `MONGODB_URL` | Yes |
| `kafka` | A Redpanda, which speaks the Kafka protocol | `KAFKA_BROKERS` | Yes |
| `opensearch` | An OpenSearch with one node | `OPENSEARCH_URL` | Yes |
| `minio` | S3 storage with your buckets | `S3_ENDPOINT`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | Yes |
| `vault` | A HashiCorp Vault in dev mode | `VAULT_ADDR`, `VAULT_TOKEN` | No, its data is in memory |
| `openbao` | An OpenBao in dev mode | `BAO_ADDR`, `BAO_TOKEN`, and the `VAULT_*` ones | No, its data is in memory |

`kubectl get resourceclasses` lists the classes in your cluster, and `kubectl get resourceclass redis -o yaml` shows the params of one. The files are in [config/classes](../config/classes). More details: [PostgreSQL](postgres.md), [Redis](redis.md), [MinIO](minio.md), [Vault and OpenBao](vault-and-openbao.md).

To change a class, copy it under another name. An upgrade of Klados overwrites the ones it ships.

---

## Choose the variables

A class sets default variables. Use `env` to choose others. It maps each variable to an output of the resource, and it replaces the defaults:

```yaml
resources:
  - name: db
    class: postgres
    services: [api, worker]        # default: every service of the preview
    env:
      DATABASE_URL: url
      MIGRATION_DATABASE_URL: url
      DB_HOST: host
      DB_PORT: port
      DB_USER: user
      DB_PASSWORD: password
      DB_NAME: database
```

Every resource has the outputs `host` and `secretName`. The databases also have `url`, `port`, `user`, `password`, and `database`. Init containers get the variables too, so migrations run against the database of the preview.

Two resources can't set the same variable for one service. If a preview has two databases, give each one its own `env`, or use `services` to say who gets which. Each one is a resource of its own:

```yaml
resources:
  - name: db
    class: postgres
    services: [api]
  - name: analytics
    class: postgres
    services: [insights]
```

Other parts of the preview can use an output with `{{.Resource.<name>.<output>}}`: the `params` of other resources, `configMapOverrides`, and `secretOverrides`.

```yaml
secretOverrides:
  - name: app-secrets
    data:
      DATABASE_URL: "{{.Resource.db.url}}"
```

Put passwords and URLs with passwords in `secretOverrides`, not in `configMapOverrides`, because anyone who can read ConfigMaps could read them there.

---

## Let the platform team decide

Resources in a `ServiceProfile` apply to every preview of that service. Only the workloads of the profile get the variables, unless `services` says otherwise:

```yaml
apiVersion: klados.io/v1alpha1
kind: ServiceProfile
metadata:
  name: api
  namespace: staging
spec:
  workloads:
    - targetService: api
  resources:
    - name: db
      class: postgres-branch
      params:
        host: staging-pg-rw
        adminSecret: staging-pg-superuser
        template: app_template
```

- **Locked params.** Some params, such as `adminSecret`, name a Secret or a server of the baseline. A class marks them as `locked`, and only a `ServiceProfile` can set them.
- **Locked profiles.** With `lockOverrides: true` (the default), a preview can add its services to a resource of the profile (`--resource db,service=worker`). It can't change or turn off the resource: Klados refuses the preview.
- **Shared resources.** When two profiles define a resource with the same name, class, and params, the preview gets one, and the services of both profiles use it. When the class or params differ, Klados refuses the preview.
- **Unlocked profiles.** With `lockOverrides: false`, a preview can also change the params, replace the `env`, or turn off the resource with `enabled: false` or `--no-resource db`. Hooks of the profile keep the variables of the profile.

`KladosPolicy` limits what previews can add:

```yaml
spec:
  blockCustomResources: true       # only resources from a ServiceProfile
  allowedResources:                # a class, a kind to copy, or one object to copy
    - postgres
    - redis
    - StatefulSet/ledger
```

`allowedImageRegistries` also applies to an image that a preview or a profile sets in `params`. Klados trusts the images written in a class, because only a cluster administrator can create classes.

---

## Copy what already runs

Use `from` for things that you don't want to describe a second time.

| `from.kind` | What a preview gets | Guide |
| --- | --- | --- |
| `StatefulSet`, `Deployment` | The workload with its Services, volumes, and configuration under new names | [StatefulSets](statefulsets.md#copy-a-statefulset-as-a-resource) |
| `Cluster` | A CloudNativePG cluster with one instance | [PostgreSQL](postgres.md#copy-a-cloudnativepg-cluster) |
| `SecretStore`, `ClusterSecretStore` | A store of the External Secrets Operator, and the ExternalSecrets that the services use | [Vault and OpenBao](vault-and-openbao.md#external-secrets-operator) |

`data: empty` (the default) starts with empty volumes. `data: snapshot` starts with a CSI snapshot of the volumes.

---

## Write a class

A class holds the Kubernetes objects of a tool, and says what a preview can set and what it gets back. This one is all that RabbitMQ needs ([examples/classes/rabbitmq.yaml](../examples/classes/rabbitmq.yaml)):

```yaml
apiVersion: klados.io/v1alpha1
kind: ResourceClass
metadata:
  name: rabbitmq
spec:
  params:
    image: {default: "rabbitmq:4.1-alpine"}
  secrets:
    - name: password # Klados generates it and keeps it in the Secret {{.SecretName}}
  objects:
    - apiVersion: v1
      kind: Service
      metadata:
        name: "{{.Name}}"
      spec:
        selector:
          app: "{{.Name}}"
        ports:
          - {name: amqp, port: 5672}
    - apiVersion: apps/v1
      kind: Deployment
      metadata:
        name: "{{.Name}}"
      spec:
        selector:
          matchLabels:
            app: "{{.Name}}"
        template:
          metadata:
            labels:
              app: "{{.Name}}"
          spec:
            securityContext: {runAsNonRoot: true, runAsUser: 100, runAsGroup: 101}
            containers:
              - name: rabbitmq
                image: "{{.Param.image}}"
                env:
                  - {name: RABBITMQ_DEFAULT_USER, value: klados}
                  - name: RABBITMQ_DEFAULT_PASS
                    valueFrom: {secretKeyRef: {name: "{{.SecretName}}", key: password}}
                readinessProbe:
                  tcpSocket: {port: 5672}
  outputs:
    url: "amqp://klados:{{.Secret.password}}@{{.Host}}:5672"
  env:
    AMQP_URL: url
```

Apply it with `kubectl apply`, and any preview can use `--resource queue=rabbitmq`.

### Fields

| Field | Meaning |
| --- | --- |
| `params` | What a resource can set, each with a `default`, a `description`, and `locked`. A param without a default is required. |
| `secrets` | Secret values. Klados generates a random one, reads it from a Secret in the baseline namespace (`from: {name, key}`), or makes a self-signed certificate (`certificate: true`, in the keys `<name>.crt` and `<name>.key`). |
| `objects` | The Kubernetes objects to create in the baseline namespace. They must be namespaced, and they can't be Jobs. |
| `prepare` | A Job that makes something previews share, such as a template database, before `create` runs. `key` names the result, and `maxAge` says how old it may get. See [Share a result](#share-a-result-between-previews). |
| `create` | A Job that runs once after the objects are ready, for example to load data. It can return values as `KEY=value` lines in `$KLADOS_OUTPUT_FILE`. |
| `delete` | A Job that runs before the objects are deleted, for example to drop a database on a shared server. With `continueOnFailure: true`, a failure doesn't block the deletion. |
| `outputs` | The values that services and other resources can use. |
| `env` | The default variables: a map from variable to output. |
| `database` | `Own` or `Shared` for databases. Klados runs migration Jobs from a Helm chart only when all databases of the preview are its own. |
| `sleep` | Stops the workloads while the preview sleeps. Leave it off when a restart would lose data. |
| `networkPolicy` | Lets only pods of the same preview connect. Default `true`. |
| `allowedNamespaces` | Other namespaces that can connect, for example the one of an operator. |

`create` and `delete` accept the same fields as [hooks](crd-and-cli.md), such as `serviceAccountName` and `tokenAudience`, except `name`. Both can run more than once, for example after a crash, so write them so that a second run does no harm.

### Placeholders

| Placeholder | Value |
| --- | --- |
| `{{.Name}}` | A name for the objects, unique to the resource and the preview, for example `queue-pr-42` |
| `{{.Host}}` | The DNS name of the Service `{{.Name}}`, for example `queue-pr-42.staging.svc` |
| `{{.SecretName}}` | The Secret with the values that Klados generated. What the `create` Job returned is in it too, as `output.<KEY>`. |
| `{{.PreviewName}}`, `{{.BaseNamespace}}` | The preview and its baseline namespace |
| `{{.Param.<name>}}` | A param |
| `{{.Secret.<name>}}` | A secret value. Only in `outputs` and in objects of kind `Secret`. In a pod, use a `secretKeyRef` to `{{.SecretName}}`. |
| `{{.JobOutput.<KEY>}}` | A value that the `create` Job returned. Only in `outputs`. |
| `{{int .Param.<name>}}` | A param as a number, for fields such as `runAsUser` |
| `{{urlquery .Secret.<name>}}` | A value escaped for a URL |

A placeholder that Klados doesn't know is an error. Text without the dot, such as `{{username}}`, stays as it is.

### Share a result between previews

Some things take too long to make for every preview, for example a database dump. Let one Job make it for all of them:

```yaml
prepare:
  key: "{{.Param.host}}/{{.Param.template}}"
  maxAge: "{{.Param.templateMaxAge}}"
  job:
    image: "{{.Param.image}}"
    command: ["make-template", "{{.Param.template}}"]
```

Klados runs `job` before the `create` Job of a resource, unless it already ran for the same `key` in the last `maxAge`. It runs again when the Job changes. With an empty `maxAge`, it never runs.

- `job` accepts the same fields as `create`, but it can't return values. With `continueOnFailure: true`, previews go on with what an earlier run made.
- Only `{{.BaseNamespace}}` and `{{.Param.<name>}}` work here. A param that the preview itself set is an error, because one preview must not decide what the others get.
- The finished Job stays until it is `maxAge` old. No preview owns it. Previews may use the old result while a new one is made, so replace it in one step.

### Use another operator

The objects can be of any kind. If your cluster has an operator for the tool, let it do the work. This class makes a topic on a shared Kafka that [Strimzi](https://strimzi.io) runs:

```yaml
apiVersion: klados.io/v1alpha1
kind: ResourceClass
metadata:
  name: kafka-topic
spec:
  networkPolicy: false
  objects:
    - apiVersion: kafka.strimzi.io/v1beta2
      kind: KafkaTopic
      metadata:
        name: "{{.Name}}"
        labels: {strimzi.io/cluster: staging}
        annotations:
          klados.io/ready-condition: Ready # wait for this condition in the status
      spec: {partitions: 1, replicas: 1}
  outputs:
    topic: "{{.Name}}"
  env:
    ORDERS_TOPIC: topic
```

Klados waits for Deployments and StatefulSets by itself. For other kinds, the annotation `klados.io/ready-condition` names the condition to wait for.

The operator of Klados needs permission for the new kind. With the Helm chart:

```yaml
rbac:
  extraRules:
    - apiGroups: ["kafka.strimzi.io"]
      resources: ["kafkatopics"]
      verbs: ["get", "list", "watch", "create", "update", "patch", "delete"]
```

---

## What happens over time

- **Status.** `klados status pr-42` and `status.resources` show each resource, whether it is ready, and what it waits for, such as a pod whose image does not exist. The condition `ResourcesReady` sums them up.
- **Changes.** New params update the objects in place. If a pod can't start, for example because of a wrong image, correct the param and Klados replaces the pod. A resource that gets another class or source is deleted, including its data, and made anew. Changing a class also changes the running previews that use it. Klados leaves existing volumes, and the fields of a StatefulSet that Kubernetes doesn't let anyone change, as they are.
- **Hooks.** Resources are ready before `preProvision` hooks run, and the hooks get their variables. A hook of a `ServiceProfile` gets only the variables of resources in profiles. If two resources set the same variable for different services, hooks don't get that variable, only `<resource>__<output>`, such as `db__url`.
- **Deletion.** Klados runs the `postTeardown` hooks, then the `delete` Job of each resource, and then deletes its objects and volumes. The preview is gone when its volumes are, or after two minutes if Kubernetes can't remove one. Klados keeps what it needs for that in `status.resources`, so a class or profile that is gone doesn't stop the cleanup.
