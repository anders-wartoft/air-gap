#!/usr/bin/env bash
# TC-62: combined upstream/downstream calibration (legacy TCP, confirmed TCP,
# then UDP with an end-to-end check) against a real Kafka broker.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/report.sh"
[[ "${TC_PAUSE:-0}" != 1 ]] || { echo "TC-62 does not support -pause" >&2; exit 2; }
airgap_init_test 62
mkdir -p "$HERE/tmp"
WORK="$(mktemp -d "$HERE/tmp/tc62.XXXXXX")"
chmod 0755 "$WORK"
mkdir -m 0755 "$WORK/bin"
export TC_WORK="$WORK"
compose() {
    docker compose -p "$PROJECT" -f "$HERE/docker-compose.tc62.yml" "$@"
}
cleanup() {
    local rc=$?
    trap - EXIT
    if (( rc != 0 )); then
        compose logs --no-color >"$WORK/docker.log" 2>&1 || true
        echo "TC-62 failure artifacts retained at $WORK" >&2
    fi
    compose down -v --remove-orphans >/dev/null 2>&1 || rc=1
    if (( rc == 0 )); then
        rm -f "$WORK/bin/upstream" "$WORK/bin/downstream" \
            "$WORK/calibration.test"
        rmdir "$WORK/bin" "$WORK" || rc=1
    fi
    report_summary "TC-62 combined calibration" "$rc" || true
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
for cmd in upstream downstream; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$WORK/bin/$cmd" "./src/cmd/$cmd"
done
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$WORK/calibration.test" ./tests/env/lib/calibrationdocker
compose run --rm -T tests
