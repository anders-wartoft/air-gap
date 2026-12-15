package downstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/calibration"
	"sitia.nu/airgap/src/kafka"
)

const calibrationUsage = "usage: downstream --calibrate [downstream.properties] [--options=FILE]"

// parseCalibrationArgs returns the properties file and options file of
// `downstream --calibrate`.
func parseCalibrationArgs(args []string) (props, options string, err error) {
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--options="):
			options = strings.TrimPrefix(arg, "--options=")
			if options == "" {
				return "", "", fmt.Errorf("--options requires a file; %s", calibrationUsage)
			}
		case strings.HasPrefix(arg, "-"):
			name, _, _ := strings.Cut(arg, "=")
			return "", "", fmt.Errorf("unsupported calibration argument %s; %s", name, calibrationUsage)
		case props == "":
			props = arg
		default:
			return "", "", fmt.Errorf("unexpected argument %q; %s", arg, calibrationUsage)
		}
	}
	return props, options, nil
}

// readCalibrationOptions reads an options file, or returns the defaults.
func readCalibrationOptions(path string) (calibration.Options, error) {
	if path == "" {
		return calibration.DefaultOptions(), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return calibration.Options{}, fmt.Errorf("read calibration options: %w", err)
	}
	o, err := calibration.ParseOptions(data)
	if err != nil {
		return calibration.Options{}, fmt.Errorf("%s: %w", path, err)
	}
	return o, nil
}

