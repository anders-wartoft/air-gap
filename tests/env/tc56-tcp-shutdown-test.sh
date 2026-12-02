#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/report.sh"
[[ "${TC_PAUSE:-0}" != 1 ]] || { echo "TC-56 does not support -pause" >&2; exit 2; }
airgap_init_test 56
mkdir -p "$HERE/tmp"
WORK="$(mktemp -d "$HERE/tmp/tc56.XXXXXX")"
chmod 0755 "$WORK"
mkdir -m 0755 "$WORK/bin"
export TC_WORK="$WORK"
compose() {
    docker compose -p "$PROJECT" -f "$HERE/docker-compose.tc56.yml" "$@"
}
cleanup() {
    local rc=$?
    trap - EXIT
    if (( rc != 0 )); then
        compose logs --no-color >"$WORK/docker.log" 2>&1 || true
        echo "TC-56 failure artifacts retained at $WORK" >&2
    fi
    compose down -v --remove-orphans >/dev/null 2>&1 || rc=1
    if [[ -n "${TEST_PID:-}" ]] && kill -0 "$TEST_PID" 2>/dev/null; then
        kill "$TEST_PID"
        wait "$TEST_PID" || true
    fi
    if (( rc == 0 )); then
        rm -f "$WORK/bin/upstream" "$WORK/bin/downstream" "$WORK/shutdown.test" \
            "$WORK/pause.request" "$WORK/pause.done" "$WORK/resume.request" "$WORK/resume.done"
        rmdir "$WORK/bin" "$WORK" || rc=1
    fi
    report_summary "TC-56 graceful TCP shutdown" "$rc" || true
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$ROOT"
case "$(docker info --format '{{.Architecture}}')" in
    aarch64|arm64) arch=arm64 ;;
    x86_64|amd64) arch=amd64 ;;
    *) echo "Unsupported Docker architecture" >&2; exit 2 ;;
esac
if [[ -n "${TC56_BIN_DIR:-}" ]]; then
    cp "$TC56_BIN_DIR/upstream" "$TC56_BIN_DIR/downstream" "$WORK/bin/"
else
    for role in upstream downstream; do
        CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$WORK/bin/$role" "./src/cmd/$role"
    done
fi
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$WORK/shutdown.test" ./tests/env/lib/tcpshutdown
compose run --rm -T tests &
TEST_PID=$!
while kill -0 "$TEST_PID" 2>/dev/null; do
    if [[ -f "$WORK/pause.request" && ! -f "$WORK/pause.done" ]]; then
        compose pause kafka
        : >"$WORK/pause.done"
    fi
    if [[ -f "$WORK/resume.request" && ! -f "$WORK/resume.done" ]]; then
        compose unpause kafka
        : >"$WORK/resume.done"
    fi
    sleep 0.05
done
wait "$TEST_PID"
