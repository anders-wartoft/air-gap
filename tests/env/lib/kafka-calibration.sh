#!/usr/bin/env bash

airgap_load_kafka_calibration() {
    local directory="$1" setting poll batch
    setting="$(cat "$directory/upstream.properties")" || return 1
    if [[ ! "$setting" =~ ^kafkaChannelBufferSize=([1-9][0-9]{0,4})$ ]] || (( BASH_REMATCH[1] > 65536 )); then
        echo "Invalid upstream Kafka recommendation in $directory/upstream.properties" >&2
        return 1
    fi
    poll="${BASH_REMATCH[1]}"
    setting="$(cat "$directory/downstream.properties")" || return 1
    if [[ ! "$setting" =~ ^batchSize=([1-9][0-9]{0,2})$ ]] || (( BASH_REMATCH[1] > 512 )); then
        echo "Invalid downstream Kafka recommendation in $directory/downstream.properties" >&2
        return 1
    fi
    batch="${BASH_REMATCH[1]}"
    export AIRGAP_TEST_KAFKA_POLL_SIZE="$poll" AIRGAP_TEST_KAFKA_BATCH_SIZE="$batch"
    export AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="${AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE:-$poll}"
    export AIRGAP_DOWNSTREAM_BATCH_SIZE="${AIRGAP_DOWNSTREAM_BATCH_SIZE:-$batch}"
}
