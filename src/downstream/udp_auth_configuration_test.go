package downstream

import (
	"os"
	"os/exec"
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

func TestRemovedUDPEncryptionConfiguration(t *testing.T) {
	if mode, value, ok := strings.Cut(os.Getenv("AIRGAP_TEST_REMOVED_UDP"), ":"); ok {
		c := defaultConfiguration()
		switch mode {
		case "file":
			if _, err := readConfigurationFile(writeDownstreamProperties(t, "encryption="+value+"\n"), c, false); err != nil {
				t.Fatal(err)
			}
		case "env":
			overrideConfiguration(c)
		case "cli":
			parseCommandLineOverrides([]string{"--encryption=" + value}, c)
		}
		return
	}
	for _, mode := range []string{"file", "env", "cli"} {
		for _, value := range []string{"true", "false"} {
			t.Run(mode+"/"+value, func(t *testing.T) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestRemovedUDPEncryptionConfiguration$")
				cmd.Env = append(os.Environ(), "AIRGAP_TEST_REMOVED_UDP="+mode+":"+value)
				if mode == "env" {
					cmd.Env = append(cmd.Env, "AIRGAP_DOWNSTREAM_ENCRYPTION="+value)
				}
				out, err := cmd.CombinedOutput()
				if value == "true" && (err == nil || !strings.Contains(string(out), "removed legacy")) {
					t.Fatalf("active legacy setting must fail with migration guidance: %v\n%s", err, out)
				}
				if value == "false" && err != nil {
					t.Fatalf("inert legacy setting must remain compatible: %v\n%s", err, out)
				}
			})
		}
	}
}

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
	for name, tc := range map[string]struct{ extra, want string }{
		"legacy encryption": {"privateKeyFiles=/etc/airgap/keys/*.pem\n", "legacy"},
		"tcp transport":     {"transport=tcp\n", "transport=tcp"},
		"pin with CRL":      {"udpAuthSenderTrustMode=pin\nudpAuthSenderAllowlistFile=/a\nudpAuthCRLDir=/crl\n", "udpAuthCRLDir"},
	} {
		c, err := readConfigurationFile(writeDownstreamProperties(t, validDownstreamUDPAuth+tc.extra), defaultConfiguration(), true)
		if err == nil {
			err = validateUDPAuth(c)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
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
