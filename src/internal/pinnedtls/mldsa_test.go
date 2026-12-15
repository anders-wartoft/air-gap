package pinnedtls

import (
	"bytes"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"net"
	"path/filepath"
	"testing"
)

func TestMLDSAPinnedHandshakeAndRotation(t *testing.T) {
	dir := t.TempDir()
	clientTrust, serverTrust := t.TempDir(), t.TempDir()
	for _, spec := range []struct {
		name, role, trust string
	}{
		{"client", "client", serverTrust},
		{"server", "server", clientTrust},
		{"replacement", "client", ""},
	} {
		args := []string{"--generate-tls-key", "--tls-key-output-dir=" + dir,
			"--tls-key-name=" + spec.name, "--tls-key-role=" + spec.role,
			"--tls-key-algorithm=mldsa65"}
		if spec.trust != "" {
			args = append(args, "--json-file-dir="+spec.trust)
		}
		if handled, err := GenerateCommand(args, spec.role, io.Discard); !handled || err != nil {
			t.Fatalf("generate %s: handled=%t error=%v", spec.name, handled, err)
		}
	}
	if handled, err := GenerateCommand([]string{"--generate-tls-key", "--tls-key-output-dir=" + dir,
		"--tls-key-name=classical", "--tls-key-role=client"}, "client", io.Discard); !handled || err != nil {
		t.Fatalf("generate classical key: handled=%t error=%v", handled, err)
	}
	prepare := func(name, trust string, server bool) *Snapshot {
		t.Helper()
		snapshot, err := Prepare(filepath.Join(dir, name+"-1.crt"),
			filepath.Join(dir, name+"-1.key"), trust, server)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	client := prepare("client", clientTrust, false)
	server := prepare("server", serverTrust, true)
	replacement := prepare("replacement", clientTrust, false)
	classical := prepare("classical", clientTrust, false)
	if _, ok := client.config.Certificates[0].Leaf.PublicKey.(*mldsa.PublicKey); !ok {
		t.Fatal("generated key is not ML-DSA")
	}
	if _, _, err := server.authorize(tls.ConnectionState{PeerCertificates: []*x509.Certificate{
		classical.config.Certificates[0].Leaf,
	}}); err == nil {
		t.Fatal("untrusted classical identity accepted")
	}
	wrongLevel, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidatePublicKey(wrongLevel.Public()); err == nil {
		t.Fatal("ML-DSA-44 identity accepted")
	}
	client.RequireHybridKeyExchange()
	server.RequireHybridKeyExchange()
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	clientConn := tls.Client(left, client.config)
	serverConn := tls.Server(right, server.config)
	errs := make(chan error, 1)
	go func() { errs <- serverConn.Handshake() }()
	if err := clientConn.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	if clientConn.ConnectionState().CurveID != tls.X25519MLKEM768 {
		t.Fatal("handshake did not negotiate hybrid key exchange")
	}

	manager, err := NewManager(server)
	if err != nil {
		t.Fatal(err)
	}
	downgrade := RotationMessage{Version: 1, Kind: "request", Old: client.Identity(), New: classical.Identity(),
		Peer: "client-1", Nonce: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		Public: base64.StdEncoding.EncodeToString(classical.config.Certificates[0].Leaf.RawSubjectPublicKeyInfo)}
	downgrade.ID = rotationID(downgrade.Old, downgrade.New)
	if err := SignRotation(&downgrade, classical.config.Certificates[0].PrivateKey); err != nil {
		t.Fatal(err)
	}
	if err := manager.CommitRotation(downgrade, serverTrust, true); err == nil {
		t.Fatal("ML-DSA rotation authorized a classical replacement")
	}
	message := RotationMessage{Version: 1, Kind: "request", Old: client.Identity(), New: replacement.Identity(),
		Peer: "client-1", Nonce: base64.StdEncoding.EncodeToString(make([]byte, 32)),
		Public: base64.StdEncoding.EncodeToString(replacement.config.Certificates[0].Leaf.RawSubjectPublicKeyInfo)}
	message.ID = rotationID(message.Old, message.New)
	if err := SignRotation(&message, replacement.config.Certificates[0].PrivateKey); err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	if err := WriteRotation(&wire, message); err != nil {
		t.Fatal(err)
	}
	decoded, err := ReadRotation(&wire)
	if err != nil {
		t.Fatal(err)
	}
	decoded.Peer = "other"
	if _, err := verifyRotation(decoded); err == nil {
		t.Fatal("tampered rotation accepted")
	}
	go func() {
		session := &RotationSession{}
		for i := 0; i < 2; i++ {
			request, err := ReadRotation(serverConn)
			if err != nil {
				errs <- err
				return
			}
			response := manager.HandleRotation(session, serverConn, request, serverTrust, true)
			if err := WriteRotation(serverConn, response); err != nil {
				errs <- err
				return
			}
		}
		errs <- nil
	}()
	if _, err := RequestRotation(clientConn, client.config, replacement); err != nil {
		t.Fatal(err)
	}
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	if err := SavePendingClient(clientTrust, client.config, replacement); err != nil {
		t.Fatal(err)
	}
	restored, pending, err := RestorePendingClient(clientTrust, replacement)
	if err != nil || !pending || restored.Identity() != client.Identity() {
		t.Fatalf("restore pending ML-DSA identity: pending=%v error=%v", pending, err)
	}
}
