// Package calibrationdocker is TC-62: `upstream --calibrate` and
// `downstream --calibrate` run the combined calibration (legacy TCP, confirmed
// TCP, then UDP with an end-to-end check) against a real Kafka broker over
// loopback. It runs inside the TC-62 container.
package calibrationdocker

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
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
	"sitia.nu/airgap/src/configure"
)

type process struct {
	cmd    *exec.Cmd
	done   chan struct{}
	log    string
	exit   int
	waited error
}

func start(t *testing.T, role string, args ...string) *process {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), role+".log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(os.Getenv("AIRGAP_TEST_BIN_DIR"), role), args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	p := &process{cmd: cmd, done: make(chan struct{}), log: logPath}
	go func() {
		p.waited = cmd.Wait()
		if exit, ok := p.waited.(*exec.ExitError); ok {
			p.exit = exit.ExitCode()
		}
		log.Close()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				cmd.Process.Kill()
				<-p.done
			}
		}
		if t.Failed() {
			t.Logf("%s %v log:\n%s", role, args, p.output())
		}
	})
	return p
}

func (p *process) output() string {
	data, _ := os.ReadFile(p.log)
	return string(data)
}

// wait returns the exit status, failing the test if the process outlives
// timeout.
func (p *process) wait(t *testing.T, timeout time.Duration) int {
	t.Helper()
	select {
	case <-p.done:
		if p.waited != nil && p.exit == 0 {
			t.Fatalf("wait: %v", p.waited)
		}
		return p.exit
	case <-time.After(timeout):
		t.Fatalf("process did not exit within %s:\n%s", timeout, p.output())
		return -1
	}
}

