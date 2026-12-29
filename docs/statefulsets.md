# StatefulSets

There are two ways to give a preview its own copy of a `StatefulSet`. Which one fits depends on why you need it:

| You want to | Use |
| --- | --- |
| Test a change to the workload itself, such as a new image | [A service of the preview](#clone-a-statefulset-as-a-service) (`spec.services`) |
| Give your services a private copy of something they depend on, such as a Kafka or an internal ledger | [A resource of the preview](#copy-a-statefulset-as-a-resource) (`spec.resources`) |

For tools that Klados ships a class for, such as Kafka, MySQL, MongoDB, and OpenSearch, a [class](resources.md) is often simpler than a copy.

---

## Clone a StatefulSet as a service

Klados clones `Deployment` and `StatefulSet` workloads. Without `workloadKind`, it looks for a `Deployment` first and then for a `StatefulSet`:

```yaml
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: pr-42
  namespace: staging
spec:
  baseNamespace: staging
  services:
    - targetService: telemetry-collector
      workloadKind: StatefulSet          # optional
      image: ghcr.io/org/collector:pr-42
      meshRouting: true
      volumeOverrides:
        - name: wal-buffer
          mode: ephemeralPVC
          pvc:
            size: 2Gi
```

- **Network identity:** Klados clones the baseline `Service` (matching `serviceName`, or `targetService`, falling back to `spec.serviceName` when no `Service` with that name exists) as `<target>-<preview>` and sets `spec.serviceName` on the cloned `StatefulSet` to `<target>-<preview>`.
- **Volumes:** The clone keeps every entry of `volumeClaimTemplates`, unless a `volumeOverride` replaces it. Its pods get new, empty volumes. Klados deletes them with the preview, and not before.

---

## Copy a StatefulSet as a resource

```yaml
resources:
  - name: ledger
    from: {kind: StatefulSet, name: ledger}
    data: snapshot                  # or empty (default)
    env:
      LEDGER_ADDRESS: address
```

Or with the CLI:

```bash
klados up pr-42 -n staging --swap api=ghcr.io/org/api:pr-42 \
  --resource ledger=StatefulSet/ledger,data=snapshot,env.LEDGER_ADDRESS=address
```

Klados copies the workload, all Services that select its pods, and its volumes under new names, for example `ledger-pr-42`. In the pod's variables, arguments, ConfigMaps, and Secrets it replaces the old Service and pod names with the new ones. The members of a cluster therefore find each other, and not the baseline. With `kind: Deployment` it copies a Deployment in the same way.

| Param | Default | Meaning |
| --- | --- | --- |
| `replicas` | Same as the original | Number of pods. A clustered tool may need its configuration to agree. |
| `egress` | `preview` | `preview` lets the copy connect only to DNS and to pods of the same preview, so a name that Klados didn't recognize can't lead it to the baseline. `any` removes this limit. |
| `snapshotClass` | The default of the cluster | The `VolumeSnapshotClass` for `data: snapshot` |
| `isDatabase` | `false` | Set to `true` if this is the database that migration Jobs of a Helm chart write to |

The outputs are `host`, `port`, `address` (`host:port`), and `port-<name>` for each named port. There are no default variables, so set `env`. Passwords stay those of the original, because they are part of its data. If your services already get the address of the original through their configuration, `routing.rewriteServiceUrls: true` points them to the copy.

**`data: snapshot`** needs a CSI driver that supports `VolumeSnapshot`. Klados takes a snapshot of each volume, and starts the pods when the new volumes are ready. The snapshots of several pods aren't taken at the same instant, so check that your tool can recover from that.

Klados refuses to copy a workload with the annotation `klados.io/cloneable: "false"`, or one whose `ServiceProfile` has `cloneable: false`. Use this for systems that must not run twice on the same data.

---

## Volume isolation modes (`volumeOverrides`)

| Mode | Behavior |
| --- | --- |
| `ephemeralPVC` | Pre-creates a per-preview PVC (optionally shared across multiple services in the same preview via `pvc.sharedName`) and exposes `KLADOS_PVC_<VOL>=<pvcName>` to `preProvision`, `postReady`, and `postTeardown` hooks. |
| `emptyDir` | Replaces the baseline volume with an isolated pod-local `emptyDir`. |
| `subPath` | Prefixes container `volumeMounts[].subPath` with `<subPathPrefix>/<previewName>` (or `<previewName>`) on a shared volume. |
| `configMap` / `secret` | Replaces the volume with a specified `ConfigMap` or `Secret`. |
| `replace` | Supplies a full pod-scoped `corev1.VolumeSource` replacement (`hostPath` and node-level mounts are unconditionally rejected for callers). |

### Start with the files of the baseline

An `ephemeralPVC` volume starts empty. If the preview's database has rows that point to files, set `data: copy`:

```yaml
volumeOverrides:
  - name: uploads            # must be a PersistentVolumeClaim in the baseline
    mode: ephemeralPVC
    pvc:
      size: 5Gi              # at least what the baseline uses
      accessModes: [ReadWriteMany]
      data: copy             # empty (default) or copy
```

Before any hook or pod of the preview starts, a Job mounts the baseline's volume read-only and copies its files. It works without volume snapshots, so also on NFS and EFS.

- The copy is made once, when Klados creates the claim. Later pushes and later changes to `data` leave the files of the preview alone.
- The Job uses the image and the user of the baseline container that mounts the volume, so the preview can change the copied files. It fails if that user can't read a file.
- The baseline keeps writing meanwhile, so the copy isn't a snapshot of one moment. Don't use it for the data directory of a database.
- The Job must be able to mount the baseline's volume. With `ReadWriteOnce`, that works only on the node of the baseline pod.
