#!/usr/bin/env bash
# Batch UDP calibration for the Docker test runner. Runs the combined
# `downstream --calibrate` helper and `upstream --calibrate` against the TC-52
# stress topology, then exports the UDP profile as pacing.properties and
# worker-recommendation.properties. The Kafka stages use only the batch's
# current settings so the preflight stays short.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"

[[ $# -ge 1 && $# -le 2 ]] || { echo "usage: $0 RESULTS_DIR [BIN_DIR]" >&2; exit 2; }
workers="${CALIBRATION_WORKERS:-2,10,20}"
[[ "$workers" =~ ^[1-9][0-9]*(,[1-9][0-9]*)*$ ]] || {
    echo "CALIBRATION_WORKERS must be comma-separated increasing positive integers" >&2; exit 2;
}
IFS=, read -r -a candidates <<<"$workers"
previous=0
for candidate in "${candidates[@]}"; do
    (( candidate > previous && candidate <= 128 )) || {
        echo "CALIBRATION_WORKERS must be strictly increasing and at most 128" >&2; exit 2;
    }
    previous="$candidate"
done
initial="${candidates[0]}"
for candidate in "${candidates[@]}"; do
    [[ "$candidate" != 10 ]] || initial=10
done
poll="${TC52_KAFKA_POLL_SIZE:-${AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE:-512}}"
batch="${TC52_BATCH_SIZE:-${AIRGAP_DOWNSTREAM_BATCH_SIZE:-512}}"
ack_mode="${AIRGAP_TEST_TCP_ACK_MODE:-64}"
ack_window="${AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT:-256}"
# The confirmed TCP profile may use other poll and batch sizes than plain
# TCP; both stages measure both so neither gets the other's (possibly slow)
# settings forced on it.
ack_poll="${AIRGAP_TEST_ACK_KAFKA_POLL_SIZE:-$poll}"
ack_batch="${AIRGAP_TEST_ACK_BATCH_SIZE:-$batch}"
for value in "$poll" "$batch" "$ack_mode" "$ack_window" "$ack_poll" "$ack_batch"; do
    [[ "$value" =~ ^[1-9][0-9]*$ ]] || { echo "UDP calibration: invalid Kafka setting $value" >&2; exit 2; }
done
polls="$poll"; [[ "$ack_poll" == "$poll" ]] || polls="$poll, $ack_poll"
batches="$batch"; [[ "$ack_batch" == "$batch" ]] || batches="$batch, $ack_batch"

mkdir -p "$1"
results="$(cd "$1" && pwd)"
project="airgap-calibration-$(LC_ALL=C od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"
work="$(mktemp -d "${TMPDIR:-/tmp}/airgap-calibration.XXXXXX")"
export TC52_WORK="$work" TC52_RESULTS="$results" TC52_DURATION=20 TC52_WARMUP=3 TC52_WINDOW=10000
export AIRGAP_TEST_UDP_PACING="" AIRGAP_TEST_NUM_WORKERS=""
compose() { docker compose -p "$project" -f "$HERE/docker-compose.tc52.yml" "$@"; }
started=0
helper=""
cleanup() {
    local rc=$?
    if [[ -n "$helper" ]]; then
        docker logs "$helper" >"$results/downstream-helper.log" 2>&1 || rc=1
        docker rm -f "$helper" >/dev/null 2>&1 || rc=1
    fi
    if (( started )); then
        compose logs --no-color source-kafka target-kafka >"$results/services.log" 2>&1 || rc=1
        compose down -v --remove-orphans >&2 || rc=1
    fi
    rm -f "$work/bin/upstream" "$work/bin/downstream" "$work/downstream.properties" \
        "$work/upstream.properties" "$work/options.json"
    rmdir "$work/bin" "$work" || rc=1
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
chmod 0755 "$work"
mkdir -m 0755 "$work/bin"
rm -f "$results/pacing.properties" "$results/worker-recommendation.properties" "$results/worker-comparison.csv" \
    "$results/calibration.json" "$results/calibration.partial.json"
cd "$ROOT"
if [[ -n "${2:-}" ]]; then
    cp "$2/upstream" "$2/downstream" "$work/bin/"
else
    case "$(docker info --format '{{.Architecture}}')" in
        aarch64|arm64) arch=arm64 ;;
        x86_64|amd64) arch=amd64 ;;
        *) echo "UDP calibration: unsupported Docker architecture" >&2; exit 2 ;;
    esac
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$work/bin/" ./src/cmd/upstream ./src/cmd/downstream
fi

