package calibration

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"
)

// ErrNoPartitions reports that Kafka assigned the trial consumer no
// partitions of the topic, for example because other group members own them.
var ErrNoPartitions = errors.New("trial consumer was assigned no partitions")

// Helper controls downstream trials; *Client implements it.
type Helper interface {
	StartTrial(ctx context.Context, spec TrialSpec) (string, error)
	TrialCount(ctx context.Context, id string) (Count, error)
	StopTrial(ctx context.Context, id string) (Count, error)
}

// KafkaTrial is a running upstream trial reading from Kafka.
type KafkaTrial interface {
	// Rebalanced reports whether the trial's partition assignment changed.
	Rebalanced() bool
	// Err reports a failure of the trial process.
	Err() error
	Stop() error
}

// UDPSend asks the calibration sender to send synthetic records over UDP.
type UDPSend struct {
	Trial, Run, Topic string
	// Probe sends a few records to check routing before measuring.
	Probe          bool
	FirstSeq       uint64
	Rate           int // datagrams per second
	BytesPerSecond int64
	Burst          int
	PayloadMin     int
	PayloadMax     int
	Duration       time.Duration
}

// UDPSent reports what a UDPSend sent.
type UDPSent struct {
	Records   int64
	Datagrams int64
	Elapsed   time.Duration
}

// Env is the upstream side of calibration.
type Env interface {
	// WireTopic is the topic name and source ID as sent to downstream.
	WireTopic(topic string) (wire, sourceID string)
	StartKafkaTrial(ctx context.Context, topic string, settings map[string]string) (KafkaTrial, error)
	Produce(ctx context.Context, topic string, values [][]byte) error
	SendUDP(ctx context.Context, send UDPSend) (UDPSent, error)
}

// CoordinatorConfig configures Calibrate.
type CoordinatorConfig struct {
	Options Options
	Topics  []string
	Helper  Helper
	Env     Env
	Run     string
	Log     func(format string, args ...any)
	// Resume supplies previously successful profiles for the selected topics.
	Resume *Result
	// Checkpoint persists each newly successful profile before the next stage.
	Checkpoint func(*Result) error

	// unit is the length of a configured "second"; tests shorten it.
	unit time.Duration
}

// fatalError stops calibration; the remaining profiles are skipped.
type fatalError struct{ err error }

func (e *fatalError) Error() string { return e.err.Error() }
func (e *fatalError) Unwrap() error { return e.err }

// profileError fails the current profile only.
type profileError struct{ reason string }

func (e *profileError) Error() string { return e.reason }

func failProfile(format string, args ...any) error {
	return &profileError{reason: fmt.Sprintf(format, args...)}
}

// ProfileFailure returns an Env error that fails only the current profile;
// other unclassified Env errors stop calibration.
func ProfileFailure(format string, args ...any) error { return failProfile(format, args...) }

// classify turns errors from the helper and environment into profile
// failures, repeatable lost trials, or fatal errors.
func classify(err error) error {
	var remote *RemoteError
	var pe *profileError
	var fe *fatalError
	switch {
	case err == nil, errors.Is(err, ErrTrialLost), errors.As(err, &pe), errors.As(err, &fe):
		return err
	case errors.As(err, &remote):
		return &profileError{reason: remote.Error()}
	default:
		return &fatalError{err: err}
	}
}

type coordinator struct {
	cfg    CoordinatorConfig
	o      Options
	unit   time.Duration
	result *Result
	trials int
	// plannedTrials is the estimated total number of trials; see estimateTrials.
	plannedTrials     int
	started           time.Time
	completed         int
	skipped           int
	reused            int
	best              *observedRun
	selectedMedianEPS float64
}

func (c *coordinator) observe(values map[string]int64, sent, received int64, elapsed time.Duration) {
	if sent <= 0 {
		return
	}
	received = min(sent, max(0, received))
	run := observedRun{values: maps.Clone(values), sent: sent, failed: sent - received}
	if elapsed > 0 {
		run.throughput = float64(received) / elapsed.Seconds()
	}
	if run.betterThan(c.best) {
		c.best = &run
	}
}

