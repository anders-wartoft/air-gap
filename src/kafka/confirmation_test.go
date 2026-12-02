package kafka

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

type confirmationProducer struct {
	results chan func(error)
}

func (*confirmationProducer) Ping(context.Context) error { return nil }
func (p *confirmationProducer) Produce(_ context.Context, record *kgo.Record, promise func(*kgo.Record, error)) {
	p.results <- func(err error) { promise(record, err) }
}
func (*confirmationProducer) Flush(context.Context) error { return nil }
func (*confirmationProducer) Close()                      {}

func TestKafkaConfirmationWaitsForTheProducerPromise(t *testing.T) {
	p := &confirmationProducer{results: make(chan func(error), 1)}
	SetProducer(p, 1)
	t.Cleanup(CloseProducer)
	results := make(chan error, 1)
	if err := WriteToKafkaConfirmed("topic_0_0", "topic", 0, []byte("payload"), func(err error) { results <- err }); err != nil {
		t.Fatal(err)
	}
	var promise func(error)
	select {
	case promise = <-p.results:
	case <-time.After(time.Second):
		t.Fatal("record was not offered to Kafka")
	}
	select {
	case <-results:
		t.Fatal("admission was reported as Kafka confirmation")
	default:
	}
	promise(nil)
	if err := <-results; err != nil {
		t.Fatal(err)
	}
}

func TestKafkaQueuePurgeRejectsEveryPendingConfirmation(t *testing.T) {
	CloseProducer()
	results := make(chan error, 3)
	cache.mu.Lock()
	cache.entries = []MessageCacheEntry{
		{key: "a", complete: func(err error) { results <- err }},
		{key: "b", complete: func(err error) { results <- err }},
		{key: "c", complete: func(err error) { results <- err }},
	}
	cache.mu.Unlock()
	failure := errors.New("broker failed")
	reportKafkaDelivery(&kgo.Record{Topic: "topic"}, failure)
	for range 3 {
		select {
		case err := <-results:
			if !errors.Is(err, failure) {
				t.Fatalf("queue purge confirmation = %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("queue purge stranded a TCP ACK waiter")
		}
	}
}
