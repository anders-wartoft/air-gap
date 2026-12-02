#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-test.sh"
airgap_init_test 55
WORK="$(mktemp -d "${TMPDIR:-/tmp}/airgap-source-topic.XXXXXX")"
compose() { docker compose -p "$PROJECT" -f "$HERE/docker-compose.source-topic.yml" "$@"; }
cleanup() {
    local rc=$?
    trap - EXIT
    if (( rc != 0 )); then compose logs --no-color --tail 30 >&2; fi
    compose down -v --remove-orphans --timeout 10 || rc=1
    rm -rf "$WORK"
    exit "$rc"
}
trap cleanup EXIT

cd "$ROOT"
GOOS=linux CGO_ENABLED=0 go test -c -o "$WORK/downstream.test" ./src/downstream
GOOS=linux CGO_ENABLED=0 go test -c -o "$WORK/kafka.test" ./src/kafka
GOOS=linux CGO_ENABLED=0 go build -o "$WORK/upstream" ./src/cmd/upstream
GOOS=linux CGO_ENABLED=0 go build -o "$WORK/resend" ./src/cmd/resend
compose up -d --wait --wait-timeout 180
docker run --rm --network "${PROJECT}_default" -v "$WORK:/fixture:ro" \
    -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
    -e AIRGAP_TOPIC_TEST_BROKER=kafka:9092 \
    -e AIRGAP_UPSTREAM_TEST_BINARY=/fixture/upstream \
    -e AIRGAP_RESEND_TEST_BINARY=/fixture/resend \
    "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
    timeout 100s /fixture/downstream.test -test.run '^Test(SourceTopicProvisioningWithKafka|SourceIdentityKafkaToUDPToKafkaAndResend)$' -test.v
docker run --rm --network "${PROJECT}_default" -v "$WORK:/fixture:ro" \
    -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
    -e AIRGAP_FRANZ_KAFKA_BROKER=kafka:9092 \
    "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
    timeout 60s /fixture/kafka.test -test.run '^TestFranzUpstreamDiscoversTopicsWithKafka$' -test.v
