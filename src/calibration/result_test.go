package calibration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sitia.nu/airgap/src/configure"
	"sitia.nu/airgap/src/internal/calibrationmeta"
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

func TestMetadataSurvivesPersistenceAndResume(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%t", partial), func(t *testing.T) {
			r := successfulResult()
			r.Meta = calibrationmeta.Metadata{
				"created": "2026-12-11T10:33:43Z", "hostname": "upstream-1",
				"ip": "192.0.2.10", "id": "sender-1", "interface": "eth1",
				"version": "test-version", "build": "test-build", "os": "linux", "arch": "arm64",
				"upstream":   calibrationmeta.Metadata{"processor": "Upstream CPU", "cores": json.Number("20"), "ramBytes": json.Number("68719476736"), "RAM": "64.00 GiB"},
				"downstream": calibrationmeta.Metadata{"processor": "Downstream CPU", "cores": json.Number("8")},
			}
			r.setMedianEPS("logs", LegacyTCP, 1234.5)
			r.setMedianEPS("logs", ConfirmedTCP, 987.25)
			if partial {
				r.SetFailed("logs", UDP, "loss")
			}
			path, err := r.Write(filepath.Join(t.TempDir(), "calibration.json"))
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := configure.ParseCalibration(data)
			if err != nil || !reflect.DeepEqual(imported.Meta, r.Meta) {
				t.Fatalf("metadata lost on import: %v, %v", imported, err)
			}
			checkpoint, err := ParseResult(data)
			if err != nil {
				t.Fatal(err)
			}
			resumed := NewResult([]string{"logs"})
			resumed.ReuseSuccesses(checkpoint)
			if !reflect.DeepEqual(resumed.Meta, r.Meta) {
				t.Fatalf("metadata changed on resume: %v", resumed.Meta)
			}
			resumed.Meta["hostname"] = "changed"
			if checkpoint.Meta["hostname"] != "upstream-1" {
				t.Fatal("resuming aliased the checkpoint metadata")
			}
			resumed.Meta["upstream"].(calibrationmeta.Metadata)["processor"] = "changed"
			if checkpoint.Meta["upstream"].(calibrationmeta.Metadata)["processor"] != "Upstream CPU" {
				t.Fatal("resuming aliased nested machine metadata")
			}
		})
	}
}

func TestResumeRetainsOnlyReusedProfileMeasurements(t *testing.T) {
	previous := successfulResult()
	previous.setMedianEPS("logs", LegacyTCP, 1000)
	previous.setMedianEPS("logs", ConfirmedTCP, 900)
	previous.setMedianEPS("other", LegacyTCP, 800)
	previous.SetFailed("logs", ConfirmedTCP, "failure")
	if _, ok := previous.Meta["confirmedTcpMedianEPS.logs"]; ok {
		t.Fatal("failed profile retained a stale measurement")
	}
	resumed := NewResult([]string{"logs"})
	resumed.ReuseSuccesses(previous)
	if got := resumed.Meta["legacyTcpMedianEPS.logs"]; got != "1000.00" {
		t.Fatalf("reused measurement = %v", got)
	}
	if _, ok := resumed.Meta["confirmedTcpMedianEPS.logs"]; ok {
		t.Fatal("failed profile retained a measurement")
	}
	if _, ok := resumed.Meta["legacyTcpMedianEPS.other"]; ok {
		t.Fatal("unselected topic retained a measurement")
	}
	resumed.SetSuccess("logs", LegacyTCP, map[string]int64{"batchSize": 64})
	if _, ok := resumed.Meta["legacyTcpMedianEPS.logs"]; ok {
		t.Fatal("replaced profile retained a stale measurement")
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

func TestParseResultAndReuseSelectedSuccesses(t *testing.T) {
	previous := successfulResult()
	previous.SetFailed("logs", UDP, "UDP loss")
	data, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseResult(data)
	if err != nil {
		t.Fatal(err)
	}
	res := NewResult([]string{"logs", "new"})
	res.ReuseSuccesses(parsed)
	if res.Profile("logs", LegacyTCP).Status != StatusSucceeded ||
		res.Profile("logs", ConfirmedTCP).Status != StatusSucceeded ||
		res.Profile("logs", UDP).Status != StatusSkipped ||
		res.Profile("new", LegacyTCP).Status != StatusSkipped {
		t.Fatalf("resumed result = %+v", res.profiles)
	}
	res.SetSuccess("logs", LegacyTCP, map[string]int64{"batchSize": 32})
	if parsed.Profile("logs", LegacyTCP).Values["batchSize"] != 128 {
		t.Fatal("resuming mutated the checkpoint")
	}
}

func TestParseResultRejectsInvalidCheckpoint(t *testing.T) {
	for _, data := range []string{
		`{"schemaVersion":1,"legacyTcp":null,"confirmedTcp":null,"udp":null}`,
		`{"schemaVersion":2,"topics":{"logs":{"legacyTcp":{"status":"success","values":{"batchSize":128}}}}}`,
		`{"schemaVersion":2,"schemaVersion":2,"topics":{}}`,
		`not json`,
	} {
		if _, err := ParseResult([]byte(data)); err == nil {
			t.Fatalf("accepted invalid checkpoint: %s", data)
		}
	}
}
