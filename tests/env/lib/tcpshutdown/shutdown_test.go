package tcpshutdown

import (
	"bytes"
	"context"
	"fmt"
	"io"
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
	"sitia.nu/airgap/src/protocol"
)

type process struct {
	cmd  *exec.Cmd
	done chan error
	log  string
}

func start(t *testing.T, role, config string, budgetMs int) *process {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, role+".properties")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, role+".log")
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(os.Getenv("AIRGAP_TEST_BIN_DIR"), role), path)
	cmd.Env = append(os.Environ(), fmt.Sprintf("AIRGAP_%s_TCP_SHUTDOWN_TIMEOUT_MS=%d", strings.ToUpper(role), budgetMs))
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	p := &process{cmd: cmd, done: make(chan error, 1), log: logPath}
	go func() {
		p.done <- cmd.Wait()
		close(p.done)
		log.Close()
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			cmd.Process.Kill()
			<-p.done
		}
		if t.Failed() {
			data, err := os.ReadFile(logPath)
			if err != nil {
				t.Errorf("read %s log: %v", role, err)
			} else {
				t.Logf("%s log:\n%s", role, data)
			}
		}
	})
	return p
}

func (p *process) waitLog(t *testing.T, marker string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(p.log)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), marker) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process did not log %q", marker)
}

