package kafka

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

func TestKafkaTLSWithMLDSACertificates(t *testing.T) {
	t.Setenv("AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER", "true")
	previous := tlsConfigParameters
	previousHybrid := requireHybridKeyExchange.Load()
	t.Cleanup(func() {
		tlsConfigParameters = previous
		requireHybridKeyExchange.Store(previousHybrid)
	})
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
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	certDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath, caPath := filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key"), filepath.Join(dir, "ca.crt")
	for path, block := range map[string]*pem.Block{
		certPath: {Type: "CERTIFICATE", Bytes: certDER},
		keyPath:  {Type: "PRIVATE KEY", Bytes: keyDER},
		caPath:   {Type: "CERTIFICATE", Bytes: caDER},
	} {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
	}
	serverCert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{serverCert}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	result := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			result <- err
			return
		}
		defer conn.Close()
		if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err == nil {
			tlsConn := conn.(*tls.Conn)
			err = tlsConn.Handshake()
			if err == nil {
				state := tlsConn.ConnectionState()
				if len(state.PeerCertificates) == 0 {
					err = fmt.Errorf("client presented no certificate")
				} else if _, ok := state.PeerCertificates[0].PublicKey.(*mldsa.PublicKey); !ok {
					err = fmt.Errorf("client certificate does not use ML-DSA")
				} else if state.CurveID != tls.X25519MLKEM768 {
					err = fmt.Errorf("unexpected key exchange %s", state.CurveID)
				}
			}
		}
		result <- err
	}()
	if _, err := SetTLSConfigParameters(certPath, keyPath, caPath, ""); err != nil {
		t.Fatal(err)
	}
	SetRequireHybridKeyExchange(true, true)
	opts, err := FranzClientOptions(listener.Addr().String(), "test")
	if err != nil {
		t.Fatal(err)
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Ping(ctx) }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Kafka TLS handshake timed out")
	}
	cancel()
	<-done
}

func TestKafkaMLDSAPeerRejectsClassicalServer(t *testing.T) {
	previous := tlsConfigParameters
	previousHybrid := requireHybridKeyExchange.Load()
	t.Cleanup(func() {
		tlsConfigParameters = previous
		requireHybridKeyExchange.Store(previousHybrid)
	})
	t.Setenv("AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER", "true")
	tlsConfigParameters = nil
	SetRequireHybridKeyExchange(false, false)
	if _, err := FranzClientOptions("127.0.0.1:9092", "test"); err == nil {
		t.Fatal("ML-DSA peer policy accepted plaintext Kafka")
	}
	fixture := httptest.NewTLSServer(nil)
	cert := fixture.TLS.Certificates[0]
	fixture.Close()
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key")
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := SetTLSConfigParameters(certPath, keyPath, certPath, ""); err != nil {
		t.Fatal(err)
	}
	SetRequireHybridKeyExchange(false, true)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverResult := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverResult <- err
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			serverResult <- err
			return
		}
		var data [1]byte
		_, err = conn.Read(data[:])
		serverResult <- err
	}()
	opts, err := FranzClientOptions(listener.Addr().String(), "test")
	if err != nil {
		t.Fatal(err)
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go client.Ping(ctx)
	select {
	case err := <-serverResult:
		if err == nil || !strings.Contains(err.Error(), "bad certificate") {
			t.Fatalf("classical TLS server was not rejected by client: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Kafka TLS handshake timed out")
	}
	t.Setenv("AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER", "invalid")
	if _, err := FranzClientOptions("127.0.0.1:9092", "test"); err == nil {
		t.Fatal("invalid ML-DSA peer policy accepted")
	}
}

func TestKafkaHybridKeyExchange(t *testing.T) {
	previous := tlsConfigParameters
	previousHybrid := requireHybridKeyExchange.Load()
	t.Cleanup(func() {
		tlsConfigParameters = previous
		requireHybridKeyExchange.Store(previousHybrid)
	})
	tlsConfigParameters = nil
	SetRequireHybridKeyExchange(true, false)
	if _, err := FranzClientOptions("127.0.0.1:9092", "test"); err == nil || !strings.Contains(err.Error(), "requires Kafka TLS") {
		t.Fatalf("plaintext configuration was not rejected: %v", err)
	}

	fixture := httptest.NewTLSServer(nil)
	cert := fixture.TLS.Certificates[0]
	fixture.Close()
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key")
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := SetTLSConfigParameters(certPath, keyPath, certPath, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := FranzClientOptions("127.0.0.1:9092", "test"); err == nil {
		t.Fatal("stale TLS parameters bypassed the current plaintext configuration")
	}
	for _, test := range []struct {
		name        string
		policy      string
		group       tls.CurveID
		version     uint16
		wantSuccess bool
	}{
		{"hybrid required", "true", tls.X25519MLKEM768, tls.VersionTLS13, true},
		{"classical rejected", "true", tls.X25519, tls.VersionTLS13, false},
		{"TLS 1.2 rejected", "true", tls.X25519, tls.VersionTLS12, false},
		{"classical compatible", "false", tls.X25519, tls.VersionTLS13, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			SetRequireHybridKeyExchange(test.policy == "true", true)
			listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
				Certificates: []tls.Certificate{cert},
				MinVersion:   test.version, MaxVersion: test.version, CurvePreferences: []tls.CurveID{test.group},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			result := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					result <- err
					return
				}
				defer conn.Close()
				if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
					result <- err
					return
				}
				tlsConn := conn.(*tls.Conn)
				if err := tlsConn.Handshake(); err != nil {
					result <- err
					return
				}
				if tlsConn.ConnectionState().CurveID != test.group {
					result <- fmt.Errorf("unexpected key exchange %s", tlsConn.ConnectionState().CurveID)
					return
				}
				result <- nil
			}()
			opts, err := FranzClientOptions(listener.Addr().String(), "test")
			if err != nil {
				t.Fatal(err)
			}
			client, err := kgo.NewClient(opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			done := make(chan struct{})
			go func() { defer close(done); _ = client.Ping(ctx) }()
			select {
			case err := <-result:
				if (err == nil) != test.wantSuccess {
					t.Errorf("TLS handshake error = %v, want success %t", err, test.wantSuccess)
				}
			case <-ctx.Done():
				t.Error("Kafka TLS handshake timed out")
			}
			cancel()
			<-done
		})
	}
}

