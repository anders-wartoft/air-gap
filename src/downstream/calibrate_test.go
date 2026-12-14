package downstream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"sitia.nu/airgap/src/calibration"
	"sitia.nu/airgap/src/version"
)

func TestStartupBanner(t *testing.T) {
	if mode := os.Getenv("AIRGAP_TEST_DOWNSTREAM_STARTUP"); mode != "" {
		switch mode {
		case "normal":
			os.Args = []string{"downstream", "first.properties", "second.properties"}
		case "calibration":
			os.Args = []string{"downstream", "--calibrate", "--unsupported"}
		case "key-generation":
			os.Args = []string{"downstream", "--generate-tls-keysets=2"}
		}
		Main("test-build")
		return
	}
	for _, mode := range []string{"normal", "calibration", "key-generation"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("AIRGAP_TEST_DOWNSTREAM_STARTUP", mode)
			cmd := exec.Command(os.Args[0], "-test.run=^TestStartupBanner$")
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("exit = %v, output = %s", err, out)
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			versionLine := "[INFO] Downstream version: " + version.GitVersion + " starting up..."
			buildLine := "[INFO] Build number: test-build"
			if len(lines) < 3 || !strings.HasSuffix(lines[0], versionLine) || !strings.HasSuffix(lines[1], buildLine) ||
				strings.Count(string(out), versionLine) != 1 || strings.Count(string(out), buildLine) != 1 {
				t.Fatalf("unexpected startup output: %s", out)
			}
		})
	}
}

func TestCalibrationTrialRepeatedWarnings(t *testing.T) {
	var output []string
	launcher := &trialLauncher{log: func(format string, args ...any) {
		output = append(output, fmt.Sprintf(format, args...))
	}}
	tcpStartup := "[PRODUCTION-CONFIG] phase=startup setting=tcpTLSCertFile value= risk=TCP listener accepts unencrypted event payloads."
	tcpShutdown := strings.Replace(tcpStartup, "phase=startup", "phase=shutdown", 1)
	memoryWarning := "Downstream memory monitoring unavailable: no usable assigned memory limit found (cgroup or configured limit required)"
	for _, trial := range []string{"t1", "t2"} {
		for _, body := range []string{tcpStartup, memoryWarning, tcpShutdown, "Kafka is slow", "Downstream memory monitoring unavailable: a different error"} {
			launcher.logTrialDiagnostic(trial, calibration.LogLine{Severity: "WARN", Body: body})
		}
		launcher.logTrialDiagnostic(trial, calibration.LogLine{Severity: "ERROR", Body: memoryWarning})
	}
	joined := strings.Join(output, "\n")
	for _, tc := range []struct {
		text  string
		count int
	}{
		{tcpStartup, 1}, {tcpShutdown, 0},
		{"[WARN]: " + memoryWarning, 1}, {"[ERROR]: " + memoryWarning, 2},
		{"Kafka is slow", 2}, {"Downstream memory monitoring unavailable: a different error", 2},
	} {
		if got := strings.Count(joined, tc.text); got != tc.count {
			t.Errorf("%q occurred %d times, want %d:\n%s", tc.text, got, tc.count, joined)
		}
	}
	output = nil
	fresh := &trialLauncher{log: launcher.log}
	fresh.logTrialDiagnostic("t1", calibration.LogLine{Severity: "WARN", Body: memoryWarning})
	if len(output) != 1 {
		t.Fatal("a new calibration helper must show the warning again")
	}
}

type calibrationLogWriter struct {
	listening chan struct{}
}

func TestCalibrationHelperPortPreflightExit(t *testing.T) {
	if os.Getenv("AIRGAP_TEST_PORT_PREFLIGHT_CHILD") == "1" {
		os.Args = []string{"downstream", "--calibrate", "--options=" + os.Getenv("AIRGAP_TEST_PORT_PREFLIGHT_OPTIONS")}
		Main("test")
		return
	}
	data, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	control, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	controlPort := control.Addr().(*net.TCPAddr).Port
	control.Close()
	options := filepath.Join(t.TempDir(), "options.json")
	if err := os.WriteFile(options, []byte(fmt.Sprintf(`{"control":{"listenAddress":"127.0.0.1","port":%d}}`, controlPort)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_TEST_PORT_PREFLIGHT_CHILD", "1")
	t.Setenv("AIRGAP_TEST_PORT_PREFLIGHT_OPTIONS", options)
	t.Setenv("AIRGAP_DOWNSTREAM_TARGET_IP", "127.0.0.1")
	t.Setenv("AIRGAP_DOWNSTREAM_TARGET_PORT", strconv.Itoa(data.Addr().(*net.TCPAddr).Port))
	t.Setenv("AIRGAP_DOWNSTREAM_NIC", "lo")
	t.Setenv("AIRGAP_DOWNSTREAM_BOOTSTRAP_SERVERS", "localhost:9092")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCalibrationHelperPortPreflightExit$")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("exit = %v, context = %v, output = %s", err, ctx.Err(), out)
	}
	for _, want := range []string{"downstream --calibrate:", "calibration data TCP", data.Addr().String(), "address already in use"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("missing %q in output: %s", want, out)
		}
	}
}

