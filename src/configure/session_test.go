package configure

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// script answers prompts by id; unlisted prompts accept the default. Each id
// may be answered several times, for example to test re-prompting.
type script struct {
	answers map[string][]string
	asked   []string
	limit   int
}

func (s *script) ask(id, prompt string) (string, error) {
	s.asked = append(s.asked, id)
	if s.limit > 0 && len(s.asked) > s.limit {
		return "", io.EOF
	}
	if list := s.answers[id]; len(list) > 0 {
		s.answers[id] = list[1:]
		return list[0], nil
	}
	return "", nil
}

func (s *script) count(id string) int {
	n := 0
	for _, a := range s.asked {
		if a == id {
			n++
		}
	}
	return n
}

func readValues(t *testing.T, dir string) Values {
	t.Helper()
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return loaded.Values
}

func TestSessionWritesDefaultsOnEnter(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{"upstream.topic": {"transfer"}}}
	var out bytes.Buffer
	paths, err := Run(dir, Options{}, s.ask, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(paths) != 9 || filepath.Base(paths[0]) != "upstream-1.properties" {
		t.Fatalf("paths = %v", paths)
	}
	for _, want := range []string{"shared.transport", "shared.gapTopic", "calibration.file", "upstream.id", "resend.id", "downstream.id", "create.limit", "dedup.WINDOW_SIZE"} {
		if s.count(want) != 1 {
			t.Errorf("%s asked %d times", want, s.count(want))
		}
	}
	// Shared and inactive settings are not asked per component.
	for _, never := range []string{"upstream.transport", "downstream.transport", "dedup.GAP_TOPIC", "create.topic", "upstream.tcpTLSCAFile", "upstream.udpAuthSenderDN", "downstream.numReceivers"} {
		if s.count(never) != 0 {
			t.Errorf("%s must not be asked", never)
		}
	}
	if !strings.Contains(out.String(), "calibration") {
		t.Error("missing calibration warning")
	}
	if readValues(t, dir)["upstream"]["topic"] != "transfer" {
		t.Fatal("answer not written")
	}
}

func TestSessionReloadsAndIncrementsGeneration(t *testing.T) {
	dir := t.TempDir()
	first := &script{answers: map[string][]string{"upstream.topic": {"transfer"}, "upstream.id": {"up-a"}, "shared.gapTopic": {"holes"}}}
	if _, err := Run(dir, Options{}, first.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	second := &script{answers: map[string][]string{"downstream.id": {"down-b"}}}
	var out bytes.Buffer
	paths, err := Run(dir, Options{}, second.ask, &out)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(paths[0]) != "upstream-2.properties" {
		t.Fatalf("paths = %v", paths)
	}
	if !strings.Contains(out.String(), "upstream.id [up-a]") {
		t.Fatalf("loaded value not offered as default:\n%s", out.String())
	}
	v := readValues(t, dir)
	if v["upstream"]["id"] != "up-a" || v["downstream"]["id"] != "down-b" || v["dedup"]["GAP_TOPIC"] != "holes" || v["create"]["topic"] != "holes" {
		t.Fatalf("values = %q %q %q %q", v["upstream"]["id"], v["downstream"]["id"], v["dedup"]["GAP_TOPIC"], v["create"]["topic"])
	}
	if _, err := os.Stat(filepath.Join(dir, "upstream-1.properties")); err != nil {
		t.Fatal("older generation must be kept")
	}
}

func TestSessionRepromptsInvalidInput(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{"upstream.topic": {"transfer"}, "shared.targetPort": {"99999", "4321"}}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	if s.count("shared.targetPort") != 2 || !strings.Contains(out.String(), "invalid") {
		t.Fatalf("invalid input not re-prompted:\n%s", out.String())
	}
	v := readValues(t, dir)
	if v["upstream"]["targetPort"] != "4321" || v["downstream"]["targetPort"] != "4321" || v["resend"]["targetPort"] != "4321" {
		t.Fatal("shared answer not applied to all components")
	}
}

func TestSessionAsksConditionalSettings(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{
		"upstream.topic":         {"transfer"},
		"shared.transport":       {"tcp"},
		"upstream.tcpTLSEnabled": {"true"},
	}}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	if s.count("upstream.tcpTLSCAFile") != 1 || s.count("upstream.udpPacingDatagramsPerSecond") != 0 || s.count("shared.udpAuthEnabled") != 0 {
		t.Fatalf("conditional prompts wrong: %v", s.asked)
	}
}

