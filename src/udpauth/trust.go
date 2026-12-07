package udpauth

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var (
	oidDeltaCRLIndicator        = []int{2, 5, 29, 27}
	oidIssuingDistributionPoint = []int{2, 5, 29, 28}
	errCRLRevoked               = errors.New("certificate is revoked")
	farPast                     = time.Unix(0, 0)
	farFuture                   = time.Unix(maxTimestamp, 0)
)

// TrustMode selects how downstream trusts senders.
type TrustMode int

const (
	TrustUnset TrustMode = iota
	TrustPin
	TrustCA
)

// ParseTrustMode parses "pin" or "ca".
func ParseTrustMode(s string) (TrustMode, error) {
	switch s {
	case "pin":
		return TrustPin, nil
	case "ca":
		return TrustCA, nil
	}
	return TrustUnset, fmt.Errorf("udpAuthSenderTrustMode must be \"ca\" or \"pin\", got %q", s)
}

// CRLPolicy is the response to a missing, invalid or expired CRL.
type CRLPolicy int

const (
	CRLWarn CRLPolicy = iota
	CRLFail
)

// ParseCRLPolicy parses "warn" or "fail".
func ParseCRLPolicy(s string) (CRLPolicy, error) {
	switch s {
	case "warn":
		return CRLWarn, nil
	case "fail":
		return CRLFail, nil
	}
	return CRLWarn, fmt.Errorf("udpAuthCRLFailurePolicy must be \"warn\" or \"fail\", got %q", s)
}

// loadPins reads the pinned sender directory. A directory error is fatal
// (fail closed); individual malformed files are skipped with warnings.
func loadPins(dir string) (map[[32]byte]*x509.Certificate, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	record, err := readImportRecordIfPresent(dir)
	if err != nil {
		return nil, nil, err
	}
	pins := map[[32]byte]*x509.Certificate{}
	var warnings []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || isIgnoredName(name) || !strings.HasSuffix(name, ".crt") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("cannot read pinned certificate %s: %v", path, err))
			continue
		}
		certs, err := parseCertificates(data)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipping malformed pinned certificate %s: %v", path, err))
			continue
		}
		fp := Fingerprint(certs[0])
		if record[fpString(fp)] == statePending {
			continue
		}
		pins[fp] = certs[0]
	}
	return pins, warnings, nil
}

// LoadAllowlist parses a sender-DN allowlist file.
func LoadAllowlist(path string) ([]DN, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []DN
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		dn, err := ParseDN(line)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
		out = append(out, dn)
	}
	return out, nil
}

func containsDN(list []DN, dn DN) bool {
	for _, d := range list {
		if d.Equal(dn) {
			return true
		}
	}
	return false
}

// loadCAs reads every certificate in the CA trust directory.
func loadCAs(dir string) ([]*x509.Certificate, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var cas []*x509.Certificate
	var warnings []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || isIgnoredName(name) || !(strings.HasSuffix(name, ".crt") || strings.HasSuffix(name, ".pem")) {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", path, err)
		}
		certs, err := parseCertificates(data)
		if err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", path, err)
		}
		for _, c := range certs {
			if !c.BasicConstraintsValid || !c.IsCA {
				warnings = append(warnings, fmt.Sprintf("ignoring non-CA certificate %q in %s", c.Subject.String(), path))
				continue
			}
			cas = append(cas, c)
		}
	}
	return cas, warnings, nil
}

// loadCRLs reads every PEM or DER CRL in dir.
func loadCRLs(dir string) ([]*x509.RevocationList, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var crls []*x509.RevocationList
	var warnings []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || isIgnoredName(name) {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("cannot read CRL %s: %v", path, err))
			continue
		}
		ders := [][]byte{}
		rest := data
		for {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if block.Type == "X509 CRL" {
				ders = append(ders, block.Bytes)
			}
		}
		if len(ders) == 0 {
			ders = append(ders, data)
		}
		for _, der := range ders {
			crl, err := x509.ParseRevocationList(der)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("skipping malformed CRL %s: %v", path, err))
				continue
			}
			crls = append(crls, crl)
		}
	}
	return crls, warnings, nil
}

