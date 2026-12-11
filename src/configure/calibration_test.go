package configure

import (
	"strings"
	"testing"
)

const calibrationV1 = `{"schemaVersion":1,
 "legacyTcp":{"kafkaChannelBufferSize":32,"batchSize":128},
 "confirmedTcp":{"kafkaChannelBufferSize":128,"batchSize":512,"tcpAckMode":32,"tcpAckMaxInFlight":1024},
 "udp":{"datagramsPerSecond":40000,"bytesPerSecond":48000000,"burstDatagrams":32,"numWorkers":10}}`

const calibrationV2 = `{"schemaVersion":2,"topics":{
 "logs":{"legacyTcp":{"status":"success","values":{"kafkaChannelBufferSize":4,"batchSize":32}},
         "confirmedTcp":{"status":"failed","reason":"timeout"},
         "udp":{"status":"success","values":{"datagramsPerSecond":12000,"bytesPerSecond":1000000,"burstDatagrams":16,"numWorkers":2}}},
 "metrics":{"legacyTcp":{"status":"skipped","reason":"not selected"},
         "confirmedTcp":{"status":"success","values":{"kafkaChannelBufferSize":512,"batchSize":32,"tcpAckMode":128,"tcpAckMaxInFlight":256}},
         "udp":{"status":"skipped","reason":"not selected"}}}}`

func TestCalibrationMetadata(t *testing.T) {
	for name, document := range map[string]string{"version1": calibrationV1, "version2": calibrationV2} {
		t.Run(name, func(t *testing.T) {
			testCalibrationMetadata(t, document)
		})
	}
}

