package udpauth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sitia.nu/airgap/src/protocol"
)

func TestRoundTripSmallLargeEmptyAndCompressed(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	large := bytes.Repeat([]byte("0123456789"), 1000)
	for _, tc := range []struct {
		id         string
		payload    []byte
		compressed bool
		wantType   uint8
	}{
		{"topic_0_1", []byte("hello"), false, 0x06},
		{"topic_0_2", large, false, 0x06},
		{"topic_0_3", []byte{}, false, 0x06},
		{"topic_0_4", []byte("gz"), true, 0x26},
	} {
		dgs, err := s.Encode(tc.id, tc.payload, tc.compressed)
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		for _, d := range dgs {
			if len(d) > 1400 {
				t.Fatalf("datagram %d bytes exceeds payloadSize", len(d))
			}
		}
		got := deliver(t, r, dgs)
		if len(got) != 1 || got[0].Kind != ResultMessage || got[0].ID != tc.id || !bytes.Equal(got[0].Payload, tc.payload) || got[0].MessageType != tc.wantType {
			t.Fatalf("%s: got %+v", tc.id, got)
		}
		if got[0].SenderDN != testSenderDN {
			t.Fatalf("sender DN = %q", got[0].SenderDN)
		}
	}
}

func TestEncryptionOnlyRoundTrip(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprintf("raw=%t", raw), func(t *testing.T) {
			w := newWorld(t)
			up, down := NewSettings(RoleSender), NewSettings(RoleReceiver)
			for _, s := range []*Settings{&up, &down} {
				for k, v := range map[string]string{"udpAuthEnabled": "true", "udpAuthMode": "encryption-only"} {
					if _, err := s.Set(k, v); err != nil {
						t.Fatal(err)
					}
				}
			}
			up.Set("udpAuthPreannounceSeconds", "0")
			if raw {
				der, err := x509.MarshalPKIXPublicKey(&w.recipKey.PublicKey)
				if err != nil {
					t.Fatal(err)
				}
				pub := filepath.Join(t.TempDir(), "public.pem")
				writeFile(t, pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
				up.Set("udpAuthRecipientPublicKeyFile", pub)
				down.Set("udpAuthRecipientPrivateKeyFile", filepath.Join(w.downIdentity, "recipient.key"))
			} else {
				up.Set("udpAuthRecipientDN", testRecipientDN)
				up.Set("udpAuthRecipientCertDir", w.upRecipients)
				down.Set("udpAuthRecipientDN", testRecipientDN)
				down.Set("udpAuthIdentityDir", w.downIdentity)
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
			s, err := NewSender(sc)
			if err != nil {
				t.Fatal(err)
			}
			r, err := NewReceiver(rc)
			if err != nil {
				t.Fatal(err)
			}
			exchange := s.Tick()
			if len(exchange) == 0 {
				t.Fatal("sender did not produce an exchange")
			}
			authenticated := w.receiver()
			if _, err := authenticated.Handle(exchange[0]); err == nil {
				t.Fatal("authenticated listener accepted encryption-only exchange")
			}
			authSender := w.sender()
			if _, err := r.Handle(authSender.Tick()[0]); err == nil {
				t.Fatal("encryption-only listener accepted authenticated exchange")
			}
			plain := protocol.FormatMessage(protocol.TYPE_CLEARTEXT, "t_0_1", []byte("plain"), 1400)
			if _, err := r.Handle(plain[0]); err == nil {
				t.Fatal("encryption-only listener accepted plaintext")
			}
			for _, d := range exchange {
				if _, err := r.Handle(d); err != nil {
					t.Fatalf("exchange rejected: %v", err)
				}
			}
			badExchange := append([]byte(nil), exchange[0]...)
			badExchange[len(badExchange)-1] ^= 1
			if _, err := r.Handle(badExchange); err == nil {
				t.Fatal("tampered exchange accepted")
			}
			if _, err := r.Handle(exchange[0][:len(exchange[0])-1]); err == nil {
				t.Fatal("truncated exchange accepted")
			}
			payload := bytes.Repeat([]byte("sensitive-data"), 400)
			dgs, err := s.Encode("t_0_1", payload, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range dgs {
				if bytes.Contains(d, []byte("sensitive-data")) {
					t.Fatal("plaintext found in UDP datagram")
				}
			}
			got := deliver(t, r, dgs)
			if len(got) != 1 || !bytes.Equal(got[0].Payload, payload) {
				t.Fatalf("round trip: %v", got)
			}
			if len(deliver(t, r, dgs)) != 1 {
				t.Fatal("encryption-only replay behavior changed")
			}
			dgs[0][len(dgs[0])-1] ^= 1
			if _, err := r.Handle(dgs[0]); err == nil {
				t.Fatal("tampered ciphertext accepted")
			}
		})
	}
}

func TestEncryptionOnlyRecipientCertificateRotation(t *testing.T) {
	w := newWorld(t)
	future := w.clock.Now().Add(time.Minute)
	cert, key := newCert(t, certOpts{name: recipientName(), notBefore: future, notAfter: future.Add(time.Hour)})
	writePair(t, w.downIdentity, "next", key, cert)
	writeCert(t, w.upRecipients, "next", cert)
	s := w.sender(func(c *SenderConfig) { c.EncryptionOnly = true })
	r := w.receiver(func(c *ReceiverConfig) { c.EncryptionOnly = true })
	handshake(t, s, r)
	old := s.currentKeyID()
	w.clock.Advance(time.Minute - time.Second)
	s.Tick()
	if s.currentKeyID() != old {
		t.Fatal("future certificate selected before notBefore")
	}
	w.clock.Advance(2 * time.Second)
	handshake(t, s, r)
	if s.currentKeyID() == old {
		t.Fatal("new valid recipient certificate was not selected")
	}
	dgs, err := s.Encode("t_0_1", []byte("event"), false)
	if err != nil || len(deliver(t, r, dgs)) != 1 {
		t.Fatalf("delivery after certificate rotation: %v", err)
	}
}

func TestEncryptionOnlyWrongRecipientKey(t *testing.T) {
	w := newWorld(t)
	pub := filepath.Join(t.TempDir(), "recipient.pub")
	_, other := newCert(t, certOpts{name: recipientName()})
	der, err := x509.MarshalPKIXPublicKey(&other.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	s := w.sender(func(c *SenderConfig) { c.EncryptionOnly = true; c.RecipientPublicKeyFile = pub })
	r := w.receiver(func(c *ReceiverConfig) {
		c.EncryptionOnly = true
		c.RecipientPrivateKeyFile = filepath.Join(w.downIdentity, "recipient.key")
	})
	for _, d := range s.Tick() {
		if _, err := r.Handle(d); err == nil {
			t.Fatal("exchange for wrong recipient accepted")
		}
	}
	dgs, err := s.Encode("t_0_1", []byte("event"), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Handle(dgs[0]); err == nil {
		t.Fatal("data for wrong recipient accepted")
	}
}

func TestEncryptionOnlyRejectsWrongCurve(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "public.pem")
	writeFile(t, path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	if _, _, err := loadRawPublicKey(path); err == nil {
		t.Fatal("non-P-256 key must be rejected")
	}
}

func TestEncryptionOnlyRecipientExpiry(t *testing.T) {
	w := newWorld(t)
	cert, key := newCert(t, certOpts{name: recipientName(), notBefore: w.clock.Now().Add(-time.Hour), notAfter: w.clock.Now().Add(time.Minute)})
	writePair(t, w.downIdentity, "recipient", key, cert)
	writeCert(t, w.upRecipients, "recipient", cert)
	s := w.sender(func(c *SenderConfig) { c.EncryptionOnly = true })
	r := w.receiver(func(c *ReceiverConfig) { c.EncryptionOnly = true })
	handshake(t, s, r)
	dgs, err := s.Encode("t_0_1", []byte("event"), false)
	if err != nil {
		t.Fatal(err)
	}
	w.clock.Advance(time.Minute + time.Second)
	if _, err := r.Handle(dgs[0]); err == nil {
		t.Fatal("data accepted after recipient certificate expiry")
	}
	if _, err := s.Encode("t_0_2", []byte("event"), false); !errors.Is(err, ErrNotReady) {
		t.Fatalf("sender must pause after recipient certificate expiry: %v", err)
	}
}

func TestEncryptionOnlyRawKeyReload(t *testing.T) {
	w := newWorld(t)
	pub := filepath.Join(t.TempDir(), "recipient.pub")
	writePublic := func() {
		der, err := x509.MarshalPKIXPublicKey(&w.recipKey.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, pub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	writePublic()
	s := w.sender(func(c *SenderConfig) { c.EncryptionOnly = true; c.RecipientPublicKeyFile = pub })
	r := w.receiver(func(c *ReceiverConfig) {
		c.EncryptionOnly = true
		c.RecipientPrivateKeyFile = filepath.Join(w.downIdentity, "recipient.key")
	})
	handshake(t, s, r)
	old, err := s.Encode("t_0_1", []byte("event"), false)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, pub, []byte("invalid"))
	if err := s.Reload(); err == nil {
		t.Fatal("invalid public key reload must fail")
	}
	if _, err := s.Encode("t_0_2", []byte("event"), false); !errors.Is(err, ErrNotReady) {
		t.Fatalf("sender must pause on invalid public key: %v", err)
	}
	if err := os.Remove(pub); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(); err == nil {
		t.Fatal("missing public key reload must fail")
	}
	cert, key := newCert(t, certOpts{name: recipientName()})
	w.recipKey = key
	writePair(t, w.downIdentity, "recipient", key, cert)
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Handle(old[0]); err == nil {
		t.Fatal("old traffic key survived raw recipient key rotation")
	}
	writePublic()
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	handshake(t, s, r)
	next, err := s.Encode("t_0_3", []byte("after rotation"), false)
	if err != nil || len(deliver(t, r, next)) != 1 {
		t.Fatalf("delivery after raw key rotation failed: %v", err)
	}
	writeFile(t, filepath.Join(w.downIdentity, "recipient.key"), []byte("invalid"))
	if err := r.Reload(); err == nil {
		t.Fatal("invalid private key reload must fail")
	}
	if _, err := r.Handle(next[0]); err == nil {
		t.Fatal("receiver retained traffic key after invalid private key reload")
	}
}

func TestLossReorderAndDuplicates(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	payload := bytes.Repeat([]byte("x"), 5000)
	dgs, err := s.Encode("t_0_1", payload, false)
	if err != nil || len(dgs) < 3 {
		t.Fatalf("expected fragmentation: %d, %v", len(dgs), err)
	}
	shuffled := append([][]byte(nil), dgs...)
	rand.New(rand.NewSource(1)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	withDup := append([][]byte{shuffled[0]}, shuffled...)
	if got := deliver(t, r, withDup); len(got) != 1 || !bytes.Equal(got[0].Payload, payload) {
		t.Fatalf("reordered delivery with duplicate failed: %d results", len(got))
	}
	dgs2, _ := s.Encode("t_0_2", payload, false)
	if got := deliver(t, r, dgs2[1:]); len(got) != 0 {
		t.Fatal("incomplete message must not be delivered")
	}
}

func TestReplayIsNotPreventedAtUDPLayer(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	dgs, _ := s.Encode("t_0_1", []byte("once"), false)
	first := deliver(t, r, dgs)
	again := deliver(t, r, dgs)
	if len(first) != 1 || len(again) != 1 {
		t.Fatalf("replayed datagrams are accepted within validity (Kafka dedup mitigates): %d %d", len(first), len(again))
	}
}

func TestTamperedDataIsRejected(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	for _, off := range []int{6, 22, 26, 28, 30, 33, -1} {
		dgs, _ := s.Encode("t_0_1", []byte("payload"), false)
		d := append([]byte(nil), dgs[0]...)
		if off < 0 {
			off = len(d) - 1
		}
		d[off] ^= 0x01
		if res, err := r.Handle(d); err == nil && res.Kind == ResultMessage {
			t.Fatalf("tampered byte %d accepted", off)
		}
	}
}

func TestLegacyAndPlaintextRejected(t *testing.T) {
	w := newWorld(t)
	r := w.receiver()
	legacy := protocol.FormatMessage(protocol.TYPE_CLEARTEXT, "t_0_1", []byte("plain"), 1400)
	if res, err := r.Handle(legacy[0]); err == nil || res.Kind != ResultNone {
		t.Fatal("legacy cleartext datagram must be rejected")
	}
	key := protocol.FormatMessage(protocol.TYPE_KEY_EXCHANGE, "k", []byte("legacy key"), 1400)
	if _, err := r.Handle(key[0]); err == nil {
		t.Fatal("legacy key exchange must be rejected")
	}
	unknownVersion := append([]byte("AGAU"), 2, PacketData)
	if _, err := r.Handle(append(unknownVersion, make([]byte, 40)...)); err == nil {
		t.Fatal("unknown version must be rejected")
	}
}

func TestDataBeforeExchangeIsDroppedAndCounted(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	s.Tick() // exchange produced but lost
	dgs, err := s.Encode("t_0_1", []byte("x"), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("data without key must be dropped")
	}
	if r.Stats().DroppedNoKey == 0 {
		t.Fatal("drop must be counted")
	}
	w.clock.Advance(6 * time.Second)
	for _, d := range s.Tick() {
		r.Handle(d)
	}
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("retransmitted exchange must allow later data")
	}
}

func TestUntrustedSenderRejected(t *testing.T) {
	w := newWorld(t)
	os.Remove(filepath.Join(w.downTrust, "sender.crt"))
	s, r := w.sender(), w.receiver()
	for _, d := range s.Tick() {
		r.Handle(d)
	}
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("unpinned sender accepted")
	}
	if r.Stats().ExchangesRejected == 0 {
		t.Fatal("rejected exchange must be counted")
	}
}

func TestAllowlistEnforcedForDirectPins(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.allowlist, []byte("# nobody\n\nCN=someone-else\n"))
	s, r := w.sender(), w.receiver()
	for _, d := range s.Tick() {
		r.Handle(d)
	}
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("pinned sender outside the allowlist accepted")
	}
}

func TestAllowlistInvalidLineFailsReloadClosed(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	writeFile(t, w.allowlist, []byte("not a dn\n"))
	if err := r.Reload(); err == nil {
		t.Fatal("invalid allowlist must fail reload")
	}
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("keys must be invalidated when the allowlist fails")
	}
}

