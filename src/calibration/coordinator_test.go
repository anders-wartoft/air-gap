package calibration

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testUnit = 10 * time.Millisecond

// fakePipeline acts as both the downstream helper and the upstream
// environment: records produced or sent are "delivered" immediately unless the
// configured capacity says otherwise.
type fakePipeline struct {
	t  *testing.T
	mu sync.Mutex

	helperSpec   TrialSpec
	helperActive bool
	upstream     map[string]string
	delivered    map[uint64]bool

	eps            func(upstream, helper map[string]string) float64
	udpCapacity    map[string]int
	rebalances     int
	noPartitions   bool
	loseTrialOnce  bool
	dropAllKafka   bool
	dropLastKafka  bool          // TCP trials lose one record per produce call
	slowKafka      time.Duration // TCP trials deliver one record per interval
	pending        [][]byte
	released       time.Time
	e2eLoss        bool
	e2eStarts      int
	stages         []string
	helperStarts   int
	helperStops    int
	upstreamStarts int
	upstreamStops  int
	udpRates       []int
	progresses     []int
	timings        []*TrialTiming
}

func newPipeline(t *testing.T) *fakePipeline {
	return &fakePipeline{
		t: t,
		eps: func(up, helper map[string]string) float64 {
			v := 1000.0
			if up["kafkaChannelBufferSize"] == "32" {
				v += 500
			}
			if up["tcpAckMaxInFlight"] == "512" {
				v += 300
			}
			if helper["batchSize"] == "128" {
				v += 200
			}
			return v
		},
		udpCapacity: map[string]int{"1": 1500, "2": 5000},
	}
}

func (p *fakePipeline) WireTopic(topic string) (string, string) { return "wire-" + topic, "src" }

func (p *fakePipeline) StartTrial(_ context.Context, spec TrialSpec) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.helperActive {
		p.t.Errorf("helper trial %s started while %s is active", spec.ID, p.helperSpec.ID)
	}
	if spec.WireTopic != "wire-logs" || spec.SourceID != "src" {
		p.t.Errorf("trial routing = %q/%q", spec.WireTopic, spec.SourceID)
	}
	p.helperSpec, p.helperActive, p.delivered = spec, true, map[uint64]bool{}
	p.pending, p.released = nil, time.Now()
	p.stage(spec.Settings["transport"] + "/" + spec.Settings["tcpAckMode"])
	p.helperStarts++
	p.progresses = append(p.progresses, spec.Progress)
	p.timings = append(p.timings, spec.Timing)
	return "dest", nil
}

func (p *fakePipeline) count() Count {
	n := int64(len(p.delivered))
	eps := 1000.0
	if p.upstream != nil {
		eps = p.eps(p.upstream, p.helperSpec.Settings)
	}
	return Count{Records: n, Elapsed: time.Duration(float64(n) / eps * float64(testUnit))}
}

func (p *fakePipeline) TrialCount(_ context.Context, id string) (Count, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.loseTrialOnce {
		p.loseTrialOnce = false
		p.helperActive = false
		return Count{}, ErrTrialLost
	}
	if !p.helperActive || id != p.helperSpec.ID {
		return Count{}, ErrTrialLost
	}
	if p.slowKafka > 0 {
		n := min(int(time.Since(p.released)/p.slowKafka), len(p.pending))
		p.deliver(p.pending[:n])
		p.pending = p.pending[n:]
		p.released = p.released.Add(time.Duration(n) * p.slowKafka)
		if len(p.pending) == 0 {
			p.released = time.Now()
		}
	}
	return p.count(), nil
}

func (p *fakePipeline) StopTrial(_ context.Context, id string) (Count, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.helperActive || id != p.helperSpec.ID {
		return Count{}, ErrTrialLost
	}
	p.helperActive = false
	p.helperStops++
	return p.count(), nil
}

type fakeKafkaTrial struct {
	p          *fakePipeline
	rebalanced bool
}

