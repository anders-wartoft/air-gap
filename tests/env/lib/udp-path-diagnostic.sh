#!/usr/bin/env bash

# These are cumulative counters from the same, non-restarted TC-3 containers.
airgap_tc3_udp_reception_gap() {
    local downstream_log="$1" upstream_log="$2"
    [[ "$downstream_log" =~ UDP\ socket\ [0-9]+:\ SO_RCVBUF ]] || return 1
    awk '
        function field(s, key, value) {
            if (!match(s, "\"" key "\"[[:space:]]*:[[:space:]]*[0-9]+[[:space:]]*[,}]")) return -1
            value = substr(s, RSTART, RLENGTH)
            sub(/.*:/, "", value)
            sub(/[,}].*/, "", value)
            return value + 0
        }
        FNR == NR {
            if (index($0, "STATISTICS:")) {
                t = field($0, "time")
                d = field($0, "udp_read_datagrams_total")
                r = field($0, "total_received")
                if ($0 !~ /"id"[[:space:]]*:[[:space:]]*"Downstream_3"/ ||
                    t <= 0 || d < 0 || r < 0 ||
                    (down_seen && (t <= deadline || d < datagrams || r < received))) invalid = 1
                deadline = t
                datagrams = d
                received = r
                down_seen = 1
            }
            next
        }
        index($0, "STATISTICS:") {
            timestamp = field($0, "time")
            sent = field($0, "total_messages_sent")
            if ($0 !~ /"id"[[:space:]]*:[[:space:]]*"Upstream_3"/ ||
                timestamp <= 0 || sent < 0 ||
                (up_seen && (timestamp <= previous_time || sent < previous_sent))) invalid = 1
            previous_time = timestamp
            previous_sent = sent
            up_seen = 1
            if (timestamp > 0 && timestamp < deadline && sent > 0) observed = 1
        }
        END {
            if (!invalid && down_seen && up_seen && deadline > 0 && datagrams == 0 && received == 0 && observed) exit 0
            exit 1
        }
    ' <(printf '%s\n' "$downstream_log") <(printf '%s\n' "$upstream_log")
}
