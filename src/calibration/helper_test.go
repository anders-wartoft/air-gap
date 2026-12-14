package calibration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"sitia.nu/airgap/src/internal/calibrationmeta"
)

type fakeTrial struct {
	mu      sync.Mutex
	spec    TrialSpec
	count   int64
	stopped bool
}

func (f *fakeTrial) Destination() string { return "dest-" + f.spec.WireTopic }

func (f *fakeTrial) Count() (Count, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return Count{Records: f.count, Elapsed: time.Second}, nil
}

func (f *fakeTrial) Stop() (Count, error) {
	f.mu.Lock()
	f.stopped = true
	f.mu.Unlock()
	return f.Count()
}

func (f *fakeTrial) isStopped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

type fakeLauncher struct {
	mu     sync.Mutex
	trials []*fakeTrial
}

func (l *fakeLauncher) Start(_ context.Context, spec TrialSpec, _ Options) (RunningTrial, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := &fakeTrial{spec: spec, count: 42}
	l.trials = append(l.trials, t)
	return t, nil
}

func (l *fakeLauncher) started() []*fakeTrial {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*fakeTrial(nil), l.trials...)
}

type helperRun struct {
	addr     string
	launcher *fakeLauncher
	done     chan error
}

func startHelper(t *testing.T, local Options, first, reconnect time.Duration) *helperRun {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &helperRun{addr: ln.Addr().String(), launcher: &fakeLauncher{}, done: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		h.done <- ServeHelper(ctx, ln, HelperConfig{
			Options: local, FirstClientTimeout: first, ReconnectTimeout: reconnect, Launcher: h.launcher,
			Machine: calibrationmeta.Metadata{"hostname": "downstream-host", "processor": "Downstream CPU",
				"cores": json.Number("8"), "ramBytes": json.Number("34359738368"), "RAM": "32.00 GiB"},
		})
	}()
	return h
}

func (h *helperRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("helper did not stop")
		return nil
	}
}

func connect(t *testing.T, addr, session string, local Options) (*Client, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Connect(ctx, addr, ClientConfig{Session: session, Options: local,
		ConnectTimeout: 2 * time.Second, ReconnectTimeout: 2 * time.Second})
}

var testSpec = TrialSpec{ID: "t1", Run: "run", WireTopic: "logs", Settings: map[string]string{"transport": "udp", "numWorkers": "2"},
	PayloadMinBytes: 400, PayloadMaxBytes: 1600}

func TestHelperWaitsForFirstClientWithTimeout(t *testing.T) {
	h := startHelper(t, DefaultOptions(), 100*time.Millisecond, time.Second)
	if err := h.wait(t); err == nil || !strings.Contains(err.Error(), "no calibration client") {
		t.Fatalf("first-client timeout: %v", err)
	}
}