func (c *coordinator) setFailed(topic, profile, reason string) {
	c.result.SetFailed(topic, profile, reason)
	if c.best != nil {
		pr := c.result.profile(topic, profile)
		pr.Values = maps.Clone(c.best.values)
		sent, failed := c.best.sent, c.best.failed
		pr.Events = &EventCounts{Sent: sent, Failed: failed, Percent: 100 * (float64(failed) / float64(sent))}
		c.logf("Best observed run for failed calibration stage %s for topic %s (not validated): %v; sent %d, failed %d (%g%%)",
			profile, topic, pr.Values, sent, failed, pr.Events.Percent)
	}
}

func (c *coordinator) logf(format string, args ...any) {
	if c.cfg.Log != nil {
		c.cfg.Log(format, args...)
	}
}

func (c *coordinator) seconds(n int) time.Duration { return time.Duration(n) * c.unit }

func (c *coordinator) pause() time.Duration { return max(c.unit/200, 50*time.Microsecond) }

func (c *coordinator) nextID() string {
	c.trials++
	return "t" + strconv.Itoa(c.trials)
}

// estimateTrials predicts how many trials a full calibration starts, so
// progress messages can show a percentage. Lost-trial and rebalance retries
// are not predictable and can push the actual count past the estimate.
func estimateTrials(o Options, topics int) int {
	total := 0
	for _, p := range Profiles {
		total += profileTrials(o, p)
	}
	return topics * total
}

func profileTrials(o Options, profile string) int {
	kafka := len(o.Kafka.PollSizes) * len(o.Kafka.BatchSizes) * o.Kafka.Repetitions
	switch profile {
	case ConfirmedTCP:
		return kafka * len(o.Kafka.AckModes) * len(o.Kafka.AckWindows)
	case UDP:
		return 1 + len(o.UDP.WorkerCounts) + 1
	default:
		return kafka
	}
}

// progress estimates the percentage of calibration steps done as started
// trials over the estimated total, capped below 100 because retries can
// exceed the estimate.
func (c *coordinator) progress() int {
	if c.plannedTrials <= 0 {
		return 0
	}
	return min(99, 100*(c.trials+c.reused)/c.plannedTrials)
}

func (c *coordinator) timing(now time.Time) TrialTiming {
	t := TrialTiming{Elapsed: max(0, now.Sub(c.started))}
	if c.completed >= 3 {
		left := max(0, c.plannedTrials-c.completed-c.skipped-c.reused)
		remaining := t.Elapsed / time.Duration(c.completed) * time.Duration(left)
		t.Remaining = &remaining
	}
	return t
}

func (c *coordinator) progressMessage() string {
	return fmt.Sprintf("~%d%% done, %s", c.progress(), c.timing(time.Now()))
}

// Calibrate runs the legacy TCP, confirmed TCP, and UDP stages for each
// topic. It always returns a result; the error reports incomplete or
// stopped calibration.
func Calibrate(ctx context.Context, cfg CoordinatorConfig) (*Result, error) {
	c := &coordinator{cfg: cfg, o: cfg.Options, unit: cfg.unit, result: NewResult(cfg.Topics),
		plannedTrials: estimateTrials(cfg.Options, len(cfg.Topics)), started: time.Now()}
	c.result.ReuseSuccesses(cfg.Resume)
	for _, topic := range cfg.Topics {
		for _, p := range Profiles {
			if c.result.Profile(topic, p).Status == StatusSucceeded {
				c.reused += profileTrials(c.o, p)
			}
		}
	}
	if c.unit == 0 {
		c.unit = time.Second
	}
	for i, topic := range cfg.Topics {
		if err := c.calibrateTopic(ctx, topic); err != nil {
			for _, rest := range cfg.Topics[i+1:] {
				for _, p := range Profiles {
					if c.result.Profile(rest, p).Status != StatusSucceeded {
						c.result.SetSkipped(rest, p, "calibration stopped: "+err.Error())
					}
				}
			}
			return c.result, fmt.Errorf("calibration stopped: %w", err)
		}
	}
	if !c.result.Complete() {
		return c.result, fmt.Errorf("calibration incomplete: %s", strings.Join(c.result.Problems(), "; "))
	}
	return c.result, nil
}

