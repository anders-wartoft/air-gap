#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
[[ $# -ge 1 && $# -le 2 ]] || { echo "usage: $0 RESULTS_DIR [BIN_DIR]" >&2; exit 2; }
upstream="${KAFKA_CALIBRATION_UPSTREAM:-4,32,128,512}"
downstream="${KAFKA_CALIBRATION_DOWNSTREAM:-32,128,512}"
repeats="${KAFKA_CALIBRATION_REPEATS:-2}"
duration="${KAFKA_CALIBRATION_DURATION:-10}"
warmup="${KAFKA_CALIBRATION_WARMUP:-3}"
validate_candidates() {
    local values="$1" maximum="$2" previous=0 candidate
    [[ "$values" =~ ^[1-9][0-9]*(,[1-9][0-9]*)*$ ]] || return 1
    local candidates
    IFS=, read -r -a candidates <<<"$values"
    (( ${#candidates[@]} <= 6 )) || return 1
    for candidate in "${candidates[@]}"; do
        (( ${#candidate} <= 5 && candidate > previous && candidate <= maximum )) || return 1
        previous="$candidate"
    done
}
if ! validate_candidates "$upstream" 65536 || ! validate_candidates "$downstream" 512; then
    echo "Kafka calibration: candidates must be up to six increasing positive integers; upstream <=65536, downstream <=512" >&2
    exit 2
fi
[[ "$repeats" =~ ^[1-5]$ && "$duration" =~ ^[1-9][0-9]?$ && "$warmup" =~ ^[0-9]$ ]] || {
    echo "Kafka calibration: repeats must be 1..5, duration 1..99 seconds, warmup 0..9 seconds" >&2; exit 2;
}
[[ ! -e "$1" ]] || { echo "Kafka calibration: use a fresh results directory: $1" >&2; exit 2; }
mkdir -p "$1"
results="$(cd "$1" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/airgap-kafka-calibration.XXXXXX")"
cleanup() {
    local rc=$?
    rm -f "$work/upstream" "$work/downstream" "$work/airgap-load"
    rmdir "$work" || rc=1
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
case "$(docker info --format '{{.Architecture}}')" in
    aarch64|arm64) arch=arm64 ;;
    x86_64|amd64) arch=amd64 ;;
    *) echo "Kafka calibration: unsupported Docker architecture" >&2; exit 2 ;;
esac
cd "$ROOT"
if [[ -n "${2:-}" ]]; then
    cp "$2/upstream" "$2/downstream" "$work/"
else
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$work/" ./src/cmd/upstream ./src/cmd/downstream
fi
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$work/airgap-load" ./tests/env/lib/loadgen
IFS=, read -r -a upstream_candidates <<<"$upstream"
IFS=, read -r -a downstream_candidates <<<"$downstream"
# Rotate candidate order between repetitions to reduce fixed-order warm-cache bias.
for (( repetition=1; repetition<=repeats; repetition++ )); do
    for (( u=0; u<${#upstream_candidates[@]}; u++ )); do
        poll="${upstream_candidates[$(( (u + repetition - 1) % ${#upstream_candidates[@]} ))]}"
        for (( d=0; d<${#downstream_candidates[@]}; d++ )); do
            batch="${downstream_candidates[$(( (d + repetition - 1) % ${#downstream_candidates[@]} ))]}"
            trial="$results/u$poll-d$batch-r$repetition"
            [[ ! -e "$trial" ]] || { echo "Kafka calibration: trial already exists: $trial; use a fresh results directory" >&2; exit 2; }
            mkdir "$trial"
            echo "Kafka calibration: upstream=$poll downstream=$batch repetition=$repetition/$repeats"
            if ! AIRGAP_TEST_LOG_DIR="$trial" TC52_BIN_DIR="$work" TC52_LOAD_BIN="$work/airgap-load" \
                TC52_PROTOCOLS=tcp TC52_PACING_COMPARISON=0 TC52_KAFKA_POLL_SIZE="$poll" \
                TC52_BATCH_SIZE="$batch" TC52_DURATION="$duration" TC52_WARMUP="$warmup" \
                AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="$poll" AIRGAP_DOWNSTREAM_BATCH_SIZE="$batch" \
                AIRGAP_TEST_UDP_PACING="" AIRGAP_TEST_NUM_WORKERS="" \
                bash "$HERE/tc52-kafka-transport-stress-test.sh" >"$trial/run.log" 2>&1; then
                tail -n 40 "$trial/run.log" >&2
                echo "Kafka calibration: trial failed; no recommendation. Evidence: $trial" >&2
                exit 1
            fi
        done
    done
done
python3 "$HERE/lib/kafka-calibration.py" "$results" "$upstream" "$downstream" "$repeats" "$duration"