func (k *fakeKafkaTrial) Rebalanced() bool { return k.rebalanced }
func (k *fakeKafkaTrial) Err() error       { return nil }
func (k *fakeKafkaTrial) Stop() error {
	k.p.mu.Lock()
	defer k.p.mu.Unlock()
	k.p.upstream = nil
	k.p.upstreamStops++
	return nil
}

func (p *fakePipeline) StartKafkaTrial(_ context.Context, topic string, settings map[string]string) (KafkaTrial, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if topic != "logs" {
		p.t.Errorf("kafka trial topic %q", topic)
	}
	if p.noPartitions {
		return nil, ErrNoPartitions
	}
	if !p.helperActive {
		p.t.Error("upstream trial started before the helper trial")
	}
	switch settings["transport"] {
	case "tcp":
		if settings["tcpAckMode"] == "" || settings["tcpAckMode"] != p.helperSpec.Settings["tcpAckMode"] {
			p.t.Errorf("upstream trial settings %v with helper %v", settings, p.helperSpec.Settings)
		}
	case "udp":
		// The end-to-end UDP check runs the real upstream with the selected
		// Kafka and UDP recommendations against a downstream using the
		// selected legacy batch size and worker count.
		p.e2eStarts++
		want := map[string]string{"kafkaChannelBufferSize": "32", "udpPacingDatagramsPerSecond": "3200",
			"udpPacingBytesPerSecond": strconv.Itoa(3200 * 1400), "udpPacingBurstDatagrams": "32"}
		for k, v := range want {
			if settings[k] != v {
				p.t.Errorf("end-to-end upstream %s = %q, want %q (%v)", k, settings[k], v, settings)
			}
		}
		if h := p.helperSpec.Settings; h["transport"] != "udp" || h["batchSize"] != "128" || h["numWorkers"] != "2" {
			p.t.Errorf("end-to-end helper settings %v", h)
		}
	default:
		p.t.Errorf("upstream trial settings %v", settings)
	}
	p.upstream = settings
	p.upstreamStarts++
	k := &fakeKafkaTrial{p: p}
	if p.rebalances > 0 {
		p.rebalances--
		k.rebalanced = true
	}
	return k, nil
}

func (p *fakePipeline) deliver(values [][]byte) {
	for _, v := range values {
		seq, mine, err := ParsePayload(v, p.helperSpec.Run, p.helperSpec.ID, p.helperSpec.PayloadMinBytes, p.helperSpec.PayloadMaxBytes)
		if err != nil || !mine {
			p.t.Errorf("trial %s received foreign or corrupt payload: mine=%v err=%v", p.helperSpec.ID, mine, err)
			continue
		}
		p.delivered[seq] = true
	}
}

func (p *fakePipeline) Produce(_ context.Context, topic string, values [][]byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if topic != "logs" {
		p.t.Errorf("produced to %q", topic)
	}
	if p.upstream != nil && p.helperActive && !p.dropAllKafka {
		if p.e2eLoss && p.upstream["transport"] == "udp" && len(values) > 0 {
			values = values[1:]
		}
		tcp := p.upstream["transport"] == "tcp"
		if p.dropLastKafka && tcp && len(values) > 0 {
			values = values[:len(values)-1]
		}
		if p.slowKafka > 0 && tcp {
			// produce reuses its buffer after Produce returns.
			for _, v := range values {
				p.pending = append(p.pending, append([]byte(nil), v...))
			}
			return nil
		}
		p.deliver(values)
	}
	return nil
}