func TestHelperRunsTrialAndFinishes(t *testing.T) {
	h := startHelper(t, DefaultOptions(), 2*time.Second, time.Second)
	c, err := connect(t, h.addr, "s1", DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	machine := c.Machine()
	if machine["hostname"] != "downstream-host" || machine["cores"] != json.Number("8") {
		t.Fatalf("downstream machine metadata did not survive hello: %v", machine)
	}
	machine["hostname"] = "changed"
	if c.Machine()["hostname"] != "downstream-host" {
		t.Fatal("machine getter exposed mutable client metadata")
	}
	spec := testSpec
	left := time.Minute
	spec.Timing = &TrialTiming{Elapsed: 30 * time.Second, Remaining: &left}
	dest, err := c.StartTrial(ctx, spec)
	if err != nil || dest != "dest-logs" {
		t.Fatalf("start = %q, %v", dest, err)
	}
	if n, err := c.TrialCount(ctx, "t1"); err != nil || n.Records != 42 {
		t.Fatalf("count = %+v, %v", n, err)
	}
	if _, err := c.TrialCount(ctx, "other"); !errors.Is(err, ErrTrialLost) {
		t.Fatalf("unknown trial: %v", err)
	}
	if n, err := c.StopTrial(ctx, "t1"); err != nil || n.Records != 42 {
		t.Fatalf("stop = %+v, %v", n, err)
	}
	if err := c.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.wait(t); err != nil {
		t.Fatalf("helper after finish: %v", err)
	}
	if trials := h.launcher.started(); len(trials) != 1 || !trials[0].isStopped() || trials[0].spec.Settings["numWorkers"] != "2" {
		t.Fatalf("trials = %+v", trials)
	} else if timing := trials[0].spec.Timing; timing == nil || timing.Elapsed != 30*time.Second ||
		timing.Remaining == nil || *timing.Remaining != time.Minute {
		t.Fatalf("trial timing did not survive the control protocol: %+v", timing)
	}
}

func TestHelperLogsTiming(t *testing.T) {
	left := 53 * time.Minute
	for _, tt := range []struct {
		name   string
		timing *TrialTiming
		want   string
	}{
		{"initial zero percent", &TrialTiming{}, "(~0% done, elapsed 0s)"},
		{"elapsed only", &TrialTiming{Elapsed: 30 * time.Second}, "(~0% done, elapsed 30s)"},
		{"estimated remaining", &TrialTiming{Elapsed: 24 * time.Minute, Remaining: &left}, "(~0% done, elapsed 24m0s, ~53m0s left)"},
		{"older upstream", nil, "Starting calibration trial t1 with"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var message string
			h := helper{ctx: context.Background(), opts: DefaultOptions(), cfg: HelperConfig{
				Launcher: &fakeLauncher{},
				Log: func(format string, args ...any) {
					message = fmt.Sprintf(format, args...)
				},
			}}
			spec := testSpec
			spec.Timing = tt.timing
			resp, _, _ := h.handle(Request{Op: "start", Trial: &spec})
			defer h.stopTrial(true)
			if !resp.OK || !strings.Contains(message, tt.want) {
				t.Fatalf("response = %+v, message = %q, want %q", resp, message, tt.want)
			}
		})
	}
}

