package tlspolicy

import (
	"crypto/tls"
	"fmt"
	"strings"
)

func ValidateHybridKeyExchange(required bool, transport string, tlsEnabled bool, cipherSuites string) error {
	if !required || transport != "tcp" {
		return nil
	}
	if !tlsEnabled {
		return fmt.Errorf("tcpTLSRequireHybridKeyExchange requires TCP TLS")
	}
	policy := strings.ToUpper(strings.TrimSpace(cipherSuites))
	if policy != "" && policy != "TLS1.3" {
		return fmt.Errorf("tcpTLSRequireHybridKeyExchange requires TLS 1.3; remove TLS 1.2 cipher suite settings")
	}
	return nil
}

// RequireHybridKeyExchange prevents classical-only TLS key exchange.
// Certificate and handshake authentication remain controlled separately.
func RequireHybridKeyExchange(config *tls.Config) {
	config.MinVersion = tls.VersionTLS13
	config.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
}
