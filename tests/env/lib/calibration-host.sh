#!/usr/bin/env bash
set -euo pipefail
umask 077
HERE="$(cd "$(dirname "$0")/.." && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
role="$1"
shift
usage() {
    cat <<EOF
Usage: start-$role.sh [--work-dir DIR] [start options] [start|stop|status|logs|exec|kafka] [COMMAND...]

start (default)  Build current binaries and start Kafka plus an idle tools container.
stop             Stop this stack only; preserve all configuration, results and Kafka data.
status           Show this stack's containers.
logs             Show the last 100 lines of Kafka/tools logs.
exec COMMAND...  Run a command in the tools container (interactive when attached to a terminal).
kafka COMMAND... Run Kafka CLI tools in the broker container.

Start options:
  --data-dir DIR       Dedicated Kafka data directory (default: WORK_DIR/kafka-data).
  --bind-address IP   IPv4 host bind address (default: 0.0.0.0).
  --port PORT         UDP and TCP transport port on host and container (default: 1234).
  --control-port PORT Calibration TCP control port (default: 1236).

Default WORK_DIR: $HERE/tmp/calibration-$role
Only use trusted test networks. Published transport/control ports have no firewall
rules installed by this script. Kafka is private at kafka:9092 inside this stack.
EOF
}
work="$HERE/tmp/calibration-$role"
data=""
bind=0.0.0.0
port=1234
control=1236
action=start
start_options=0
while (( $# )); do
    case "$1" in
        --help|-h) usage; exit 0 ;;
        --work-dir|--data-dir|--bind-address|--port|--control-port)
            (( $# >= 2 )) && [[ -n "$2" ]] || { echo "$1 requires a value" >&2; exit 2; }
            case "$1" in
                --work-dir) work="$2" ;;
                --data-dir) data="$2"; start_options=1 ;;
                --bind-address) bind="$2"; start_options=1 ;;
                --port) port="$2"; start_options=1 ;;
                --control-port) control="$2"; start_options=1 ;;
            esac
            shift 2 ;;
        start|stop|status|logs|exec|kafka) action="$1"; shift; break ;;
        *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
    esac
done
if [[ "$action" != start && "$start_options" == 1 ]]; then
    echo "Port, bind and data-directory options apply only to start; other actions use the saved settings." >&2
    exit 2
fi
case "$action" in
    exec|kafka) (( $# )) || { echo "$action requires a command" >&2; exit 2; } ;;
    *) (( $# == 0 )) || { echo "Unexpected arguments for $action" >&2; exit 2; } ;;
esac
for value in "$port" "$control"; do
    [[ "$value" =~ ^[1-9][0-9]{0,4}$ ]] && (( value <= 65535 )) || {
        echo "Ports must be integers in 1..65535" >&2; exit 2;
    }
done
[[ "$port" != "$control" ]] || { echo "Transport and control ports must differ" >&2; exit 2; }
[[ "$bind" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
    echo "--bind-address must be an IPv4 address" >&2; exit 2;
}
IFS=. read -r -a octets <<<"$bind"
for value in "${octets[@]}"; do
    (( ${#value} <= 3 )) && (( 10#$value <= 255 )) || {
        echo "--bind-address must be an IPv4 address" >&2; exit 2;
    }
done
if [[ "$action" == start ]]; then
    mkdir -p "$work"
fi
[[ -d "$work" ]] || { echo "No saved stack at $work; run start first." >&2; exit 2; }
work="$(cd "$work" && pwd -P)"
case "$work" in
    /|"$HOME"|"$ROOT") echo "--work-dir must be a dedicated calibration directory" >&2; exit 2 ;;
esac
if [[ -f "$work/role" && "$(cat "$work/role")" != "$role" ]]; then
    echo "This work directory belongs to another role; use separate upstream/downstream work directories." >&2
    exit 2
fi
project="airgap-stage-$role-$(printf '%s' "$work" | cksum | awk '{print $1}')"
settings="$work/compose.env"
compose() {
    docker compose --env-file "$settings" -p "$project" -f "$HERE/docker-compose.calibration-host.yml" "$@"
}
command -v docker >/dev/null || { echo "Docker CLI is required" >&2; exit 127; }
docker info >/dev/null || { echo "Container engine is unavailable" >&2; exit 1; }
docker compose version >/dev/null
if [[ "$action" != start ]]; then
    [[ -f "$settings" ]] || { echo "No saved stack settings at $settings" >&2; exit 2; }
    case "$action" in
        stop) compose down --remove-orphans ;;
        status) compose ps -a ;;
        logs) compose logs --tail 100 kafka tools ;;
        exec)
            if [[ -t 0 && -t 1 ]]; then compose exec tools "$@"
            else compose exec -T tools "$@"; fi ;;
        kafka) compose exec -T kafka "$@" ;;
    esac
    exit
fi
command -v go >/dev/null || { echo "Go is required to build the latest local source" >&2; exit 127; }
if [[ -f "$settings" ]]; then
    running="$(compose ps --status running -q tools)"
    if [[ -n "$running" ]]; then
        echo "Tools are already running. Stop this stack before rebuilding, to avoid interrupting calibration." >&2
        exit 2
    fi
