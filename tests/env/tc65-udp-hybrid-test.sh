#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/report.sh"
source "$HERE/lib/kafka-calibration.sh"
[[ "${TC_PAUSE:-0}" != 1 ]] || { echo "TC-65 does not support -pause" >&2; exit 2; }
airgap_init_test 65
mkdir -p "$HERE/tmp"
WORK="$(mktemp -d "$HERE/tmp/tc65.XXXXXX")"
chmod 0755 "$WORK"
mkdir -m 0755 "$WORK/bin"
LOG_BASE="${AIRGAP_TEST_LOG_DIR:-$HERE/tmp}"
mkdir -p "$LOG_BASE"
LOG_BASE="$(cd "$LOG_BASE" && pwd)"
RESULTS="$(mktemp -d "$LOG_BASE/tc65-results.XXXXXX")"
chmod 0755 "$RESULTS"
export TC_WORK="$WORK" TC60_RESULTS="$RESULTS"
compose() {
    docker compose -p "$PROJECT" -f "$HERE/docker-compose.tc60.yml" "$@"
}
cleanup() {
    local rc=$?
    trap - EXIT
    if (( rc != 0 )); then
        compose logs --no-color >"$WORK/docker.log" 2>&1 || true
        echo "TC-65 failure artifacts retained at $WORK" >&2
    fi
    compose down -v --remove-orphans >/dev/null 2>&1 || rc=1
    if (( rc == 0 )); then
        rm -f "$WORK/bin/upstream" "$WORK/bin/downstream" "$WORK/bin/resend" \
            "$WORK/bin/airgap-cert-subject" "$WORK/bin/airgap-load" "$WORK/udpauth.test"
        rmdir "$WORK/bin" "$WORK" || rc=1
    fi
    report_summary "TC-65 Experimental hybrid UDP" "$rc" || true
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
for cmd in upstream downstream resend airgap-cert-subject; do
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$WORK/bin/$cmd" "./src/cmd/$cmd"
done
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$WORK/bin/airgap-load" ./tests/env/lib/loadgen
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$WORK/udpauth.test" ./tests/env/lib/udpauthdocker
if [[ -z "${AIRGAP_TEST_UDP_PACING:-}" ]]; then
    echo "TC-65: running shared UDP calibration (standalone invocation)"
    if ! bash "$HERE/calibrate-test-udp.sh" "$RESULTS/udp-calibration" "$WORK/bin" \
        >"$RESULTS/calibration-preflight.log" 2>&1; then
        cat "$RESULTS/calibration-preflight.log" >&2
        echo "TC-65: UDP calibration failed; no calibrated hybrid benchmark" >&2
        exit 1
    fi
    airgap_load_calibration_file "$RESULTS/udp-calibration/calibration.json" 1
fi
echo "TC-65: hybrid UDP benchmark results: $RESULTS"
compose run --rm -T tests -test.run '^TestExperimentalHybrid(Process.*|UDPThroughput)$'