func TestTamperedExchangeRejected(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	ex := s.Tick()
	last := append([]byte(nil), ex[len(ex)-1]...)
	last[len(last)-60] ^= 0x80 // inside the encapsulated key / ciphertext region
	ex[len(ex)-1] = last
	for _, d := range ex {
		r.Handle(d)
	}
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("tampered exchange accepted")
	}
}

func TestExchangeRepeatAndKeyIDCollision(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	ex := s.Tick()
	deliver(t, r, ex)
	deliver(t, r, ex) // exact repetition is harmless
	if r.Stats().ExchangesRejected != 0 {
		t.Fatal("exact exchange repetition must be accepted")
	}
	other := w.sender()
	forged := other.exchangeWithKeyID(t, s.currentKeyID())
	deliver(t, r, forged)
	if r.Stats().ExchangesRejected == 0 {
		t.Fatal("different exchange for an active key ID must be rejected")
	}
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("existing key must be retained after collision")
	}
}

func TestExchangeMerkleProofRejectsPoisoningFragments(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.PayloadSize = 300 })
	r := w.receiver()
	exchange := s.Tick()
	if len(exchange) < 2 {
		t.Fatalf("expected a fragmented key exchange, got %d fragments", len(exchange))
	}
	first, err := DecodeExchangeFragment(exchange[0])
	if err != nil {
		t.Fatal(err)
	}

	forgedData := append([]byte(nil), first.Data...)
	forgedData[0] ^= 1
	if _, err := r.Handle(encodeExchangeFragment(PacketExchange, ExchangeVersion, first.KeyID,
		first.Root, first.Index, first.Count, first.Proof, forgedData)); err == nil ||
		!strings.Contains(err.Error(), "Merkle proof mismatch") {
		t.Fatalf("conflicting fragment with copied commitment/proof = %v", err)
	}
	if _, err := r.Handle(encodeExchangeFragment(PacketExchange, ExchangeVersion, first.KeyID,
		first.Root, first.Index, first.Count+1, first.Proof, first.Data)); err == nil {
		t.Fatal("fragment with altered count was accepted")
	}
	for _, datagram := range exchange {
		if _, err := r.Handle(datagram); err != nil {
			t.Fatalf("valid exchange was disrupted by a forged fragment: %v", err)
		}
	}
	if got := r.Stats().ExchangesAccepted; got != 1 {
		t.Fatalf("accepted exchanges = %d, want 1", got)
	}
}