func (p *process) terminate(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

func (p *process) wait(t *testing.T, budget time.Duration) {
	t.Helper()
	select {
	case err := <-p.done:
		if err != nil {
			t.Fatalf("process shutdown failed: %v", err)
		}
	case <-time.After(budget):
		t.Fatal("process exceeded shutdown budget")
	}
}

func brokerFixture(t *testing.T) (context.Context, *kgo.Client, string, string) {
	t.Helper()
	broker, bin := os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER"), os.Getenv("AIRGAP_TEST_BIN_DIR")
	if broker == "" || bin == "" {
		t.Skip("Docker Kafka broker and Linux binaries are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cl, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	source := fmt.Sprintf("shutdown-%d", time.Now().UnixNano())
	dest := source + "-received"
	req := kmsg.NewPtrCreateTopicsRequest()
	for _, topic := range []string{source, dest} {
		req.Topics = append(req.Topics, kmsg.CreateTopicsRequestTopic{
			Topic: topic, NumPartitions: 1, ReplicationFactor: 1,
		})
	}
	resp, err := req.RequestWith(ctx, cl)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range resp.Topics {
		if topic.ErrorCode != 0 {
			t.Fatalf("create topic %s: error %d", topic.Topic, topic.ErrorCode)
		}
	}
	var records []*kgo.Record
	for i := range 4 {
		records = append(records, &kgo.Record{Topic: source, Value: fmt.Appendf(nil, "event-%d", i)})
	}
	if err := cl.ProduceSync(ctx, records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
	return ctx, cl, source, dest
}

func upstreamConfig(source, dest string, port int) string {
	return fmt.Sprintf(`id=shutdown-upstream
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=tcp
source=kafka
bootstrapServers=%s
topic=%s
topicTranslations={"%s":"%s"}
groupID=%s
sendingThreads=[{"now":0}]
payloadSize=1400
eps=1
kafkaChannelBufferSize=4
tcpRetryInterval=10
logLevel=DEBUG
`, port, os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER"), source, source, dest, source)
}

func committedOffset(t *testing.T, ctx context.Context, cl *kgo.Client, source string) int64 {
	t.Helper()
	req := kmsg.NewPtrOffsetFetchRequest()
	req.Group = source + "-now"
	req.Topics = []kmsg.OffsetFetchRequestTopic{{Topic: source, Partitions: []int32{0}}}
	resp, err := req.RequestWith(ctx, cl)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ErrorCode != 0 || len(resp.Topics) != 1 || len(resp.Topics[0].Partitions) != 1 {
		t.Fatalf("offset fetch returned unexpected response: %+v", resp)
	}
	part := resp.Topics[0].Partitions[0]
	if part.ErrorCode != 0 {
		t.Fatalf("offset fetch partition error %d", part.ErrorCode)
	}
	return part.Offset
}

func TestSIGTERMDrainsTCPAndKafkaConcurrently(t *testing.T) {
	for _, mode := range []int{0, 20} {
		t.Run(fmt.Sprintf("ack-mode-%d", mode), func(t *testing.T) {
			testSIGTERMDrainsTCPAndKafkaConcurrently(t, mode)
		})
	}
}

func testSIGTERMDrainsTCPAndKafkaConcurrently(t *testing.T, mode int) {
	ctx, cl, source, dest := brokerFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	down := start(t, "downstream", fmt.Sprintf(`id=shutdown-downstream
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=tcp
target=kafka
bootstrapServers=%s
mtu=1500
batchSize=1
tcpAckMode=%d
logLevel=DEBUG
`, port, os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER"), mode), 6000)
	down.waitLog(t, "TCP listener started")
	up := start(t, "upstream", upstreamConfig(source, dest, port)+fmt.Sprintf("tcpAckMode=%d\n", mode), 6000)
	reader, err := kgo.NewClient(kgo.SeedBrokers(os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")),
		kgo.ConsumeTopics(dest), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var received []*kgo.Record
	for len(received) == 0 {
		fetches := reader.PollRecords(ctx, 1)
		if errs := fetches.Errors(); len(errs) != 0 {
			t.Fatal(errs)
		}
		received = append(received, fetches.Records()...)
	}
	up.terminate(t)
	down.terminate(t)
	start := time.Now()
	up.wait(t, 7*time.Second)
	down.wait(t, 7*time.Second-time.Since(start))
	if elapsed := time.Since(start); elapsed > 7*time.Second {
		t.Fatalf("concurrent shutdown took %s", elapsed)
	}
	for len(received) < 4 {
		fetchCtx, cancel := context.WithTimeout(ctx, time.Second)
		fetches := reader.PollRecords(fetchCtx, 4-len(received))
		cancel()
		if errs := fetches.Errors(); len(errs) != 0 {
			t.Fatalf("received only %d/4 records after shutdown: %v", len(received), errs)
		}
		received = append(received, fetches.Records()...)
	}
	for i, record := range received {
		if !bytes.Equal(record.Value, fmt.Appendf(nil, "event-%d", i)) {
			t.Fatalf("record %d value = %q", i, record.Value)
		}
	}
	if offset := committedOffset(t, ctx, cl, source); offset != 4 {
		t.Fatalf("shutdown committed offset %d, want 4 delivered records", offset)
	}
	t.Log("four accepted records drained, Kafka confirmed, source offset 4 committed")
}

func TestSIGTERMTimeoutLeavesUnsentOffsetsUncommitted(t *testing.T) {
	ctx, cl, source, dest := brokerFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	up := start(t, "upstream", upstreamConfig(source, dest, port), 200)
	up.waitLog(t, "failed for id="+dest+"_0_0")
	start := time.Now()
	up.terminate(t)
	up.wait(t, time.Second)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("200ms shutdown took %s", elapsed)
	}
	up.waitLog(t, "TCP shutdown incomplete")
	if offset := committedOffset(t, ctx, cl, source); offset > 0 {
		t.Fatalf("shutdown advanced source offset to %d without a socket write", offset)
	}
	t.Log("200ms deadline reported; no unsent source offsets committed")
}

func brokerControl(t *testing.T, action string) {
	t.Helper()
	dir := os.Getenv("AIRGAP_SHUTDOWN_CONTROL_DIR")
	if err := os.WriteFile(filepath.Join(dir, action+".request"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(dir, action+".done")); err == nil {
			return
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("runner did not complete Kafka %s", action)
}

func TestSIGTERMDownstreamKafkaOutageHonorsBudget(t *testing.T) {
	if os.Getenv("AIRGAP_SHUTDOWN_CONTROL_DIR") == "" {
		t.Skip("Docker broker pause/resume control is required")
	}
	_, _, _, dest := brokerFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	down := start(t, "downstream", fmt.Sprintf(`id=shutdown-outage
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=tcp
target=kafka
bootstrapServers=%s
mtu=1500
batchSize=1
logLevel=DEBUG
`, port, os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")), 200)
	down.waitLog(t, "TCP listener started")
	brokerControl(t, "pause")
	t.Cleanup(func() { brokerControl(t, "resume") })
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	frame := protocol.FormatMessage(protocol.TYPE_CLEARTEXT, dest+"_0_0", []byte("not-confirmed"), 1400)[0]
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var buffer [1]byte
	if _, err := conn.Read(buffer[:]); err != io.EOF {
		t.Fatalf("receiver did not finish its Kafka admission callback: %v", err)
	}
	start := time.Now()
	down.terminate(t)
	down.wait(t, 400*time.Millisecond)
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("200ms Kafka shutdown took %s", elapsed)
	}
	down.waitLog(t, "Kafka shutdown incomplete")
	t.Log("stalled Kafka delivery was reported, without extending the 200ms shutdown budget")
}
