package properties

import (
	"strings"
	"testing"
)

func TestRemovedUDPEncryptionRejectsActiveSettings(t *testing.T) {
	for key, value := range map[string]string{
		"encryption": "true", "publicKeyFile": "/key.pem",
		"privateKeyFiles": "/keys/*.pem", "privateKeyGlob": "/keys/*.pem",
		"generateNewSymmetricKeyEvery": "10", "keyExchangeMinIntervalSecs": "1",
	} {
		for _, value := range []string{value, "invalid"} {
			handled, err := RemovedUDPEncryption(key, value)
			if !handled || err == nil || !strings.Contains(err.Error(), "udpAuthEnabled=true") {
				t.Errorf("%s=%s: handled=%t, err=%v", key, value, handled, err)
			}
		}
	}
}

func TestRemovedUDPEncryptionAcceptsOnlyInertCompatibility(t *testing.T) {
	for key, value := range map[string]string{
		"encryption": "false", "publicKeyFile": "", "privateKeyFiles": "",
		"privateKeyGlob": "", "generateNewSymmetricKeyEvery": "0", "keyExchangeMinIntervalSecs": "0",
	} {
		for _, value := range []string{value, ""} {
			if handled, err := RemovedUDPEncryption(key, value); !handled || err != nil {
				t.Errorf("%s=%s: handled=%t, err=%v", key, value, handled, err)
			}
		}
	}
	if handled, err := RemovedUDPEncryption("keyFile", "/kafka.key"); handled || err != nil {
		t.Fatalf("Kafka keyFile must not be treated as removed: %t, %v", handled, err)
	}
}

func TestRemovedUDPEnvironmentCannotSilentlyDisableEncryption(t *testing.T) {
	for _, prefix := range []string{"AIRGAP_UPSTREAM_", "AIRGAP_RESEND_", "AIRGAP_DOWNSTREAM_"} {
		for name, active := range map[string]string{
			"ENCRYPTION": "true", "PUBLIC_KEY_FILE": "/key", "PRIVATE_KEY_FILES": "/key",
			"PRIVATE_KEY_GLOB": "/keys/*", "GENERATE_NEW_SYMMETRIC_KEY_EVERY": "10",
			"KEY_EXCHANGE_MIN_INTERVAL_SECS": "1",
		} {
			lookup := func(key string) (string, bool) { return active, key == prefix+name }
			if err := CheckRemovedUDPEnvironment(prefix, lookup); err == nil || !strings.Contains(err.Error(), prefix+name) {
				t.Errorf("%s%s must fail with migration guidance: %v", prefix, name, err)
			}
		}
		lookup := func(key string) (string, bool) { return "false", key == prefix+"ENCRYPTION" }
		if err := CheckRemovedUDPEnvironment(prefix, lookup); err != nil {
			t.Fatal(err)
		}
	}
}
