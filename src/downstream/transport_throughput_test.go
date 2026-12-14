package downstream

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/upstream"
)

func TestTCPRequireHybridKeyExchange(t *testing.T) {
	fixture := httptest.NewTLSServer(nil)
	cert := fixture.TLS.Certificates[0]
	fixture.Close()
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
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
	upPath := filepath.Join(dir, "upstream.properties")
	props := fmt.Sprintf("transport=tcp\ntcpTLSEnabled=true\ntcpTLSCAFile=%s\ntcpTLSRequireHybridKeyExchange=true\n", certPath)
	if err := os.WriteFile(upPath, []byte(props), 0600); err != nil {
		t.Fatal(err)
	}
	up, err := upstream.ReadParameters(upPath, upstream.DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	client, err := up.BuildTLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	down := defaultConfiguration()
	down.transport, down.tcpTLSCertFile, down.tcpTLSKeyFile = "tcp", certPath, keyPath
	down.tcpTLSRequireHybridKeyExchange = true
	server, err := down.BuildTLSConfig()
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name            string
		classicalClient bool
		classicalServer bool
		wantSuccess     bool
	}{
		{name: "both hybrid", wantSuccess: true},
		{name: "classical client rejected", classicalClient: true},
		{name: "classical server rejected", classicalServer: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			clientConfig, serverConfig := client.Clone(), server.Clone()
			if test.classicalClient {
				clientConfig.CurvePreferences = []tls.CurveID{tls.X25519}
			}
			if test.classicalServer {
				serverConfig.CurvePreferences = []tls.CurveID{tls.X25519}
			}
			listener, err := tls.Listen("tcp", "127.0.0.1:0", serverConfig)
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
				serverResult <- conn.(*tls.Conn).Handshake()
			}()
			conn, clientErr := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", listener.Addr().String(), clientConfig)
			if conn != nil {
				if got := conn.ConnectionState().CurveID; got != tls.X25519MLKEM768 {
					t.Errorf("negotiated group %s", got)
				}
				conn.Close()
			}
			serverErr := <-serverResult
			if test.wantSuccess && (clientErr != nil || serverErr != nil) {
				t.Fatalf("hybrid handshake failed: client=%v server=%v", clientErr, serverErr)
			}
			if !test.wantSuccess && (clientErr == nil || serverErr == nil) {
				t.Fatalf("classical peer accepted: client=%v server=%v", clientErr, serverErr)
			}
		})
	}
}

func TestTCPHandshakeReportsNegotiatedKeyExchange(t *testing.T) {
	var logs bytes.Buffer
	writer, level, format := logging.StdLogger.Writer(), Logger.GetLogLevel(), Logger.GetFormat()
	logging.StdLogger.SetOutput(&logs)
	Logger.SetLogLevel("DEBUG")
	if err := Logger.SetFormat("text"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		logging.StdLogger.SetOutput(writer)
		Logger.SetLogLevel(level)
		if err := Logger.SetFormat(format); err != nil {
			t.Error(err)
		}
	})

	certServer := httptest.NewTLSServer(nil)
	cert := certServer.TLS.Certificates[0]
	certServer.Close()
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	for _, group := range []tls.CurveID{tls.X25519MLKEM768, tls.X25519} {
		t.Run(group.String(), func(t *testing.T) {
			logs.Reset()
			receiver := &TCPAdapter{
				maxConnections: 1,
				tlsConfig: &tls.Config{
					Certificates: []tls.Certificate{cert},
					MinVersion:   tls.VersionTLS13, CurvePreferences: []tls.CurveID{group},
				},
			}
			received := make(chan struct{}, 1)
			receiver.Listen("127.0.0.1", 0, 0, func([]byte) {
				received <- struct{}{}
			}, 1500, make(chan struct{}))
			sender, err := upstream.NewTCPAdapter(receiver.listener.Addr().String(), &tls.Config{
				RootCAs: roots, ServerName: "example.com",
				MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519},
			})
			if err != nil {
				receiver.Close()
				t.Fatal(err)
			}
			err = sender.SendMessages(protocol.FormatMessage(protocol.TYPE_CLEARTEXT, "test_0_1", []byte("test"), 1500))
			if err == nil {
				select {
				case <-received:
				case <-time.After(5 * time.Second):
					err = fmt.Errorf("receiver did not receive the test message")
				}
			}
			sender.Close()
			receiver.Close()
			if err != nil {
				t.Fatal(err)
			}
			text := logs.String()
			for _, prefix := range []string{"[TLS upstream] Connected to ", "[TLS downstream] Handshake complete with "} {
				start := strings.Index(text, prefix)
				if start < 0 {
					t.Fatalf("missing %q in logs:\n%s", prefix, text)
				}
				line := strings.SplitN(text[start:], "\n", 2)[0]
				if !strings.Contains(line, "key exchange "+group.String()) {
					t.Errorf("negotiated group missing from %q", line)
				}
			}
		})
	}
}

