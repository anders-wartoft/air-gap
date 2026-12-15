package downstream

import (
	"crypto/tls"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sitia.nu/airgap/src/internal/pinnedtest"
	"sitia.nu/airgap/src/internal/pinnedtls"
)

func TestPinnedTLSGenerationHelper(t *testing.T) {
	if dir := os.Getenv("AIRGAP_PINNED_GENERATE_DIR"); dir != "" {
		os.Args = []string{"downstream", "--generate-tls-key", "--tls-key-output-dir=" + dir,
			"--tls-key-name=identity", "--tls-key-role=server",
			"--json-file-dir=" + filepath.Join(dir, "public-entries")}
		Main("test")
		os.Exit(0)
	}
}

func TestPinnedTLSGeneration(t *testing.T) {
	pinnedtest.Generation(t, "TestPinnedTLSGenerationHelper", "server")
}

func TestPinnedTLSAuthentication(t *testing.T) {
	pinnedtest.Authentication(t, pinnedTLSFixture, true)
}

func TestPinnedTLSHybridKeyExchange(t *testing.T) {
	pinnedtest.HybridKeyExchange(t, pinnedTLSFixture, true)
}

func TestHybridTLSConfigurationPrecedenceAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("tcpTLSRequireHybridKeyExchange=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil || !c.tcpTLSRequireHybridKeyExchange {
		t.Fatalf("property not applied: %+v, %v", c, err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_TCP_TLS_REQUIRE_HYBRID_KEY_EXCHANGE", "false")
	c = overrideConfiguration(c)
	if c.tcpTLSRequireHybridKeyExchange {
		t.Fatal("environment did not override property")
	}
	c = parseCommandLineOverrides([]string{"--tcpTLSRequireHybridKeyExchange=true"}, c)
	c.transport = "tcp"
	if !c.tcpTLSRequireHybridKeyExchange || c.validateTLSMode() == nil {
		t.Fatal("hybrid policy must reject plaintext TCP")
	}
	c.tcpTLSCertFile = "server.crt"
	c.tcpTLSCipherSuites = "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"
	if c.validateTLSMode() == nil {
		t.Fatal("hybrid policy must reject TLS 1.2 configuration")
	}
	if err := os.WriteFile(path, []byte("tcpTLSRequireHybridKeyExchange=invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigurationFile(path, defaultConfiguration(), true); err == nil {
		t.Fatal("invalid hybrid policy accepted")
	}
}

func TestMLDSAPeerConfigurationPrecedenceAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("tcpTLSRequireMLDSAPeer=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil || !c.tcpTLSRequireMLDSAPeer {
		t.Fatalf("property not applied: %v", err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_TCP_TLS_REQUIRE_MLDSA_PEER", "false")
	c = overrideConfiguration(c)
	if c.tcpTLSRequireMLDSAPeer {
		t.Fatal("environment did not override property")
	}
	c = parseCommandLineOverrides([]string{"--tcpTLSRequireMLDSAPeer=true"}, c)
	c.transport, c.tcpTLSCertFile, c.tcpTLSAuthMode = "tcp", "server.crt", "ca"
	if !c.tcpTLSRequireMLDSAPeer || c.validateTLSMode() == nil {
		t.Fatal("ML-DSA peer policy must require authenticated clients")
	}
	c.tcpTLSClientAuth, c.tcpTLSCAFile = "require", "ca.crt"
	if err := c.validateTLSMode(); err != nil {
		t.Fatalf("valid ML-DSA peer configuration rejected: %v", err)
	}
	c.tcpTLSAuthMode = "pinned"
	if c.validateTLSMode() == nil {
		t.Fatal("ML-DSA peer policy must reject pinned mode")
	}
}

func TestPinnedHybridPolicySurvivesReload(t *testing.T) {
	dir, trust := t.TempDir(), t.TempDir()
	_, err := pinnedtls.GenerateCommand([]string{"--generate-tls-key", "--tls-key-output-dir=" + dir, "--tls-key-name=identity", "--tls-key-role=server"}, "server", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c := defaultConfiguration()
	c.transport, c.tcpTLSAuthMode, c.tcpTLSClientAuth = "tcp", "pinned", "require"
	c.tcpTLSCertFile, c.tcpTLSKeyFile, c.tcpTLSTrustedKeysDir = filepath.Join(dir, "identity-1.crt"), filepath.Join(dir, "identity-1.key"), trust
	c.tcpTLSRequireHybridKeyExchange = true
	snapshot, err := pinnedtls.Prepare(c.tcpTLSCertFile, c.tcpTLSKeyFile, trust, true)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.RequireHybridKeyExchange()
	manager, err := pinnedtls.NewManager(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	adapter := &TCPAdapter{pinManager: manager}
	if err := adapter.reloadPinned(c); err != nil {
		t.Fatal(err)
	}
	groups := manager.Config().CurvePreferences
	if len(groups) != 1 || groups[0] != tls.X25519MLKEM768 {
		t.Fatalf("pinned reload lost hybrid policy: %v", groups)
	}
}

func TestPinnedTLSCACompatibility(t *testing.T) {
	pinnedtest.CACompatibility(t, pinnedTLSFixture, true)
}

func pinnedTLSFixture(t *testing.T, properties string) any {
	t.Helper()
	defaults := defaultConfiguration()
	if _, ok := any(&defaults).(pinnedtest.ConfigBuilder); !ok {
		t.Fatal("REQ-51 pending: configuration must implement BuildTLSConfig() (*tls.Config, error)")
	}

	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte(properties), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := readConfiguration(path, defaults)
	if err != nil {
		t.Fatal(err)
	}
	return &config
}

func TestPinnedTLSConfigurationPrecedence(t *testing.T) {
	c := defaultConfiguration()
	if c.tcpTLSAuthMode != "ca" {
		t.Fatal("CA mode must remain the default")
	}

	t.Setenv("AIRGAP_DOWNSTREAM_TCP_TLS_AUTH_MODE", "pinned")
	t.Setenv("AIRGAP_DOWNSTREAM_TCP_TLS_TRUSTED_KEYS_DIR", "/environment")
	c = overrideConfiguration(c)
	if c.tcpTLSAuthMode != "pinned" || c.tcpTLSTrustedKeysDir != "/environment" {
		t.Fatal("pinned TLS environment settings were ignored")
	}
	c = parseCommandLineOverrides([]string{"--tcpTLSAuthMode=ca", "--tcpTLSTrustedKeysDir="}, c)
	if c.tcpTLSAuthMode != "ca" || c.tcpTLSTrustedKeysDir != "" {
		t.Fatal("command-line settings did not override environment")
	}
}

func TestConfigurationComments(t *testing.T) {
	for _, strict := range []bool{false, true} {
		mode := "startup"
		if strict {
			mode = "reload"
		}
		t.Run(mode, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "downstream.properties")
			contents := "# Managed configuration\n\n  \t\n# privateKeyFiles=\n" +
				"  # tcpTLSAuthMode=invalid\n\t# unknownSetting=value\n" +
				"  id=tcp#1  # TCP output\n tcpTLSAuthMode=pinned\t# TLS mode\n"
			if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			config, err := readConfigurationFile(path, defaultConfiguration(), strict)
			if err != nil {
				t.Fatal(err)
			}
			if config.id != "tcp#1" || config.tcpTLSAuthMode != "pinned" {
				t.Fatalf("active settings not parsed: id=%q, mode=%q", config.id, config.tcpTLSAuthMode)
			}
		})
	}
	t.Run("reload_rejects_uncommented_unknown_key", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "downstream.properties")
		if err := os.WriteFile(path, []byte("unknownSetting=value\n"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := readConfigurationFile(path, defaultConfiguration(), true)
		if err == nil || !strings.Contains(err.Error(), "unknown configuration key: unknownSetting") {
			t.Fatalf("expected unknown-key error, got %v", err)
		}
	})
}
