package tlspolicy

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

func TestRequireMLDSAPeerHandshake(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "classical CA"},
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
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	issue := func(pq bool) tls.Certificate {
		t.Helper()
		var key crypto.Signer
		if pq {
			key, err = mldsa.GenerateKey(mldsa.MLDSA65())
		} else {
			key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		}
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{
			SerialNumber: big.NewInt(2), DNSNames: []string{"localhost"},
			NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
			KeyUsage:    x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), caKey)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	}
	pq, classic := issue(true), issue(false)
	for _, test := range []struct {
		name                string
		server, client      tls.Certificate
		noClient, untrusted bool
		priorError          bool
		wantClientError     bool
		wantServerError     bool
	}{
		{name: "both ML-DSA", server: pq, client: pq},
		{name: "classical server rejected", server: classic, client: pq, wantClientError: true},
		{name: "classical client rejected", server: pq, client: classic, wantServerError: true},
		{name: "missing client rejected", server: pq, noClient: true, wantServerError: true},
		{name: "untrusted CA rejected", server: pq, client: pq, untrusted: true, wantClientError: true},
		{name: "existing verifier rejects", server: pq, client: pq, priorError: true, wantClientError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			serverConfig := &tls.Config{Certificates: []tls.Certificate{test.server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
			clientConfig := &tls.Config{RootCAs: pool, ServerName: "localhost"}
			if !test.noClient {
				clientConfig.Certificates = []tls.Certificate{test.client}
			}
			if test.untrusted {
				clientConfig.RootCAs = x509.NewCertPool()
			}
			if test.priorError {
				clientConfig.VerifyConnection = func(tls.ConnectionState) error { return errors.New("original verifier rejected") }
			}
			RequireMLDSAPeer(serverConfig)
			RequireMLDSAPeer(clientConfig)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			serverResult := make(chan error, 1)
			go func() {
				server, err := listener.Accept()
				if err != nil {
					serverResult <- err
					return
				}
				defer server.Close()
				if err := server.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					serverResult <- err
					return
				}
				serverResult <- tls.Server(server, serverConfig).Handshake()
			}()
			client, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			deadline := time.Now().Add(5 * time.Second)
			if err := client.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			clientErr := tls.Client(client, clientConfig).Handshake()
			serverErr := <-serverResult
			if test.wantClientError && clientErr == nil {
				t.Fatal("client accepted invalid server")
			}
			if test.wantServerError && serverErr == nil {
				t.Fatal("server accepted invalid client")
			}
			if !test.wantClientError && !test.wantServerError && (clientErr != nil || serverErr != nil) {
				t.Fatalf("client error: %v; server error: %v", clientErr, serverErr)
			}
			if test.priorError && !strings.Contains(clientErr.Error(), "original verifier rejected") {
				t.Fatalf("original verification error was lost: %v", clientErr)
			}
		})
	}
}
