#!/usr/bin/env bash
set -euo pipefail

CLUSTER_NAME="${1:-klados-e2e}"
OPERATOR_IMG="klados:e2e"
PROXY_IMG="klados-proxy:e2e"
TUNNEL_IMG="klados-tunnel:e2e"
MONOREPO_DIR="examples/nx-monorepo"
PF_PID=""
DEV_PID=""
DEV_SRC=""

cleanup_pf() {
  if [ -n "${PF_PID}" ]; then
    kill "${PF_PID}" 2>/dev/null || true
    wait "${PF_PID}" 2>/dev/null || true
    PF_PID=""
  fi
}

stop_dev() {
  if [ -n "${DEV_PID}" ]; then
    kill -INT "${DEV_PID}" 2>/dev/null || true
    wait "${DEV_PID}" 2>/dev/null || true
    DEV_PID=""
  fi
}

cleanup_dev_src() {
  if [ -n "${DEV_SRC}" ]; then
    rm -rf "${DEV_SRC}"
    DEV_SRC=""
  fi
}
trap 'cleanup_pf; stop_dev; cleanup_dev_src' EXIT

# retry <seconds> <command...>: succeed once the command does; on timeout print the klados dev log.
retry() {
  local deadline=$((SECONDS + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      echo "FAIL: timed out waiting for: $*" >&2
      cat /tmp/klados-e2e-dev.log >&2 || true
      kubectl -n staging get pods >&2 || true
      exit 1
    fi
    sleep 2
  done
}

assert_contains() {
  local haystack="$1"
  local needle="$2"
  local label="$3"
  if ! printf '%s' "${haystack}" | grep -qF "${needle}"; then
    echo "FAIL [${label}]: expected output to contain '${needle}'" >&2
    echo "--- actual output ---" >&2
    printf '%s\n' "${haystack}" >&2
    exit 1
  fi
}

port_forward_get() {
  local svc="$1"
  local local_port="$2"
  local path="$3"
  shift 3
  cleanup_pf
  kubectl -n staging port-forward "svc/${svc}" "${local_port}:80" >/tmp/klados-e2e-pf.log 2>&1 &
  PF_PID=$!
  local i
  for i in $(seq 1 20); do
    if curl -s -o /dev/null "http://127.0.0.1:${local_port}/healthz" 2>/dev/null; then
      break
    fi
    sleep 0.5
  done
  local resp
  resp=$(curl -sS -w "\n__HTTP_STATUS__:%{http_code}" "$@" "http://127.0.0.1:${local_port}${path}")
  cleanup_pf
  printf '%s' "${resp}"
}

wait_for_field() {
  local jsonpath="$1" want="$2" label="$3" resource="$4" got="" i
  for i in $(seq 1 90); do
    got=$(kubectl -n staging get "${resource}" -o jsonpath="${jsonpath}" 2>/dev/null || true)
    if [ "${got}" = "${want}" ]; then
      return 0
    fi
    sleep 1
  done
  echo "FAIL [${label}]: expected '${want}', got '${got}'" >&2
  kubectl -n staging describe "${resource}" >&2 || true
  exit 1
}

echo "==> Building klados CLI, operator (${OPERATOR_IMG}), and proxy (${PROXY_IMG})..."
go build -o bin/klados ./cmd/klados
docker build -t "${OPERATOR_IMG}" .
docker build -f Dockerfile.proxy -t "${PROXY_IMG}" .
docker build -f Dockerfile.tunnel -t "${TUNNEL_IMG}" .

echo "==> Building Nx monorepo baseline images (web, api, billing, worker)..."
for app in web api billing worker; do
  docker build \
    --build-arg APP_NAME="${app}" \
    --build-arg APP_VERSION="baseline" \
    -t "klados-nx/${app}:baseline" \
    "${MONOREPO_DIR}"
done

echo "==> Building Nx monorepo PR #42 affected images (web, api; billing unchanged)..."
for app in web api; do
  docker build \
    --build-arg APP_NAME="${app}" \
    --build-arg APP_VERSION="pr-42" \
    -t "klados-nx/${app}:pr-42" \
    "${MONOREPO_DIR}"
done

echo "==> Loading all images into kind cluster (${CLUSTER_NAME})..."
for img in \
  "${OPERATOR_IMG}" \
  "${PROXY_IMG}" \
  "${TUNNEL_IMG}" \
  "klados-nx/web:baseline" \
  "klados-nx/api:baseline" \
  "klados-nx/billing:baseline" \
  "klados-nx/worker:baseline" \
  "klados-nx/web:pr-42" \
  "klados-nx/api:pr-42"; do
  kind load docker-image "${img}" --name "${CLUSTER_NAME}"
done

echo "==> Installing Gateway API CRDs (v1.2.1)..."
kubectl apply -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.2.1/standard-install.yaml

echo "==> Installing Klados CRDs, resource classes, RBAC, CEL ValidatingAdmissionPolicy, manager, and Nx monorepo staging..."
make install-crd
kubectl apply -f config/classes/
kubectl apply -f "${MONOREPO_DIR}/k8s/staging-baseline.yaml"
kubectl apply -f config/rbac/rbac.yaml
kubectl apply -f config/policy/validating-admission-policy.yaml
sed "s|ghcr.io/klados-io/klados:latest|${OPERATOR_IMG}|g" config/manager/manager.yaml | kubectl apply -f -
kubectl -n staging set env deployment/klados-controller-manager "KLADOS_TUNNEL_IMAGE=${TUNNEL_IMG}"
kubectl apply -f "${MONOREPO_DIR}/k8s/service-profiles.yaml"
kubectl apply -f "${MONOREPO_DIR}/k8s/policies.yaml"

echo "==> Waiting for baseline Nx monorepo + operator + klados-proxy rollouts..."
for dep in klados-controller-manager klados-proxy web api billing worker staging-redis; do
  kubectl -n staging rollout status "deployment/${dep}" --timeout=180s
done

echo "==> [Guardrail 1] Verifying CEL ValidatingAdmissionPolicy rejects cross-namespace and TTL > 168h..."
vap_ready=false
for _ in $(seq 1 15); do
  if kubectl apply -f - >/dev/null 2>&1 <<'EOF'
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: bad-cross-ns
  namespace: staging
spec:
  baseNamespace: default
  targetService: api
  image: klados-nx/api:pr-42
EOF
  then
    kubectl -n staging delete previewenvironment bad-cross-ns --ignore-not-found >/dev/null 2>&1 || true
    sleep 1
  else
    vap_ready=true
    break
  fi
done
if [ "${vap_ready}" != "true" ]; then
  echo "FAIL: cross-namespace PreviewEnvironment should have been rejected by ValidatingAdmissionPolicy" >&2
  exit 1
fi

if kubectl apply -f - >/dev/null 2>&1 <<'EOF'
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: bad-ttl
  namespace: staging
spec:
  baseNamespace: staging
  targetService: api
  image: klados-nx/api:pr-42
  ttl: 200h
EOF
then
  echo "FAIL: TTL > 168h should have been rejected by ValidatingAdmissionPolicy" >&2
  exit 1
fi

echo "==> [Guardrail 2] Verifying KladosPolicy rejects disallowed image registry & cloneable:false ServiceProfile..."
kubectl apply -f - <<'EOF'
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: bad-registry
  namespace: staging
spec:
  baseNamespace: staging
  targetService: web
  image: evil.registry.io/web:pr-42
---
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: bad-iam
  namespace: staging
spec:
  baseNamespace: staging
  targetService: iam
  image: klados-nx/api:pr-42
EOF

for bad_pr in bad-registry bad-iam; do
  ok=false
  for _ in $(seq 1 30); do
    phase=$(kubectl -n staging get previewenvironment "${bad_pr}" -o jsonpath='{.status.phase}' 2>/dev/null || true)
    if [ "${phase}" = "Failed" ]; then
      ok=true
      break
    fi
    sleep 1
  done
  if [ "${ok}" != "true" ]; then
    echo "FAIL: expected ${bad_pr} to enter Failed phase, got phase='${phase}'" >&2
    kubectl -n staging describe previewenvironment "${bad_pr}" >&2 || true
    exit 1
  fi
  ./bin/klados down "${bad_pr}" --namespace staging --wait --timeout 60s
done

echo "==> [Dry run] Verifying klados up --dry-run finds problems and changes nothing..."
./bin/klados up dry-ok --namespace staging --swap "web=klados-nx/web:pr-42" --dry-run
for bad_swap in "web=evil.registry.io/web:pr-42" "iam" "no-such-service"; do
  if ./bin/klados up dry-bad --namespace staging --swap "${bad_swap}" --dry-run; then
    echo "FAIL: dry run should have refused --swap ${bad_swap}" >&2
    exit 1
  fi
done
if kubectl -n staging get previewenvironment dry-ok 2>/dev/null; then
  echo "FAIL: dry run created a PreviewEnvironment" >&2
  exit 1
fi

echo "==> [Nx Monorepo PR #42] Deploying multi-service preview (web + api -> expands to api + worker via ServiceProfile)..."
./bin/klados up nx-pr-42 \
  --namespace staging \
  --swap "web=klados-nx/web:pr-42" \
  --swap "api=klados-nx/api:pr-42" \
  --unified-subdomain \
  --baggage \
  --rewrite-service-urls \
  --base-domain staging.local \
  --proxy-domain preview.staging.local \
  --env "SWEEP_ENABLED=true" \
  --ttl 1h \
  --wait \
  --timeout 240s \
  --json

echo "==> Verifying ServiceProfile 1-to-N expansion (web, api, worker), hooks, Postgres, Redis, and routes..."
kubectl -n staging get deployment web-nx-pr-42
kubectl -n staging get deployment api-nx-pr-42
kubectl -n staging get deployment worker-nx-pr-42
kubectl -n staging get statefulset db-nx-pr-42
kubectl -n staging get secret klados-resource-db-nx-pr-42
kubectl -n staging get networkpolicy db-nx-pr-42
kubectl -n staging get deployment cache-nx-pr-42
kubectl -n staging get secret klados-resource-cache-nx-pr-42
kubectl -n staging get networkpolicy cache-nx-pr-42

# Baseline HTTPRoutes must remain unmutated while preview header/subdomain/GAMMA routes exist
for base_rt in web-route api-route billing-route; do
  BASE_BACKENDS=$(kubectl -n staging get httproute "${base_rt}" -o jsonpath='{.spec.rules[*].backendRefs[*].name}')
  if printf '%s' "${BASE_BACKENDS}" | grep -q "nx-pr-42"; then
    echo "FAIL: baseline HTTPRoute ${base_rt} was mutated!" >&2
    exit 1
  fi
done
kubectl -n staging get httproute web-route-hdr-nx-pr-42
kubectl -n staging get httproute api-route-hdr-nx-pr-42
kubectl -n staging get httproute api-mesh-nx-pr-42

# Random routing token + CompletedHooks recorded
HEADER_VAL=$(kubectl -n staging get previewenvironment nx-pr-42 -o jsonpath='{.metadata.annotations.klados\.io/header-token}')
if [ -z "${HEADER_VAL}" ]; then
  echo "FAIL: expected klados.io/header-token annotation to be populated by default!" >&2
  exit 1
fi
COMPLETED_HOOKS=$(kubectl -n staging get previewenvironment nx-pr-42 -o jsonpath='{.status.completedHooks[*]}')
assert_contains "${COMPLETED_HOOKS}" "pre:profile:seed-nx" "status.completedHooks"
assert_contains "${COMPLETED_HOOKS}" "ready:profile:smoke-nx" "postReady hook in status.completedHooks"

echo "==> Verifying live HTTP traffic on api-nx-pr-42 (PR code, locked SWEEP_ENABLED=false, hook-rendered ConfigMap, real Redis AUTH/SET/GET, real Postgres handshake, unswapped baseline billing)..."
API_RESP=$(port_forward_get "api-nx-pr-42" 18081 "/info")
assert_contains "${API_RESP}" "__HTTP_STATUS__:200" "api-nx-pr-42 HTTP 200"
assert_contains "${API_RESP}" '"version": "pr-42"' "api PR version"
assert_contains "${API_RESP}" '"sweepEnabled": "false"' "locked ServiceProfile SWEEP_ENABLED=false"
assert_contains "${API_RESP}" '"seedTagEnv": "nx-seeded-nx-pr-42"' "preProvision hook output env"
assert_contains "${API_RESP}" '"seedTag": "nx-seeded-nx-pr-42"' "HookOutput rendered in cloned ConfigMap"
assert_contains "${API_RESP}" '"previewName": "nx-pr-42"' "PreviewName rendered in cloned ConfigMap"
assert_contains "${API_RESP}" '"value": "pong-pr-42"' "real preview Redis AUTH+SET+GET"
assert_contains "${API_RESP}" '"host": "db-nx-pr-42.staging.svc"' "real preview Postgres handshake"
assert_contains "${API_RESP}" '"sslReply":' "real Postgres wire SSLRequest reply"
assert_contains "${API_RESP}" '"service": "billing"' "api -> baseline billing call"
assert_contains "${API_RESP}" '"version": "baseline"' "unswapped baseline billing version"

echo "==> Verifying live HTTP traffic on web-nx-pr-42 -> api-nx-pr-42 (rewriteServiceUrls) -> baseline billing..."
WEB_RESP=$(port_forward_get "web-nx-pr-42" 18082 "/")
assert_contains "${WEB_RESP}" "__HTTP_STATUS__:200" "web-nx-pr-42 HTTP 200"
assert_contains "${WEB_RESP}" '"service": "web"' "web service"
assert_contains "${WEB_RESP}" '"apiURL": "http://api-nx-pr-42.staging.svc:80"' "rewritten API_URL to preview service"
assert_contains "${WEB_RESP}" '"service": "api"' "web -> preview api response"
assert_contains "${WEB_RESP}" '"seedTag": "nx-seeded-nx-pr-42"' "web received preview api hook ConfigMap"
assert_contains "${WEB_RESP}" '"version": "baseline"' "web -> preview api -> baseline billing chain"

echo "==> Verifying worker-nx-pr-42 received locked SWEEP_ENABLED=false + DB/Redis URLs..."
WORKER_LOGS=$(./bin/klados logs nx-pr-42 --namespace staging --service worker)
assert_contains "${WORKER_LOGS}" '"service":"worker"' "worker logs"
assert_contains "${WORKER_LOGS}" '"version":"pr-42"' "worker PR version"
assert_contains "${WORKER_LOGS}" '"sweepEnabled":"false"' "worker locked SWEEP_ENABLED=false"
assert_contains "${WORKER_LOGS}" '"hasDatabaseURL":true' "worker DATABASE_URL"
assert_contains "${WORKER_LOGS}" '"hasRedisURL":true' "worker REDIS_URL"

echo "==> Verifying klados-proxy auth (401 without token, 200 with bearer token + W3C baggage injection & anti-spoofing)..."
PROXY_401=$(port_forward_get "klados-proxy" 18083 "/" -H "Host: nx-pr-42.preview.staging.local")
assert_contains "${PROXY_401}" "__HTTP_STATUS__:401" "klados-proxy rejects unauthenticated request"

PROXY_200=$(port_forward_get "klados-proxy" 18083 "/" \
  -H "Host: nx-pr-42.preview.staging.local" \
  -H "Authorization: Bearer e2e-secret-token" \
  -H "baggage: tenant=acme,klados-preview=spoofed-other")
assert_contains "${PROXY_200}" "__HTTP_STATUS__:200" "klados-proxy authenticated 200"
assert_contains "${PROXY_200}" "tenant=acme" "klados-proxy preserves existing baggage"
assert_contains "${PROXY_200}" "klados-preview=${HEADER_VAL}" "klados-proxy injects real preview token"
if printf '%s' "${PROXY_200}" | grep -qF "spoofed-other"; then
  echo "FAIL: klados-proxy allowed spoofed baggage token through!" >&2
  exit 1
fi
PROXY_WS=$(port_forward_get "klados-proxy" 18085 "/ws" -i -N --http1.1 --max-time 10 \
  -H "Host: nx-pr-42.preview.staging.local" \
  -H "Authorization: Bearer e2e-secret-token" \
  -H "Connection: Upgrade" -H "Upgrade: websocket" \
  -H "Sec-WebSocket-Version: 13" -H "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==" | tr -d '\0')
assert_contains "${PROXY_WS}" "101 Switching Protocols" "WebSocket upgrade through klados-proxy"
assert_contains "${PROXY_WS}" "websocket hello from web" "WebSocket message through klados-proxy"
LAST_ACTIVE=$(kubectl -n staging get previewenvironment nx-pr-42 -o jsonpath='{.metadata.annotations.klados\.io/last-active-at}')
if [ -z "${LAST_ACTIVE}" ]; then
  echo "FAIL: expected klados-proxy to patch klados.io/last-active-at annotation" >&2
  exit 1
fi

echo "==> Verifying baseline web/api remain completely untouched..."
BASE_WEB=$(port_forward_get "web" 18084 "/")
assert_contains "${BASE_WEB}" '"version": "baseline"' "baseline web untouched"
assert_contains "${BASE_WEB}" '"apiURL": "http://api.staging.svc:80"' "baseline web still points to baseline api"

echo "==> Verifying klados status, list, and renew..."
./bin/klados status nx-pr-42 --namespace staging --json | grep -q '"phase": "Ready"'
./bin/klados list --namespace staging | grep -q "nx-pr-42"
./bin/klados renew nx-pr-42 --namespace staging --ttl 2h --json | grep -q '"ttl": "2h"'

echo "==> Verifying teardown runs postTeardown hook and cleans up ALL preview resources..."
./bin/klados down nx-pr-42 --namespace staging --wait --timeout 180s

for gone in \
  "deployment/web-nx-pr-42" \
  "deployment/api-nx-pr-42" \
  "deployment/worker-nx-pr-42" \
  "statefulset/db-nx-pr-42" \
  "persistentvolumeclaim/data-db-nx-pr-42-0" \
  "secret/klados-resource-db-nx-pr-42" \
  "deployment/cache-nx-pr-42" \
  "httproute/web-route-hdr-nx-pr-42" \
  "httproute/api-route-hdr-nx-pr-42" \
  "httproute/api-mesh-nx-pr-42"; do
  if kubectl -n staging get "${gone}" 2>/dev/null; then
    echo "FAIL: preview resource ${gone} still exists after teardown!" >&2
    exit 1
  fi
done

echo "==> [klados dev] sync mode: files upload before the app can become ready, and again after the pod is replaced..."
DEV_SRC=$(mktemp -d)
cp -R "${MONOREPO_DIR}/." "${DEV_SRC}/"
./bin/klados dev dev-sync --namespace staging --service api --mode sync --dir "${DEV_SRC}" --ttl 1h >/tmp/klados-e2e-dev.log 2>&1 &
DEV_PID=$!
retry 240 kubectl -n staging wait previewenvironment/dev-sync --for=jsonpath='{.status.phase}'=Ready --timeout=2s
SYNC_RESP=$(port_forward_get "api-dev-sync" 18085 "/info")
assert_contains "${SYNC_RESP}" '"service": "api"' "sync mode serves the uploaded code"
WORKER_IMG=$(kubectl -n staging get deployment worker-dev-sync -o jsonpath='{.spec.template.spec.containers[*].image}')
assert_contains "${WORKER_IMG}" "klados-nx/worker:baseline" "sibling workload keeps running in-cluster"

echo "edited" > "${DEV_SRC}/marker.txt"
retry 30 kubectl -n staging exec deployment/api-dev-sync -c api -- grep -q edited /workspace/marker.txt
kubectl -n staging delete pod -l klados.io/environment=dev-sync,klados.io/service=api --wait
retry 120 kubectl -n staging exec deployment/api-dev-sync -c api -- grep -q edited /workspace/marker.txt
retry 120 kubectl -n staging rollout status deployment/api-dev-sync --timeout=2s
stop_dev
./bin/klados down dev-sync --namespace staging --wait --timeout 180s

echo "==> [klados dev] tunnel mode: cluster traffic reaches a local process that uses the preview database and Redis..."
PORT=18090 ./bin/klados dev dev-tunnel --namespace staging --service api --port 8080:18090 --dir "${MONOREPO_DIR}" --ttl 1h \
  -- node apps/api/src/main.js >/tmp/klados-e2e-dev.log 2>&1 &
DEV_PID=$!
retry 240 curl -fsS http://127.0.0.1:18090/healthz
TUNNEL_RESP=$(port_forward_get "api-dev-tunnel" 18086 "/info")
assert_contains "${TUNNEL_RESP}" "__HTTP_STATUS__:200" "tunnel HTTP 200"
assert_contains "${TUNNEL_RESP}" '"seedTag": "nx-seeded-dev-tunnel"' "mounted ConfigMap copied to the laptop"
assert_contains "${TUNNEL_RESP}" '"value": "pong-baseline"' "preview Redis through the tunnel"
assert_contains "${TUNNEL_RESP}" '"sslReply":' "preview Postgres through the tunnel"
assert_contains "${TUNNEL_RESP}" '"service": "billing"' "baseline billing through the tunnel"
stop_dev
./bin/klados down dev-tunnel --namespace staging --wait --timeout 180s

echo "==> [Skip + failing cleanup] Verifying onRefusedService and that a failing postTeardown hook is visible and recoverable..."
kubectl apply -f - <<'EOF'
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: bad-cleanup
  namespace: staging
spec:
  baseNamespace: staging
  onRefusedService: Skip
  services:
    - targetService: web
      image: klados-nx/web:pr-42
    - targetService: iam
  hooks:
    postTeardown:
      - name: needs-service
        image: alpine:3.20
        backoffLimit: 0
        command: ["sh", "-c", "nslookup cleanup-allowed.staging.svc.cluster.local"]
EOF
wait_for_field '{.status.phase}' "Ready" "preview without the refused service" "previewenvironment/bad-cleanup"
wait_for_field '{.status.skippedServices[*].targetService}' "iam" "status.skippedServices" "previewenvironment/bad-cleanup"
./bin/klados down bad-cleanup --namespace staging
wait_for_field '{.status.conditions[?(@.type=="HooksReady")].reason}' "PostTeardownFailed" "failing cleanup hook in status" "previewenvironment/bad-cleanup"
BAD_CLEANUP_STATUS=$(./bin/klados status bad-cleanup --namespace staging)
assert_contains "${BAD_CLEANUP_STATUS}" "needs-service" "klados status names the failing hook"
kubectl -n staging create service clusterip cleanup-allowed --tcp=80:80
kubectl -n staging delete job -l klados.io/environment=bad-cleanup
./bin/klados down bad-cleanup --namespace staging --wait --timeout 120s

echo "==> [Durable data] Verifying that a database with TLS sleeps with its preview and keeps its data..."
kubectl apply -f - <<'EOF'
apiVersion: klados.io/v1alpha1
kind: PreviewEnvironment
metadata:
  name: durable
  namespace: staging
spec:
  baseNamespace: staging
  idleSleepAfter: 40s
  services:
    - targetService: web
      image: klados-nx/web:pr-42
  resources:
    - name: db
      class: postgres
      params: {sslmode: require, storage: 256Mi}
EOF
wait_for_field '{.status.phase}' "Ready" "durable preview" "previewenvironment/durable"
DURABLE_URL=$(kubectl -n staging get secret prev-durable-secrets -o jsonpath='{.data.DATABASE_URL}' | base64 -d)
assert_contains "${DURABLE_URL}" "sslmode=require" "TLS in DATABASE_URL"
kubectl -n staging exec statefulset/db-durable -- psql "${DURABLE_URL}" -v ON_ERROR_STOP=1 -c "CREATE TABLE kept AS SELECT 'still here' AS msg;"
wait_for_field '{.status.phase}' "Sleeping" "idle preview sleeps" "previewenvironment/durable"
wait_for_field '{.spec.replicas}' "0" "Postgres sleeps with the preview" "statefulset/db-durable"
./bin/klados renew durable --namespace staging
wait_for_field '{.status.phase}' "Ready" "preview wakes with its datastores" "previewenvironment/durable"
KEPT=$(kubectl -n staging exec statefulset/db-durable -- psql "${DURABLE_URL}" -tAc "SELECT msg FROM kept;")
assert_contains "${KEPT}" "still here" "data survives sleep"
./bin/klados down durable --namespace staging --wait --timeout 120s

echo "==> [Shared servers] Verifying postgres-branch (P14), postgres-copy (P16) and redis-shared-db against servers of the baseline..."
# The policy of the example refuses what the next previews use.
kubectl -n staging patch kladospolicy nx-staging-policy --type merge \
  -p '{"spec":{"allowedResources":["postgres","redis","postgres-branch","postgres-copy","redis-shared-db","StatefulSet/ledger"]}}'
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Secret
metadata:
  name: staging-pg-superuser
  namespace: staging
type: Opaque
stringData:
  username: postgres
  password: e2e-pg-super-password
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: staging-pg
  namespace: staging
spec:
  replicas: 1
  selector:
    matchLabels:
      app: staging-pg
  template:
    metadata:
      labels:
        app: staging-pg
    spec:
      securityContext:
        runAsNonRoot: true
        runAsUser: 70
        runAsGroup: 70
        fsGroup: 70
      containers:
        - name: postgres
          image: postgres:18-alpine
          env:
            - name: POSTGRES_USER
              value: postgres
            - name: POSTGRES_PASSWORD
              value: e2e-pg-super-password
            - name: PGDATA
              value: /var/lib/postgresql/data/pgdata
          ports:
            - containerPort: 5432
          volumeMounts:
            - name: data
              mountPath: /var/lib/postgresql/data
          readinessProbe:
            tcpSocket:
              port: 5432
            initialDelaySeconds: 2
            periodSeconds: 2
      volumes:
        - name: data
          emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: staging-pg-rw
  namespace: staging
spec:
  selector:
    app: staging-pg
  ports:
    - port: 5432
      targetPort: 5432
EOF
kubectl -n staging rollout status deployment/staging-pg --timeout=180s

# Seed a template for postgres-branch and a source for postgres-copy (nothing may be connected to a template), with a
# serial column (pgmigrations), an identity column in a non-public schema (events.audit_log), a standalone
# sequence, and a schema that belongs to an extension.
kubectl -n staging exec deploy/staging-pg -- sh -eu -c '
  export PGPASSWORD=e2e-pg-super-password
  for db in app_template app_source; do
    psql -U postgres -d postgres -v ON_ERROR_STOP=1 -c "CREATE DATABASE ${db};"
    psql -U postgres -d "${db}" -v ON_ERROR_STOP=1 <<EOSQL
CREATE TABLE public.pgmigrations (id serial PRIMARY KEY, name text NOT NULL);
INSERT INTO public.pgmigrations (name) VALUES ('\''001_init'\'');
CREATE SEQUENCE public.custom_counter;
CREATE SCHEMA events;
CREATE TABLE events.audit_log (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, msg text NOT NULL);
INSERT INTO events.audit_log (msg) VALUES ('\''hello'\'');
CREATE EXTENSION citext;
CREATE SCHEMA extension_schema;
ALTER EXTENSION citext ADD SCHEMA extension_schema;
EOSQL
  done
'

# Only a ServiceProfile may say which server and which Secret a preview uses.
kubectl apply -f - <<'EOF'
apiVersion: klados.io/v1alpha1
kind: ServiceProfile
metadata:
  name: shared-servers
  namespace: staging
spec:
  resources:
    - name: branch
      class: postgres-branch
      params: {host: staging-pg-rw, adminSecret: staging-pg-superuser, template: app_template}
    - name: copy
      class: postgres-copy
      params: {sourceHost: staging-pg-rw, sourceSecret: staging-pg-superuser, sourceDatabase: app_source}
      env: {COPY_URL: url}
    - name: cache
      class: redis-shared-db
      params: {host: staging-redis}
EOF
for i in 1 2; do
  ./bin/klados up "shared-${i}" --namespace staging --swap "web=klados-nx/web:pr-42,profile=shared-servers" --ttl 1h
done
for i in 1 2; do
  wait_for_field '{.status.phase}' "Ready" "preview on shared servers" "previewenvironment/shared-${i}"
done

# preview_env <preview> <variable>: the value that the web pods of a preview get.
preview_env() {
  local key
  key=$(kubectl -n staging get deployment "web-$1" -o jsonpath="{.spec.template.spec.containers[0].env[?(@.name=='$2')].valueFrom.secretKeyRef.key}")
  kubectl -n staging get secret "prev-$1-secrets" -o jsonpath="{.data.${key}}" | base64 -d
}

# The user of the branch owns tables, serial/identity sequences, and non-public schemas (P14).
BRANCH_URL=$(preview_env shared-1 DATABASE_URL)
kubectl -n staging exec deploy/staging-pg -- psql "${BRANCH_URL}" -v ON_ERROR_STOP=1 \
  -c "ALTER TABLE public.pgmigrations ADD COLUMN verified boolean DEFAULT true;" \
  -c "ALTER TABLE events.audit_log ADD COLUMN extra text;" \
  -c "SELECT nextval('public.custom_counter');"

# Non-extension schemas belong to the user of the branch; the schema of an extension keeps its owner and gets USAGE only.
EVENTS_OWNER=$(kubectl -n staging exec deploy/staging-pg -- psql "${BRANCH_URL}" -tAc \
  "SELECT (nspowner = current_user::regrole)::text FROM pg_namespace WHERE nspname = 'events';")
if [ "${EVENTS_OWNER}" != "true" ]; then
  echo "FAIL: schema events owner check returned '${EVENTS_OWNER}', want 'true'" >&2
  exit 1
fi
EXTENSION_SCHEMA=$(kubectl -n staging exec deploy/staging-pg -- psql "${BRANCH_URL}" -tAc \
  "SELECT nspowner::regrole || '/' || has_schema_privilege(oid, 'USAGE') || '/' || has_schema_privilege(oid, 'CREATE') FROM pg_namespace WHERE nspname = 'extension_schema';")
if [ "${EXTENSION_SCHEMA}" != "postgres/true/false" ]; then
  echo "FAIL: the schema of an extension has '${EXTENSION_SCHEMA}', want 'postgres/true/false'" >&2
  exit 1
fi

# The copy has the history of migrations, but no other rows (P16).
COPY_URL=$(preview_env shared-1 COPY_URL)
COPY_ROWS=$(kubectl -n staging exec statefulset/copy-shared-1 -- psql "${COPY_URL}" -tAc \
  "SELECT (SELECT string_agg(name, ',') FROM public.pgmigrations) || '/' || (SELECT count(*) FROM events.audit_log);")
if [ "${COPY_ROWS}" != "001_init/0" ]; then
  echo "FAIL: postgres-copy has '${COPY_ROWS}', want '001_init/0'" >&2
  exit 1
fi

# Two previews never get the same Redis database, and nothing of a preview stays on the shared servers.
CACHE_1=$(preview_env shared-1 REDIS_URL)
CACHE_2=$(preview_env shared-2 REDIS_URL)
if [ "${CACHE_1}" = "${CACHE_2}" ]; then
  echo "FAIL: both previews use ${CACHE_1}" >&2
  exit 1
fi
kubectl -n staging exec deploy/staging-redis -- redis-cli -u "${CACHE_1}" SET left behind
for i in 1 2; do
  ./bin/klados down "shared-${i}" --namespace staging --wait --timeout 120s
done
LEFT=$(kubectl -n staging exec deploy/staging-redis -- redis-cli -u "${CACHE_1}" DBSIZE)
LEASES=$(kubectl -n staging exec deploy/staging-redis -- redis-cli HLEN klados:databases)
DATABASES=$(kubectl -n staging exec deploy/staging-pg -- psql -U postgres -tAc "SELECT count(*) FROM pg_database WHERE datname LIKE 'branch-%'")
if [ "${LEFT}/${LEASES}/${DATABASES}" != "0/0/0" ]; then
  echo "FAIL: after deletion Redis has ${LEFT} key(s) and ${LEASES} lease(s), Postgres ${DATABASES} branch(es)" >&2
  exit 1
fi

echo "==> [Copy] Verifying that a StatefulSet of the baseline is copied, renamed and kept apart from the original..."
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Service
metadata:
  name: ledger
  namespace: staging
spec:
  clusterIP: None
  selector:
    app: ledger
  ports:
    - port: 6379
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: ledger
  namespace: staging
spec:
  serviceName: ledger
  replicas: 2
  selector:
    matchLabels:
      app: ledger
  template:
    metadata:
      labels:
        app: ledger
    spec:
      containers:
        - name: redis
          image: redis:7-alpine
          command: ["sh", "-c"]
          # Every pod follows the first one, as in many clustered databases.
          args: ['if [ "${HOSTNAME##*-}" = 0 ]; then exec redis-server --dir /data; else exec redis-server --dir /data --replicaof "${LEADER}" 6379; fi']
          env:
            - name: LEADER
              value: ledger-0.ledger.staging.svc.cluster.local
          readinessProbe:
            tcpSocket:
              port: 6379
          volumeMounts:
            - name: data
              mountPath: /data
  volumeClaimTemplates:
    - metadata:
        name: data
      spec:
        accessModes: [ReadWriteOnce]
        resources:
          requests:
            storage: 64Mi
EOF
kubectl -n staging rollout status statefulset/ledger --timeout=180s
./bin/klados up copied --namespace staging --swap "web=klados-nx/web:pr-42" \
  --resource "ledger=StatefulSet/ledger,env.LEDGER=address" --ttl 1h --wait --timeout 180s
assert_contains "$(preview_env copied LEDGER)" "ledger-copied.staging.svc:6379" "address of the copy"
kubectl -n staging exec ledger-copied-0 -- redis-cli SET owner preview
retry 60 sh -c "kubectl -n staging exec ledger-copied-1 -- redis-cli GET owner | grep -qx preview"
ORIGINAL=$(kubectl -n staging exec ledger-1 -- redis-cli GET owner)
if [ -n "${ORIGINAL}" ]; then
  echo "FAIL: the original StatefulSet has data of the preview: ${ORIGINAL}" >&2
  exit 1
fi
./bin/klados down copied --namespace staging --wait --timeout 120s
if kubectl -n staging get pvc -o name | grep copied; then
  echo "FAIL: volumes of the copy still exist after teardown" >&2
  exit 1
fi

echo "==> Nx monorepo + resources E2E suite passed!"