func (p *process) waitLog(t *testing.T, marker string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(p.output(), marker) {
			return
		}
		select {
		case <-p.done:
			t.Fatalf("process exited before logging %q:\n%s", marker, p.output())
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Fatalf("process did not log %q within %s", marker, timeout)
}

func freePort(t *testing.T, network string) int {
	t.Helper()
	if network == "udp" {
		conn, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		return conn.LocalAddr().(*net.UDPAddr).Port
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// selfSigned writes a certificate and unencrypted key for CN=downstream with
// a 127.0.0.1 SAN.
func selfSigned(t *testing.T, dir, name string) (cert, key string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "downstream"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:              []string{"downstream"},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, key = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	return cert, key
}

type fixture struct {
	dir, broker            string
	source, wire, dest     string
	udpPort, controlPort   int
	serverCert, serverKey  string
	upstream, downstream   string
	upOptions, downOptions string
	output                 string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	broker := os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")
	if broker == "" || os.Getenv("AIRGAP_TEST_BIN_DIR") == "" {
		t.Skip("Docker Kafka broker and Linux binaries are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	prefix := fmt.Sprintf("tc62-%d", time.Now().UnixNano())
	f := &fixture{
		dir: t.TempDir(), broker: broker,
		source: prefix + "-source", wire: prefix + "-wire", dest: prefix + "-received",
		udpPort: freePort(t, "udp"), controlPort: freePort(t, "tcp"),
	}
	req := kmsg.NewPtrCreateTopicsRequest()
	for name, partitions := range map[string]int32{f.source: 3, f.dest: 2} {
		req.Topics = append(req.Topics, kmsg.CreateTopicsRequestTopic{Topic: name, NumPartitions: partitions, ReplicationFactor: 1})
	}
	reply, err := req.RequestWith(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range reply.Topics {
		if topic.ErrorCode != 0 {
			t.Fatalf("create topic %s: code %d", topic.Topic, topic.ErrorCode)
		}
	}
	f.serverCert, f.serverKey = selfSigned(t, f.dir, "server")
	f.output = filepath.Join(f.dir, "out", "calibration.json")
	if err := os.Mkdir(filepath.Dir(f.output), 0700); err != nil {
		t.Fatal(err)
	}
	// UDP installation files as airgap-configure writes them: the TCP TLS
	// settings are preserved in comments and must be used by TCP trials.
	f.writeProperties(t, "udp", f.serverCert, true)
	f.writeOptions(t, f.options(nil), f.options(nil))
	return f
}

// writeProperties writes both sides' installation files. trustCert is the
// certificate upstream trusts for downstream's TCP TLS listener.
func (f *fixture) writeProperties(t *testing.T, transport, trustCert string, preserved bool) {
	t.Helper()
	tls := func(lines ...string) string {
		var b strings.Builder
		for _, l := range lines {
			if preserved {
				b.WriteString("# airgap-configure: ")
			}
			b.WriteString(l + "\n")
		}
		return b.String()
	}
	up := fmt.Sprintf(`id=tc62-upstream
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=%s
source=kafka
bootstrapServers=%s
topic=%s
topicTranslations={"%s":"%s"}
groupID=%s-group
sendingThreads=[{"now":0}]
payloadSize=1400
eps=500
kafkaChannelBufferSize=4
lostEventDirectory=%s
`, f.udpPort, transport, f.broker, f.source, f.source, f.wire, f.source, t.TempDir()) +
		tls("tcpTLSEnabled=true", "tcpTLSCAFile="+trustCert, "tcpTLSServerCNRegex=^downstream$")
	down := fmt.Sprintf(`id=tc62-downstream
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=%s
target=kafka
bootstrapServers=%s
topicTranslations={"%s":"%s"}
mtu=1500
batchSize=1
numWorkers=1
`, f.udpPort, transport, f.broker, f.wire, f.dest) +
		tls("tcpTLSCertFile="+f.serverCert, "tcpTLSKeyFile="+f.serverKey)
	f.upstream, f.downstream = filepath.Join(f.dir, "upstream.properties"), filepath.Join(f.dir, "downstream.properties")
	for path, data := range map[string]string{f.upstream: up, f.downstream: down} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// options returns small shared options; control options are set per side by
// writeOptions. Overrides replace top-level groups.
func (f *fixture) options(overrides map[string]any) map[string]any {
	o := map[string]any{
		"topics": []string{f.source},
		"kafka": map[string]any{
			"pollSizes": []int{4, 256}, "batchSizes": []int{1, 128}, "ackModes": []int{32}, "ackWindows": []int{256},
			"repetitions": 1, "warmupSeconds": 1, "durationSeconds": 3, "drainSeconds": 20, "maxBacklogRecords": 5000,
		},
		"udp": map[string]any{
			"rates": []int{2000, 4000}, "durationSeconds": 2, "drainSeconds": 2,
			"workerCounts": []int{1, 2}, "initialWorkers": 2,
		},
	}
	for k, v := range overrides {
		o[k] = v
	}
	return o
}

func (f *fixture) writeOptions(t *testing.T, up, down map[string]any) {
	t.Helper()
	write := func(name string, o map[string]any, control map[string]any) string {
		merged := map[string]any{}
		for k, v := range o {
			merged[k] = v
		}
		control["port"] = f.controlPort
		merged["control"] = control
		data, err := json.Marshal(merged)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(f.dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	f.upOptions = write("upstream-options.json", up, map[string]any{
		"helperAddress": "127.0.0.1", "connectTimeoutSeconds": 30, "reconnectTimeoutSeconds": 10})
	f.downOptions = write("downstream-options.json", down, map[string]any{
		"listenAddress": "127.0.0.1", "firstClientTimeoutSeconds": 30, "reconnectTimeoutSeconds": 10})
}

func (f *fixture) helper(t *testing.T) *process {
	t.Helper()
	p := start(t, "downstream", "--calibrate", f.downstream, "--options="+f.downOptions)
	p.waitLog(t, "calibration helper listening", 30*time.Second)
	return p
}

func (f *fixture) calibrate(t *testing.T) *process {
	t.Helper()
	return start(t, "upstream", "--calibrate", f.upstream, "--options="+f.upOptions, "--output="+f.output)
}

func (f *fixture) partial() string {
	return strings.TrimSuffix(f.output, ".json") + ".partial.json"
}

type profile struct {
	Status string           `json:"status"`
	Reason string           `json:"reason"`
	Values map[string]int64 `json:"values"`
}

func readResult(t *testing.T, path string) map[string]map[string]profile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Errorf("%s is not owner-only: %v %v", path, info.Mode(), err)
	}
	var doc struct {
		SchemaVersion int                           `json:"schemaVersion"`
		Topics        map[string]map[string]profile `json:"topics"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, data)
	}
	if doc.SchemaVersion != 2 {
		t.Fatalf("schemaVersion = %d", doc.SchemaVersion)
	}
	if _, err := configure.ParseCalibration(data); err != nil {
		t.Fatalf("airgap-configure rejects %s: %v\n%s", path, err, data)
	}
	return doc.Topics
}

func TestCombinedCalibration(t *testing.T) {
	f := newFixture(t)
	helper := f.helper(t)
	up := f.calibrate(t)
	if code := up.wait(t, 280*time.Second); code != 0 {
		t.Fatalf("upstream --calibrate exited %d:\n%s", code, up.output())
	}
	if code := helper.wait(t, 30*time.Second); code != 0 {
		t.Fatalf("downstream --calibrate exited %d after calibration finished", code)
	}
	topics := readResult(t, f.output)
	if len(topics) != 1 {
		t.Fatalf("topics = %v", topics)
	}
	got := topics[f.source]
	for _, name := range []string{"legacyTcp", "confirmedTcp", "udp"} {
		if got[name].Status != "success" {
			t.Fatalf("%s = %+v", name, got[name])
		}
	}
	legacy, confirmed, udp := got["legacyTcp"].Values, got["confirmedTcp"].Values, got["udp"].Values
	if !in(legacy["kafkaChannelBufferSize"], 4, 256) || !in(legacy["batchSize"], 1, 128) {
		t.Errorf("legacy values outside the candidates: %v", legacy)
	}
	if confirmed["tcpAckMode"] != 32 || confirmed["tcpAckMaxInFlight"] != 256 {
		t.Errorf("confirmed values outside the candidates: %v", confirmed)
	}
	if udp["datagramsPerSecond"] < 1 || udp["datagramsPerSecond"] > 4000 || !in(udp["numWorkers"], 1, 2) ||
		udp["bytesPerSecond"] != udp["datagramsPerSecond"]*1400 || udp["burstDatagrams"] != 32 {
		t.Errorf("udp values: %v", udp)
	}
	if _, err := os.Stat(f.partial()); !os.IsNotExist(err) {
		t.Errorf("complete calibration left a partial result: %v", err)
	}
	out := up.output()
	for _, want := range []string{"legacyTcp", "confirmedTcp", "udp", "end-to-end",
		"authentication, encryption, and compression overhead are not measured"} {
		if !strings.Contains(out, want) {
			t.Errorf("upstream output lacks %q", want)
		}
	}
	if strings.Index(out, "stage confirmedTcp") < strings.Index(out, "stage legacyTcp") ||
		strings.Index(out, "stage udp") < strings.Index(out, "stage confirmedTcp") {
		t.Errorf("stages did not run legacy TCP, confirmed TCP, then UDP")
	}
	// The installation files are unchanged.
	if data, _ := os.ReadFile(f.downstream); !strings.Contains(string(data), "batchSize=1\n") {
		t.Errorf("downstream properties changed:\n%s", data)
	}
}

func in(v int64, allowed ...int64) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// TestConfiguredTLSIsUsedWithoutFallback makes upstream trust the wrong
// certificate: TCP trials must fail instead of falling back to plaintext,
// and UDP is skipped without legacy Kafka recommendations.
func TestConfiguredTLSIsUsedWithoutFallback(t *testing.T) {
	f := newFixture(t)
	wrong, _ := selfSigned(t, f.dir, "wrong")
	f.writeProperties(t, "tcp", wrong, false)
	short := f.options(map[string]any{"kafka": map[string]any{
		"pollSizes": []int{4}, "batchSizes": []int{1}, "ackModes": []int{32}, "ackWindows": []int{256},
		"repetitions": 1, "warmupSeconds": 0, "durationSeconds": 2, "drainSeconds": 5,
	}})
	f.writeOptions(t, short, short)
	helper := f.helper(t)
	up := f.calibrate(t)
	if code := up.wait(t, 200*time.Second); code == 0 {
		t.Fatal("calibration succeeded although upstream does not trust downstream's TLS certificate")
	}
	helper.wait(t, 30*time.Second)
	if _, err := os.Stat(f.output); !os.IsNotExist(err) {
		t.Fatalf("failed calibration wrote the requested output: %v", err)
	}
	got := readResult(t, f.partial())[f.source]
	for _, name := range []string{"legacyTcp", "confirmedTcp"} {
		if got[name].Status != "failed" || !strings.Contains(got[name].Reason, "certificate") {
			t.Errorf("%s = %+v", name, got[name])
		}
	}
	if got["udp"].Status != "skipped" || !strings.Contains(got["udp"].Reason, "legacy") {
		t.Errorf("udp = %+v", got["udp"])
	}
}

func TestConflictingOptionsStopBothSides(t *testing.T) {
	f := newFixture(t)
	down := f.options(map[string]any{"udp": map[string]any{"rates": []int{3000}}})
	f.writeOptions(t, f.options(nil), down)
	helper := f.helper(t)
	up := f.calibrate(t)
	if code := up.wait(t, 60*time.Second); code == 0 || !strings.Contains(up.output(), "udp.rates") {
		t.Fatalf("upstream with conflicting options exited %d:\n%s", code, up.output())
	}
	if code := helper.wait(t, 30*time.Second); code == 0 || !strings.Contains(helper.output(), "udp.rates") {
		t.Fatalf("helper with conflicting options exited %d:\n%s", code, helper.output())
	}
	if _, err := os.Stat(f.output); !os.IsNotExist(err) {
		t.Fatalf("conflicting calibration wrote output: %v", err)
	}
}

func TestMissingHelperWritesPartialResult(t *testing.T) {
	f := newFixture(t)
	o := f.options(nil)
	f.writeOptions(t, o, o)
	data, _ := os.ReadFile(f.upOptions)
	data = []byte(strings.Replace(string(data), `"connectTimeoutSeconds":30`, `"connectTimeoutSeconds":3`, 1))
	if err := os.WriteFile(f.upOptions, data, 0600); err != nil {
		t.Fatal(err)
	}
	up := f.calibrate(t)
	if code := up.wait(t, 60*time.Second); code == 0 || !strings.Contains(up.output(), "helper") {
		t.Fatalf("calibration without a helper exited %d:\n%s", code, up.output())
	}
	got := readResult(t, f.partial())[f.source]
	for name, p := range got {
		if p.Status == "success" || p.Reason == "" {
			t.Errorf("%s without helper = %+v", name, p)
		}
	}
	if _, err := os.Stat(f.output); !os.IsNotExist(err) {
		t.Fatalf("failed calibration wrote the requested output: %v", err)
	}
}

func TestInvalidArgumentsAreRejected(t *testing.T) {
	f := newFixture(t)
	bad := filepath.Join(f.dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"udp":{"ratez":[1000]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		role, want string
		args       []string
	}{
		{"upstream", "--rates", []string{"--calibrate", f.upstream, "--rates=1000"}},
		{"upstream", "udp.ratez", []string{"--calibrate", f.upstream, "--options=" + bad}},
		{"downstream", "--output", []string{"--calibrate", f.downstream, "--options=" + f.downOptions, "--output=x.json"}},
		{"downstream", "udp.ratez", []string{"--calibrate", f.downstream, "--options=" + bad}},
	}
	for _, c := range cases {
		p := start(t, c.role, c.args...)
		if code := p.wait(t, 30*time.Second); code == 0 || !strings.Contains(p.output(), c.want) {
			t.Errorf("%s %v exited %d without naming %q:\n%s", c.role, c.args, code, c.want, p.output())
		}
	}
}
