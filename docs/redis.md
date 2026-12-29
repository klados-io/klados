# Redis isolation

Each preview can have a Redis of its own, which all its services share. Redis is a [resource](resources.md) like any other. There are two classes:

| Class | What a preview gets | BullMQ, Streams, Pub/Sub |
| --- | --- | --- |
| `redis` (recommended) | A Redis pod | All work |
| `redis-shared-db` | A numbered database on a Redis that you run | Pub/Sub reaches all databases of the server, so previews can receive each other's messages |

Both set `REDIS_URL` and work with clients for a single Redis. If your baseline runs Redis Cluster, previews don't exercise its commands and hash slots.

---

## A Redis per preview: `redis`

```yaml
resources:
  - name: cache
    class: redis
    env:                           # optional; default REDIS_URL: url
      REDIS_URL: url
      JOBS_REDIS_URL: url
    params:
      maxmemory: 64mb              # default 192mb
      maxmemoryPolicy: allkeys-lru # default noeviction, which never drops the jobs of a queue
```

Klados runs one pod with a random password and a `NetworkPolicy` that lets only the preview connect. Other params are `image` (default `redis:7-alpine`) and `memory`, the memory limit of the pod (default `256Mi`). Keep `memory` above `maxmemory`.

The outputs are `url`, `host`, `port`, and `password`.

---

## A database on a shared Redis: `redis-shared-db`

This class needs no pod per preview. Each preview gets one of the databases 1 to 15 of a Redis that you run. The params that name the server (`host`, `port`, `secret`, `secretKey`) are locked, so they belong in a `ServiceProfile`:

```yaml
resources: # in a ServiceProfile
  - name: cache
    class: redis-shared-db
    params:
      host: staging-redis
      port: "6379"                 # default
      secret: staging-redis-auth   # leave it out when Redis has no password
      secretKey: password          # default
```

Other params: `image` (default `redis:7-alpine`, used by the lease/cleanup Jobs). The outputs are `url`, `host`, `port`, and `db`.

Redis itself keeps the list of databases in use, in the key `klados:databases` of database 0. Klados empties a database before a preview gets it and when the preview is deleted. If Redis can't be reached then, the preview is deleted anyway, and its database stays reserved until you remove it from the list with `HDEL klados:databases <number>`.

> [!WARNING]
> A Redis that loses its data on restart loses the list too, and could then give one database to two previews. Use the class `redis` for such a server.

For more than 15 databases, TLS, or a Redis user name, copy the class under another name and change its two Jobs.
