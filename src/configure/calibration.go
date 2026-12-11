package configure

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"sitia.nu/airgap/src/internal/calibrationmeta"
)

// Calibration holds the recommendations from upstream --calibrate.
type Calibration struct {
	SchemaVersion int
	Meta          calibrationmeta.Metadata
	topics        map[string]*calibrationTopic
}

type profileName string

const (
	legacyTCP    profileName = "legacyTcp"
	confirmedTCP profileName = "confirmedTcp"
	udpProfile   profileName = "udp"
)

type profile struct {
	status string
	reason string
	values map[string]int64
}

type calibrationTopic struct {
	profiles map[profileName]*profile
}

var profileFields = map[profileName][]string{
	legacyTCP:    {"kafkaChannelBufferSize", "batchSize"},
	confirmedTCP: {"kafkaChannelBufferSize", "batchSize", "tcpAckMode", "tcpAckMaxInFlight"},
	udpProfile:   {"datagramsPerSecond", "bytesPerSecond", "burstDatagrams", "numWorkers"},
}

var profileMax = map[string]int64{"batchSize": 512, "tcpAckMode": 65535, "tcpAckMaxInFlight": 65535}

// checkDuplicateKeys walks a JSON document and rejects duplicate object keys
// and trailing data.
func checkDuplicateKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var walk func() error
	walk = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				k := key.(string)
				if seen[k] {
					return fmt.Errorf("duplicate key %q", k)
				}
				seen[k] = true
				if err := walk(); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token()
		return err
	}
	if err := walk(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected data after the JSON document")
	}
	return nil
}

func strictObject(raw json.RawMessage, allowed ...string) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, fmt.Errorf("expected an object")
	}
	for k := range m {
		found := false
		for _, a := range allowed {
			found = found || k == a
		}
		if !found {
			return nil, fmt.Errorf("unknown field %q", k)
		}
	}
	return m, nil
}

func parseProfileValues(name profileName, raw json.RawMessage) (map[string]int64, error) {
	fields := profileFields[name]
	m, err := strictObject(raw, fields...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	values := map[string]int64{}
	for _, f := range fields {
		r, ok := m[f]
		if !ok {
			return nil, fmt.Errorf("%s: missing %s", name, f)
		}
		var n int64
		if err := json.Unmarshal(r, &n); err != nil {
			return nil, fmt.Errorf("%s.%s: must be an integer", name, f)
		}
		max, limited := profileMax[f]
		if n < 1 || (limited && n > max) {
			return nil, fmt.Errorf("%s.%s: %d is out of range", name, f, n)
		}
		values[f] = n
	}
	return values, nil
}

func parseV1Profile(name profileName, raw json.RawMessage, present bool) (*profile, error) {
	if !present {
		return nil, fmt.Errorf("missing %s profile", name)
	}
	if string(bytes.TrimSpace(raw)) == "null" {
		return &profile{status: "skipped", reason: "not measured"}, nil
	}
	values, err := parseProfileValues(name, raw)
	if err != nil {
		return nil, err
	}
	return &profile{status: "success", values: values}, nil
}

func parseV2Profile(name profileName, raw json.RawMessage, present bool) (*profile, error) {
	if !present {
		return nil, fmt.Errorf("missing %s profile", name)
	}
	m, err := strictObject(raw, "status", "reason", "values", "events")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	p := &profile{}
	if err := json.Unmarshal(m["status"], &p.status); err != nil {
		return nil, fmt.Errorf("%s: invalid status", name)
	}
	if r, ok := m["reason"]; ok {
		if err := json.Unmarshal(r, &p.reason); err != nil {
			return nil, fmt.Errorf("%s: invalid reason", name)
		}
	}
	eventsRaw, hasEvents := m["events"]
	if hasEvents {
		events, err := strictObject(eventsRaw, "sent", "failed", "percent")
		if err != nil {
			return nil, fmt.Errorf("%s.events: %w", name, err)
		}
		var sent, failed *int64
		var percent *float64
		if json.Unmarshal(events["sent"], &sent) != nil || json.Unmarshal(events["failed"], &failed) != nil ||
			json.Unmarshal(events["percent"], &percent) != nil || sent == nil || failed == nil || percent == nil ||
			*sent <= 0 || *failed < 0 || *failed > *sent || *percent < 0 || *percent > 100 {
			return nil, fmt.Errorf("%s.events: sent must be positive, failed in 0..sent, and percent in 0..100", name)
		}
		expected := 100 * (float64(*failed) / float64(*sent))
		if math.Abs(*percent-expected) > math.Max(1e-12, expected*1e-9) {
			return nil, fmt.Errorf("%s.events.percent must equal 100 * failed / sent", name)
		}
		if p.status == "skipped" || (p.status == "success" && *failed != 0) {
			return nil, fmt.Errorf("%s: record counts conflict with status %q", name, p.status)
		}
	}
	switch p.status {
	case "success":
		if p.values, err = parseProfileValues(name, m["values"]); err != nil {
			return nil, err
		}
	case "failed", "skipped":
		if strings.TrimSpace(p.reason) == "" {
			return nil, fmt.Errorf("%s: a %s profile needs a reason", name, p.status)
		}
		if values, ok := m["values"]; ok {
			if p.status != "failed" || !hasEvents {
				return nil, fmt.Errorf("%s: only a measured failed profile may retain diagnostic values", name)
			}
			if p.values, err = parseProfileValues(name, values); err != nil {
				return nil, err
			}
		} else if hasEvents {
			return nil, fmt.Errorf("%s: record counts require measured values", name)
		}
	default:
		return nil, fmt.Errorf("%s: unknown status %q", name, p.status)
	}
	return p, nil
}

// ParseCalibration validates and reads a version 1 or 2 calibration file.
func ParseCalibration(data []byte) (*Calibration, error) {
	if err := checkDuplicateKeys(data); err != nil {
		return nil, fmt.Errorf("calibration file: %w", err)
	}
	var head struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, fmt.Errorf("calibration file: %w", err)
	}
	names := []profileName{legacyTCP, confirmedTCP, udpProfile}
	c := &Calibration{SchemaVersion: head.SchemaVersion, topics: map[string]*calibrationTopic{}}
	var metadata json.RawMessage
	switch head.SchemaVersion {
	case 1:
		m, err := strictObject(data, "schemaVersion", "meta", "legacyTcp", "confirmedTcp", "udp")
		if err != nil {
			return nil, fmt.Errorf("calibration file: %w", err)
		}
		metadata = m["meta"]
		t := &calibrationTopic{profiles: map[profileName]*profile{}}
		for _, n := range names {
			raw, ok := m[string(n)]
			if t.profiles[n], err = parseV1Profile(n, raw, ok); err != nil {
				return nil, fmt.Errorf("calibration file: %w", err)
			}
		}
		c.topics[""] = t
	case 2:
		m, err := strictObject(data, "schemaVersion", "meta", "topics")
		if err != nil {
			return nil, fmt.Errorf("calibration file: %w", err)
		}
		metadata = m["meta"]
		var topics map[string]json.RawMessage
		if err := json.Unmarshal(m["topics"], &topics); err != nil || len(topics) == 0 {
			return nil, errors.New("calibration file: topics must be a non-empty object")
		}
		for name, raw := range topics {
			pm, err := strictObject(raw, "legacyTcp", "confirmedTcp", "udp")
			if err != nil {
				return nil, fmt.Errorf("calibration file: topic %s: %w", name, err)
			}
			t := &calibrationTopic{profiles: map[profileName]*profile{}}
			for _, n := range names {
				r, ok := pm[string(n)]
				if t.profiles[n], err = parseV2Profile(n, r, ok); err != nil {
					return nil, fmt.Errorf("calibration file: topic %s: %w", name, err)
				}
			}
			c.topics[name] = t
		}
	default:
		return nil, fmt.Errorf("calibration file: unsupported schemaVersion %d", head.SchemaVersion)
	}
	if metadata != nil {
		var err error
		if c.Meta, err = calibrationmeta.Parse(metadata); err != nil {
			return nil, fmt.Errorf("calibration file: %w", err)
		}
	}
	return c, nil
}