func (p *fakePipeline) SendUDP(_ context.Context, send UDPSend) (UDPSent, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.helperActive || send.Trial != p.helperSpec.ID || send.Run != p.helperSpec.Run || send.Topic != "logs" {
		p.t.Errorf("udp send %+v while helper trial is %+v", send, p.helperSpec)
	}
	if s := p.helperSpec.Settings; s["transport"] != "udp" || s["batchSize"] != "128" {
		p.t.Errorf("udp trial settings %v; want the selected legacy batch size", s)
	}
	if send.Probe {
		for i := uint64(0); i < 3; i++ {
			p.delivered[send.FirstSeq+i] = true
		}
		return UDPSent{Records: 3, Datagrams: 3, Elapsed: testUnit}, nil
	}
	if send.Burst != 32 || send.PayloadMin != 400 || send.BytesPerSecond != int64(send.Rate)*1400 {
		p.t.Errorf("udp pacing %+v", send)
	}
	p.udpRates = append(p.udpRates, send.Rate)
	n := int64(send.Rate) * int64(send.Duration/testUnit)
	lost := int64(0)
	if send.Rate > p.udpCapacity[p.helperSpec.Settings["numWorkers"]] {
		lost = 1
	}
	for i := int64(0); i < n-lost; i++ {
		p.delivered[send.FirstSeq+uint64(i)] = true
	}
	return UDPSent{Records: n, Datagrams: n, Elapsed: send.Duration}, nil
}

// stage records each change of helper transport/ack mode so tests can check
// that the TCP stages run before UDP.
func (p *fakePipeline) stage(name string) {
	if len(p.stages) == 0 || p.stages[len(p.stages)-1] != name {
		p.stages = append(p.stages, name)
	}
}

