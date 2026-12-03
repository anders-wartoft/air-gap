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

airgap_load_ack_calibration() {
    local setting pattern
    setting="$(cat "$1/confirmed.properties")" || return 1
    pattern='^kafkaChannelBufferSize=([1-9][0-9]{0,4})'$'\n''batchSize=([1-9][0-9]{0,2})'$'\n''tcpAckMode=([1-9][0-9]{0,4})'$'\n''tcpAckMaxInFlight=([1-9][0-9]{0,4})$'
    if [[ ! "$setting" =~ $pattern ]] ||
        (( BASH_REMATCH[1] > 65536 || BASH_REMATCH[2] > 512 || BASH_REMATCH[3] > 65535 || BASH_REMATCH[4] > 65535 )); then
        echo "Invalid confirmed TCP recommendation in $1/confirmed.properties" >&2
        return 1
    fi
    export AIRGAP_TEST_ACK_KAFKA_POLL_SIZE="${BASH_REMATCH[1]}" AIRGAP_TEST_ACK_BATCH_SIZE="${BASH_REMATCH[2]}"
    export AIRGAP_TEST_TCP_ACK_MODE="${BASH_REMATCH[3]}" AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT="${BASH_REMATCH[4]}"
}

airgap_load_calibration_file() {
    local values poll batch ack_poll ack_batch ack_mode ack_window datagrams bytes burst workers
    values="$(python3 "$(dirname "${BASH_SOURCE[0]}")/calibration-file.py" load "$1" "${2:-0}")" || return 1
    read -r poll batch ack_poll ack_batch ack_mode ack_window datagrams bytes burst workers <<< "$values"
    export AIRGAP_TEST_KAFKA_POLL_SIZE="$poll" AIRGAP_TEST_KAFKA_BATCH_SIZE="$batch"
    export AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="${AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE:-$poll}"
    export AIRGAP_DOWNSTREAM_BATCH_SIZE="${AIRGAP_DOWNSTREAM_BATCH_SIZE:-$batch}"
    export AIRGAP_TEST_ACK_KAFKA_POLL_SIZE="$ack_poll" AIRGAP_TEST_ACK_BATCH_SIZE="$ack_batch"
    export AIRGAP_TEST_TCP_ACK_MODE="$ack_mode" AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT="$ack_window"
    export AIRGAP_TEST_UDP_PACING="" AIRGAP_TEST_NUM_WORKERS=""
    if [[ "$datagrams" != - ]]; then
        export AIRGAP_TEST_UDP_PACING="$datagrams,$bytes,$burst" AIRGAP_TEST_NUM_WORKERS="$workers"
    fi
}
