#!/bin/sh
# Runs the end-to-end scenarios: a short one first, then all of them in parallel.
cd "$(dirname "$0")/.." || exit 1
mkdir -p test/results
export FERRY_TEST_REQUIRED=1
show() { grep -E "^ *(--- |ok|FAIL|panic)|RESULT|ended in|rolled back|timed out|failed (reads|writes):|wrong answers|was (confirmed|stored)|e2e_test.go.*( ms |proxy)" "$1" | cut -c1-500 | head -80; }
if ! go test -tags e2e -count=1 -run 'TestCodeOnlyMove' -v ./test/e2e > test/results/smoke.log 2>&1; then show test/results/smoke.log; exit 1; fi
go test -tags e2e -count=1 -parallel "${PARALLEL:-6}" -v ./test/e2e > test/results/e2e.log 2>&1; code=$?
show test/results/e2e.log
exit $code
