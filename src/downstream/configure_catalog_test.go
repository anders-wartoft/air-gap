package downstream

import (
	"testing"

	"sitia.nu/airgap/src/configure/configuretest"
	"sitia.nu/airgap/src/udpauth"
)

func TestConfigureCatalogMatchesParsers(t *testing.T) {
	configuretest.Harness[TransferConfiguration]{
		Component: "downstream",
		Defaults:  defaultConfiguration,
		Properties: func(path string) (TransferConfiguration, error) {
			return readConfigurationFile(path, defaultConfiguration(), true)
		},
		Environment: func() TransferConfiguration { return overrideConfiguration(defaultConfiguration()) },
		Normalize: func(t *testing.T, got *TransferConfiguration, base TransferConfiguration) {
			for _, key := range udpauth.Properties(udpauth.RoleReceiver) {
				g, _ := got.udpAuth.Value(key)
				b, _ := base.udpAuth.Value(key)
				if g != b {
					t.Errorf("%s = %q, want %q", key, g, b)
				}
			}
			got.udpAuth = base.udpAuth
		},
	}.Run(t)
}
