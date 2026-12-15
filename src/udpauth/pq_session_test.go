package udpauth

import (
	"bytes"
	"crypto/hpke"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExperimentalHybridUDPSession(t *testing.T) {
	for _, tc := range []struct{ mode, trust string }{
		{"encryption-only", ""},
		{"authenticated", "pin"},
		{"authenticated", "ca"},
	} {
		t.Run(tc.mode+"-"+tc.trust, func(t *testing.T) {
			mode := tc.mode
			w := newWorld(t)
			key, err := hpke.MLKEM768X25519().GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			privateBytes, err := key.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			publicPath := filepath.Join(t.TempDir(), "recipient.pub")
			privatePath := filepath.Join(t.TempDir(), "recipient.key")
			writeFile(t, publicPath, pem.EncodeToMemory(&pem.Block{Type: "AGAU MLKEM768-X25519 PUBLIC KEY", Bytes: key.PublicKey().Bytes()}))
			writeFile(t, privatePath, pem.EncodeToMemory(&pem.Block{Type: "AGAU MLKEM768-X25519 PRIVATE KEY", Bytes: privateBytes}))

			up, down := NewSettings(RoleSender), NewSettings(RoleReceiver)
			set := func(s *Settings, name, value string) {
				t.Helper()
				if _, err := s.Set(name, value); err != nil {
					t.Fatal(err)
				}
			}
			for _, s := range []*Settings{&up, &down} {
				set(s, "udpAuthEnabled", "true")
				set(s, "udpAuthMode", mode)
				set(s, "udpAuthCryptoProfile", "hybrid-experimental")
				set(s, "udpAuthImportEnabled", "false")
			}
			set(&up, "udpAuthRecipientPublicKeyFile", publicPath)
			set(&down, "udpAuthRecipientPrivateKeyFile", privatePath)
			set(&up, "udpAuthPreannounceSeconds", "0")
			if mode == "authenticated" {
				signer, err := mldsa.GenerateKey(mldsa.MLDSA65())
				if err != nil {
					t.Fatal(err)
				}
				template := &x509.Certificate{
					SerialNumber: big.NewInt(1), Subject: senderName(),
					NotBefore: w.clock.Now().Add(-time.Hour), NotAfter: w.clock.Now().Add(time.Hour),
					KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
				}
				parent := template
				var parentKey any = signer
				var ca *x509.Certificate
				if tc.trust == "ca" {
					ca, parentKey = newCert(t, certOpts{isCA: true, name: recipientName()})
					parent = ca
				}
				der, err := x509.CreateCertificate(rand.Reader, template, parent, signer.Public(), parentKey)
				if err != nil {
					t.Fatal(err)
				}
				pkcs8, err := x509.MarshalPKCS8PrivateKey(signer)
				if err != nil {
					t.Fatal(err)
				}
				identity := t.TempDir()
				trust := t.TempDir()
				writeFile(t, filepath.Join(identity, "sender.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
				writeFile(t, filepath.Join(identity, "sender.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
				trusted := der
				if ca != nil {
					trusted = ca.Raw
				}
				writeFile(t, filepath.Join(trust, "sender.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: trusted}))
				set(&up, "udpAuthSenderDN", testSenderDN)
				set(&up, "udpAuthIdentityDir", identity)
				set(&down, "udpAuthSenderTrustMode", tc.trust)
				set(&down, "udpAuthSenderTrustDir", trust)
				set(&down, "udpAuthSenderAllowlistFile", w.allowlist)
			}
			sc, err := up.SenderConfig(1400)
			if err != nil {
				t.Fatal(err)
			}
			rc, err := down.ReceiverConfig()
			if err != nil {
				t.Fatal(err)
			}
			sc.Now, rc.Now = w.clock.Now, w.clock.Now
			var warnings []string
			rc.Report = func(severity Severity, _ Category, message string) {
				if severity == SeverityWarning {
					warnings = append(warnings, message)
				}
			}
			s, err := NewSender(sc)
			if err != nil {
				t.Fatal(err)
			}
			r, err := NewReceiver(rc)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "authenticated" && tc.trust == "ca" {
				found := false
				for _, message := range warnings {
					if strings.Contains(message, "classical CA chains remain vulnerable") {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("CA mode did not warn about classical chains: %v", warnings)
				}
			}
			exchange := s.Tick()
			if len(exchange) == 0 {
				t.Fatal("no exchange")
			}
			packetType := byte(PacketExchange)
			if mode == "encryption-only" {
				packetType = PacketBaseExchange
			}
			var body []byte
			var id [16]byte
			for _, d := range exchange {
				fragment, err := decodeExchangeFragmentVersion(d, packetType, pqExchangeVersion)
				if err != nil {
					t.Fatal(err)
				}
				id = fragment.KeyID
				body = append(body, fragment.Data...)
			}
			parsed, err := parsePQExchange(body, mode == "encryption-only")
			if err != nil {
				t.Fatal(err)
			}
			prefixSize := len(parsed.prefix())
			mutations := map[string]int{
				"suite":      1,
				"recipient":  22,
				"enc":        prefixSize - 1,
				"ciphertext": prefixSize,
			}
			if mode == "authenticated" {
				mutations["signature"] = len(body) - 1
				mutations["sender certificate fingerprint"] = 70
				mutations["certificate"] = 108
			}
			for label, index := range mutations {
				t.Run("tampered "+label, func(t *testing.T) {
					bad := bytes.Clone(body)
					bad[index] ^= 1
					if err := r.acceptExchange(id, bad); err == nil {
						t.Fatalf("accepted modified %s", label)
					}
				})
			}
			if len(r.keys) != 0 {
				t.Fatal("tampered exchange installed a key")
			}
			otherKey, err := hpke.MLKEM768X25519().GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			otherBytes, err := otherKey.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			otherPath := filepath.Join(t.TempDir(), "other.key")
			writeFile(t, otherPath, pem.EncodeToMemory(&pem.Block{Type: pqPrivatePEM, Bytes: otherBytes}))
			wrongConfig := rc
			wrongConfig.RecipientPrivateKeyFile = otherPath
			wrongRecipient, err := NewReceiver(wrongConfig)
			if err != nil {
				t.Fatal(err)
			}
			if err := wrongRecipient.acceptExchange(id, body); err == nil {
				t.Fatal("wrong recipient accepted exchange")
			}
			if mode == "authenticated" {
				unauthorizedPath := filepath.Join(t.TempDir(), "allowlist")
				writeFile(t, unauthorizedPath, []byte("CN=other\n"))
				unauthorizedConfig := rc
				unauthorizedConfig.AllowlistFile = unauthorizedPath
				unauthorized, err := NewReceiver(unauthorizedConfig)
				if err != nil {
					t.Fatal(err)
				}
				if err := unauthorized.acceptExchange(id, body); err == nil {
					t.Fatal("unauthorized identity accepted exchange")
				}
			}
			for _, d := range exchange {
				if _, err := r.Handle(d); err != nil {
					t.Fatalf("exchange rejected: %v", err)
				}
			}
			for _, d := range exchange {
				if _, err := r.Handle(d); err != nil {
					t.Fatalf("repeated exchange rejected: %v", err)
				}
			}
			payload := bytes.Repeat([]byte("payload"), 500)
			dgs, err := s.Encode("topic_0_1", payload, false)
			if err != nil {
				t.Fatal(err)
			}
			got := deliver(t, r, dgs)
			if len(got) != 1 || !bytes.Equal(got[0].Payload, payload) {
				t.Fatalf("round trip: %+v", got)
			}
			if mode == "authenticated" && got[0].SenderDN != testSenderDN {
				t.Fatalf("sender identity = %q", got[0].SenderDN)
			}
			dgs[0][len(dgs[0])-1] ^= 1
			if _, err := r.Handle(dgs[0]); err == nil {
				t.Fatal("tampered data accepted")
			}
			writeFile(t, publicPath, pem.EncodeToMemory(&pem.Block{Type: pqPublicPEM, Bytes: otherKey.PublicKey().Bytes()}))
			writeFile(t, privatePath, pem.EncodeToMemory(&pem.Block{Type: pqPrivatePEM, Bytes: otherBytes}))
			if err := s.Reload(); err != nil {
				t.Fatal(err)
			}
			if err := r.Reload(); err != nil {
				t.Fatal(err)
			}
			if len(r.keys) != 0 {
				t.Fatal("old traffic key survived recipient rotation")
			}
			rotated := s.Tick()
			if len(rotated) == 0 {
				t.Fatal("sender did not announce rotated key")
			}
			for _, d := range rotated {
				if _, err := r.Handle(d); err != nil {
					t.Fatalf("rotated exchange rejected: %v", err)
				}
			}
			if len(r.keys) != 1 {
				t.Fatal("rotated key not installed")
			}

			if mode == "authenticated" {
				if err := os.WriteFile(w.allowlist, []byte("CN=other\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := r.Reload(); err != nil {
					t.Fatal(err)
				}
				if len(r.keys) != 0 {
					t.Fatal("revoked sender retained an active key")
				}
			}

			classical := w.receiver()
			if _, err := classical.Handle(exchange[0]); err == nil ||
				!strings.Contains(err.Error(), "profile mismatch: expected classical, received hybrid-experimental") {
				t.Fatalf("classical listener profile mismatch = %v", err)
			}
			classicalExchange := w.sender().Tick()
			if _, err := r.Handle(classicalExchange[0]); err == nil ||
				!strings.Contains(err.Error(), "profile mismatch: expected hybrid-experimental, received classical") {
				t.Fatalf("hybrid listener profile mismatch = %v", err)
			}
		})
	}
}
