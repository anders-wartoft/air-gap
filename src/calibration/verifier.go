package calibration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

// maxVerifiedSeq bounds the verifier's record bitset (128 MiB).
const maxVerifiedSeq = 1 << 30

// ErrUnknownTopic reports a missing Kafka topic.
var ErrUnknownTopic = errors.New("topic does not exist")

// TopicPartitions returns the partitions of topic.
func TopicPartitions(ctx context.Context, client *kgo.Client, topic string) ([]int32, error) {
	req := kmsg.NewPtrMetadataRequest()
	req.Topics = []kmsg.MetadataRequestTopic{{Topic: &topic}}
	resp, err := req.RequestWith(ctx, client)
	if err != nil {
		return nil, err
	}
	for _, item := range resp.Topics {
		if item.Topic == nil || *item.Topic != topic {
			continue
		}
		if item.ErrorCode == kerr.UnknownTopicOrPartition.Code {
			return nil, fmt.Errorf("%w: %s", ErrUnknownTopic, topic)
		}
		if item.ErrorCode != 0 {
			return nil, kerr.TypedErrorForCode(item.ErrorCode)
		}
		partitions := make([]int32, 0, len(item.Partitions))
		for _, p := range item.Partitions {
			partitions = append(partitions, p.Partition)
		}
		if len(partitions) == 0 {
			return nil, fmt.Errorf("%w: %s", ErrUnknownTopic, topic)
		}
		return partitions, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrUnknownTopic, topic)
}

// endOffsets returns the next offset of each partition.
func endOffsets(ctx context.Context, client *kgo.Client, topic string, partitions []int32) (map[int32]int64, error) {
	req := kmsg.NewPtrListOffsetsRequest()
	req.ReplicaID = -1
	t := kmsg.NewListOffsetsRequestTopic()
	t.Topic = topic
	for _, p := range partitions {
		rp := kmsg.NewListOffsetsRequestTopicPartition()
		rp.Partition = p
		rp.Timestamp = -1
		t.Partitions = append(t.Partitions, rp)
	}
	req.Topics = []kmsg.ListOffsetsRequestTopic{t}
	resp, err := req.RequestWith(ctx, client)
	if err != nil {
		return nil, err
	}
	offsets := make(map[int32]int64, len(partitions))
	for _, item := range resp.Topics {
		if item.Topic != topic {
			continue
		}
		for _, p := range item.Partitions {
			if p.ErrorCode != 0 {
				return nil, kerr.TypedErrorForCode(p.ErrorCode)
			}
			offsets[p.Partition] = p.Offset
		}
	}
	if len(offsets) != len(partitions) {
		return nil, fmt.Errorf("Kafka returned offsets for %d of %d partitions of %s", len(offsets), len(partitions), topic)
	}
	return offsets, nil
}

// VerifierConfig configures a Verifier.
type VerifierConfig struct {
	// Options connect to the destination Kafka cluster.
	Options    []kgo.Opt
	Topic      string
	Run, Trial string
	PayloadMin int
	PayloadMax int
	// AllowMissing waits for a topic that does not exist yet, such as a raw
	// source topic that downstream creates on first delivery, and reads it
	// from the beginning. Partitions is then its expected partition count.
	AllowMissing bool
	Partitions   int32
}

// Verifier counts a trial's unique synthetic records in the destination
// topic, from the topic's end at start. Unrelated records are ignored.
type Verifier struct {
	cfg        VerifierConfig
	admin      *kgo.Client
	partitions int32
	cancel     context.CancelFunc
	wg         sync.WaitGroup

	mu          sync.Mutex
	seen        []uint64
	count       int64
	first, last time.Time
	err         error
}

