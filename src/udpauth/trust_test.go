package udpauth

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type caWorld struct {
	*world
	ca      *x509.Certificate
	caKey   *ecdsa.PrivateKey
	caDir   string
	crlDir  string
	reports []string
}

func newCAWorld(t *testing.T) *caWorld {
	t.Helper()
	w := newWorld(t)
	cw := &caWorld{world: w, caDir: filepath.Join(t.TempDir(), "ca"), crlDir: filepath.Join(t.TempDir(), "crl")}
	os.MkdirAll(cw.caDir, 0700)
	os.MkdirAll(cw.crlDir, 0700)
	cw.ca, cw.caKey = newCert(t, certOpts{isCA: true, name: pkix.Name{CommonName: "Diode CA"}})
	writeCert(t, cw.caDir, "ca", cw.ca)
	cw.issueSender(t, w.clock.Now().Add(-time.Hour), w.clock.Now().Add(24*time.Hour), cw.ca, cw.caKey)
	return cw
}

func (cw *caWorld) issueSender(t *testing.T, nb, na time.Time, issuer *x509.Certificate, issuerKey *ecdsa.PrivateKey, intermediates ...*x509.Certificate) *x509.Certificate {
	t.Helper()
	os.Remove(filepath.Join(cw.upIdentity, "sender.crt"))
	os.Remove(filepath.Join(cw.upIdentity, "sender.key"))
	cert, key := newCert(t, certOpts{name: senderName(), notBefore: nb, notAfter: na, parent: issuer, parentKey: issuerKey})
	writePair(t, cw.upIdentity, "sender", key, append([]*x509.Certificate{cert}, intermediates...)...)
	cw.senderCert, cw.senderKey = cert, key
	return cert
}

func (cw *caWorld) receiver(t *testing.T, mod ...func(*ReceiverConfig)) *Receiver {
	return cw.world.receiver(append([]func(*ReceiverConfig){func(c *ReceiverConfig) {
		c.TrustMode = TrustCA
		c.SenderTrustDir = cw.caDir
		c.AllowlistFile = ""
		c.Report = func(_ Severity, _ Category, msg string) { cw.reports = append(cw.reports, msg) }
	}}, mod...)...)
}

func (cw *caWorld) works(t *testing.T, r *Receiver, sender *Sender) bool {
	t.Helper()
	deliver(t, r, sender.Tick())
	dgs, err := sender.Encode("t_0_1", []byte("x"), false)
	if err != nil {
		t.Fatal(err)
	}
	return len(deliver(t, r, dgs)) == 1
}

func (cw *caWorld) writeCRL(t *testing.T, issuer *x509.Certificate, issuerKey *ecdsa.PrivateKey, thisUpdate, nextUpdate time.Time, revoked ...*x509.Certificate) {
	t.Helper()
	var entries []x509.RevocationListEntry
	for _, c := range revoked {
		entries = append(entries, x509.RevocationListEntry{SerialNumber: c.SerialNumber, RevocationTime: thisUpdate})
	}
	der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number: big.NewInt(thisUpdate.Unix()), ThisUpdate: thisUpdate, NextUpdate: nextUpdate,
		RevokedCertificateEntries: entries,
	}, issuer, issuerKey)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(cw.crlDir, issuer.Subject.CommonName+".crl"), der)
}

func TestCAModeAcceptsIssuedSender(t *testing.T) {
	cw := newCAWorld(t)
	if !cw.works(t, cw.receiver(t), cw.sender()) {
		t.Fatal("CA-issued sender must be accepted")
	}
}

func TestCAModeRejectsUntrustedIssuer(t *testing.T) {
	cw := newCAWorld(t)
	other, otherKey := newCert(t, certOpts{isCA: true, name: pkix.Name{CommonName: "Other CA"}})
	cw.issueSender(t, cw.clock.Now().Add(-time.Hour), cw.clock.Now().Add(time.Hour), other, otherKey)
	if cw.works(t, cw.receiver(t), cw.sender()) {
		t.Fatal("sender from an untrusted CA accepted")
	}
}

func TestCAModeIntermediateAsAnchorAndChainInExchange(t *testing.T) {
	cw := newCAWorld(t)
	inter, interKey := newCert(t, certOpts{isCA: true, name: pkix.Name{CommonName: "Issuing CA"}, parent: cw.ca, parentKey: cw.caKey})
	cw.issueSender(t, cw.clock.Now().Add(-time.Hour), cw.clock.Now().Add(time.Hour), inter, interKey, inter)
	if !cw.works(t, cw.receiver(t), cw.sender()) {
		t.Fatal("chain via intermediate carried in the exchange must be accepted")
	}
	anchorOnly := filepath.Join(t.TempDir(), "anchor")
	writeCert(t, anchorOnly, "inter", inter)
	if !cw.works(t, cw.receiver(t, func(c *ReceiverConfig) { c.SenderTrustDir = anchorOnly }), cw.sender()) {
		t.Fatal("explicitly configured intermediate must work as a trust anchor")
	}
}