func smallOptions(t *testing.T) Options {
	t.Helper()
	o, err := ParseOptions([]byte(`{
		"kafka":{"pollSizes":[4,32],"batchSizes":[32,128],"ackModes":[32],"ackWindows":[256,512],
			"repetitions":1,"warmupSeconds":0,"durationSeconds":2,"drainSeconds":2,"maxBacklogRecords":50},
		"udp":{"rates":[1000,2000,4000,8000],"durationSeconds":1,"drainSeconds":1,
			"workerCounts":[1,2],"initialWorkers":2},
		"rebalanceRetries":3}`))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func runCalibration(t *testing.T, p *fakePipeline, o Options) (*Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return Calibrate(ctx, CoordinatorConfig{Options: o, Topics: []string{"logs"}, Helper: p, Env: p, Run: "run1", unit: testUnit})
}

func values(r *Result, profile string) map[string]int64 {
	return r.Profile("logs", profile).Values
}

func TestCalibrateCompleteRun(t *testing.T) {
	p := newPipeline(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var logs []string
	r, err := Calibrate(ctx, CoordinatorConfig{Options: smallOptions(t), Topics: []string{"logs"}, Helper: p,
		Env: p, Run: "run1", unit: testUnit, Log: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		}})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Complete() {
		t.Fatalf("incomplete result: %+v", r)
	}
	var sawETA bool
	for _, line := range logs {
		if strings.HasPrefix(line, "Kafka trial ") || strings.HasPrefix(line, "UDP rate ") ||
			strings.HasPrefix(line, "UDP 1 workers ") || strings.HasPrefix(line, "UDP 2 workers ") {
			if !strings.Contains(line, "% done, elapsed ") {
				t.Fatalf("measurement log missing elapsed time: %s", line)
			}
			sawETA = sawETA || strings.Contains(line, " left)")
		}
	}
	if !sawETA {
		t.Fatal("upstream never logged estimated remaining time")
	}
	if got := values(r, LegacyTCP); got["kafkaChannelBufferSize"] != 32 || got["batchSize"] != 128 {
		t.Fatalf("legacy = %v", got)
	}
	if got := values(r, ConfirmedTCP); got["kafkaChannelBufferSize"] != 32 || got["batchSize"] != 128 ||
		got["tcpAckMaxInFlight"] != 512 || got["tcpAckMode"] != 32 {
		t.Fatalf("confirmed = %v", got)
	}
	for key, want := range map[string]float64{"legacyTcpMedianEPS.logs": 1700, "confirmedTcpMedianEPS.logs": 2000} {
		text, ok := r.Meta[key].(string)
		if !ok {
			t.Fatalf("%s missing from metadata: %v", key, r.Meta)
		}
		got, err := strconv.ParseFloat(text, 64)
		if err != nil || math.Abs(got-want) > 1 {
			t.Fatalf("%s = %q, want approximately %.0f", key, text, want)
		}
	}
	// Loss-free up to 4000 with two workers, minus the 20% margin; one worker
	// cannot keep up with 3200 datagrams per second.
	if got := values(r, UDP); got["datagramsPerSecond"] != 3200 || got["bytesPerSecond"] != 3200*1400 ||
		got["burstDatagrams"] != 32 || got["numWorkers"] != 2 {
		t.Fatalf("udp = %v", got)
	}
	if p.helperStarts != p.helperStops || p.upstreamStarts != p.upstreamStops {
		t.Fatalf("trials left running: helper %d/%d upstream %d/%d", p.helperStarts, p.helperStops, p.upstreamStarts, p.upstreamStops)
	}
	// 4 legacy + 8 confirmed Kafka trials, then one end-to-end UDP trial.
	if p.upstreamStarts != 4+8+1 || p.e2eStarts != 1 {
		t.Fatalf("upstream trials = %d (end-to-end %d), want 13 (1)", p.upstreamStarts, p.e2eStarts)
	}
	if got := strings.Join(p.stages, ","); got != "tcp/0,tcp/32,udp/" {
		t.Fatalf("stage order = %s, want legacy TCP, confirmed TCP, then UDP", got)
	}
	if strings.Trim(strings.Join(intsToStrings(p.udpRates), ","), ",") != "1000,2000,4000,8000,3200,3200" {
		t.Fatalf("udp rates = %v", p.udpRates)
	}
	// 16 trials are estimated and started, so progress runs from 6% to a 99% cap.
	for i, got := range p.progresses {
		if want := min(99, 100*(i+1)/16); got != want {
			t.Fatalf("progress = %v, trial %d got %d%% want %d%%", p.progresses, i+1, got, want)
		}
		timing := p.timings[i]
		if timing == nil || timing.Elapsed < 0 {
			t.Fatalf("trial %d timing = %+v", i+1, timing)
		}
		if (timing.Remaining != nil) != (i >= 3) {
			t.Fatalf("trial %d ETA availability = %+v", i+1, timing)
		}
	}
}

func TestKafkaProfileStoresSelectedMedianEPS(t *testing.T) {
	p := newPipeline(t)
	p.eps = func(up, _ map[string]string) float64 {
		if up["kafkaChannelBufferSize"] == "4" {
			return 9600
		}
		return 10000
	}
	o := smallOptions(t)
	o.Kafka.Repetitions = 2
	c := coordinator{
		cfg: CoordinatorConfig{Helper: p, Env: p, Run: "median"},
		o:   o, unit: testUnit, result: NewResult([]string{"logs"}), started: time.Now(),
	}
	ok, err := c.runProfile("logs", LegacyTCP, func() (map[string]int64, error) {
		return c.kafkaStage(context.Background(), "logs", false)
	})
	if err != nil || !ok {
		t.Fatalf("calibration failed: %v", err)
	}
	if got := c.result.Profile("logs", LegacyTCP).Values; got["kafkaChannelBufferSize"] != 4 {
		t.Fatalf("wrong selected profile: %v", got)
	}
	text, ok := c.result.Meta["legacyTcpMedianEPS.logs"].(string)
	if !ok {
		t.Fatalf("missing selected throughput: %v", c.result.Meta)
	}
	eps, err := strconv.ParseFloat(text, 64)
	if err != nil || math.Abs(eps-9600) > 1 {
		t.Fatalf("selected median EPS = %q, want approximately 9600 (not 10000)", text)
	}
}

func TestCalibrationTimeEstimate(t *testing.T) {
	start := time.Now()
	for _, tt := range []struct {
		name      string
		completed int
		skipped   int
		want      time.Duration
		hasETA    bool
	}{
		{name: "warming up", completed: 2},
		{name: "completed trials not rounded percent", completed: 3, want: 130 * time.Second, hasETA: true},
		{name: "skipped steps", completed: 3, skipped: 4, want: 90 * time.Second, hasETA: true},
		{name: "complete", completed: 16, hasETA: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := coordinator{started: start, plannedTrials: 16, completed: tt.completed, skipped: tt.skipped}
			timing := c.timing(start.Add(30 * time.Second))
			if timing.Elapsed != 30*time.Second || (timing.Remaining != nil) != tt.hasETA {
				t.Fatalf("timing = %+v", timing)
			}
			if timing.Remaining != nil && *timing.Remaining != tt.want {
				t.Fatalf("remaining = %s, want %s", *timing.Remaining, tt.want)
			}
		})
	}
}

