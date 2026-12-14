package upstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sitia.nu/airgap/src/calibration"
	"sitia.nu/airgap/src/internal/calibrationmeta"
	"sitia.nu/airgap/src/version"
)

func TestStartupBanner(t *testing.T) {
	if mode := os.Getenv("AIRGAP_TEST_UPSTREAM_STARTUP"); mode != "" {
		switch mode {
		case "normal":
			os.Args = []string{"upstream", "first.properties", "second.properties"}
		case "calibration":
			os.Args = []string{"upstream", "--calibrate", "--unsupported"}
		case "key-generation":
			os.Args = []string{"upstream", "--generate-tls-keysets=2"}
		}
		Main("test-build")
		return
	}
	for _, mode := range []string{"normal", "calibration", "key-generation"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("AIRGAP_TEST_UPSTREAM_STARTUP", mode)
			cmd := exec.Command(os.Args[0], "-test.run=^TestStartupBanner$")
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("exit = %v, output = %s", err, out)
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			versionLine := "[INFO] Upstream version: " + version.GitVersion + " starting up..."
			buildLine := "[INFO] Build number: test-build"
			if len(lines) < 3 || !strings.HasSuffix(lines[0], versionLine) || !strings.HasSuffix(lines[1], buildLine) ||
				strings.Count(string(out), versionLine) != 1 || strings.Count(string(out), buildLine) != 1 {
				t.Fatalf("unexpected startup output: %s", out)
			}
		})
	}
}

func TestCalibrationArguments(t *testing.T) {
	a, err := parseCalibrationArgs([]string{"up.properties", "--options=o.json"})
	if err != nil || a != (calibrationArgs{props: "up.properties", options: "o.json", output: "./tmp/calibration.json"}) {
		t.Fatalf("args = %+v, %v", a, err)
	}
	for _, bad := range [][]string{
		{"--rates=1000"}, {"--measure-pacing=1,2,3"}, {"a.properties", "b.properties"}, {"--output="},
	} {
		if _, err := parseCalibrationArgs(bad); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: err = %v", bad, err)
		} else if name, _, _ := strings.Cut(bad[0], "="); strings.HasPrefix(name, "--") && name != "--output" && !strings.Contains(err.Error(), name) {
			t.Errorf("%v: error does not name the argument: %v", bad, err)
		}
	}
}