// TopicNames lists the calibrated topics in byte order. Version 1 files
// have one unnamed topic.
func (c *Calibration) TopicNames() []string {
	names := make([]string, 0, len(c.topics))
	for n := range c.topics {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

const calibrationCaveat = "calibration values are a starting point for the measured workload, not a production-capacity guarantee; review them before production"

// Apply sets the tuning values recommended for topic and the configured
// transport. An empty topic selects the only topic.
func (c *Calibration) Apply(topic string, v Values) ([]string, error) {
	t, ok := c.topics[topic]
	if !ok && topic == "" && len(c.topics) == 1 {
		t, ok = c.topics[c.TopicNames()[0]], true
	}
	if !ok {
		return nil, fmt.Errorf("calibration has no topic %q (available: %s)", topic, strings.Join(c.TopicNames(), ", "))
	}
	warnings := []string{calibrationCaveat}
	unavailable := func(n profileName, label string) {
		p := t.profiles[n]
		warnings = append(warnings, fmt.Sprintf("%s calibration profile (%s) is %s: %s; keeping current values",
			label, n, p.status, p.reason))
	}
	set := func(component, key string, n int64) { v[component][key] = strconv.FormatInt(n, 10) }
	kafka := func(p *profile) {
		set("upstream", "kafkaChannelBufferSize", p.values["kafkaChannelBufferSize"])
		set("downstream", "batchSize", p.values["batchSize"])
	}

	if strings.EqualFold(v["upstream"]["transport"], "tcp") {
		mode := v["upstream"]["tcpAckMode"]
		if mode == "" || mode == "0" {
			if p := t.profiles[legacyTCP]; p.status == "success" {
				kafka(p)
			} else {
				unavailable(legacyTCP, "legacy TCP")
			}
			return warnings, nil
		}
		p := t.profiles[confirmedTCP]
		if p.status != "success" {
			unavailable(confirmedTCP, "confirmed TCP")
			return warnings, nil
		}
		if measured := strconv.FormatInt(p.values["tcpAckMode"], 10); measured != mode {
			warnings = append(warnings, fmt.Sprintf("confirmedTcp was measured with tcpAckMode=%s but tcpAckMode=%s is configured; keeping the configured mode, so the other recommendations may not fit", measured, mode))
		}
		kafka(p)
		set("upstream", "tcpAckMaxInFlight", p.values["tcpAckMaxInFlight"])
		set("downstream", "tcpAckMaxInFlight", p.values["tcpAckMaxInFlight"])
		return warnings, nil
	}

	if p := t.profiles[udpProfile]; p.status == "success" {
		set("upstream", "udpPacingDatagramsPerSecond", p.values["datagramsPerSecond"])
		set("upstream", "udpPacingBytesPerSecond", p.values["bytesPerSecond"])
		set("upstream", "udpPacingBurstDatagrams", p.values["burstDatagrams"])
		set("downstream", "numWorkers", p.values["numWorkers"])
	} else {
		unavailable(udpProfile, "UDP")
	}
	if p := t.profiles[legacyTCP]; p.status == "success" {
		kafka(p)
	} else {
		unavailable(legacyTCP, "Kafka (legacy TCP)")
	}
	return warnings, nil
}
