package upstream

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCalibrationDoesNotRecommendOnInvalidInput(t *testing.T) {
	tests := []struct {
		name, topic, extra, want string
	}{
		{"production topic", "events", "--rates=1000", "--topic=airgap-calibration"},
		{"ambiguous wire ID", "airgap-calibration_qa", "--rates=1000", "--topic=airgap-calibration"},
		{"rates out of order", "airgap-calibration-qa", "--rates=2000,1000", "strictly increasing"},
		{"client cert without key", "airgap-calibration-qa", "--kafka-cert-file=cert.pem", "certificate/key pair"},
		{"missing fixed pacing value", "airgap-calibration-qa", "--measure-pacing=1000,1400000", "--measure-pacing requires"},
		{"empty fixed pacing", "airgap-calibration-qa", "--measure-pacing=", "--measure-pacing requires"},
		{"invalid fixed byte rate", "airgap-calibration-qa", "--measure-pacing=1000,0,32", "--measure-pacing requires"},
		{"invalid fixed burst", "airgap-calibration-qa", "--measure-pacing=1000,1400000,257", "--measure-pacing requires"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			err := calibrateUDP(context.Background(), []string{
				"--address=127.0.0.1:1234", "--brokers=127.0.0.1:9092", "--topic=" + tt.topic, tt.extra,
			}, &out, &diagnostics)
			if err == nil || !strings.Contains(err.Error(), tt.want) || out.Len() != 0 {
				t.Fatalf("err=%v stdout=%q", err, out.String())
			}
		})
	}
}

func TestCalibrationRejectsConflictingFixedPacingOptions(t *testing.T) {
	for _, option := range []string{"--rates=1000", "--burst=32"} {
		var out, diagnostics bytes.Buffer
		err := calibrateUDP(context.Background(), []string{
			"--address=127.0.0.1:1234", "--brokers=127.0.0.1:9092", "--topic=airgap-calibration-qa",
			"--measure-pacing=1000,1400000,32", option,
		}, &out, &diagnostics)
		if err == nil || !strings.Contains(err.Error(), "cannot be combined") || out.Len() != 0 {
			t.Fatalf("%s: err=%v stdout=%q", option, err, out.String())
		}
	}
}

