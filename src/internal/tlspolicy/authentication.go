package tlspolicy

import (
	"crypto/mldsa"
	"crypto/tls"
	"fmt"
	"strings"
)

func ValidateMLDSAVersion(cipherSuites string) error {
	policy := strings.ToUpper(strings.TrimSpace(cipherSuites))
	if policy != "" && policy != "TLS1.3" {
		return fmt.Errorf("tcpTLSRequireMLDSAPeer requires TLS 1.3; remove TLS 1.2 cipher suite settings")
	}
	return nil
}

// RequireMLDSAPeer preserves the existing verifier and additionally requires
// the peer's leaf key to use ML-DSA. It does not constrain the CA chain.
func RequireMLDSAPeer(config *tls.Config) {
	previous := config.VerifyConnection
	config.MinVersion = tls.VersionTLS13
	config.VerifyConnection = func(state tls.ConnectionState) error {
		if previous != nil {
			if err := previous(state); err != nil {
				return err
			}
		}
		if len(state.PeerCertificates) == 0 {
			return fmt.Errorf("TLS peer did not present a certificate")
		}
		if _, ok := state.PeerCertificates[0].PublicKey.(*mldsa.PublicKey); !ok {
			return fmt.Errorf("TLS peer certificate must use ML-DSA")
		}
		return nil
	}
}
