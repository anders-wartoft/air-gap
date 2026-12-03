#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/report.sh"
case_id="${TC_ACK_TESTCASE:-57}"
case "$case_id" in
    57) broker=kafka; title="Kafka-confirmed TCP acknowledgements" ;;
    58) broker=target-kafka; title="Source-separated TCP ACL and outage recovery" ;;
    *) echo "Unsupported ACK testcase: $case_id" >&2; exit 2 ;;
esac
[[ "${TC_PAUSE:-0}" != 1 ]] || { echo "TC-$case_id does not support -pause" >&2; exit 2; }
airgap_init_test "$case_id"
mkdir -p "$HERE/tmp"
WORK="$(mktemp -d "$HERE/tmp/tc$case_id.XXXXXX")"
chmod 0755 "$WORK"
mkdir -m 0755 "$WORK/bin"
export TC_WORK="$WORK"
compose() {
    docker compose -p "$PROJECT" -f "$HERE/docker-compose.tc$case_id.yml" "$@"
}
cleanup() {
    local rc=$?
    trap - EXIT
    if (( rc != 0 )); then
        compose logs --no-color >"$WORK/docker.log" 2>&1 || true
        echo "TC-$case_id failure artifacts retained at $WORK" >&2
    fi
    if [[ -f "$WORK/pause.done" && ! -f "$WORK/resume.done" ]]; then
        compose unpause "$broker" >/dev/null 2>&1 || rc=1
    fi
    compose down -v --remove-orphans >/dev/null 2>&1 || rc=1
    if [[ -n "${TEST_PID:-}" ]] && kill -0 "$TEST_PID" 2>/dev/null; then
        kill "$TEST_PID"
        wait "$TEST_PID" || true
    fi
    if (( rc == 0 )); then
        rm -f "$WORK/bin/upstream" "$WORK/bin/downstream" "$WORK/ack.test" \
            "$WORK/pause.request" "$WORK/pause.done" "$WORK/resume.request" "$WORK/resume.done"
        rmdir "$WORK/bin" "$WORK" || rc=1
    fi
    report_summary "TC-$case_id $title" "$rc" || true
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
for role in upstream downstream; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$WORK/bin/$role" "./src/cmd/$role"
done
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$WORK/ack.test" ./tests/env/lib/tcpack
compose run --rm -T tests &
TEST_PID=$!
while kill -0 "$TEST_PID" 2>/dev/null; do
    if [[ -f "$WORK/pause.request" && ! -f "$WORK/pause.done" ]]; then
        compose pause "$broker"
        : >"$WORK/pause.done"
    fi
    if [[ -f "$WORK/resume.request" && ! -f "$WORK/resume.done" ]]; then
        compose unpause "$broker"
        : >"$WORK/resume.done"
    fi
    sleep 0.05
done
wait "$TEST_PID"