func testCalibrationMetadata(t *testing.T, document string) {
	t.Helper()
	withMeta := func(meta string) []byte {
		return []byte(strings.Replace(document, `{`, `{"meta":`+meta+`,`, 1))
	}
	c, err := ParseCalibration(withMeta(`{"created":"2026-12-11T10:33:43Z","hostname":"upstream-1","ip":"192.0.2.10","id":"measured-elsewhere","note":"lab"}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Meta["hostname"] != "upstream-1" || c.Meta["note"] != "lab" {
		t.Fatalf("metadata = %v", c.Meta)
	}
	v := defaults(t)
	if _, err := c.Apply(c.TopicNames()[0], v); err != nil {
		t.Fatal(err)
	}
	expected := "12000"
	if c.SchemaVersion == 1 {
		expected = "40000"
	}
	if v["upstream"]["id"] != "upstream-1" || v["upstream"]["udpPacingDatagramsPerSecond"] != expected {
		t.Fatal("informational metadata changed imported settings")
	}
	for _, meta := range []string{
		`null`, `[]`, `"host"`, `{"hostname":1}`, `{"hostname":null}`, `{"hostname":"a","hostname":"b"}`,
		`{"upstream":null}`, `{"downstream":"host"}`, `{"upstream":{"cores":0}}`,
		`{"upstream":{"cores":true}}`, `{"downstream":{"cores":2.5}}`,
		`{"upstream":{"ramBytes":"64GB"}}`, `{"downstream":{"RAM":64}}`,
		`{"upstream":{"processor":null}}`, `{"upstream":{"cores":8,"cores":16}}`,
	} {
		if _, err := ParseCalibration(withMeta(meta)); err == nil {
			t.Errorf("accepted invalid metadata %s", meta)
		}
	}
	nested, err := ParseCalibration(withMeta(`{"UTC":"2026-12-11T10:33:43Z","upstream":{"processor":"Sender CPU","RAM":"64.00 GiB","ramBytes":68719476736,"cores":20},"downstream":{"processor":"Receiver CPU","cores":8}}`))
	if err != nil {
		t.Fatal(err)
	}
	if nested.Meta["UTC"] != "2026-12-11T10:33:43Z" {
		t.Fatalf("missing grouped metadata: %v", nested.Meta)
	}
	imported := defaults(t)
	if _, err := nested.Apply(nested.TopicNames()[0], imported); err != nil ||
		imported["upstream"]["udpPacingDatagramsPerSecond"] != expected {
		t.Fatalf("grouped metadata changed tuning: %v, %v", imported, err)
	}
}

func TestParseCalibrationV1(t *testing.T) {
	c, err := ParseCalibration([]byte(calibrationV1))
	if err != nil {
		t.Fatal(err)
	}
	if c.SchemaVersion != 1 || len(c.TopicNames()) != 1 {
		t.Fatalf("calibration = %+v", c)
	}
	v := defaults(t)
	warnings, err := c.Apply(c.TopicNames()[0], v)
	if err != nil {
		t.Fatal(err)
	}
	// UDP transport: UDP pacing to upstream, workers to downstream, and the
	// legacy Kafka profile for the shared Kafka settings.
	want := map[Ref]string{
		{"upstream", "udpPacingDatagramsPerSecond"}: "40000",
		{"upstream", "udpPacingBytesPerSecond"}:     "48000000",
		{"upstream", "udpPacingBurstDatagrams"}:     "32",
		{"downstream", "numWorkers"}:                "10",
		{"upstream", "kafkaChannelBufferSize"}:      "32",
		{"downstream", "batchSize"}:                 "128",
	}
	for ref, value := range want {
		if got := v[ref.Component][ref.Key]; got != value {
			t.Errorf("%v = %q, want %q", ref, got, value)
		}
	}
	if len(warnings) == 0 {
		t.Error("calibration must explain that it is a starting point")
	}
}

func TestCalibrationSelectsProfileByTransportAndAckMode(t *testing.T) {
	c, err := ParseCalibration([]byte(calibrationV1))
	if err != nil {
		t.Fatal(err)
	}
	v := defaults(t)
	v["upstream"]["transport"], v["downstream"]["transport"] = "tcp", "tcp"
	v["upstream"]["tcpAckMode"], v["downstream"]["tcpAckMode"] = "32", "32"
	if _, err := c.Apply("", v); err != nil {
		t.Fatal(err)
	}
	if v["upstream"]["kafkaChannelBufferSize"] != "128" || v["downstream"]["batchSize"] != "512" ||
		v["upstream"]["tcpAckMaxInFlight"] != "1024" || v["downstream"]["tcpAckMaxInFlight"] != "1024" {
		t.Fatalf("confirmed profile not applied: %v %v", v["upstream"]["kafkaChannelBufferSize"], v["downstream"]["batchSize"])
	}
	if v["upstream"]["udpPacingDatagramsPerSecond"] != "0" {
		t.Fatal("UDP pacing must not be applied to TCP")
	}

	// A different positive ACK mode keeps the user's mode and warns.
	v = defaults(t)
	v["upstream"]["transport"], v["downstream"]["transport"] = "tcp", "tcp"
	v["upstream"]["tcpAckMode"], v["downstream"]["tcpAckMode"] = "64", "64"
	warnings, err := c.Apply("", v)
	if err != nil {
		t.Fatal(err)
	}
	if v["upstream"]["tcpAckMode"] != "64" || !strings.Contains(strings.Join(warnings, " "), "tcpAckMode") {
		t.Fatalf("mode changed or no warning: %v", warnings)
	}
}

func TestCalibrationV2PartialAndTopics(t *testing.T) {
	c, err := ParseCalibration([]byte(calibrationV2))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.TopicNames(), ","); got != "logs,metrics" {
		t.Fatalf("topics = %s", got)
	}
	v := defaults(t)
	v["upstream"]["transport"], v["downstream"]["transport"] = "tcp", "tcp"
	v["upstream"]["tcpAckMode"], v["downstream"]["tcpAckMode"] = "128", "128"
	warnings, err := c.Apply("logs", v)
	if err != nil {
		t.Fatal(err)
	}
	if v["upstream"]["kafkaChannelBufferSize"] != "4" || !strings.Contains(strings.Join(warnings, " "), "confirmedTcp") {
		t.Fatalf("missing profile must warn and keep values: %v", warnings)
	}
	if _, err := c.Apply("metrics", v); err != nil {
		t.Fatal(err)
	}
	if v["upstream"]["kafkaChannelBufferSize"] != "512" {
		t.Fatal("confirmed profile from metrics not applied")
	}
	if _, err := c.Apply("nope", v); err == nil {
		t.Fatal("unknown topic accepted")
	}
}

func TestCalibrationUDPNull(t *testing.T) {
	c, err := ParseCalibration([]byte(`{"schemaVersion":1,"legacyTcp":{"kafkaChannelBufferSize":8,"batchSize":64},
	 "confirmedTcp":{"kafkaChannelBufferSize":8,"batchSize":64,"tcpAckMode":32,"tcpAckMaxInFlight":256},"udp":null}`))
	if err != nil {
		t.Fatal(err)
	}
	v := defaults(t)
	warnings, err := c.Apply("", v)
	if err != nil {
		t.Fatal(err)
	}
	if v["upstream"]["kafkaChannelBufferSize"] != "8" || !strings.Contains(strings.Join(warnings, " "), "UDP") {
		t.Fatalf("udp null: %v", warnings)
	}
}

func TestParseCalibrationRejectsInvalid(t *testing.T) {
	for name, data := range map[string]string{
		"unknown key":     `{"schemaVersion":1,"legacyTcp":{"kafkaChannelBufferSize":8,"batchSize":64,"x":1},"confirmedTcp":{"kafkaChannelBufferSize":8,"batchSize":64,"tcpAckMode":32,"tcpAckMaxInFlight":256},"udp":null}`,
		"duplicate key":   `{"schemaVersion":1,"schemaVersion":1,"legacyTcp":{"kafkaChannelBufferSize":8,"batchSize":64},"confirmedTcp":{"kafkaChannelBufferSize":8,"batchSize":64,"tcpAckMode":32,"tcpAckMaxInFlight":256},"udp":null}`,
		"out of range":    `{"schemaVersion":1,"legacyTcp":{"kafkaChannelBufferSize":0,"batchSize":64},"confirmedTcp":{"kafkaChannelBufferSize":8,"batchSize":64,"tcpAckMode":32,"tcpAckMaxInFlight":256},"udp":null}`,
		"missing field":   `{"schemaVersion":1,"legacyTcp":{"kafkaChannelBufferSize":8},"confirmedTcp":{"kafkaChannelBufferSize":8,"batchSize":64,"tcpAckMode":32,"tcpAckMaxInFlight":256},"udp":null}`,
		"version":         `{"schemaVersion":3}`,
		"bad status":      `{"schemaVersion":2,"topics":{"a":{"legacyTcp":{"status":"maybe"},"confirmedTcp":{"status":"skipped","reason":"x"},"udp":{"status":"skipped","reason":"x"}}}}`,
		"missing reason":  `{"schemaVersion":2,"topics":{"a":{"legacyTcp":{"status":"failed"},"confirmedTcp":{"status":"skipped","reason":"x"},"udp":{"status":"skipped","reason":"x"}}}}`,
		"missing profile": `{"schemaVersion":2,"topics":{"a":{"legacyTcp":{"status":"skipped","reason":"x"},"udp":{"status":"skipped","reason":"x"}}}}`,
		"no topics":       `{"schemaVersion":2,"topics":{}}`,
		"trailing data":   `{"schemaVersion":2,"topics":{}} {}`,
	} {
		if _, err := ParseCalibration([]byte(data)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestFailedCalibrationDiagnosticsAreNotApplied(t *testing.T) {
	for _, profile := range []string{"confirmedTcp", "udp"} {
		t.Run(profile, func(t *testing.T) {
			values := `{"kafkaChannelBufferSize":512,"batchSize":512,"tcpAckMode":128,"tcpAckMaxInFlight":512}`
			original := `"confirmedTcp":{"status":"failed","reason":"timeout"}`
			if profile == "udp" {
				values = `{"datagramsPerSecond":2400,"bytesPerSecond":3360000,"burstDatagrams":32,"numWorkers":2}`
				original = `"udp":{"status":"success","values":{"datagramsPerSecond":12000,"bytesPerSecond":1000000,"burstDatagrams":16,"numWorkers":2}}`
			}
			diagnostic := `"` + profile + `":{"status":"failed","reason":"missing records","events":{"sent":100000,"failed":1,"percent":0.001},"values":` + values + `}`
			c, err := ParseCalibration([]byte(strings.Replace(calibrationV2, original, diagnostic, 1)))
			if err != nil {
				t.Fatal(err)
			}
			v := defaults(t)
			if profile == "confirmedTcp" {
				v["upstream"]["transport"], v["downstream"]["transport"] = "tcp", "tcp"
				v["upstream"]["tcpAckMode"], v["downstream"]["tcpAckMode"] = "128", "128"
			}
			before := v["upstream"]["udpPacingDatagramsPerSecond"]
			if profile == "confirmedTcp" {
				before = v["downstream"]["batchSize"]
			}
			warnings, err := c.Apply("logs", v)
			if err != nil || !strings.Contains(strings.Join(warnings, " "), "failed") {
				t.Fatalf("failed profile did not warn: %v, %v", warnings, err)
			}
			after := v["upstream"]["udpPacingDatagramsPerSecond"]
			if profile == "confirmedTcp" {
				after = v["downstream"]["batchSize"]
			}
			if before != after {
				t.Fatal("unvalidated best-run settings were applied")
			}
		})
	}
}

func TestCalibrationRejectsInvalidDiagnosticCounts(t *testing.T) {
	values := `,"values":{"kafkaChannelBufferSize":32,"batchSize":128,"tcpAckMode":128,"tcpAckMaxInFlight":512}`
	for _, events := range []string{
		`null`, `{}`, `{"sent":10}`, `{"failed":1}`, `{"sent":null,"failed":0,"percent":0}`,
		`{"sent":10,"failed":null,"percent":0}`, `{"sent":0,"failed":0,"percent":0}`,
		`{"sent":10,"failed":-1,"percent":-10}`, `{"sent":10,"failed":11,"percent":110}`,
		`{"sent":1.5,"failed":0,"percent":0}`, `{"sent":10,"failed":1,"percent":1}`,
		`{"sent":10,"failed":1,"percent":10,"unknown":0}`,
	} {
		raw := strings.Replace(calibrationV2, `"confirmedTcp":{"status":"failed","reason":"timeout"}`,
			`"confirmedTcp":{"status":"failed","reason":"timeout","events":`+events+values+`}`, 1)
		if _, err := ParseCalibration([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid events: %s", events)
		}
	}
}