// calibrateHelper runs `downstream --calibrate`: the helper that starts and
// verifies downstream trials for `upstream --calibrate`.
func calibrateHelper(ctx context.Context, args []string, diagnostics io.Writer) error {
	logf := func(format string, a ...any) {
		fmt.Fprintf(diagnostics, "%s calibration: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, a...))
	}
	propsFile, optionsFile, err := parseCalibrationArgs(args)
	if err != nil {
		return err
	}
	o, err := readCalibrationOptions(optionsFile)
	if err != nil {
		return err
	}
	var props []byte
	if propsFile != "" {
		if props, err = os.ReadFile(propsFile); err != nil {
			return fmt.Errorf("read configuration: %w", err)
		}
	}
	conf, err := readConfiguration(propsFile, defaultConfiguration())
	if err != nil {
		return fmt.Errorf("read configuration: %w", err)
	}
	conf = overrideConfiguration(conf)
	conf = checkConfiguration(conf)
	config = conf
	kafka.SetRequireHybridKeyExchange(conf.kafkaTLSRequireHybridKeyExchange, conf.certFile != "" && conf.keyFile != "" && conf.caFile != "")
	kafka.SetRequireMLDSAPeer(conf.kafkaTLSRequireMLDSAPeer)
	logConfiguration(conf)
	if conf.certFile != "" || conf.keyFile != "" || conf.caFile != "" {
		if _, err := kafka.SetTLSConfigParameters(conf.certFile, conf.keyFile, conf.caFile, conf.keyPasswordFile); err != nil {
			return fmt.Errorf("Kafka TLS: %w", err)
		}
	}
	kafkaOpts, err := kafka.FranzClientOptions(conf.bootstrapServers, conf.clientID+"-calibration")
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	host := o.Control.ListenAddress
	if host == "" {
		host = conf.targetIP
	}
	addr := net.JoinHostPort(host, strconv.Itoa(o.Control.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("calibration control TCP listener %s: %w", addr, err)
	}
	defer ln.Close()
	dataAddr := net.JoinHostPort(conf.targetIP, strconv.Itoa(conf.targetPort))
	tcp, err := net.Listen("tcp", dataAddr)
	if err != nil {
		return fmt.Errorf("calibration data TCP listener %s: %w", dataAddr, err)
	}
	if err := tcp.Close(); err != nil {
		return fmt.Errorf("close calibration data TCP probe %s: %w", dataAddr, err)
	}
	udp, err := net.ListenPacket("udp", dataAddr)
	if err != nil {
		return fmt.Errorf("calibration data UDP listener %s: %w", dataAddr, err)
	}
	if err := udp.Close(); err != nil {
		return fmt.Errorf("close calibration data UDP probe %s: %w", dataAddr, err)
	}
	logf("calibration helper listening on %s; the control connection is unauthenticated, use it only on a trusted network", addr)
	launcher := &trialLauncher{props: props, conf: conf, exe: exe, kafka: kafkaOpts, log: logf}
	err = calibration.ServeHelper(ctx, ln, calibration.HelperConfig{
		Options:            o,
		FirstClientTimeout: time.Duration(o.Control.FirstClientTimeoutSeconds) * time.Second,
		ReconnectTimeout:   time.Duration(o.Control.ReconnectTimeoutSeconds) * time.Second,
		Launcher:           launcher,
		Log:                logf,
		Machine:            calibration.MachineMetadata(conf.id, conf.nic, BuildNumber, logf),
	})
	if err != nil {
		return fmt.Errorf("calibration helper: %w", err)
	}
	logf("calibration finished; helper stopped; result files are written by upstream only")
	return nil
}

type trialLauncher struct {
	props              []byte
	conf               TransferConfiguration
	exe                string
	kafka              []kgo.Opt
	log                func(string, ...any)
	warningMu          sync.Mutex
	plaintextTCPWarned bool
	memoryLimitWarned  bool
}

func (l *trialLauncher) logTrialDiagnostic(id string, line calibration.LogLine) {
	switch line.Severity {
	case "WARN", "WARNING":
		const tcpRisk = " setting=tcpTLSCertFile value= risk=TCP listener accepts unencrypted event payloads."
		const memoryWarning = "Downstream memory monitoring unavailable: no usable assigned memory limit found (cgroup or configured limit required)"
		l.warningMu.Lock()
		suppress := false
		switch line.Body {
		case "[PRODUCTION-CONFIG] phase=startup" + tcpRisk, "[PRODUCTION-CONFIG] phase=shutdown" + tcpRisk:
			suppress, l.plaintextTCPWarned = l.plaintextTCPWarned, true
		case memoryWarning:
			suppress, l.memoryLimitWarned = l.memoryLimitWarned, true
		}
		l.warningMu.Unlock()
		if suppress {
			return
		}
	case "ERROR", "FATAL", "PANIC":
	default:
		return
	}
	l.log("trial %s [%s]: %s", id, line.Severity, line.Body)
}

// destination is where downstream writes the trial's records, following
// its routing for source identities and topic translations.
func (l *trialLauncher) destination(spec calibration.TrialSpec) (topic string, allowMissing bool, err error) {
	if spec.SourceID != "" {
		if !l.conf.sourceIDEnabled {
			return "", false, errors.New("upstream sends source identities but downstream sourceIdEnabled is false")
		}
		topic, _, err := sourceRoute([]string{spec.SourceID, spec.WireTopic, "0", "0"}, l.conf.rawTopicPrefix)
		return topic, true, err
	}
	if l.conf.sourceIDEnabled {
		return "", false, errors.New("downstream sourceIdEnabled is true but upstream does not send source identities")
	}
	if t, ok := l.conf.translations[spec.WireTopic]; ok {
		return t, false, nil
	}
	return spec.WireTopic, false, nil
}

func (l *trialLauncher) Start(ctx context.Context, spec calibration.TrialSpec, o calibration.Options) (calibration.RunningTrial, error) {
	dest, allowMissing, err := l.destination(spec)
	if err != nil {
		return nil, err
	}
	startup := time.Duration(o.TrialStartupTimeoutSeconds) * time.Second
	vctx, cancel := context.WithTimeout(ctx, startup)
	defer cancel()
	verifier, err := calibration.StartVerifier(vctx, calibration.VerifierConfig{
		Options: l.kafka, Topic: dest, Run: spec.Run, Trial: spec.ID,
		PayloadMin: spec.PayloadMinBytes, PayloadMax: spec.PayloadMaxBytes,
		AllowMissing: allowMissing, Partitions: l.conf.rawDefaultPartitions,
	})
	if err != nil {
		return nil, err
	}
	t := &downstreamTrial{dest: dest, verifier: verifier}
	if err := t.start(l, spec, startup); err != nil {
		verifier.Close()
		return nil, err
	}
	return t, nil
}

type downstreamTrial struct {
	dest     string
	verifier *calibration.Verifier
	proc     *calibration.Process
}

func (t *downstreamTrial) start(l *trialLauncher, spec calibration.TrialSpec, startup time.Duration) error {
	props, err := calibration.TrialProperties(l.props, calibration.DownstreamSide, spec.Settings)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "airgap-calibration-downstream-*.properties")
	if err != nil {
		return err
	}
	_, err = f.Write(props)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	overridden := make([]string, 0, len(spec.Settings))
	for k := range spec.Settings {
		overridden = append(overridden, k)
	}
	env := calibration.TrialEnvironment(os.Environ(), "AIRGAP_DOWNSTREAM_", overridden)
	listener := "UDP socket "
	if spec.Settings["transport"] == "tcp" {
		listener = "TCP listener started"
	}
	var mu sync.Mutex
	listening, connected := false, false
	ready := make(chan struct{})
	var once sync.Once
	t.proc, err = calibration.StartProcess(l.exe, []string{f.Name()}, env, f.Name(), func(line calibration.LogLine) {
		mu.Lock()
		listening = listening || strings.Contains(line.Body, listener)
		connected = connected || strings.Contains(line.Body, "Connected to Kafka")
		if listening && connected {
			once.Do(func() { close(ready) })
		}
		mu.Unlock()
		l.logTrialDiagnostic(spec.ID, line)
	})
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	select {
	case <-ready:
		return nil
	case <-t.proc.Done():
		return fmt.Errorf("downstream trial did not start: %v", t.proc.ExitError())
	case <-time.After(startup):
		t.proc.Stop(10 * time.Second)
		msg := fmt.Sprintf("downstream trial was not ready within %s", startup)
		if p := t.proc.Problems(); len(p) > 0 {
			msg += ": " + p[0]
		}
		return errors.New(msg)
	}
}

func (t *downstreamTrial) Destination() string { return t.dest }

func (t *downstreamTrial) Partitions() int32 { return t.verifier.Partitions() }

func (t *downstreamTrial) Count() (calibration.Count, error) {
	if err := t.proc.ExitError(); err != nil {
		return calibration.Count{}, fmt.Errorf("downstream %v", err)
	}
	return t.verifier.Count()
}

func (t *downstreamTrial) Stop() (calibration.Count, error) {
	t.proc.Stop(10 * time.Second)
	n, err := t.verifier.Count()
	t.verifier.Close()
	return n, err
}