func TestReadCalibrationResume(t *testing.T) {
	output := filepath.Join(t.TempDir(), "custom.json")
	logf := func(string, ...any) {}
	res, err := readCalibrationResume(output, []string{"transfer"}, logf)
	if err != nil || res.Profile("transfer", calibration.LegacyTCP).Status != calibration.StatusSkipped {
		t.Fatalf("missing checkpoint: %+v, %v", res, err)
	}
	previous := calibration.NewResult([]string{"transfer", "other"})
	previous.SetSuccess("transfer", calibration.LegacyTCP, map[string]int64{"batchSize": 32, "kafkaChannelBufferSize": 512})
	previous.SetSuccess("transfer", calibration.ConfirmedTCP, map[string]int64{
		"batchSize": 32, "kafkaChannelBufferSize": 512, "tcpAckMode": 32, "tcpAckMaxInFlight": 512,
	})
	previous.SetFailed("transfer", calibration.UDP, "UDP loss")
	if _, err := previous.Write(output); err != nil {
		t.Fatal(err)
	}
	var message string
	res, err = readCalibrationResume(output, []string{"transfer"}, func(format string, args ...any) {
		message = fmt.Sprintf(format, args...)
	})
	if err != nil || res.Profile("transfer", calibration.LegacyTCP).Status != calibration.StatusSucceeded ||
		res.Profile("transfer", calibration.ConfirmedTCP).Status != calibration.StatusSucceeded ||
		res.Profile("transfer", calibration.UDP).Status != calibration.StatusSkipped ||
		strings.Contains(fmt.Sprint(res.Problems()), "other") || !strings.Contains(message, "Loaded calibration checkpoint") {
		t.Fatalf("resume: %+v, %v, log=%s", res, err, message)
	}
	path := calibration.PartialPath(output)
	if err := os.WriteFile(path, []byte("invalid checkpoint"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCalibrationResume(output, []string{"transfer"}, logf); err == nil {
		t.Fatal("malformed checkpoint did not stop calibration")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "invalid checkpoint" {
		t.Fatal("malformed checkpoint was overwritten")
	}
}

func TestCalibrateConnectionFailurePreservesSuccessfulProfiles(t *testing.T) {
	old := config
	t.Cleanup(func() { config = old })
	dir := t.TempDir()
	output := filepath.Join(dir, "calibration.json")
	props := filepath.Join(dir, "upstream.properties")
	if err := os.WriteFile(props, []byte("id=test\nnic=eth0\nsource=kafka\ntopic=transfer\ntargetIP=127.0.0.1\nbootstrapServers=127.0.0.1:9092\ngroupID=calibration-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := calibration.NewResult([]string{"transfer"})
	res.SetSuccess("transfer", calibration.LegacyTCP, map[string]int64{"batchSize": 32, "kafkaChannelBufferSize": 512})
	if _, err := res.Write(output); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var diagnostics bytes.Buffer
	if err := calibrate(ctx, []string{props, "--output=" + output}, &diagnostics); !errors.Is(err, context.Canceled) {
		t.Fatalf("connection failure lost the original error: %v\n%s", err, diagnostics.String())
	}
	restored, err := readCalibrationResume(output, []string{"transfer"}, func(string, ...any) {})
	if err != nil || restored.Profile("transfer", calibration.LegacyTCP).Status != calibration.StatusSucceeded {
		t.Fatalf("save discarded prior success: %v", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	machine, ok := restored.Meta["upstream"].(calibrationmeta.Metadata)
	if !ok || machine["hostname"] != hostname || machine["id"] != "test" {
		t.Fatalf("missing metadata in failed calibration output: %v", restored.Meta)
	}
}

func TestCalibrationMetadataUsesConfiguredInterface(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}
		if len(addrs) == 0 {
			continue
		}
		var messages []string
		start := time.Now().UTC().Truncate(time.Second)
		meta := calibrationMetadata(TransferConfiguration{id: "sender-2", nic: iface.Name}, func(format string, args ...any) {
			messages = append(messages, fmt.Sprintf(format, args...))
		})
		utc, ok := meta["UTC"].(string)
		created, err := time.Parse(time.RFC3339, utc)
		if !ok || err != nil || created.Before(start) || created.After(time.Now()) || !strings.HasSuffix(utc, "Z") {
			t.Fatalf("invalid UTC creation time: %q, %v", utc, err)
		}
		machine := meta["upstream"].(calibrationmeta.Metadata)
		ipText, _ := machine["ip"].(string)
		ip := net.ParseIP(ipText)
		if machine["cores"] == nil || machine["ramBytes"] == nil || machine["processor"] == nil {
			t.Fatalf("missing hardware metadata: %v", meta)
		}
		found := false
		for _, addr := range addrs {
			if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.Equal(ip) {
				found = true
			}
		}
		if !found || len(messages) != 0 || machine["id"] != "sender-2" || machine["interface"] != iface.Name {
			t.Fatalf("metadata did not use configured interface: %v; warnings: %v", meta, messages)
		}
		return
	}
	t.Fatal("no local interface with an IP address")
}

func TestCalibrationMetadataWarnsWhenInterfaceIsUnavailable(t *testing.T) {
	var message string
	meta := calibrationMetadata(TransferConfiguration{id: "test", nic: "airgap-nonexistent-interface"}, func(format string, args ...any) {
		message = fmt.Sprintf(format, args...)
	})
	machine := meta["upstream"].(calibrationmeta.Metadata)
	if machine["ip"] != nil || !strings.Contains(message, "WARNING") || !strings.Contains(message, "airgap-nonexistent-interface") {
		t.Fatalf("missing explicit metadata warning: %v, %s", meta, message)
	}
}

func TestCalibrateRejectsMalformedCheckpointBeforeConnecting(t *testing.T) {
	old := config
	t.Cleanup(func() { config = old })
	dir := t.TempDir()
	props := filepath.Join(dir, "upstream.properties")
	output := filepath.Join(dir, "calibration.json")
	if err := os.WriteFile(props, []byte("id=test\nnic=eth0\nsource=kafka\ntopic=transfer\ntargetIP=127.0.0.1\nbootstrapServers=127.0.0.1:9092\ngroupID=calibration-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(calibration.PartialPath(output), []byte("invalid checkpoint"), 0o600); err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	err := calibrate(context.Background(), []string{props, "--output=" + output}, &diagnostics)
	if err == nil || !strings.Contains(err.Error(), "read calibration checkpoint") ||
		strings.Contains(diagnostics.String(), "connecting to the calibration helper") {
		t.Fatalf("invalid checkpoint was not rejected before connecting: %v\n%s", err, diagnostics.String())
	}
}

func partitionLine(change string, partitions ...int32) calibration.LogLine {
	list := make([]string, len(partitions))
	for i, p := range partitions {
		list[i] = fmt.Sprint(p)
	}
	return calibration.LogLine{Severity: "INFO", Body: fmt.Sprintf(
		"Franz-go consumer (WithContext) g-now %s partitions (count=%d) [src:%s]", change, len(partitions), strings.Join(list, ","))}
}

func TestUpstreamTrialTracksAssignment(t *testing.T) {
	tests := []struct {
		name       string
		lines      []calibration.LogLine
		assigned   []int32
		rebalanced bool
		failed     bool
	}{
		{name: "stable", lines: []calibration.LogLine{partitionLine("assigned", 2, 0)}, assigned: []int32{0, 2}},
		{name: "same assignment again", lines: []calibration.LogLine{partitionLine("assigned", 0), partitionLine("assigned", 0)}, assigned: []int32{0}},
		{name: "changed", lines: []calibration.LogLine{partitionLine("assigned", 0), partitionLine("assigned", 0, 1)}, assigned: []int32{0}, rebalanced: true},
		{name: "revoked", lines: []calibration.LogLine{partitionLine("assigned", 0), partitionLine("revoked", 0)}, assigned: []int32{0}, rebalanced: true},
		{name: "tls failure", lines: []calibration.LogLine{{Severity: "WARN", Body: "Failed to connect to TCP server at x on startup, will retry: bad certificate"}}, failed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trial := &upstreamTrial{topic: "src", ready: make(chan struct{})}
			for _, l := range tt.lines {
				trial.onLine(l)
			}
			select {
			case <-trial.ready:
			default:
				t.Fatal("trial never became ready")
			}
			if fmt.Sprint(trial.partitions()) != fmt.Sprint(tt.assigned) || trial.Rebalanced() != tt.rebalanced {
				t.Errorf("assigned %v rebalanced %t", trial.partitions(), trial.Rebalanced())
			}
			trial.mu.Lock()
			failed := trial.tcpErr != nil
			trial.mu.Unlock()
			if failed != tt.failed {
				t.Errorf("tcp failure = %t", failed)
			}
		})
	}
}

func TestUpstreamTrialLogsProblemsDuringCalibration(t *testing.T) {
	var messages []string
	trial := upstreamTrial{topic: "transfer", ready: make(chan struct{}), log: func(format string, args ...any) {
		messages = append(messages, fmt.Sprintf(format, args...))
	}}
	for _, severity := range []string{"WARN", "WARNING", "ERROR", "FATAL", "PANIC"} {
		trial.onLine(calibration.LogLine{Severity: severity, Body: "delivery stalled"})
		if got := messages[len(messages)-1]; got != fmt.Sprintf("upstream trial for topic transfer [%s]: delivery stalled", severity) {
			t.Fatalf("diagnostic = %q", got)
		}
	}
	trial.onLine(calibration.LogLine{Severity: "INFO", Body: "ordinary message"})
	if len(messages) != 5 {
		t.Fatalf("problem messages = %v", messages)
	}
}

func TestTrialSettingsUseOneUndelayedThread(t *testing.T) {
	e := &calibrationEnv{conf: TransferConfiguration{sendingThreads: []map[string]int{{"later": -60}, {"other": 0}}}}
	got, err := e.trialSettings("src", map[string]string{"transport": "udp"})
	if err != nil {
		t.Fatal(err)
	}
	if got["sendingThreads"] != `[{"later":0}]` || got["topic"] != "src" || got["eps"] != "-1" || got["compressWhenLengthExceeds"] != "0" {
		t.Errorf("settings = %v", got)
	}
}

func TestBatchPacingIsOnlyAUDPDefault(t *testing.T) {
	tests := []struct {
		name, transport, fallback string
		args                      []string
		want                      [3]int
		wantError                 bool
	}{
		{name: "default UDP", fallback: "23000,32200000,24", want: [3]int{23000, 32200000, 24}},
		{name: "TCP unchanged", transport: "tcp", fallback: "23000,32200000,24", want: [3]int{0, 0, 32}},
		{name: "explicit off", transport: "udp", fallback: "23000,32200000,24",
			args: []string{"--udpPacingDatagramsPerSecond=0", "--udpPacingBytesPerSecond=0"}, want: [3]int{0, 0, 32}},
		{name: "fixed caps", transport: "udp", fallback: "23000,32200000,24",
			args: []string{"--udpPacingDatagramsPerSecond=12000", "--udpPacingBytesPerSecond=14000000"}, want: [3]int{12000, 14000000, 32}},
		{name: "invalid default", transport: "udp", fallback: "23000,32200000,257", want: [3]int{0, 0, 32}, wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := DefaultConfiguration()
			config.transport = tt.transport
			config = parseCommandLineOverrides(tt.args, config)
			err := config.applyTestUDPPacing(tt.fallback)
			got := [3]int{config.udpPacingDatagramsPerSecond, config.udpPacingBytesPerSecond, config.udpPacingBurstDatagrams}
			if (err != nil) != tt.wantError || got != tt.want {
				t.Fatalf("pacing=%v, err=%v; want %v, error=%v", got, err, tt.want, tt.wantError)
			}
		})
	}
}
