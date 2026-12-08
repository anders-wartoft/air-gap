package udpauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSelectIdentityPrefersLatestNotBefore(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	old, oldKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-48 * time.Hour), notAfter: now.Add(48 * time.Hour)})
	newer, newerKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-time.Hour), notAfter: now.Add(time.Hour)})
	future, futureKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(time.Hour), notAfter: now.Add(72 * time.Hour)})
	writePair(t, dir, "old", oldKey, old)
	writePair(t, dir, "newer", newerKey, newer)
	writePair(t, dir, "future", futureKey, future)
	sel, err := SelectIdentity(dir, mustDN(t, testSenderDN), now, -1)
	if err != nil {
		t.Fatal(err)
	}
	if sel.Identity == nil || sel.Identity.Fingerprint != Fingerprint(newer) {
		t.Fatalf("expected the newest valid certificate")
	}
	if sel.Expired {
		t.Fatal("valid certificate reported as expired")
	}
}

func TestSelectIdentityTieBreakers(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Truncate(time.Second)
	nb := now.Add(-time.Hour)
	short, shortKey := newCert(t, certOpts{name: senderName(), notBefore: nb, notAfter: now.Add(time.Hour)})
	long, longKey := newCert(t, certOpts{name: senderName(), notBefore: nb, notAfter: now.Add(2 * time.Hour)})
	writePair(t, dir, "short", shortKey, short)
	writePair(t, dir, "long", longKey, long)
	sel, err := SelectIdentity(dir, mustDN(t, testSenderDN), now, -1)
	if err != nil || sel.Identity.Fingerprint != Fingerprint(long) {
		t.Fatalf("expected later notAfter on notBefore tie: %v", err)
	}

	dir2 := t.TempDir()
	na := now.Add(time.Hour)
	a, aKey := newCert(t, certOpts{name: senderName(), notBefore: nb, notAfter: na})
	b, bKey := newCert(t, certOpts{name: senderName(), notBefore: nb, notAfter: na})
	writePair(t, dir2, "a", aKey, a)
	writePair(t, dir2, "b", bKey, b)
	want := Fingerprint(a)
	if fp := Fingerprint(b); string(fp[:]) < string(want[:]) {
		want = fp
	}
	sel, err = SelectIdentity(dir2, mustDN(t, testSenderDN), now, -1)
	if err != nil || sel.Identity.Fingerprint != want {
		t.Fatalf("exact tie must select the smallest fingerprint: %v", err)
	}
}

func TestSelectIdentityExpiredFallback(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	dir := t.TempDir()
	older, olderKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-72 * time.Hour), notAfter: now.Add(-48 * time.Hour)})
	recent, recentKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-96 * time.Hour), notAfter: now.Add(-2 * time.Hour)})
	writePair(t, dir, "older", olderKey, older)
	writePair(t, dir, "recent", recentKey, recent)
	dn := mustDN(t, testSenderDN)

	sel, err := SelectIdentity(dir, dn, now, -1)
	if err != nil || sel.Identity == nil || sel.Identity.Fingerprint != Fingerprint(recent) || !sel.Expired {
		t.Fatalf("unlimited: expected most recent notAfter expired certificate: %v", err)
	}
	if sel, _ := SelectIdentity(dir, dn, now, 0); sel.Identity != nil {
		t.Fatal("limit 0 must disallow expired certificates")
	}
	if sel, _ := SelectIdentity(dir, dn, now, 3600); sel.Identity != nil {
		t.Fatal("certificate expired 2h ago must not be allowed with a 1h limit")
	}
	if sel, _ := SelectIdentity(dir, dn, now, 3*3600); sel.Identity == nil {
		t.Fatal("certificate expired 2h ago must be allowed with a 3h limit")
	}
}