func TestHelperRejectsSettingsOutsideCalibration(t *testing.T) {
	h := startHelper(t, DefaultOptions(), 2*time.Second, time.Second)
	c, err := connect(t, h.addr, "s1", DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	for _, settings := range []map[string]string{
		{"transport": "udp", "bootstrapServers": "evil:9092"},
		{"transport": "carrier-pigeon"},
		{"transport": "tcp", "batchSize": "lots"},
	} {
		spec := testSpec
		spec.Settings = settings
		if _, err := c.StartTrial(context.Background(), spec); err == nil {
			t.Fatalf("accepted settings %v", settings)
		}
	}
	if len(h.launcher.started()) != 0 {
		t.Fatal("helper started a trial with rejected settings")
	}
	_ = c.Finish(context.Background())
	_ = h.wait(t)
}

func TestHelperRejectsConcurrentClients(t *testing.T) {
	h := startHelper(t, DefaultOptions(), 2*time.Second, time.Second)
	c, err := connect(t, h.addr, "s1", DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", h.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hello, _ := json.Marshal(Request{Op: "hello", Protocol: ProtocolVersion, Session: "s2"})
	conn.Write(append(hello, '\n'))
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil || resp.OK || !strings.Contains(resp.Error, "another calibration client") {
		t.Fatalf("concurrent client response: %s", line)
	}
	if _, err := c.TrialCount(context.Background(), "none"); !errors.Is(err, ErrTrialLost) {
		t.Fatalf("first client disturbed: %v", err)
	}
	_ = c.Finish(context.Background())
	_ = h.wait(t)
}

func TestHelperKeepsTrialAcrossReconnection(t *testing.T) {
	h := startHelper(t, DefaultOptions(), 2*time.Second, 2*time.Second)
	var logs []string
	c, err := Connect(context.Background(), h.addr, ClientConfig{
		Session: "s1", Options: DefaultOptions(), ConnectTimeout: 2 * time.Second, ReconnectTimeout: 2 * time.Second,
		Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	})
	if err != nil {
		t.Fatal(err)
	}
	connected := "Connected to calibration helper at " + h.addr
	if len(logs) != 1 || logs[0] != connected {
		t.Fatalf("initial connection logs = %v", logs)
	}
	ctx := context.Background()
	if _, err := c.StartTrial(ctx, testSpec); err != nil {
		t.Fatal(err)
	}
	c.dropConnection()
	if n, err := c.TrialCount(ctx, "t1"); err != nil || n.Records != 42 {
		t.Fatalf("count after reconnection = %+v, %v", n, err)
	}
	if strings.Count(strings.Join(logs, "\n"), connected) != 2 {
		t.Fatalf("missing reconnection confirmation: %v", logs)
	}
	if trials := h.launcher.started(); len(trials) != 1 || trials[0].isStopped() {
		t.Fatal("reconnection disturbed the running trial")
	}
	_ = c.Finish(ctx)
	if err := h.wait(t); err != nil {
		t.Fatal(err)
	}
}

func TestHelperDiscardsTrialForNewSession(t *testing.T) {
	h := startHelper(t, DefaultOptions(), 2*time.Second, 2*time.Second)
	c, err := connect(t, h.addr, "s1", DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartTrial(context.Background(), testSpec); err != nil {
		t.Fatal(err)
	}
	c.abandon()
	var c2 *Client
	deadline := time.Now().Add(2 * time.Second)
	for {
		if c2, err = connect(t, h.addr, "s2", DefaultOptions()); err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.TrialCount(context.Background(), "t1"); !errors.Is(err, ErrTrialLost) {
		t.Fatalf("new session sees the old trial: %v", err)
	}
	if trials := h.launcher.started(); !trials[0].isStopped() {
		t.Fatal("old session's trial was not stopped")
	}
	_ = c2.Finish(context.Background())
	_ = h.wait(t)
}

func TestHelperStopsTrialAfterReconnectTimeout(t *testing.T) {
	h := startHelper(t, DefaultOptions(), 2*time.Second, 200*time.Millisecond)
	c, err := connect(t, h.addr, "s1", DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartTrial(context.Background(), testSpec); err != nil {
		t.Fatal(err)
	}
	c.abandon()
	if err := h.wait(t); err == nil || !strings.Contains(err.Error(), "reconnect") {
		t.Fatalf("reconnect timeout: %v", err)
	}
	if trials := h.launcher.started(); !trials[0].isStopped() {
		t.Fatal("trial left running after reconnect timeout")
	}
}

func TestHelperStopsOnConflictingOptions(t *testing.T) {
	local, _ := ParseOptions([]byte(`{"kafka":{"repetitions":1}}`))
	remote, _ := ParseOptions([]byte(`{"kafka":{"repetitions":2}}`))
	h := startHelper(t, local, 2*time.Second, time.Second)
	var logs []string
	if _, err := Connect(context.Background(), h.addr, ClientConfig{
		Session: "s1", Options: remote, ConnectTimeout: 2 * time.Second, ReconnectTimeout: 2 * time.Second,
		Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
	}); err == nil || !strings.Contains(err.Error(), "kafka.repetitions") {
		t.Fatalf("client conflict error: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("reported successful connection despite failed handshake: %v", logs)
	}
	if err := h.wait(t); err == nil || !strings.Contains(err.Error(), "kafka.repetitions") {
		t.Fatalf("helper conflict error: %v", err)
	}
}

func TestClientMergesHelperOptions(t *testing.T) {
	local, _ := ParseOptions([]byte(`{"udp":{"workerCounts":[1,2]}}`))
	h := startHelper(t, local, 2*time.Second, time.Second)
	remote, _ := ParseOptions([]byte(`{"kafka":{"repetitions":1}}`))
	c, err := connect(t, h.addr, "s1", remote)
	if err != nil {
		t.Fatal(err)
	}
	if o := c.Options(); o.Kafka.Repetitions != 1 || len(o.UDP.WorkerCounts) != 2 {
		t.Fatalf("merged options: %+v", o)
	}
	_ = c.Finish(context.Background())
	_ = h.wait(t)
}

func TestClientConnectTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	start := time.Now()
	_, err = Connect(context.Background(), addr, ClientConfig{Session: "s", Options: DefaultOptions(),
		ConnectTimeout: 300 * time.Millisecond, ReconnectTimeout: time.Second})
	if err == nil || !strings.Contains(err.Error(), "helper") || time.Since(start) > 3*time.Second {
		t.Fatalf("connect timeout: %v after %s", err, time.Since(start))
	}
}