// runProfile records the outcome of one stage. It returns only fatal errors.
func (c *coordinator) runProfile(topic, profile string, stage func() (map[string]int64, error)) (bool, error) {
	if pr := c.result.Profile(topic, profile); pr.Status == StatusSucceeded {
		c.logf("Reusing successful calibration stage %s for topic %s: %v (%s)", profile, topic, pr.Values, c.progressMessage())
		return true, nil
	}
	c.logf("Calibration stage %s for topic %s (%s)", profile, topic, c.progressMessage())
	c.best = nil
	before := c.completed
	values, err := stage()
	planned := profileTrials(c.o, profile)
	c.skipped += max(0, planned-(c.completed-before))
	var pe *profileError
	switch {
	case err == nil:
		c.result.SetSuccess(topic, profile, values)
		if profile == LegacyTCP || profile == ConfirmedTCP {
			c.result.setMedianEPS(topic, profile, c.selectedMedianEPS)
		}
		if c.cfg.Checkpoint != nil {
			if err := c.cfg.Checkpoint(c.result); err != nil {
				return false, fmt.Errorf("checkpoint calibration result: %w", err)
			}
		}
		c.logf("Calibration stage %s for topic %s succeeded: %v", profile, topic, values)
		return true, nil
	case errors.As(err, &pe):
		c.setFailed(topic, profile, pe.reason)
		c.logf("Calibration stage %s for topic %s failed: %s", profile, topic, pe.reason)
		return false, nil
	default:
		c.setFailed(topic, profile, err.Error())
		return false, err
	}
}

func (c *coordinator) calibrateTopic(ctx context.Context, topic string) error {
	skipRest := func(after int, err error) error {
		for _, p := range Profiles[after+1:] {
			if c.result.Profile(topic, p).Status != StatusSucceeded {
				c.result.SetSkipped(topic, p, "calibration stopped: "+err.Error())
			}
		}
		return err
	}
	ok, err := c.runProfile(topic, LegacyTCP, func() (map[string]int64, error) {
		return c.kafkaStage(ctx, topic, false)
	})
	if err != nil {
		return skipRest(0, err)
	}
	if _, err := c.runProfile(topic, ConfirmedTCP, func() (map[string]int64, error) {
		return c.kafkaStage(ctx, topic, true)
	}); err != nil {
		return skipRest(1, err)
	}
	if !ok {
		if c.result.Profile(topic, UDP).Status != StatusSucceeded {
			c.skipped += profileTrials(c.o, UDP)
			c.result.SetSkipped(topic, UDP, "legacy TCP calibration did not succeed; the UDP stage uses its batch and poll sizes")
			c.logf("Calibration stage %s for topic %s skipped: legacy TCP calibration did not succeed", UDP, topic)
		}
		return nil
	}
	_, err = c.runProfile(topic, UDP, func() (map[string]int64, error) {
		return c.udpStage(ctx, topic, c.result.Profile(topic, LegacyTCP).Values)
	})
	return err
}

func itoa(n int) string { return strconv.Itoa(n) }

