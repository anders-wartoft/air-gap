#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
source "$HERE/lib/docker-images.sh"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/airgap-udp-auth.XXXXXX")"
cleanup() {
    rm -f "$WORK/downstream" "$WORK/downstream.properties" "$WORK/output"
    rmdir "$WORK"
}
trap cleanup EXIT

chmod 755 "$WORK"
arch="$(docker info --format '{{.Architecture}}')"
case "$arch" in
    aarch64|arm64) arch=arm64 ;;
    x86_64|amd64) arch=amd64 ;;
    *) echo "Unsupported Docker architecture: $arch" >&2; exit 2 ;;
esac
cd "$ROOT"
GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -o "$WORK/downstream" ./src/cmd/downstream
cat >"$WORK/downstream.properties" <<'EOF'
targetIP=127.0.0.1
targetPort=12345
nic=lo
target=null
transport=udp
mtu=1500
udpSenderAuthentication=required
EOF
chmod 644 "$WORK/downstream.properties"

set +e
docker run --rm --network none -v "$WORK:/fixture:ro" \
    "$AIRGAP_BASE_IMAGE" timeout 8s /fixture/downstream /fixture/downstream.properties \
    >"$WORK/output" 2>&1
rc=$?
set -e
if [[ "$rc" -eq 0 || "$rc" -eq 124 ]] ||
    ! grep -Eiq 'udpSenderAuthentication.*(credential|certificate|key)|(credential|certificate|key).*udpSenderAuthentication' "$WORK/output"; then
    cat "$WORK/output" >&2
    echo "FAIL: downstream must reject required UDP sender authentication without credentials" >&2
    exit 1
fi
echo "PASS: missing UDP sender authentication credentials rejected"