func TestExchangeMerkleRootTamperingRejected(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.PayloadSize = 300 })
	r := w.receiver()
	exchange := s.Tick()
	if len(exchange) < 2 {
		t.Fatalf("expected a fragmented key exchange, got %d fragments", len(exchange))
	}
	corrupt := append([]byte(nil), exchange[0]...)
	corrupt[22] ^= 1
	if _, err := r.Handle(corrupt); err == nil {
		t.Fatal("exchange fragment with a modified Merkle root was accepted")
	}
	if stats := r.Stats(); stats.ExchangesAccepted != 0 || stats.ExchangesRejected == 0 {
		t.Fatalf("Merkle root mismatch stats = %+v", stats)
	}
}

func TestTrafficKeyExpiryAndGrace(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.MaxKeyAge = time.Minute })
	r := w.receiver()
	handshake(t, s, r)
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	w.clock.Advance(time.Minute + 4*time.Minute)
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("data within grace must be accepted")
	}
	w.clock.Advance(2 * time.Minute)
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("data after expiry plus grace must be rejected")
	}
}

func TestSenderStopsUsingExpiredKeyAndRotates(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.MaxKeyAge = time.Minute })
	r := w.receiver()
	handshake(t, s, r)
	first := s.currentKeyID()
	w.clock.Advance(61 * time.Second)
	deliver(t, r, s.Tick())
	if s.currentKeyID() == first {
		t.Fatal("expired key must be replaced")
	}
	dgs, err := s.Encode("t_0_1", []byte("x"), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("rotated key must work")
	}
}

