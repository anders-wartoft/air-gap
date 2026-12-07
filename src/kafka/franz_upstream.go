package kafka

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/logging"
)

const version = "2.1.0"

var assignor = "roundrobin"

type franzPartition struct {
	topic string
	id    int32
}

type franzDelivery struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func ReadFromKafkaWithContext(ctx context.Context, name string, offsetSeconds int, brokers, topics, group, timestamp string,
	deliver func(string, []byte, time.Time, []byte) bool, errorCallback ...func(string),
) {
	ReadFromKafkaWithContextSettings(ctx, name, offsetSeconds, brokers, topics, group, timestamp, deliver, ConsumerSettings{}, errorCallback...)
}

func ReadFromKafkaWithContextSettings(ctx context.Context, name string, offsetSeconds int, brokers, topics, group, timestamp string,
	deliver func(string, []byte, time.Time, []byte) bool, settings ConsumerSettings, errorCallback ...func(string),
) {
	if timestamp != "" {
		if _, err := time.Parse("2006-01-02T15:04:05-07:00", timestamp); err != nil {
			Logger.Panicf(logging.Event(logging.EventConfigInvalid,
				logging.Failure(),
				logging.Str("airgap.config.setting", "timestamp"),
				logging.Str("airgap.config.value", timestamp),
				logging.ErrorType(err),
			), "Error parsing from time: %v", err)
		}
	}
	ReadUpstreamWithFranz(ctx, name, offsetSeconds, brokers, topics, group, timestamp, deliver, settings, errorCallback...)
}

func ReadUpstreamWithFranz(ctx context.Context, name string, offsetSeconds int, brokers, topics, group, _ string,
	deliver func(string, []byte, time.Time, []byte) bool, settings ConsumerSettings, status ...func(string),
) {
	event := logging.Event(logging.EventKafkaConsume, logging.Str("airgap.kafka.consumer.name", name),
		logging.Str("messaging.consumer.group.name", group))
	var ready sync.Once
	fail := func(err error, retryIn time.Duration) {
		errorAttrs := event.Merge(logging.Err(err)).With(logging.ErrMessage(err))
		switch {
		case errors.Is(err, errKafkaRecordDelivery):
			if retryIn > 0 {
				Logger.WarnT(errorAttrs, "Kafka record delivery failed: {error.message}. Retrying in {airgap.kafka.retry.interval}",
					logging.Str("airgap.kafka.retry.interval", retryIn.String()))
			} else {
				Logger.WarnT(errorAttrs, "Kafka record delivery failed: {error.message}")
			}
		case RetryableStartupError(err):
			if retryIn > 0 {
				Logger.WarnT(errorAttrs, "Kafka consumer group client unavailable: {error.message}. Retrying in {airgap.kafka.retry.interval}",
					logging.Str("airgap.kafka.retry.interval", retryIn.String()))
			} else {
				Logger.WarnT(errorAttrs, "Kafka consumer group client unavailable: {error.message}")
			}
		default:
			Logger.Errorf(event.Merge(logging.Err(err)), "franz-go consumer error: %v", err)
		}
		if len(status) > 0 && status[0] != nil {
			status[0](fmt.Sprintf("Kafka error: %v", err))
		}
	}
	healthy := func() {
		ready.Do(func() {
			Logger.Infof(event, "Franz-go consumer (WithContext) %s up and running", name)
		})
		if len(status) > 0 && status[0] != nil {
			status[0]("running")
		}
	}
	// Calibration parses these lines with ParsePartitionChange to find the
	// trial consumer's partitions and rebalances during a trial.
	partitionsChanged := func(change string, partitions map[string][]int32) {
		Logger.Infof(event, "Franz-go consumer (WithContext) %s %s partitions (count=%d) [%s]",
			name, change, partitionCount(partitions), formatPartitions(partitions))
		if change == "assigned" {
			healthy()
		}
	}
	balancers := map[string]kgo.GroupBalancer{
		"roundrobin": kgo.RoundRobinBalancer(), "range": kgo.RangeBalancer(), "sticky": kgo.StickyBalancer(),
	}
	balancer, ok := balancers[assignor]
	if !ok {
		fail(fmt.Errorf("unsupported Kafka group assignor %q", assignor), 0)
		return
	}
	opts, err := FranzClientOptions(brokers, name)
	if err != nil {
		fail(err, 0)
		return
	}
	opts = append(opts, []kgo.Opt{
		kgo.ConsumeTopics(strings.Split(topics, ",")...),
		kgo.ConsumerGroup(group), kgo.Balancers(balancer),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.AutoCommitMarks(), kgo.AutoCommitInterval(time.Second),
		kgo.BlockRebalanceOnPoll(),
	}...)
	if settings.TopicPattern {
		opts = append(opts, kgo.ConsumeRegex(), kgo.MetadataMaxAge(10*time.Second))
	}
	if settings.FetchDefaultBytes > 0 {
		opts = append(opts, kgo.FetchMaxBytes(settings.FetchDefaultBytes))
	}
	if settings.FetchMaxBytes > 0 {
		opts = append(opts,
			kgo.FetchMaxPartitionBytes(settings.FetchMaxBytes),
			kgo.BrokerMaxReadBytes(settings.FetchMaxBytes+int32(min(1<<20, (1<<31-1)-int(settings.FetchMaxBytes)))),
		)
	}
	Logger.Infof(event, "Starting upstream franz-go consumer: %s", name)
	delay := -time.Duration(offsetSeconds) * time.Second
	for ctx.Err() == nil {
		err := runFranzConsumer(ctx, opts, delay, settings.ChannelBufferSize, deliver, settings.BeforeMessage,
			func(err error) { fail(err, 0) }, healthy, partitionsChanged, settings)
		if ctx.Err() != nil {
			return
		}
		retry := settings.StartupRetryInterval
		if retry <= 0 {
			retry = DefaultStartupRetryInterval
		}
		retryable := RetryableStartupError(err) || errors.Is(err, errKafkaRecordDelivery)
		if retryable {
			fail(err, retry)
		} else {
			fail(err, 0)
		}
		if (!retryable) || errors.Is(err, kerr.TopicAuthorizationFailed) ||
			errors.Is(err, kerr.GroupAuthorizationFailed) || errors.Is(err, kerr.ClusterAuthorizationFailed) {
			return
		}
		if !waitForFranzDelivery(ctx, time.Now().Add(retry)) {
			return
		}
	}
}

