package calibration

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestDefaultOptionsMatchSpecification(t *testing.T) {
	o := DefaultOptions()
	checks := []struct {
		name      string
		got, want any
	}{
		{"kafka.pollSizes", o.Kafka.PollSizes, []int{4, 32, 128, 512}},
		{"kafka.batchSizes", o.Kafka.BatchSizes, []int{32, 128, 512}},
		{"kafka.ackModes", o.Kafka.AckModes, []int{32, 128}},
		{"kafka.ackWindows", o.Kafka.AckWindows, []int{256, 512, 1024, 4096}},
		{"kafka.repetitions", o.Kafka.Repetitions, 2},
		{"kafka.warmupSeconds", o.Kafka.WarmupSeconds, 3},
		{"kafka.durationSeconds", o.Kafka.DurationSeconds, 10},
		{"kafka.nearBestPercent", o.Kafka.NearBestPercent, 5},
		{"kafka.legacyPriority", o.Kafka.LegacyPriority, []string{"kafkaChannelBufferSize", "batchSize"}},
		{"kafka.confirmedPriority", o.Kafka.ConfirmedPriority, []string{"kafkaChannelBufferSize", "batchSize", "tcpAckMaxInFlight", "tcpAckMode"}},
		{"kafka.payloadMinBytes", o.Kafka.PayloadMinBytes, 400},
		{"kafka.payloadMaxBytes", o.Kafka.PayloadMaxBytes, 1600},
		{"udp.rates", o.UDP.Rates, []int{12000, 24000, 40000, 60000, 85000}},
		{"udp.durationSeconds", o.UDP.DurationSeconds, 10},
		{"udp.drainSeconds", o.UDP.DrainSeconds, 3},
		{"udp.burstDatagrams", o.UDP.BurstDatagrams, 32},
		{"udp.workerCounts", o.UDP.WorkerCounts, []int{2, 10, 20}},
		{"udp.initialWorkers", o.UDP.InitialWorkers, 10},
		{"udp.safetyMarginPercent", o.UDP.SafetyMarginPercent, 20},
		{"udp.workerTiePreference", o.UDP.WorkerTiePreference, "fewer"},
		{"udp.frameBytes", o.UDP.FrameBytes, 1400},
		{"control.port", o.Control.Port, 1236},
		{"control.firstClientTimeoutSeconds", o.Control.FirstClientTimeoutSeconds, 300},
		{"control.connectTimeoutSeconds", o.Control.ConnectTimeoutSeconds, 300},
		{"control.reconnectTimeoutSeconds", o.Control.ReconnectTimeoutSeconds, 300},
		{"rebalanceRetries", o.RebalanceRetries, 3},
	}
	for _, c := range checks {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if err := o.Validate(); err != nil {
		t.Fatalf("defaults do not validate: %v", err)
	}
	if len(o.Explicit()) != 0 {
		t.Fatalf("defaults have explicit options: %v", o.Explicit())
	}
}

func TestParseOptionsAppliesValuesAndTracksExplicit(t *testing.T) {
	o, err := ParseOptions([]byte(`{"kafka":{"pollSizes":[8,16],"repetitions":1},
		"udp":{"workerTiePreference":"more"},"control":{"port":2000},"topics":["a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(o.Kafka.PollSizes, []int{8, 16}) || o.Kafka.Repetitions != 1 ||
		o.UDP.WorkerTiePreference != "more" || o.Control.Port != 2000 || !reflect.DeepEqual(o.Topics, []string{"a"}) {
		t.Fatalf("values not applied: %+v", o)
	}
	if !reflect.DeepEqual(o.Kafka.BatchSizes, DefaultOptions().Kafka.BatchSizes) {
		t.Fatalf("omitted option lost its default: %v", o.Kafka.BatchSizes)
	}
	want := []string{"control.port", "kafka.pollSizes", "kafka.repetitions", "topics", "udp.workerTiePreference"}
	if got := o.Explicit(); !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit = %v, want %v", got, want)
	}
	shared := o.Shared()
	if _, ok := shared["control.port"]; ok {
		t.Fatal("control options are local and must not be shared")
	}
	if string(shared["kafka.pollSizes"]) != "[8,16]" {
		t.Fatalf("shared pollSizes = %s", shared["kafka.pollSizes"])
	}
}

func TestParseOptionsRejectsInvalidInput(t *testing.T) {
	cases := map[string]string{
		"unknown":          `{"kafka":{"pollSize":[1]}}`,
		"unknown section":  `{"dedup":{}}`,
		"duplicate":        `{"kafka":{"repetitions":1,"repetitions":2}}`,
		"not increasing":   `{"kafka":{"pollSizes":[32,4]}}`,
		"equal entries":    `{"udp":{"rates":[2000,2000]}}`,
		"empty list":       `{"kafka":{"batchSizes":[]}}`,
		"batch too large":  `{"kafka":{"batchSizes":[1024]}}`,
		"not permutation":  `{"kafka":{"legacyPriority":["batchSize"]}}`,
		"bad priority":     `{"kafka":{"legacyPriority":["batchSize","tcpAckMode"]}}`,
		"tie":              `{"udp":{"workerTiePreference":"sideways"}}`,
		"zero duration":    `{"kafka":{"durationSeconds":0}}`,
		"fraction":         `{"kafka":{"repetitions":1.5}}`,
		"wrong type":       `{"udp":{"rates":"12000"}}`,
		"trailing":         `{} {}`,
		"payload order":    `{"kafka":{"payloadMinBytes":900,"payloadMaxBytes":800}}`,
		"payload too tiny": `{"udp":{"payloadMinBytes":10}}`,
		"empty topic":      `{"topics":[""]}`,
		"duplicate topic":  `{"topics":["a","a"]}`,
		"port":             `{"control":{"port":70000}}`,
		"not object":       `[]`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseOptions([]byte(input)); err == nil {
				t.Fatalf("accepted %s", input)
			}
		})
	}
}

func TestMergeOptionsDetectsConflicts(t *testing.T) {
	local, err := ParseOptions([]byte(`{"kafka":{"repetitions":1},"control":{"reconnectTimeoutSeconds":10}}`))
	if err != nil {
		t.Fatal(err)
	}
	same := map[string]json.RawMessage{"kafka.repetitions": json.RawMessage(`1`), "udp.rates": json.RawMessage(`[1000,2000]`)}
	merged, err := MergeOptions(local, same)
	if err != nil {
		t.Fatalf("equal values rejected: %v", err)
	}
	if merged.Kafka.Repetitions != 1 || !reflect.DeepEqual(merged.UDP.Rates, []int{1000, 2000}) || merged.Control.ReconnectTimeoutSeconds != 10 {
		t.Fatalf("merge result: %+v", merged)
	}
	if _, err := MergeOptions(local, map[string]json.RawMessage{"kafka.repetitions": json.RawMessage(`3`)}); err == nil ||
		!strings.Contains(err.Error(), "kafka.repetitions") {
		t.Fatalf("conflict not reported: %v", err)
	}
	if _, err := MergeOptions(local, map[string]json.RawMessage{"control.port": json.RawMessage(`9`)}); err == nil {
		t.Fatal("remote control options must be rejected")
	}
	if _, err := MergeOptions(local, map[string]json.RawMessage{"kafka.bogus": json.RawMessage(`1`)}); err == nil {
		t.Fatal("unknown remote option accepted")
	}
	if _, err := MergeOptions(local, map[string]json.RawMessage{"udp.rates": json.RawMessage(`[2,1]`)}); err == nil {
		t.Fatal("invalid remote option accepted")
	}
}

func TestResolveTopics(t *testing.T) {
	o := DefaultOptions()
	if got, err := o.ResolveTopics([]string{"logs"}, nil); err != nil || !reflect.DeepEqual(got, []string{"logs"}) {
		t.Fatalf("single topic: %v %v", got, err)
	}
	if _, err := o.ResolveTopics([]string{"a", "b"}, nil); err == nil || !strings.Contains(err.Error(), "topics") {
		t.Fatalf("multiple topics without selection: %v", err)
	}
	o.Topics = []string{"b"}
	if got, err := o.ResolveTopics([]string{"a", "b"}, nil); err != nil || !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("selection: %v %v", got, err)
	}
	o.Topics = []string{"c"}
	if _, err := o.ResolveTopics([]string{"a", "b"}, nil); err == nil {
		t.Fatal("unconfigured topic accepted")
	}
	pattern := regexp.MustCompile("^logs-.*$")
	o.Topics = nil
	if _, err := o.ResolveTopics([]string{"^logs-.*$"}, pattern); err == nil {
		t.Fatal("topic pattern needs an explicit selection")
	}
	o.Topics = []string{"logs-a"}
	if got, err := o.ResolveTopics([]string{"^logs-.*$"}, pattern); err != nil || !reflect.DeepEqual(got, []string{"logs-a"}) {
		t.Fatalf("pattern selection: %v %v", got, err)
	}
	o.Topics = []string{"other"}
	if _, err := o.ResolveTopics([]string{"^logs-.*$"}, pattern); err == nil {
		t.Fatal("selection outside the pattern accepted")
	}
}
