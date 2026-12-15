package downstream

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sitia.nu/airgap/src/upstream"
)

func TestCATLSWithMLDSAServerCertificate(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	server := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		DNSNames: []string{"localhost"}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, server, ca, serverKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath, caPath := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key"), filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0600); err != nil {
		t.Fatal(err)
	}
	down := defaultConfiguration()
	down.transport, down.tcpTLSCertFile, down.tcpTLSKeyFile, down.tcpTLSCAFile = "tcp", certPath, keyPath, caPath
	down.tcpTLSClientAuth, down.tcpTLSAuthMode = "require", "ca"
	down.tcpTLSRequireMLDSAPeer, down.tcpTLSRequireHybridKeyExchange = true, true
	serverConfig, err := down.BuildTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "upstream.properties")
	config := "transport=tcp\ntcpTLSEnabled=true\ntcpTLSCAFile=" + caPath +
		"\ntcpTLSCertFile=" + certPath + "\ntcpTLSKeyFile=" + keyPath +
		"\ntcpTLSRequireMLDSAPeer=true\ntcpTLSRequireHybridKeyExchange=true\n"
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	up, err := upstream.ReadParameters(configPath, upstream.DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	clientConfig, err := up.BuildTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	classicDER, err := x509.CreateCertificate(rand.Reader, server, ca, caKey.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	classic, err := x509.ParseCertificate(classicDER)
	if err != nil {
		t.Fatal(err)
	}
	classicState := tls.ConnectionState{PeerCertificates: []*x509.Certificate{classic}}
	for name, config := range map[string]*tls.Config{"upstream": clientConfig, "downstream": serverConfig} {
		if config.VerifyConnection == nil {
			t.Fatalf("%s did not install the ML-DSA verifier", name)
		}
		if err := config.VerifyConnection(classicState); err == nil || !strings.Contains(err.Error(), "must use ML-DSA") {
			t.Fatalf("%s accepted a trusted classical peer: %v", name, err)
		}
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
	serverTLS := tls.Server(serverConn, serverConfig)
	clientTLS := tls.Client(clientConn, clientConfig)
	serverResult := make(chan error, 1)
	go func() { serverResult <- serverTLS.Handshake() }()
	if err := clientTLS.Handshake(); err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	if err := <-serverResult; err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	if _, ok := clientTLS.ConnectionState().PeerCertificates[0].PublicKey.(*mldsa.PublicKey); !ok {
		t.Fatal("server did not authenticate with its ML-DSA certificate")
	}
	if clientTLS.ConnectionState().CurveID != tls.X25519MLKEM768 {
		t.Fatal("connection did not negotiate the required hybrid key exchange")
	}
}