func ReadFromKafka(name string, offsetSeconds int, brokers, topics, group, timestamp string,
	callbackFunction func(string, []byte, time.Time, []byte) bool,
) {
	ReadFromKafkaWithContext(context.Background(), name, offsetSeconds, brokers, topics, group, timestamp, callbackFunction)
}

func runFranzConsumer(ctx context.Context, opts []kgo.Opt, delay time.Duration, pollLimit int,
	deliver func(string, []byte, time.Time, []byte) bool, admit func(context.Context) error,
	reportError func(error), healthy func(), partitionsChanged func(string, map[string][]int32),
	confirmation ...ConsumerSettings,
) error {
	var settings ConsumerSettings
	if len(confirmation) > 0 {
		settings = confirmation[0]
	}
	pollContext := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobParent := ctx
	cancelDelivery := func() {}
	draining := settings.DeliveryContext != nil
	if draining {
		jobParent, cancelDelivery = context.WithCancel(settings.DeliveryContext)
	}
	defer cancelDelivery()
	fail := func(err error) {
		cancel(err)
		cancelDelivery()
	}
	jobs := make(map[franzPartition]franzDelivery)
	stop := func(partitions map[string][]int32) {
		for topic, ids := range partitions {
			for _, id := range ids {
				if job, ok := jobs[franzPartition{topic, id}]; ok {
					job.cancel()
				}
			}
		}
		for topic, ids := range partitions {
			for _, id := range ids {
				key := franzPartition{topic, id}
				if job, ok := jobs[key]; ok {
					<-job.done
					delete(jobs, key)
				}
			}
		}
	}
	opts = append(opts[:len(opts):len(opts)],
		kgo.OnPartitionsAssigned(func(_ context.Context, _ *kgo.Client, partitions map[string][]int32) {
			partitionsChanged("assigned", partitions)
		}),
		kgo.OnPartitionsRevoked(func(ctx context.Context, cl *kgo.Client, partitions map[string][]int32) {
			partitionsChanged("revoked", partitions)
			stop(partitions)
			if draining && pollContext.Err() != nil {
				return // Final shutdown commits are made with the remaining drain budget.
			}
			commitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := cl.CommitMarkedOffsets(commitCtx); err != nil {
				reportError(fmt.Errorf("commit delivered Kafka offsets on revoke: %w", err))
			}
		}),
		kgo.OnPartitionsLost(func(_ context.Context, _ *kgo.Client, partitions map[string][]int32) {
			partitionsChanged("lost", partitions)
			stop(partitions)
		}),
	)
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		return err
	}
	defer func() {
		if draining && pollContext.Err() != nil {
			commitCtx, cancelCommit := context.WithTimeout(jobParent, 5*time.Second)
			if err := cl.CommitMarkedOffsets(commitCtx); err != nil {
				reportError(fmt.Errorf("commit delivered Kafka offsets on shutdown: %w", err))
			}
			cancelCommit()
			cl.AllowRebalance()
			leaveCtx, cancelLeave := context.WithTimeout(jobParent, 5*time.Second)
			if err := cl.LeaveGroupContext(leaveCtx); err != nil {
				reportError(fmt.Errorf("leave Kafka group on shutdown: %w", err))
			}
			cancelLeave()
		}
		cl.CloseAllowingRebalance()
	}()
	if err := cl.Ping(ctx); err != nil {
		return fmt.Errorf("connect Kafka consumer: %w", err)
	}
	if pollLimit <= 0 {
		pollLimit = 256
	}
	for ctx.Err() == nil {
		fetches := cl.PollRecords(ctx, pollLimit)
		failures := fetches.Errors()
		for _, failure := range failures {
			if ctx.Err() == nil {
				reportError(failure.Err)
				if errors.Is(failure.Err, kerr.TopicAuthorizationFailed) || errors.Is(failure.Err, kerr.GroupAuthorizationFailed) ||
					errors.Is(failure.Err, kerr.ClusterAuthorizationFailed) || !RetryableStartupError(failure.Err) {
					fail(failure.Err)
				}
			}
		}
		var completed []<-chan struct{}
		if ctx.Err() == nil && fetches.NumRecords() > 0 {
			if len(failures) == 0 {
				healthy()
			}
			fetches.EachPartition(func(part kgo.FetchTopicPartition) {
				if len(part.Records) == 0 {
					return
				}
				key := franzPartition{part.Topic, part.Partition}
				jobCtx, jobCancel := context.WithCancel(jobParent)
				done := make(chan struct{})
				completed = append(completed, done)
				jobs[key] = franzDelivery{jobCancel, done}
				go func(records []*kgo.Record) {
					defer close(done)
					defer jobCancel()
					if err := deliverFranzBatch(jobCtx, delay, records, admit, deliver, cl.MarkCommitRecords, confirmation...); err != nil {
						if jobCtx.Err() == nil {
							if draining && pollContext.Err() != nil {
								reportError(err)
							}
							fail(err)
						}
					}
				}(part.Records)
			})
		}
		cl.AllowRebalance()
		// Avoid polling paused partitions: franz-go can discard and refetch
		// their buffered data. Keep one bounded poll batch in delivery per group.
		for _, done := range completed {
			<-done
		}
	}
	return context.Cause(ctx)
}

