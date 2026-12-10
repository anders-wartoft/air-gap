package logging

import (
	"strings"
	"testing"
)

func TestLogConfigurationOptionsShowsEffectiveValues(t *testing.T) {
	buf := resetLogging(t)
	Logger.SetLogLevel("INFO")
	if _, err := ApplyOption(OptionHash, "sha256"); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyOption(OptionHashChain, "100"); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyOption(OptionSignerID, "from-file"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_LOGTEST_LOG_SIGNER_ID", "from-environment")
	if err := ApplyEnvironmentOptions("AIRGAP_LOGTEST_"); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("override trace leaked into INFO output: %s", buf.String())
	}

	Logger.LogConfigurationOptions()
	text := buf.String()
	last := -1
	for _, want := range []string{
		"logFormat: text", "hash: SHA256", "hash-chain: 100",
		"log-signing-cert:", "log-signing-key:", "log-signer-id: from-environment",
		"log-signing-eku:",
	} {
		index := strings.Index(text, want)
		if index <= last {
			t.Fatalf("missing or misplaced %q in %s", want, text)
		}
		last = index
	}
	if strings.Contains(text, "from-file") {
		t.Fatalf("summary contains superseded value: %s", text)
	}
}

func TestEnvironmentSuffix(t *testing.T) {
	for option, want := range map[string]string{OptionFormat: "LOG_FORMAT", OptionSignerID: "LOG_SIGNER_ID", "nope": ""} {
		if got := EnvironmentSuffix(option); got != want {
			t.Errorf("EnvironmentSuffix(%s) = %q, want %q", option, got, want)
		}
	}
}

func TestApplyEnvironmentOptionsEmptyOptIn(t *testing.T) {
	saved := signingConfig
	defer func() { signingConfig = saved }()
	const prefix = "AIRGAP_LOGTEST_"
	if _, err := ApplyOption(OptionSignerID, "signer"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(prefix+"LOG_SIGNER_ID", "")
	if err := ApplyEnvironmentOptions(prefix); err != nil {
		t.Fatal(err)
	}
	if signingConfig.signerID != "signer" {
		t.Fatal("empty value overrode without the opt-in")
	}
	t.Setenv(prefix+"EMPTY_ENV_OVERRIDES", "true")
	if err := ApplyEnvironmentOptions(prefix); err != nil {
		t.Fatal(err)
	}
	if signingConfig.signerID != "" {
		t.Fatalf("opted-in empty value ignored: %q", signingConfig.signerID)
	}
}
