package udpauth

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sitia.nu/airgap/src/kafka"
)

// Fingerprint is the SHA-256 fingerprint of a DER leaf certificate.
func Fingerprint(c *x509.Certificate) [32]byte { return sha256.Sum256(c.Raw) }

func fpString(fp [32]byte) string { return hex.EncodeToString(fp[:]) }

// CheckLeafUsage applies the identity-certificate policy: non-CA P-256 leaf
// with keyAgreement and unrestricted (or anyExtendedKeyUsage) EKU.
func CheckLeafUsage(c *x509.Certificate) error {
	if c.BasicConstraintsValid && c.IsCA {
		return errors.New("certificate is a CA certificate")
	}
	if c.KeyUsage&x509.KeyUsageKeyAgreement == 0 {
		return errors.New("certificate does not permit keyAgreement")
	}
	if err := checkEKU(c); err != nil {
		return err
	}
	pub, ok := c.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return errors.New("certificate key is not a P-256 key")
	}
	return nil
}

func checkEKU(c *x509.Certificate) error {
	if len(c.ExtKeyUsage) == 0 && len(c.UnknownExtKeyUsage) == 0 {
		return nil
	}
	for _, u := range c.ExtKeyUsage {
		if u == x509.ExtKeyUsageAny {
			return nil
		}
	}
	return fmt.Errorf("certificate %q has restricted extended key usage", c.Subject.String())
}

func isIgnoredName(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tmp")
}

// parseCertificates returns all certificates in PEM (or a single DER) file.
func parseCertificates(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	rest := data
	sawPEM := false
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		sawPEM = true
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		certs = append(certs, c)
	}
	if !sawPEM {
		c, err := x509.ParseCertificate(data)
		if err != nil {
			return nil, errors.New("no certificate found")
		}
		certs = append(certs, c)
	}
	if len(certs) == 0 {
		return nil, errors.New("no certificate found")
	}
	return certs, nil
}

var errEncryptedKey = errors.New("private key is encrypted")

// parsePrivateKey parses an unencrypted PKCS#8 or SEC1 P-256 PEM key.
func parsePrivateKey(data []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM private key found")
	}
	if block.Type == "ENCRYPTED PRIVATE KEY" || strings.Contains(block.Headers["Proc-Type"], "ENCRYPTED") {
		return nil, errEncryptedKey
	}
	var key any
	var err error
	switch block.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return nil, fmt.Errorf("unsupported private key type %q", block.Type)
	}
	if err != nil {
		return nil, err
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok || ec.Curve != elliptic.P256() {
		return nil, errors.New("private key is not a P-256 key")
	}
	return ec, nil
}

func keyMatches(key *ecdsa.PrivateKey, cert *x509.Certificate) bool {
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	return ok && key.PublicKey.Equal(pub)
}

func permissionWarning(path string) string {
	info, err := os.Stat(path)
	if err == nil && info.Mode().Perm()&0o006 != 0 {
		return fmt.Sprintf("private key %s is world-readable or world-writable (mode %v)", path, info.Mode().Perm())
	}
	return ""
}

// Identity is a certificate chain with its matching private key.
type Identity struct {
	Fingerprint [32]byte
	Cert        *x509.Certificate
	Chain       []*x509.Certificate
	Key         *ecdsa.PrivateKey
	PQKey       *mldsa.PrivateKey
	CertPath    string
	KeyPath     string
}

// IdentitySelection is the result of SelectIdentity.
type IdentitySelection struct {
	Identity *Identity
	Expired  bool
	Warnings []string
}

// RecipientSelection is the result of SelectRecipient.
type RecipientSelection struct {
	Cert     *x509.Certificate
	Expired  bool
	Warnings []string
}

// candidate is a parsed certificate file whose leaf has the requested DN.
type candidate struct {
	fp           [32]byte
	chain        []*x509.Certificate
	rawPublic    *ecdsa.PublicKey
	hybridPublic hpke.PublicKey
	path         string
}

