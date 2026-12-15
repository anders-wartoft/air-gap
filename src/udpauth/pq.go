package udpauth

import (
	"bytes"
	"crypto/hpke"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"sitia.nu/airgap/src/kafka"
)

const (
	pqVersion         = 2
	pqExchangeVersion = HybridExchangeVersion
	pqEncSize         = 1120
	pqSignatureSize   = 3309
	pqPublicPEM       = "AGAU MLKEM768-X25519 PUBLIC KEY"
	pqPrivatePEM      = "AGAU MLKEM768-X25519 PRIVATE KEY"
	pqContext         = "AGAU-v2-key-exchange"
)

func pqHeader(packetType byte) []byte {
	h := header(packetType)
	h[4] = pqVersion
	return h
}

func pqInfo(encryptionOnly bool) []byte {
	if encryptionOnly {
		return []byte("AGAU-v2-HPKE-encryption-only")
	}
	return []byte("AGAU-v2-HPKE-authenticated")
}

func pqFingerprint(pub hpke.PublicKey) [32]byte {
	b := append([]byte("AGAU-v2-recipient-key\x00"), pub.Bytes()...)
	return sha256.Sum256(b)
}

func readPQKey(path, label string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(b)
	if block == nil || block.Type != label || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("expected exactly one %s PEM block", label)
	}
	return block.Bytes, nil
}

func loadPQPublic(path string) (hpke.PublicKey, error) {
	b, err := readPQKey(path, pqPublicPEM)
	if err != nil {
		return nil, err
	}
	return hpke.MLKEM768X25519().NewPublicKey(b)
}

func loadPQPrivate(path string) (hpke.PrivateKey, error) {
	b, err := readPQKey(path, pqPrivatePEM)
	if err != nil {
		return nil, err
	}
	return hpke.MLKEM768X25519().NewPrivateKey(b)
}

// GenerateHybridRecipientKeyPair generates PEM-encoded experimental recipient
// key material. The private key must remain on the receiving side.
func GenerateHybridRecipientKeyPair() (publicPEM, privatePEM []byte, err error) {
	key, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		return nil, nil, err
	}
	private, err := key.Bytes()
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: pqPublicPEM, Bytes: key.PublicKey().Bytes()}),
		pem.EncodeToMemory(&pem.Block{Type: pqPrivatePEM, Bytes: private}), nil
}

func checkPQLeafUsage(c *x509.Certificate) error {
	if c.BasicConstraintsValid && c.IsCA {
		return errors.New("certificate is a CA certificate")
	}
	if c.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return errors.New("certificate does not permit digitalSignature")
	}
	if err := checkEKU(c); err != nil {
		return err
	}
	pub, ok := c.PublicKey.(*mldsa.PublicKey)
	if !ok || pub.Parameters() != mldsa.MLDSA65() {
		return errors.New("certificate key is not ML-DSA-65")
	}
	return nil
}

func loadPQIdentities(dir string, dn DN, passwordFile string) ([]*Identity, []string, error) {
	cands, warnings, err := loadCandidatesWithUsage(dir, dn, checkPQLeafUsage)
	if err != nil {
		return nil, warnings, err
	}
	var identities []*Identity
	for _, c := range cands {
		path := strings.TrimSuffix(c.path, ".crt") + ".key"
		b, err := os.ReadFile(path)
		if err == nil {
			block, _ := pem.Decode(b)
			if block != nil && block.Type == "ENCRYPTED PRIVATE KEY" {
				b, err = kafka.DecryptPrivateKeyPEM(b, passwordFile)
			}
		}
		var key *mldsa.PrivateKey
		if err == nil {
			var parsed any
			block, rest := pem.Decode(b)
			if block == nil || block.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
				err = errors.New("expected one PKCS#8 private key")
			} else {
				parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
				if err == nil {
					var ok bool
					key, ok = parsed.(*mldsa.PrivateKey)
					if !ok || key.PublicKey().Parameters() != mldsa.MLDSA65() {
						err = errors.New("private key is not ML-DSA-65")
					}
				}
			}
		}
		if err == nil && !key.PublicKey().Equal(c.chain[0].PublicKey) {
			err = errors.New("private key does not match certificate")
		}
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("certificate %s: private key %s: %v", c.path, path, err))
			continue
		}
		if w := permissionWarning(path); w != "" {
			warnings = append(warnings, w)
		}
		identities = append(identities, &Identity{Fingerprint: c.fp, Cert: c.chain[0], Chain: c.chain, PQKey: key, CertPath: c.path, KeyPath: path})
	}
	return identities, warnings, nil
}

