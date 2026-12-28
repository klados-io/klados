# MinIO and S3 object storage

There are two ways to give each preview its own object storage:

| Way | What a preview gets | Works with |
| --- | --- | --- |
| [The class `minio`](#a-minio-per-preview) | A MinIO of its own with a random password | Any S3 SDK |
| [A bucket per preview](#a-bucket-per-preview-on-shared-storage) | A bucket on storage that you run or rent | MinIO, AWS S3, Cloudflare R2, Google Cloud Storage |

---

## A MinIO per preview

```yaml
apiVersion: klados.io/v1alpha1
kind: ServiceProfile
metadata:
  name: media-api
  namespace: staging
spec:
  workloads:
    - targetService: media-api
      httpRouteRef: staging-gateway-route
      envOverrides:
        - {name: S3_FORCE_PATH_STYLE, value: "true"}
        - {name: S3_BUCKET, value: uploads}
  resources:
    - name: storage
      class: minio
      params:
        buckets: uploads,exports
```

Klados runs one pod with a volume, a random password, and a `NetworkPolicy` that lets only the preview connect. It creates the buckets, and sets `S3_ENDPOINT`, `AWS_ACCESS_KEY_ID`, and `AWS_SECRET_ACCESS_KEY`. The pod stops while the preview sleeps, and keeps its data. Port 9001 has the web console.

| Param | Default | Meaning |
| --- | --- | --- |
| `buckets` | `uploads` | Buckets to create, separated by commas |
| `storage`, `memory` | `2Gi`, `512Mi` | Size of the volume, and the memory limit |
| `image`, `mcImage` | A fixed release of [`pgsty/minio`](https://hub.docker.com/r/pgsty/minio) and `pgsty/mc` | The images of MinIO and of its client. MinIO no longer publishes images, so the defaults come from a maintained fork. Set your own image here if you build or mirror one |

The outputs are `url`, `host`, `accessKey`, and `secretKey`.

> [!TIP]
> **Start with test files from staging:** Copy the class under another name, and extend its `create` Job: give it read-only credentials for the staging storage with `envFrom`, and run `mc mirror staging/fixtures preview/uploads`.

---

## A bucket per preview on shared storage

If you already run MinIO or use AWS S3, hooks can create one bucket per preview and return its name in `$KLADOS_OUTPUT_FILE`:

```yaml
apiVersion: klados.io/v1alpha1
kind: ServiceProfile
metadata:
  name: media-api
  namespace: staging
spec:
  lockOverrides: true
  workloads:
    - targetService: media-api
      httpRouteRef: staging-gateway-route
  hooks:
    preProvision:
      - name: s3-create-bucket
        image: pgsty/mc:RELEASE.2026-12-26T00-00-00Z
        serviceAccountName: preview-s3-provisioner
        envFrom:
          - secretRef:
              name: staging-minio-admin
        command: ["/bin/sh", "-c"]
        args:
          - |
            set -eu
            BUCKET="prev-${PREVIEW_ID}-uploads"
            mc alias set s3 "$STAGING_S3_ENDPOINT" "$STAGING_S3_ACCESS_KEY" "$STAGING_S3_SECRET_KEY"
            mc mb --ignore-existing "s3/${BUCKET}"
            printf 'S3_BUCKET=%s\n' "$BUCKET" > "$KLADOS_OUTPUT_FILE"
    postTeardown:
      - name: s3-delete-bucket
        image: pgsty/mc:RELEASE.2026-12-26T00-00-00Z
        serviceAccountName: preview-s3-provisioner
        envFrom:
          - secretRef:
              name: staging-minio-admin
        command: ["/bin/sh", "-c"]
        args:
          - |
            set -eu
            mc alias set s3 "$STAGING_S3_ENDPOINT" "$STAGING_S3_ACCESS_KEY" "$STAGING_S3_SECRET_KEY"
            mc rb --force "s3/prev-${PREVIEW_ID}-uploads" || true
        continueOnFailure: true
```

Klados automatically persists `S3_BUCKET` from `$KLADOS_OUTPUT_FILE` into the preview `Secret`, injects it into all preview workloads and init containers, and runs `s3-delete-bucket` via finalizer when the preview is deleted or its TTL expires.

You can also put the two Jobs in a [class](resources.md#write-a-class) as `create` and `delete`, and use it in several profiles.

---

## Policy

- `blockCustomResources: true` and `blockCustomHooks: true` let only a `ServiceProfile` add storage or use the Secret `staging-minio-admin`.
- `allowedImageRegistries` applies to `image` and `mcImage` when a preview or profile sets them, and to the images of hooks.