// StartVerifier positions a verifier at the destination topic's end.
func StartVerifier(ctx context.Context, cfg VerifierConfig) (*Verifier, error) {
	admin, err := kgo.NewClient(cfg.Options...)
	if err != nil {
		return nil, err
	}
	v := &Verifier{cfg: cfg, admin: admin}
	partitions, err := TopicPartitions(ctx, admin, cfg.Topic)
	var offsets map[int32]int64
	switch {
	case errors.Is(err, ErrUnknownTopic) && cfg.AllowMissing:
		v.partitions = cfg.Partitions
	case err != nil:
		admin.Close()
		return nil, fmt.Errorf("destination topic %s: %w", cfg.Topic, err)
	default:
		v.partitions = int32(len(partitions))
		if offsets, err = endOffsets(ctx, admin, cfg.Topic, partitions); err != nil {
			admin.Close()
			return nil, fmt.Errorf("destination topic %s: %w", cfg.Topic, err)
		}
	}
	runCtx, cancel := context.WithCancel(context.Background())
	v.cancel = cancel
	v.wg.Add(1)
	go v.run(runCtx, offsets)
	return v, nil
}

// Partitions is the destination topic's partition count.
func (v *Verifier) Partitions() int32 { return v.partitions }

func (v *Verifier) fail(err error) {
	v.mu.Lock()
	if v.err == nil {
		v.err = err
	}
	v.mu.Unlock()
}

func (v *Verifier) run(ctx context.Context, offsets map[int32]int64) {
	defer v.wg.Done()
	start := map[int32]kgo.Offset{}
	for p, o := range offsets {
		start[p] = kgo.NewOffset().At(o)
	}
	for offsets == nil {
		partitions, err := TopicPartitions(ctx, v.admin, v.cfg.Topic)
		if err == nil {
			for _, p := range partitions {
				start[p] = kgo.NewOffset().AtStart()
			}
			break
		}
		if ctx.Err() != nil {
			return
		}
		if !errors.Is(err, ErrUnknownTopic) {
			v.fail(fmt.Errorf("destination topic %s: %w", v.cfg.Topic, err))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	opts := append(append([]kgo.Opt(nil), v.cfg.Options...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{v.cfg.Topic: start}),
		kgo.FetchIsolationLevel(kgo.ReadCommitted()),
		kgo.FetchMaxWait(200*time.Millisecond))
	consumer, err := kgo.NewClient(opts...)
	if err != nil {
		v.fail(err)
		return
	}
	defer consumer.Close()
	for ctx.Err() == nil {
		fetches := consumer.PollRecords(ctx, 1024)
		for _, fe := range fetches.Errors() {
			if ctx.Err() == nil && !errors.Is(fe.Err, context.Canceled) {
				v.fail(fmt.Errorf("read destination topic %s: %w", v.cfg.Topic, fe.Err))
			}
		}
		fetches.EachRecord(func(r *kgo.Record) { v.record(r.Value) })
	}
}

func (v *Verifier) record(value []byte) {
	seq, mine, err := ParsePayload(value, v.cfg.Run, v.cfg.Trial, v.cfg.PayloadMin, v.cfg.PayloadMax)
	if !mine {
		return
	}
	if err == nil && seq >= maxVerifiedSeq {
		err = fmt.Errorf("calibration record sequence %d is out of range", seq)
	}
	if err != nil {
		v.fail(err)
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	word := int(seq / 64)
	if word >= len(v.seen) {
		v.seen = append(v.seen, make([]uint64, word+1-len(v.seen))...)
	}
	bit := uint64(1) << (seq % 64)
	if v.seen[word]&bit != 0 {
		return
	}
	v.seen[word] |= bit
	now := time.Now()
	if v.count == 0 {
		v.first = now
	}
	v.last = now
	v.count++
}

// Count returns the unique verified records and the time between the first
// and the last of them.
func (v *Verifier) Count() (Count, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return Count{Records: v.count, Elapsed: v.last.Sub(v.first)}, v.err
}

// Close stops reading.
func (v *Verifier) Close() {
	v.cancel()
	v.wg.Wait()
	v.admin.Close()
}
