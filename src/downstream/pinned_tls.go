package downstream

import (
	"crypto/tls"
	"fmt"

	"sitia.nu/airgap/src/internal/pinnedtls"
	"sitia.nu/airgap/src/internal/tlspolicy"
	"sitia.nu/airgap/src/logging"
)

func (c TransferConfiguration) validateTLSMode() error {
	if c.tcpTLSRequireMLDSAPeer {
		if c.transport != "tcp" || c.tcpTLSCertFile == "" || c.tcpTLSAuthMode == "pinned" ||
			c.tcpTLSClientAuth != "require" || c.tcpTLSCAFile == "" {
			return fmt.Errorf("tcpTLSRequireMLDSAPeer requires CA-mode TCP TLS with tcpTLSClientAuth=require and tcpTLSCAFile")
		}
		if err := tlspolicy.ValidateMLDSAVersion(c.tcpTLSCipherSuites); err != nil {
			return err
		}
	}
	if err := tlspolicy.ValidateHybridKeyExchange(c.tcpTLSRequireHybridKeyExchange, c.transport, c.tcpTLSCertFile != "", c.tcpTLSCipherSuites); err != nil {
		return err
	}
	if c.tcpTLSPinIdleSeconds < 0 || (c.tcpTLSPinIdleSeconds > 0 && c.tcpTLSAuthMode != "pinned") {
		return fmt.Errorf("tcpTLSPinIdleSeconds must be nonnegative and requires pinned TLS when enabled")
	}
	if c.tcpTLSAutomaticRotation && c.tcpTLSAuthMode != "pinned" {
		return fmt.Errorf("tcpTLSAutomaticRotation requires pinned TLS")
	}
	if err := pinnedtls.ValidateMode(c.tcpTLSAuthMode, c.tcpTLSTrustedKeysDir,
		c.tcpTLSCAFile, c.tcpTLSClientCNRegex, c.tcpTLSKeyPasswordFile, c.tcpTLSCipherSuites); err != nil {
		return err
	}
	if c.tcpTLSAuthMode == "pinned" &&
		(c.transport != "tcp" || c.tcpTLSClientAuth != "require" || c.tcpTLSCertFile == "" || c.tcpTLSKeyFile == "") {
		return fmt.Errorf("pinned TLS requires transport=tcp, tcpTLSClientAuth=require, tcpTLSCertFile and tcpTLSKeyFile")
	}
	return nil
}

func (c TransferConfiguration) BuildTLSConfig() (*tls.Config, error) {
	if err := c.validateTLSMode(); err != nil {
		return nil, err
	}
	if c.tcpTLSAuthMode == "pinned" {
		cfg, err := pinnedtls.Build(c.tcpTLSCertFile, c.tcpTLSKeyFile, c.tcpTLSTrustedKeysDir, true)
		if err == nil && c.tcpTLSRequireHybridKeyExchange {
			tlspolicy.RequireHybridKeyExchange(cfg)
		}
		return cfg, err
	}
	if c.tcpTLSCertFile == "" {
		return nil, nil
	}
	cfg, err := buildDownstreamTLSConfig(c.tcpTLSCertFile, c.tcpTLSKeyFile,
		c.tcpTLSKeyPasswordFile, c.tcpTLSCAFile, c.tcpTLSClientAuth, c.tcpTLSCipherSuites)
	if err == nil && c.tcpTLSRequireHybridKeyExchange {
		tlspolicy.RequireHybridKeyExchange(cfg)
	}
	if err == nil && c.tcpTLSRequireMLDSAPeer {
		tlspolicy.RequireMLDSAPeer(cfg)
	}
	return cfg, err
}

func (t *TCPAdapter) reloadPinned(candidate TransferConfiguration) error {
	t.rotationMu.Lock()
	defer t.rotationMu.Unlock()
	if err := candidate.validateTLSMode(); err != nil {
		return err
	}
	if err := pinnedtls.ValidateRotationStore(candidate.tcpTLSTrustedKeysDir); err != nil {
		return err
	}
	snapshot, err := pinnedtls.Prepare(candidate.tcpTLSCertFile, candidate.tcpTLSKeyFile, candidate.tcpTLSTrustedKeysDir, true)
	if err != nil {
		return err
	}
	if candidate.tcpTLSRequireHybridKeyExchange {
		snapshot.RequireHybridKeyExchange()
	}
	result, disconnectErr := t.pinManager.Activate(snapshot)
	t.trustedDir = candidate.tcpTLSTrustedKeysDir
	Logger.Infof(logging.Event(logging.EventTLSPinReload,
		logging.Str("file.path", candidate.tcpTLSTrustedKeysDir),
		logging.Int("airgap.tls.pin.peers", int64(result.Peers)),
		logging.Int("airgap.tls.pin.keys", int64(result.Keys)),
		logging.Int("airgap.tls.pin.added", int64(len(result.Added))),
		logging.Int("airgap.tls.pin.removed", int64(len(result.Removed))),
		logging.Int("airgap.tls.pin.disconnected", int64(result.Disconnected)),
	), "Pinned TLS reload: peers=%d keys=%d added=%v removed=%v disconnected=%d",
		result.Peers, result.Keys, result.Added, result.Removed, result.Disconnected)
	if disconnectErr != nil {
		Logger.Errorf(logging.Event(logging.EventTLSPinReload,
			logging.Str("file.path", candidate.tcpTLSTrustedKeysDir),
		).Merge(logging.Err(disconnectErr)),
			"Pinned TLS revocation disconnect: %v", disconnectErr)
	}
	return nil
}

func reloadPinnedConfiguration(path string, overrides []string, active *TransferConfiguration, adapter *TCPAdapter) error {
	if err := pinnedtls.ValidateReloadFile(path); err != nil {
		return err
	}
	candidate, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil {
		return err
	}
	candidate = parseCommandLineOverrides(overrides, overrideConfiguration(candidate))
	if err := pinnedtls.CheckReloadSettings(*active, candidate); err != nil {
		return err
	}
	if err := adapter.reloadPinned(candidate); err != nil {
		return err
	}
	*active = candidate
	return nil
}
