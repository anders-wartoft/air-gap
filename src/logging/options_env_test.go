package logging

import "testing"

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
