package tcpacktest

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

func start(t *testing.T, role, config string) *process {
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
	setting, property := "AIRGAP_DOWNSTREAM_BATCH_SIZE", "batchSize"
	if role == "upstream" {
		setting, property = "AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE", "kafkaChannelBufferSize"
	}
	if value := os.Getenv(setting); value != "" {
		p.waitLog(t, property+": "+value+"\n")
	}
	return p
}

func (p *process) waitLog(t *testing.T, marker string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(p.log)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), marker) {
			return
		}
		select {
		case <-p.done:
			t.Fatalf("process exited before logging %q: %v\n%s", marker, p.err, data)
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process did not log %q", marker)
}

func (p *process) stop(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	p.waitStopped(t)
}

func (p *process) waitStopped(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		if p.err != nil {
			t.Fatalf("process failed: %v", p.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("process did not stop")
	}
}

type fixture struct {
	ctx                  context.Context
	client               *kgo.Client
	source, dest, broker string
	port                 int
}

func setup(t *testing.T, minISR string) *fixture {
	t.Helper()
	broker := os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")
	if broker == "" || os.Getenv("AIRGAP_TEST_BIN_DIR") == "" {
		t.Skip("Docker Kafka broker and Linux binaries are required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	client, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	source := fmt.Sprintf("ack-%d", time.Now().UnixNano())
	f := &fixture{ctx: ctx, client: client, source: source, dest: source + "-received", broker: broker}
	req := kmsg.NewPtrCreateTopicsRequest()
	for _, name := range []string{f.source, f.dest} {
		topic := kmsg.CreateTopicsRequestTopic{Topic: name, NumPartitions: 1, ReplicationFactor: 1}
		if name == f.dest && minISR != "" {
			topic.Configs = []kmsg.CreateTopicsRequestTopicConfig{{Name: "min.insync.replicas", Value: &minISR}}
		}
		req.Topics = append(req.Topics, topic)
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
	f.port = freePort(t)
	return f
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func (f *fixture) downstream(t *testing.T, mode int) *process {
	p := start(t, "downstream", fmt.Sprintf(`id=ack-downstream
nic=lo
targetIP=127.0.0.1
targetPort=%d
transport=tcp
target=kafka
bootstrapServers=%s
mtu=1500
batchSize=64
tcpAckMode=%d
tcpAckTimeoutMs=2000
logLevel=DEBUG
`, f.port, f.broker, mode))
	p.waitLog(t, "TCP listener started")
	return p
}

func (f *fixture) upstream(t *testing.T, mode, port int, flight ...int) *process {
	window := 256
	if len(flight) > 0 {
		window = flight[0]
	}
	return start(t, "upstream", fmt.Sprintf(`id=ack-upstream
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
eps=10000
kafkaChannelBufferSize=256
tcpRetryInterval=20
tcpRetryTimes=1
tcpAckMode=%d
tcpAckMaxInFlight=%d
tcpAckTimeoutMs=2000
logLevel=DEBUG
`, port, f.broker, f.source, f.source, f.dest, f.source, mode, window))
}

func (f *fixture) produce(t *testing.T, count int) {
	t.Helper()
	var records []*kgo.Record
	for i := range count {
		records = append(records, &kgo.Record{Topic: f.source, Value: fmt.Appendf(nil, "event-%d", i)})
	}
	if err := f.client.ProduceSync(f.ctx, records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) offset(t *testing.T) int64 {
	t.Helper()
	req := kmsg.NewPtrOffsetFetchRequest()
	req.Group = f.source + "-now"
	req.Topics = []kmsg.OffsetFetchRequestTopic{{Topic: f.source, Partitions: []int32{0}}}
	reply, err := req.RequestWith(f.ctx, f.client)
	if err != nil {
		t.Fatal(err)
	}
	if reply.ErrorCode != 0 || len(reply.Topics) != 1 || len(reply.Topics[0].Partitions) != 1 {
		t.Fatalf("unexpected offset response: %+v", reply)
	}
	part := reply.Topics[0].Partitions[0]
	if part.ErrorCode != 0 {
		t.Fatalf("offset fetch failed: code %d", part.ErrorCode)
	}
	return part.Offset
}

func (f *fixture) receive(t *testing.T, count int) {
	t.Helper()
	reader, err := kgo.NewClient(kgo.SeedBrokers(f.broker), kgo.ConsumeTopics(f.dest),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	seen := make(map[string]bool)
	for len(seen) < count {
		fetches := reader.PollRecords(f.ctx, count)
		if errs := fetches.Errors(); len(errs) != 0 {
			t.Fatal(errs)
		}
		for _, record := range fetches.Records() {
			var index int
			if _, err := fmt.Sscanf(string(record.Value), "event-%d", &index); err != nil ||
				string(record.Key) != fmt.Sprintf("%s_0_%d", f.dest, index) {
				t.Fatalf("unexpected identity %q for payload %q", record.Key, record.Value)
			}
			seen[string(record.Value)] = true
		}
	}
	for i := range count {
		if !seen[fmt.Sprintf("event-%d", i)] {
			t.Fatalf("missing event-%d", i)
		}
	}
}

func (f *fixture) waitOffset(t *testing.T, expected int64) {
	t.Helper()
	for f.ctx.Err() == nil {
		if offset := f.offset(t); offset == expected {
			return
		} else if offset > expected {
			t.Fatalf("source committed past expected offset %d: %d", expected, offset)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("source did not commit %d: %v", expected, f.ctx.Err())
}

func (f *fixture) destinationOffset(t *testing.T) int64 {
	t.Helper()
	req := kmsg.NewPtrListOffsetsRequest()
	req.Topics = []kmsg.ListOffsetsRequestTopic{{Topic: f.dest,
		Partitions: []kmsg.ListOffsetsRequestTopicPartition{{Partition: 0, Timestamp: -1}}}}
	reply, err := req.RequestWith(f.ctx, f.client)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Topics) != 1 || len(reply.Topics[0].Partitions) != 1 || reply.Topics[0].Partitions[0].ErrorCode != 0 {
		t.Fatalf("unexpected destination offset response: %+v", reply)
	}
	return reply.Topics[0].Partitions[0].Offset
}

func TestACKEndToEndBatchCalibration(t *testing.T) {
	for _, size := range []int{1, 16, 32, 64, 128} {
		t.Run(fmt.Sprintf("batch-%d", size), func(t *testing.T) {
			f := setup(t, "")
			f.downstream(t, size)
			port, stats := ackProxy(t, fmt.Sprintf("127.0.0.1:%d", f.port), false)
			up := f.upstream(t, size, port)
			f.produce(t, 257) // Includes a partial batch at every size > 1.
			f.receive(t, 257)
			f.waitOffset(t, 257)
			up.stop(t)
			if offset := f.offset(t); offset != 257 {
				t.Fatalf("ACK size %d committed %d, want 257", size, offset)
			}
			stats.mu.Lock()
			latencies := append([]time.Duration(nil), stats.latencies...)
			flight, elapsed := stats.maxPending, stats.lastACK.Sub(stats.firstSend)
			stats.mu.Unlock()
			if len(latencies) != 257 || flight > 256 {
				t.Fatalf("ACKs=%d, peak in-flight=%d; want 257 ACKs within window 256", len(latencies), flight)
			}
			slices.Sort(latencies)
			t.Logf("ACK batch=%d: 257 unique events, forwarding=%s, ACK p50=%s p95=%s max=%s, peak in-flight=%d, source committed=257",
				size, elapsed, latencies[len(latencies)/2], latencies[len(latencies)*95/100], latencies[len(latencies)-1], flight)
		})
	}
}

func TestACKEvery20KafkaRejectionDoesNotCommit(t *testing.T) {
	f := setup(t, "2") // One available replica cannot satisfy min.insync.replicas=2.
	f.downstream(t, 20)
	f.produce(t, 20)
	up := f.upstream(t, 20, f.port)
	up.waitLog(t, "has no downstream confirmation")
	up.stop(t)
	if offset := f.offset(t); offset > 0 {
		t.Fatalf("Kafka rejected production but upstream committed %d", offset)
	}
	t.Log("ACK-every-20: insufficient Kafka ISR, no source offset committed")
}

func TestACKDisabledPeerDoesNotCommit(t *testing.T) {
	f := setup(t, "")
	f.downstream(t, 0)
	f.produce(t, 20)
	up := f.upstream(t, 20, f.port)
	up.waitLog(t, "was not delivered")
	up.stop(t)
	if offset := f.offset(t); offset > 0 {
		t.Fatalf("disabled ACK peer caused source commit %d", offset)
	}
}

type proxyStats struct {
	mu                 sync.Mutex
	pending            map[string]time.Time
	latencies          []time.Duration
	maxPending         int
	firstSend, lastACK time.Time
	firstData          chan struct{}
}

type proxyOptions struct {
	gate           <-chan struct{}
	allowReconnect bool
}

func readFrame(reader io.Reader) ([]byte, string, []string, error) {
	header := make([]byte, 7)
	if _, err := io.ReadFull(reader, header); err != nil {
		return nil, "", nil, err
	}
	idSize := int(binary.BigEndian.Uint16(header[5:7]))
	tail := make([]byte, idSize+6)
	if _, err := io.ReadFull(reader, tail); err != nil {
		return nil, "", nil, err
	}
	payload := make([]byte, binary.BigEndian.Uint16(tail[len(tail)-2:]))
	if _, err := io.ReadFull(reader, payload); err != nil {
		return nil, "", nil, err
	}
	frame := append(append(header, tail...), payload...)
	if header[0] == 6 {
		return frame, "data", []string{string(tail[:idSize])}, nil
	}
	if header[0] != 7 {
		return frame, "other", nil, nil
	}
	var control struct {
		Kind string   `json:"kind"`
		IDs  []string `json:"ids"`
	}
	if err := json.Unmarshal(payload, &control); err != nil {
		return nil, "", nil, err
	}
	return frame, control.Kind, control.IDs, nil
}

func ackProxy(t *testing.T, target string, drop bool, options ...proxyOptions) (int, *proxyStats) {
	t.Helper()
	var opts proxyOptions
	if len(options) > 0 {
		opts = options[0]
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var conns []net.Conn
	stats := &proxyStats{pending: make(map[string]time.Time), firstData: make(chan struct{})}
	acceptDone := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(acceptDone)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			server, err := net.DialTimeout("tcp", target, time.Second)
			if err != nil {
				client.Close()
				if opts.allowReconnect {
					t.Logf("ACK proxy waiting for downstream restart: %v", err)
					continue
				}
				t.Errorf("ACK proxy could not connect to downstream: %v", err)
				return
			}
			mu.Lock()
			conns = append(conns, client, server)
			mu.Unlock()
			wg.Add(2)
			go func() {
				defer wg.Done()
				defer server.Close()
				for {
					frame, kind, ids, err := readFrame(client)
					if err != nil {
						return
					}
					if kind == "data" {
						now := time.Now()
						stats.mu.Lock()
						if stats.firstSend.IsZero() {
							stats.firstSend = now
							close(stats.firstData)
						}
						stats.pending[ids[0]] = now
						stats.maxPending = max(stats.maxPending, len(stats.pending))
						stats.mu.Unlock()
						if opts.gate != nil {
							<-opts.gate
						}
					}
					if _, err := server.Write(frame); err != nil {
						return
					}
				}
			}()
			go func() {
				defer wg.Done()
				defer client.Close()
				for {
					frame, kind, ids, err := readFrame(server)
					if err != nil {
						return
					}
					if kind == "ack" && !drop {
						now := time.Now()
						stats.mu.Lock()
						for _, id := range ids {
							if sent, ok := stats.pending[id]; ok {
								stats.latencies = append(stats.latencies, now.Sub(sent))
								delete(stats.pending, id)
							}
						}
						stats.lastACK = now
						stats.mu.Unlock()
					}
					if kind == "accepted" || !drop {
						if _, err := client.Write(frame); err != nil {
							return
						}
					}
				}
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-acceptDone
		mu.Lock()
		for _, conn := range conns {
			conn.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return listener.Addr().(*net.TCPAddr).Port, stats
}

func brokerControl(t *testing.T, action string) {
	t.Helper()
	dir := os.Getenv("AIRGAP_ACK_CONTROL_DIR")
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

func TestACKEvery20UnavailableKafkaDoesNotCommit(t *testing.T) {
	if os.Getenv("AIRGAP_ACK_CONTROL_DIR") == "" {
		t.Skip("Docker pause/resume control is required")
	}
	f := setup(t, "")
	f.downstream(t, 20)
	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	port, stats := ackProxy(t, fmt.Sprintf("127.0.0.1:%d", f.port), false, proxyOptions{gate: gate, allowReconnect: true})
	t.Cleanup(release)
	f.produce(t, 20)
	up := f.upstream(t, 20, port)
	select {
	case <-stats.firstData:
	case <-f.ctx.Done():
		t.Fatal("upstream did not fetch source records")
	}
	brokerControl(t, "pause")
	t.Cleanup(func() { brokerControl(t, "resume") })
	release()
	// Consumer error reporting can wait for group closure on the paused broker.
	// The ACK deadline closes the TCP connection independently.
	up.waitLog(t, "closed:")
	if err := up.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	up.waitLog(t, "Received SIGTERM")
	brokerControl(t, "resume")
	up.waitStopped(t)
	if offset := f.offset(t); offset > 0 {
		t.Fatalf("unavailable Kafka caused source commit %d", offset)
	}
	t.Log("ACK-every-20: TCP remained usable with Kafka paused; no source offset committed")
}

func TestACKEnabledDownstreamAcceptsLegacyUpstream(t *testing.T) {
	f := setup(t, "")
	f.downstream(t, 20)
	f.produce(t, 20)
	up := f.upstream(t, 0, f.port)
	f.receive(t, 20)
	f.waitOffset(t, 20)
	up.stop(t)
}

func TestACKPerEventModeAndNegotiatedSmallWindow(t *testing.T) {
	for _, mode := range []int{1, 128} {
		t.Run(fmt.Sprintf("mode-%d-window-1", mode), func(t *testing.T) {
			f := setup(t, "")
			f.downstream(t, mode)
			port, stats := ackProxy(t, fmt.Sprintf("127.0.0.1:%d", f.port), false)
			f.produce(t, 3)
			up := f.upstream(t, mode, port, 1)
			f.receive(t, 3)
			f.waitOffset(t, 3)
			up.stop(t)
			stats.mu.Lock()
			flight := stats.maxPending
			stats.mu.Unlock()
			if flight != 1 {
				t.Fatalf("negotiated flight=%d, want 1", flight)
			}
		})
	}
}

func TestACKDownstreamCrashReplaysUnconfirmedSource(t *testing.T) {
	f := setup(t, "")
	down := f.downstream(t, 20)
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	port, stats := ackProxy(t, fmt.Sprintf("127.0.0.1:%d", f.port), false, proxyOptions{gate: gate})
	t.Cleanup(release)
	f.produce(t, 20)
	up := f.upstream(t, 20, port)
	select {
	case <-stats.firstData:
	case <-f.ctx.Done():
		t.Fatal("upstream did not send fetched records")
	}
	if err := down.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-down.done
	release()
	up.waitLog(t, "closed:")
	up.stop(t)
	if offset := f.offset(t); offset > 0 {
		t.Fatalf("crashed downstream caused source commit %d", offset)
	}
	f.downstream(t, 20)
	restarted := f.upstream(t, 20, f.port)
	f.receive(t, 20)
	f.waitOffset(t, 20)
	restarted.stop(t)
}

func TestACKDownstreamMidTransferCrashRecoversWithoutUpstreamRestart(t *testing.T) {
	const batch, persistedBeforeCrash, total = 20, 37, 257
	f := setup(t, "")
	down := f.downstream(t, batch)
	gate := make(chan struct{}, persistedBeforeCrash)
	for range persistedBeforeCrash {
		gate <- struct{}{}
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	port, _ := ackProxy(t, fmt.Sprintf("127.0.0.1:%d", f.port), false,
		proxyOptions{gate: gate, allowReconnect: true})
	t.Cleanup(release)
	f.produce(t, total)
	up := f.upstream(t, batch, port)
	f.receive(t, persistedBeforeCrash)
	if offset := f.destinationOffset(t); offset != persistedBeforeCrash {
		t.Fatalf("destination before crash=%d, want exactly %d", offset, persistedBeforeCrash)
	}
	if err := down.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-down.done:
	case <-f.ctx.Done():
		t.Fatal("downstream did not exit after being killed")
	}
	committedAtCrash := f.offset(t)
	if committedAtCrash > persistedBeforeCrash {
		t.Fatalf("source committed %d past the %d persisted events", committedAtCrash, persistedBeforeCrash)
	}
	select {
	case <-up.done:
		t.Fatalf("upstream exited when downstream crashed: %v", up.err)
	default:
	}
	f.downstream(t, batch)
	release()
	f.receive(t, total)
	f.waitOffset(t, total)
	select {
	case <-up.done:
		t.Fatalf("upstream exited instead of recovering: %v", up.err)
	default:
	}
	up.stop(t)
	if offset := f.offset(t); offset != total {
		t.Fatalf("recovered source committed %d, want %d", offset, total)
	}
	t.Logf("ACK-every-%d: downstream killed after %d persisted events, source committed=%d at crash; "+
		"same upstream recovered all %d unique events, destination records=%d (duplicates allowed)",
		batch, persistedBeforeCrash, committedAtCrash, total, f.destinationOffset(t))
}

func TestACKLostReturnChannelAndRestartReplay(t *testing.T) {
	f := setup(t, "")
	f.downstream(t, 20)
	proxyPort, _ := ackProxy(t, fmt.Sprintf("127.0.0.1:%d", f.port), true)
	f.produce(t, 20)
	up := f.upstream(t, 20, proxyPort)
	f.receive(t, 20)
	up.waitLog(t, "has no downstream confirmation")
	if err := up.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-up.done
	if offset := f.offset(t); offset > 0 {
		t.Fatalf("lost ACK caused source commit %d", offset)
	}
	before := f.destinationOffset(t)
	restarted := f.upstream(t, 20, f.port)
	f.waitOffset(t, 20)
	restarted.stop(t)
	if offset := f.offset(t); offset != 20 {
		t.Fatalf("restart committed %d, want replayed offset 20", offset)
	}
	f.receive(t, 20)
	if after := f.destinationOffset(t); after < before+20 {
		t.Fatalf("restart did not replay all 20 records: destination before=%d after=%d", before, after)
	}
	t.Log("Kafka persisted records without ACKs; upstream crashed; restart replayed all 20 and committed only after ACKs")
}
