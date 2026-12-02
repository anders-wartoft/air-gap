package downstream

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
	"sitia.nu/airgap/src/logging"
)

var errSourceTopicUnavailable = errors.New("source raw topic unavailable")

func parseRawDefaultPartitions(value string) (int32, error) {
	n, err := strconv.ParseInt(value, 10, 32)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("rawDefaultPartitions must be a positive int32, got %q", value)
	}
	return int32(n), nil
}

type sourceTopicState struct {
	partitions int32
	checked    time.Time
	retryAfter time.Time
	err        error
}

type sourceTopicClient interface {
	kmsg.Requestor
	ForceMetadataRefresh()
	PartitionLeader(string, int32) (int32, int32, error)
}

type sourceTopicProvisioner struct {
	client            sourceTopicClient
	defaultPartitions int32
	mu                sync.Mutex
	topics            map[string]sourceTopicState
	lastWarning       time.Time
	dropped           uint64
}

func newSourceTopicProvisioner(client sourceTopicClient, defaultPartitions int32) *sourceTopicProvisioner {
	return &sourceTopicProvisioner{
		client: client, defaultPartitions: defaultPartitions,
		topics: make(map[string]sourceTopicState),
	}
}

func (p *sourceTopicProvisioner) ensure(topic string, partition int32) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	state := p.topics[topic]
	if partition >= 0 && partition < state.partitions && now.Sub(state.checked) < time.Minute {
		return nil
	}
	if now.Before(state.retryAfter) {
		p.warnDrop(topic, state.err, now)
		return errSourceTopicUnavailable
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	count, err := p.provision(ctx, topic, partition)
	if err == nil {
		err = p.refreshProducer(ctx, topic, partition)
	}
	if err != nil {
		state = sourceTopicState{err: err, retryAfter: time.Now().Add(5 * time.Second), checked: time.Now()}
		p.remember(topic, state)
		p.warnDrop(topic, err, now)
		return errSourceTopicUnavailable
	}
	p.remember(topic, sourceTopicState{partitions: count, checked: time.Now()})
	return nil
}

func (p *sourceTopicProvisioner) refreshProducer(ctx context.Context, topic string, partition int32) error {
	leader, _, err := p.client.PartitionLeader(topic, 0)
	if leader == -1 && err == nil {
		// A new producer topic loads metadata on its first produce.
		return nil
	}
	p.client.ForceMetadataRefresh()
	for {
		leader, _, err = p.client.PartitionLeader(topic, partition)
		if err == nil && leader >= 0 {
			return nil
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("refreshing producer metadata for %s partition %d: %w", topic, partition, ctx.Err())
		case <-timer.C:
		}
	}
}

func (p *sourceTopicProvisioner) remember(topic string, state sourceTopicState) {
	if _, exists := p.topics[topic]; !exists && len(p.topics) >= 4096 {
		oldest := time.Now()
		var victim string
		for name, current := range p.topics {
			if current.checked.Before(oldest) {
				oldest, victim = current.checked, name
			}
		}
		if victim != "" {
			delete(p.topics, victim)
		}
	}
	p.topics[topic] = state
}

func (p *sourceTopicProvisioner) warnDrop(topic string, err error, now time.Time) {
	p.dropped++
	if p.lastWarning.IsZero() || now.Sub(p.lastWarning) >= time.Minute {
		Logger.Errorf(logging.Event(logging.EventKafkaProduce, logging.Failure(),
			logging.Str("messaging.destination.name", topic),
			logging.Int("airgap.dropped.events", int64(p.dropped))).Merge(logging.Err(err)),
			"Cannot provision source raw topic %s: %v; dropped %d events since last warning", topic, err, p.dropped)
		p.lastWarning, p.dropped = now, 0
	}
}

func (p *sourceTopicProvisioner) metadata(ctx context.Context, topic string) (int32, error) {
	req := kmsg.NewPtrMetadataRequest()
	req.Topics = []kmsg.MetadataRequestTopic{{Topic: &topic}}
	resp, err := req.RequestWith(ctx, p.client)
	if err != nil {
		return 0, err
	}
	if len(resp.Topics) != 1 {
		return 0, fmt.Errorf("unexpected metadata response for %s", topic)
	}
	if err := kerr.ErrorForCode(resp.Topics[0].ErrorCode); err != nil {
		return 0, err
	}
	return int32(len(resp.Topics[0].Partitions)), nil
}

func (p *sourceTopicProvisioner) waitForPartitions(ctx context.Context, topic string, count int32) (int32, error) {
	for {
		actual, err := p.metadata(ctx, topic)
		if err == nil && actual >= count {
			return actual, nil
		}
		if err != nil && !errors.Is(err, kerr.UnknownTopicOrPartition) && !errors.Is(err, kerr.LeaderNotAvailable) {
			return 0, err
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, fmt.Errorf("waiting for %s to have %d partitions: %w", topic, count, ctx.Err())
		case <-timer.C:
		}
	}
}

func (p *sourceTopicProvisioner) provision(ctx context.Context, topic string, partition int32) (int32, error) {
	if partition < 0 || partition == math.MaxInt32 {
		return 0, fmt.Errorf("invalid source partition %d", partition)
	}
	count, err := p.metadata(ctx, topic)
	if errors.Is(err, kerr.UnknownTopicOrPartition) {
		req := kmsg.NewPtrCreateTopicsRequest()
		req.Topics = []kmsg.CreateTopicsRequestTopic{{
			Topic: topic, NumPartitions: p.defaultPartitions, ReplicationFactor: -1,
		}}
		resp, createErr := req.RequestWith(ctx, p.client)
		if createErr != nil {
			return 0, createErr
		}
		if len(resp.Topics) != 1 {
			return 0, fmt.Errorf("unexpected create response for %s", topic)
		}
		if createErr = kerr.ErrorForCode(resp.Topics[0].ErrorCode); createErr != nil && !errors.Is(createErr, kerr.TopicAlreadyExists) {
			return 0, createErr
		}
		count, err = p.waitForPartitions(ctx, topic, 1)
	}
	if err != nil {
		return 0, err
	}
	if partition < count {
		return count, nil
	}
	req := kmsg.NewPtrCreatePartitionsRequest()
	req.Topics = []kmsg.CreatePartitionsRequestTopic{{Topic: topic, Count: partition + 1}}
	resp, err := req.RequestWith(ctx, p.client)
	if err != nil {
		return 0, err
	}
	if len(resp.Topics) != 1 {
		return 0, fmt.Errorf("unexpected partition expansion response for %s", topic)
	}
	if err := kerr.ErrorForCode(resp.Topics[0].ErrorCode); err != nil && !errors.Is(err, kerr.InvalidPartitions) {
		return 0, err
	}
	return p.waitForPartitions(ctx, topic, partition+1)
}
