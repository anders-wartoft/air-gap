package downstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDownstreamProperties(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validDownstreamUDPAuth = "udpAuthEnabled=true\n" +
	"udpAuthRecipientDN=CN=downstream-1,OU=Diode,O=Example\n" +
	"udpAuthIdentityDir=/etc/airgap/udp-auth/identity\n" +
	"udpAuthSenderTrustMode=ca\n" +
	"udpAuthSenderTrustDir=/etc/airgap/udp-auth/ca\n"

func TestUDPAuthRejectsInvalidTrustMode(t *testing.T) {
	for _, strict := range []bool{false, true} {
		path := writeDownstreamProperties(t, "udpAuthSenderTrustMode=invalid\n")
		_, err := readConfigurationFile(path, defaultConfiguration(), strict)
		if err == nil || !strings.Contains(err.Error(), "udpAuthSenderTrustMode") {
			t.Fatalf("strict=%v: invalid trust mode must be rejected; got %v", strict, err)
		}
	}
}

func TestUDPAuthRejectsSenderOnlySetting(t *testing.T) {
	path := writeDownstreamProperties(t, "udpAuthSenderDN=CN=upstream-1\n")
	if _, err := readConfigurationFile(path, defaultConfiguration(), false); err == nil {
		t.Fatal("downstream must reject the sender-only udpAuthSenderDN")
	}
}

func TestUDPAuthPropertiesEnvironmentAndCommandLine(t *testing.T) {
	path := writeDownstreamProperties(t, validDownstreamUDPAuth+"udpAuthMaxKeysTotal=100\n")
	c, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_UDP_AUTH_MAX_KEYS_TOTAL", "10")
	t.Setenv("AIRGAP_DOWNSTREAM_UDP_AUTH_CRL_DIR", "/etc/airgap/udp-auth/crl")
	c = overrideConfiguration(c)
	c = parseCommandLineOverrides([]string{"--udpAuthCRLFailurePolicy=fail"}, c)
	a := c.udpAuth
	if !a.Enabled || a.SenderTrustMode != "ca" || a.MaxKeysTotal != 10 || a.CRLDir != "/etc/airgap/udp-auth/crl" || a.CRLFailurePolicy != "fail" {
		t.Fatalf("udpAuth = %+v", a)
	}
	if err := validateUDPAuth(c); err != nil {
		t.Fatal(err)
	}
}

func TestUDPAuthValidation(t *testing.T) {
	if err := validateUDPAuth(defaultConfiguration()); err != nil {
		t.Fatalf("default configuration must validate: %v", err)
	}
	load := func(extra string) TransferConfiguration {
		c, err := readConfigurationFile(writeDownstreamProperties(t, validDownstreamUDPAuth+extra), defaultConfiguration(), true)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for name, tc := range map[string]struct{ extra, want string }{
		"legacy encryption": {"privateKeyFiles=/etc/airgap/keys/*.pem\n", "legacy"},
		"tcp transport":     {"transport=tcp\n", "transport=tcp"},
		"pin with CRL":      {"udpAuthSenderTrustMode=pin\nudpAuthSenderAllowlistFile=/a\nudpAuthCRLDir=/crl\n", "udpAuthCRLDir"},
	} {
		if err := validateUDPAuth(load(tc.extra)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want error containing %q, got %v", name, tc.want, err)
		}
	}
	c := defaultConfiguration()
	c.transport = "tcp"
	c.udpAuth.Set("udpAuthEnabled", "false")
	if err := validateUDPAuth(c); err == nil {
		t.Error("explicit udpAuth settings must be rejected with TCP")
	}
}
