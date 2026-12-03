#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
TC52_ACK_COMPARISON=1 TC52_PACING_COMPARISON=0 bash "$HERE/tc52-kafka-transport-stress-test.sh"
