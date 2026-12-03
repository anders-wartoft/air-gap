#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
TC_ACK_TESTCASE=58 bash "$HERE/tc57-tcp-ack-test.sh"