func TestCalibrationHelpKeepsStdoutEmpty(t *testing.T) {
	var out, diagnostics bytes.Buffer
	err := calibrateUDP(context.Background(), []string{"--help"}, &out, &diagnostics)
	if !errors.Is(err, flag.ErrHelp) || !strings.Contains(diagnostics.String(), "--calibrate") || out.Len() != 0 {
		t.Fatalf("err=%v stdout=%q stderr=%q", err, out.String(), diagnostics.String())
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

func TestDockerCalibrationWorkerSweep(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	docker := `#!/usr/bin/env bash
	set -euo pipefail
	case " $* " in
	  *" logs "*)
	    if [[ -f "$TC52_WORK/downstream.properties" ]]; then
	      echo "UDP socket 0: SO_RCVBUF requested=1"
	    fi
	    ;;
	  *" run "*)
	    workers=$(awk -F= '$1=="numWorkers" {print $2}' "$TC52_WORK/downstream.properties")
	    printf '%s\n' "$workers" >>"$CALIBRATION_CALLS"
	    if [[ " $* " == *" --measure-pacing=1700,2380000,32 "* ]]; then
	      if [[ "${FAIL_WORKER:-}" == "$workers" ]]; then echo "simulated failure" >&2; exit 1; fi
	      measured=1500
	      if [[ "$workers" == 20 ]]; then measured=1600; fi
	      verified=100
	      if [[ "${LOSS_WORKER:-}" == "$workers" || "${LOSS_WORKER:-}" == all ]]; then verified=99; fi
	      if [[ "${LOSS_WORKER:-}" == "$workers" ]]; then measured=1690; fi
	      printf 'measuredDatagramsPerSecond=%s\nsentRecords=100\nverifiedRecords=%s\n' "$measured" "$verified"
	    else
	      [[ " $* " != *" --measure-pacing="* ]] || { echo "unexpected fixed pacing" >&2; exit 1; }
	      [[ "$workers" == 10 ]] || { echo "initial calibration must use 10 workers" >&2; exit 1; }
	      cap=1700
	      if [[ "${FAIL_WORKER:-}" == confirmation ]]; then cap=1699; fi
	      printf 'calibration: cap=%s datagrams/s measured=1600 datagrams/s sent=100 verified=100\n' "$cap" >&2
	      printf 'udpPacingDatagramsPerSecond=1700\nudpPacingBytesPerSecond=2380000\nudpPacingBurstDatagrams=32\n'
	    fi
	    ;;
	esac
	`
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(docker), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"upstream", "downstream"} {
		if err := os.WriteFile(filepath.Join(binDir, name), nil, 0755); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs("../../tests/env/calibrate-test-udp.sh")
	if err != nil {
		t.Fatal(err)
	}
	run := func(results, failure, loss, workers string) error {
		t.Helper()
		cmd := exec.Command("bash", script, results, binDir)
		cmd.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"CALIBRATION_WORKERS="+workers, "FAIL_WORKER="+failure, "LOSS_WORKER="+loss,
			"CALIBRATION_CALLS="+results+"-calls")
		output, err := cmd.CombinedOutput()
		if err != nil && failure == "" && loss != "all" {
			t.Fatalf("worker sweep: %v\n%s", err, output)
		}
		return err
	}
	results := filepath.Join(dir, "success")
	run(results, "", "", "")
	calls, err := os.ReadFile(results + "-calls")
	if err != nil || string(calls) != "10\n2\n20\n" {
		t.Fatalf("expected initial trial and only other worker counts, calls=%q err=%v", calls, err)
	}
	recommendation, err := os.ReadFile(filepath.Join(results, "worker-recommendation.properties"))
	if err != nil || string(recommendation) != "numWorkers=10\n" {
		t.Fatalf("recommendation=%q err=%v", recommendation, err)
	}
	comparison, err := os.ReadFile(filepath.Join(results, "worker-comparison.csv"))
	if err != nil || string(comparison) != "workers,measured_datagrams_per_second,sent_records,verified_records\n2,1500,100,100\n10,1600,100,100\n20,1600,100,100\n" {
		t.Fatalf("comparison=%q err=%v", comparison, err)
	}
	pacing, err := os.ReadFile(filepath.Join(results, "pacing.properties"))
	if err != nil || string(pacing) != "udpPacingDatagramsPerSecond=1700\nudpPacingBytesPerSecond=2380000\nudpPacingBurstDatagrams=32\n" {
		t.Fatalf("initial pacing changed: %q, err=%v", pacing, err)
	}
	lossResults := filepath.Join(dir, "loss")
	run(lossResults, "", "20", "")
	recommendation, err = os.ReadFile(filepath.Join(lossResults, "worker-recommendation.properties"))
	if err != nil || string(recommendation) != "numWorkers=10\n" {
		t.Fatalf("recommendation after loss=%q err=%v", recommendation, err)
	}
	allLost := filepath.Join(dir, "all-lost")
	if err := run(allLost, "", "all", "2,20"); err == nil {
		t.Fatal("sweep recommended a worker count when all candidates lost records")
	}
	failed := filepath.Join(dir, "failure")
	if err := run(failed, "20", "", ""); err == nil {
		t.Fatal("failed candidate produced a successful sweep")
	}
	badConfirmation := filepath.Join(dir, "bad-confirmation")
	if err := run(badConfirmation, "confirmation", "", ""); err == nil {
		t.Fatal("sweep accepted a mismatched 10-worker confirmation")
	}
	for _, root := range []string{failed, allLost, badConfirmation} {
		for _, name := range []string{"pacing.properties", "worker-recommendation.properties"} {
			if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
				t.Fatalf("failed sweep produced %s: %v", name, err)
			}
		}
	}
}
