#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/airgap-source-routing.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

cd "$ROOT"
GOOS=linux CGO_ENABLED=0 go test -c -o "$WORK/downstream.test" ./src/downstream
GOOS=linux CGO_ENABLED=0 go test -c -o "$WORK/upstream.test" ./src/upstream
GOOS=linux CGO_ENABLED=0 go test -c -o "$WORK/kafka.test" ./src/kafka
GOOS=linux CGO_ENABLED=0 go test -c -o "$WORK/resend.test" ./src/resend
docker run --rm --network none -v "$WORK:/fixture:ro" \
    -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
    "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
    timeout 30s /fixture/resend.test -test.run '^TestSourceIdentity' -test.v
docker run --rm --network none -v "$WORK:/fixture:ro" \
    -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
    "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
    timeout 30s /fixture/kafka.test -test.run '^Test(FranzBatchRejectsUnderscoreTopic|KafkaDispatcherBoundsProducerCapacityWait|KafkaDeliveryFailureDropsQueueAndGroupsHighCardinalityErrors)$' -test.v
docker run --rm --network none -v "$WORK:/fixture:ro" \
    -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
    "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
    timeout 30s /fixture/upstream.test -test.run '^TestSourceIdentity' -test.v
docker run --rm --network none -v "$WORK:/fixture:ro" \
    -e AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE -e AIRGAP_DOWNSTREAM_BATCH_SIZE \
    "${AIRGAP_BASE_IMAGE:-docker.io/library/rockylinux:9}" \
    timeout 30s /fixture/downstream.test -test.run '^Test(SourceIdentity|SourceTopic|KafkaOutageStatus)' -test.v
