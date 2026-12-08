package upstream

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeUpstreamProperties(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validUpstreamUDPAuth = "udpAuthEnabled=true\n" +
	"udpAuthSenderDN=CN=upstream-1,OU=Diode,O=Example\n" +
	"udpAuthRecipientDN=CN=downstream-1,OU=Diode,O=Example\n" +
	"udpAuthIdentityDir=/etc/airgap/udp-auth/identity\n" +
	"udpAuthRecipientCertDir=/etc/airgap/udp-auth/recipient\n"

func TestRemovedUDPEncryptionConfiguration(t *testing.T) {
	if mode, value, ok := strings.Cut(os.Getenv("AIRGAP_TEST_REMOVED_UDP"), ":"); ok {
		c := DefaultConfiguration()
		switch mode {
		case "file":
			if _, err := ReadParameters(writeUpstreamProperties(t, "encryption="+value+"\n"), c); err != nil {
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
					cmd.Env = append(cmd.Env, "AIRGAP_UPSTREAM_ENCRYPTION="+value)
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

func TestUpstreamUDPAuthRejectsReceiverOnlySetting(t *testing.T) {
	path := writeUpstreamProperties(t, "udpAuthSenderTrustMode=ca\n")
	if _, err := ReadParameters(path, DefaultConfiguration()); err == nil || !strings.Contains(err.Error(), "udpAuthSenderTrustMode") {
		t.Fatalf("upstream must reject the receiver-only udpAuthSenderTrustMode; got %v", err)
	}
}

func TestUpstreamUDPAuthPropertiesEnvironmentAndCommandLine(t *testing.T) {
	c, err := ReadParameters(writeUpstreamProperties(t, validUpstreamUDPAuth+"udpAuthExchangeIntervalSeconds=7\n"), DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_UPSTREAM_UDP_AUTH_EXCHANGE_INTERVAL_SECONDS", "3")
	t.Setenv("AIRGAP_UPSTREAM_UDP_AUTH_PREANNOUNCE_SECONDS", "4")
	c = overrideConfiguration(c)
	c = parseCommandLineOverrides([]string{"--udpAuthStatusIntervalSeconds=9"}, c)
	a := c.udpAuth
	if !a.Enabled || a.SenderDN != "CN=upstream-1,OU=Diode,O=Example" || a.ExchangeIntervalSeconds != 3 || a.PreannounceSeconds != 4 || a.StatusIntervalSeconds != 9 {
		t.Fatalf("udpAuth = %+v", a)
	}
	if err := validateUDPAuth(c); err != nil {
		t.Fatal(err)
	}
}

func TestUpstreamUDPAuthValidation(t *testing.T) {
	if err := validateUDPAuth(DefaultConfiguration()); err != nil {
		t.Fatalf("default configuration must validate: %v", err)
	}
	for name, tc := range map[string]struct{ extra, want string }{
		"legacy encryption": {"encryption=true\n", "legacy"},
		"public key file":   {"publicKeyFile=/etc/airgap/keys/server.pem\n", "legacy"},
		"tcp transport":     {"transport=tcp\n", "transport=tcp"},
		"missing sender DN": {"udpAuthSenderDN=\n", "udpAuthSenderDN"},
	} {
		c, err := ReadParameters(writeUpstreamProperties(t, validUpstreamUDPAuth+tc.extra), DefaultConfiguration())
		if err == nil {
			err = validateUDPAuth(c)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want error containing %q, got %v", name, tc.want, err)
		}
	}
}
