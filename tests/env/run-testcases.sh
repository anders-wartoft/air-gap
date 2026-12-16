#!/usr/bin/env bash
# Run a selection of testcases given as a compact id spec.
#
# Usage:
#   ./run-testcases.sh [options] [<spec>] [-- args for run-testcase.sh]
#
#   --json PATH    write per-case codes/status/duration/reason as JSON
#   --junit PATH   write a JUnit XML report (can be combined with --json)
#   --log-dir DIR  retain per-case logs and live overview.log in DIR
#   --save-calibration [PATH]  calibrate Kafka/UDP and save (default: calibration.json)
#   --load-calibration [PATH]  load edited profiles and skip all calibration
#   --fast         run only TC-3 and TC-9 (normal delivery and deduplication)
# --save-calibration and --load-calibration are mutually exclusive;
# --option=PATH is also supported.
# Fast mode skips all other selected cases, including explicit IDs. It retains
# normal calibration; use --load-calibration to reuse a saved calibration.
# UDP pacing is calibrated once per batch and used as a fallback for UDP
# upstreams. Explicit settings and manifests with TC_UDP_CALIBRATION=0 win.
# Kafka poll/buffer parameters are calibrated first, once per batch, and
# inherited by all application paths. Deliberate testcase env/CLI overrides win.
# Before calibration or testcase execution, all airgap-tc* containers are
# stopped and removed, including retained stacks from other runs.
# Volumes and images are preserved. Do not run batches concurrently.
#   Report paths are relative to the caller's working directory.
#   Reports require Python 3 (standard library only).
#   Exit: 0 = no failed cases (skips allowed), 1 = testcase failure,
#         2 = usage/report/setup error. Per-case codes: 0 pass, -1 skip,
#         positive = testcase exit code. Manual cases are never started.
#
#   <spec> is a comma-separated list where each token is one of:
#       N        single testcase id
#       N-M      inclusive range from N to M
#       N-       inclusive range from N to the highest available id (the
#                trailing '*' is optional: 'N-' and 'N-*' are equivalent)
#       N-*      same as 'N-'
#       -M       inclusive range from the lowest available id to M (the
#                leading '*' is optional: '-M' and '*-M' are equivalent)
#       *-M      same as '-M'
#       *        every available testcase
#
#   <spec> is OPTIONAL: with no spec it defaults to '1-' (all available
#   cases), or '3,9' with --fast.
#
#   Spaces are allowed around commas and dashes. Order of ids in the spec
#   is preserved; duplicates are dropped on first occurrence.
#
#   -l | --long   also include the full verdict block from each testcase in
#                 the final summary (not only PASS/FAIL).
#
#   Each testcase's wall-clock runtime is shown inline (e.g. "TC-9 OK
#   (12s)") and in the chain summary; the total chain runtime is printed
#   on its own line at the very end ("total runtime: Xm YYs (Zs)") — handy
#   for comparing throughput across different machines/hosts.
#
# Examples:
#   ./run-testcases.sh
#   ./run-testcases.sh 1,4-7,9,11,12-
#   ./run-testcases.sh --long 9,11
#   ./run-testcases.sh --fast
#   ./run-testcases.sh '3, 5-8, 11' -- -pause
#   ./run-testcases.sh -l 5-
#   ./run-testcases.sh --log-dir ./logs 1,4-7,9
#   ./run-testcases.sh 1,4-7,9 > test-run.log 2>&1
#   set -o pipefail
#   ./run-testcases.sh 1,4-7,9 2>&1 | tee test-run.log
#
# --log-dir retains tc-1.log, tc-4.log, etc. relative to the caller's
# working directory. overview.log records starts with each manifest's TC_TITLE,
# results and batch totals as they happen; follow it with tail -f DIR/overview.log.
# Existing per-case logs and overview.log are overwritten. Redirection
# saves combined output, including the final summary; tee also displays it.
# TC-49 also retains upstream/downstream logs in a new DIR/tc49.XXXXXX/
# directory, whose path is printed when the testcase starts.
# In Bash, set -o pipefail preserves the runner's failure status with tee.
#
# After every testcase this script runs the compose teardown for all known
# profiles so the next one starts clean (same as run-all-testcases.sh).

set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
CALLER_DIR="$PWD"
cd "$HERE"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/udp-calibration.sh"
source "$HERE/lib/kafka-calibration.sh"

usage() { sed -n '2,/^set -euo pipefail/{ /^set -euo pipefail/d; p; }' "$0"; exit "${1:-1}"; }

