package kafka

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/logging"
)

var ErrDispatcherUnavailable = errors.New("Kafka dispatcher unavailable or full")
var ErrMemoryPressure = errors.New("Kafka admission disabled during memory pressure")

type Producer interface {
	Ping(context.Context) error
	Produce(context.Context, *kgo.Record, func(*kgo.Record, error))
	Flush(context.Context) error
	Close()
}

type MessageCacheEntry struct {
	key       string
	val       []byte
	topic     string
	partition int32
	complete  func(error)
}

type MessageCache struct {
	mu      sync.RWMutex
	entries []MessageCacheEntry
	sending int
	running bool
}

var (
	cache               = MessageCache{entries: make([]MessageCacheEntry, 0)}
	producer            Producer
	producerContext     context.Context
	cancelProducer      context.CancelFunc
	status              func(string)
	doneChan            chan struct{}
	wg                  sync.WaitGroup
	batchSize           int
	lifecycleMu         sync.Mutex
	batchReady          chan struct{}
	cacheSpace          = sync.NewCond(&cache.mu)
	memoryPressure      atomic.Bool
	memoryPressureDrops atomic.Uint64
	deliveryFailures    atomic.Uint64
	deliveryDrops       atomic.Uint64
)

func SetProducer(p Producer, cfgBatchSize int, updateStatus ...func(string)) {
	if cfgBatchSize <= 0 {
		Logger.Panicf(logging.Event(logging.EventConfigInvalid), "Kafka batch size must be positive: %d", cfgBatchSize)
	}
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	stopBackgroundThread()
	cache.mu.Lock()
	producer = p
	if cancelProducer != nil {
		cancelProducer()
	}
	producerContext, cancelProducer = context.WithCancel(context.Background())
	status = nil
	if len(updateStatus) > 0 {
		status = updateStatus[0]
	}
	batchSize = cfgBatchSize
	cache.entries = nil
	deliveryFailures.Store(0)
	deliveryDrops.Store(0)
	cache.mu.Unlock()
	startBackgroundThread()
}

func StartBackgroundThread() {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	startBackgroundThread()
}

func startBackgroundThread() {
	cache.mu.Lock()
	if producer == nil || doneChan != nil {
		cache.mu.Unlock()
		return
	}

	ticker := time.NewTicker(10 * time.Millisecond)
	doneChan = make(chan struct{})
	batchReady = make(chan struct{}, 1)
	done, ready := doneChan, batchReady
	cache.running = true
	cache.mu.Unlock()
	wg.Add(1)

	go func() {
		defer wg.Done()
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				sendBatch()
			case <-ready:
				sendBatch()
			case <-done:
				sendBatch()
				return
			}
		}
	}()
}

func StopBackgroundThread() {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	stopBackgroundThread()
}

func stopBackgroundThread() {
	cache.mu.Lock()
	if doneChan != nil {
		cache.running = false
		close(doneChan)
		cacheSpace.Broadcast()
		cache.mu.Unlock()
		wg.Wait()
		cache.mu.Lock()
		doneChan = nil
		batchReady = nil
		cache.entries = nil
	}
	cache.mu.Unlock()
}

func SetMemoryPressure(active bool) {
	cache.mu.Lock()
	memoryPressure.Store(active)
	cacheSpace.Broadcast()
	cache.mu.Unlock()
}

func MemoryPressureActive() bool  { return memoryPressure.Load() }
func MemoryPressureDrops() uint64 { return memoryPressureDrops.Load() }

func WriteToKafka(key, topic string, partition int32, val []byte) error {
	return WriteToKafkaConfirmed(key, topic, partition, val, nil)
}

func WriteToKafkaConfirmed(key, topic string, partition int32, val []byte, complete func(error)) error {
	cache.mu.Lock()
	for cache.running && !memoryPressure.Load() && len(cache.entries) >= batchSize {
		cacheSpace.Wait()
	}
	if memoryPressure.Load() {
		memoryPressureDrops.Add(1)
		cache.mu.Unlock()
		return ErrMemoryPressure
	}
	if !cache.running {
		cache.mu.Unlock()
		dropKafkaMessages(&kgo.Record{Topic: topic, Key: []byte(key), Partition: partition}, ErrDispatcherUnavailable, 1)
		return ErrDispatcherUnavailable
	}
	enqueueLocked(key, topic, partition, val, complete)
	cache.mu.Unlock()
	return nil
}

// TryWriteToKafka never waits for Kafka or for dispatcher capacity.
func TryWriteToKafka(key, topic string, partition int32, val []byte) error {
	if !cache.mu.TryLock() {
		return ErrDispatcherUnavailable
	}
	defer cache.mu.Unlock()
	if !cache.running || len(cache.entries) >= batchSize {
		return ErrDispatcherUnavailable
	}
	enqueueLocked(key, topic, partition, val)
	return nil
}

func enqueueLocked(key, topic string, partition int32, val []byte, completion ...func(error)) {
	copyVal := make([]byte, len(val))
	copy(copyVal, val)
	entry := MessageCacheEntry{
		key:       key,
		val:       copyVal,
		topic:     topic,
		partition: partition,
	}
	if len(completion) > 0 {
		entry.complete = completion[0]
	}
	cache.entries = append(cache.entries, entry)
	if len(cache.entries) == batchSize {
		signalBatch()
	}
}

func signalBatch() {
	select {
	case batchReady <- struct{}{}:
	default:
	}
}