// checkRevocation checks cert against the newest valid complete CRL from
// issuer. It returns errCRLRevoked when listed or another error on a CRL
// failure (handled by policy).
func checkRevocation(cert, issuer *x509.Certificate, crls []*x509.RevocationList, now time.Time) error {
	var valid []*x509.RevocationList
	var problem error
	for _, crl := range crls {
		if !bytes.Equal(crl.RawIssuer, cert.RawIssuer) || crl.CheckSignatureFrom(issuer) != nil {
			continue
		}
		unsupported := false
		for _, ext := range crl.Extensions {
			if ext.Id.Equal(oidDeltaCRLIndicator) || ext.Id.Equal(oidIssuingDistributionPoint) {
				unsupported = true
			}
		}
		switch {
		case unsupported:
			problem = fmt.Errorf("unsupported delta or indirect CRL for %q", issuer.Subject.String())
		case crl.NextUpdate.IsZero():
			problem = fmt.Errorf("CRL for %q has no nextUpdate", issuer.Subject.String())
		case now.Before(crl.ThisUpdate):
			problem = fmt.Errorf("CRL for %q is not yet valid", issuer.Subject.String())
		case !now.Before(crl.NextUpdate):
			problem = fmt.Errorf("CRL for %q expired at %s", issuer.Subject.String(), crl.NextUpdate.UTC().Format(time.RFC3339))
		default:
			valid = append(valid, crl)
		}
	}
	if len(valid) == 0 {
		if problem == nil {
			problem = fmt.Errorf("no CRL covers certificates issued by %q", issuer.Subject.String())
		}
		return problem
	}
	sort.Slice(valid, func(i, j int) bool { return valid[i].ThisUpdate.After(valid[j].ThisUpdate) })
	if len(valid) > 1 && valid[0].ThisUpdate.Equal(valid[1].ThisUpdate) && !bytes.Equal(valid[0].Raw, valid[1].Raw) {
		return fmt.Errorf("conflicting CRLs for %q with equal thisUpdate", issuer.Subject.String())
	}
	for _, entry := range valid[0].RevokedCertificateEntries {
		if entry.SerialNumber.Cmp(cert.SerialNumber) == 0 {
			return errCRLRevoked
		}
	}
	return nil
}

// verifyCA verifies a sender chain against the configured CAs. CAs must be
// valid at caTime; the leaf validity is checked separately by the caller.
// It returns warnings for CRL failures accepted under the warn policy.
func verifyCA(chain []*x509.Certificate, cas []*x509.Certificate, crls []*x509.RevocationList, crlEnabled bool, policy CRLPolicy, caTime, now time.Time) ([]string, error) {
	if len(cas) == 0 {
		return nil, errors.New("no trusted CA certificates loaded")
	}
	roots := x509.NewCertPool()
	for _, c := range cas {
		roots.AddCert(c)
	}
	inter := x509.NewCertPool()
	for _, c := range chain[1:] {
		inter.AddCert(c)
	}
	leaf := *chain[0]
	leaf.NotBefore, leaf.NotAfter = farPast, farFuture
	chains, err := leaf.Verify(x509.VerifyOptions{
		Roots: roots, Intermediates: inter, CurrentTime: caTime,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		return nil, fmt.Errorf("sender certificate chain: %w", err)
	}
	var lastErr error
	for _, c := range chains {
		warnings, err := acceptChain(c, crls, crlEnabled, policy, now)
		if err == nil {
			return warnings, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func acceptChain(chain []*x509.Certificate, crls []*x509.RevocationList, crlEnabled bool, policy CRLPolicy, now time.Time) ([]string, error) {
	for _, c := range chain[1:] {
		if err := checkEKU(c); err != nil {
			return nil, err
		}
	}
	if !crlEnabled {
		return nil, nil
	}
	var warnings []string
	for i := 0; i < len(chain)-1; i++ {
		err := checkRevocation(chain[i], chain[i+1], crls, now)
		switch {
		case err == nil:
		case errors.Is(err, errCRLRevoked):
			return nil, fmt.Errorf("certificate %q serial %s is revoked", chain[i].Subject.String(), chain[i].SerialNumber)
		case policy == CRLFail:
			return nil, err
		default:
			warnings = append(warnings, "CRL check failed, continuing under warn policy: "+err.Error())
		}
	}
	return warnings, nil
}

func expiredBeyond(notAfter, at time.Time, limit int64) bool {
	return !expiryAllowed(notAfter, at, limit)
}

func secondsToDuration(s int64) time.Duration {
	if s > math.MaxInt64/int64(time.Second) {
		return math.MaxInt64
	}
	return time.Duration(s) * time.Second
}
