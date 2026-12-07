package calibration

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sitia.nu/airgap/src/configure"
)

func successfulResult() *Result {
	r := NewResult([]string{"logs"})
	r.SetSuccess("logs", LegacyTCP, map[string]int64{"kafkaChannelBufferSize": 32, "batchSize": 128})
	r.SetSuccess("logs", ConfirmedTCP, map[string]int64{"kafkaChannelBufferSize": 32, "batchSize": 128, "tcpAckMode": 32, "tcpAckMaxInFlight": 512})
	r.SetSuccess("logs", UDP, map[string]int64{"datagramsPerSecond": 9000, "bytesPerSecond": 12600000, "burstDatagrams": 32, "numWorkers": 2})
	return r
}

func TestNewResultStartsWithSkippedProfiles(t *testing.T) {
	r := NewResult([]string{"a", "b"})
	if r.Complete() {
		t.Fatal("empty result reported complete")
	}
	for _, topic := range []string{"a", "b"} {
		for _, p := range Profiles {
			if got := r.Profile(topic, p); got.Status != StatusSkipped || got.Reason == "" {
				t.Fatalf("%s/%s = %+v", topic, p, got)
			}
		}
	}
}

func TestWriteCompleteResultRoundTripsThroughConfigure(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "calibration.json")
	if err := os.WriteFile(output, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := successfulResult()
	if !r.Complete() {
		t.Fatal("successful result not complete")
	}
	path, err := r.Write(output)
	if err != nil || path != output {
		t.Fatalf("write = %q, %v", path, err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := configure.ParseCalibration(data)
	if err != nil {
		t.Fatalf("configure rejected calibration output: %v\n%s", err, data)
	}
	if parsed.SchemaVersion != 2 || strings.Join(parsed.TopicNames(), ",") != "logs" {
		t.Fatalf("parsed = %+v", parsed)
	}
	if _, err := os.Stat(PartialPath(output)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("complete result wrote a partial file: %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

func TestWritePartialResultKeepsExistingOutput(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "calibration.json")
	if err := os.WriteFile(output, []byte("previous"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(PartialPath(output), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := successfulResult()
	r.SetFailed("logs", ConfirmedTCP, "trial consumer was assigned no partitions\nsecond line")
	path, err := r.Write(output)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, "calibration.partial.json") {
		t.Fatalf("partial path = %q", path)
	}
	if data, _ := os.ReadFile(output); string(data) != "previous" {
		t.Fatalf("partial write replaced the requested output: %q", data)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "second line\"") || strings.Contains(string(data), `\n`) {
		t.Fatalf("reason not sanitized: %s", data)
	}
	if _, err := configure.ParseCalibration(data); err != nil {
		t.Fatalf("configure rejected partial output: %v\n%s", err, data)
	}
}

func TestSetFailedRequiresReason(t *testing.T) {
	r := NewResult([]string{"a"})
	r.SetFailed("a", UDP, "  ")
	if got := r.Profile("a", UDP); got.Status != StatusFailed || strings.TrimSpace(got.Reason) == "" {
		t.Fatalf("empty failure reason kept: %+v", got)
	}
}
