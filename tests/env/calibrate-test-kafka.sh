#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/kafka-calibration.sh"
[[ $# -ge 1 && $# -le 2 ]] || { echo "usage: $0 RESULTS_DIR [BIN_DIR]" >&2; exit 2; }
upstream="${KAFKA_CALIBRATION_UPSTREAM:-4,32,128,512}"
downstream="${KAFKA_CALIBRATION_DOWNSTREAM:-32,128,512}"
repeats="${KAFKA_CALIBRATION_REPEATS:-2}"
duration="${KAFKA_CALIBRATION_DURATION:-10}"
warmup="${KAFKA_CALIBRATION_WARMUP:-3}"
ack_modes="${KAFKA_CALIBRATION_ACK_MODES:-32,128}"
if [[ -n "${KAFKA_CALIBRATION_ACK_WINDOWS+set}" && -n "${KAFKA_CALIBRATION_ACK_WINDOW+set}" ]]; then
    echo "Kafka calibration: KAFKA_CALIBRATION_ACK_WINDOWS and KAFKA_CALIBRATION_ACK_WINDOW are mutually exclusive" >&2
    exit 2
fi
ack_windows="${KAFKA_CALIBRATION_ACK_WINDOWS-${KAFKA_CALIBRATION_ACK_WINDOW-256,512,1024,4096}}"
if [[ -n "${KAFKA_CALIBRATION_ACK_WINDOW+set}" && "$ack_windows" == *,* ]]; then
    echo "Kafka calibration: KAFKA_CALIBRATION_ACK_WINDOW requires one window; use KAFKA_CALIBRATION_ACK_WINDOWS for a sweep" >&2
    exit 2
fi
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
if ! validate_candidates "$upstream" 65536 || ! validate_candidates "$downstream" 512 ||
    ! validate_candidates "$ack_modes" 65535 || ! validate_candidates "$ack_windows" 65535; then
    echo "Kafka calibration: up to six increasing positive candidates; upstream <=65536, downstream <=512, ACK modes/window <=65535" >&2
    exit 2
fi
[[ "$repeats" =~ ^[1-5]$ && "$duration" =~ ^[1-9][0-9]?$ && "$warmup" =~ ^[0-9]$ ]] || {
    echo "Kafka calibration: repeats must be 1..5, duration 1..99 seconds, warmup 0..9 seconds" >&2; exit 2;
}
[[ ! -e "$1" ]] || { echo "Kafka calibration: use a fresh results directory: $1" >&2; exit 2; }
mkdir -p "$1"
results="$(cd "$1" && pwd)"
mkdir "$results/legacy" "$results/confirmed"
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
IFS=, read -r -a ack_candidates <<<"$ack_modes"
IFS=, read -r -a window_candidates <<<"$ack_windows"
completed_trials=0
total_trials=$(( repeats * ${#upstream_candidates[@]} * ${#downstream_candidates[@]} * (1 + ${#ack_candidates[@]} * ${#window_candidates[@]}) ))
calibration_progress() {
    local tenths=$(( completed_trials * 1000 / total_trials ))
    printf '%d,%d%% Kafka calibration complete' "$(( tenths / 10 ))" "$(( tenths % 10 ))"
}
# Rotate candidate order between repetitions to reduce fixed-order warm-cache bias.
for (( repetition=1; repetition<=repeats; repetition++ )); do
    for (( u=0; u<${#upstream_candidates[@]}; u++ )); do
        poll="${upstream_candidates[$(( (u + repetition - 1) % ${#upstream_candidates[@]} ))]}"
        for (( d=0; d<${#downstream_candidates[@]}; d++ )); do
            batch="${downstream_candidates[$(( (d + repetition - 1) % ${#downstream_candidates[@]} ))]}"
            trial="$results/legacy/u$poll-d$batch-r$repetition"
            [[ ! -e "$trial" ]] || { echo "Kafka calibration: trial already exists: $trial; use a fresh results directory" >&2; exit 2; }
            mkdir "$trial"
            echo "Kafka calibration: upstream=$poll downstream=$batch repetition=$repetition/$repeats $(calibration_progress)"
            if ! AIRGAP_TEST_LOG_DIR="$trial" TC52_BIN_DIR="$work" TC52_LOAD_BIN="$work/airgap-load" \
                TC52_MACHINE_METADATA_FILE="$results/machines.json" \
                TC52_PROTOCOLS=tcp TC52_TCP_ACK_MODE=0 TC52_TCP_ACK_MAX_IN_FLIGHT=256 \
                TC52_ACK_COMPARISON=0 TC52_PACING_COMPARISON=0 TC52_KAFKA_POLL_SIZE="$poll" \
                TC52_BATCH_SIZE="$batch" TC52_DURATION="$duration" TC52_WARMUP="$warmup" \
                AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="$poll" AIRGAP_DOWNSTREAM_BATCH_SIZE="$batch" \
                AIRGAP_TEST_UDP_PACING="" AIRGAP_TEST_NUM_WORKERS="" \
                bash "$HERE/tc52-kafka-transport-stress-test.sh" >"$trial/run.log" 2>&1; then
                tail -n 40 "$trial/run.log" >&2
                echo "Kafka calibration: trial failed; no recommendation. Evidence: $trial" >&2
                exit 1
            fi
            completed_trials=$(( completed_trials + 1 ))
        done
    done
done
python3 "$HERE/lib/kafka-calibration.py" "$results/legacy" "$upstream" "$downstream" "$repeats" "$duration"
for (( repetition=1; repetition<=repeats; repetition++ )); do
    for (( u=0; u<${#upstream_candidates[@]}; u++ )); do
        poll="${upstream_candidates[$(( (u + repetition - 1) % ${#upstream_candidates[@]} ))]}"
        for (( d=0; d<${#downstream_candidates[@]}; d++ )); do
            batch="${downstream_candidates[$(( (d + repetition - 1) % ${#downstream_candidates[@]} ))]}"
            for (( a=0; a<${#ack_candidates[@]}; a++ )); do
                ack="${ack_candidates[$(( (a + repetition - 1) % ${#ack_candidates[@]} ))]}"
                for (( w=0; w<${#window_candidates[@]}; w++ )); do
                    ack_window="${window_candidates[$(( (w + repetition - 1) % ${#window_candidates[@]} ))]}"
                    trial="$results/confirmed/a$ack-u$poll-d$batch-w$ack_window-r$repetition"
                    mkdir "$trial"
                    echo "Confirmed TCP calibration: upstream=$poll downstream=$batch tcpAckMode=$ack window=$ack_window repetition=$repetition/$repeats $(calibration_progress)"
                    if ! AIRGAP_TEST_LOG_DIR="$trial" TC52_BIN_DIR="$work" TC52_LOAD_BIN="$work/airgap-load" \
                        TC52_MACHINE_METADATA_FILE="$results/machines.json" \
                        TC52_PROTOCOLS=tcp TC52_TCP_ACK_MODE="$ack" TC52_TCP_ACK_MAX_IN_FLIGHT="$ack_window" \
                        TC52_ACK_COMPARISON=0 TC52_PACING_COMPARISON=0 TC52_KAFKA_POLL_SIZE="$poll" \
                        TC52_BATCH_SIZE="$batch" TC52_DURATION="$duration" TC52_WARMUP="$warmup" \
                        AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="$poll" AIRGAP_DOWNSTREAM_BATCH_SIZE="$batch" \
                        AIRGAP_TEST_UDP_PACING="" AIRGAP_TEST_NUM_WORKERS="" \
                        bash "$HERE/tc52-kafka-transport-stress-test.sh" >"$trial/run.log" 2>&1; then
                        tail -n 40 "$trial/run.log" >&2
                        echo "Confirmed TCP calibration: trial failed; no complete recommendation. Evidence: $trial" >&2
                        exit 1
                    fi
                    completed_trials=$(( completed_trials + 1 ))
                done
            done
        done
    done
done
python3 "$HERE/lib/kafka-calibration.py" --ack "$results/confirmed" "$upstream" "$downstream" "$ack_modes" "$repeats" "$duration" "$ack_windows"
cp "$results/legacy/upstream.properties" "$results/legacy/downstream.properties" "$results/legacy/batch-comparison.csv" "$results/"
cp "$results/confirmed/confirmed.properties" "$results/confirmed/ack-comparison.csv" "$results/"
unset AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE AIRGAP_DOWNSTREAM_BATCH_SIZE AIRGAP_TEST_UDP_PACING AIRGAP_TEST_NUM_WORKERS
airgap_load_kafka_calibration "$results"
airgap_load_ack_calibration "$results"
AIRGAP_CALIBRATION_MACHINES_FILE="$results/machines.json" \
    python3 "$HERE/lib/calibration-file.py" save "$results/calibration.json"
echo "Kafka calibration: $(calibration_progress)"
