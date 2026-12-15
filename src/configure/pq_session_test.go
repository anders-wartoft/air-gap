package configure

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPQInconsistencyWarnsWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	s := &script{limit: 1000, answers: map[string][]string{
		"shared.transport":                          {"tcp"},
		"upstream.topic":                            {"transfer"},
		"upstream.tcpTLSEnabled":                    {"true"},
		"upstream.tcpTLSCAFile":                     {"/ca"},
		"upstream.tcpTLSRequireHybridKeyExchange":   {"true"},
		"downstream.tcpTLSCertFile":                 {"/server.crt"},
		"downstream.tcpTLSKeyFile":                  {"/server.key"},
		"downstream.tcpTLSRequireHybridKeyExchange": {"false"},
	}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "warning: post-quantum") {
		t.Fatal("missing PQ consistency warning")
	}
	values := readValues(t, dir)
	if values["upstream"]["tcpTLSRequireHybridKeyExchange"] != "true" ||
		values["downstream"]["tcpTLSRequireHybridKeyExchange"] != "false" {
		t.Fatal("warning must not rewrite PQ settings")
	}
}

func TestPQConsistencyIgnoresInactiveSettings(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["upstream"]["tcpTLSRequireHybridKeyExchange"] = "true"
	for _, issue := range Check(v) {
		if strings.Contains(issue.Message, "post-quantum") {
			t.Fatalf("inactive TCP setting caused a warning: %v", issue)
		}
	}
}

func TestPQConsistencyChecksAuthenticationAndDifferentTransports(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["upstream"]["source"] = "kafka"
	for _, name := range []string{"upstream", "downstream", "resend"} {
		v[name]["udpAuthEnabled"] = "true"
		v[name]["udpAuthCryptoProfile"] = "classical"
	}
	v["upstream"]["caFile"] = "/ca"
	v["upstream"]["kafkaTLSRequireHybridKeyExchange"] = "true"
	if !hasIssue(Check(v), true, "post-quantum", Ref{"upstream", "udpAuthCryptoProfile"}) {
		t.Fatal("Kafka hybrid and classical UDP must warn without requiring matching profiles")
	}
	v["upstream"]["transport"], v["downstream"]["transport"] = "tcp", "tcp"
	v["upstream"]["tcpTLSEnabled"] = "true"
	v["downstream"]["tcpTLSCertFile"] = "/cert"
	v["upstream"]["tcpTLSRequireMLDSAPeer"] = "true"
	if !hasIssue(Check(v), true, "post-quantum authentication", Ref{"upstream", "tcpTLSRequireMLDSAPeer"}) {
		t.Fatal("different TCP ML-DSA peer requirements must warn")
	}
}

func TestLoadedDifferentUDPProfilesRequireExplicitChoice(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "source=kafka\ntopic=transfer\nudpAuthEnabled=true\nudpAuthCryptoProfile=hybrid-experimental\n")
	writeFile(t, dir, "downstream-1.properties", "udpAuthEnabled=true\nudpAuthCryptoProfile=classical\n")
	writeFile(t, dir, "resend-1.properties", "udpAuthEnabled=true\nudpAuthCryptoProfile=classical\n")
	var out bytes.Buffer
	s := &script{limit: 1000, answers: map[string][]string{
		"shared.udpAuthCryptoProfile": {"hybrid-experimental"},
	}}
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "disagree on the UDP crypto profile") {
		t.Fatal("missing warning for mismatched UDP profiles")
	}
	values := readValues(t, dir)
	for _, component := range []string{"upstream", "downstream", "resend"} {
		if got := values[component]["udpAuthCryptoProfile"]; got != "hybrid-experimental" {
			t.Errorf("%s profile = %q, want the explicitly chosen profile", component, got)
		}
	}
}

func TestDifferentUDPProfilesAreAnError(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	for _, name := range []string{"upstream", "downstream", "resend"} {
		v[name]["udpAuthEnabled"] = "true"
		v[name]["udpAuthCryptoProfile"] = "classical"
	}
	v["downstream"]["udpAuthCryptoProfile"] = "hybrid-experimental"
	if !hasIssue(Check(v), false, "UDP crypto profile must be the same", Ref{"downstream", "udpAuthCryptoProfile"}) {
		t.Fatal("mismatched UDP crypto profiles must be an error")
	}
}

func TestDedupCombinedPQDoesNotWriteConflictingOverrides(t *testing.T) {
	dir := t.TempDir()
	s := &script{limit: 1000, answers: map[string][]string{
		"upstream.topic": {"transfer"},
		"dedup.AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY": {"true"},
	}}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "dedup-1.env"))
	if err != nil {
		t.Fatal(err)
	}
	active, _, err := ParseEnv(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range active {
		if (entry.Name == "AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE" ||
			entry.Name == "AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER") && entry.Value == "false" {
			t.Fatalf("combined PQ policy has conflicting override: %v", entry)
		}
	}
}

func TestDedupConflictingPQOverrideIsAnError(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["dedup"]["AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY"] = "true"
	v["dedup"]["AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER"] = "false"
	if !hasIssue(Check(v), false, "dedup refuses to start", Ref{"dedup", "AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER"}) {
		t.Fatal("Java PQ override conflict must be an error")
	}
}

func TestSessionConfiguresExperimentalHybridEncryption(t *testing.T) {
	dir := t.TempDir()
	s := &script{limit: 1000, answers: map[string][]string{
		"shared.transport":                          {"udp"},
		"shared.udpAuthEnabled":                     {"true"},
		"shared.udpAuthMode":                        {"encryption-only"},
		"shared.udpAuthCryptoProfile":               {"hybrid-experimental"},
		"upstream.topic":                            {"transfer"},
		"upstream.udpAuthRecipientPublicKeyFile":    {"/recipient.pub"},
		"resend.udpAuthRecipientPublicKeyFile":      {"/recipient.pub"},
		"downstream.udpAuthRecipientPrivateKeyFile": {"/recipient.key"},
		"upstream.udpAuthImportEnabled":             {"false"},
		"resend.udpAuthImportEnabled":               {"false"},
		"downstream.udpAuthImportEnabled":           {"false"},
	}}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	values := readValues(t, dir)
	for _, component := range []string{"upstream", "resend", "downstream"} {
		if got := values[component]["udpAuthCryptoProfile"]; got != "hybrid-experimental" {
			t.Errorf("%s profile = %q", component, got)
		}
	}
}

func TestHybridAuthenticatedExchangeLimitPromptDefault(t *testing.T) {
	values := defaults(t)
	values["upstream"]["udpAuthCryptoProfile"] = "hybrid-experimental"
	values["upstream"]["udpAuthMode"] = "authenticated"
	var prompt string
	s := &session{
		values: values,
		ask: func(_, p string) (string, error) {
			prompt = p
			return "", nil
		},
		out: io.Discard,
	}
	st := Find("upstream").Setting("udpAuthMaxExchangeBytes")
	if err := s.askSetting(Find("upstream"), st); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "[32768]") || values["upstream"]["udpAuthMaxExchangeBytes"] != "32768" {
		t.Fatalf("hybrid authenticated exchange-limit prompt = %q; value = %q",
			prompt, values["upstream"]["udpAuthMaxExchangeBytes"])
	}
}
