package udpauth

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/pbkdf2"
)

var serialCounter int64 = 1000

type certOpts struct {
	rawSubject []byte
	name       pkix.Name
	notBefore  time.Time
	notAfter   time.Time
	isCA       bool
	keyUsage   x509.KeyUsage
	eku        []x509.ExtKeyUsage
	key        *ecdsa.PrivateKey
	parent     *x509.Certificate
	parentKey  *ecdsa.PrivateKey
	serial     int64
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newCert(t *testing.T, o certOpts) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	if o.key == nil {
		o.key = newKey(t)
	}
	if o.notBefore.IsZero() {
		o.notBefore = time.Now().Add(-time.Hour)
	}
	if o.notAfter.IsZero() {
		o.notAfter = time.Now().Add(24 * time.Hour)
	}
	if o.keyUsage == 0 {
		if o.isCA {
			o.keyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
		} else {
			o.keyUsage = x509.KeyUsageKeyAgreement
		}
	}
	if o.serial == 0 {
		o.serial = atomic.AddInt64(&serialCounter, 1)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(o.serial),
		Subject:               o.name,
		RawSubject:            o.rawSubject,
		NotBefore:             o.notBefore,
		NotAfter:              o.notAfter,
		KeyUsage:              o.keyUsage,
		ExtKeyUsage:           o.eku,
		BasicConstraintsValid: true,
		IsCA:                  o.isCA,
	}
	parent, parentKey := tmpl, o.key
	if o.parent != nil {
		parent, parentKey = o.parent, o.parentKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &o.key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, o.key
}

func certPEM(certs ...*x509.Certificate) []byte {
	var out []byte
	for _, c := range certs {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return out
}

func pkcs8PEM(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func sec1PEM(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

func encryptedPKCS8PEM(t *testing.T, key *ecdsa.PrivateKey, password []byte) []byte {
	t.Helper()
	privateDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	salt, iv := make([]byte, 16), make([]byte, aes.BlockSize)
	if _, err := rand.Read(salt); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	encryptionKey := pbkdf2.Key(password, salt, 1000, 32, sha1.New)
	block, err := aes.NewCipher(encryptionKey)
	if err != nil {
		t.Fatal(err)
	}
	padding := block.BlockSize() - len(privateDER)%block.BlockSize()
	padded := append(append([]byte(nil), privateDER...), bytes.Repeat([]byte{byte(padding)}, padding)...)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ciphertext, padded)

	type pbkdf2Parameters struct {
		Salt       []byte
		Iterations int
		KeyLength  int `asn1:"optional"`
	}
	type pbes2Parameters struct {
		KDF        pkix.AlgorithmIdentifier
		Encryption pkix.AlgorithmIdentifier
	}
	type encryptedPrivateKeyInfo struct {
		Algorithm     pkix.AlgorithmIdentifier
		EncryptedData []byte
	}
	oidPBES2 := asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 13}
	oidPBKDF2 := asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 5, 12}
	oidAES256CBC := asn1.ObjectIdentifier{2, 16, 840, 1, 101, 3, 4, 1, 42}
	kdfDER, err := asn1.Marshal(pbkdf2Parameters{Salt: salt, Iterations: 1000, KeyLength: len(encryptionKey)})
	if err != nil {
		t.Fatal(err)
	}
	ivDER, err := asn1.Marshal(iv)
	if err != nil {
		t.Fatal(err)
	}
	pbes2DER, err := asn1.Marshal(pbes2Parameters{
		KDF: pkix.AlgorithmIdentifier{
			Algorithm: oidPBKDF2, Parameters: asn1.RawValue{FullBytes: kdfDER},
		},
		Encryption: pkix.AlgorithmIdentifier{
			Algorithm: oidAES256CBC, Parameters: asn1.RawValue{FullBytes: ivDER},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	encryptedDER, err := asn1.Marshal(encryptedPrivateKeyInfo{
		Algorithm:     pkix.AlgorithmIdentifier{Algorithm: oidPBES2, Parameters: asn1.RawValue{FullBytes: pbes2DER}},
		EncryptedData: ciphertext,
	})
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: encryptedDER})
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func writePair(t *testing.T, dir, base string, key *ecdsa.PrivateKey, chain ...*x509.Certificate) {
	t.Helper()
	writeFile(t, filepath.Join(dir, base+".key"), pkcs8PEM(t, key))
	writeFile(t, filepath.Join(dir, base+".crt"), certPEM(chain...))
}

func writeCert(t *testing.T, dir, base string, chain ...*x509.Certificate) {
	t.Helper()
	writeFile(t, filepath.Join(dir, base+".crt"), certPEM(chain...))
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

const (
	testSenderDN    = "CN=upstream-1,OU=Diode,O=Example"
	testRecipientDN = "CN=downstream-1,OU=Diode,O=Example"
)

// world is a complete pinned-mode installation: one upstream identity, one
// downstream recipient identity and the matching public trust directories.
type world struct {
	t            *testing.T
	clock        *testClock
	upIdentity   string
	upRecipients string
	downIdentity string
	downTrust    string
	allowlist    string
	senderCert   *x509.Certificate
	senderKey    *ecdsa.PrivateKey
	recipCert    *x509.Certificate
	recipKey     *ecdsa.PrivateKey
}

func mustDN(t *testing.T, s string) DN {
	t.Helper()
	dn, err := ParseDN(s)
	if err != nil {
		t.Fatalf("ParseDN(%q): %v", s, err)
	}
	return dn
}

func senderName() pkix.Name {
	return pkix.Name{CommonName: "upstream-1", OrganizationalUnit: []string{"Diode"}, Organization: []string{"Example"}}
}

func recipientName() pkix.Name {
	return pkix.Name{CommonName: "downstream-1", OrganizationalUnit: []string{"Diode"}, Organization: []string{"Example"}}
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root := t.TempDir()
	w := &world{
		t:            t,
		clock:        &testClock{now: time.Now().Truncate(time.Second)},
		upIdentity:   filepath.Join(root, "up-identity"),
		upRecipients: filepath.Join(root, "up-recipients"),
		downIdentity: filepath.Join(root, "down-identity"),
		downTrust:    filepath.Join(root, "down-trust"),
		allowlist:    filepath.Join(root, "allowlist.txt"),
	}
	for _, d := range []string{w.upIdentity, w.upRecipients, w.downIdentity, w.downTrust} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	w.senderCert, w.senderKey = newCert(t, certOpts{name: senderName()})
	w.recipCert, w.recipKey = newCert(t, certOpts{name: recipientName()})
	writePair(t, w.upIdentity, "sender", w.senderKey, w.senderCert)
	writeCert(t, w.downTrust, "sender", w.senderCert)
	writePair(t, w.downIdentity, "recipient", w.recipKey, w.recipCert)
	writeCert(t, w.upRecipients, "recipient", w.recipCert)
	writeFile(t, w.allowlist, []byte("# allowed senders\n"+testSenderDN+"\n"))
	return w
}

func (w *world) senderConfig() SenderConfig {
	return SenderConfig{
		SenderDN:             mustDN(w.t, testSenderDN),
		RecipientDN:          mustDN(w.t, testRecipientDN),
		IdentityDir:          w.upIdentity,
		RecipientCertDir:     w.upRecipients,
		SenderMaxExpired:     -1,
		RecipientMaxExpired:  -1,
		MaxKeyAge:            time.Hour,
		Preannounce:          0,
		ExchangeInterval:     5 * time.Second,
		MaxDatagramsPerKey:   DefaultMaxDatagramsPerKey,
		MaxBytesPerKey:       DefaultMaxBytesPerKey,
		MaxExchangeBytes:     16384,
		MaxExchangeFragments: 256,
		PayloadSize:          1400,
		Now:                  w.clock.Now,
	}
}

func (w *world) receiverConfig() ReceiverConfig {
	return ReceiverConfig{
		RecipientDN:                mustDN(w.t, testRecipientDN),
		IdentityDir:                w.downIdentity,
		TrustMode:                  TrustPin,
		SenderTrustDir:             w.downTrust,
		AllowlistFile:              w.allowlist,
		SenderMaxExpired:           -1,
		RecipientMaxExpired:        -1,
		MaxKeyAge:                  time.Hour,
		ExpiryGrace:                5 * time.Minute,
		FutureTolerance:            5 * time.Minute,
		MaxExchangeBytes:           16384,
		MaxExchangeFragments:       256,
		MaxIncompleteExchanges:     128,
		ExchangeReassemblyTimeout:  30 * time.Second,
		ExchangeReassemblyMaxBytes: 4 << 20,
		MaxKeysPerSender:           64,
		MaxKeysTotal:               4096,
		StatusDatagramsPerSecond:   100,
		StatusBurstDatagrams:       200,
		MaxMessageFragments:        4096,
		MaxReassemblyEntries:       1024,
		CRLFailurePolicy:           CRLWarn,
		Now:                        w.clock.Now,
	}
}

func (w *world) sender(mod ...func(*SenderConfig)) *Sender {
	w.t.Helper()
	cfg := w.senderConfig()
	for _, m := range mod {
		m(&cfg)
	}
	s, err := NewSender(cfg)
	if err != nil {
		w.t.Fatalf("NewSender: %v", err)
	}
	return s
}

func (w *world) receiver(mod ...func(*ReceiverConfig)) *Receiver {
	w.t.Helper()
	cfg := w.receiverConfig()
	for _, m := range mod {
		m(&cfg)
	}
	r, err := NewReceiver(cfg)
	if err != nil {
		w.t.Fatalf("NewReceiver: %v", err)
	}
	return r
}

// deliver feeds datagrams to the receiver and returns completed results.
func deliver(t *testing.T, r *Receiver, datagrams [][]byte) []Result {
	t.Helper()
	var out []Result
	for _, d := range datagrams {
		res, err := r.Handle(append([]byte(nil), d...))
		if err != nil {
			continue
		}
		if res.Kind != ResultNone {
			out = append(out, res)
		}
	}
	return out
}

// handshake runs the sender's first exchange into the receiver.
func handshake(t *testing.T, s *Sender, r *Receiver) {
	t.Helper()
	ex := s.Tick()
	if len(ex) == 0 {
		t.Fatal("sender produced no key exchange")
	}
	for _, d := range ex {
		if _, err := r.Handle(append([]byte(nil), d...)); err != nil {
			t.Fatalf("exchange rejected: %v", err)
		}
	}
}

func bigSerial() *big.Int { return big.NewInt(atomic.AddInt64(&serialCounter, 1)) }