func TestCalibrateResumesKafkaAndRetriesUDP(t *testing.T) {
	for _, status := range []string{StatusFailed, StatusSkipped} {
		t.Run(status, func(t *testing.T) {
			resume := successfulResult()
			if status == StatusFailed {
				resume.SetFailed("logs", UDP, "UDP loss")
			} else {
				resume.SetSkipped("logs", UDP, "not measured")
			}
			p := newPipeline(t)
			var logs []string
			checkpoints := 0
			res, err := Calibrate(context.Background(), CoordinatorConfig{
				Options: smallOptions(t), Topics: []string{"logs"}, Helper: p, Env: p, Run: "resumed",
				unit: testUnit, Resume: resume,
				Log: func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
				Checkpoint: func(r *Result) error {
					checkpoints++
					if !r.Complete() {
						t.Fatal("resumed UDP success did not complete the result")
					}
					return nil
				},
			})
			if err != nil || !res.Complete() {
				t.Fatalf("resumed calibration: %v", err)
			}
			if p.upstreamStarts != 1 || p.e2eStarts != 1 || p.helperStarts != 4 || checkpoints != 1 {
				t.Fatalf("resumed trials: upstream=%d e2e=%d helper=%d checkpoints=%d",
					p.upstreamStarts, p.e2eStarts, p.helperStarts, checkpoints)
			}
			for _, profile := range []string{LegacyTCP, ConfirmedTCP} {
				if !reflect.DeepEqual(res.Profile("logs", profile), resume.Profile("logs", profile)) {
					t.Fatalf("%s recommendations were not preserved", profile)
				}
			}
			if p.progresses[0] != 81 || p.timings[0].Remaining != nil {
				t.Fatalf("resumed progress/ETA = %d/%+v", p.progresses[0], p.timings[0])
			}
			if !strings.Contains(strings.Join(logs, "\n"), "Reusing successful calibration stage legacyTcp") {
				t.Fatal("resumed stage was not logged")
			}
			if resume.Profile("logs", UDP).Status != status {
				t.Fatal("calibration mutated the supplied checkpoint")
			}
		})
	}
}

func TestCalibrateCheckpointsKafkaBeforeUDPFailure(t *testing.T) {
	p := newPipeline(t)
	p.udpCapacity = map[string]int{}
	output := filepath.Join(t.TempDir(), "calibration.json")
	res, err := Calibrate(context.Background(), CoordinatorConfig{
		Options: smallOptions(t), Topics: []string{"logs"}, Helper: p, Env: p, Run: "run1", unit: testUnit,
		Checkpoint: func(r *Result) error {
			_, err := r.Write(output)
			return err
		},
	})
	if err == nil || res.Profile("logs", UDP).Status != StatusFailed {
		t.Fatalf("UDP loss did not fail calibration: %v", err)
	}
	data, err := os.ReadFile(PartialPath(output))
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := ParseResult(data)
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint.Profile("logs", LegacyTCP).Status != StatusSucceeded ||
		checkpoint.Profile("logs", ConfirmedTCP).Status != StatusSucceeded {
		t.Fatal("successful Kafka stages were not checkpointed")
	}
	if checkpoint.Meta["legacyTcpMedianEPS.logs"] == nil || checkpoint.Meta["confirmedTcpMedianEPS.logs"] == nil {
		t.Fatalf("checkpoint lost successful throughput measurements: %v", checkpoint.Meta)
	}
}

