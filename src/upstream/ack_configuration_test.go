package upstream

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTCPACKConfigurationOverrides(t *testing.T) {
	defaults := DefaultConfiguration()
	if defaults.tcpAck.Mode != 0 || defaults.tcpAck.Enabled() {
		t.Fatalf("default configuration must retain socket-write delivery: %+v", defaults.tcpAck)
	}
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("transport=tcp\nsource=kafka\ntcpAckMode=20\ntcpAckMaxInFlight=64\ntcpAckTimeoutMs=3000\ntcpAckFlushIntervalMs=15\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_UPSTREAM_TCP_ACK_MODE", "32")
	c = overrideConfiguration(c)
	if c.tcpAck.Mode != 32 || c.tcpAck.MaxInFlight != 64 || c.tcpAck.TimeoutMs != 3000 || c.tcpAck.FlushIntervalMs != 15 {
		t.Fatalf("property/environment ACK configuration = %+v", c.tcpAck)
	}
	c = parseCommandLineOverrides([]string{"--tcpAckMode=1", "--tcpAckMaxInFlight=1"}, c)
	if c.tcpAck.Mode != 1 || c.tcpAck.MaxInFlight != 1 || !c.tcpAck.Enabled() {
		t.Fatalf("command-line per-event ACK configuration = %+v", c.tcpAck)
	}
	c = parseCommandLineOverrides([]string{"--tcpAckMode=0"}, c)
	if c.tcpAck.Enabled() {
		t.Fatalf("mode 0 must disable application ACKs: %+v", c.tcpAck)
	}
}