fi
data="${data:-$work/kafka-data}"
mkdir -p "$data"
data="$(cd "$data" && pwd -P)"
case "$data/" in
    /|"$HOME/"|"$ROOT/"|"$work/"|"$work/bin/"|"$work/work/"|"$work/work/"*)
        echo "--data-dir must be a dedicated Kafka directory, not $data" >&2; exit 2 ;;
esac
if [[ "$work/" == "$data/"* ]]; then
    echo "--data-dir must not contain the work directory" >&2
    exit 2
fi
mkdir -p "$work/bin" "$work/work/config" "$work/work/results" "$work/work/certs"
case "$(docker info --format '{{.Architecture}}')" in
    aarch64|arm64) arch=arm64 ;;
    x86_64|amd64) arch=amd64 ;;
    *) echo "Unsupported Docker architecture" >&2; exit 2 ;;
esac
build="$(mktemp -d "$work/build.XXXXXX")"
cleanup() {
    rm -f "$build/upstream" "$build/downstream" "$build/resend" "$build/create" \
        "$build/airgap-configure" "$build/airgap-cert-subject"
    rmdir "$build"
}
trap cleanup EXIT
(
    cd "$ROOT"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$build/" \
        ./src/cmd/upstream ./src/cmd/downstream ./src/cmd/resend ./src/cmd/create \
        ./src/cmd/airgap-configure ./src/cmd/airgap-cert-subject
)
for binary in upstream downstream resend create airgap-configure airgap-cert-subject; do
    mv "$build/$binary" "$work/bin/$binary"
done
printf '%s\n' "$role" >"$work/role"
write_env() {
    local value="$2" char
    [[ "$value" != *$'\n'* && "$value" != *$'\r'* ]] || { echo "Settings must be single-line values" >&2; return 2; }
    printf "%s='" "$1"
    while [[ -n "$value" ]]; do
        char="${value:0:1}"
        value="${value:1}"
        [[ "$char" != "'" ]] || printf '\\'
        printf '%s' "$char"
    done
    printf "'\n"
}
{
    write_env AIRGAP_STAGE_KAFKA_IMAGE "$KAFKA_IMAGE"
    if [[ "$role" == upstream ]]; then image="$UPSTREAM_BASE_IMAGE"; else image="$DOWNSTREAM_BASE_IMAGE"; fi
    write_env AIRGAP_STAGE_IMAGE "$image"
    write_env AIRGAP_STAGE_UID "$(id -u)"
    write_env AIRGAP_STAGE_GID "$(id -g)"
    write_env AIRGAP_STAGE_WORK_DIR "$work"
    write_env AIRGAP_STAGE_DATA_DIR "$data"
    write_env AIRGAP_STAGE_BIND "$bind"
    write_env AIRGAP_STAGE_PORT "$port"
    write_env AIRGAP_STAGE_CONTROL_PORT "$control"
} >"$settings"
for component in upstream downstream; do
    if ! compgen -G "$work/work/config/$component-*.properties" >/dev/null &&
       ! compgen -G "$work/work/config/$component-*.env" >/dev/null; then
        {
            printf 'id=calibration-%s\ntransport=udp\nnic=eth0\ntargetPort=%s\nbootstrapServers=kafka:9092\ntopic=transfer\n' "$component" "$port"
            if [[ "$component" == upstream ]]; then
                printf 'source=kafka\ngroupID=calibration-upstream\n'
            else
                printf 'target=kafka\ntargetIP=0.0.0.0\ninternalTopic=airgap-internal\n'
            fi
        } >"$work/work/config/$component-1.properties"
    fi
done
available="$(df -Pk "$data" | awk 'END {print $4}')"
if (( available < 30 * 1024 * 1024 )); then
    echo "WARNING: Kafka data filesystem has less than 30 GiB free. Retention is not a hard disk quota." >&2
fi
echo "Starting $role tools and Kafka. Kafka directory ownership is set to UID/GID 1000:1000."
compose up -d --wait --wait-timeout 240 kafka tools
for topic in transfer airgap-internal; do
    compose exec -T kafka kafka-topics --bootstrap-server kafka:9092 --create --if-not-exists \
        --topic "$topic" --partitions 10 --replication-factor 1
done
rc=0
readiness="$(compose exec -T tools /airgap/bin/airgap-cert-subject 2>&1)" || rc=$?
[[ "$rc" == 2 ]] || {
    printf 'Tools container failed executable readiness check (exit %s): %s\n' "$rc" "$readiness" >&2
    exit 1
}
cat <<EOF
Ready: $project
Host files: $work/work
Kafka data: $data
Kafka bootstrap inside tools: kafka:9092 (plaintext, not published)
UDP/TCP transport: $bind:$port; calibration control TCP: $bind:$control
Containers use nic=eth0; downstream must bind targetIP=0.0.0.0.
Upstream targetIP must be the OTHER machine's reachable IP/DNS, not its container name.
Run the wizard:
  bash "$HERE/start-$role.sh" --work-dir "$work" exec airgap-configure /airgap/work/config
Open a shell:
  bash "$HERE/start-$role.sh" --work-dir "$work" exec /bin/bash
Stop without deleting data:
  bash "$HERE/start-$role.sh" --work-dir "$work" stop
WARNING: Test-only Kafka, short retention, and unauthenticated calibration control.
Restrict TCP $control and TCP/UDP $port to the peer machine in the host firewall.
EOF
