#!/bin/sh
# Runs inside the container started by `make ci`: copies the working tree
# (mounted read-only at /src) and runs the same steps, in the same order, as
# .github/workflows/test.yml. Keep the two in step.
set -eu
# mo's own git polling can leave a lock file that vanishes mid-copy (24).
rsync -a --exclude /.bin --exclude /mo --exclude '*.lock' /src/ /home/runner/work/unky-mo/ || [ $? -eq 24 ]
cd /home/runner/work/unky-mo
git config --global --add safe.directory '*'
git config --global user.email ci@example.com
git config --global user.name ci

step() { printf '\n== %s\n' "$1"; }
step gofmt;                   make fmt-check
step "go vet";                go vet ./...
step "go test (unit)";        go test -race -coverprofile=coverage.out ./...
step "go test (scanner scaling, no -race)"; go test -run 'TestScannersLinear' ./internal/review/
step "go test (integration)"; go test -tags integration ./internal/tmux/... ./internal/integration/...
step "go test (expectfail — informational)"; go test -tags expectfail ./... || true
step "mocks up-to-date";      make mocks >/dev/null
git diff --exit-code -- '*mock_*.go' || { echo "generated mocks are stale — run 'make mocks' and commit"; exit 1; }
step "all CI steps passed"
