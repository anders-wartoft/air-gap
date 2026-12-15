package upstream

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/calibration"
	"sitia.nu/airgap/src/internal/calibrationmeta"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udp"
)

const (
	calibrationUsage   = "usage: upstream --calibrate [upstream.properties] [--options=FILE] [--output=FILE]"
	calibrationOutput  = "./tmp/calibration.json"
	trialStopTimeout   = 10 * time.Second
	calibrationWarning = "Synthetic records are written to the calibrated topics, are visible to their consumers, " +
		"and advance the configured group's offsets; records are never deleted automatically"
)

type calibrationArgs struct {
	props, options, output string
}

func parseCalibrationArgs(args []string) (calibrationArgs, error) {
	a := calibrationArgs{output: calibrationOutput}
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--options="):
			a.options = strings.TrimPrefix(arg, "--options=")
			if a.options == "" {
				return a, fmt.Errorf("--options requires a file; %s", calibrationUsage)
			}
		case strings.HasPrefix(arg, "--output="):
			a.output = strings.TrimPrefix(arg, "--output=")
			if a.output == "" {
				return a, fmt.Errorf("--output requires a file; %s", calibrationUsage)
			}
		case strings.HasPrefix(arg, "-"):
			name, _, _ := strings.Cut(arg, "=")
			return a, fmt.Errorf("unsupported calibration argument %s; %s", name, calibrationUsage)
		case a.props == "":
			a.props = arg
		default:
			return a, fmt.Errorf("unexpected argument %q; %s", arg, calibrationUsage)
		}
	}
	return a, nil
}

