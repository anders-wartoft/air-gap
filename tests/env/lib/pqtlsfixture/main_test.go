package main

import (
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGeneratedMutualHybridTLS(t *testing.T) {
	dir := t.TempDir()
	if err := generate(dir); err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid CA")
	}
	clientCert, err := tls.LoadX509KeyPair(filepath.Join(dir, "upstream.crt"), filepath.Join(dir, "upstream.key"))
	if err != nil {
		t.Fatal(err)
	}
	serverCert, err := tls.LoadX509KeyPair(filepath.Join(dir, "downstream.crt"), filepath.Join(dir, "downstream.key"))
	if err != nil {
		t.Fatal(err)
	}
	serverConn, clientConn := net.Pipe()
	defer serverConn.Close()
	defer clientConn.Close()
	if err := serverConn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := clientConn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	server := tls.Server(serverConn, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{serverCert},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	})
	client := tls.Client(clientConn, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{clientCert},
		ServerName: "downstream", RootCAs: roots,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	})
	result := make(chan error, 1)
	go func() { result <- server.Handshake() }()
	if err := client.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	for _, connection := range []*tls.Conn{client, server} {
		state := connection.ConnectionState()
		if state.CurveID != tls.X25519MLKEM768 {
			t.Fatalf("unexpected group: %v", state.CurveID)
		}
		key, ok := state.PeerCertificates[0].PublicKey.(*mldsa.PublicKey)
		if !ok || key.Parameters() != mldsa.MLDSA65() {
			t.Fatal("peer did not use ML-DSA-65")
		}
	}
}