func sendBatch() {
	cache.mu.Lock()
	n := len(cache.entries)
	if n == 0 {
		cache.mu.Unlock()
		return
	}
	toSend := cache.entries
	cache.entries = nil
	cache.sending += n
	p := producer
	produceCtx := producerContext
	if produceCtx == nil {
		produceCtx = context.Background()
	}
	cacheSpace.Broadcast()
	cache.mu.Unlock()

	failures := deliveryFailures.Load()
	for i, message := range toSend {
		if deliveryFailures.Load() != failures {
			dropKafkaMessages(nil, ErrDispatcherUnavailable, len(toSend)-i)
			notifyDropped(toSend[i:], ErrDispatcherUnavailable)
			break
		}
		if p != nil {
			record := &kgo.Record{
				Topic:     message.topic,
				Key:       []byte(message.key),
				Value:     message.val,
				Partition: message.partition,
			}
			ctx, cancel := context.WithTimeout(produceCtx, 5*time.Second)
			p.Produce(ctx, record, func(record *kgo.Record, err error) {
				cancel()
				if record == nil && err == nil {
					err = errors.New("Kafka delivery callback omitted the record")
				}
				reportKafkaDelivery(record, err)
				if message.complete != nil {
					message.complete(err)
				}
			})
		} else {
			dropKafkaMessages(nil, ErrDispatcherUnavailable, len(toSend)-i)
			notifyDropped(toSend[i:], ErrDispatcherUnavailable)
			break
		}
	}
	cache.mu.Lock()
	cache.sending -= n
	cacheSpace.Broadcast()
	cache.mu.Unlock()
}

func reportKafkaDelivery(record *kgo.Record, err error) {
	if err != nil || record == nil {
		if err == nil {
			err = errors.New("unknown producer error")
		}
		dropKafkaMessages(record, err, 1)
		return
	}
	updateKafkaStatus("running")
	if Logger.CanLog(logging.DEBUG) {
		attrs := logging.Event(logging.EventKafkaProduce,
			logging.Str("messaging.destination.name", record.Topic),
			logging.Decimal("messaging.destination.partition.id", int64(record.Partition)),
			logging.Str("airgap.message.id", string(record.Key)),
			logging.Int("airgap.message.size", int64(len(record.Value))),
		)
		preview := string(record.Value)
		if len(preview) > 120 {
			preview = preview[:120] + "..."
		}
		Logger.Debugf(attrs, "Message sent: key=%s partition=%d %s", string(record.Key), record.Partition, preview)
	}
}

func dropKafkaMessages(record *kgo.Record, err error, count int) {
	missingTopic := record != nil && errors.Is(err, kerr.UnknownTopicOrPartition)
	var dropped []MessageCacheEntry
	if !missingTopic {
		deliveryFailures.Add(1)
		cache.mu.Lock()
		count += len(cache.entries)
		dropped = cache.entries
		cache.entries = nil
		cacheSpace.Broadcast()
		cache.mu.Unlock()
	}
	notifyDropped(dropped, err)
	total := deliveryDrops.Add(uint64(count))
	updateKafkaStatus("Kafka producer error: " + err.Error())
	params := []logging.Attr{
		logging.ErrMessage(err), logging.ErrorType(err),
		logging.Int("airgap.dropped.events", int64(total)),
	}
	if record != nil {
		params = append(params, logging.Str("messaging.destination.name", record.Topic),
			logging.Decimal("messaging.destination.partition.id", int64(record.Partition)),
			logging.Str("airgap.message.id", string(record.Key)))
	}
	template := "Kafka unavailable; dropped events={airgap.dropped.events}; latest error={error.message}"
	if missingTopic {
		template = "Kafka topic unavailable: topic={messaging.destination.name}; dropped events={airgap.dropped.events}; latest error={error.message}"
	}
	Logger.ErrorT(logging.Event(logging.EventKafkaProduce, logging.Failure()), template, params...)
}

func notifyDropped(entries []MessageCacheEntry, err error) {
	for _, entry := range entries {
		if entry.complete != nil {
			entry.complete(err)
		}
	}
}

func updateKafkaStatus(message string) {
	cache.mu.RLock()
	update := status
	cache.mu.RUnlock()
	if update != nil {
		update(message)
	}
}

func FlushCache() {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for cache.running && (len(cache.entries) > 0 || cache.sending > 0) {
		signalBatch()
		cacheSpace.Wait()
	}
}

func CloseProducer() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := CloseProducerContext(ctx); err != nil {
		Logger.Errorf(logging.Event(logging.EventKafkaProduce).Merge(logging.Err(err)), "Failed to flush Kafka producer: %v", err)
	}
}

// AbortProducer also releases receiver callbacks waiting for dispatcher space.
// It does not join the dispatcher, so it is safe in a deadline callback.
func AbortProducer() {
	cache.mu.Lock()
	if !cache.running {
		if cancelProducer != nil {
			cancelProducer()
		}
		cache.mu.Unlock()
		return
	}
	cache.running = false
	if cancelProducer != nil {
		cancelProducer()
	}
	count := len(cache.entries)
	cache.entries = nil
	cacheSpace.Broadcast()
	cache.mu.Unlock()
	dropKafkaMessages(nil, context.DeadlineExceeded, count)
}

func CloseProducerContext(ctx context.Context) error {
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	before := deliveryDrops.Load()
	stopAbort := context.AfterFunc(ctx, AbortProducer)
	defer stopAbort()
	stopBackgroundThread()
	cache.mu.Lock()
	p := producer
	producer = nil
	status = nil
	cache.mu.Unlock()
	var err error
	if p != nil {
		err = p.Flush(ctx)
		p.Close()
	}
	cache.mu.Lock()
	if cancelProducer != nil {
		cancelProducer()
	}
	cache.mu.Unlock()
	if dropped := deliveryDrops.Load() - before; dropped > 0 {
		err = errors.Join(err, fmt.Errorf("%d Kafka records failed or were dropped during shutdown", dropped))
	}
	return errors.Join(err, ctx.Err())
}