func TestSelectIdentitySkipsUnusableKeys(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	dn := mustDN(t, testSenderDN)
	fallback, fallbackKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-2 * time.Hour)})
	for name, prepare := range map[string]func(dir string, cert *x509.Certificate, key *ecdsa.PrivateKey){
		"missing": func(dir string, cert *x509.Certificate, _ *ecdsa.PrivateKey) {
			writeCert(t, dir, "best", cert)
		},
		"mismatched": func(dir string, cert *x509.Certificate, _ *ecdsa.PrivateKey) {
			writePair(t, dir, "best", newKey(t), cert)
		},
		"malformed": func(dir string, cert *x509.Certificate, _ *ecdsa.PrivateKey) {
			writeCert(t, dir, "best", cert)
			writeFile(t, filepath.Join(dir, "best.key"), []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"))
		},
		"encrypted": func(dir string, cert *x509.Certificate, key *ecdsa.PrivateKey) {
			writeCert(t, dir, "best", cert)
			der, _ := x509.MarshalPKCS8PrivateKey(key)
			writeFile(t, filepath.Join(dir, "best.key"), pem.EncodeToMemory(&pem.Block{Type: "ENCRYPTED PRIVATE KEY", Bytes: der}))
		},
		"legacy encrypted": func(dir string, cert *x509.Certificate, key *ecdsa.PrivateKey) {
			writeCert(t, dir, "best", cert)
			der, _ := x509.MarshalECPrivateKey(key)
			writeFile(t, filepath.Join(dir, "best.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-256-CBC,00"}, Bytes: der}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			best, bestKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-time.Minute)})
			prepare(dir, best, bestKey)
			writePair(t, dir, "fallback", fallbackKey, fallback)
			sel, err := SelectIdentity(dir, dn, now, -1)
			if err != nil {
				t.Fatal(err)
			}
			if sel.Identity == nil || sel.Identity.Fingerprint != Fingerprint(fallback) {
				t.Fatal("expected fallback to the next usable certificate")
			}
			if len(sel.Warnings) == 0 {
				t.Fatal("expected a warning about the unusable newest certificate")
			}
		})
	}
}

func TestSelectIdentityAcceptsSEC1AndFiltersDN(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	other, otherKey := newCert(t, certOpts{name: recipientName(), notBefore: now.Add(-time.Minute)})
	mine, mineKey := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-time.Hour)})
	writePair(t, dir, "other", otherKey, other)
	writeCert(t, dir, "mine", mine)
	writeFile(t, filepath.Join(dir, "mine.key"), sec1PEM(t, mineKey))
	writeFile(t, filepath.Join(dir, ".hidden.crt"), []byte("partial"))
	writeFile(t, filepath.Join(dir, "x.crt.tmp"), []byte("partial"))
	sel, err := SelectIdentity(dir, mustDN(t, testSenderDN), now, -1)
	if err != nil || sel.Identity == nil || sel.Identity.Fingerprint != Fingerprint(mine) {
		t.Fatalf("expected the certificate for the configured DN: %v", err)
	}
}

func TestSelectIdentitySkipsMalformedCertificatesInSharedDirectory(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	mine, mineKey := newCert(t, certOpts{name: senderName()})
	writePair(t, dir, "mine", mineKey, mine)
	writeFile(t, filepath.Join(dir, "broken.crt"), []byte("not a certificate"))
	sel, err := SelectIdentity(dir, mustDN(t, testSenderDN), now, -1)
	if err != nil || sel.Identity == nil {
		t.Fatalf("malformed sibling must be skipped: %v", err)
	}
	if len(sel.Warnings) == 0 {
		t.Fatal("malformed sibling must produce a warning")
	}
}