func randomToken() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// calibrate runs `upstream --calibrate`: the combined Kafka and UDP
// calibration coordinated with `downstream --calibrate`.
func calibrate(ctx context.Context, args []string, diagnostics io.Writer) error {
	logf := func(format string, a ...any) {
		fmt.Fprintf(diagnostics, "%s calibration: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, a...))
	}
	a, err := parseCalibrationArgs(args)
	if err != nil {
		return err
	}
	o := calibration.DefaultOptions()
	if a.options != "" {
		data, err := os.ReadFile(a.options)
		if err != nil {
			return fmt.Errorf("read calibration options: %w", err)
		}
		if o, err = calibration.ParseOptions(data); err != nil {
			return fmt.Errorf("%s: %w", a.options, err)
		}
	}
	var props []byte
	if a.props != "" {
		if props, err = os.ReadFile(a.props); err != nil {
			return fmt.Errorf("read configuration: %w", err)
		}
	}
	conf, err := ReadParameters(a.props, DefaultConfiguration())
	if err != nil {
		return fmt.Errorf("read configuration: %w", err)
	}
	conf = overrideConfiguration(conf)
	conf = checkConfiguration(conf)
	if err := conf.resolveSourceIdentity(); err != nil {
		return err
	}
	config = conf
	kafka.SetRequireHybridKeyExchange(conf.kafkaTLSRequireHybridKeyExchange, conf.certFile != "" && conf.keyFile != "" && conf.caFile != "")
	kafka.SetRequireMLDSAPeer(conf.kafkaTLSRequireMLDSAPeer)
	logConfiguration(conf)
	if conf.source != "kafka" {
		return errors.New("calibration requires source=kafka")
	}
	var configured []string
	for _, t := range strings.Split(conf.topic, ",") {
		if t = strings.TrimSpace(t); t != "" {
			configured = append(configured, t)
		}
	}
	var pattern *regexp.Regexp
	if conf.topicPattern != "" {
		pattern = regexp.MustCompile(conf.topicPattern)
	}
	topics, err := o.ResolveTopics(configured, pattern)
	if err != nil {
		return err
	}
	resume, err := readCalibrationResume(a.output, topics, logf)
	if err != nil {
		return err
	}
	if len(resume.Meta) == 0 {
		resume.Meta = calibrationMetadata(conf, logf)
	}
	if resume.Complete() {
		return saveCalibrationResult(resume, a.output, nil, logf)
	}
	if conf.certFile != "" || conf.keyFile != "" || conf.caFile != "" {
		if _, err := kafka.SetTLSConfigParameters(conf.certFile, conf.keyFile, conf.caFile, conf.keyPasswordFile); err != nil {
			return fmt.Errorf("Kafka TLS: %w", err)
		}
	}
	kafkaOpts, err := kafka.FranzClientOptions(conf.bootstrapServers, conf.id+"-calibration")
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logf("%s", calibrationWarning)

	host := o.Control.HelperAddress
	if host == "" {
		host = conf.targetIP
	}
	addr := net.JoinHostPort(host, strconv.Itoa(o.Control.Port))
	logf("connecting to the calibration helper at %s", addr)
	client, err := calibration.Connect(ctx, addr, calibration.ClientConfig{
		Session:          randomToken(),
		Options:          o,
		ConnectTimeout:   time.Duration(o.Control.ConnectTimeoutSeconds) * time.Second,
		ReconnectTimeout: time.Duration(o.Control.ReconnectTimeoutSeconds) * time.Second,
		Log:              logf,
	})
	if err != nil {
		err = fmt.Errorf("calibration helper at %s: %w", addr, err)
		res := calibration.NewResult(topics)
		res.ReuseSuccesses(resume)
		for _, t := range topics {
			for _, p := range calibration.Profiles {
				if res.Profile(t, p).Status != calibration.StatusSucceeded {
					res.SetFailed(t, p, err.Error())
				}
			}
		}
		return saveCalibrationResult(res, a.output, err, logf)
	}
	if _, preserved := resume.Meta["downstream"]; !preserved {
		if machine := client.Machine(); len(machine) > 0 {
			resume.Meta["downstream"] = machine
		} else {
			logf("WARNING: calibration helper did not report downstream machine metadata")
		}
	}
	env := &calibrationEnv{conf: conf, props: props, exe: exe, kafka: kafkaOpts, o: client.Options(), log: logf}
	defer env.close()
	res, err := calibration.Calibrate(ctx, calibration.CoordinatorConfig{
		Options: client.Options(),
		Topics:  topics,
		Helper:  &partitionHelper{Client: client, env: env},
		Env:     env,
		Run:     randomToken(),
		Log:     logf,
		Resume:  resume,
		Checkpoint: func(r *calibration.Result) error {
			path, err := r.Write(a.output)
			if err == nil {
				logf("calibration checkpoint written to %s", path)
			}
			return err
		},
	})
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	if ferr := client.Finish(finishCtx); ferr != nil {
		logf("stopping the calibration helper: %v", ferr)
	}
	cancel()
	return saveCalibrationResult(res, a.output, err, logf)
}

func calibrationMetadata(conf TransferConfiguration, logf func(string, ...any)) calibrationmeta.Metadata {
	return calibrationmeta.Metadata{
		"UTC":      time.Now().UTC().Format(time.RFC3339),
		"upstream": calibration.MachineMetadata(conf.id, conf.nic, BuildNumber, logf),
	}
}

func readCalibrationResume(output string, topics []string, logf func(string, ...any)) (*calibration.Result, error) {
	res := calibration.NewResult(topics)
	path := calibration.PartialPath(output)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read calibration checkpoint %s: %w", path, err)
	}
	previous, err := calibration.ParseResult(data)
	if err != nil {
		return nil, fmt.Errorf("read calibration checkpoint %s: %w", path, err)
	}
	res.ReuseSuccesses(previous)
	logf("Loaded calibration checkpoint %s; reusing successful profiles for selected topics. Reuse assumes the same installation; move this file aside to recalibrate from scratch", path)
	return res, nil
}

func saveCalibrationResult(res *calibration.Result, output string, runErr error, logf func(string, ...any)) error {
	path, werr := res.Write(output)
	if werr != nil {
		return errors.Join(runErr, fmt.Errorf("write calibration result: %w", werr))
	}
	if runErr != nil {
		logf("partial result written to %s", path)
		return runErr
	}
	if rerr := os.Remove(calibration.PartialPath(output)); rerr != nil && !os.IsNotExist(rerr) {
		logf("removing the stale partial result: %v", rerr)
	}
	logf("calibration result written to %s", path)
	return nil
}

// partitionHelper records the destination partition count reported when a
// downstream trial starts, so records go only to existing partitions.
type partitionHelper struct {
	*calibration.Client
	env *calibrationEnv
}

func (h *partitionHelper) StartTrial(ctx context.Context, spec calibration.TrialSpec) (string, error) {
	info, err := h.Client.StartTrialInfo(ctx, spec)
	if err != nil {
		return "", err
	}
	h.env.mu.Lock()
	h.env.destPartitions = info.Partitions
	h.env.mu.Unlock()
	return info.Destination, nil
}

type calibrationEnv struct {
	conf  TransferConfiguration
	props []byte
	exe   string
	kafka []kgo.Opt
	o     calibration.Options
	log   func(string, ...any)

	mu             sync.Mutex
	producer       *kgo.Client
	destPartitions int32
	trial          *upstreamTrial
	next           int
}

