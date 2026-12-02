#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/udp-calibration.sh"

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

mkdir -p "$1"
results="$(cd "$1" && pwd)"
project="airgap-calibration-$(LC_ALL=C od -An -N6 -tx1 /dev/urandom | tr -d ' \n')"
work="$(mktemp -d "${TMPDIR:-/tmp}/airgap-calibration.XXXXXX")"
export TC52_WORK="$work" TC52_RESULTS="$results" TC52_DURATION=20 TC52_WARMUP=3 TC52_WINDOW=10000
export AIRGAP_TEST_UDP_PACING=""
export AIRGAP_TEST_NUM_WORKERS=""
compose() { docker compose -p "$project" -f "$HERE/docker-compose.tc52.yml" "$@"; }
started=0
cleanup() {
    local rc=$?
    if (( started )); then
        compose logs --no-color downstream target-kafka >"$results/services.log" 2>&1 || rc=1
        compose down -v --remove-orphans >&2 || rc=1
    fi
    rm -f "$work/bin/upstream" "$work/bin/downstream" "$work/downstream.properties"
    rmdir "$work/bin" "$work" || rc=1
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
chmod 0755 "$work"
mkdir -m 0755 "$work/bin"
rm -f "$results/pacing.properties" "$results/worker-recommendation.properties" "$results/worker-comparison.csv"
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
started=1
compose up -d --wait target-kafka
for topic in transfer airgap-internal airgap-calibration-tests; do
    compose exec -T target-kafka kafka-topics --bootstrap-server localhost:9092 --create \
        --topic "$topic" --partitions 10 --config retention.bytes=104857600 --config segment.bytes=16777216
done
printf 'workers,measured_datagrams_per_second,sent_records,verified_records\n' >"$results/worker-comparison.csv"
best_rate=0
best_worker=""
for candidate in normal "${candidates[@]}"; do
    if [[ "$candidate" == 10 ]]; then
        confirmation=""
        while IFS= read -r line; do
            if [[ "$line" == "calibration: cap="* ]]; then
                confirmation="$line"
            fi
        done <"$results/calibration-normal.log"
        pattern='^calibration: cap=([1-9][0-9]*) datagrams/s measured=(0|[1-9][0-9]*) datagrams/s sent=(0|[1-9][0-9]*) verified=(0|[1-9][0-9]*)$'
        [[ "$confirmation" =~ $pattern ]] && (( BASH_REMATCH[1] == rate && BASH_REMATCH[3] > 0 && BASH_REMATCH[3] == BASH_REMATCH[4] )) || {
            echo "UDP calibration: missing valid 10-worker confirmation trial" >&2; exit 1;
        }
        printf 'measuredDatagramsPerSecond=%s\nsentRecords=%s\nverifiedRecords=%s\n' \
            "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}" "${BASH_REMATCH[4]}" >"$results/calibration-10.out"
        cp "$results/calibration-normal.log" "$results/calibration-10.log"
        cp "$results/downstream-normal.log" "$results/downstream-10.log"
        cp "$results/downstream-normal.properties" "$results/downstream-10.properties"
        echo "UDP calibration: reused the initial 10-worker confirmation trial"
    else
        trial_workers="$candidate"
        [[ "$trial_workers" != normal ]] || trial_workers=10
        airgap_write_stress_downstream_config udp "${TC52_BATCH_SIZE:-${AIRGAP_DOWNSTREAM_BATCH_SIZE:-512}}" "$trial_workers" >"$work/downstream.properties"
        cp "$work/downstream.properties" "$results/downstream-$candidate.properties"
        compose up -d --no-deps --force-recreate downstream
        deadline=$((SECONDS + 90))
        while true; do
            compose logs --no-color downstream >"$results/downstream-$candidate.log"
            count="$(grep -c 'UDP socket [0-9][0-9]*: SO_RCVBUF requested=' "$results/downstream-$candidate.log" || true)"
            [[ "$count" == 1 ]] && break
            (( SECONDS < deadline )) || { echo "UDP calibration: downstream did not become ready for workers=$candidate" >&2; exit 1; }
            sleep 1
        done
        args=(--calibrate --address=downstream:1234 --nic=eth0 --brokers=target-kafka:9092
            --topic=airgap-calibration-tests)
        if [[ "$candidate" == normal ]]; then
            args+=(--burst="${TC54_BURST_DATAGRAMS:-32}")
        else
            args+=(--measure-pacing="$AIRGAP_TEST_UDP_PACING")
        fi
        if ! compose run --rm --no-deps -T --entrypoint /airgap/bin/upstream upstream \
            "${args[@]}" >"$results/calibration-$candidate.out" 2>"$results/calibration-$candidate.log"; then
            cat "$results/calibration-$candidate.log" >&2
            echo "UDP calibration failed for workers=$candidate; no recommendation" >&2
            exit 1
        fi
    fi
    if [[ "$candidate" == normal ]]; then
        airgap_load_udp_calibration "$results/calibration-normal.out"
        IFS=, read -r rate _ <<<"$AIRGAP_TEST_UDP_PACING"
        continue
    fi
    measurement="$(cat "$results/calibration-$candidate.out")"
    pattern='^measuredDatagramsPerSecond=(0|[1-9][0-9]*)'$'\n''sentRecords=(0|[1-9][0-9]*)'$'\n''verifiedRecords=(0|[1-9][0-9]*)$'
    [[ "$measurement" =~ $pattern ]] || {
        echo "UDP calibration: invalid throughput measurement for workers=$candidate" >&2; exit 1;
    }
    measured="${BASH_REMATCH[1]}" sent="${BASH_REMATCH[2]}" verified="${BASH_REMATCH[3]}"
    (( verified <= sent )) || { echo "UDP calibration: invalid verified count for workers=$candidate" >&2; exit 1; }
    (( measured <= rate )) || measured="$rate"
    printf '%s,%s,%s,%s\n' "$candidate" "$measured" "$sent" "$verified" >>"$results/worker-comparison.csv"
    if (( sent == 0 || sent != verified )); then
        echo "UDP calibration: workers=$candidate did not deliver all records ($verified/$sent)" >&2
    elif (( measured > best_rate )); then
        best_rate="$measured"
        best_worker="$candidate"
    fi
done
[[ -n "$best_worker" ]] || { echo "UDP calibration: no worker count delivered all records; no recommendation" >&2; exit 1; }
cp "$results/calibration-normal.out" "$results/calibration.out"
cp "$results/calibration-normal.log" "$results/calibration.log"
cp "$results/downstream-$best_worker.log" "$results/downstream-ready.log"
cp "$results/downstream-$best_worker.properties" "$results/downstream.properties"
cp "$results/calibration.out" "$results/pacing.properties"
printf 'numWorkers=%s\n' "$best_worker" >"$results/worker-recommendation.properties"
echo "UDP calibration: best tested workers=$best_worker at $best_rate loss-free datagrams/s (ties favor fewer workers)"