func (c *coordinator) kafkaStage(ctx context.Context, topic string, confirmed bool) (map[string]int64, error) {
	var combos []map[string]int
	for _, poll := range c.o.Kafka.PollSizes {
		for _, batch := range c.o.Kafka.BatchSizes {
			if !confirmed {
				combos = append(combos, map[string]int{"kafkaChannelBufferSize": poll, "batchSize": batch})
				continue
			}
			for _, mode := range c.o.Kafka.AckModes {
				for _, window := range c.o.Kafka.AckWindows {
					combos = append(combos, map[string]int{"kafkaChannelBufferSize": poll, "batchSize": batch,
						"tcpAckMode": mode, "tcpAckMaxInFlight": window})
				}
			}
		}
	}
	var ms []KafkaMeasurement
	for rep := 0; rep < c.o.Kafka.Repetitions; rep++ {
		for _, params := range combos {
			eps, err := c.measureKafka(ctx, topic, params)
			if err != nil {
				return nil, err
			}
			c.logf("Kafka trial %v: %.0f records/second (%s)", params, eps, c.progressMessage())
			ms = append(ms, KafkaMeasurement{Params: params, EPS: eps})
		}
	}
	priority := c.o.Kafka.LegacyPriority
	if confirmed {
		priority = c.o.Kafka.ConfirmedPriority
	}
	chosen, err := SelectKafka(ms, c.o.Kafka.NearBestPercent, priority)
	if err != nil {
		return nil, failProfile("%v", err)
	}
	var selected []float64
	for _, m := range ms {
		if maps.Equal(m.Params, chosen) {
			selected = append(selected, m.EPS)
		}
	}
	c.selectedMedianEPS = median(selected)
	out := map[string]int64{}
	for k, v := range chosen {
		out[k] = int64(v)
	}
	return out, nil
}

const maxLostTrials = 3

// retryTrial repeats a trial lost by the helper, and one whose partition
// assignment changed, up to the configured number of rebalance retries.
func (c *coordinator) retryTrial(ctx context.Context, run func() (bool, error)) error {
	lost, rebalances := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return &fatalError{err: err}
		}
		rebalanced, err := run()
		err = classify(err)
		switch {
		case errors.Is(err, ErrTrialLost):
			lost++
			if lost > maxLostTrials {
				return failProfile("the calibration helper lost the trial %d times", lost)
			}
			c.logf("Calibration helper lost the trial; repeating it")
		case err != nil:
			return err
		case rebalanced:
			rebalances++
			if rebalances > c.o.RebalanceRetries {
				return &fatalError{err: fmt.Errorf("the trial consumer's partitions were rebalanced during %d attempts; rebalance retries exhausted", rebalances)}
			}
			c.logf("Trial consumer partitions were rebalanced; repeating the measurement (retry %d of %d)", rebalances, c.o.RebalanceRetries)
		default:
			return nil
		}
	}
}

func (c *coordinator) helperSpec(topic string, settings map[string]string, minBytes, maxBytes int) TrialSpec {
	wire, source := c.cfg.Env.WireTopic(topic)
	id := c.nextID()
	timing := c.timing(time.Now())
	return TrialSpec{ID: id, Run: c.cfg.Run, WireTopic: wire, SourceID: source, Settings: settings,
		PayloadMinBytes: minBytes, PayloadMaxBytes: maxBytes, Progress: c.progress(), Timing: &timing}
}

// withTrials runs body with a helper trial and, when upSettings is not nil,
// an upstream Kafka trial, stopping both afterwards.
func (c *coordinator) withTrials(ctx context.Context, topic string, spec TrialSpec, upSettings map[string]string,
	body func(KafkaTrial) error) (rebalanced bool, err error) {
	defer func() {
		if err == nil && !rebalanced {
			c.completed++
		}
	}()
	if _, err := c.cfg.Helper.StartTrial(ctx, spec); err != nil {
		return false, err
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, stopErr := c.cfg.Helper.StopTrial(stopCtx, spec.ID); stopErr != nil && !errors.Is(stopErr, ErrTrialLost) && err == nil {
			err = stopErr
		}
	}()
	if upSettings == nil {
		return false, body(nil)
	}
	kt, err := c.cfg.Env.StartKafkaTrial(ctx, topic, upSettings)
	if errors.Is(err, ErrNoPartitions) {
		return false, &fatalError{err: err}
	}
	if err != nil {
		return false, err
	}
	err = body(kt)
	rebalanced = kt.Rebalanced()
	if stopErr := kt.Stop(); stopErr != nil && err == nil {
		err = failProfile("upstream trial: %v", stopErr)
	}
	if rebalanced && !errors.Is(err, ErrTrialLost) {
		var fe *fatalError
		if !errors.As(err, &fe) {
			err = nil
		}
	}
	return rebalanced, err
}

