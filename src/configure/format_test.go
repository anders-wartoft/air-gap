package configure

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var roundTripValues = []string{
	"plain",
	"",
	"O=Example\\, Inc.,CN=upstream-1",
	"it's a test",
	"$HOME and `cmd` and \"quotes\" and \\backslash",
	"$HOME it's",
	"a b",
	`{"transfer":"wire"}`,
	"/etc/airgap/keys/*.pem",
	"WARN:Upstream {upstreamId} paused (50 percent)",
}

func TestQuoteEnvRoundTrip(t *testing.T) {
	for _, value := range roundTripValues {
		quoted, err := QuoteEnv(value)
		if err != nil {
			t.Fatalf("QuoteEnv(%q): %v", value, err)
		}
		entries, preserved, err := ParseEnv([]byte("AIRGAP_UPSTREAM_X=" + quoted + "\n"))
		if err != nil || len(preserved) != 0 || len(entries) != 1 {
			t.Fatalf("ParseEnv(%q) = %v, %v, %v", quoted, entries, preserved, err)
		}
		if entries[0].Name != "AIRGAP_UPSTREAM_X" || entries[0].Value != value {
			t.Fatalf("round trip of %q via %q gave %q", value, quoted, entries[0].Value)
		}
	}
}

func TestQuoteEnvRejectsNewline(t *testing.T) {
	if _, err := QuoteEnv("a\nb"); err == nil {
		t.Fatal("newline must be reported as unrepresentable")
	}
}

// The env files are consumed with `set -a; . file` and by systemd
// EnvironmentFile=; bash must see exactly the values the utility wrote.
func TestEnvFileIsBashCompatible(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	var b strings.Builder
	for i, value := range roundTripValues {
		quoted, err := QuoteEnv(value)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString("CFGTEST_" + string(rune('A'+i)) + "=" + quoted + "\n")
	}
	file := filepath.Join(t.TempDir(), "test.env")
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, value := range roundTripValues {
		name := "CFGTEST_" + string(rune('A'+i))
		out, err := exec.Command(bash, "-c", `set -a; . "$1"; printf '%s' "${!2}"`, "x", file, name).Output()
		if err != nil {
			t.Fatalf("bash: %v", err)
		}
		if string(out) != value {
			t.Fatalf("bash read %s as %q, want %q", name, out, value)
		}
	}
}

func TestPropertiesValueRepresentability(t *testing.T) {
	for _, bad := range []string{" leading", "trailing ", "a #comment", "a\t#comment", "line\nbreak"} {
		if err := CheckPropertyValue(bad); err == nil {
			t.Fatalf("%q must be unrepresentable in properties", bad)
		}
	}
	for _, good := range []string{"", "O=Example\\, Inc.", "a#b", `{"a":"b"}`, "x = y"} {
		if err := CheckPropertyValue(good); err != nil {
			t.Fatalf("%q: %v", good, err)
		}
	}
}

