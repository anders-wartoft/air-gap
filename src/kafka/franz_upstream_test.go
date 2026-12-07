package kafka

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func TestFranzBatchRejectsUnderscoreTopic(t *testing.T) {
	err := deliverFranzBatch(context.Background(), 0, []*kgo.Record{{Topic: "bad_topic"}}, nil,
		func(string, []byte, time.Time, []byte) bool {
			t.Error("unsupported discovered topic was delivered")
			return true
		}, func(...*kgo.Record) { t.Error("unsupported discovered topic was committed") })
	if err == nil || !strings.Contains(err.Error(), "underscore") {
		t.Fatalf("unsupported discovered topic error = %v", err)
	}
}

func TestFranzUpstreamDiscoversTopicsWithKafka(t *testing.T) {
	broker := os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")
	if broker == "" {
		t.Skip("AIRGAP_FRANZ_KAFKA_BROKER is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	admin, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	prefix := fmt.Sprintf("airgap-discovery-%d", time.Now().UnixNano())
	topics := []string{prefix + "-initial", prefix + "-new"}
	defer func() {
		req := kmsg.NewPtrDeleteTopicsRequest()
		req.TopicNames = topics
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := req.RequestWith(cleanupCtx, admin); err != nil {
			t.Errorf("delete discovery topics: %v", err)
		}
	}()
	produce := func(topic string) {
		t.Helper()
		req := kmsg.NewPtrCreateTopicsRequest()
		req.Topics = []kmsg.CreateTopicsRequestTopic{{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}}
		resp, err := req.RequestWith(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Topics) != 1 || resp.Topics[0].ErrorCode != 0 {
			t.Fatalf("create discovery topic: %+v", resp.Topics)
		}
		if err := admin.ProduceSync(ctx, &kgo.Record{Topic: topic, Value: []byte("retained")}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	produce(topics[0])
	got, done := make(chan string, 2), make(chan struct{})
	go func() {
		defer close(done)
		ReadUpstreamWithFranz(ctx, prefix, 0, broker, "^"+regexp.QuoteMeta(prefix)+"-.*$", prefix, "",
			func(id string, _ []byte, _ time.Time, _ []byte) bool {
				select {
				case got <- id:
					return true
				case <-ctx.Done():
					return false
				}
			}, ConsumerSettings{TopicPattern: true})
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Error("discovery consumer did not stop")
		}
	}()
	for i, topic := range topics {
		if i > 0 {
			produce(topic)
		}
		select {
		case id := <-got:
			if id != topic+"_0_0" {
				t.Fatalf("discovered record = %q, want %s_0_0", id, topic)
			}
		case <-ctx.Done():
			t.Fatalf("topic %s was not discovered: %v", topic, ctx.Err())
		}
	}
}
func TestFranzBatchDoesNotMarkFailedDelivery(t *testing.T) {
	records := []*kgo.Record{
		{Topic: "export", Partition: 2, Offset: 5},
		{Topic: "export", Partition: 2, Offset: 6},
		{Topic: "export", Partition: 2, Offset: 7},
	}
	var sent []string
	var marked []*kgo.Record
	err := deliverFranzBatch(context.Background(), 0, records, nil,
		func(id string, _ []byte, _ time.Time, _ []byte) bool {
			sent = append(sent, id)
			return id != "export_2_6"
		}, func(records ...*kgo.Record) { marked = append(marked, records...) })
	if err == nil || len(sent) != 2 || len(marked) != 1 || marked[0] != records[0] {
		t.Fatalf("error=%v sent=%v marked=%v", err, sent, marked)
	}
}

func TestFranzBatchMarksOnlyTheConfirmedContiguousPrefix(t *testing.T) {
	records := []*kgo.Record{
		{Topic: "export", Offset: 0}, {Topic: "export", Offset: 1}, {Topic: "export", Offset: 2},
	}
	var marked []*kgo.Record
	settings := ConsumerSettings{
		DeliveryWindow: 3,
		ConfirmDelivery: func(_ context.Context, record *kgo.Record) error {
			if record.Offset == 1 {
				return errors.New("Kafka did not confirm this offset")
			}
			return nil
		},
	}
	err := deliverFranzBatch(context.Background(), 0, records, nil,
		func(string, []byte, time.Time, []byte) bool { return true },
		func(records ...*kgo.Record) { marked = append(marked, records...) }, settings)
	if err == nil || len(marked) != 1 || marked[0].Offset != 0 {
		t.Fatalf("unconfirmed offset was crossed: error=%v marked=%v", err, marked)
	}
}

func TestFranzBatchPipelinesBeforeWaitingForACKs(t *testing.T) {
	records := []*kgo.Record{
		{Topic: "export", Offset: 0}, {Topic: "export", Offset: 1}, {Topic: "export", Offset: 2},
	}
	sent := 0
	settings := ConsumerSettings{
		DeliveryWindow: 3,
		ConfirmDelivery: func(context.Context, *kgo.Record) error {
			if sent != 3 {
				return errors.New("partition was serialized while waiting for a partial ACK batch")
			}
			return nil
		},
	}
	var marked int64 = -1
	err := deliverFranzBatch(context.Background(), 0, records, nil,
		func(string, []byte, time.Time, []byte) bool { sent++; return true },
		func(records ...*kgo.Record) { marked = records[0].Offset }, settings)
	if err != nil || marked != 2 {
		t.Fatalf("ACK pipeline error=%v marked=%d", err, marked)
	}
}

func TestFranzBatchCancelsBeforeDelayedDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := deliverFranzBatch(ctx, time.Hour, []*kgo.Record{{Timestamp: time.Now()}}, nil,
		func(string, []byte, time.Time, []byte) bool {
			t.Error("record delivered before its deadline")
			return true
		}, func(...*kgo.Record) { t.Error("undelivered record marked") })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want deadline exceeded", err)
	}
}

func TestFranzUpstreamWithKafka(t *testing.T) {
	broker := os.Getenv("AIRGAP_FRANZ_KAFKA_BROKER")
	if broker == "" {
		t.Skip("AIRGAP_FRANZ_KAFKA_BROKER is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	t.Cleanup(cancel)
	cl, err := kgo.NewClient(kgo.SeedBrokers(broker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	topic := fmt.Sprintf("airgap-franz-%d", time.Now().UnixNano())
	req := kmsg.NewPtrCreateTopicsRequest()
	req.Topics = []kmsg.CreateTopicsRequestTopic{{Topic: topic, NumPartitions: 1, ReplicationFactor: 1}}
	resp, err := req.RequestWith(ctx, cl)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Topics) != 1 || resp.Topics[0].ErrorCode != 0 {
		t.Fatalf("create test topic: %+v", resp.Topics)
	}
	const records = 100
	batch := make([]*kgo.Record, 0, records)
	for i := 0; i < records; i++ {
		batch = append(batch, &kgo.Record{Topic: topic, Value: []byte("payload")})
	}
	if err := cl.ProduceSync(ctx, batch...).FirstErr(); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		thread string
		delay  int
	}{{"sec0", 0}, {"sec-3", -3}} {
		t.Run(spec.thread, func(t *testing.T) {
			t.Parallel()
			runCtx, stop := context.WithCancel(ctx)
			defer stop()
			type delivery struct {
				id        string
				timestamp time.Time
				at        time.Time
			}
			got := make(chan delivery, records+1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				ReadUpstreamWithFranz(runCtx, spec.thread, spec.delay, broker, topic, topic+"-"+spec.thread, "",
					func(id string, _ []byte, timestamp time.Time, _ []byte) bool {
						got <- delivery{id, timestamp, time.Now()}
						return true
					}, ConsumerSettings{})
			}()
			defer func() {
				stop()
				select {
				case <-done:
				case <-time.After(8 * time.Second):
					t.Error("consumer did not shut down")
				}
			}()
			for i := 0; i < records; i++ {
				select {
				case record := <-got:
					if record.id != fmt.Sprintf("%s_0_%d", topic, i) ||
						record.at.Before(record.timestamp.Add(-time.Duration(spec.delay)*time.Second)) {
						t.Fatalf("unexpected delivery %d: %+v", i, record)
					}
				case <-runCtx.Done():
					t.Fatalf("received %d/%d records: %v", i, records, runCtx.Err())
				}
			}
		})
	}
}

func TestPartitionChangeLogRoundTrip(t *testing.T) {
	partitions := map[string][]int32{"logs": {2, 0}, "a.b-c": {5}}
	line := `{"msg":"Franz-go consumer (WithContext) upstream assigned partitions (count=3) [` + formatPartitions(partitions) + `]"}`
	change, got, ok := ParsePartitionChange(line)
	if !ok || change != "assigned" || len(got) != 2 || fmt.Sprint(got["logs"]) != "[0 2]" || fmt.Sprint(got["a.b-c"]) != "[5]" {
		t.Fatalf("ParsePartitionChange(%q) = %q %v %v", line, change, got, ok)
	}
	change, got, ok = ParsePartitionChange("Franz-go consumer (WithContext) x revoked partitions (count=0) []")
	if !ok || change != "revoked" || len(got) != 0 {
		t.Fatalf("empty change = %q %v %v", change, got, ok)
	}
	if _, _, ok := ParsePartitionChange("Franz-go consumer started"); ok {
		t.Fatal("unrelated line parsed")
	}
}
