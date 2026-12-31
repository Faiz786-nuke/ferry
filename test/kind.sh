#!/bin/bash
# Installs the Helm chart in a throwaway cluster and moves a service under load,
# while Ferry itself is upgraded and rolled back. No request may fail.
# Uses its own kubeconfig. KEEP=1 leaves the cluster running.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p test/results
export KUBECONFIG="$PWD/test/results/kubeconfig"
name=ferry-test
kubectl() { docker exec -i $name-control-plane kubectl "$@"; } # the node brings its own
cleanup() {
  code=$?
  set +e
  exec >&2 # the command that failed may have sent its output elsewhere
  if [ $code != 0 ]; then
    echo "FAIL (exit $code)"
    kubectl get pods
    kubectl get events --field-selector type=Warning | tail -15
  fi
  [ -n "${KEEP:-}" ] || kind delete cluster --name $name -q
  exit $code
}
trap cleanup EXIT
step() { echo "[$(date +%T)] $*"; }
db() { echo "postgres://postgres:test-only@$1/postgres?sslmode=disable"; }

step "building images"
docker build -q -t ferry:0.1.0 --build-arg VERSION=0.1.0 . >/dev/null
docker build -q -t ferry:0.1.1 --build-arg VERSION=0.1.1 . >/dev/null
docker build -q -t ferry-examples:demo -f examples/Dockerfile . >/dev/null
docker build -q -t ferry-backup:0.1.0 deploy/backup >/dev/null
step "creating the cluster"
kind delete cluster --name $name -q
kind create cluster --name $name -q --wait 90s --config - <<YAML
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes: [{ role: control-plane, extraPortMappings: [{ containerPort: 30080, hostPort: 18080, listenAddress: 127.0.0.1 }] }]
YAML
for i in ferry:0.1.0 ferry:0.1.1 ferry-examples:demo ferry-backup:0.1.0; do kind load docker-image --name $name $i 2>&1 | grep -i error && exit 1; done
kubectl create configmap schema --from-file=schema.sql=/dev/stdin < examples/schema.sql
kubectl create secret generic ferry-control --from-literal=FERRY_DATABASE_URL="$(db pg-control)"
kubectl create secret generic ferry-databases --from-literal=FERRY_DSN_OLD="$(db pg-old)" --from-literal=FERRY_DSN_NEW="$(db pg-new)"
kubectl apply -f - < test/k8s.yaml >/dev/null
kubectl wait --for=condition=available deploy --all --timeout=120s >/dev/null

step "installing Ferry 0.1.0"
# Small requests, so that everything also fits on a computer with two processors.
key=$(docker run --rm --entrypoint age-keygen ferry-backup:0.1.0 2>/dev/null | sed -n 's/^# public key: //p')
set -- --set control.baseURL=http://localhost:18080 --set control.upstreamAllow='orders-*:*' --set backup.enabled=true --set backup.recipient="$key" --set backup.claim=backups --set control.resources.requests.cpu=25m --set worker.resources.requests.cpu=25m --set proxy.resources.requests.cpu=50m --wait --timeout 150s
helm install f deploy/helm/ferry "$@" >/dev/null
admin() { kubectl exec -q deploy/f-control -- ferry-control "$@"; }
FERRY_PROJECT_ID=$(admin create-project -name test -admin alex@example.com)
operator=$(admin create-token -project test -name alex -role admin -owner alex@example.com)
approver=$(admin create-token -project test -name robin -role admin -owner robin@example.com)
proxy=$(admin create-token -project test -name proxy -role proxy -owner alex@example.com)
export FERRY_PROJECT_ID FERRY_CONTROL_URL=http://127.0.0.1:18080 FERRY_TOKEN=$operator
api() { curl -fsS --retry 20 --retry-delay 1 --retry-all-errors -H "Authorization: Bearer $operator" -H "Content-Type: application/json" "$@"; }
api -X PUT "$FERRY_CONTROL_URL/v1/projects/$FERRY_PROJECT_ID/members" -d '{"email":"robin@example.com","role":"approver"}'
spec=$(sed -e 's/"min_duration": "15s"/"min_duration": "5s"/' -e 's/"step_min_time": "10s"/"step_min_time": "4s"/' demo/migration.json)
id=$(api "$FERRY_CONTROL_URL/v1/projects/$FERRY_PROJECT_ID/migrations" -d "{\"name\":\"orders\",\"spec\":$spec}" | sed -E 's/^\{"id":"([^"]+)".*/\1/')
kubectl create secret generic ferry-proxy --from-literal=FERRY_TOKEN="$proxy"
set -- "$@" --set proxy.enabled=true --set proxy.replicas=2 --set proxy.projectID="$FERRY_PROJECT_ID" --set proxy.migrationID="$id"
helm upgrade f deploy/helm/ferry "$@" >/dev/null

step "sending traffic and starting the move"
kubectl create job load --image=ferry-examples:demo -- load -url http://f-proxy -users 10 -for "${LOAD:-60s}"
kubectl wait --for=condition=ready pod -l job-name=load --timeout=30s >/dev/null
bin/ferry do "$id" start
step "upgrading Ferry to 0.1.1 during the move"
helm upgrade f deploy/helm/ferry "$@" --set image.tag=0.1.1 >/dev/null
step "rolling Ferry back to 0.1.0 during the move"
helm rollback f 2 --wait --timeout 150s >/dev/null
bin/ferry watch "$id" -until ready
bin/ferry do "$id" request_cutover
FERRY_TOKEN=$approver bin/ferry do "$id" approve_cutover
bin/ferry watch "$id" -until observing
kubectl create job --from=cronjob/f-backup backup-now >/dev/null
kubectl wait --for=condition=complete job/backup-now --timeout=60s >/dev/null && step "backup: $(kubectl logs job/backup-now)"
step "waiting for the traffic to end"
for _ in $(seq 150); do
  s=$(kubectl get job load -o jsonpath='{.status.succeeded}{.status.failed}')
  [ -n "$s" ] && break; sleep 1
done
kubectl logs job/load | grep -E "^failed" | head -10 || true
kubectl logs job/load | tail -1
[ "$(kubectl get job load -o jsonpath='{.status.succeeded}')" = 1 ] || { echo FAIL; exit 1; }
echo PASS