func TestCalibratePreservesResumeOnFatalError(t *testing.T) {
	resume := successfulResult()
	resume.SetFailed("logs", LegacyTCP, "retry")
	resume.SetFailed("logs", UDP, "retry")
	resume.SetSuccess("later", LegacyTCP, map[string]int64{"batchSize": 128, "kafkaChannelBufferSize": 32})
	p := newPipeline(t)
	p.noPartitions = true
	res, err := Calibrate(context.Background(), CoordinatorConfig{
		Options: smallOptions(t), Topics: []string{"logs", "later"}, Helper: p, Env: p,
		Run: "run1", unit: testUnit, Resume: resume,
	})
	if err == nil || res.Profile("logs", ConfirmedTCP).Status != StatusSucceeded ||
		res.Profile("later", LegacyTCP).Status != StatusSucceeded {
		t.Fatalf("fatal error discarded successful profiles: %v, %+v", err, res.profiles)
	}
}

func TestCalibrateStopsOnCheckpointError(t *testing.T) {
	p := newPipeline(t)
	failure := errors.New("disk full")
	res, err := Calibrate(context.Background(), CoordinatorConfig{
		Options: smallOptions(t), Topics: []string{"logs"}, Helper: p, Env: p, Run: "run1", unit: testUnit,
		Checkpoint: func(*Result) error { return failure },
	})
	if !errors.Is(err, failure) || p.upstreamStarts != 4 || res.Profile("logs", LegacyTCP).Status != StatusSucceeded {
		t.Fatalf("checkpoint error was not surfaced before the next stage: %v", err)
	}
}

func intsToStrings(v []int) []string {
	out := make([]string, len(v))
	for i, n := range v {
		out[i] = strconv.Itoa(n)
	}
	return out
}

func TestCalibrateNoPartitionsIsFatal(t *testing.T) {
	p := newPipeline(t)
	p.noPartitions = true
	r, err := runCalibration(t, p, smallOptions(t))
	if err == nil || !errors.Is(err, ErrNoPartitions) {
		t.Fatalf("error = %v", err)
	}
	if got := r.Profile("logs", UDP); got.Status != StatusSkipped || got.Reason == "" {
		t.Fatalf("udp profile = %+v", got)
	}
	if len(p.udpRates) != 0 {
		t.Fatalf("udp stage ran after a fatal Kafka error: %v", p.udpRates)
	}
	if got := r.Profile("logs", LegacyTCP); got.Status != StatusFailed || !strings.Contains(got.Reason, "no partitions") {
		t.Fatalf("legacy profile = %+v", got)
	} else if got.Events != nil || got.Values != nil {
		t.Fatal("startup failure fabricated diagnostic values or counts")
	}
	if got := r.Profile("logs", ConfirmedTCP); got.Status != StatusSkipped || got.Reason == "" {
		t.Fatalf("confirmed profile = %+v", got)
	}
	if p.helperStarts != p.helperStops {
		t.Fatal("helper trial left running after fatal error")
	}
}

func TestCalibrateRetriesRebalancedTrials(t *testing.T) {
	p := newPipeline(t)
	p.rebalances = 2
	r, err := runCalibration(t, p, smallOptions(t))
	if err != nil || !r.Complete() {
		t.Fatalf("rebalance retries: %v", err)
	}
	if p.upstreamStarts != 13+2 {
		t.Fatalf("upstream trials = %d, want 15", p.upstreamStarts)
	}
	if p.timings[4].Remaining != nil || p.timings[5].Remaining == nil {
		t.Fatal("ETA counted rebalance retries as completed trials")
	}

	p = newPipeline(t)
	p.rebalances = 100
	o := smallOptions(t)
	o.RebalanceRetries = 1
	r, err = runCalibration(t, p, o)
	if err == nil || !strings.Contains(err.Error(), "rebalance") {
		t.Fatalf("exhausted retries: %v", err)
	}
	if got := r.Profile("logs", LegacyTCP); got.Status != StatusFailed || !strings.Contains(got.Reason, "rebalance") {
		t.Fatalf("legacy = %+v", got)
	}
	if r.Profile("logs", ConfirmedTCP).Status != StatusSkipped || r.Profile("logs", UDP).Status != StatusSkipped {
		t.Fatal("calibration continued after exhausting rebalance retries")
	}
}