func TestReceiverRejectsExcessiveLifetimeAndFutureCreation(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.MaxKeyAge = 2 * time.Hour })
	r := w.receiver()
	deliver(t, r, s.Tick())
	if r.Stats().ExchangesRejected == 0 {
		t.Fatal("lifetime above receiver limit must be rejected")
	}
	future := &testClock{now: w.clock.Now().Add(10 * time.Minute)}
	s2 := w.sender(func(c *SenderConfig) { c.Now = future.Now })
	r2 := w.receiver()
	deliver(t, r2, s2.Tick())
	if r2.Stats().ExchangesRejected == 0 {
		t.Fatal("creation beyond future tolerance must be rejected")
	}
}

func TestPreannounceDelaysUseOfNewKey(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.Preannounce = 10 * time.Second })
	r := w.receiver()
	deliver(t, r, s.Tick())
	if _, err := s.Encode("t_0_1", []byte("x"), false); !errors.Is(err, ErrNotReady) {
		t.Fatalf("data must wait for preannouncement, got %v", err)
	}
	w.clock.Advance(10 * time.Second)
	deliver(t, r, s.Tick())
	dgs, err := s.Encode("t_0_1", []byte("x"), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("data after preannouncement must work")
	}
}

func TestKeyLimitCannotBypassPreannouncement(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(func(c *SenderConfig) {
		c.Preannounce = 10 * time.Second
		c.MaxDatagramsPerKey = 4
	}), w.receiver()
	handshake(t, s, r)
	w.clock.Advance(10 * time.Second)
	deliver(t, r, s.Tick())

	for i := 0; i < 2; i++ {
		if _, err := s.Encode("t_0_1", []byte("x"), false); err != nil {
			t.Fatalf("encode before rotation preparation: %v", err)
		}
	}
	w.clock.Advance(time.Second)
	nextExchange := s.Tick()
	if len(nextExchange) == 0 {
		t.Fatal("sender did not prepare a replacement key based on usage rate")
	}
	for i := 0; i < 2; i++ {
		if _, err := s.Encode("t_0_1", []byte("x"), false); err != nil {
			t.Fatalf("current key should remain usable during preannouncement: %v", err)
		}
	}
	if _, err := s.Encode("t_0_1", []byte("x"), false); !errors.Is(err, ErrNotReady) {
		t.Fatalf("sender used the replacement before preannouncement elapsed: %v", err)
	}

	w.clock.Advance(10 * time.Second)
	deliver(t, r, s.Tick())
	if _, err := s.Encode("t_0_1", []byte("x"), false); err != nil {
		t.Fatalf("sender did not switch after preannouncement: %v", err)
	}
}

