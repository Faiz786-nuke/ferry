#!/bin/bash
# Security scans that need containers. Go's own checks run in `make lint` and `make vuln`.
#   test/security.sh images | config | secrets | web
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p test/results
trivy() { docker run --rm -i -v ferry-trivy:/root/.cache "$@"; }
case "${1:-}" in
images) # known vulnerabilities that have a fix
  for i in ${IMAGES:-ferry:demo ferry-backup:test}; do
    echo "== $i"
    f=$(mktemp "$PWD/test/results/image.XXXX")
    docker save "$i" -o "$f"
    trivy -v "$f:/image.tar:ro" aquasec/trivy:latest image --input /image.tar --quiet --severity HIGH,CRITICAL --ignore-unfixed --exit-code 1 && ok=1 || ok=0
    rm -f "$f"
    [ "$ok" = 1 ] || bad=1
  done
  [ -z "${bad:-}" ] ;;
config) # Dockerfiles and the rendered Helm chart; test/k8s.yaml is only for a throwaway cluster
  trivy -v "$PWD:/src:ro" -w /src aquasec/trivy:latest config --quiet --severity HIGH,CRITICAL --exit-code 1 --skip-dirs '**/node_modules' --skip-dirs test/results --skip-files test/k8s.yaml \
    --helm-set control.baseURL=https://x --helm-set control.upstreamAllow=a:1 --helm-set proxy.enabled=true --helm-set proxy.projectID=p --helm-set proxy.migrationID=m . ;;
secrets)
  docker run --rm -v "$PWD:/src:ro" zricethezav/gitleaks:v8.30.1 dir /src --no-banner --redact --config /src/.gitleaks.toml ;;
web) # needs the demo to be running
  docker run --rm --network ferry-demo_default ghcr.io/zaproxy/zaproxy:stable zap-baseline.py -t http://control:8080/login -m 1 -I ;;
*) sed -n '2,3p' "$0"; exit 2 ;;
esac
