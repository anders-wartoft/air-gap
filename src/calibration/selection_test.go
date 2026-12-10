package calibration

import (
	"math"
	"reflect"
	"testing"
)

func TestObservedRunPrefersLowestLossThenVerifiedThroughput(t *testing.T) {
	for _, tt := range []struct {
		name          string
		run, previous observedRun
		want          bool
	}{
		{"lower fraction despite more missing", observedRun{sent: 10000, failed: 2, throughput: 1}, observedRun{sent: 100, failed: 1, throughput: 100}, true},
		{"higher fraction despite faster delivery", observedRun{sent: 100, failed: 1, throughput: 100}, observedRun{sent: 10000, failed: 2, throughput: 1}, false},
		{"same fraction higher throughput", observedRun{sent: 200, failed: 2, throughput: 20}, observedRun{sent: 100, failed: 1, throughput: 10}, true},
		{"exact tie retains previous", observedRun{sent: 200, failed: 2, throughput: 10}, observedRun{sent: 100, failed: 1, throughput: 10}, false},
		{"large counts do not overflow", observedRun{sent: math.MaxInt64, failed: math.MaxInt64 - 2}, observedRun{sent: math.MaxInt64, failed: math.MaxInt64 - 1}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.run.betterThan(&tt.previous); got != tt.want {
				t.Fatalf("better = %v, want %v", got, tt.want)
			}
		})
	}
}

func kafkaRuns(params map[string]int, eps ...float64) []KafkaMeasurement {
	var out []KafkaMeasurement
	for _, e := range eps {
		out = append(out, KafkaMeasurement{Params: params, EPS: e})
	}
	return out
}

func TestSelectKafkaUsesMedianNearBestAndPriority(t *testing.T) {
	var ms []KafkaMeasurement
	ms = append(ms, kafkaRuns(map[string]int{"kafkaChannelBufferSize": 4, "batchSize": 512}, 50000, 51000, 99999)...)
	ms = append(ms, kafkaRuns(map[string]int{"kafkaChannelBufferSize": 32, "batchSize": 32}, 96000, 97000, 1)...)
	ms = append(ms, kafkaRuns(map[string]int{"kafkaChannelBufferSize": 128, "batchSize": 32}, 100000, 100000, 100000)...)
	ms = append(ms, kafkaRuns(map[string]int{"kafkaChannelBufferSize": 32, "batchSize": 128}, 99000, 99000, 99000)...)
	got, err := SelectKafka(ms, 5, []string{"kafkaChannelBufferSize", "batchSize"})
	if err != nil {
		t.Fatal(err)
	}
	// Medians: 51000, 96000, 100000, 99000. Within 5%: the last three; the
	// smallest poll size wins, then the smallest batch size.
	if want := map[string]int{"kafkaChannelBufferSize": 32, "batchSize": 32}; !reflect.DeepEqual(got, want) {
		t.Fatalf("selected %v, want %v", got, want)
	}
	got, err = SelectKafka(ms, 5, []string{"batchSize", "kafkaChannelBufferSize"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"kafkaChannelBufferSize": 32, "batchSize": 32}; !reflect.DeepEqual(got, want) {
		t.Fatalf("batch priority selected %v, want %v", got, want)
	}
	got, err = SelectKafka(ms, 0, []string{"kafkaChannelBufferSize", "batchSize"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"kafkaChannelBufferSize": 128, "batchSize": 32}; !reflect.DeepEqual(got, want) {
		t.Fatalf("nearBestPercent=0 selected %v, want %v", got, want)
	}
}

func TestSelectKafkaRejectsNoThroughput(t *testing.T) {
	ms := kafkaRuns(map[string]int{"kafkaChannelBufferSize": 4, "batchSize": 32}, 0, 0)
	if _, err := SelectKafka(ms, 5, []string{"kafkaChannelBufferSize", "batchSize"}); err == nil {
		t.Fatal("selected a candidate without throughput")
	}
	if _, err := SelectKafka(nil, 5, nil); err == nil {
		t.Fatal("selected from no measurements")
	}
}

func TestRecommendUDPRate(t *testing.T) {
	sweep := []RateMeasurement{
		{Rate: 12000, Achieved: 11900, LossFree: true},
		{Rate: 24000, Achieved: 25000, LossFree: true},
		{Rate: 40000, Achieved: 39000, LossFree: false},
		{Rate: 60000, Achieved: 59000, LossFree: true},
	}
	if got := RecommendUDPRate(sweep, 20); got != 19200 {
		t.Fatalf("recommended %d, want 19200 (capped 24000 minus 20%%, stopping at the first lossy rate)", got)
	}
	if got := RecommendUDPRate([]RateMeasurement{{Rate: 12000, Achieved: 12000, LossFree: false}}, 20); got != 0 {
		t.Fatalf("lossy sweep recommended %d", got)
	}
}

func TestSelectWorkers(t *testing.T) {
	ms := []WorkerMeasurement{
		{Workers: 2, Achieved: 9000, LossFree: true},
		{Workers: 10, Achieved: 9000, LossFree: true},
		{Workers: 20, Achieved: 9500, LossFree: false},
	}
	if got, err := SelectWorkers(ms, "fewer"); err != nil || got.Workers != 2 {
		t.Fatalf("fewer: %+v %v", got, err)
	}
	if got, err := SelectWorkers(ms, "more"); err != nil || got.Workers != 10 {
		t.Fatalf("more: %+v %v", got, err)
	}
	ms[1].Achieved = 9100
	if got, err := SelectWorkers(ms, "fewer"); err != nil || got.Workers != 10 {
		t.Fatalf("highest rate: %+v %v", got, err)
	}
	if _, err := SelectWorkers([]WorkerMeasurement{{Workers: 2, Achieved: 10}}, "fewer"); err == nil {
		t.Fatal("selected a lossy worker count")
	}
}