// produce writes synthetic records to Kafka while keeping the undelivered
// backlog bounded, until tick reports completion or limit records are produced.
func (c *coordinator) produce(ctx context.Context, topic string, spec TrialSpec, seq *uint64, limit uint64,
	tick func(Count) (bool, error)) error {
	var buf []byte
	for {
		n, err := c.cfg.Helper.TrialCount(ctx, spec.ID)
		if err != nil {
			return err
		}
		if stop, err := tick(n); err != nil || stop {
			return err
		}
		backlog := int64(*seq) - n.Records
		room := min(int64(c.o.Kafka.MaxBacklogRecords)-backlog, 1000)
		if remaining := limit - *seq; remaining < uint64(max(room, 0)) {
			room = int64(remaining)
		}
		if room <= 0 {
			if err := sleep(ctx, c.pause()); err != nil {
				return err
			}
			continue
		}
		values := make([][]byte, 0, room)
		buf = buf[:0]
		for i := int64(0); i < room; i++ {
			start := len(buf)
			buf = BuildPayload(buf, spec.Run, spec.ID, *seq+uint64(i), spec.PayloadMinBytes, spec.PayloadMaxBytes)
			values = append(values, buf[start:len(buf):len(buf)])
		}
		if err := c.cfg.Env.Produce(ctx, topic, values); err != nil {
			return err
		}
		*seq += uint64(room)
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return &fatalError{err: ctx.Err()}
	case <-t.C:
		return nil
	}
}

// waitFor polls the trial count until it reaches want or the timeout passes.
func (c *coordinator) waitFor(ctx context.Context, id string, want int64, timeout time.Duration, kt KafkaTrial) (Count, error) {
	deadline := time.Now().Add(timeout)
	for {
		n, err := c.cfg.Helper.TrialCount(ctx, id)
		if err != nil || n.Records >= want || !time.Now().Before(deadline) {
			return n, err
		}
		if kt != nil && kt.Err() != nil {
			return n, failProfile("upstream trial failed: %v", kt.Err())
		}
		if err := sleep(ctx, max(c.unit/20, c.pause())); err != nil {
			return n, err
		}
	}
}

// waitDrained polls the trial count until it reaches want, failing only
// after timeout passes without any new record arriving, so a slow but
// progressing backlog is not reported as missing.
func (c *coordinator) waitDrained(ctx context.Context, id string, want int64, timeout time.Duration, kt KafkaTrial) (Count, error) {
	var last Count
	for {
		n, err := c.waitFor(ctx, id, want, timeout, kt)
		if err != nil || n.Records >= want || n.Records <= last.Records {
			return n, err
		}
		last = n
	}
}

func deliveryFailure(got, want int64, what string) error {
	if got == 0 {
		return failProfile("no synthetic records reached the downstream trial (%s); check topic routing, translations, and TCP or TLS connectivity", what)
	}
	return failProfile("%d of %d synthetic records were missing after draining (%s)", want-got, want, what)
}