func TestCalibrateLossyUDPFailsOnlyThatProfile(t *testing.T) {
	p := newPipeline(t)
	p.udpCapacity = map[string]int{}
	r, err := runCalibration(t, p, smallOptions(t))
	if err == nil {
		t.Fatal("lossy UDP calibration succeeded")
	}
	if got := r.Profile("logs", UDP); got.Status != StatusFailed || !strings.Contains(got.Reason, "loss") {
		t.Fatalf("udp = %+v", got)
	} else if got.Events == nil || got.Events.Sent != 1000 || got.Events.Failed != 1 || got.Events.Percent != 0.1 ||
		got.Values["datagramsPerSecond"] != 1000 || got.Values["numWorkers"] != 2 {
		t.Fatalf("failed rate sweep did not retain measured rate/counts (excluding probes): %+v", got)
	}
	if r.Profile("logs", LegacyTCP).Status != StatusSucceeded || r.Profile("logs", ConfirmedTCP).Status != StatusSucceeded {
		t.Fatal("kafka stages did not run after a UDP stage failure")
	}
}

func TestCalibrateRepeatsLostTrial(t *testing.T) {
	p := newPipeline(t)
	p.loseTrialOnce = true
	r, err := runCalibration(t, p, smallOptions(t))
	if err != nil || !r.Complete() {
		t.Fatalf("lost trial not repeated: %v", err)
	}
}

func TestCalibrateReportsMissingDelivery(t *testing.T) {
	p := newPipeline(t)
	p.dropAllKafka = true
	r, err := runCalibration(t, p, smallOptions(t))
	if err == nil {
		t.Fatal("calibration without delivery succeeded")
	}
	if got := r.Profile("logs", LegacyTCP); got.Status != StatusFailed || !strings.Contains(got.Reason, "routing") {
		t.Fatalf("legacy = %+v", got)
	} else if got.Events == nil || got.Events.Sent <= 0 || got.Events.Failed != got.Events.Sent || got.Events.Percent != 100 ||
		got.Values["batchSize"] != 32 || got.Values["kafkaChannelBufferSize"] != 4 {
		t.Fatalf("failed TCP trial lost its settings/counts: %+v", got)
	}
	if got := r.Profile("logs", UDP); got.Status != StatusSkipped || !strings.Contains(got.Reason, "legacy") {
		t.Fatalf("udp without legacy Kafka recommendations = %+v", got)
	}
	if len(p.udpRates) != 0 {
		t.Fatalf("udp stage ran without legacy Kafka recommendations: %v", p.udpRates)
	}
}

func TestCalibrateEndToEndUDPLossFailsUDPProfile(t *testing.T) {
	p := newPipeline(t)
	p.e2eLoss = true
	r, err := runCalibration(t, p, smallOptions(t))
	if err == nil {
		t.Fatal("lossy end-to-end UDP check succeeded")
	}
	if got := r.Profile("logs", UDP); got.Status != StatusFailed || !strings.Contains(got.Reason, "end-to-end") {
		t.Fatalf("udp = %+v", got)
	} else if got.Events == nil || got.Events.Sent <= 0 || got.Events.Sent > 3200 || got.Events.Failed <= 0 ||
		got.Events.Sent-got.Events.Failed != int64(len(p.delivered)) ||
		got.Values["datagramsPerSecond"] != 3200 || got.Values["numWorkers"] != 2 {
		t.Fatalf("end-to-end counts replaced by an earlier zero-loss synthetic run: %+v", got)
	}
	if r.Profile("logs", LegacyTCP).Status != StatusSucceeded || r.Profile("logs", ConfirmedTCP).Status != StatusSucceeded {
		t.Fatal("kafka profiles lost after an end-to-end UDP failure")
	}
	if p.helperStarts != p.helperStops || p.upstreamStarts != p.upstreamStops {
		t.Fatal("trials left running after an end-to-end failure")
	}
}