func TestPinRemovalInvalidatesKeys(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	os.Remove(filepath.Join(w.downTrust, "sender.crt"))
	if err := r.Reload(); err != nil {
		t.Fatal(err)
	}
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("removed pin must invalidate active keys")
	}
}

func TestPinDuplicateCopiesRetainTrust(t *testing.T) {
	w := newWorld(t)
	writeCert(t, w.downTrust, "sender-copy", w.senderCert)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	os.Remove(filepath.Join(w.downTrust, "sender.crt"))
	r.Reload()
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("a remaining copy of the pin must retain trust")
	}
}

func TestUnreadablePinDirectoryFailsClosed(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	os.RemoveAll(w.downTrust)
	if err := r.Reload(); err == nil {
		t.Fatal("unreadable pin directory must report failure")
	}
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 0 {
		t.Fatal("pin directory failure must invalidate keys")
	}
}

func TestRecipientRotationAndRemoval(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	oldKeyID := s.currentKeyID()
	newCertR, newKeyR := newCert(t, certOpts{name: recipientName(), notBefore: w.clock.Now().Add(-time.Minute)})
	writePair(t, w.downIdentity, "recipient-2", newKeyR, newCertR)
	r.Reload()
	writeCert(t, w.upRecipients, "recipient-2", newCertR)
	s.Reload()
	deliver(t, r, s.Tick())
	if s.currentKeyID() == oldKeyID {
		t.Fatal("new recipient certificate must trigger a new key")
	}
	dgs, _ := s.Encode("t_0_1", []byte("new"), false)
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("data under the new recipient key must be accepted")
	}
	// Remove the old recipient pair downstream: the old key becomes unusable.
	os.Remove(filepath.Join(w.downIdentity, "recipient.crt"))
	os.Remove(filepath.Join(w.downIdentity, "recipient.key"))
	r.Reload()
	if r.hasKey(oldKeyID) {
		t.Fatal("removing the recipient pair must invalidate its keys")
	}
}