func (e *calibrationEnv) close() {
	if e.producer != nil {
		e.producer.Close()
	}
}

func (e *calibrationEnv) WireTopic(topic string) (string, string) {
	wire := topic
	if t, ok := e.conf.translations[topic]; ok {
		wire = t
	}
	if e.conf.sourceIDEnabled {
		return wire, e.conf.sourceID
	}
	return wire, ""
}

// trialSettings adds the settings every upstream trial needs to the
// coordinator's settings for one topic.
func (e *calibrationEnv) trialSettings(topic string, settings map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range settings {
		out[k] = v
	}
	// One sending thread with no delay, using the configured group.
	thread := "now"
	if len(e.conf.sendingThreads) > 0 {
		for name := range e.conf.sendingThreads[0] {
			thread = name
		}
	}
	threads, err := json.Marshal([]map[string]int{{thread: 0}})
	if err != nil {
		return nil, err
	}
	out["sendingThreads"] = string(threads)
	out["source"] = "kafka"
	out["topic"] = topic
	out["topicPattern"] = ""
	out["eps"] = "-1"
	out["logLevel"] = "INFO"
	if out["transport"] == "udp" {
		out["compressWhenLengthExceeds"] = "0"
	}
	return out, nil
}

func (e *calibrationEnv) StartKafkaTrial(ctx context.Context, topic string, settings map[string]string) (calibration.KafkaTrial, error) {
	settings, err := e.trialSettings(topic, settings)
	if err != nil {
		return nil, err
	}
	props, err := calibration.TrialProperties(e.props, calibration.UpstreamSide, settings)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp("", "airgap-calibration-upstream-*.properties")
	if err != nil {
		return nil, err
	}
	_, err = f.Write(props)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return nil, err
	}
	keys := make([]string, 0, len(settings))
	for k := range settings {
		keys = append(keys, k)
	}
	env := calibration.TrialEnvironment(os.Environ(), "AIRGAP_UPSTREAM_", keys)
	t := &upstreamTrial{topic: topic, ready: make(chan struct{}), log: e.log}
	t.proc, err = calibration.StartProcess(e.exe, []string{f.Name()}, env, f.Name(), t.onLine)
	if err != nil {
		os.Remove(f.Name())
		return nil, err
	}
	startup := time.Duration(e.o.TrialStartupTimeoutSeconds) * time.Second
	timer := time.NewTimer(startup)
	defer timer.Stop()
	fail := func(err error) (calibration.KafkaTrial, error) {
		t.proc.Stop(trialStopTimeout)
		return nil, err
	}
	select {
	case <-t.ready:
	case <-t.proc.Done():
		return fail(calibration.ProfileFailure("upstream trial did not start: %v", t.proc.ExitError()))
	case <-timer.C:
		msg := fmt.Sprintf("upstream trial was not assigned Kafka partitions within %s", startup)
		if p := t.proc.Problems(); len(p) > 0 {
			msg += ": " + p[0]
		}
		return fail(calibration.ProfileFailure("%s", msg))
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	if err := t.Err(); err != nil {
		return fail(calibration.ProfileFailure("upstream trial: %v", err))
	}
	if len(t.assigned) == 0 {
		return fail(fmt.Errorf("%w for topic %s; other members of the configured consumer group may hold all its partitions",
			calibration.ErrNoPartitions, topic))
	}
	e.mu.Lock()
	e.trial = t
	e.mu.Unlock()
	return t, nil
}

func (e *calibrationEnv) producerClient() (*kgo.Client, error) {
	if e.producer != nil {
		return e.producer, nil
	}
	opts := append(slices.Clone(e.kafka), kgo.RecordPartitioner(kgo.ManualPartitioner()), kgo.ProducerLinger(5*time.Millisecond))
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	e.producer = client
	return client, nil
}