func TestHybridKeyExchangeEnvironmentPrecedence(t *testing.T) {
	const componentEnv = "AIRGAP_CREATE_KAFKA_TLS_REQUIRE_HYBRID_KEY_EXCHANGE"
	t.Setenv("AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE", "true")
	got, err := HybridKeyExchangeFromEnvironment(false, componentEnv)
	if err != nil || !got {
		t.Fatalf("global override = %t, %v", got, err)
	}

	t.Setenv(componentEnv, "false")
	got, err = HybridKeyExchangeFromEnvironment(true, componentEnv)
	if err != nil || got {
		t.Fatalf("component override = %t, %v", got, err)
	}
	t.Setenv(componentEnv, "invalid")
	if _, err = HybridKeyExchangeFromEnvironment(false, componentEnv); err == nil {
		t.Fatal("invalid policy was accepted")
	}
	t.Setenv(componentEnv, "")
	got, err = HybridKeyExchangeFromEnvironment(false, componentEnv)
	if err != nil || !got {
		t.Fatalf("empty component override = %t, %v", got, err)
	}
}

func TestKafkaHybridEnvironmentWithoutComponentConfiguration(t *testing.T) {
	previous := requireHybridKeyExchange.Swap(nil)
	t.Cleanup(func() { requireHybridKeyExchange.Store(previous) })
	t.Setenv("AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE", "invalid")
	if _, err := FranzClientOptions("127.0.0.1:9092", "test"); err == nil {
		t.Fatal("invalid global policy was accepted")
	}
}

func TestMLDSAPeerEnvironmentPrecedence(t *testing.T) {
	const componentEnv = "AIRGAP_CREATE_KAFKA_TLS_REQUIRE_MLDSA_PEER"
	t.Setenv("AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER", "true")
	got, err := MLDSAPeerFromEnvironment(false, componentEnv)
	if err != nil || !got {
		t.Fatalf("global override = %t, %v", got, err)
	}
	t.Setenv(componentEnv, "false")
	got, err = MLDSAPeerFromEnvironment(true, componentEnv)
	if err != nil || got {
		t.Fatalf("component override = %t, %v", got, err)
	}
	t.Setenv(componentEnv, "invalid")
	if _, err = MLDSAPeerFromEnvironment(false, componentEnv); err == nil {
		t.Fatal("invalid policy was accepted")
	}
}

func TestConfiguredMLDSAPeerPolicyTakesPrecedence(t *testing.T) {
	previousParams := tlsConfigParameters
	previousHybrid := requireHybridKeyExchange.Load()
	previousMLDSA := requireMLDSAPeer.Load()
	t.Cleanup(func() {
		tlsConfigParameters = previousParams
		requireHybridKeyExchange.Store(previousHybrid)
		requireMLDSAPeer.Store(previousMLDSA)
	})
	tlsConfigParameters = nil
	SetRequireHybridKeyExchange(false, false)

	// The component's resolved property wins over the raw environment.
	t.Setenv("AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER", "invalid")
	SetRequireMLDSAPeer(false)
	if _, err := FranzClientOptions("127.0.0.1:9092", "test"); err != nil {
		t.Fatalf("configured policy did not take precedence: %v", err)
	}
	SetRequireMLDSAPeer(true)
	if _, err := FranzClientOptions("127.0.0.1:9092", "test"); err == nil ||
		!strings.Contains(err.Error(), "kafkaTLSRequireMLDSAPeer requires Kafka TLS") {
		t.Fatalf("plaintext configuration was not rejected: %v", err)
	}
}
