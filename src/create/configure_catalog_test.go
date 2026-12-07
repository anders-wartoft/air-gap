package create

import (
	"testing"

	"sitia.nu/airgap/src/configure/configuretest"
)

func TestConfigureCatalogMatchesParsers(t *testing.T) {
	configuretest.Harness[TransferConfiguration]{
		Component: "create",
		Defaults:  defaultConfiguration,
		Properties: func(path string) (TransferConfiguration, error) {
			return readParameters(path, defaultConfiguration())
		},
		Environment: func() TransferConfiguration { return overrideConfiguration(defaultConfiguration()) },
	}.Run(t)
}