func TestCAModeRejectsExpiredCAButAllowsExpiredLeaf(t *testing.T) {
	cw := newCAWorld(t)
	now := cw.clock.Now()
	cw.issueSender(t, now.Add(-48*time.Hour), now.Add(-time.Hour), cw.ca, cw.caKey)
	if !cw.works(t, cw.receiver(t), cw.sender()) {
		t.Fatal("expired leaf within unlimited limit must be accepted")
	}
	if cw.works(t, cw.receiver(t, func(c *ReceiverConfig) { c.SenderMaxExpired = 60 }), cw.sender()) {
		t.Fatal("expired leaf beyond limit must be rejected")
	}
	expiredCA, expiredCAKey := newCert(t, certOpts{isCA: true, name: pkix.Name{CommonName: "Old CA"}, notBefore: now.Add(-72 * time.Hour), notAfter: now.Add(-time.Hour)})
	dir := filepath.Join(t.TempDir(), "old")
	writeCert(t, dir, "old", expiredCA)
	cw.issueSender(t, now.Add(-48*time.Hour), now.Add(time.Hour), expiredCA, expiredCAKey)
	if cw.works(t, cw.receiver(t, func(c *ReceiverConfig) { c.SenderTrustDir = dir }), cw.sender()) {
		t.Fatal("expired CA must be rejected")
	}
}

func TestCRLRevokesSenderAndInvalidatesOnReload(t *testing.T) {
	cw := newCAWorld(t)
	now := cw.clock.Now()
	cw.writeCRL(t, cw.ca, cw.caKey, now.Add(-time.Minute), now.Add(time.Hour))
	s := cw.sender()
	r := cw.receiver(t, func(c *ReceiverConfig) { c.CRLDir = cw.crlDir })
	if !cw.works(t, r, s) {
		t.Fatal("unrevoked sender must be accepted")
	}
	cw.writeCRL(t, cw.ca, cw.caKey, now, now.Add(time.Hour), cw.senderCert)
	r.Reload()
	dgs, _ := s.Encode("t_0_2", []byte("x"), false)
	if len(deliver(t, r, dgs)) != 0 {
		t.Fatal("revocation must invalidate active keys")
	}
	if cw.works(t, cw.receiver(t, func(c *ReceiverConfig) { c.CRLDir = cw.crlDir }), cw.sender()) {
		t.Fatal("revoked sender must be rejected")
	}
}

func TestCRLFailurePolicy(t *testing.T) {
	cw := newCAWorld(t)
	now := cw.clock.Now()
	cw.writeCRL(t, cw.ca, cw.caKey, now.Add(-2*time.Hour), now.Add(-time.Hour)) // expired CRL
	cw.reports = nil
	if !cw.works(t, cw.receiver(t, func(c *ReceiverConfig) { c.CRLDir = cw.crlDir; c.CRLFailurePolicy = CRLWarn }), cw.sender()) {
		t.Fatal("warn policy must continue with an expired CRL")
	}
	if len(cw.reports) == 0 {
		t.Fatal("warn policy must report the CRL failure")
	}
	if cw.works(t, cw.receiver(t, func(c *ReceiverConfig) { c.CRLDir = cw.crlDir; c.CRLFailurePolicy = CRLFail }), cw.sender()) {
		t.Fatal("fail policy must reject with an expired CRL")
	}
	empty := filepath.Join(t.TempDir(), "empty")
	os.MkdirAll(empty, 0700)
	if cw.works(t, cw.receiver(t, func(c *ReceiverConfig) { c.CRLDir = empty; c.CRLFailurePolicy = CRLFail }), cw.sender()) {
		t.Fatal("fail policy must reject when no CRL covers the certificate")
	}
}

func TestCRLSettingsRejectedInPinMode(t *testing.T) {
	w := newWorld(t)
	cfg := w.receiverConfig()
	cfg.CRLDir = t.TempDir()
	if _, err := NewReceiver(cfg); err == nil {
		t.Fatal("CRL directory must be rejected in pin mode")
	}
	cfg = w.receiverConfig()
	cfg.AllowlistFile = ""
	if _, err := NewReceiver(cfg); err == nil {
		t.Fatal("pin mode requires an allowlist file")
	}
}
