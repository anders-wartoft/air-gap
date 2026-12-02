#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/airgap-topic-test.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

cd "$ROOT"
GOOS=linux CGO_ENABLED=0 go build -o "$WORK/upstream" ./src/cmd/upstream
cat > "$WORK/upstream.properties" <<'EOF'
id=topic-test
nic=lo
source=kafka
bootstrapServers=127.0.0.1:9092
topic=invalid_topic
groupID=topic-test
targetIP=127.0.0.1
targetPort=12345
EOF

rc=0
docker run --rm --network none \
    -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
    -v "$WORK:/fixture:ro" \
    "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
    timeout 5s /fixture/upstream /fixture/upstream.properties >"$WORK/output" 2>&1 || rc=$?
if [[ "$rc" == 0 || "$rc" == 124 ]] || ! grep -qi 'underscore' "$WORK/output"; then
    cat "$WORK/output" >&2
    echo "Expected startup to reject the configured topic name (exit $rc)" >&2
    exit 1
fi

sed 's/topic=invalid_topic/topic=transfer/' "$WORK/upstream.properties" > "$WORK/valid.properties"
for mode in environment command-line; do
    rc=0
    docker_args=()
    app_args=()
    if [[ "$mode" == environment ]]; then
        docker_args=(-e AIRGAP_UPSTREAM_TOPIC=invalid_topic)
    else
        app_args=(--topic=invalid_topic)
    fi
    docker run --rm --network none \
        -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
        ${docker_args[@]+"${docker_args[@]}"} \
        -v "$WORK:/fixture:ro" \
        "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
        timeout 5s /fixture/upstream /fixture/valid.properties ${app_args[@]+"${app_args[@]}"} >"$WORK/output" 2>&1 || rc=$?
    if [[ "$rc" == 0 || "$rc" == 124 ]] || ! grep -qi 'underscore' "$WORK/output"; then
        cat "$WORK/output" >&2
        echo "Expected $mode topic override to be rejected (exit $rc)" >&2
        exit 1
    fi
done
echo "PASS: upstream rejects underscores in property, environment and command-line topic names"
