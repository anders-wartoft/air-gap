package kafka

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/internal/productiontest"
	"sitia.nu/airgap/src/logging"
)

type saturatedTestProducer struct {
	blocking, nonblocking, unbounded atomic.Int64
}

type shutdownTestProducer struct {
	flushStarted chan struct{}
	release      chan struct{}
	failure      error
	promise      func()
	closed       bool
}

func (*shutdownTestProducer) Ping(context.Context) error { return nil }
func (p *shutdownTestProducer) Produce(_ context.Context, record *kgo.Record, promise func(*kgo.Record, error)) {
	p.promise = func() { promise(record, p.failure) }
}
func (p *shutdownTestProducer) Flush(ctx context.Context) error {
	close(p.flushStarted)
	select {
	case <-p.release:
		if p.promise != nil {
			p.promise()
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (p *shutdownTestProducer) Close() { p.closed = true }

func TestProducerShutdownWaitsForResultsAndReportsFailures(t *testing.T) {
	for _, failure := range []error{nil, errors.New("broker failed during shutdown")} {
		p := &shutdownTestProducer{
			flushStarted: make(chan struct{}), release: make(chan struct{}), failure: failure,
		}
		SetProducer(p, 1)
		if err := WriteToKafka("event", "topic", 0, []byte("payload")); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		done := make(chan error, 1)
		go func() { done <- CloseProducerContext(ctx) }()
		<-p.flushStarted
		select {
		case <-done:
			t.Fatal("shutdown returned before a Kafka delivery result")
		default:
		}
		close(p.release)
		err := <-done
		cancel()
		if (failure == nil) != (err == nil) {
			t.Fatalf("shutdown error = %v for delivery failure %v", err, failure)
		}
		if !p.closed {
			t.Fatal("producer was not closed")
		}
	}
}

func TestProducerShutdownUsesRemainingBudget(t *testing.T) {
	p := &shutdownTestProducer{flushStarted: make(chan struct{}), release: make(chan struct{})}
	SetProducer(p, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := CloseProducerContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("flush error = %v, want deadline exceeded", err)
	}
	if time.Since(start) > time.Second || !p.closed {
		t.Fatal("producer shutdown exceeded its budget or left producer open")
	}
}

type blockedShutdownProducer struct {
	started chan struct{}
	once    sync.Once
}

func (*blockedShutdownProducer) Ping(context.Context) error { return nil }
func (p *blockedShutdownProducer) Produce(ctx context.Context, record *kgo.Record, promise func(*kgo.Record, error)) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	promise(record, ctx.Err())
}
func (*blockedShutdownProducer) Flush(ctx context.Context) error { return ctx.Err() }
func (*blockedShutdownProducer) Close()                          {}

func TestProducerShutdownCancelsBlockedAdmission(t *testing.T) {
	p := &blockedShutdownProducer{started: make(chan struct{})}
	SetProducer(p, 1)
	t.Cleanup(CloseProducer)
	if err := WriteToKafka("first", "topic", 0, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	<-p.started
	if err := WriteToKafka("queued", "topic", 0, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	writer := make(chan error, 1)
	go func() { writer <- WriteToKafka("waiting", "topic", 0, []byte("payload")) }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := CloseProducerContext(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked shutdown error = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("shutdown waited for the normal five-second produce deadline")
	}
	select {
	case err := <-writer:
		if !errors.Is(err, ErrDispatcherUnavailable) {
			t.Fatalf("waiting receiver admission error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown left a receiver blocked in Kafka admission")
	}
}

func (*saturatedTestProducer) Ping(context.Context) error { return nil }
func (p *saturatedTestProducer) Produce(ctx context.Context, record *kgo.Record, promise func(*kgo.Record, error)) {
	p.blocking.Add(1)
	if _, bounded := ctx.Deadline(); !bounded {
		p.unbounded.Add(1)
	}
	promise(record, kgo.ErrMaxBuffered)
}
func (p *saturatedTestProducer) TryProduce(_ context.Context, record *kgo.Record, promise func(*kgo.Record, error)) {
	p.nonblocking.Add(1)
	promise(record, kgo.ErrMaxBuffered)
}
func (*saturatedTestProducer) Flush(context.Context) error { return nil }
func (*saturatedTestProducer) Close()                      {}

func TestKafkaDispatcherBoundsProducerCapacityWait(t *testing.T) {
	p := &saturatedTestProducer{}
	SetProducer(p, 32)
	t.Cleanup(CloseProducer)
	done := make(chan struct{})
	go func() {
		for i := range 10000 {
			WriteToKafka(fmt.Sprint(i), "topic", 0, []byte("payload"))
		}
		FlushCache()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("saturated Kafka blocked the dispatcher")
	}
	if p.blocking.Load() == 0 || p.nonblocking.Load() != 0 || p.unbounded.Load() != 0 {
		t.Fatalf("producer calls: blocking=%d nonblocking=%d unbounded=%d",
			p.blocking.Load(), p.nonblocking.Load(), p.unbounded.Load())
	}
}

func TestKafkaDeliveryFailureDropsQueueAndGroupsHighCardinalityErrors(t *testing.T) {
	CloseProducer()
	droppedBefore := deliveryDrops.Load()
	cache.mu.Lock()
	cache.entries = []MessageCacheEntry{{key: "queued-1"}, {key: "queued-2"}, {key: "queued-3"}}
	cache.mu.Unlock()
	t.Cleanup(func() {
		cache.mu.Lock()
		cache.entries = nil
		cache.mu.Unlock()
	})
	output := productiontest.Capture(t, "ERROR", func() {
		for i := range 10000 {
			reportKafkaDelivery(&kgo.Record{
				Topic: fmt.Sprint("topic-", i), Key: []byte(fmt.Sprint(i)),
				Partition: int32(i), Value: []byte(strings.Repeat("x", i%100)),
			}, errors.New(fmt.Sprint("Kafka unavailable at broker ", i)))
		}
		logging.Logger.FlushRepeated()
	})
	cache.mu.RLock()
	pending := len(cache.entries)
	cache.mu.RUnlock()
	if pending != 0 {
		t.Fatalf("Kafka failure retained %d queued events", pending)
	}
	if dropped := deliveryDrops.Load() - droppedBefore; dropped != 10003 {
		t.Fatalf("counted %d dropped events, want 10000 failures and 3 queued events", dropped)
	}
	if lines := strings.Count(strings.TrimSpace(output), "\n") + 1; lines != 2 {
		t.Fatalf("10000 delivery failures produced %d log lines, want original and summary", lines)
	}
	if !strings.Contains(output, "[ERROR]") || !strings.Contains(output, "Message repeated 9999 times") {
		t.Fatalf("missing ERROR summary: %s", output)
	}
}

func TestKafkaMissingTopicDoesNotDiscardQueuedTraffic(t *testing.T) {
	CloseProducer()
	droppedBefore, failuresBefore := deliveryDrops.Load(), deliveryFailures.Load()
	cache.mu.Lock()
	cache.entries = []MessageCacheEntry{
		{key: "transfer_0_1", topic: "transfer"},
		{key: "transfer_0_2", topic: "transfer"},
	}
	cache.mu.Unlock()
	t.Cleanup(func() {
		cache.mu.Lock()
		cache.entries = nil
		cache.mu.Unlock()
	})
	output := productiontest.Capture(t, "ERROR", func() {
		reportKafkaDelivery(&kgo.Record{Topic: "airgap-internal", Key: []byte("startup")},
			fmt.Errorf("no partitions available after attempting to refresh metadata 4 times, last err: %w",
				kerr.UnknownTopicOrPartition))
		logging.Logger.FlushRepeated()
	})
	cache.mu.RLock()
	pending := len(cache.entries)
	cache.mu.RUnlock()
	if pending != 2 || deliveryFailures.Load() != failuresBefore {
		t.Fatalf("topic-local failure discarded queued traffic: pending=%d failure generation=%d, want %d",
			pending, deliveryFailures.Load(), failuresBefore)
	}
	if dropped := deliveryDrops.Load() - droppedBefore; dropped != 1 {
		t.Fatalf("missing topic counted %d dropped events, want only the failed event", dropped)
	}
	if !strings.Contains(output, "[ERROR]") || !strings.Contains(output, "airgap-internal") {
		t.Fatalf("missing explicit topic failure diagnostic: %s", output)
	}
}

type dispatchTestProducer struct {
	records chan *kgo.Record
}

func (*dispatchTestProducer) Ping(context.Context) error { return nil }
func (p *dispatchTestProducer) Produce(_ context.Context, record *kgo.Record, promise func(*kgo.Record, error)) {
	p.records <- record
	if promise != nil {
		promise(record, nil)
	}
}
func (*dispatchTestProducer) Flush(context.Context) error { return nil }
func (*dispatchTestProducer) Close()                      {}

func testDispatcher(t *testing.T, size int) *dispatchTestProducer {
	t.Helper()
	p := &dispatchTestProducer{records: make(chan *kgo.Record)}
	SetProducer(p, size)
	t.Cleanup(func() {
		StopBackgroundThread()
		CloseProducer()
	})
	return p
}

func TestFullKafkaBatchesDrainWithoutTickerPacing(t *testing.T) {
	p := testDispatcher(t, 4)
	done := make(chan struct{})
	go func() {
		for range 1024 {
			WriteToKafka("key", "topic", 0, []byte("payload"))
		}
		FlushCache()
		close(done)
	}()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for range 1024 {
		select {
		case <-p.records:
		case <-timer.C:
			t.Fatal("full batches remained limited to one batch per 10 ms")
		}
	}
	select {
	case <-done:
	case <-timer.C:
		t.Fatal("flush did not wait for dispatch completion")
	}
}

func TestKafkaDispatcherBackpressureAndPayloadOwnership(t *testing.T) {
	p := testDispatcher(t, 2)
	payload := []byte("original")
	WriteToKafka("0", "topic", 3, payload)
	copy(payload, "modified")
	WriteToKafka("1", "topic", 3, []byte("second"))
	WriteToKafka("2", "topic", 3, []byte("third"))
	WriteToKafka("3", "topic", 3, []byte("fourth"))
	written := make(chan struct{})
	go func() {
		WriteToKafka("4", "topic", 3, []byte("fifth"))
		close(written)
	}()
	select {
	case <-written:
		t.Fatal("full pending cache did not backpressure its writer")
	case <-time.After(20 * time.Millisecond):
	}

	cache.mu.Lock()
	pending, sending := len(cache.entries), cache.sending
	cache.mu.Unlock()
	if pending != 2 || sending != 2 {
		t.Fatalf("unbounded cache: pending=%d sending=%d", pending, sending)
	}
	flushed := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-written
		FlushCache()
		close(flushed)
	}()
	for index := range 5 {
		select {
		case record := <-p.records:
			if string(record.Key) != string(rune('0'+index)) || record.Partition != 3 {
				t.Fatalf("changed order or routing: key=%s partition=%d", record.Key, record.Partition)
			}
			if index == 0 && !bytes.Equal(record.Value, []byte("original")) {
				t.Fatalf("queued payload aliased caller memory: %s", record.Value)
			}
		case <-time.After(time.Second):
			t.Fatal("producer recovery did not release backpressured writers")
		}
	}
	select {
	case <-flushed:
	case <-time.After(time.Second):
		t.Fatal("final partial batch did not flush")
	}
	wg.Wait()
}

func TestTryWriteToKafkaDoesNotWaitForFullDispatcher(t *testing.T) {
	p := testDispatcher(t, 1)
	WriteToKafka("first", "topic", 0, nil)
	WriteToKafka("pending", "topic", 0, nil)
	if err := TryWriteToKafka("status", "topic", 0, nil); err != ErrDispatcherUnavailable {
		t.Fatalf("full dispatcher: got %v", err)
	}

	for range 2 {
		select {
		case <-p.records:
		case <-time.After(time.Second):
			t.Fatal("dispatcher did not drain")
		}
	}

}

func TestMemoryPressureUnblocksKafkaAdmission(t *testing.T) {
	p := testDispatcher(t, 1)
	t.Cleanup(func() { SetMemoryPressure(false) })
	WriteToKafka("first", "topic", 0, nil)
	WriteToKafka("pending", "topic", 0, nil)
	result := make(chan error, 1)
	go func() { result <- WriteToKafka("blocked", "topic", 0, nil) }()
	SetMemoryPressure(true)
	select {
	case err := <-result:
		if err != ErrMemoryPressure {
			t.Fatalf("admission returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("memory pressure did not unblock Kafka admission")
	}
	SetMemoryPressure(false)
	for range 2 {
		select {
		case <-p.records:
		case <-time.After(time.Second):
			t.Fatal("Kafka dispatcher did not recover")
		}
	}
}
