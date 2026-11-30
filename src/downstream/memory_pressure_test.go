package downstream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/internal/memory"
	"sitia.nu/airgap/src/internal/productiontest"
	"sitia.nu/airgap/src/kafka"
)

type testMemorySampler struct {
	sample memory.Sample
	err    error
}

func (s *testMemorySampler) Sample() (memory.Sample, error) { return s.sample, s.err }

type testMemoryShedder struct {
	active bool
	drops  uint64
}

func (s *testMemoryShedder) SetMemoryPressure(active bool) uint64 {
	s.active = active
	if active {
		s.drops += 3
		return 3
	}
	return 0
}
func (s *testMemoryShedder) MemoryDrops() uint64 { return s.drops }

func TestMemoryMonitorThresholdsAndRecovery(t *testing.T) {
	t.Cleanup(func() { kafka.SetMemoryPressure(false) })
	sampler := &testMemorySampler{sample: memory.Sample{Limit: 100, Source: "test"}}
	shedder := &testMemoryShedder{}
	monitor := &memoryMonitor{sampler: sampler, receiver: shedder}
	monitor.reclaiming.Store(true)
	output := productiontest.Capture(t, "INFO", func() {
		for _, usage := range []int64{80, 81, 81, 90, 91, 95, 96, 94, 90} {
			sampler.sample.Current = usage
			monitor.sample()
		}
		if !shedder.active {
			t.Error("shedding stopped before usage fell below 90%")
		}
		sampler.sample.Current = 89
		monitor.sample()
	})
	for _, line := range []string{"[WARN] Downstream memory exceeds 80%", "[ERROR] Downstream memory exceeds 90%", "[ERROR] Downstream memory exceeds 95%", "resumed UDP data after shedding 3 datagrams"} {
		if strings.Count(output, line) != 1 {
			t.Errorf("expected one %q: %s", line, output)
		}
	}
	if shedder.active {
		t.Fatal("shedding did not stop after recovery")
	}
}

func TestMemoryLimitConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("memoryLimitBytes=1000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil || config.memoryLimitBytes != 1000 {
		t.Fatalf("properties limit=%d err=%v", config.memoryLimitBytes, err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_MEMORY_LIMIT_BYTES", "2000")
	config = overrideConfiguration(config)
	config = parseCommandLineOverrides([]string{"--memoryLimitBytes=3000"}, config)
	if config.memoryLimitBytes != 3000 {
		t.Fatalf("CLI limit=%d", config.memoryLimitBytes)
	}
	if err := os.WriteFile(path, []byte("memoryLimitBytes=-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigurationFile(path, defaultConfiguration(), true); err == nil {
		t.Fatal("negative memory limit accepted")
	}
}

func TestMemoryMonitorReportsSamplingFailure(t *testing.T) {
	sampler := &testMemorySampler{err: errors.New("no assigned limit")}
	monitor := &memoryMonitor{sampler: sampler}
	output := productiontest.Capture(t, "INFO", func() {
		monitor.sample()
		monitor.sample()
		sampler.err = nil
		sampler.sample = memory.Sample{Limit: 100}
		monitor.sample()
	})
	if strings.Count(output, "memory monitoring unavailable") != 1 || !strings.Contains(output, "memory monitoring restored") {
		t.Fatalf("unexpected sampling diagnostics: %s", output)
	}
}

type statusProducer struct{ records chan *kgo.Record }

func (*statusProducer) Ping(context.Context) error { return nil }
func (p *statusProducer) Produce(_ context.Context, record *kgo.Record, done func(*kgo.Record, error)) {
	p.records <- record
	done(record, nil)
}
func (*statusProducer) Flush(context.Context) error { return nil }
func (*statusProducer) Close()                      {}

func TestMemoryMonitorEmitsStatus(t *testing.T) {
	producer := &statusProducer{records: make(chan *kgo.Record, 2)}
	kafka.SetProducer(producer, 10)
	t.Cleanup(func() {
		kafka.SetMemoryPressure(false)
		kafka.CloseProducer()
	})
	sampler := &testMemorySampler{sample: memory.Sample{Current: 96, Limit: 100}}
	monitor := &memoryMonitor{sampler: sampler, receiver: &testMemoryShedder{},
		config: TransferConfiguration{target: "kafka", topic: "internal", id: "test"}}
	monitor.reclaiming.Store(true)
	monitor.sample()
	for _, threshold := range []string{"90%", "95%"} {
		select {
		case record := <-producer.records:
			if record.Topic != "internal" || !strings.Contains(string(record.Value), threshold) {
				t.Fatalf("unexpected STATUS record: %+v", record)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing STATUS for %s", threshold)
		}
	}
}
