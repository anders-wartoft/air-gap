#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
source "$HERE/lib/docker-test.sh"
source "$HERE/lib/report.sh"
[[ "${TC_PAUSE:-0}" == 0 ]] || { echo "TC-55 does not support -pause" >&2; exit 2; }
airgap_init_test 55
trap 'rc=$?; report_summary "TC-55 source separation and scoped resend" "$rc"; exit "$rc"' EXIT

bash "$HERE/test-upstream-topic-validation.sh"
bash "$HERE/test-source-routing.sh"
bash "$HERE/test-source-topic-provisioning.sh"
bash "$HERE/verify-dedup-state.sh" \
    '-Dit.test=DedupStateIT#discoversUpstreamTopicAfterSighupAndDeduplicatesToCommonOutput'