func TestFailedProfileBestRunRoundTripsWithoutBeingResumed(t *testing.T) {
	values := map[string]int64{"datagramsPerSecond": 2400, "bytesPerSecond": 3360000, "burstDatagrams": 32, "numWorkers": 2}
	c := coordinator{o: DefaultOptions(), result: successfulResult(), started: time.Now()}
	c.result.SetFailed("logs", UDP, "not measured")
	ok, err := c.runProfile("logs", UDP, func() (map[string]int64, error) {
		c.observe(values, 24000, 23992, time.Second)
		values["numWorkers"] = 20
		c.observe(values, 48000, 47900, time.Second)
		return nil, failProfile("end-to-end UDP loss")
	})
	if ok || err != nil {
		t.Fatalf("profile failure should remain nonfatal: %v, %v", ok, err)
	}
	got := c.result.Profile("logs", UDP)
	if got.Events == nil || got.Events.Sent != 24000 || got.Events.Failed != 8 || got.Values["numWorkers"] != 2 {
		t.Fatalf("best measured run = %+v", got)
	}
	output := filepath.Join(t.TempDir(), "calibration.json")
	path, err := c.result.Write(output)
	if err != nil || path != PartialPath(output) {
		t.Fatalf("failed profile was not saved as partial: %q, %v", path, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseResult(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(parsed.Profile("logs", UDP), got) {
		t.Fatal("checkpoint dropped best-run values or counts")
	}
	resumed := NewResult([]string{"logs"})
	resumed.ReuseSuccesses(parsed)
	if resumed.Profile("logs", UDP).Status != StatusSkipped || resumed.Profile("logs", UDP).Values != nil {
		t.Fatal("diagnostic failed settings were resumed as validated success")
	}
}

func TestCalibrateStopsWhenCancelled(t *testing.T) {
	p := newPipeline(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, err := Calibrate(ctx, CoordinatorConfig{Options: smallOptions(t), Topics: []string{"logs"}, Helper: p, Env: p, Run: "run1", unit: testUnit})
	if !errors.Is(err, context.Canceled) || r.Complete() {
		t.Fatalf("cancelled calibration: %v", err)
	}
}

func TestCalibrateWaitsWhileSlowDeliveryProgresses(t *testing.T) {
	p := newPipeline(t)
	// The 50-record backlog takes about 100ms to deliver; drainSeconds is
	// 20ms, but delivery never stalls for that long.
	p.slowKafka = 2 * time.Millisecond
	r, err := runCalibration(t, p, smallOptions(t))
	if err != nil {
		t.Fatalf("slow but steady delivery failed: %v\nlegacy %+v\nconfirmed %+v", err,
			r.Profile("logs", LegacyTCP), r.Profile("logs", ConfirmedTCP))
	}
}

func TestCalibrateFailsWhenDeliveryStalls(t *testing.T) {
	p := newPipeline(t)
	p.dropLastKafka = true
	start := time.Now()
	r, err := runCalibration(t, p, smallOptions(t))
	if err == nil {
		t.Fatal("calibration with lost records succeeded")
	}
	if got := r.Profile("logs", LegacyTCP); got.Status != StatusFailed || !strings.Contains(got.Reason, "missing") {
		t.Fatalf("legacy = %+v", got)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stalled delivery took %s to fail", elapsed)
	}
}