func (w calibrationLogWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "helper listening") {
		close(w.listening)
	}
	return len(p), nil
}

func TestCalibrationHelperPortPreflight(t *testing.T) {
	savedConfig := config
	t.Cleanup(func() { config = savedConfig })
	t.Setenv("AIRGAP_DOWNSTREAM_TARGET_IP", "127.0.0.1")
	t.Setenv("AIRGAP_DOWNSTREAM_NIC", "lo")
	t.Setenv("AIRGAP_DOWNSTREAM_BOOTSTRAP_SERVERS", "localhost:9092")

	freeTCPPort := func(t *testing.T) int {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		return port
	}
	options := func(t *testing.T, port int) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "options.json")
		data := fmt.Sprintf(`{"control":{"listenAddress":"127.0.0.1","port":%d}}`, port)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return "--options=" + path
	}
	run := func(t *testing.T, controlPort int) (error, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var output bytes.Buffer
		err := calibrateHelper(ctx, []string{options(t, controlPort)}, &output)
		return err, output.String()
	}

	for _, network := range []string{"tcp", "udp"} {
		t.Run("occupied "+network+" data port", func(t *testing.T) {
			var port int
			if network == "tcp" {
				ln, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				port = ln.Addr().(*net.TCPAddr).Port
			} else {
				conn, err := net.ListenPacket("udp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				port = conn.LocalAddr().(*net.UDPAddr).Port
			}
			t.Setenv("AIRGAP_DOWNSTREAM_TARGET_PORT", strconv.Itoa(port))
			controlPort := freeTCPPort(t)
			err, output := run(t, controlPort)
			address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
			if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "calibration data") ||
				!strings.Contains(err.Error(), strings.ToUpper(network)) || !strings.Contains(err.Error(), address) {
				t.Fatalf("error = %v; want occupied %s data address %s", err, network, address)
			}
			if strings.Contains(output, "helper listening") {
				t.Fatalf("helper waited for client after failure: %s", output)
			}
			ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(controlPort)))
			if err != nil {
				t.Fatalf("control listener not released: %v", err)
			}
			ln.Close()
		})
	}

	t.Run("occupied control port", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		t.Setenv("AIRGAP_DOWNSTREAM_TARGET_PORT", strconv.Itoa(freeTCPPort(t)))
		err, _ = run(t, ln.Addr().(*net.TCPAddr).Port)
		if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "control") ||
			!strings.Contains(err.Error(), ln.Addr().String()) {
			t.Fatalf("error = %v; want occupied control address %s", err, ln.Addr())
		}
	})

	t.Run("control and data share TCP port", func(t *testing.T) {
		port := freeTCPPort(t)
		t.Setenv("AIRGAP_DOWNSTREAM_TARGET_PORT", strconv.Itoa(port))
		err, _ := run(t, port)
		if !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "calibration data TCP") {
			t.Fatalf("error = %v; want TCP data port conflict", err)
		}
	})

	t.Run("free ports", func(t *testing.T) {
		port := freeTCPPort(t)
		controlPort := freeTCPPort(t)
		for controlPort == port {
			controlPort = freeTCPPort(t)
		}
		t.Setenv("AIRGAP_DOWNSTREAM_TARGET_PORT", strconv.Itoa(port))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		option := options(t, controlPort)
		log := calibrationLogWriter{listening: make(chan struct{})}
		done := make(chan error, 1)
		go func() { done <- calibrateHelper(ctx, []string{option}, log) }()
		select {
		case <-log.listening:
		case err := <-done:
			t.Fatalf("helper exited before listening: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("helper did not start listening")
		}
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("TCP probe was not released: %v", err)
		}
		defer ln.Close()
		conn, err := net.ListenPacket("udp", addr)
		if err != nil {
			t.Fatalf("UDP probe was not released: %v", err)
		}
		conn.Close()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("helper shutdown error = %v; want context canceled", err)
		}
	})
}