// TC-51 isolates transport throughput from Kafka, rate limits and deduplication.
func TestTransportThroughput(t *testing.T) {
	if os.Getenv("AIRGAP_TRANSPORT_PERF") != "1" {
		t.Skip("run TC-51 to measure transport throughput")
	}
	const count = 20000
	const minEPS = 5000
	for _, mode := range []string{"tcp", "tls12", "tls13"} {
		t.Run(mode, func(t *testing.T) {
			receiver := &TCPAdapter{maxConnections: 1}
			var clientTLS *tls.Config
			if mode != "tcp" {
				server := httptest.NewTLSServer(nil)
				cert := server.TLS.Certificates[0]
				server.Close()
				leaf, err := x509.ParseCertificate(cert.Certificate[0])
				if err != nil {
					t.Fatal(err)
				}
				roots := x509.NewCertPool()
				roots.AddCert(leaf)
				version := uint16(tls.VersionTLS13)
				if mode == "tls12" {
					version = tls.VersionTLS12
				}
				receiver.tlsConfig = &tls.Config{
					Certificates: []tls.Certificate{cert},
					MinVersion:   version, MaxVersion: version,
				}
				clientTLS = &tls.Config{
					RootCAs: roots, ServerName: "example.com",
					MinVersion: version, MaxVersion: version,
				}
			}
			payload := bytes.Repeat([]byte("x"), 256)
			cache := protocol.CreateMessageCache()
			done := make(chan struct{})
			var received int
			var validationErr error
			receiver.Listen("127.0.0.1", 0, 0, func(frame []byte) {
				_, id, value, err := protocol.ParseMessage(frame, cache)
				if validationErr == nil {
					if err != nil {
						validationErr = err
					} else if id != fmt.Sprintf("perf_0_%d", received) || !bytes.Equal(value, payload) {
						validationErr = fmt.Errorf("record %d: unexpected ID %q or payload", received, id)
					}
				}
				received++
				if received == count {
					close(done)
				}
			}, 1500, make(chan struct{}))
			defer receiver.Close()
			sender, err := upstream.NewTCPAdapter(receiver.listener.Addr().String(), clientTLS)
			if err != nil {
				t.Fatal(err)
			}
			defer sender.Close()
			frames := make([][][]byte, count)
			for i := range frames {
				frames[i] = protocol.FormatMessage(protocol.TYPE_CLEARTEXT, "perf_0_"+strconv.Itoa(i), payload, 1500)
			}
			start := time.Now()
			for _, messages := range frames {
				if err := sender.SendMessages(messages); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("receiver did not deliver all records")
			}
			elapsed := time.Since(start)
			if validationErr != nil {
				t.Fatal(validationErr)
			}
			eps := float64(count) / elapsed.Seconds()
			t.Logf("%s: %d records, 256-byte payload, %s, %.0f EPS (minimum %d)",
				strings.ToUpper(mode), count, elapsed, eps, minEPS)
			if eps < minEPS {
				t.Errorf("throughput %.0f EPS is below %d; check for per-frame blocking", eps, minEPS)
			}
		})
	}
}
