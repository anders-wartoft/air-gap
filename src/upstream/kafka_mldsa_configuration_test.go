package upstream

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKafkaMLDSAPeerConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("kafkaTLSRequireMLDSAPeer=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := ReadParameters(path, DefaultConfiguration())
	if err != nil || !c.kafkaTLSRequireMLDSAPeer {
		t.Fatalf("properties: enabled=%t err=%v", c.kafkaTLSRequireMLDSAPeer, err)
	}
	t.Setenv("AIRGAP_UPSTREAM_KAFKA_TLS_REQUIRE_MLDSA_PEER", "false")
	c = overrideConfiguration(c)
	if c.kafkaTLSRequireMLDSAPeer {
		t.Fatal("component environment did not override property")
	}
	c = parseCommandLineOverrides([]string{"--kafkaTLSRequireMLDSAPeer=true"}, c)
	if !c.kafkaTLSRequireMLDSAPeer {
		t.Fatal("command line did not override environment")
	}
	if err := os.WriteFile(path, []byte("kafkaTLSRequireMLDSAPeer=invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadParameters(path, DefaultConfiguration()); err == nil {
		t.Fatal("invalid property was accepted")
	}
}