// Produce writes values round robin to the partitions assigned to the
// running trial that map to an existing destination partition.
func (e *calibrationEnv) Produce(ctx context.Context, topic string, values [][]byte) error {
	e.mu.Lock()
	t, dest := e.trial, e.destPartitions
	e.mu.Unlock()
	if t == nil || t.topic != topic {
		return fmt.Errorf("no upstream trial is running for topic %s", topic)
	}
	var partitions []int32
	for _, p := range t.partitions() {
		if dest <= 0 || int64(p)+int64(e.conf.partitionStartValue) < int64(dest) {
			partitions = append(partitions, p)
		}
	}
	if len(partitions) == 0 {
		return calibration.ProfileFailure("none of the trial's partitions %v of topic %s maps to one of the %d destination partitions (partitionStartValue %d)",
			t.partitions(), topic, dest, e.conf.partitionStartValue)
	}
	client, err := e.producerClient()
	if err != nil {
		return err
	}
	records := make([]*kgo.Record, len(values))
	for i, v := range values {
		records[i] = &kgo.Record{Topic: topic, Partition: partitions[e.next%len(partitions)], Value: v}
		e.next++
	}
	if err := client.ProduceSync(ctx, records...).FirstErr(); err != nil {
		return fmt.Errorf("produce synthetic records to %s: %w", topic, err)
	}
	return nil
}

func (e *calibrationEnv) SendUDP(ctx context.Context, s calibration.UDPSend) (calibration.UDPSent, error) {
	e.mu.Lock()
	dest := max(e.destPartitions, 1)
	e.mu.Unlock()
	addr := net.JoinHostPort(e.conf.targetIP, strconv.Itoa(e.conf.targetPort))
	conn, err := udp.NewUDPConnWithNIC(addr, e.conf.nic)
	if err != nil {
		return calibration.UDPSent{}, err
	}
	defer conn.Close()
	if !s.Probe {
		if err := conn.ConfigurePacing(ctx, s.Rate, int(s.BytesPerSecond), s.Burst); err != nil {
			return calibration.UDPSent{}, err
		}
	}
	wire, source := e.WireTopic(s.Topic)
	prefix := wire + "_"
	if source != "" {
		prefix = source + "_" + prefix
	}
	var sent calibration.UDPSent
	var buf []byte
	start := time.Now()
	for seq := s.FirstSeq; ctx.Err() == nil; seq++ {
		if s.Probe && sent.Records >= int64(dest) || !s.Probe && time.Since(start) >= s.Duration {
			break
		}
		buf = calibration.BuildPayload(buf[:0], s.Run, s.Trial, seq, s.PayloadMin, s.PayloadMax)
		id := prefix + strconv.FormatInt(int64(seq%uint64(dest)), 10) + "_" + strconv.FormatUint(seq, 10)
		frames, err := protocol.FormatMessageChecked(protocol.TYPE_CLEARTEXT, id, buf, uint16(e.o.UDP.FrameBytes))
		if err != nil {
			return sent, err
		}
		if err := conn.SendMessages(frames); err != nil {
			return sent, fmt.Errorf("send UDP: %w", err)
		}
		sent.Records++
		sent.Datagrams += int64(len(frames))
	}
	sent.Elapsed = time.Since(start)
	return sent, ctx.Err()
}

// upstreamTrial is an upstream process consuming the calibrated topic.
type upstreamTrial struct {
	topic string
	proc  *calibration.Process
	ready chan struct{}
	log   func(string, ...any)

	mu         sync.Mutex
	assigned   []int32
	started    bool
	rebalanced bool
	tcpErr     error
}

func (t *upstreamTrial) onLine(line calibration.LogLine) {
	switch line.Severity {
	case "WARN", "WARNING", "ERROR", "FATAL", "PANIC":
		if t.log != nil {
			t.log("upstream trial for topic %s [%s]: %s", t.topic, line.Severity, line.Body)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.Contains(line.Body, "Failed to connect to TCP server") && t.tcpErr == nil {
		t.tcpErr = errors.New(line.Body)
		if !t.started {
			t.started = true
			close(t.ready)
		}
		return
	}
	change, partitions, ok := kafka.ParsePartitionChange(line.Body)
	if !ok {
		return
	}
	got := slices.Clone(partitions[t.topic])
	slices.Sort(got)
	switch {
	case !t.started && change == "assigned":
		t.assigned, t.started = got, true
		close(t.ready)
	case !t.started:
	case change == "assigned" && !slices.Equal(got, t.assigned), change != "assigned" && len(got) > 0:
		t.rebalanced = true
	}
}

func (t *upstreamTrial) partitions() []int32 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.assigned
}

func (t *upstreamTrial) Rebalanced() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.rebalanced
}

func (t *upstreamTrial) Err() error {
	t.mu.Lock()
	err := t.tcpErr
	t.mu.Unlock()
	if err != nil {
		return err
	}
	return t.proc.ExitError()
}

func (t *upstreamTrial) Stop() error {
	t.proc.Stop(trialStopTimeout)
	return nil
}
