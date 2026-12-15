// Package udpauthdocker is TC-60: authenticated UDP between real upstream,
// downstream and resend processes and Kafka, using OpenSSL-generated
// certificates. It runs inside the TC-60 Docker container.
package udpauthdocker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

type process struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
	log  string
}

func start(t *testing.T, role, name, config string) *process {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name+".properties")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, name+".log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(os.Getenv("AIRGAP_TEST_BIN_DIR"), role), path)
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
			cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				cmd.Process.Kill()
				<-p.done
			}
		}
		if t.Failed() {
			t.Logf("%s log:\n%s", name, p.output())
		}
	})
	return p
}

func (p *process) output() string {
	data, _ := os.ReadFile(p.log)
	return string(data)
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
			if strings.Contains(p.output(), marker) {
				return
			}
			t.Fatalf("process exited before logging %q: %v", marker, p.err)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process did not log %q", marker)
}

func (p *process) wait(t *testing.T, timeout time.Duration) error {
	t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(timeout):
		t.Fatalf("process did not exit within %s", timeout)
		return nil
	}
}

func openssl(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.Command("openssl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("openssl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

const leafExtensions = "basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyAgreement\n"

// selfSigned writes base.crt and an unencrypted PKCS#8 base.key into dir.
func selfSigned(t *testing.T, dir, base, subject string) {
	t.Helper()
	openssl(t, "req", "-x509", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes",
		"-keyout", filepath.Join(dir, base+".key"), "-out", filepath.Join(dir, base+".crt"), "-days", "2",
		"-subj", subject, "-addext", "basicConstraints=critical,CA:FALSE",
		"-addext", "keyUsage=critical,digitalSignature,keyAgreement")
	chmodKey(t, filepath.Join(dir, base+".key"))
}

// caSigned issues base.crt/base.key into dir from the CA in caDir.
func caSigned(t *testing.T, caDir, dir, base, subject string) {
	t.Helper()
	work := t.TempDir()
	csr, ext := filepath.Join(work, base+".csr"), filepath.Join(work, "ext.cnf")
	if err := os.WriteFile(ext, []byte(leafExtensions), 0600); err != nil {
		t.Fatal(err)
	}
	openssl(t, "req", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes",
		"-keyout", filepath.Join(dir, base+".key"), "-out", csr, "-subj", subject)
	openssl(t, "x509", "-req", "-in", csr, "-CA", filepath.Join(caDir, "ca.crt"), "-CAkey", filepath.Join(caDir, "ca.key"),
		"-CAcreateserial", "-out", filepath.Join(dir, base+".crt"), "-days", "2", "-extfile", ext)
	chmodKey(t, filepath.Join(dir, base+".key"))
}

func chmodKey(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
}

// subject extracts the DN with airgap-cert-subject, as provisioning does.
func subject(t *testing.T, cert string) string {
	t.Helper()
	out, err := exec.Command(filepath.Join(os.Getenv("AIRGAP_TEST_BIN_DIR"), "airgap-cert-subject"), cert).Output()
	if err != nil {
		t.Fatalf("airgap-cert-subject %s: %v", cert, err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func mkdirs(t *testing.T, root string, names ...string) map[string]string {
	t.Helper()
	dirs := map[string]string{}
	for _, n := range names {
		dirs[n] = filepath.Join(root, n)
		if err := os.MkdirAll(dirs[n], 0700); err != nil {
			t.Fatal(err)
		}
	}
	return dirs
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0644); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	ctx    context.Context
	client *kgo.Client
	broker string
	prefix string
	dest   string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	broker := os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")
	if broker == "" || os.Getenv("AIRGAP_TEST_BIN_DIR") == "" {
		t.Skip("Docker Kafka broker and Linux binaries are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	t.Cleanup(cancel)
	client, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	prefix := fmt.Sprintf("tc60-%d", time.Now().UnixNano())
	return &fixture{ctx: ctx, client: client, broker: broker, prefix: prefix, dest: prefix + "-received"}
}

func (f *fixture) topic(name string) string { return f.prefix + "-" + name }

func (f *fixture) createTopics(t *testing.T, names ...string) {
	t.Helper()
	req := kmsg.NewPtrCreateTopicsRequest()
	for _, name := range names {
		req.Topics = append(req.Topics, kmsg.CreateTopicsRequestTopic{Topic: name, NumPartitions: 1, ReplicationFactor: 1})
	}
	reply, err := req.RequestWith(f.ctx, f.client)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range reply.Topics {
		if topic.ErrorCode != 0 {
			t.Fatalf("create topic %s: code %d", topic.Topic, topic.ErrorCode)
		}
	}
}

func (f *fixture) produce(t *testing.T, topic, prefix string, from, to int) {
	t.Helper()
	var records []*kgo.Record
	for i := from; i < to; i++ {
		records = append(records, &kgo.Record{Topic: topic, Value: fmt.Appendf(nil, "%s-%d", prefix, i)})
	}
	if err := f.client.ProduceSync(f.ctx, records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
}

// waitReceived reads the destination topic until every wanted value has been
// seen at least the given number of times, and returns all value counts.
func (f *fixture) waitReceived(t *testing.T, want map[string]int, timeout time.Duration) map[string]int {
	t.Helper()
	reader, err := kgo.NewClient(kgo.SeedBrokers(f.broker), kgo.ConsumeTopics(f.dest),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	got := map[string]int{}
	deadline := time.Now().Add(timeout)
	for {
		satisfied := true
		for v, n := range want {
			satisfied = satisfied && got[v] >= n
		}
		if satisfied {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("destination did not receive %v within %s; got %v", want, timeout, got)
		}
		ctx, cancel := context.WithTimeout(f.ctx, time.Second)
		fetches := reader.PollFetches(ctx)
		cancel()
		fetches.EachRecord(func(r *kgo.Record) { got[string(r.Value)]++ })
	}
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).Port
}

func values(prefix string, from, to int) map[string]int {
	m := map[string]int{}
	for i := from; i < to; i++ {
		m[fmt.Sprintf("%s-%d", prefix, i)] = 1
	}
	return m
}

func (f *fixture) downstream(t *testing.T, name string, port int, translations, auth string) *process {
	p := start(t, "downstream", name, fmt.Sprintf(`id=%s
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=udp
target=kafka
bootstrapServers=%s
topic=%s
topicTranslations=%s
mtu=1500
logLevel=INFO
%s`, name, port, f.broker, f.dest, translations, auth))
	p.waitLog(t, "Using UDP receiver adapter", 20*time.Second)
	return p
}

func (f *fixture) upstream(t *testing.T, name, topic string, port int, auth string) *process {
	return start(t, "upstream", name, fmt.Sprintf(`id=%s
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=udp
source=kafka
bootstrapServers=%s
topic=%s
groupID=%s
sendingThreads=[{"now":0}]
payloadSize=1400
logLevel=INFO
%s`, name, port, f.broker, topic, topic, auth))
}

func senderAuth(dn, recipientDN, identity, recipients string) string {
	return fmt.Sprintf(`udpAuthEnabled=true
udpAuthSenderDN=%s
udpAuthRecipientDN=%s
udpAuthIdentityDir=%s
udpAuthRecipientCertDir=%s
udpAuthPreannounceSeconds=2
udpAuthExchangeIntervalSeconds=1
udpAuthDirectoryCheckSeconds=2
`, dn, recipientDN, identity, recipients)
}

func TestEncryptionOnlyProcesses(t *testing.T) {
	for _, raw := range []bool{false, true} {
		t.Run(fmt.Sprintf("raw=%t", raw), func(t *testing.T) {
			f := setup(t)
			d := mkdirs(t, t.TempDir(), "recipient", "public")
			selfSigned(t, d["recipient"], "recipient", "/O=TC64/CN=downstream")
			cert := filepath.Join(d["recipient"], "recipient.crt")
			copyFile(t, cert, filepath.Join(d["public"], "recipient.crt"))
			common := "udpAuthEnabled=true\nudpAuthMode=encryption-only\nudpAuthDirectoryCheckSeconds=2\n"
			var sender, receiver string
			if raw {
				pub := filepath.Join(d["public"], "recipient.pub")
				openssl(t, "pkey", "-in", filepath.Join(d["recipient"], "recipient.key"), "-pubout", "-out", pub)
				sender = common + "udpAuthRecipientPublicKeyFile=" + pub + "\n"
				receiver = common + "udpAuthRecipientPrivateKeyFile=" + filepath.Join(d["recipient"], "recipient.key") + "\n"
			} else {
				dn := subject(t, cert)
				sender = common + "udpAuthRecipientDN=" + dn + "\nudpAuthRecipientCertDir=" + d["public"] + "\n"
				receiver = common + "udpAuthRecipientDN=" + dn + "\nudpAuthIdentityDir=" + d["recipient"] + "\n"
			}
			sender += "udpAuthPreannounceSeconds=2\nudpAuthExchangeIntervalSeconds=1\n"
			topic := f.topic("source")
			f.createTopics(t, topic, f.dest)
			port := freeUDPPort(t)
			down := f.downstream(t, "tc64-down", port, fmt.Sprintf(`{"%s":"%s"}`, topic, f.dest), receiver)
			down.waitLog(t, "UDP senders are not authenticated", 10*time.Second)
			f.produce(t, topic, "encrypted", 0, 5)
			up := f.upstream(t, "tc64-up", topic, port, sender)
			up.waitLog(t, "UDP senders are not authenticated", 10*time.Second)
			f.waitReceived(t, values("encrypted", 0, 5), 60*time.Second)

			gaps := filepath.Join(t.TempDir(), "gaps.json")
			if err := os.WriteFile(gaps, fmt.Appendf(nil, `{"type":"all","results":[{"topic":"%s","partition":0,"gaps":[[0,2]]}]}`, topic), 0600); err != nil {
				t.Fatal(err)
			}
			resend := start(t, "resend", "tc64-resend", fmt.Sprintf(`id=tc64-resend
nic=lo
targetIP=127.0.0.1
targetPort=%d
bootstrapServers=%s
topic=%s
groupID=%s-resend
resendFileName=%s
from=1970-01-01T00:00:00Z
limit=all
payloadSize=1400
eps=-1
logLevel=INFO
%s`, port, f.broker, topic, topic, gaps, sender))
			resend.waitLog(t, "UDP senders are not authenticated", 10*time.Second)
			if err := resend.wait(t, 60*time.Second); err != nil {
				t.Fatalf("resend failed: %v", err)
			}
			f.waitReceived(t, map[string]int{"encrypted-0": 2, "encrypted-1": 2, "encrypted-2": 2}, 30*time.Second)
		})
	}
}

func TestFailClosedWithoutTrustConfiguration(t *testing.T) {
	f := setup(t)
	p := start(t, "downstream", "tc60-misconfigured", fmt.Sprintf(`id=tc60-misconfigured
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=udp
target=kafka
bootstrapServers=%s
topic=%s
mtu=1500
udpAuthEnabled=true
`, freeUDPPort(t), f.broker, f.dest))
	if err := p.wait(t, 20*time.Second); err == nil {
		t.Fatal("downstream must refuse to start authenticated UDP without identity and trust configuration")
	}
	if out := p.output(); !strings.Contains(out, "udpAuthSenderTrustMode") || !strings.Contains(out, "udpAuthIdentityDir") {
		t.Fatalf("startup error must name the missing settings:\n%s", out)
	}
}

// TestPinnedSenders covers a trusted pinned upstream, a legacy upstream, an
// untrusted upstream claiming the trusted DN, and authenticated resend.
func TestPinnedSenders(t *testing.T) {
	f := setup(t)
	d := mkdirs(t, t.TempDir(), "up-id", "up-recip", "down-id", "down-trust", "rogue-id")
	selfSigned(t, d["down-id"], "downstream-2027", "/O=TC60, Inc./CN=downstream-1")
	selfSigned(t, d["up-id"], "upstream-2027", "/O=TC60, Inc./OU=Diode/CN=upstream-1")
	selfSigned(t, d["rogue-id"], "rogue", "/O=TC60, Inc./OU=Diode/CN=upstream-1")
	copyFile(t, filepath.Join(d["down-id"], "downstream-2027.crt"), filepath.Join(d["up-recip"], "downstream-2027.crt"))
	copyFile(t, filepath.Join(d["up-id"], "upstream-2027.crt"), filepath.Join(d["down-trust"], "upstream-2027.crt"))
	senderDN := subject(t, filepath.Join(d["up-id"], "upstream-2027.crt"))
	recipientDN := subject(t, filepath.Join(d["down-id"], "downstream-2027.crt"))
	if senderDN != `CN=upstream-1,OU=Diode,O=TC60\, Inc.` {
		t.Fatalf("unexpected sender DN %q", senderDN)
	}
	allowlist := filepath.Join(t.TempDir(), "allowed-senders.txt")
	if err := os.WriteFile(allowlist, []byte("# pinned upstreams\n"+senderDN+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	trusted, legacy, rogue := f.topic("trusted"), f.topic("legacy"), f.topic("rogue")
	f.createTopics(t, trusted, legacy, rogue, f.dest)
	port := freeUDPPort(t)
	down := f.downstream(t, "tc60-downstream", port,
		fmt.Sprintf(`{"%s":"%s","%s":"%s","%s":"%s"}`, trusted, f.dest, legacy, f.dest, rogue, f.dest),
		fmt.Sprintf(`udpAuthEnabled=true
udpAuthRecipientDN=%s
udpAuthIdentityDir=%s
udpAuthSenderTrustMode=pin
udpAuthSenderTrustDir=%s
udpAuthSenderAllowlistFile=%s
udpAuthDirectoryCheckSeconds=2
`, recipientDN, d["down-id"], d["down-trust"], allowlist))

	f.produce(t, trusted, "trusted", 0, 20)
	f.upstream(t, "tc60-trusted", trusted, port, senderAuth(senderDN, recipientDN, d["up-id"], d["up-recip"]))
	f.waitReceived(t, values("trusted", 0, 20), 60*time.Second)
	down.waitLog(t, "Received unauthenticated category=startup severity=info", 10*time.Second)

	f.produce(t, legacy, "legacy", 0, 5)
	f.upstream(t, "tc60-legacy", legacy, port, "")
	down.waitLog(t, "Rejected non-authenticated datagram", 30*time.Second)

	f.produce(t, rogue, "rogue", 0, 5)
	f.upstream(t, "tc60-rogue", rogue, port, senderAuth(senderDN, recipientDN, d["rogue-id"], d["up-recip"]))
	down.waitLog(t, "rejected key exchange", 30*time.Second)

	// Later trusted events bound the time the rejected events had to arrive.
	time.Sleep(3 * time.Second)
	f.produce(t, trusted, "trusted", 20, 25)
	got := f.waitReceived(t, values("trusted", 20, 25), 30*time.Second)
	for v := range got {
		if strings.HasPrefix(v, "legacy-") || strings.HasPrefix(v, "rogue-") {
			t.Fatalf("untrusted event %q reached Kafka", v)
		}
	}

	gaps := filepath.Join(t.TempDir(), "gaps.json")
	if err := os.WriteFile(gaps, fmt.Appendf(nil, `{"type":"all","results":[{"topic":"%s","partition":0,"gaps":[[0,2]]}]}`, trusted), 0600); err != nil {
		t.Fatal(err)
	}
	resend := start(t, "resend", "tc60-resend", fmt.Sprintf(`id=tc60-resend
nic=lo
targetIP=127.0.0.1
targetPort=%d
bootstrapServers=%s
topic=%s
groupID=%s-resend
resendFileName=%s
from=1970-01-01T00:00:00Z
limit=all
payloadSize=1400
eps=-1
logLevel=INFO
%s`, port, f.broker, trusted, trusted, gaps, senderAuth(senderDN, recipientDN, d["up-id"], d["up-recip"])))
	if err := resend.wait(t, 60*time.Second); err != nil {
		t.Fatalf("resend failed: %v", err)
	}
	f.waitReceived(t, map[string]int{"trusted-0": 2, "trusted-1": 2, "trusted-2": 2}, 30*time.Second)
	down.waitLog(t, "starting up with resendFileName", 10*time.Second)
}

// TestCASenders covers CA-issued sender trust and rejection of a pinned-only
// self-signed sender by a CA-mode downstream.
func TestCASenders(t *testing.T) {
	f := setup(t)
	d := mkdirs(t, t.TempDir(), "ca", "up-id", "up-recip", "down-id", "down-trust", "self-id")
	openssl(t, "req", "-x509", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes",
		"-keyout", filepath.Join(d["ca"], "ca.key"), "-out", filepath.Join(d["ca"], "ca.crt"), "-days", "2",
		"-subj", "/O=TC60/CN=TC60 Issuing CA", "-addext", "basicConstraints=critical,CA:TRUE",
		"-addext", "keyUsage=critical,keyCertSign,cRLSign")
	copyFile(t, filepath.Join(d["ca"], "ca.crt"), filepath.Join(d["down-trust"], "ca.crt"))
	caSigned(t, d["ca"], d["up-id"], "upstream-ca", "/O=TC60/CN=upstream-ca")
	selfSigned(t, d["self-id"], "upstream-self", "/O=TC60/CN=upstream-self")
	selfSigned(t, d["down-id"], "downstream", "/O=TC60/CN=downstream-ca")
	copyFile(t, filepath.Join(d["down-id"], "downstream.crt"), filepath.Join(d["up-recip"], "downstream.crt"))
	recipientDN := subject(t, filepath.Join(d["down-id"], "downstream.crt"))

	issued, self := f.topic("issued"), f.topic("self")
	f.createTopics(t, issued, self, f.dest)
	port := freeUDPPort(t)
	down := f.downstream(t, "tc60-ca-downstream", port,
		fmt.Sprintf(`{"%s":"%s","%s":"%s"}`, issued, f.dest, self, f.dest),
		fmt.Sprintf(`udpAuthEnabled=true
udpAuthRecipientDN=%s
udpAuthIdentityDir=%s
udpAuthSenderTrustMode=ca
udpAuthSenderTrustDir=%s
`, recipientDN, d["down-id"], d["down-trust"]))

	f.produce(t, self, "self", 0, 5)
	f.upstream(t, "tc60-self", self, port,
		senderAuth(subject(t, filepath.Join(d["self-id"], "upstream-self.crt")), recipientDN, d["self-id"], d["up-recip"]))
	down.waitLog(t, "rejected key exchange", 30*time.Second)

	f.produce(t, issued, "issued", 0, 10)
	f.upstream(t, "tc60-issued", issued, port,
		senderAuth(subject(t, filepath.Join(d["up-id"], "upstream-ca.crt")), recipientDN, d["up-id"], d["up-recip"]))
	got := f.waitReceived(t, values("issued", 0, 10), 60*time.Second)
	for v := range got {
		if strings.HasPrefix(v, "self-") {
			t.Fatalf("self-signed sender event %q reached Kafka through a CA-mode downstream", v)
		}
	}
}

type udpBenchmarkSettings struct {
	datagrams, bytes, burst int
	poll, batch, workers    int
}

func calibratedUDPBenchmarkSettings() (udpBenchmarkSettings, error) {
	var settings udpBenchmarkSettings
	pacing := strings.Split(os.Getenv("TC60_UDP_PACING"), ",")
	if len(pacing) != 3 {
		return settings, fmt.Errorf("TC60_UDP_PACING must contain calibrated datagrams/s,bytes/s,burst")
	}
	for _, field := range []struct {
		name  string
		value string
		dest  *int
		max   int
	}{
		{"datagrams/s", pacing[0], &settings.datagrams, 0},
		{"bytes/s", pacing[1], &settings.bytes, 0},
		{"burst", pacing[2], &settings.burst, 256},
		{"TC60_KAFKA_POLL_SIZE", os.Getenv("TC60_KAFKA_POLL_SIZE"), &settings.poll, 65536},
		{"TC60_BATCH_SIZE", os.Getenv("TC60_BATCH_SIZE"), &settings.batch, 512},
		{"TC60_NUM_WORKERS", os.Getenv("TC60_NUM_WORKERS"), &settings.workers, 128},
	} {
		value, err := strconv.Atoi(field.value)
		if err != nil || value < 1 || (field.max > 0 && value > field.max) {
			return settings, fmt.Errorf("invalid calibrated %s: %q", field.name, field.value)
		}
		*field.dest = value
	}
	return settings, nil
}

func TestCalibratedUDPBenchmarkSettings(t *testing.T) {
	for _, tt := range []struct {
		name, setting, value, wantError string
	}{
		{name: "uses calibration"},
		{"missing pacing", "TC60_UDP_PACING", "", "TC60_UDP_PACING"},
		{"incomplete pacing", "TC60_UDP_PACING", "24000,33600000", "TC60_UDP_PACING"},
		{"invalid rate", "TC60_UDP_PACING", "bad,33600000,32", "datagrams/s"},
		{"excessive burst", "TC60_UDP_PACING", "24000,33600000,257", "burst"},
		{"missing workers", "TC60_NUM_WORKERS", "", "TC60_NUM_WORKERS"},
		{"invalid batch", "TC60_BATCH_SIZE", "513", "TC60_BATCH_SIZE"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TC60_UDP_PACING", "24000,33600000,32")
			t.Setenv("TC60_KAFKA_POLL_SIZE", "128")
			t.Setenv("TC60_BATCH_SIZE", "512")
			t.Setenv("TC60_NUM_WORKERS", "2")
			if tt.setting != "" {
				t.Setenv(tt.setting, tt.value)
			}
			got, err := calibratedUDPBenchmarkSettings()
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("settings error = %v, want %s", err, tt.wantError)
				}
				return
			}
			want := udpBenchmarkSettings{datagrams: 24000, bytes: 33600000, burst: 32, poll: 128, batch: 512, workers: 2}
			if err != nil || got != want {
				t.Fatalf("settings = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}

func TestAuthenticatedEncryptedUDPThroughput(t *testing.T) {
	for _, profile := range []string{"fixed", "calibrated"} {
		t.Run(profile, func(t *testing.T) {
			runAuthenticatedEncryptedUDPThroughput(t, profile)
		})
	}
}

func runAuthenticatedEncryptedUDPThroughput(t *testing.T, profile string) {
	t.Helper()
	f := setup(t)
	d := mkdirs(t, t.TempDir(), "up-id", "up-recip", "down-id", "down-trust")
	selfSigned(t, d["down-id"], "downstream", "/O=TC60/CN=downstream-perf")
	selfSigned(t, d["up-id"], "upstream", "/O=TC60/OU=Diode/CN=upstream-perf")
	copyFile(t, filepath.Join(d["down-id"], "downstream.crt"), filepath.Join(d["up-recip"], "downstream.crt"))
	copyFile(t, filepath.Join(d["up-id"], "upstream.crt"), filepath.Join(d["down-trust"], "upstream.crt"))
	senderDN := subject(t, filepath.Join(d["up-id"], "upstream.crt"))
	recipientDN := subject(t, filepath.Join(d["down-id"], "downstream.crt"))
	allowlist := filepath.Join(t.TempDir(), "allowed-senders.txt")
	if err := os.WriteFile(allowlist, []byte(senderDN+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sender := senderAuth(senderDN, recipientDN, d["up-id"], d["up-recip"])
	receiver := fmt.Sprintf(`udpAuthEnabled=true
udpAuthRecipientDN=%s
udpAuthIdentityDir=%s
udpAuthSenderTrustMode=pin
udpAuthSenderTrustDir=%s
udpAuthSenderAllowlistFile=%s
udpAuthDirectoryCheckSeconds=2
`, recipientDN, d["down-id"], d["down-trust"], allowlist)
	runUDPThroughput(t, f, "TC60_UDP_PERF", profile, sender, receiver)
}

func runUDPThroughput(t *testing.T, f *fixture, marker, profile, sender, receiver string) {
	t.Helper()
	settings := udpBenchmarkSettings{datagrams: 12000, bytes: 14000000, burst: 32, poll: 4, batch: 32, workers: 10}
	if profile != "fixed" {
		var err error
		settings, err = calibratedUDPBenchmarkSettings()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%s UDP settings: datagrams/s=%d bytes/s=%d burst=%d poll=%d batch=%d workers=%d",
		profile, settings.datagrams, settings.bytes, settings.burst, settings.poll, settings.batch, settings.workers)
	createRequest := kmsg.NewPtrCreateTopicsRequest()
	sourceTopic, targetTopic, internalTopic := f.topic("stress"), f.dest, f.topic("internal")
	group := f.topic("perf")
	for _, name := range []string{sourceTopic, targetTopic, internalTopic} {
		createRequest.Topics = append(createRequest.Topics, kmsg.CreateTopicsRequestTopic{
			Topic: name, NumPartitions: 10, ReplicationFactor: 1,
		})
	}
	reply, err := createRequest.RequestWith(f.ctx, f.client)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range reply.Topics {
		if topic.ErrorCode != 0 {
			t.Fatalf("create topic %s: code %d", topic.Topic, topic.ErrorCode)
		}
	}

	port := freeUDPPort(t)
	down := start(t, "downstream", "tc60-perf-downstream", fmt.Sprintf(`id=tc60-perf-downstream
	nic=lo
	targetIP=127.0.0.1
	targetPort=%d
	transport=udp
	target=kafka
	bootstrapServers=%s
	topic=%s
	topicTranslations={"%s":"%s"}
	internalTopic=%s
	batchSize=%d
	numWorkers=%d
	mtu=1500
	logLevel=INFO
	logStatistics=1
	enableRxqOvfl=true
	%s
	`, port, f.broker, targetTopic, sourceTopic, targetTopic, internalTopic, settings.batch, settings.workers,
		receiver))
	down.waitLog(t, "Using UDP receiver adapter", 20*time.Second)

	up := start(t, "upstream", "tc60-perf-upstream", fmt.Sprintf(`id=tc60-perf-upstream
	nic=lo
	targetIP=127.0.0.1
	targetPort=%d
	transport=udp
	source=kafka
	bootstrapServers=%s
	topic=%s
	groupID=%s
	kafkaChannelBufferSize=%d
	from=1970-01-01T00:00:00+00:00
	sendingThreads=[{"now":0}]
	payloadSize=1400
	udpPacingDatagramsPerSecond=%d
	udpPacingBytesPerSecond=%d
	udpPacingBurstDatagrams=%d
	logLevel=INFO
	%s`, port, f.broker, sourceTopic, group, settings.poll, settings.datagrams, settings.bytes, settings.burst,
		sender))
	up.waitLog(t, "now up and running", 20*time.Second)

	loadgen := filepath.Join(os.Getenv("AIRGAP_TEST_BIN_DIR"), "airgap-load")
	summaryPath := filepath.Join(t.TempDir(), "summary.json")
	if results := os.Getenv("TC60_RESULTS_DIR"); results != "" {
		summaryPath = filepath.Join(results, profile+"-summary.json")
	}
	duration := os.Getenv("TC60_BENCH_DURATION")
	if duration == "" {
		duration = "60s"
	}
	expectedDuration, err := time.ParseDuration(duration)
	if err != nil || expectedDuration <= 0 {
		t.Fatalf("invalid benchmark duration %q", duration)
	}
	cmd := exec.Command(loadgen, "stress",
		"--source-brokers", f.broker, "--target-brokers", f.broker,
		"--source-group", group, "--source-topic", sourceTopic, "--target-topic", targetTopic, "--partitions", "10",
		"--duration", duration, "--warmup", "20s", "--window", "10000", "--drain", "30s",
		"--summary", summaryPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	stalled := false
	for scanner.Scan() {
		line := scanner.Text()
		t.Logf("%s load: %s", profile, line)
		if !stalled && strings.Contains(line, `"phase":"measure"`) {
			if err := down.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatalf("pause downstream for performance sample: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
			if err := down.cmd.Process.Signal(syscall.SIGCONT); err != nil {
				t.Fatalf("resume downstream after performance sample: %v", err)
			}
			stalled = true
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read load-generator output: %v", err)
	}
	driverErr := cmd.Wait()

	var result struct {
		DeliveredEPS       float64 `json:"delivered_eps"`
		MeasurementSeconds float64 `json:"measurement_seconds"`
		MeasuredRecords    uint64  `json:"measured_records"`
		TotalDelivered     uint64  `json:"total_delivered"`
		Acknowledged       uint64  `json:"source_acknowledged"`
		Outstanding        int     `json:"outstanding"`
		P99LatencyMS       *int    `json:"p99_latency_ms"`
		Errors             string  `json:"errors"`
	}
	data, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatalf("load generator summary: %v; stderr: %s", err, stderr.String())
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("parse load generator summary: %v", err)
	}
	if result.P99LatencyMS == nil || *result.P99LatencyMS < 0 ||
		result.MeasurementSeconds != expectedDuration.Seconds() || result.MeasuredRecords == 0 ||
		math.IsNaN(result.DeliveredEPS) || math.IsInf(result.DeliveredEPS, 0) || result.DeliveredEPS <= 0 ||
		result.MeasuredRecords > result.TotalDelivered {
		t.Fatalf("load generator reported an invalid measurement: %s", data)
	}
	time.Sleep(1100 * time.Millisecond)
	up.stop()
	down.stop()
	drops, err := socketDrops(down.output())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s|%s|%.0f|%d|%d|%d\n",
		marker, profile, result.DeliveredEPS, *result.P99LatencyMS, result.Outstanding, drops)
	if !stalled {
		t.Error("load generator did not reach its measurement phase; downstream stall was not injected")
	}
	if driverErr != nil || result.Errors != "" || result.Outstanding != 0 ||
		result.TotalDelivered != result.Acknowledged || drops != 0 {
		t.Errorf("authenticated/encrypted UDP workload incomplete: driver=%v summary=%+v socketDrops=%d stderr=%s",
			driverErr, result, drops, stderr.String())
	}
}

func socketDrops(output string) (int64, error) {
	const marker = "STATISTICS: "
	var last int64 = -1
	for _, line := range strings.Split(output, "\n") {
		i := strings.Index(line, marker)
		if i < 0 {
			continue
		}
		var stats struct {
			Total int64 `json:"SO_RXQ_OVFL_TOTAL"`
		}
		if err := json.Unmarshal([]byte(line[i+len(marker):]), &stats); err != nil {
			return 0, fmt.Errorf("parse downstream socket statistics: %w", err)
		}
		last = stats.Total
	}
	if last < 0 {
		return 0, fmt.Errorf("downstream did not report SO_RXQ_OVFL_TOTAL")
	}
	return last, nil
}

func (p *process) stop() {
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}