func (c *coordinator) measureKafka(ctx context.Context, topic string, params map[string]int) (float64, error) {
	helperSettings := map[string]string{"transport": "tcp", "batchSize": itoa(params["batchSize"]), "tcpAckMode": "0"}
	upSettings := map[string]string{"transport": "tcp", "kafkaChannelBufferSize": itoa(params["kafkaChannelBufferSize"]), "tcpAckMode": "0"}
	if mode, ok := params["tcpAckMode"]; ok {
		helperSettings["tcpAckMode"] = itoa(mode)
		helperSettings["tcpAckMaxInFlight"] = itoa(params["tcpAckMaxInFlight"])
		upSettings["tcpAckMode"] = itoa(mode)
		upSettings["tcpAckMaxInFlight"] = itoa(params["tcpAckMaxInFlight"])
	}
	var eps float64
	err := c.retryTrial(ctx, func() (bool, error) {
		spec := c.helperSpec(topic, helperSettings, c.o.Kafka.PayloadMinBytes, c.o.Kafka.PayloadMaxBytes)
		return c.withTrials(ctx, topic, spec, upSettings, func(kt KafkaTrial) error {
			var seq uint64
			start := time.Now()
			warmEnd := start.Add(c.seconds(c.o.Kafka.WarmupSeconds))
			end := warmEnd.Add(c.seconds(c.o.Kafka.DurationSeconds))
			var first, last Count
			haveFirst := false
			err := c.produce(ctx, topic, spec, &seq, ^uint64(0), func(n Count) (bool, error) {
				now := time.Now()
				if !haveFirst && !now.Before(warmEnd) {
					first, haveFirst = n, true
				}
				if kt.Err() != nil {
					return true, failProfile("upstream trial failed: %v", kt.Err())
				}
				last = n
				return !now.Before(end), nil
			})
			if err != nil {
				return err
			}
			final, err := c.waitDrained(ctx, spec.ID, int64(seq), c.seconds(c.o.Kafka.DrainSeconds), kt)
			if err != nil {
				return err
			}
			if kt.Rebalanced() {
				return nil
			}
			values := make(map[string]int64, len(params))
			for k, v := range params {
				values[k] = int64(v)
			}
			c.observe(values, int64(seq), final.Records, time.Since(start))
			if final.Records < int64(seq) {
				return deliveryFailure(final.Records, int64(seq), fmt.Sprintf("Kafka trial %v", params))
			}
			if records, elapsed := last.Records-first.Records, last.Elapsed-first.Elapsed; records > 0 && elapsed > 0 {
				eps = float64(records) / (float64(elapsed) / float64(c.unit))
			} else {
				eps = 0
			}
			return nil
		})
	})
	return eps, err
}

func (c *coordinator) udpSettings(batch int64, workers int) map[string]string {
	return map[string]string{"transport": "udp", "batchSize": strconv.FormatInt(batch, 10), "numWorkers": itoa(workers)}
}

func (c *coordinator) udpSend(spec TrialSpec, topic string, seq uint64, rate int) UDPSend {
	return UDPSend{Trial: spec.ID, Run: spec.Run, Topic: topic, FirstSeq: seq, Rate: rate,
		BytesPerSecond: int64(rate) * int64(c.o.UDP.FrameBytes), Burst: c.o.UDP.BurstDatagrams,
		PayloadMin: spec.PayloadMinBytes, PayloadMax: spec.PayloadMaxBytes, Duration: c.seconds(c.o.UDP.DurationSeconds)}
}

// probe sends a few records and waits until they arrive.
func (c *coordinator) probe(ctx context.Context, spec TrialSpec, topic string) (uint64, error) {
	sent, err := c.cfg.Env.SendUDP(ctx, UDPSend{Trial: spec.ID, Run: spec.Run, Topic: topic, Probe: true,
		Burst: c.o.UDP.BurstDatagrams, PayloadMin: spec.PayloadMinBytes, PayloadMax: spec.PayloadMaxBytes})
	if err != nil {
		return 0, err
	}
	n, err := c.waitFor(ctx, spec.ID, sent.Records, c.seconds(c.o.TrialStartupTimeoutSeconds), nil)
	if err != nil {
		return 0, err
	}
	if n.Records < sent.Records {
		return 0, failProfile("UDP probe records did not reach the downstream trial; check UDP routing, the target address, and firewalls")
	}
	return uint64(sent.Records), nil
}