func TestParsePropertiesMatchesComponentSyntax(t *testing.T) {
	data := "# ordinary comment\n" +
		"id = up-1 # trailing comment\n" +
		"udpAuthSenderDN=O=Example\\, Inc.,CN=a\n" +
		"\n" +
		"# airgap-configure: tcpTLSCAFile=/etc/airgap/ca.pem\n"
	entries, preserved, err := ParseProperties([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0] != (Entry{"id", "up-1"}) || entries[1] != (Entry{"udpAuthSenderDN", "O=Example\\, Inc.,CN=a"}) {
		t.Fatalf("entries = %#v", entries)
	}
	if len(preserved) != 1 || preserved[0] != (Entry{"tcpTLSCAFile", "/etc/airgap/ca.pem"}) {
		t.Fatalf("preserved = %#v", preserved)
	}
	if _, _, err := ParseProperties([]byte("no separator here\n")); err == nil {
		t.Fatal("a line without '=' is malformed")
	}
}

func TestParseEnvRejectsMalformed(t *testing.T) {
	for _, bad := range []string{"export A=b\n", "A='unterminated\n", "1A=b\n", "A=b c\n", "A=\"x\"y\n"} {
		if _, _, err := ParseEnv([]byte(bad)); err == nil {
			t.Fatalf("%q must be malformed", bad)
		}
	}
}

func TestFormatsPreserveInactiveSettings(t *testing.T) {
	c := Find("upstream")
	values := c.Defaults()
	values["transport"] = "tcp"
	values["udpAuthEnabled"] = "true"
	values["tcpTLSEnabled"] = "true"
	values["tcpTLSCAFile"] = "/etc/airgap/ca.pem"
	props, err := FormatProperties(c, values, Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := string(props)
	if !strings.Contains(text, "\n# airgap-configure: udpAuthEnabled=true\n") {
		t.Fatalf("udpAuth must be preserved as a comment for TCP:\n%s", text)
	}
	if !strings.Contains(text, "\ntcpTLSCAFile=/etc/airgap/ca.pem\n") {
		t.Fatalf("active TLS setting missing:\n%s", text)
	}
	env, err := FormatEnv(c, values, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env), "\n# airgap-configure: AIRGAP_UPSTREAM_UDP_AUTH_ENABLED=true\n") ||
		!strings.Contains(string(env), "AIRGAP_UPSTREAM_EMPTY_ENV_OVERRIDES=true\n") {
		t.Fatalf("env file:\n%s", env)
	}

	values["transport"] = "udp"
	props, err = FormatProperties(c, values, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(props), "\n# airgap-configure: tcpTLSCAFile=/etc/airgap/ca.pem\n") ||
		!strings.Contains(string(props), "\nudpAuthEnabled=true\n") {
		t.Fatalf("TCP TLS must be preserved for UDP:\n%s", props)
	}
	// Empty values that the component would reject are kept as comments.
	if !strings.Contains(string(props), "\n# airgap-configure: udpAuthSenderDN=\n") {
		t.Fatalf("empty DN must be a preserved comment:\n%s", props)
	}
}

func TestFormatsExplainHowToExtractCertificateDNs(t *testing.T) {
	for _, name := range []string{"upstream", "resend", "downstream"} {
		c := Find(name)
		for format, render := range map[string]func(*Component, map[string]string, Options) ([]byte, error){
			"properties": FormatProperties,
			"env":        FormatEnv,
		} {
			t.Run(name+"/"+format, func(t *testing.T) {
				data, err := render(c, c.Defaults(), Options{})
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, block := range strings.Split(string(data), "\n\n") {
					if !strings.Contains(block, "RFC 4514") {
						continue
					}
					found = true
					if !strings.Contains(block, "airgap-cert-subject /path/to/") {
						t.Errorf("DN setting lacks certificate extraction guidance:\n%s", block)
					}
				}
				if !found {
					t.Fatal("generated file has no RFC 4514 guidance")
				}
			})
		}
	}
}

func TestFormatReportsUnrepresentableValue(t *testing.T) {
	c := Find("upstream")
	values := c.Defaults()
	values["id"] = "bad # value"
	if _, err := FormatProperties(c, values, Options{}); err == nil || !strings.Contains(err.Error(), "id") {
		t.Fatalf("err = %v", err)
	}
}

func TestMinimalFormatsOmitDefaults(t *testing.T) {
	c := Find("upstream")
	values := c.Defaults()
	values["id"] = "up-min"
	values["transport"] = "TCP" // non-default
	values["logLevel"] = "info" // equal to the INFO default, case-insensitively
	values["udpAuthEnabled"] = "true"
	minimal := Options{Minimal: true}
	props, err := FormatProperties(c, values, minimal)
	if err != nil {
		t.Fatal(err)
	}

	active, preserved, err := ParseProperties(props)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(active) != fmt.Sprint([]Entry{{"id", "up-min"}, {"transport", "TCP"}}) {
		t.Errorf("active = %v\n%s", active, props)
	}
	// Inactive non-default values are still preserved for later runs.
	if fmt.Sprint(preserved) != fmt.Sprint([]Entry{{"udpAuthEnabled", "true"}}) {
		t.Errorf("preserved = %v\n%s", preserved, props)
	}
	if !strings.Contains(string(props), "--minimal") || strings.Contains(string(props), "logLevel") {
		t.Errorf("properties:\n%s", props)
	}
	env, err := FormatEnv(c, values, minimal)
	if err != nil {
		t.Fatal(err)
	}
	active, preserved, err = ParseEnv(env)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(active) != fmt.Sprint([]Entry{{"AIRGAP_UPSTREAM_EMPTY_ENV_OVERRIDES", "true"},
		{"AIRGAP_UPSTREAM_ID", "up-min"}, {"AIRGAP_UPSTREAM_TRANSPORT", "TCP"}}) || len(preserved) != 1 {
		t.Errorf("env active = %v, preserved = %v\n%s", active, preserved, env)
	}

	// Dedup's pass-through Kafka client settings have no default and are kept.
	d := Find("dedup")
	dv := d.Defaults()
	dv["KAFKA_SECURITY_PROTOCOL"] = "SSL"
	env, err = FormatEnv(d, dv, minimal)
	if err != nil {
		t.Fatal(err)
	}
	if active, _, _ := ParseEnv(env); fmt.Sprint(active) != fmt.Sprint([]Entry{{"KAFKA_SECURITY_PROTOCOL", "SSL"}}) {
		t.Errorf("dedup env:\n%s", env)
	}
}

func TestMinimalFormatsOnlyIncludePopulatedSections(t *testing.T) {
	c := Find("upstream")
	values := c.Defaults()
	values["id"] = "grouped"
	values["logFileName"] = "/var/log/airgap/grouped.log"
	values["tcpTLSCAFile"] = "/etc/airgap/ca.pem"
	for name, render := range map[string]func(*Component, map[string]string, Options) ([]byte, error){
		"properties": FormatProperties,
		"env":        FormatEnv,
	} {
		t.Run(name, func(t *testing.T) {
			data, err := render(c, values, Options{Minimal: true})
			if err != nil {
				t.Fatal(err)
			}
			text := string(data)
			last := -1
			for _, section := range []string{"Identity and source", "TCP and TLS", "Logging"} {
				at := strings.Index(text, "\n# "+section+":\n")
				if at <= last {
					t.Fatalf("missing or misplaced section %s:\n%s", section, text)
				}
				last = at
			}
			for _, section := range []string{"Transport", "Kafka", "Kafka TLS", "UDP security"} {
				if strings.Contains(text, "\n# "+section+":\n") {
					t.Errorf("empty section %s was written:\n%s", section, text)
				}
			}
			parse := ParseProperties
			key := "tcpTLSCAFile"
			if name == "env" {
				parse, key = ParseEnv, c.Setting(key).Env
			}
			_, preserved, err := parse(data)
			if err != nil {
				t.Fatal(err)
			}
			if len(preserved) != 1 || preserved[0] != (Entry{key, "/etc/airgap/ca.pem"}) {
				t.Fatalf("inactive setting was not preserved: %v", preserved)
			}
		})
	}
}
