package pqkafkadocker

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const work = "/airgap/work"
const broker = "kafka:9092"

type process struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
	log  string
}

func start(t *testing.T, name, executable string, args []string, env ...string) *process {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), name+".log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	p := &process{cmd: cmd, done: make(chan struct{}), log: logPath}
	go func() {
		p.err = cmd.Wait()
		log.Close()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				<-p.done
			}
		}
		if t.Failed() {
			data, _ := os.ReadFile(logPath)
			t.Logf("%s log:\n%s", name, data)
		}
	})
	return p
}

func (p *process) waitLog(t *testing.T, text string) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		log, err := os.ReadFile(p.log)
		if err == nil && bytes.Contains(log, []byte(text)) {
			return
		}
		select {
		case <-p.done:
			t.Fatalf("process exited before %q: %v", text, p.err)
		default:
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("process did not log %q", text)
}

func TestHybridKafkaEndToEnd(t *testing.T) {
	if os.Getenv("AIRGAP_TC67_RUN") != "1" {
		t.Skip("TC-67 requires its isolated Docker environment")
	}
	ca, err := os.ReadFile(work + "/certs/ca.crt")
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid CA")
	}
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: "kafka",
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	}
	fullPQ := os.Getenv("AIRGAP_TC68_RUN") == "1"
	if fullPQ {
		clientCert, err := tls.LoadX509KeyPair(work+"/certs/client.crt", work+"/certs/client.key")
		if err != nil {
			t.Fatal(err)
		}
		tlsConfig.Certificates = []tls.Certificate{clientCert}
	}
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	var conn *tls.Conn
	for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); {
		conn, err = tls.DialWithDialer(dialer, "tcp", broker, tlsConfig)
		if err == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if err != nil {
		t.Fatalf("hybrid Kafka TLS handshake: %v", err)
	}
	if conn.ConnectionState().CurveID != tls.X25519MLKEM768 {
		t.Fatal("Kafka did not negotiate X25519MLKEM768")
	}
	if fullPQ {
		if _, ok := conn.ConnectionState().PeerCertificates[0].PublicKey.(*mldsa.PublicKey); !ok {
			t.Fatal("Kafka did not authenticate with an ML-DSA certificate")
		}
	}
	conn.Close()
	if fullPQ {
		noCertificate := tlsConfig.Clone()
		noCertificate.Certificates = nil
		conn, err := tls.DialWithDialer(dialer, "tcp", broker, noCertificate)
		if err == nil {
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			_, err = conn.Read(make([]byte, 1))
			conn.Close()
		}
		if err == nil {
			t.Fatal("Kafka accepted a client without a certificate")
		}
		if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
			t.Fatalf("Kafka did not explicitly reject the missing client certificate: %v", err)
		}
		t.Log("Kafka rejected a client without a certificate")
	}
	classical := tlsConfig.Clone()
	classical.CurvePreferences = []tls.CurveID{tls.X25519}
	if conn, err := tls.DialWithDialer(dialer, "tcp", broker, classical); err == nil {
		conn.Close()
		t.Fatal("Kafka accepted a classical-only TLS handshake")
	}
	t.Log("Kafka negotiated X25519MLKEM768 and rejected a classical-only handshake")

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	client, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.DialTLSConfig(tlsConfig))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	request := kmsg.NewPtrCreateTopicsRequest()
	for _, name := range []string{"source", "transfer", "dedup", "gaps", "internal"} {
		request.Topics = append(request.Topics, kmsg.CreateTopicsRequestTopic{
			Topic: name, NumPartitions: 1, ReplicationFactor: 1,
		})
	}
	reply, err := request.RequestWith(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range reply.Topics {
		if topic.ErrorCode != 0 {
			t.Fatalf("create topic %s: Kafka error %d", topic.Topic, topic.ErrorCode)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	common := fmt.Sprintf(`nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=tcp
bootstrapServers=%s
certFile=%s/certs/client.crt
keyFile=%s/certs/client.key
caFile=%s/certs/ca.crt
kafkaTLSRequireHybridKeyExchange=true
logLevel=INFO
`, port, broker, work, work, work)
	dir := t.TempDir()
	var upTLS, downTLS string
	var goEnv []string
	dedupEnv := []string{"AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE=true"}
	if fullPQ {
		upTLS = fmt.Sprintf(`tcpTLSEnabled=true
tcpTLSCAFile=%s/certs/ca.crt
tcpTLSCertFile=%s/certs/upstream.crt
tcpTLSKeyFile=%s/certs/upstream.key
tcpTLSServerCNRegex=^downstream$
tcpTLSRequireHybridKeyExchange=true
tcpTLSRequireMLDSAPeer=true
`, work, work, work)
		downTLS = fmt.Sprintf(`tcpTLSCAFile=%s/certs/ca.crt
tcpTLSCertFile=%s/certs/downstream.crt
tcpTLSKeyFile=%s/certs/downstream.key
tcpTLSClientAuth=require
tcpTLSClientCNRegex=^upstream$
tcpTLSRequireHybridKeyExchange=true
tcpTLSRequireMLDSAPeer=true
`, work, work, work)
		goEnv = []string{"AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER=true"}
		dedupEnv = []string{"AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY=true",
			"KAFKA_SSL_KEYSTORE_LOCATION=" + work + "/certs/client.p12",
			"KAFKA_SSL_KEYSTORE_PASSWORD=changeit", "KAFKA_SSL_KEY_PASSWORD=changeit", "KAFKA_SSL_KEYSTORE_TYPE=PKCS12"}
	}
	downConfig := filepath.Join(dir, "downstream.properties")
	upConfig := filepath.Join(dir, "upstream.properties")
	if err := os.WriteFile(downConfig, []byte(common+downTLS+`id=tc67-downstream
target=kafka
topic=transfer
internalTopic=internal
topicTranslations={"source":"transfer"}
`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upConfig, []byte(common+upTLS+`id=tc67-upstream
source=kafka
topic=source
groupID=tc67-upstream
from=1970-01-01T00:00:00+00:00
sendingThreads=[{"now":0}]
payloadSize=1400
`), 0600); err != nil {
		t.Fatal(err)
	}
	down := start(t, "downstream", work+"/bin/downstream", []string{downConfig}, goEnv...)
	down.waitLog(t, "TCP listener started")
	up := start(t, "upstream", work+"/bin/upstream", []string{upConfig}, goEnv...)
	up.waitLog(t, "now up and running")
	dedupEnv = append(dedupEnv,
		"BOOTSTRAP_SERVERS="+broker, "APPLICATION_ID=tc67-dedup", "RAW_TOPICS=transfer",
		"CLEAN_TOPIC=dedup", "GAP_TOPIC=gaps", "STATE_DIR_CONFIG="+dir+"/state",
		"WINDOW_SIZE=1000", "MAX_WINDOWS=10", "GAP_EMIT_INTERVAL_SEC=60",
		"KAFKA_SECURITY_PROTOCOL=SSL", "KAFKA_SSL_TRUSTSTORE_LOCATION="+work+"/certs/truststore.p12",
		"KAFKA_SSL_TRUSTSTORE_PASSWORD=changeit", "KAFKA_SSL_TRUSTSTORE_TYPE=PKCS12")
	start(t, "dedup", "java", []string{"-Dlog4j.configurationFile=" + work + "/log4j2.xml", "-jar", work + "/dedup.jar"}, dedupEnv...)
	for i := 0; i < 5; i++ {
		if err := client.ProduceSync(ctx, &kgo.Record{Topic: "source", Value: fmt.Appendf(nil, "event-%d", i)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	raw := readValues(t, ctx, tlsConfig, "transfer", 5)
	if len(raw) != 5 {
		t.Fatalf("got %d raw records", len(raw))
	}
	if err := client.ProduceSync(ctx, &kgo.Record{Topic: "transfer", Key: raw[0].Key, Value: raw[0].Value}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	if err := client.ProduceSync(ctx, &kgo.Record{Topic: "source", Value: []byte("sentinel")}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	clean := readValues(t, ctx, tlsConfig, "dedup", 6)
	got := make(map[string]int)
	for _, record := range clean {
		got[string(record.Value)]++
	}
	for i := 0; i < 5; i++ {
		if n := got[fmt.Sprintf("event-%d", i)]; n != 1 {
			t.Fatalf("event-%d delivered %d times: %v", i, n, got)
		}
	}
	if got["sentinel"] != 1 || len(got) != 6 {
		t.Fatalf("unexpected dedup output: %v", got)
	}
	t.Log("upstream, downstream and dedup delivered all records and removed the injected duplicate")
}

func readValues(t *testing.T, ctx context.Context, cfg *tls.Config, topic string, count int) []*kgo.Record {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.DialTLSConfig(cfg),
		kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var records []*kgo.Record
	for len(records) < count {
		if err := ctx.Err(); err != nil {
			t.Fatalf("timed out consuming %s: received %d/%d: %v", topic, len(records), count, err)
		}
		fetches := client.PollFetches(ctx)
		for _, fetchErr := range fetches.Errors() {
			if ctx.Err() == nil && !strings.Contains(fetchErr.Err.Error(), "context canceled") {
				t.Fatalf("consume %s: %v", topic, fetchErr.Err)
			}
		}
		fetches.EachRecord(func(record *kgo.Record) {
			records = append(records, record)
		})
	}
	return records
}