// sendMeasured sends at rate and reports the achieved datagram rate and
// whether every record arrived within the drain time.
func (c *coordinator) sendMeasured(ctx context.Context, spec TrialSpec, topic string, seq *uint64, expected *int64, rate int) (float64, bool, error) {
	sent, err := c.cfg.Env.SendUDP(ctx, c.udpSend(spec, topic, *seq, rate))
	if err != nil {
		return 0, false, err
	}
	previous := *expected
	*seq += uint64(sent.Records)
	*expected += sent.Records
	n, err := c.waitFor(ctx, spec.ID, *expected, c.seconds(c.o.UDP.DrainSeconds), nil)
	if err != nil {
		return 0, false, err
	}
	achieved := 0.0
	if sent.Elapsed > 0 {
		achieved = float64(sent.Datagrams) / (float64(sent.Elapsed) / float64(c.unit))
	}
	workers, err := strconv.Atoi(spec.Settings["numWorkers"])
	if err != nil {
		return 0, false, fmt.Errorf("invalid UDP trial worker count: %w", err)
	}
	c.observe(c.udpValues(rate, workers), sent.Records, n.Records-previous, sent.Elapsed)
	return achieved, n.Records >= *expected, nil
}

func (c *coordinator) udpValues(rate, workers int) map[string]int64 {
	return map[string]int64{
		"datagramsPerSecond": int64(rate),
		"bytesPerSecond":     int64(rate) * int64(c.o.UDP.FrameBytes),
		"burstDatagrams":     int64(c.o.UDP.BurstDatagrams),
		"numWorkers":         int64(workers),
	}
}