cat >"$work/upstream.properties" <<EOF
id=TC52-US
nic=eth0
targetIP=downstream
targetPort=1234
transport=udp
source=kafka
bootstrapServers=source-kafka:9092
topic=stress
groupID=tc52-calibration
sendingThreads=[{"now":0}]
encryption=false
payloadSize=1400
compressWhenLengthExceeds=0
logLevel=INFO
EOF
source "$HERE/lib/udp-calibration.sh"
airgap_write_stress_downstream_config udp "$batch" "$initial" >"$work/downstream.properties"
cat >"$work/options.json" <<EOF
{
  "topics": ["stress"],
  "kafka": {"pollSizes": [$polls], "batchSizes": [$batches], "ackModes": [$ack_mode], "ackWindows": [$ack_window],
            "repetitions": 1, "warmupSeconds": 1, "durationSeconds": 3, "drainSeconds": 20},
  "udp": {"burstDatagrams": ${TC54_BURST_DATAGRAMS:-32}, "workerCounts": [$workers], "initialWorkers": $initial},
  "control": {"connectTimeoutSeconds": 60, "firstClientTimeoutSeconds": 120}
}
EOF
chmod 0644 "$work"/*.properties "$work/options.json"
cp "$work/upstream.properties" "$work/downstream.properties" "$work/options.json" "$results/"

started=1
compose up -d --wait source-kafka target-kafka
for broker in source-kafka:stress target-kafka:transfer target-kafka:airgap-internal; do
    compose exec -T "${broker%%:*}" kafka-topics --bootstrap-server localhost:9092 --create \
        --topic "${broker#*:}" --partitions 10 --config retention.bytes=104857600 --config segment.bytes=16777216
done
helper="$(compose run -d --no-deps --use-aliases --entrypoint /airgap/bin/downstream downstream \
    --calibrate /airgap/work/downstream.properties --options=/airgap/work/options.json)"
deadline=$((SECONDS + 60))
until docker logs "$helper" 2>&1 | grep -q 'calibration helper listening'; do
    (( SECONDS < deadline )) && [[ "$(docker inspect -f '{{.State.Running}}' "$helper")" == true ]] || {
        docker logs "$helper" >&2 || true
        echo "UDP calibration: downstream calibration helper did not start" >&2; exit 1;
    }
    sleep 1
done
if ! compose run --rm --no-deps -T --entrypoint /airgap/bin/upstream upstream \
    --calibrate /airgap/work/upstream.properties --options=/airgap/work/options.json \
    --output=/airgap/results/calibration.json >"$results/calibration.out" 2>"$results/calibration.log"; then
    cat "$results/calibration.log" >&2
    echo "UDP calibration failed; no recommendation" >&2
    exit 1
fi

values="$(python3 "$HERE/lib/calibration-file.py" load "$results/calibration.json" 1)"
read -r _ udp_batch _ _ _ _ datagrams bytes burst selected <<<"$values"
printf 'udpPacingDatagramsPerSecond=%s\nudpPacingBytesPerSecond=%s\nudpPacingBurstDatagrams=%s\n' \
    "$datagrams" "$bytes" "$burst" >"$results/pacing.properties"
printf 'numWorkers=%s\n' "$selected" >"$results/worker-recommendation.properties"
printf 'workers,datagrams_per_second,achieved_datagrams_per_second,loss_free\n' >"$results/worker-comparison.csv"
pattern='UDP ([0-9]+) workers at ([0-9]+) datagrams/second: achieved ([0-9]+), loss-free (true|false)'
while IFS= read -r line; do
    [[ "$line" =~ $pattern ]] &&
        printf '%s,%s,%s,%s\n' "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}" "${BASH_REMATCH[4]}" \
            >>"$results/worker-comparison.csv"
done <"$results/calibration.log"
airgap_write_stress_downstream_config udp "$udp_batch" "$selected" >"$results/downstream.properties"
echo "UDP calibration: $datagrams datagrams/s, $bytes bytes/s, burst $burst; selected workers=$selected"