func rawPublicFingerprint(pub *ecdsa.PublicKey) ([32]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(der), nil
}

func loadRawPublicKey(path string) (*ecdsa.PublicKey, [32]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, [32]byte{}, err
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "PUBLIC KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, [32]byte{}, errors.New("expected one PEM PUBLIC KEY")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, [32]byte{}, err
	}
	pub, ok := key.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, [32]byte{}, errors.New("public key is not a P-256 key")
	}
	fp, err := rawPublicFingerprint(pub)
	return pub, fp, err
}

// loadCandidates reads every .crt file in dir with a leaf for dn, skipping
// malformed or unusable files with warnings and pending imports.
func loadCandidates(dir string, dn DN) ([]candidate, []string, error) {
	return loadCandidatesWithUsage(dir, dn, CheckLeafUsage)
}

func loadCandidatesWithUsage(dir string, dn DN, checkUsage func(*x509.Certificate) error) ([]candidate, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	record, err := readImportRecordIfPresent(dir)
	if err != nil {
		return nil, nil, err
	}
	var out []candidate
	var warnings []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || isIgnoredName(name) || !strings.HasSuffix(name, ".crt") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("cannot read certificate %s: %v", path, err))
			continue
		}
		chain, err := parseCertificates(data)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipping malformed certificate %s: %v", path, err))
			continue
		}
		leafDN, err := DNFromCertificate(chain[0])
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipping certificate %s: subject: %v", path, err))
			continue
		}
		if !leafDN.Equal(dn) {
			continue
		}
		if err := checkUsage(chain[0]); err != nil {
			warnings = append(warnings, fmt.Sprintf("skipping certificate %s: %v", path, err))
			continue
		}
		fp := Fingerprint(chain[0])
		if record[fpString(fp)] == statePending {
			warnings = append(warnings, fmt.Sprintf("skipping certificate %s: import is pending", path))
			continue
		}
		out = append(out, candidate{fp: fp, chain: chain, path: path})
	}
	return out, warnings, nil
}

// loadIdentities returns candidates with matching, usable private keys.
func loadIdentities(dir string, dn DN, passwordFile string) ([]*Identity, []string, error) {
	cands, warnings, err := loadCandidates(dir, dn)
	if err != nil {
		return nil, warnings, err
	}
	var out []*Identity
	for _, c := range cands {
		keyPath := strings.TrimSuffix(c.path, ".crt") + ".key"
		key, err := loadIdentityPrivateKey(keyPath, passwordFile)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("certificate %s: private key %s: %v", c.path, keyPath, err))
			continue
		}
		if !keyMatches(key, c.chain[0]) {
			warnings = append(warnings, fmt.Sprintf("certificate %s: private key %s does not match", c.path, keyPath))
			continue
		}
		if w := permissionWarning(keyPath); w != "" {
			warnings = append(warnings, w)
		}
		out = append(out, &Identity{Fingerprint: c.fp, Cert: c.chain[0], Chain: c.chain, Key: key, CertPath: c.path, KeyPath: keyPath})
	}
	return out, warnings, nil
}

func loadIdentityPrivateKey(keyPath, passwordFile string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	key, err := parsePrivateKey(data)
	if !errors.Is(err, errEncryptedKey) {
		return key, err
	}
	decrypted, err := kafka.DecryptPrivateKeyPEM(data, passwordFile)
	if err != nil {
		return nil, err
	}
	return parsePrivateKey(decrypted)
}

// expiryAllowed applies an expiry-age limit (-1 unlimited, 0 none).
func expiryAllowed(notAfter, at time.Time, maxExpired int64) bool {
	if !at.After(notAfter) {
		return true
	}
	if maxExpired < 0 {
		return true
	}
	return at.Sub(notAfter) <= time.Duration(maxExpired)*time.Second
}