func (c *coordinator) udpStage(ctx context.Context, topic string, legacy map[string]int64) (map[string]int64, error) {
	c.logf("UDP calibration traffic is unauthenticated, unencrypted, and uncompressed; authentication, encryption, and compression overhead are not measured")
	batch := legacy["batchSize"]
	var sweep []RateMeasurement
	err := c.retryTrial(ctx, func() (bool, error) {
		sweep = nil
		c.best = nil
		spec := c.helperSpec(topic, c.udpSettings(batch, c.o.UDP.InitialWorkers), c.o.UDP.PayloadMinBytes, c.o.UDP.PayloadMaxBytes)
		return c.withTrials(ctx, topic, spec, nil, func(KafkaTrial) error {
			seq, err := c.probe(ctx, spec, topic)
			if err != nil {
				return err
			}
			expected := int64(seq)
			for _, rate := range c.o.UDP.Rates {
				achieved, lossFree, err := c.sendMeasured(ctx, spec, topic, &seq, &expected, rate)
				if err != nil {
					return err
				}
				c.logf("UDP rate %d datagrams/second with %d workers: achieved %.0f, loss-free %v (%s)", rate, c.o.UDP.InitialWorkers, achieved, lossFree, c.progressMessage())
				sweep = append(sweep, RateMeasurement{Rate: rate, Achieved: achieved, LossFree: lossFree})
				if !lossFree {
					break
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	rate := RecommendUDPRate(sweep, c.o.UDP.SafetyMarginPercent)
	if rate == 0 {
		return nil, failProfile("UDP loss at %d datagrams/second, the lowest tested rate", c.o.UDP.Rates[0])
	}

	var workers []WorkerMeasurement
	c.best = nil
	for _, w := range c.o.UDP.WorkerCounts {
		var m WorkerMeasurement
		err := c.retryTrial(ctx, func() (bool, error) {
			spec := c.helperSpec(topic, c.udpSettings(batch, w), c.o.UDP.PayloadMinBytes, c.o.UDP.PayloadMaxBytes)
			return c.withTrials(ctx, topic, spec, nil, func(KafkaTrial) error {
				seq, err := c.probe(ctx, spec, topic)
				if err != nil {
					return err
				}
				expected := int64(seq)
				achieved, lossFree, err := c.sendMeasured(ctx, spec, topic, &seq, &expected, rate)
				m = WorkerMeasurement{Workers: w, Achieved: achieved, LossFree: lossFree}
				return err
			})
		})
		if err != nil {
			return nil, err
		}
		c.logf("UDP %d workers at %d datagrams/second: achieved %.0f, loss-free %v (%s)", w, rate, m.Achieved, m.LossFree, c.progressMessage())
		workers = append(workers, m)
	}
	chosen, err := SelectWorkers(workers, c.o.UDP.WorkerTiePreference)
	if err != nil {
		return nil, failProfile("UDP loss at %d datagrams/second with every worker count", rate)
	}
	values := c.udpValues(rate, chosen.Workers)
	c.best = nil
	if err := c.endToEnd(ctx, topic, legacy, values); err != nil {
		return nil, err
	}
	return values, nil
}

// endToEnd runs a real upstream trial over UDP with the recommendations and
// checks that every synthetic record arrives.
func (c *coordinator) endToEnd(ctx context.Context, topic string, legacy, udp map[string]int64) error {
	c.logf("Running the end-to-end UDP check for topic %s", topic)
	upSettings := map[string]string{
		"transport":                   "udp",
		"kafkaChannelBufferSize":      strconv.FormatInt(legacy["kafkaChannelBufferSize"], 10),
		"udpPacingDatagramsPerSecond": strconv.FormatInt(udp["datagramsPerSecond"], 10),
		"udpPacingBytesPerSecond":     strconv.FormatInt(udp["bytesPerSecond"], 10),
		"udpPacingBurstDatagrams":     strconv.FormatInt(udp["burstDatagrams"], 10),
	}
	want := udp["datagramsPerSecond"] * int64(c.o.UDP.DurationSeconds)
	// Records larger than a frame use several datagrams, so allow for three
	// times the nominal sending time.
	timeout := c.seconds(3*c.o.UDP.DurationSeconds + c.o.UDP.DrainSeconds + c.o.TrialStartupTimeoutSeconds)
	err := c.retryTrial(ctx, func() (bool, error) {
		spec := c.helperSpec(topic, c.udpSettings(legacy["batchSize"], int(udp["numWorkers"])), c.o.UDP.PayloadMinBytes, c.o.UDP.PayloadMaxBytes)
		return c.withTrials(ctx, topic, spec, upSettings, func(kt KafkaTrial) error {
			var seq uint64
			start := time.Now()
			deadline := start.Add(timeout)
			err := c.produce(ctx, topic, spec, &seq, uint64(want), func(n Count) (bool, error) {
				if kt.Err() != nil {
					return true, failProfile("end-to-end UDP check: upstream trial failed: %v", kt.Err())
				}
				return seq >= uint64(want) || !time.Now().Before(deadline), nil
			})
			if err != nil {
				return err
			}
			n, err := c.waitFor(ctx, spec.ID, want, max(time.Until(deadline), c.seconds(c.o.UDP.DrainSeconds)), kt)
			if err != nil || kt.Rebalanced() {
				return err
			}
			c.observe(udp, int64(seq), n.Records, time.Since(start))
			if n.Records < want {
				return failProfile("end-to-end UDP check: %d of %d records were missing at %d datagrams/second with %d workers",
					want-n.Records, want, udp["datagramsPerSecond"], udp["numWorkers"])
			}
			return nil
		})
	})
	if err != nil {
		var pe *profileError
		if errors.As(err, &pe) && !strings.Contains(pe.reason, "end-to-end") {
			return failProfile("end-to-end UDP check: %s", pe.reason)
		}
		return err
	}
	c.logf("End-to-end UDP check for topic %s delivered all %d records", topic, want)
	return nil
}