LONG=0
FAST=0
JSON_REPORT=""
JUNIT_REPORT=""
RETAIN_LOGDIR=""
SAVE_CALIBRATION=""
LOAD_CALIBRATION=""
POSITIONAL=()
EXTRA_ARGS=()
while (( $# > 0 )); do
    case "$1" in
        -h|--help)   usage 0 ;;
        -l|--long)   LONG=1; shift ;;
        --fast)      FAST=1; shift ;;
        --save-calibration|--load-calibration|--save-calibration=*|--load-calibration=*)
            option="${1%%=*}"
            if [[ "$1" == *=* ]]; then
                path="${1#*=}"
                shift
            else
                path="calibration.json"
                shift
                if (( $# > 0 )) && [[ "$1" != -* && ! "$1" =~ ^[0-9*,[:space:]-]+$ ]]; then
                    path="$1"
                    shift
                fi
            fi
            [[ -n "$path" ]] || { echo "run-testcases: $option requires a nonempty path" >&2; exit 2; }
            [[ "$path" == /* ]] || path="$CALLER_DIR/$path"
            case "$option" in
                --save-calibration) SAVE_CALIBRATION="$path" ;;
                --load-calibration) LOAD_CALIBRATION="$path" ;;
            esac
            ;;
        --json|--junit|--log-dir)
            option="$1"
            if (( $# < 2 )) || [[ -z "$2" || "$2" == --* ]]; then
                echo "run-testcases: $option requires a path" >&2
                exit 2
            fi
            path="$2"
            [[ "$path" == /* ]] || path="$CALLER_DIR/$path"
            case "$option" in
                --json) JSON_REPORT="$path" ;;
                --junit) JUNIT_REPORT="$path" ;;
                --log-dir) RETAIN_LOGDIR="$path" ;;
            esac
            shift 2
            ;;
        --)          shift; EXTRA_ARGS=("$@"); break ;;
        -*)
            echo "run-testcases: unknown option '$1'" >&2
            exit 2
            ;;
        *)           POSITIONAL+=("$1"); shift ;;
    esac
done
if [[ -n "$SAVE_CALIBRATION" && -n "$LOAD_CALIBRATION" ]]; then
    echo "run-testcases: --save-calibration and --load-calibration are mutually exclusive" >&2
    exit 2
fi
if [[ -n "$SAVE_CALIBRATION" || -n "$LOAD_CALIBRATION" ]]; then
    if ! python3 - "$SAVE_CALIBRATION" "$LOAD_CALIBRATION" "$JSON_REPORT" "$JUNIT_REPORT" "$RETAIN_LOGDIR" <<'PY'
from pathlib import Path
import sys

save, load, report, junit, logs = sys.argv[1:]
outputs = {Path(path).resolve() for path in (report, junit) if path}
if logs:
    outputs.add((Path(logs) / "overview.log").resolve())
if any(Path(path).resolve() in outputs for path in (save, load) if path):
    sys.exit(2)
PY
    then
        echo "run-testcases: calibration and report/log paths must differ" >&2
        exit 2
    fi
fi

# With no spec, fast mode selects the smoke cases; normal mode selects all.
if (( ${#POSITIONAL[@]} == 0 )); then
    if (( FAST )); then
        POSITIONAL=("3,9")
    else
        POSITIONAL=("1-")
    fi
fi
if (( ${#POSITIONAL[@]} > 1 )); then
    echo "run-testcases: extra positional args: ${POSITIONAL[*]:1}" >&2
    echo "run-testcases: (did you forget '--' before args forwarded to run-testcase.sh?)" >&2
    exit 2
fi
SPEC="${POSITIONAL[0]}"

# Discover available testcase ids from testcases/NN.env filenames.
available_ids=()
while IFS= read -r f; do
    bn=$(basename "$f" .env)
    available_ids+=("$((10#$bn))")
done < <(ls testcases/[0-9][0-9].env 2>/dev/null | sort)

if (( ${#available_ids[@]} == 0 )); then
    echo "run-testcases: no testcases/NN.env files found" >&2
    exit 2
fi

MIN_ID="${available_ids[0]}"
MAX_ID="${available_ids[$((${#available_ids[@]} - 1))]}"

is_available() {
    local needle="$1" id
    for id in "${available_ids[@]}"; do
        [[ "$id" == "$needle" ]] && return 0
    done
    return 1
}

# Resolve one endpoint of a range. '*' means min or max depending on side.
resolve_endpoint() {
    local tok="$1" side="$2"
    if [[ "$tok" == "*" ]]; then
        case "$side" in
            lo) echo "$MIN_ID" ;;
            hi) echo "$MAX_ID" ;;
        esac
        return 0
    fi
    if ! [[ "$tok" =~ ^[0-9]+$ ]]; then
        echo "run-testcases: invalid id '$tok' in spec" >&2
        exit 2
    fi
    echo "$((10#$tok))"
}

# Expand the spec into an ordered, deduplicated list of ids.
IDS=()
seen=""
IFS=',' read -r -a tokens <<< "$SPEC"
for raw in "${tokens[@]}"; do
    tok="${raw// /}"
    [[ -z "$tok" ]] && continue
    if [[ "$tok" == "*" ]]; then
        lo="$MIN_ID"; hi="$MAX_ID"
    elif [[ "$tok" == *-* ]]; then
        lhs="${tok%%-*}"; rhs="${tok##*-}"
        # The '*' on either side of a range is optional: 'N-' means the
        # same as 'N-*' (to the highest id), and '-M' means the same as
        # '*-M' (from the lowest id) — an empty endpoint defaults to '*'.
        [[ -z "$lhs" ]] && lhs="*"
        [[ -z "$rhs" ]] && rhs="*"
        lo="$(resolve_endpoint "$lhs" lo)"
        hi="$(resolve_endpoint "$rhs" hi)"
        if (( lo > hi )); then
            echo "run-testcases: empty range '$tok' (lo=$lo > hi=$hi)" >&2
            exit 2
        fi
    else
        lo="$(resolve_endpoint "$tok" lo)"
        hi="$lo"
        if ! is_available "$lo"; then
            echo "run-testcases: no manifest for explicitly selected TC-$lo" >&2
            exit 2
        fi
    fi
    for (( id = lo; id <= hi; id++ )); do
        if ! is_available "$id"; then
            continue
        fi
        if [[ ",${seen}," != *",${id},"* ]]; then
            IDS+=("$id")
            seen+="${id},"
        fi
    done
done

if [[ -n "$JSON_REPORT" || -n "$JUNIT_REPORT" ]]; then
    if ! command -v python3 >/dev/null 2>&1; then
        echo "run-testcases: Python 3 is required for JSON/JUnit reports" >&2
        exit 2
    fi
    if [[ -n "$JSON_REPORT" && "$JSON_REPORT" == "$JUNIT_REPORT" ]]; then
        echo "run-testcases: JSON and JUnit reports require different paths" >&2
        exit 2
    fi
    for path in "$JSON_REPORT" "$JUNIT_REPORT"; do
        [[ -n "$path" ]] || continue
        if ! mkdir -p "$(dirname "$path")" || [[ -d "$path" ]] ||
            [[ ! -w "$(dirname "$path")" ]] || { [[ -e "$path" ]] && [[ ! -w "$path" ]]; }; then
            echo "run-testcases: cannot write report: $path" >&2
            exit 2
        fi
    done
fi

if (( ${#IDS[@]} == 0 )); then
    echo "run-testcases: spec '$SPEC' selected no available testcases" >&2
    echo "run-testcases: available ids: ${available_ids[*]}" >&2
    exit 2
fi

printf '─── chain (%d testcase(s)): %s ───\n' "${#IDS[@]}" "${IDS[*]}"
if (( LONG )); then
    printf '─── long summary enabled (per-testcase verdict blocks will be reprinted) ───\n'
fi
if (( FAST )); then
    printf '─── fast mode enabled (only TC-3 and TC-9 run) ───\n'
fi
if (( ${#EXTRA_ARGS[@]} )); then
    printf '─── forwarding to run-testcase.sh: %s ───\n' "${EXTRA_ARGS[*]}"
fi

PROFILE_FLAGS=(
    --profile dual --profile second-cluster
    --profile dedup --profile create --profile resend
    --profile lg-producer --profile lg-sink
)

# Per-run artifacts: one log file per testcase so we can reprint the verdict
# block at the end. Cleaned up on exit (success or failure).
if ! LOGDIR="$(mktemp -d -t airgap-chain.XXXXXX)"; then
    echo "run-testcases: cannot create temporary results directory" >&2
    exit 2
fi
cleanup() { rm -rf "$LOGDIR"; }
trap cleanup EXIT
RESULT_ROWS="$LOGDIR/results.tsv"
: > "$RESULT_ROWS"
CASE_LOGDIR="$LOGDIR"
OVERVIEW_LOG=""
if [[ -n "$RETAIN_LOGDIR" ]]; then
    if ! mkdir -p "$RETAIN_LOGDIR"; then
        echo "run-testcases: cannot create log directory: $RETAIN_LOGDIR" >&2
        exit 2
    fi
    CASE_LOGDIR="$RETAIN_LOGDIR"
    export AIRGAP_TEST_LOG_DIR="$RETAIN_LOGDIR"
    OVERVIEW_LOG="$CASE_LOGDIR/overview.log"
    if ! printf '%s\n' "--- batch started: ${IDS[*]} ---" > "$OVERVIEW_LOG"; then
        echo "run-testcases: cannot initialize overview log: $OVERVIEW_LOG" >&2
        exit 2
    fi
    echo "runner: live overview: $OVERVIEW_LOG"
fi

overview() {
    [[ -n "$OVERVIEW_LOG" ]] || return 0
    if ! printf '%s\n' "$@" >> "$OVERVIEW_LOG"; then
        echo "run-testcases: cannot write overview log: $OVERVIEW_LOG" >&2
        exit 2
    fi
}

# Did the caller forward -pause? If so we leave the stack up after the final
# testcase (same semantics run-testcase.sh gives for a single run).
pause_forwarded=0
for a in ${EXTRA_ARGS[@]+"${EXTRA_ARGS[@]}"}; do
    case "$a" in -pause|--pause|-p) pause_forwarded=1 ;; esac
done

# Status map: testcase id to PASS | FAIL | SKIP.
PASS=()
FAIL=()
SKIP=()
STATUS=()
declare_status() {
    local id="$1" verdict="$2"
    STATUS[$id]="$verdict"
}
read_status() {
    local id="$1"
    printf '%s' "${STATUS[$id]:-?}"
}

# Duration map: testcase id to elapsed seconds.
DURATION=()
declare_duration() {
    local id="$1" seconds="$2"
    DURATION[$id]="$seconds"
}
read_duration() {
    local id="$1"
    printf '%s' "${DURATION[$id]:-0}"
}

# Format a whole-second duration as e.g. "3m07s" or "42s" — used for both
# the per-testcase and total chain runtimes so numbers are easy to read
# and compare across machines/runs at a glance.
format_duration() {
    local total="$1" m s
    m=$(( total / 60 ))
    s=$(( total % 60 ))
    if (( m > 0 )); then
        printf '%dm%02ds' "$m" "$s"
    else
        printf '%ds' "$s"
    fi
}

CHAIN_START_EPOCH="$(date +%s)"

# A testcase is chain-safe if its manifest declares TC_RUNNER,
# LG_PRODUCER_CONFIG, or AUTO_EXIT_SERVICE. A standalone runner owns its
# verdict/cleanup; the other options tell run-testcase.sh to orchestrate on a
# specific container and tear down when that container exits. Without one
# of them the runner falls through to `exec docker compose up` (foreground,
# no termination), which would hang the chain. Returns 0 (true) if TC-$id
# can auto-exit, 1 (false) otherwise.
tc_has_auto_exit() {
    local id="$1"
    local manifest="testcases/$(printf '%02d' "$id").env"
    [[ -f "$manifest" ]] || return 1
    # Source the manifest in a subshell so its variables don't leak into
    # the chain's own environment.
    (
        set +u
        # shellcheck disable=SC1090
        . "$manifest"
        [[ -z "${TC_MANUAL_REASON-}" ]] || return 1
        [[ -n "${TC_RUNNER-}" ]] || [[ -n "${LG_PRODUCER_CONFIG-}" ]] || [[ -n "${AUTO_EXIT_SERVICE-}" ]]
    )
}

tc_is_fast_case() {
    case "$1" in
        3|9) return 0 ;;
        *) return 1 ;;
    esac
}

tc_should_run() {
    tc_has_auto_exit "$1" || return 1
    (( FAST == 0 )) || tc_is_fast_case "$1"
}

tc_skip_reason() {
    local manifest="testcases/$(printf '%02d' "$1").env"
    if (( FAST )) && tc_has_auto_exit "$1" && ! tc_is_fast_case "$1"; then
        printf '%s' "Skipped in --fast mode (not a smoke testcase)"
        return
    fi
    (
        . "$manifest"
        printf '%s' "${TC_MANUAL_REASON:-No automated completion/verdict configured; run interactively}"
    )
}

tc_title() (
    unset TC_TITLE
    source "testcases/$(printf '%02d' "$1").env" || return
    printf '%s' "${TC_TITLE:-}"
)

tc_is_standalone() {
    local manifest="testcases/$(printf '%02d' "$1").env"
    (
        # shellcheck disable=SC1090
        . "$manifest"
        [[ -n "${TC_RUNNER-}" ]]
    )
}

tc_uses_calibrated_pacing() (
    unset TC_UDP_CALIBRATION
    source "testcases/$(printf '%02d' "$1").env"
    [[ "${TC_UDP_CALIBRATION:-1}" != 0 ]]
)

tc_covers_path() (
    local id="$1" path="$2" item mode
    unset TC_OVERVIEW_PATHS
    source "testcases/$(printf '%02d' "$id").env"
    for item in ${TC_OVERVIEW_PATHS:-}; do
        [[ "$item" == "$path" ]] || continue
        if [[ "$id" == 52 && ( "$path" == tcp || "$path" == udp ) ]]; then
            if [[ "${TC52_PACING_COMPARISON:-0}" == 1 ]]; then
                [[ "$path" == udp ]] && return 0
                return 1
            fi
            read -r -a modes <<< "${TC52_PROTOCOLS:-udp tcp tls}"
            for mode in "${modes[@]}"; do
                [[ "$mode" == "$path" || ( "$mode" == tls && "$path" == tcp ) ]] && return 0
            done
            return 1
        fi
        return 0
    done
    return 1
)

print_case_overview() {
    local id="$1" color="$2" status duration emoji label path diagram base status_color suffix
    local green='' red='' white='' reset='' first=1 located
    if [[ "$color" == color ]]; then
        green=$'\033[0;32m' red=$'\033[0;31m' white=$'\033[0;37m' reset=$'\033[0m'
    fi
    status="$(read_status "$id")"
    duration="$(format_duration "$(read_duration "$id")")"
    case "$status" in
        PASS) emoji="✅"; status_color="$green" ;;
        FAIL) emoji="❌"; status_color="$red" ;;
        SKIP) emoji="🤔"; status_color="$white" ;;
        *)    emoji="❔"; status_color="$white" ;;
    esac
    printf -v label 'testcase %-3s' "$id"
    for path in tcp udp create resend_udp tcp_source tcp_sink udp_receiver tcp_adapter other; do
        tc_covers_path "$id" "$path" || continue
        base="$status_color"
        case "$path" in
            tcp) diagram='[Kafka] -> [upstream] -> TCP -> [downstream] -> [Kafka]' ;;
            udp) diagram='[Kafka] -> [upstream] -> UDP -> [downstream] -> [Kafka]' ;;
            create) diagram='[Kafka gaps] -> [create] -> [File]' ;;
            resend_udp) diagram='[File] + [Kafka] -> [resend] -> UDP -> [downstream] -> [Kafka]' ;;
            tcp_source) diagram='[source] -> [upstream] -> TCP -> [downstream] -> [target]' ;;
            tcp_sink) diagram='[Kafka] -> [upstream] -> TCP -> [test receiver]' ;;
            udp_receiver) diagram='[UDP test sender] -> UDP -> [downstream] -> [Kafka]' ;;
            tcp_adapter) diagram='[upstream TCP adapter] -> TCP -> [downstream TCP adapter]' ;;
            other) diagram='[Other component and configuration checks]' ;;
        esac
        located=0
        if [[ "$status" == FAIL && "$path" == udp && "$id" == 3 ]] &&
            grep -Fxq 'AIRGAP_PATH_GAP udp upstream_to_downstream' "$CASE_LOGDIR/tc-${id}.log"; then
            located=1
            base="$white"
            diagram="${diagram/UDP -> \[downstream\]/UDP ${red}-X${base} [downstream]}"
        fi
        if [[ "$status" == SKIP ]]; then
            suffix=" (SKIP)"
        elif (( located )); then
            suffix=" (${red}FAIL${base}, $duration)"
        else
            suffix=" ($status, $duration)"
        fi
        if (( first )); then
            printf '%s %s%s%s ' "$emoji" "$white" "$label" "$reset"
            first=0
        else
            printf '%16s' ''
        fi
        printf '%s%s%s%s\n' "$base" "$diagram" "$suffix" "$reset"
    done
    if (( first )); then
        suffix=" ($status, $duration)"
        [[ "$status" != SKIP ]] || suffix=" (SKIP)"
        printf '%s %s%s%s %s[No applicable flow]%s%s\n' \
            "$emoji" "$white" "$label" "$reset" "$status_color" "$suffix" "$reset"
    fi
}

overview_case() {
    [[ -n "$OVERVIEW_LOG" ]] || return 0
    if ! print_case_overview "$1" plain >> "$OVERVIEW_LOG"; then
        echo "run-testcases: cannot write overview log: $OVERVIEW_LOG" >&2
        exit 2
    fi
}

unset AIRGAP_TEST_UDP_PACING AIRGAP_TEST_NUM_WORKERS AIRGAP_TEST_KAFKA_POLL_SIZE AIRGAP_TEST_KAFKA_BATCH_SIZE
unset AIRGAP_TEST_ACK_KAFKA_POLL_SIZE AIRGAP_TEST_ACK_BATCH_SIZE AIRGAP_TEST_TCP_ACK_MODE AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT
require_udp=0
for id in "${IDS[@]}"; do
    tc_should_run "$id" || continue
    if tc_uses_calibrated_pacing "$id"; then require_udp=1; fi
done
if [[ -n "$LOAD_CALIBRATION" ]]; then
    if ! airgap_load_calibration_file "$LOAD_CALIBRATION" "$require_udp"; then
        echo "run-testcases: invalid calibration file; no containers removed or testcases started" >&2
        exit 2
    fi
fi
if [[ -n "$SAVE_CALIBRATION" ]]; then
    if ! mkdir -p "$(dirname "$SAVE_CALIBRATION")" ||
        [[ -d "$SAVE_CALIBRATION" || ! -w "$(dirname "$SAVE_CALIBRATION")" ]]; then
        echo "run-testcases: cannot save calibration to path: $SAVE_CALIBRATION" >&2
        exit 2
    fi
fi

for id in "${IDS[@]}"; do
    [[ -n "$SAVE_CALIBRATION" ]] || tc_should_run "$id" || continue
    echo "runner: stopping and removing all airgap-tc* containers before the batch"
    overview "  Container cleanup: stopping and removing all airgap-tc* containers"
    if ! containers="$(docker ps -a --filter 'name=^/airgap-tc' --format '{{.ID}} {{.Names}}')"; then
        echo "run-testcases: container cleanup failed while listing containers; no testcases started" >&2
        exit 2
    fi
    container_ids=()
    while read -r container_id container_name; do
        case "$container_name" in
            airgap-tc*) container_ids+=("$container_id") ;;
        esac
    done <<< "$containers"
    if (( ${#container_ids[@]} )); then
        if ! docker stop --timeout 30 "${container_ids[@]}" ||
            ! docker rm "${container_ids[@]}"; then
            echo "run-testcases: container cleanup failed; no testcases started" >&2
            exit 2
        fi
    fi
    overview "  Container cleanup: ready (${#container_ids[@]} containers removed)"
    break
done

for id in "${IDS[@]}"; do
    [[ -n "$SAVE_CALIBRATION" ]] || tc_should_run "$id" || continue
    if [[ -z "$LOAD_CALIBRATION" ]]; then
        calibration_dir="$CASE_LOGDIR/kafka-calibration"
        mkdir -p "$calibration_dir"
        calibration_run="$(mktemp -d "$calibration_dir/run.XXXXXX")"
        message="Kafka calibration: running once before the batch"
        echo "$message"
        overview "  $message"
        calibration_start_epoch="$(date +%s)"
        if ! bash "$HERE/calibrate-test-kafka.sh" "$calibration_run/results" 2>&1 | tee "$calibration_dir/preflight.log" ||
            ! airgap_load_kafka_calibration "$calibration_run/results" ||
            ! airgap_load_ack_calibration "$calibration_run/results"; then
            echo "run-testcases: Kafka calibration failed; no testcases started" >&2
            overview "  Kafka calibration: FAILED; see kafka-calibration/preflight.log"
            exit 2
        fi
        export AIRGAP_CALIBRATION_MACHINES_FILE="$calibration_run/results/machines.json"
        calibration_elapsed=$(( $(date +%s) - calibration_start_epoch ))
        message="Kafka calibration: completed in $(format_duration "$calibration_elapsed") (${calibration_elapsed}s)"
        echo "$message"
        overview "  $message"
        overview "  Kafka calibration results: $calibration_run/results"
    else
        message="Kafka calibration: loaded $LOAD_CALIBRATION (all calibration skipped)"
        echo "$message"
        overview "  $message"
    fi
    message="Kafka calibration: selected upstream kafkaChannelBufferSize=$AIRGAP_TEST_KAFKA_POLL_SIZE; downstream batchSize=$AIRGAP_TEST_KAFKA_BATCH_SIZE"
    echo "$message"
    overview "  $message"
    message="Kafka calibration: batch defaults upstream kafkaChannelBufferSize=$AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE; downstream batchSize=$AIRGAP_DOWNSTREAM_BATCH_SIZE (explicit testcase env/CLI overrides win)"
    echo "$message"
    overview "  $message"
    message="Confirmed TCP profile: kafkaChannelBufferSize=$AIRGAP_TEST_ACK_KAFKA_POLL_SIZE; batchSize=$AIRGAP_TEST_ACK_BATCH_SIZE; tcpAckMode=$AIRGAP_TEST_TCP_ACK_MODE; maxInFlight=$AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT (ACK comparison only)"
    echo "$message"
    overview "  $message"
    break
done
for id in "${IDS[@]}"; do
    if [[ -n "$SAVE_CALIBRATION" ]] || { tc_should_run "$id" && tc_uses_calibrated_pacing "$id"; }; then
        if [[ -n "$LOAD_CALIBRATION" ]]; then
            message="UDP calibration: loaded ($AIRGAP_TEST_UDP_PACING datagrams/s,bytes/s,burst; $AIRGAP_TEST_NUM_WORKERS workers)"
            echo "$message"
            overview "  $message"
            break
        fi
        calibration_dir="$CASE_LOGDIR/udp-calibration"
        echo "runner: calibrating UDP pacing once before the batch"
        overview "  UDP calibration: running"
        mkdir -p "$calibration_dir"
        calibration_start_epoch="$(date +%s)"
        if ! bash "$HERE/calibrate-test-udp.sh" "$calibration_dir" >"$calibration_dir/preflight.log" 2>&1 ||
            ! airgap_load_udp_calibration "$calibration_dir/pacing.properties" ||
            ! airgap_load_udp_workers "$calibration_dir/worker-recommendation.properties"; then
            echo "run-testcases: UDP calibration failed; no testcases started" >&2
            tail -n 40 "$calibration_dir/preflight.log" >&2
            overview "  UDP calibration: FAILED; see udp-calibration/preflight.log"
            exit 2
        fi
        calibration_elapsed=$(( $(date +%s) - calibration_start_epoch ))
        message="UDP calibration: completed in $(format_duration "$calibration_elapsed") (${calibration_elapsed}s)"
        echo "$message"
        overview "  $message"
        cat "$calibration_dir/pacing.properties"
        echo "UDP calibration: selected $AIRGAP_TEST_NUM_WORKERS workers"
        overview "  UDP calibration: ready ($AIRGAP_TEST_UDP_PACING datagrams/s,bytes/s,burst; $AIRGAP_TEST_NUM_WORKERS workers)"
        break
    fi
done
if [[ -n "$SAVE_CALIBRATION" ]]; then
    if ! python3 "$HERE/lib/calibration-file.py" save "$SAVE_CALIBRATION"; then
        echo "run-testcases: failed to save calibration; no testcases started" >&2
        exit 2
    fi
    echo "Calibration saved: $SAVE_CALIBRATION"
    overview "  Calibration saved: $SAVE_CALIBRATION"
fi

for id in "${IDS[@]}"; do
    echo
    echo "========================================================"
    echo "  running testcase $id"
    echo "========================================================"
    title="$(tc_title "$id")"
    caption="testcase $id"
    [[ -z "$title" ]] || caption+=" $title"
    if ! tc_should_run "$id"; then
        overview "─── $caption - SKIP ───"
        reason="$(tc_skip_reason "$id")"
        echo "runner: testcase $id skipped: $reason" >&2
        if (( FAST )) && tc_has_auto_exit "$id" && ! tc_is_fast_case "$id"; then
            echo "runner: run it without --fast or individually with ./run-testcase.sh $id." >&2
        else
            echo "runner: skipping. Run it interactively with ./run-testcase.sh $id." >&2
        fi
        SKIP+=("$id")
        declare_status "$id" SKIP
        declare_duration "$id" 0
        printf '%s\t%s\t%s\t%s\n' "$id" -1 0 "$reason" >> "$RESULT_ROWS"
        overview_case "$id"
        overview "  reason: $reason"
        continue
    fi
    overview "─── $caption - RUNNING ───"
    LOG="$CASE_LOGDIR/tc-${id}.log"
    airgap_init_test "$id"
    case_pacing="${AIRGAP_TEST_UDP_PACING:-}"
    if ! tc_uses_calibrated_pacing "$id"; then
        case_pacing=""
    fi
    tc_start_epoch="$(date +%s)"
    set +e
    if [[ "$id" == 16 ]]; then
        AIRGAP_TEST_UDP_PACING="$case_pacing" TC16_BATCH_MODE=1 ./run-testcase.sh "$id" ${EXTRA_ARGS[@]+"${EXTRA_ARGS[@]}"} 2>&1 | tee "$LOG"
    elif (( ${#EXTRA_ARGS[@]} )); then
        AIRGAP_TEST_UDP_PACING="$case_pacing" ./run-testcase.sh "$id" "${EXTRA_ARGS[@]}" 2>&1 | tee "$LOG"
    else
        AIRGAP_TEST_UDP_PACING="$case_pacing" ./run-testcase.sh "$id" 2>&1 | tee "$LOG"
    fi
    pipeline_status=("${PIPESTATUS[@]}")
    rc="${pipeline_status[0]}"
    set -e
    if (( pipeline_status[1] != 0 )); then
        echo "run-testcases: failed to capture log: $LOG" >&2
        exit 2
    fi
    tc_elapsed=$(( $(date +%s) - tc_start_epoch ))
    declare_duration "$id" "$tc_elapsed"
    printf '%s\t%s\t%s\t\n' "$id" "$rc" "$tc_elapsed" >> "$RESULT_ROWS"
    if (( rc == 0 )); then
        echo "[chain] TC-$id OK ($(format_duration "$tc_elapsed"))"
        PASS+=("$id")
        declare_status "$id" PASS
        overview_case "$id"
    else
        echo "[chain] TC-$id FAILED (exit $rc) ($(format_duration "$tc_elapsed"))" >&2
        FAIL+=("$id")
        declare_status "$id" FAIL
        overview_case "$id"
        overview "  exit code: $rc; log: tc-${id}.log"
    fi
    # Belt-and-braces teardown: run-testcase.sh already tears down on exit
    # unless -pause was requested, but if the user forwarded -pause we skip
    # this so the stack remains for inspection.
    if (( pause_forwarded == 0 )) && ! tc_is_standalone "$id"; then
        docker compose "${PROFILE_FLAGS[@]}" down -v --remove-orphans \
            >/dev/null 2>&1 || true
    fi
done

# Extract the verdict block for one testcase from its captured log.
# The block starts with "─── testcase <id> verdict ───" and continues while
# subsequent lines are indented with two spaces (the "  key : value" rows
# printed by run-testcase.sh). Writes nothing if no verdict was produced
# (e.g. the testcase aborted before the lg-producer / lg-sink summary).
print_verdict_block() {
    local id="$1" log="$2"
    awk -v id="$id" '
        show == 1 {
            if ($0 ~ /^  /) { print; next }
            exit
        }
        $0 ~ ("^─── testcase " id " verdict ───$") { print; show = 1; next }
    ' "$log"
}

print_throughput_table() {
    local id="$1" title="$2" header="$3" expected_rows="$4" table
    [[ "$(read_status "$id")" == PASS ]] || return 0
    if ! table="$(awk -v header="$header" -v expected_rows="$expected_rows" '
        index($0, header) == 1 { show = 1 }
        show {
            if ($0 !~ /^\|/) exit
            print
            rows++
        }
        END { if (rows != expected_rows) exit 1 }
    ' "$CASE_LOGDIR/tc-${id}.log")"; then
        echo "run-testcases: missing or incomplete TC-$id throughput table: $CASE_LOGDIR/tc-${id}.log" >&2
        return 1
    fi
    printf '\n%s\n%s\n' "$title" "$table"
}

print_tc60_udp_performance() {
    local status rows row marker profile eps latency missing drops extra
    status="$(read_status 60)"
    [[ "$status" == PASS ]] || return 0
    rows="$(awk -F'|' '
        $1 == "TC60_UDP_PERF" {
            if (NF != 6 || ($2 != "fixed" && $2 != "calibrated") || seen[$2]++) invalid = 1
            count++
            print
        }
        END { if (invalid || count != 2) exit 1 }
    ' \
        "$CASE_LOGDIR/tc-60.log")" || {
        echo "run-testcases: missing, duplicate or invalid TC-60 UDP performance profiles: $CASE_LOGDIR/tc-60.log" >&2
        return 1
    }
    if [[ "$(read_status 54)" != PASS ]]; then
        printf '\nUDP authenticated/encrypted throughput (TC-60)\n'
        printf '| UDP pacing | Delivered EPS | p99 latency (ms) | Missing records | Socket drops (datagrams) |\n'
        printf '|---|---:|---:|---:|---:|\n'
    fi
    while IFS= read -r row; do
        IFS='|' read -r marker profile eps latency missing drops extra <<<"$row"
        if [[ "$marker" != TC60_UDP_PERF || -n "$extra" ||
            ! "$eps" =~ ^[0-9][0-9,]*$ || ! "$latency" =~ ^[0-9][0-9,]*$ ||
            ! "$missing" =~ ^[0-9][0-9,]*$ || ! "$drops" =~ ^[0-9][0-9,]*$ ]]; then
            echo "run-testcases: invalid TC-60 UDP performance result: $row" >&2
            return 1
        fi
        printf '| On (%s + authenticated + encrypted, TC-60) | %s | %s | %s | %s |\n' \
            "$profile" \
            "$eps" "$latency" "$missing" "$drops"
    done <<< "$rows"
}

print_tc65_udp_performance() {
    local rows row marker profile eps latency missing drops extra label
    [[ "$(read_status 65)" == PASS ]] || return 0
    rows="$(awk -F'|' '
        $1 == "TC65_UDP_PERF" {
            if (NF != 6 || ($2 != "encryption-only" && $2 != "authenticated") || seen[$2]++) invalid = 1
            count++
            print
        }
        END { if (invalid || count != 2) exit 1 }
    ' "$CASE_LOGDIR/tc-65.log")" || {
        echo "run-testcases: missing, duplicate or invalid TC-65 UDP performance profiles: $CASE_LOGDIR/tc-65.log" >&2
        return 1
    }
    if [[ "$(read_status 54)" != PASS && "$(read_status 60)" != PASS ]]; then
        printf '\nExperimental hybrid UDP throughput (TC-65)\n'
        printf '| UDP pacing | Delivered EPS | p99 latency (ms) | Missing records | Socket drops (datagrams) |\n'
        printf '|---|---:|---:|---:|---:|\n'
    fi
    while IFS= read -r row; do
        IFS='|' read -r marker profile eps latency missing drops extra <<<"$row"
        if [[ "$marker" != TC65_UDP_PERF || -n "$extra" ||
            ! "$eps" =~ ^[0-9][0-9,]*$ || ! "$latency" =~ ^[0-9][0-9,]*$ ||
            ! "$missing" =~ ^[0-9][0-9,]*$ || ! "$drops" =~ ^[0-9][0-9,]*$ ]]; then
            echo "run-testcases: invalid TC-65 UDP performance result: $row" >&2
            return 1
        fi
        label="calibrated + encrypted"
        [[ "$profile" != authenticated ]] || label="calibrated + authenticated + encrypted"
        printf '| On (%s, hybrid experimental, TC-65) | %s | %s | %s | %s |\n' \
            "$label" "$eps" "$latency" "$missing" "$drops"
    done <<< "$rows"
}

print_chain_summary() {
    local color="$1" id status block
    echo "─── chain summary ───"
    echo "  Testcase outcomes, not per-path diagnoses; -X marks an observed gap, not a proven cause."
    for id in "${IDS[@]}"; do
        status="$(read_status "$id")"
        print_case_overview "$id" "$color"
        if [[ "$status" == "SKIP" ]]; then
            echo "  ($(tc_skip_reason "$id"))"
            continue
        fi
        if (( LONG )) || [[ "$status" == "FAIL" ]]; then
            block="$(print_verdict_block "$id" "$CASE_LOGDIR/tc-${id}.log")"
            if [[ -n "$block" ]]; then
                printf '%s\n' "$block"
            else
                echo "  (no verdict block captured — see run-testcase.sh output above)"
            fi
            if [[ "$status" == "FAIL" && -n "$RETAIN_LOGDIR" ]]; then
                echo "  log: $CASE_LOGDIR/tc-${id}.log"
            fi
            echo
        fi
    done
    echo
    echo "  passed  (${#PASS[@]}): ${PASS[*]:-(none)}"
    echo "  failed  (${#FAIL[@]}): ${FAIL[*]:-(none)}"
    echo "  skipped (${#SKIP[@]}): ${SKIP[*]:-(none)}"
}

echo
overview_color=plain
if [[ -z "${NO_COLOR-}" ]] &&
   { [[ "${FORCE_COLOR:-0}" == 1 ]] || [[ "${TERM:-}" != dumb ]]; }; then
    overview_color=color
fi
print_chain_summary "$overview_color"
if [[ -n "$OVERVIEW_LOG" ]] && ! print_chain_summary plain >> "$OVERVIEW_LOG"; then
    echo "run-testcases: cannot write overview log: $OVERVIEW_LOG" >&2
    exit 2
fi
CHAIN_ELAPSED=$(( $(date +%s) - CHAIN_START_EPOCH ))
echo "  total runtime: $(format_duration "$CHAIN_ELAPSED") (${CHAIN_ELAPSED}s)"
if [[ -n "$JSON_REPORT" || -n "$JUNIT_REPORT" ]]; then
    if ! python3 "$HERE/lib/chain-report.py" "$RESULT_ROWS" "$CASE_LOGDIR" \
        "$JSON_REPORT" "$JUNIT_REPORT"; then
        echo "run-testcases: failed to write results report" >&2
        exit 2
    fi
fi
overview "--- batch complete: ${#PASS[@]} passed, ${#FAIL[@]} failed, ${#SKIP[@]} skipped ---" \
    "  total runtime: $(format_duration "$CHAIN_ELAPSED") (${CHAIN_ELAPSED}s)"
if (( ${#FAIL[@]} )); then
    exit 1
fi
if ! throughput_tables="$(
    print_throughput_table 59 "TCP throughput (TC-59)" "| TCP ACK mode |" 4 &&
    print_throughput_table 66 "Hybrid TLS + ML-DSA mutual authentication throughput (TC-66)" "| TCP ACK mode |" 4 &&
    print_throughput_table 54 "UDP pacing comparison (TC-54, with an injected downstream stall)" "| UDP pacing |" 5 &&
    print_tc60_udp_performance &&
    print_tc65_udp_performance
)"; then
    exit 2
fi
echo "chain OK"
if [[ -n "$throughput_tables" ]]; then
    printf '%s\n' "$throughput_tables"
    overview "$throughput_tables"
fi
