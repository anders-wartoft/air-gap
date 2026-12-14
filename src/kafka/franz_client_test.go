package kafka

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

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