func deliverFranzBatch(ctx context.Context, delay time.Duration, records []*kgo.Record,
	admit func(context.Context) error, deliver func(string, []byte, time.Time, []byte) bool, mark func(...*kgo.Record),
	confirmation ...ConsumerSettings,
) (err error) {
	var settings ConsumerSettings
	if len(confirmation) > 0 {
		settings = confirmation[0]
	}
	window := max(1, settings.DeliveryWindow)
	var pending []*kgo.Record
	hole := false
	var lastDelivered *kgo.Record
	confirmOne := func() error {
		record := pending[0]
		pending = pending[1:]
		if err := settings.ConfirmDelivery(ctx, record); err != nil {
			hole = true
			return fmt.Errorf("%w: Kafka record %s_%d_%d has no downstream confirmation: %w",
				errKafkaRecordDelivery, record.Topic, record.Partition, record.Offset, err)
		}
		lastDelivered = record
		return nil
	}
	defer func() {
		if settings.ConfirmDelivery != nil {
			for !hole && len(pending) > 0 {
				if failure := confirmOne(); failure != nil {
					err = errors.Join(err, failure)
				}
			}
			if len(pending) > 0 {
				cleanup, cancel := context.WithCancel(ctx)
				cancel()
				for _, record := range pending {
					settings.ConfirmDelivery(cleanup, record)
				}
			}
		}
		if lastDelivered != nil {
			mark(lastDelivered)
		}
	}()
	for _, record := range records {
		if strings.Contains(record.Topic, "_") {
			return fmt.Errorf("Kafka topic %q contains an unsupported underscore; migrate the topic before forwarding", record.Topic)
		}
		if !waitForFranzDelivery(ctx, record.Timestamp.Add(delay)) {
			return ctx.Err()
		}
		if admit != nil {
			if err := admit(ctx); err != nil {
				return fmt.Errorf("before consuming Kafka record: %w", err)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := fmt.Sprintf("%s_%d_%d", record.Topic, record.Partition, record.Offset)
		if !deliver(id, record.Key, record.Timestamp, record.Value) {
			return fmt.Errorf("%w: Kafka record %s was not delivered; retrying from committed offset", errKafkaRecordDelivery, id)
		}
		if settings.ConfirmDelivery == nil {
			lastDelivered = record
		} else {
			pending = append(pending, record)
			if len(pending) >= window {
				if err := confirmOne(); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

var errKafkaRecordDelivery = errors.New("Kafka record delivery failed")

func waitForFranzDelivery(ctx context.Context, deadline time.Time) bool {
	if wait := time.Until(deadline); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}
	}
	return ctx.Err() == nil
}

// formatPartitions formats partitions as "topic:0,1;other:2", sorted.
func formatPartitions(partitions map[string][]int32) string {
	topics := make([]string, 0, len(partitions))
	for topic := range partitions {
		topics = append(topics, topic)
	}
	sort.Strings(topics)
	var b strings.Builder
	for _, topic := range topics {
		ids := slices.Clone(partitions[topic])
		slices.Sort(ids)
		if b.Len() > 0 {
			b.WriteByte(';')
		}
		b.WriteString(topic)
		b.WriteByte(':')
		for i, id := range ids {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(int(id)))
		}
	}
	return b.String()
}

var partitionChangePattern = regexp.MustCompile(`Franz-go consumer \(WithContext\) .* (assigned|revoked|lost) partitions \(count=\d+\) \[([^\]]*)\]`)

// ParsePartitionChange parses a consumer partition change log line. It
// returns the change ("assigned", "revoked" or "lost") and the partitions.
func ParsePartitionChange(line string) (string, map[string][]int32, bool) {
	m := partitionChangePattern.FindStringSubmatch(line)
	if m == nil {
		return "", nil, false
	}
	partitions := map[string][]int32{}
	for _, entry := range strings.Split(m[2], ";") {
		if entry == "" {
			continue
		}
		topic, ids, ok := strings.Cut(entry, ":")
		if !ok {
			return "", nil, false
		}
		for _, id := range strings.Split(ids, ",") {
			if id == "" {
				continue
			}
			n, err := strconv.ParseInt(id, 10, 32)
			if err != nil {
				return "", nil, false
			}
			partitions[topic] = append(partitions[topic], int32(n))
		}
	}
	return m[1], partitions, true
}

func partitionCount(partitions map[string][]int32) int {
	n := 0
	for _, ids := range partitions {
		n += len(ids)
	}
	return n
}