func TestSenderCertificateRotationWithoutRestart(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(), w.receiver()
	handshake(t, s, r)
	newSender, newSenderKey := newCert(t, certOpts{name: senderName(), notBefore: w.clock.Now().Add(-time.Minute)})
	writeCert(t, w.downTrust, "sender-2", newSender)
	r.Reload()
	writePair(t, w.upIdentity, "sender-2", newSenderKey, newSender)
	s.Reload()
	if s.SelectedSender() != Fingerprint(newSender) {
		t.Fatal("upstream must select the new sender certificate")
	}
	deliver(t, r, s.Tick())
	dgs, _ := s.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, dgs); len(got) != 1 {
		t.Fatal("data after sender rotation must be accepted")
	}
}

func TestPreissuedSenderCertificatesAcrossTenYears(t *testing.T) {
	w := newWorld(t)
	for _, path := range []string{
		filepath.Join(w.upIdentity, "sender.crt"),
		filepath.Join(w.upIdentity, "sender.key"),
		filepath.Join(w.downTrust, "sender.crt"),
		filepath.Join(w.downIdentity, "recipient.crt"),
		filepath.Join(w.downIdentity, "recipient.key"),
		filepath.Join(w.upRecipients, "recipient.crt"),
	} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	start := w.clock.Now().Add(-time.Minute)
	const year = 365 * 24 * time.Hour
	recipient, recipientKey := newCert(t, certOpts{
		name: recipientName(), notBefore: start, notAfter: start.Add(11 * year),
	})
	writePair(t, w.downIdentity, "recipient", recipientKey, recipient)
	writeCert(t, w.upRecipients, "recipient", recipient)
	var senders []*x509.Certificate
	for i := 0; i < 10; i++ {
		begin := start.Add(time.Duration(i) * year)
		cert, key := newCert(t, certOpts{
			name: senderName(), notBefore: begin, notAfter: begin.Add(year + 14*24*time.Hour),
		})
		name := fmt.Sprintf("sender-%02d", i)
		writePair(t, w.upIdentity, name, key, cert)
		writeCert(t, w.downTrust, name, cert)
		senders = append(senders, cert)
	}
	s := w.sender(func(c *SenderConfig) {
		c.SenderMaxExpired, c.RecipientMaxExpired = 0, 0
	})
	r := w.receiver(func(c *ReceiverConfig) {
		c.SenderMaxExpired, c.RecipientMaxExpired = 0, 0
	})
	for i, cert := range senders {
		if i > 0 {
			w.clock.Advance(year)
		}
		if got := s.SelectedSender(); got != Fingerprint(cert) {
			t.Fatalf("year %d: selected wrong sender certificate", i+1)
		}
		handshake(t, s, r)
		dgs, err := s.Encode(fmt.Sprintf("t_0_%d", i), []byte("event"), false)
		if err != nil {
			t.Fatalf("year %d: encode: %v", i+1, err)
		}
		if got := deliver(t, r, dgs); len(got) != 1 {
			t.Fatalf("year %d: delivery count = %d", i+1, len(got))
		}
	}
	w.clock.Advance(year - 2*time.Minute)
	if got := s.SelectedSender(); got != Fingerprint(senders[9]) {
		t.Fatal("last pre-issued certificate was not selected near the end of year 10")
	}
	handshake(t, s, r)
	dgs, err := s.Encode("t_0_10", []byte("event"), false)
	if err != nil || len(deliver(t, r, dgs)) != 1 {
		t.Fatalf("delivery near the end of year 10 failed: %v", err)
	}
}

