package calibration

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestParseTextLogLine(t *testing.T) {
	for _, tc := range []struct {
		line string
		want LogLine
	}{
		{"2026/12/14 13:25:52 [FATAL] listener failed", LogLine{Severity: "FATAL", Body: "listener failed"}},
		{"[ERROR] bad configuration", LogLine{Severity: "ERROR", Body: "bad configuration"}},
		{"2026/12/14 13:25:52 [INFO] TCP listener started", LogLine{Severity: "INFO", Body: "TCP listener started"}},
		{"ordinary output [FATAL] not a severity", LogLine{Body: "ordinary output [FATAL] not a severity"}},
	} {
		if got := ParseLogLine(tc.line); got != tc.want {
			t.Errorf("ParseLogLine(%q) = %+v, want %+v", tc.line, got, tc.want)
		}
	}
}

func TestTrialProcessReportsTextFatal(t *testing.T) {
	if os.Getenv("AIRGAP_TEST_TRIAL_FATAL") == "1" {
		fmt.Fprintln(os.Stderr, "2026/12/14 13:25:52 [FATAL] failed to start trial listener")
		os.Exit(1)
	}
	var seen []LogLine
	p, err := StartProcess(os.Args[0], []string{"-test.run=^TestTrialProcessReportsTextFatal$"},
		append(os.Environ(), "AIRGAP_TEST_TRIAL_FATAL=1"), "", func(line LogLine) {
			seen = append(seen, line)
		})
	if err != nil {
		t.Fatal(err)
	}
	<-p.Done()
	if err := p.ExitError(); err == nil || !strings.Contains(err.Error(), "failed to start trial listener") {
		t.Fatalf("exit error lost fatal reason: %v", err)
	}
	if len(seen) != 1 || seen[0].Severity != "FATAL" {
		t.Fatalf("fatal line not forwarded: %v", seen)
	}
}
