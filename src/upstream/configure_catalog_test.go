package upstream

import (
	"testing"

	"sitia.nu/airgap/src/configure/configuretest"
	"sitia.nu/airgap/src/udpauth"
)

func TestConfigureCatalogMatchesParsers(t *testing.T) {
	configuretest.Harness[TransferConfiguration]{
		Component: "upstream",
		Defaults:  DefaultConfiguration,
		Properties: func(path string) (TransferConfiguration, error) {
			return ReadParameters(path, DefaultConfiguration())
		},
		Environment: func() TransferConfiguration { return overrideConfiguration(DefaultConfiguration()) },
		Normalize: func(t *testing.T, got *TransferConfiguration, base TransferConfiguration) {
			for _, key := range udpauth.Properties(udpauth.RoleSender) {
				g, _ := got.udpAuth.Value(key)
				b, _ := base.udpAuth.Value(key)
				if g != b {
					t.Errorf("%s = %q, want %q", key, g, b)
				}
			}
			got.udpAuth = base.udpAuth
			got.explicitUDPPacing = base.explicitUDPPacing
		},
	}.Run(t)
}