func TestSenderPausesWithoutRecipientCertificate(t *testing.T) {
	w := newWorld(t)
	os.Remove(filepath.Join(w.upRecipients, "recipient.crt"))
	var reports []string
	s := w.sender(func(c *SenderConfig) {
		c.Report = func(sev Severity, cat Category, msg string) { reports = append(reports, msg) }
	})
	if ex := s.Tick(); len(ex) != 0 {
		t.Fatal("no exchange possible without recipient certificate")
	}
	if _, err := s.Encode("t_0_1", []byte("x"), false); !errors.Is(err, ErrNotReady) {
		t.Fatalf("expected ErrNotReady, got %v", err)
	}
	if len(reports) == 0 {
		t.Fatal("missing recipient certificate must be reported")
	}
	if sev, msg := s.Condition(); sev != SeverityError || !strings.Contains(msg, "no usable recipient certificate") {
		t.Fatalf("Condition() = %v, %q", sev, msg)
	}
	writeCert(t, w.upRecipients, "recipient", w.recipCert)
	s.Reload()
	if sev, msg := s.Condition(); msg != "" {
		t.Fatalf("condition must clear after recovery, got %v %q", sev, msg)
	}
}

func TestDatagramLimitTriggersRotation(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.MaxDatagramsPerKey = 4 })
	r := w.receiver()
	handshake(t, s, r)
	first := s.currentKeyID()
	for i := 0; i < 6; i++ {
		deliver(t, r, s.Tick())
		dgs, err := s.Encode("t_0_1", []byte("x"), false)
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		if got := deliver(t, r, dgs); len(got) != 1 {
			t.Fatalf("message %d not delivered", i)
		}
	}
	if s.currentKeyID() == first {
		t.Fatal("datagram limit must rotate the key")
	}
}

func TestMessageIDTooLongForPacket(t *testing.T) {
	w := newWorld(t)
	s, r := w.sender(func(c *SenderConfig) { c.PayloadSize = 256 }), w.receiver()
	handshake(t, s, r)
	if _, err := s.Encode(strings.Repeat("i", 300), []byte("x"), false); err == nil {
		t.Fatal("message ID that cannot fit must be an error")
	}
}