type pqExchange struct {
	Exchange
	SenderFP  [32]byte
	Signature []byte
}

func (e pqExchange) prefix() []byte {
	b := binary.BigEndian.AppendUint16(nil, 0x647a)
	b = binary.BigEndian.AppendUint16(b, 1)
	b = binary.BigEndian.AppendUint16(b, 2)
	b = append(b, e.KeyID[:]...)
	b = append(b, e.RecipientFP[:]...)
	b = binary.BigEndian.AppendUint64(b, e.Created)
	b = binary.BigEndian.AppendUint64(b, e.Expires)
	b = append(b, e.SenderFP[:]...)
	b = binary.BigEndian.AppendUint16(b, uint16(len(e.Certs)))
	for _, cert := range e.Certs {
		b = binary.BigEndian.AppendUint32(b, uint32(len(cert)))
		b = append(b, cert...)
	}
	return append(b, e.Enc...)
}

func parsePQExchange(b []byte, encryptionOnly bool) (pqExchange, error) {
	var e pqExchange
	bad := func() (pqExchange, error) { return pqExchange{}, fmt.Errorf("%w: hybrid exchange", ErrMalformed) }
	if len(b) < 104+pqEncSize+exchangeCTSize || binary.BigEndian.Uint16(b) != 0x647a ||
		binary.BigEndian.Uint16(b[2:]) != 1 || binary.BigEndian.Uint16(b[4:]) != 2 {
		return bad()
	}

	copy(e.KeyID[:], b[6:22])
	copy(e.RecipientFP[:], b[22:54])
	e.Created, e.Expires = binary.BigEndian.Uint64(b[54:62]), binary.BigEndian.Uint64(b[62:70])
	copy(e.SenderFP[:], b[70:102])
	n := int(binary.BigEndian.Uint16(b[102:104]))
	if e.Created > maxTimestamp || e.Expires > maxTimestamp || e.Expires <= e.Created ||
		n > maxExchangeCerts || (n == 0) != encryptionOnly ||
		(encryptionOnly && e.SenderFP != [32]byte{}) {
		return bad()
	}
	pos := 104
	for i := 0; i < n; i++ {
		if len(b)-pos < 4 {
			return bad()
		}
		l := uint64(binary.BigEndian.Uint32(b[pos:]))
		pos += 4
		if l == 0 || l > uint64(len(b)-pos) {
			return bad()
		}
		e.Certs = append(e.Certs, b[pos:pos+int(l)])
		pos += int(l)
	}
	sigSize := 0
	if !encryptionOnly {
		sigSize = pqSignatureSize
	}
	if len(b)-pos != pqEncSize+exchangeCTSize+sigSize {
		return bad()
	}
	e.Enc = b[pos : pos+pqEncSize]
	pos += pqEncSize
	e.Ciphertext = b[pos : pos+exchangeCTSize]
	e.Signature = b[pos+exchangeCTSize:]
	return e, nil
}

func (s *Sender) buildPQExchange(id [16]byte, sel selection, created, expires time.Time, traffic []byte, packetType byte) ([]byte, error) {
	enc, sender, err := hpke.NewSender(sel.recip.hybridPublic, hpke.HKDFSHA256(), hpke.AES256GCM(), pqInfo(s.cfg.EncryptionOnly))
	if err != nil {
		return nil, err
	}
	e := pqExchange{Exchange: Exchange{
		KeyID: id, RecipientFP: sel.recip.fp, Created: uint64(created.Unix()), Expires: uint64(expires.Unix()), Enc: enc,
	}}
	if !s.cfg.EncryptionOnly {
		if sel.identity == nil || sel.identity.PQKey == nil {
			return nil, errors.New("missing ML-DSA-65 sender identity")
		}
		e.SenderFP = sel.identity.Fingerprint
		for _, cert := range sel.identity.Chain {
			e.Certs = append(e.Certs, cert.Raw)
		}
	}
	if len(e.Certs) > maxExchangeCerts || len(enc) != pqEncSize {
		return nil, errors.New("invalid hybrid exchange size")
	}
	prefix := e.prefix()
	aad := append(pqHeader(packetType), prefix...)
	ciphertext, err := sender.Seal(aad, traffic)
	if err != nil {
		return nil, err
	}
	m := append(prefix, ciphertext...)
	if !s.cfg.EncryptionOnly {
		signed := append(pqHeader(packetType), m...)
		signature, err := sel.identity.PQKey.Sign(nil, signed, &mldsa.Options{Context: pqContext})
		if err != nil {
			return nil, err
		}
		m = append(m, signature...)
	}
	return m, nil
}