func TestLeafUsagePolicy(t *testing.T) {
	ok, _ := newCert(t, certOpts{name: senderName()})
	if err := CheckLeafUsage(ok); err != nil {
		t.Fatalf("keyAgreement leaf rejected: %v", err)
	}
	anyEKU, _ := newCert(t, certOpts{name: senderName(), eku: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageAny}})
	if err := CheckLeafUsage(anyEKU); err != nil {
		t.Fatalf("anyExtendedKeyUsage leaf rejected: %v", err)
	}
	ca, _ := newCert(t, certOpts{name: senderName(), isCA: true, keyUsage: x509.KeyUsageCertSign | x509.KeyUsageKeyAgreement})
	noKA, _ := newCert(t, certOpts{name: senderName(), keyUsage: x509.KeyUsageDigitalSignature})
	restricted, _ := newCert(t, certOpts{name: senderName(), eku: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	p384Key, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384 := selfSignedWith(t, p384Key, &p384Key.PublicKey)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaCert := selfSignedWith(t, rsaKey, &rsaKey.PublicKey)
	for name, cert := range map[string]*x509.Certificate{"ca": ca, "no keyAgreement": noKA, "restricted eku": restricted, "p384": p384, "rsa": rsaCert} {
		if err := CheckLeafUsage(cert); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func selfSignedWith(t *testing.T, signer any, pub any) *x509.Certificate {
	t.Helper()
	tmpl := &x509.Certificate{SerialNumber: bigSerial(), Subject: senderName(), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageKeyAgreement, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSelectIdentityDecryptsEncryptedPKCS8Key(t *testing.T) {
	dir := t.TempDir()
	cert, key := newCert(t, certOpts{name: senderName()})
	writeCert(t, dir, "encrypted", cert)
	writeFile(t, filepath.Join(dir, "encrypted.key"), encryptedPKCS8PEM(t, key, []byte("passphrase")))
	passwordFile := filepath.Join(t.TempDir(), "key.pwd")
	writeFile(t, passwordFile, []byte("passphrase\n"))

	identities, warnings, err := loadIdentities(dir, mustDN(t, testSenderDN), passwordFile)
	if err != nil || len(identities) != 1 || len(warnings) != 0 {
		t.Fatalf("encrypted identity was not loaded: identities=%d warnings=%v err=%v",
			len(identities), warnings, err)
	}
	if !keyMatches(identities[0].Key, cert) {
		t.Fatal("decrypted key does not match its certificate")
	}

	writeFile(t, passwordFile, []byte("incorrect"))
	identities, warnings, err = loadIdentities(dir, mustDN(t, testSenderDN), passwordFile)
	if err != nil || len(identities) != 0 || len(warnings) == 0 {
		t.Fatalf("incorrect passphrase should make the identity unusable: identities=%d warnings=%v err=%v",
			len(identities), warnings, err)
	}
	if strings.Contains(strings.Join(warnings, "\n"), "incorrect") {
		t.Fatal("passphrase leaked in warning")
	}
}

func TestPrivateKeyPermissionWarning(t *testing.T) {
	dir := t.TempDir()
	cert, key := newCert(t, certOpts{name: senderName()})
	writePair(t, dir, "s", key, cert)
	if err := os.Chmod(filepath.Join(dir, "s.key"), 0644); err != nil {
		t.Fatal(err)
	}
	sel, err := SelectIdentity(dir, mustDN(t, testSenderDN), time.Now(), -1)
	if err != nil || sel.Identity == nil {
		t.Fatalf("world-readable key is still usable: %v", err)
	}
	found := false
	for _, w := range sel.Warnings {
		if strings.Contains(w, "world") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected world-readable warning, got %v", sel.Warnings)
	}
}

func TestSelectRecipientCertificate(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	dir := t.TempDir()
	old, _ := newCert(t, certOpts{name: recipientName(), notBefore: now.Add(-48 * time.Hour)})
	newer, _ := newCert(t, certOpts{name: recipientName(), notBefore: now.Add(-time.Hour)})
	sender, _ := newCert(t, certOpts{name: senderName(), notBefore: now.Add(-time.Minute)})
	writeCert(t, dir, "old", old)
	writeCert(t, dir, "newer", newer)
	writeCert(t, dir, "sender", sender)
	sel, err := SelectRecipient(dir, mustDN(t, testRecipientDN), now, -1)
	if err != nil || sel.Cert == nil || Fingerprint(sel.Cert) != Fingerprint(newer) {
		t.Fatalf("expected newest recipient certificate: %v", err)
	}
	if _, err := SelectRecipient(filepath.Join(dir, "missing"), mustDN(t, testRecipientDN), now, -1); err == nil {
		t.Fatal("unreadable recipient directory must be an error")
	}
}