func TestMultipleUpstreams(t *testing.T) {
	w := newWorld(t)
	otherDir := t.TempDir()
	otherName := senderName()
	otherName.CommonName = "upstream-2"
	otherCert, otherKey := newCert(t, certOpts{name: otherName})
	writePair(t, otherDir, "s", otherKey, otherCert)
	writeCert(t, w.downTrust, "upstream-2", otherCert)
	writeFile(t, w.allowlist, []byte(testSenderDN+"\nCN=upstream-2,OU=Diode,O=Example\n"))
	s1, r := w.sender(), w.receiver()
	s2 := w.sender(func(c *SenderConfig) {
		c.IdentityDir = otherDir
		c.SenderDN = mustDN(t, "CN=upstream-2,OU=Diode,O=Example")
	})
	handshake(t, s1, r)
	handshake(t, s2, r)
	d1, _ := s1.Encode("a_0_1", []byte("one"), false)
	d2, _ := s2.Encode("b_0_1", []byte("two"), false)
	got := deliver(t, r, append(d1, d2...))
	if len(got) != 2 || got[0].SenderDN == got[1].SenderDN {
		t.Fatalf("expected two independent senders, got %+v", got)
	}
}

func TestRestartUsesFreshKeyID(t *testing.T) {
	w := newWorld(t)
	s1, r := w.sender(), w.receiver()
	handshake(t, s1, r)
	s2 := w.sender()
	handshake(t, s2, r)
	if s1.currentKeyID() == s2.currentKeyID() {
		t.Fatal("restart must generate a fresh key ID")
	}
	d, _ := s2.Encode("t_0_1", []byte("x"), false)
	if got := deliver(t, r, d); len(got) != 1 {
		t.Fatal("restarted sender must be accepted")
	}
}

func TestPerSenderKeyLimit(t *testing.T) {
	w := newWorld(t)
	r := w.receiver(func(c *ReceiverConfig) { c.MaxKeysPerSender = 1 })
	handshake(t, w.sender(), r)
	deliver(t, r, w.sender().Tick())
	if r.Stats().ExchangesRejected == 0 {
		t.Fatal("exchange beyond the per-sender key limit must be rejected")
	}
}

func TestIncompleteExchangeLimit(t *testing.T) {
	w := newWorld(t)
	s := w.sender(func(c *SenderConfig) { c.PayloadSize = 300 })
	r := w.receiver(func(c *ReceiverConfig) { c.MaxIncompleteExchanges = 1 })
	a := s.Tick()
	b := w.sender(func(c *SenderConfig) { c.PayloadSize = 300 }).Tick()
	if len(a) < 2 || len(b) < 2 {
		t.Fatal("expected fragmented exchanges")
	}
	if _, err := r.Handle(a[0]); err != nil {
		t.Fatal(err)
	}
	w.clock.Advance(time.Second)
	if _, err := r.Handle(b[0]); err != nil {
		t.Fatal(err)
	}
	for _, d := range b[1:] {
		if _, err := r.Handle(d); err != nil {
			t.Fatal(err)
		}
	}
	if r.Stats().ExchangesAccepted != 1 {
		t.Fatal("new exchange must be admitted by evicting the oldest incomplete exchange")
	}
	for _, d := range a {
		if _, err := r.Handle(d); err != nil {
			t.Fatal(err)
		}
	}
	if r.Stats().ExchangesAccepted != 2 {
		t.Fatal("legitimate retransmission must be admitted after cache eviction")
	}
}

func TestStatusRateLimitAndLabels(t *testing.T) {
	w := newWorld(t)
	r := w.receiver(func(c *ReceiverConfig) { c.StatusBurstDatagrams = 2; c.StatusDatagramsPerSecond = 1 })
	d := EncodeStatus(CategoryCertificate, SeverityWarning, "expired certificate in use", 1400)
	var accepted int
	for i := 0; i < 3; i++ {
		res, err := r.Handle(d)
		if err == nil && res.Kind == ResultStatus {
			accepted++
			if !strings.Contains(res.Status.Label(), "unauthenticated") {
				t.Fatal("status must be labelled unauthenticated")
			}
		}
	}
	if accepted != 2 {
		t.Fatalf("accepted %d status datagrams, want 2", accepted)
	}
	w.clock.Advance(time.Second)
	if res, err := r.Handle(d); err != nil || res.Kind != ResultStatus {
		t.Fatal("status allowance must refill")
	}
}
