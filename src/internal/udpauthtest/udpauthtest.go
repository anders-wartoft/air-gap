// Package udpauthtest provisions certificate fixtures for authenticated UDP
// tests in the component packages.
package udpauthtest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sitia.nu/airgap/src/udpauth"
)

const (
	SenderDN    = "CN=upstream-1,O=Example"
	RecipientDN = "CN=downstream-1,O=Example"
)

// Fixture is a pinned sender/receiver pair with its directories.
type Fixture struct {
	Sender   udpauth.Settings
	Receiver udpauth.Settings
	Dirs     map[string]string
}

// WritePair writes a self-signed P-256 certificate (and optionally its key).
func WritePair(t testing.TB, dir, base, cn string, withKey bool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: cn, Organization: []string{"Example"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyAgreement,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, base+".crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		t.Fatal(err)
	}
	if withKey {
		if err := os.WriteFile(filepath.Join(dir, base+".key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// Pair provisions a pinned pair. Preannouncement is disabled so that data can
// be sent immediately after the first exchange.
func Pair(t testing.TB) Fixture {
	t.Helper()
	root := t.TempDir()
	dirs := map[string]string{}
	for _, d := range []string{"up-id", "up-recip", "down-id", "down-trust"} {
		dirs[d] = filepath.Join(root, d)
		if err := os.Mkdir(dirs[d], 0700); err != nil {
			t.Fatal(err)
		}
	}
	WritePair(t, dirs["up-id"], "sender", "upstream-1", true)
	WritePair(t, dirs["down-id"], "recipient", "downstream-1", true)
	copyFile(t, filepath.Join(dirs["up-id"], "sender.crt"), filepath.Join(dirs["down-trust"], "sender.crt"))
	copyFile(t, filepath.Join(dirs["down-id"], "recipient.crt"), filepath.Join(dirs["up-recip"], "recipient.crt"))
	allow := filepath.Join(root, "allow.txt")
	if err := os.WriteFile(allow, []byte(SenderDN+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	dirs["allowlist"] = allow

	f := Fixture{Sender: udpauth.NewSettings(udpauth.RoleSender), Receiver: udpauth.NewSettings(udpauth.RoleReceiver), Dirs: dirs}
	set(t, &f.Sender, map[string]string{"udpAuthEnabled": "true", "udpAuthSenderDN": SenderDN, "udpAuthRecipientDN": RecipientDN,
		"udpAuthIdentityDir": dirs["up-id"], "udpAuthRecipientCertDir": dirs["up-recip"], "udpAuthPreannounceSeconds": "0"})
	set(t, &f.Receiver, map[string]string{"udpAuthEnabled": "true", "udpAuthRecipientDN": RecipientDN, "udpAuthIdentityDir": dirs["down-id"],
		"udpAuthSenderTrustMode": "pin", "udpAuthSenderTrustDir": dirs["down-trust"], "udpAuthSenderAllowlistFile": allow})
	return f
}

// NewReceiver builds a receiver from the fixture's receiver settings.
func (f Fixture) NewReceiver(t testing.TB) *udpauth.Receiver {
	t.Helper()
	rc, err := f.Receiver.ReceiverConfig()
	if err != nil {
		t.Fatal(err)
	}
	r, err := udpauth.NewReceiver(rc)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func set(t testing.TB, s *udpauth.Settings, values map[string]string) {
	t.Helper()
	for k, v := range values {
		if _, err := s.Set(k, v); err != nil {
			t.Fatal(err)
		}
	}
}

func copyFile(t testing.TB, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0644); err != nil {
		t.Fatal(err)
	}
}
