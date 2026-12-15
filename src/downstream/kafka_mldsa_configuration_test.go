package downstream

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKafkaMLDSAPeerConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("kafkaTLSRequireMLDSAPeer=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil || !c.kafkaTLSRequireMLDSAPeer {
		t.Fatalf("properties: enabled=%t err=%v", c.kafkaTLSRequireMLDSAPeer, err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_KAFKA_TLS_REQUIRE_MLDSA_PEER", "false")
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
	if _, err := readConfigurationFile(path, defaultConfiguration(), true); err == nil {
		t.Fatal("invalid property was accepted")
	}
}
