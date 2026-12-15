package upstream

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sitia.nu/airgap/src/internal/pinnedtest"
	"sitia.nu/airgap/src/internal/pinnedtls"
)

func TestPinnedTLSGenerationHelper(t *testing.T) {
	if dir := os.Getenv("AIRGAP_PINNED_GENERATE_DIR"); dir != "" {
		os.Args = []string{"upstream", "--generate-tls-key", "--tls-key-output-dir=" + dir,
			"--tls-key-name=identity", "--tls-key-role=client",
			"--json-file-dir=" + filepath.Join(dir, "public-entries")}
		Main("test")
		os.Exit(0)
	}
}

func TestPinnedTLSGeneration(t *testing.T) {
	pinnedtest.Generation(t, "TestPinnedTLSGenerationHelper", "client")
}

func TestPinnedTLSAuthentication(t *testing.T) {
	pinnedtest.Authentication(t, pinnedTLSFixture, false)
}

func TestPinnedTLSHybridKeyExchange(t *testing.T) {
	pinnedtest.HybridKeyExchange(t, pinnedTLSFixture, false)
}

func TestHybridTLSConfigurationAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("tcpTLSRequireHybridKeyExchange=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := ReadParameters(path, DefaultConfiguration())
	if err != nil || !c.tcpTLSRequireHybridKeyExchange {
		t.Fatalf("property not applied: %+v, %v", c, err)
	}
	t.Setenv("AIRGAP_UPSTREAM_TCP_TLS_REQUIRE_HYBRID_KEY_EXCHANGE", "false")
	c = overrideConfiguration(c)
	if c.tcpTLSRequireHybridKeyExchange {
		t.Fatal("environment did not override property")
	}
	c = parseCommandLineOverrides([]string{"--tcpTLSRequireHybridKeyExchange=true"}, c)
	c.transport = "tcp"
	if !c.tcpTLSRequireHybridKeyExchange || c.validateTLSMode() == nil {
		t.Fatal("hybrid policy must reject plaintext TCP")
	}
	c.tcpTLSEnabled = true
	c.tcpTLSCipherSuites = "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"
	if c.validateTLSMode() == nil {
		t.Fatal("hybrid policy must reject TLS 1.2 configuration")
	}

	fixture := httptest.NewTLSServer(nil)
	cert := fixture.TLS.Certificates[0].Certificate[0]
	fixture.Close()
	caPath := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
		t.Fatal(err)
	}
	adapter := &TCPAdapter{tlsConfig: &tls.Config{}}
	adapter.SetTLSReloadParams(caPath, "", "", "", "", "", true, false)
	if err := adapter.ReloadTLSConfig(); err != nil {
		t.Fatal(err)
	}
	if groups := adapter.tlsConfig.CurvePreferences; len(groups) != 1 || groups[0] != tls.X25519MLKEM768 {
		t.Fatalf("reload lost hybrid policy: %v", groups)
	}
	if err := os.WriteFile(path, []byte("tcpTLSRequireHybridKeyExchange=invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadParameters(path, DefaultConfiguration()); err == nil {
		t.Fatal("invalid hybrid policy accepted")
	}
}

func TestMLDSAPeerConfigurationAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("tcpTLSRequireMLDSAPeer=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := ReadParameters(path, DefaultConfiguration())
	if err != nil || !c.tcpTLSRequireMLDSAPeer {
		t.Fatalf("property not applied: %v", err)
	}
	t.Setenv("AIRGAP_UPSTREAM_TCP_TLS_REQUIRE_MLDSA_PEER", "false")
	c = overrideConfiguration(c)
	if c.tcpTLSRequireMLDSAPeer {
		t.Fatal("environment did not override property")
	}
	c = parseCommandLineOverrides([]string{"--tcpTLSRequireMLDSAPeer=true"}, c)
	c.transport = "tcp"
	if !c.tcpTLSRequireMLDSAPeer || c.validateTLSMode() == nil {
		t.Fatal("ML-DSA peer policy must reject plaintext")
	}
	c.tcpTLSEnabled = true
	c.tcpTLSAuthMode = "pinned"
	if c.validateTLSMode() == nil {
		t.Fatal("ML-DSA peer policy must reject pinned mode")
	}
	c.tcpTLSAuthMode = "ca"
	c.tcpTLSCipherSuites = "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"
	if c.validateTLSMode() == nil {
		t.Fatal("ML-DSA peer policy must reject TLS 1.2")
	}
	fixture := httptest.NewTLSServer(nil)
	der := fixture.TLS.Certificates[0].Certificate[0]
	fixture.Close()
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	adapter := &TCPAdapter{tlsConfig: &tls.Config{}}
	adapter.SetTLSReloadParams(caPath, "", "", "", "", "", false, true)
	if err := adapter.ReloadTLSConfig(); err != nil {
		t.Fatal(err)
	}
	err = adapter.tlsConfig.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}})
	if err == nil || !strings.Contains(err.Error(), "must use ML-DSA") {
		t.Fatalf("reload lost ML-DSA policy: %v", err)
	}
}

func TestPinnedHybridPolicySurvivesReload(t *testing.T) {
	dir, trust := t.TempDir(), t.TempDir()
	_, err := pinnedtls.GenerateCommand([]string{"--generate-tls-key", "--tls-key-output-dir=" + dir, "--tls-key-name=identity", "--tls-key-role=client"}, "client", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c := DefaultConfiguration()
	c.transport, c.tcpTLSEnabled, c.tcpTLSAuthMode = "tcp", true, "pinned"
	c.tcpTLSCertFile, c.tcpTLSKeyFile, c.tcpTLSTrustedKeysDir = filepath.Join(dir, "identity-1.crt"), filepath.Join(dir, "identity-1.key"), trust
	c.tcpTLSRequireHybridKeyExchange = true
	snapshot, err := pinnedtls.Prepare(c.tcpTLSCertFile, c.tcpTLSKeyFile, trust, false)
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
	pinnedtest.CACompatibility(t, pinnedTLSFixture, false)
}

func pinnedTLSFixture(t *testing.T, properties string) any {
	t.Helper()
	defaults := DefaultConfiguration()
	if _, ok := any(&defaults).(pinnedtest.ConfigBuilder); !ok {
		t.Fatal("REQ-51 pending: configuration must implement BuildTLSConfig() (*tls.Config, error)")
	}

	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte(properties), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := ReadParameters(path, defaults)
	if err != nil {
		t.Fatal(err)
	}
	return &config
}

func TestPinnedTLSConfigurationPrecedence(t *testing.T) {
	c := DefaultConfiguration()
	if c.tcpTLSAuthMode != "ca" {
		t.Fatal("CA mode must remain the default")
	}

	t.Setenv("AIRGAP_UPSTREAM_TCP_TLS_AUTH_MODE", "pinned")
	t.Setenv("AIRGAP_UPSTREAM_TCP_TLS_TRUSTED_KEYS_DIR", "/environment")
	c = overrideConfiguration(c)
	if c.tcpTLSAuthMode != "pinned" || c.tcpTLSTrustedKeysDir != "/environment" {
		t.Fatal("pinned TLS environment settings were ignored")
	}
	c = parseCommandLineOverrides([]string{"--tcpTLSAuthMode=ca", "--tcpTLSTrustedKeysDir="}, c)
	if c.tcpTLSAuthMode != "ca" || c.tcpTLSTrustedKeysDir != "" {
		t.Fatal("command-line settings did not override environment")
	}
}

func TestPinnedTLSReloadRejectsTopicChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("source=kafka\ntopic=transfer\n"), 0600); err != nil {
		t.Fatal(err)
	}
	active, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("source=kafka\ntopic=invalid_topic\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reloadPinnedConfiguration(path, nil, &active, nil); err == nil {
		t.Fatal("reload accepted a topic change")
	}
	if active.topic != "transfer" {
		t.Fatalf("reload changed active topic to %q", active.topic)
	}
}
