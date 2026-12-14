package gaps

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKafkaHybridConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gaps.properties")
	if err := os.WriteFile(path, []byte("kafkaTLSRequireHybridKeyExchange=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readParameters(path, defaultConfiguration())
	if err != nil || !c.kafkaTLSRequireHybridKeyExchange {
		t.Fatalf("properties: enabled=%t err=%v", c.kafkaTLSRequireHybridKeyExchange, err)
	}
	t.Setenv("AIRGAP_GAPS_KAFKA_TLS_REQUIRE_HYBRID_KEY_EXCHANGE", "false")
	c = overrideConfiguration(c)
	if c.kafkaTLSRequireHybridKeyExchange {
		t.Fatal("component environment did not override property")
	}
	c = parseCommandLineOverrides([]string{"--kafkaTLSRequireHybridKeyExchange=true"}, c)
	if !c.kafkaTLSRequireHybridKeyExchange {
		t.Fatal("command line did not override environment")
	}
	if err := os.WriteFile(path, []byte("kafkaTLSRequireHybridKeyExchange=invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readParameters(path, defaultConfiguration()); err == nil {
		t.Fatal("invalid property was accepted")
	}
}