func TestSessionRepromptsIncompatibleSettings(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{
		"upstream.topic":           {"transfer"},
		"upstream.maxNrMessages":   {"8192"},
		"downstream.maxNrMessages": {"", "8192"},
	}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	if s.count("downstream.maxNrMessages") != 2 || !strings.Contains(out.String(), "maxNrMessages") {
		t.Fatalf("incompatible setting not re-prompted:\n%s", out.String())
	}
}

func TestSessionAbortOnEOFWritesNothing(t *testing.T) {
	dir := t.TempDir()
	s := &script{answers: map[string][]string{}, limit: 5}
	if _, err := Run(dir, Options{}, s.ask, io.Discard); !errors.Is(err, io.EOF) {
		t.Fatalf("err = %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatal("aborted session wrote files")
	}
}

func TestSessionAppliesCalibrationAndRetriesBadFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "cal.json")
	bad := filepath.Join(dir, "bad.json")
	writeFile(t, dir, "cal.json", calibrationV2)
	writeFile(t, dir, "bad.json", "{")
	s := &script{answers: map[string][]string{
		"upstream.topic":    {"transfer"},
		"calibration.file":  {bad, good},
		"calibration.topic": {"logs"},
	}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	if s.count("calibration.file") != 2 {
		t.Fatalf("bad calibration file not re-asked:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "upstream.udpPacingDatagramsPerSecond [12000]") {
		t.Fatalf("calibration not used as default:\n%s", out.String())
	}
	if readValues(t, dir)["downstream"]["numWorkers"] != "2" {
		t.Fatal("calibrated numWorkers not written")
	}
}

func TestSessionWarnsOnLoadedDisagreement(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "targetPort=1111\ntopic=transfer\n")
	writeFile(t, dir, "downstream-1.properties", "targetPort=2222\n")
	writeFile(t, dir, "create-1.properties", "topic=holes\n")
	s := &script{answers: map[string][]string{"shared.gapTopic": {"", "holes"}}}
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, s.ask, &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "shared.targetPort [1111]") || !strings.Contains(text, "targetPort") {
		t.Fatalf("upstream value must be offered with a warning:\n%s", text)
	}
	// Gap topic disagreement has no default: the user must choose.
	if s.count("shared.gapTopic") != 2 || !strings.Contains(text, "shared.gapTopic []") {
		t.Fatalf("gap topic choice not required:\n%s", text)
	}
}

func TestSessionPreservesKafkaPassthroughWithoutPrinting(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "dedup-1.env", "KAFKA_SASL_JAAS_CONFIG='very secret'\n")
	writeFile(t, dir, "upstream-1.properties", "topic=transfer\n")
	var out bytes.Buffer
	if _, err := Run(dir, Options{}, (&script{answers: map[string][]string{}}).ask, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "very secret") {
		t.Fatal("KAFKA_ value printed")
	}
	data, err := os.ReadFile(filepath.Join(dir, "dedup-2.env"))
	if err != nil || !strings.Contains(string(data), "KAFKA_SASL_JAAS_CONFIG='very secret'") {
		t.Fatalf("KAFKA_ entry not preserved: %v\n%s", err, data)
	}
}

func TestMinimalSessionRoundTrips(t *testing.T) {
	dir := t.TempDir()
	first := &script{answers: map[string][]string{"upstream.topic": {"transfer"}, "downstream.id": {"down-min"}}}
	if _, err := Run(dir, Options{Minimal: true}, first.ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	minimal := readValues(t, dir)
	data, err := os.ReadFile(filepath.Join(dir, "downstream-1.properties"))
	if err != nil {
		t.Fatal(err)
	}
	active, _, err := ParseProperties(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range active {
		if s := Find("downstream").Setting(e.Name); s != nil && s.equal(e.Value, s.Default) {
			t.Errorf("default %s=%s written in minimal mode", e.Name, e.Value)
		}
	}
	if !strings.Contains(string(data), "id=down-min") {
		t.Fatalf("non-default value missing:\n%s", data)
	}
	// A normal run on minimal files keeps every value.
	if _, err := Run(dir, Options{}, (&script{}).ask, io.Discard); err != nil {
		t.Fatal(err)
	}
	full := readValues(t, dir)
	for c, values := range minimal {
		for k, v := range values {
			if full[c][k] != v {
				t.Errorf("%s.%s: minimal %q, full %q", c, k, v, full[c][k])
			}
		}
	}
	if full["upstream"]["topic"] != "transfer" {
		t.Fatal("answer lost")
	}
}