// choose returns the index of the selected certificate or -1, and whether it
// is expired.
func choose(certs []*x509.Certificate, fps [][32]byte, now time.Time, maxExpired int64) (int, bool) {
	var valid, expired []int
	for i, c := range certs {
		switch {
		case now.Before(c.NotBefore):
		case now.After(c.NotAfter):
			if expiryAllowed(c.NotAfter, now, maxExpired) {
				expired = append(expired, i)
			}
		default:
			valid = append(valid, i)
		}
	}
	less := func(primary, secondary func(*x509.Certificate) time.Time) func(a, b int) bool {
		return func(a, b int) bool {
			if p1, p2 := primary(certs[a]), primary(certs[b]); !p1.Equal(p2) {
				return p1.After(p2)
			}
			if s1, s2 := secondary(certs[a]), secondary(certs[b]); !s1.Equal(s2) {
				return s1.After(s2)
			}
			return bytes.Compare(fps[a][:], fps[b][:]) < 0
		}
	}
	nb := func(c *x509.Certificate) time.Time { return c.NotBefore }
	na := func(c *x509.Certificate) time.Time { return c.NotAfter }
	if len(valid) > 0 {
		sort.Slice(valid, func(i, j int) bool { return less(nb, na)(valid[i], valid[j]) })
		return valid[0], false
	}
	if len(expired) > 0 {
		sort.Slice(expired, func(i, j int) bool { return less(na, nb)(expired[i], expired[j]) })
		return expired[0], true
	}
	return -1, false
}

func chooseIdentity(ids []*Identity, now time.Time, maxExpired int64) (*Identity, bool) {
	certs := make([]*x509.Certificate, len(ids))
	fps := make([][32]byte, len(ids))
	for i, id := range ids {
		certs[i], fps[i] = id.Cert, id.Fingerprint
	}
	i, expired := choose(certs, fps, now, maxExpired)
	if i < 0 {
		return nil, false
	}
	return ids[i], expired
}

func chooseCandidate(cands []candidate, now time.Time, maxExpired int64) (*candidate, bool) {
	if len(cands) == 1 && (cands[0].rawPublic != nil || cands[0].hybridPublic != nil) {
		return &cands[0], false
	}
	certs := make([]*x509.Certificate, len(cands))
	fps := make([][32]byte, len(cands))
	for i, c := range cands {
		certs[i], fps[i] = c.chain[0], c.fp
	}
	i, expired := choose(certs, fps, now, maxExpired)
	if i < 0 {
		return nil, false
	}
	return &cands[i], expired
}

// SelectIdentity selects the sender (or recipient) identity for dn in dir.
func SelectIdentity(dir string, dn DN, now time.Time, maxExpiredSeconds int64) (IdentitySelection, error) {
	ids, warnings, err := loadIdentities(dir, dn, "")
	if err != nil {
		return IdentitySelection{Warnings: warnings}, err
	}
	id, expired := chooseIdentity(ids, now, maxExpiredSeconds)
	return IdentitySelection{Identity: id, Expired: expired, Warnings: warnings}, nil
}

// SelectRecipient selects the trusted recipient certificate for dn in dir.
func SelectRecipient(dir string, dn DN, now time.Time, maxExpiredSeconds int64) (RecipientSelection, error) {
	cands, warnings, err := loadCandidates(dir, dn)
	if err != nil {
		return RecipientSelection{Warnings: warnings}, err
	}
	c, expired := chooseCandidate(cands, now, maxExpiredSeconds)
	sel := RecipientSelection{Expired: expired, Warnings: warnings}
	if c != nil {
		sel.Cert = c.chain[0]
	}
	return sel, nil
}

func ecdhPrivate(key *ecdsa.PrivateKey) ([]byte, error) {
	k, err := key.ECDH()
	if err != nil {
		return nil, err
	}
	return k.Bytes(), nil
}

func ecdhPublic(cert *x509.Certificate) ([]byte, error) {
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("not an ECDSA public key")
	}
	k, err := pub.ECDH()
	if err != nil {
		return nil, err
	}
	if k.Curve() != ecdh.P256() {
		return nil, errors.New("not a P-256 key")
	}
	return k.Bytes(), nil
}
