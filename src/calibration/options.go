// Package calibration measures Kafka and UDP throughput for an air-gap
// installation and recommends tuning values for the configuration utility.
package calibration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// KafkaOptions controls the legacy and confirmed TCP Kafka stages.
type KafkaOptions struct {
	PollSizes         []int
	BatchSizes        []int
	AckModes          []int
	AckWindows        []int
	Repetitions       int
	WarmupSeconds     int
	DurationSeconds   int
	DrainSeconds      int
	MaxBacklogRecords int
	NearBestPercent   int
	LegacyPriority    []string
	ConfirmedPriority []string
	PayloadMinBytes   int
	PayloadMaxBytes   int
}

// UDPOptions controls the UDP rate and worker sweeps.
type UDPOptions struct {
	Rates               []int
	DurationSeconds     int
	DrainSeconds        int
	BurstDatagrams      int
	WorkerCounts        []int
	InitialWorkers      int
	SafetyMarginPercent int
	WorkerTiePreference string
	FrameBytes          int
	PayloadMinBytes     int
	PayloadMaxBytes     int
}

// ControlOptions are local to each side and never shared.
type ControlOptions struct {
	Port                      int
	FirstClientTimeoutSeconds int
	ConnectTimeoutSeconds     int
	ReconnectTimeoutSeconds   int
	ListenAddress             string
	HelperAddress             string
}

// Options are the calibration test values read from a JSON options file.
type Options struct {
	Topics                     []string
	Kafka                      KafkaOptions
	UDP                        UDPOptions
	Control                    ControlOptions
	RebalanceRetries           int
	TrialStartupTimeoutSeconds int

	explicit map[string]bool
}

const (
	minPayloadBytes = 128
	maxPayloadBytes = 900000
)

var (
	legacyFields    = []string{"kafkaChannelBufferSize", "batchSize"}
	confirmedFields = []string{"kafkaChannelBufferSize", "batchSize", "tcpAckMaxInFlight", "tcpAckMode"}
)

// DefaultOptions returns the documented calibration defaults.
func DefaultOptions() Options {
	return Options{
		Kafka: KafkaOptions{
			PollSizes:         []int{4, 32, 128, 512},
			BatchSizes:        []int{32, 128, 512},
			AckModes:          []int{32, 128},
			AckWindows:        []int{256, 512, 1024, 4096},
			Repetitions:       2,
			WarmupSeconds:     3,
			DurationSeconds:   10,
			DrainSeconds:      30,
			MaxBacklogRecords: 50000,
			NearBestPercent:   5,
			LegacyPriority:    append([]string(nil), legacyFields...),
			ConfirmedPriority: append([]string(nil), confirmedFields...),
			PayloadMinBytes:   400,
			PayloadMaxBytes:   1600,
		},
		UDP: UDPOptions{
			Rates:               []int{12000, 24000, 40000, 60000, 85000},
			DurationSeconds:     10,
			DrainSeconds:        3,
			BurstDatagrams:      32,
			WorkerCounts:        []int{2, 10, 20},
			InitialWorkers:      10,
			SafetyMarginPercent: 20,
			WorkerTiePreference: "fewer",
			FrameBytes:          1400,
			PayloadMinBytes:     400,
			PayloadMaxBytes:     1600,
		},
		Control: ControlOptions{
			Port:                      1236,
			FirstClientTimeoutSeconds: 300,
			ConnectTimeoutSeconds:     300,
			ReconnectTimeoutSeconds:   300,
		},
		RebalanceRetries:           3,
		TrialStartupTimeoutSeconds: 60,
	}
}

type optionField struct {
	path  string
	value func(*Options) any // pointer to the field
	check func(*Options) error
}

func increasing(path string, list []int, lo, hi int) error {
	if len(list) == 0 {
		return fmt.Errorf("%s: must not be empty", path)
	}
	for i, v := range list {
		if v < lo || v > hi {
			return fmt.Errorf("%s: %d is outside %d..%d", path, v, lo, hi)
		}
		if i > 0 && v <= list[i-1] {
			return fmt.Errorf("%s: values must be strictly increasing", path)
		}
	}
	return nil
}

func permutation(path string, got, want []string) error {
	if len(got) != len(want) {
		return fmt.Errorf("%s: must list each of %s once", path, strings.Join(want, ", "))
	}
	seen := map[string]bool{}
	for _, g := range got {
		ok := false
		for _, w := range want {
			ok = ok || g == w
		}
		if !ok || seen[g] {
			return fmt.Errorf("%s: must list each of %s once", path, strings.Join(want, ", "))
		}
		seen[g] = true
	}
	return nil
}

func ranged(path string, v, lo, hi int) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s: %d is outside %d..%d", path, v, lo, hi)
	}
	return nil
}

func intField(path string, p func(*Options) *int, lo, hi int) optionField {
	return optionField{path, func(o *Options) any { return p(o) },
		func(o *Options) error { return ranged(path, *p(o), lo, hi) }}
}

func listField(path string, p func(*Options) *[]int, lo, hi int) optionField {
	return optionField{path, func(o *Options) any { return p(o) },
		func(o *Options) error { return increasing(path, *p(o), lo, hi) }}
}

var optionFields = []optionField{
	{"topics", func(o *Options) any { return &o.Topics }, func(o *Options) error {
		seen := map[string]bool{}
		for _, t := range o.Topics {
			if strings.TrimSpace(t) == "" || strings.ContainsAny(t, ",\r\n\t =") {
				return fmt.Errorf("topics: invalid topic name %q", t)
			}
			if seen[t] {
				return fmt.Errorf("topics: %q is listed twice", t)
			}
			seen[t] = true
		}
		return nil
	}},
	listField("kafka.pollSizes", func(o *Options) *[]int { return &o.Kafka.PollSizes }, 1, 1000000),
	listField("kafka.batchSizes", func(o *Options) *[]int { return &o.Kafka.BatchSizes }, 1, 512),
	listField("kafka.ackModes", func(o *Options) *[]int { return &o.Kafka.AckModes }, 1, 65535),
	listField("kafka.ackWindows", func(o *Options) *[]int { return &o.Kafka.AckWindows }, 1, 65535),
	intField("kafka.repetitions", func(o *Options) *int { return &o.Kafka.Repetitions }, 1, 100),
	intField("kafka.warmupSeconds", func(o *Options) *int { return &o.Kafka.WarmupSeconds }, 0, 3600),
	intField("kafka.durationSeconds", func(o *Options) *int { return &o.Kafka.DurationSeconds }, 1, 3600),
	intField("kafka.drainSeconds", func(o *Options) *int { return &o.Kafka.DrainSeconds }, 1, 3600),
	intField("kafka.maxBacklogRecords", func(o *Options) *int { return &o.Kafka.MaxBacklogRecords }, 1, 10000000),
	intField("kafka.nearBestPercent", func(o *Options) *int { return &o.Kafka.NearBestPercent }, 0, 100),
	{"kafka.legacyPriority", func(o *Options) any { return &o.Kafka.LegacyPriority },
		func(o *Options) error {
			return permutation("kafka.legacyPriority", o.Kafka.LegacyPriority, legacyFields)
		}},
	{"kafka.confirmedPriority", func(o *Options) any { return &o.Kafka.ConfirmedPriority },
		func(o *Options) error {
			return permutation("kafka.confirmedPriority", o.Kafka.ConfirmedPriority, confirmedFields)
		}},
	intField("kafka.payloadMinBytes", func(o *Options) *int { return &o.Kafka.PayloadMinBytes }, minPayloadBytes, maxPayloadBytes),
	intField("kafka.payloadMaxBytes", func(o *Options) *int { return &o.Kafka.PayloadMaxBytes }, minPayloadBytes, maxPayloadBytes),
	listField("udp.rates", func(o *Options) *[]int { return &o.UDP.Rates }, 1, 10000000),
	intField("udp.durationSeconds", func(o *Options) *int { return &o.UDP.DurationSeconds }, 1, 3600),
	intField("udp.drainSeconds", func(o *Options) *int { return &o.UDP.DrainSeconds }, 1, 3600),
	intField("udp.burstDatagrams", func(o *Options) *int { return &o.UDP.BurstDatagrams }, 1, 65535),
	listField("udp.workerCounts", func(o *Options) *[]int { return &o.UDP.WorkerCounts }, 1, 1024),
	intField("udp.initialWorkers", func(o *Options) *int { return &o.UDP.InitialWorkers }, 1, 1024),
	intField("udp.safetyMarginPercent", func(o *Options) *int { return &o.UDP.SafetyMarginPercent }, 0, 99),
	{"udp.workerTiePreference", func(o *Options) any { return &o.UDP.WorkerTiePreference }, func(o *Options) error {
		if p := o.UDP.WorkerTiePreference; p != "fewer" && p != "more" {
			return fmt.Errorf("udp.workerTiePreference: %q must be fewer or more", p)
		}
		return nil
	}},
	intField("udp.frameBytes", func(o *Options) *int { return &o.UDP.FrameBytes }, 512, 65507),
	intField("udp.payloadMinBytes", func(o *Options) *int { return &o.UDP.PayloadMinBytes }, minPayloadBytes, maxPayloadBytes),
	intField("udp.payloadMaxBytes", func(o *Options) *int { return &o.UDP.PayloadMaxBytes }, minPayloadBytes, maxPayloadBytes),
	intField("control.port", func(o *Options) *int { return &o.Control.Port }, 1, 65535),
	intField("control.firstClientTimeoutSeconds", func(o *Options) *int { return &o.Control.FirstClientTimeoutSeconds }, 1, 86400),
	intField("control.connectTimeoutSeconds", func(o *Options) *int { return &o.Control.ConnectTimeoutSeconds }, 1, 86400),
	intField("control.reconnectTimeoutSeconds", func(o *Options) *int { return &o.Control.ReconnectTimeoutSeconds }, 1, 86400),
	{"control.listenAddress", func(o *Options) any { return &o.Control.ListenAddress }, func(o *Options) error {
		return checkAddress("control.listenAddress", o.Control.ListenAddress)
	}},
	{"control.helperAddress", func(o *Options) any { return &o.Control.HelperAddress }, func(o *Options) error {
		return checkAddress("control.helperAddress", o.Control.HelperAddress)
	}},
	intField("rebalanceRetries", func(o *Options) *int { return &o.RebalanceRetries }, 0, 100),
	intField("trialStartupTimeoutSeconds", func(o *Options) *int { return &o.TrialStartupTimeoutSeconds }, 1, 3600),
}

func checkAddress(path, v string) error {
	if strings.ContainsAny(v, " \t\r\n/") || strings.Contains(v, "]:") || (strings.Count(v, ":") == 1) {
		return fmt.Errorf("%s: %q must be a host name or IP address without a port", path, v)
	}
	return nil
}

func fieldByPath(path string) (optionField, bool) {
	for _, f := range optionFields {
		if f.path == path {
			return f, true
		}
	}
	return optionField{}, false
}

// Validate checks every option and the relationships between them.
func (o Options) Validate() error {
	for _, f := range optionFields {
		if err := f.check(&o); err != nil {
			return err
		}
	}
	if o.Kafka.PayloadMinBytes > o.Kafka.PayloadMaxBytes {
		return errors.New("kafka.payloadMinBytes must not exceed kafka.payloadMaxBytes")
	}
	if o.UDP.PayloadMinBytes > o.UDP.PayloadMaxBytes {
		return errors.New("udp.payloadMinBytes must not exceed udp.payloadMaxBytes")
	}
	return nil
}

// Explicit lists the options set in the options file, as sorted dotted paths.
func (o Options) Explicit() []string {
	out := make([]string, 0, len(o.explicit))
	for k := range o.explicit {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Shared returns the explicitly set options that both sides must agree on.
// Control options are local to each side and are not included.
func (o Options) Shared() map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, path := range o.Explicit() {
		if strings.HasPrefix(path, "control.") {
			continue
		}
		f, _ := fieldByPath(path)
		data, err := json.Marshal(f.value(&o))
		if err == nil {
			out[path] = data
		}
	}
	return out
}

func (o Options) clone() Options {
	c := o
	c.Topics = append([]string(nil), o.Topics...)
	c.Kafka.PollSizes = append([]int(nil), o.Kafka.PollSizes...)
	c.Kafka.BatchSizes = append([]int(nil), o.Kafka.BatchSizes...)
	c.Kafka.AckModes = append([]int(nil), o.Kafka.AckModes...)
	c.Kafka.AckWindows = append([]int(nil), o.Kafka.AckWindows...)
	c.Kafka.LegacyPriority = append([]string(nil), o.Kafka.LegacyPriority...)
	c.Kafka.ConfirmedPriority = append([]string(nil), o.Kafka.ConfirmedPriority...)
	c.UDP.Rates = append([]int(nil), o.UDP.Rates...)
	c.UDP.WorkerCounts = append([]int(nil), o.UDP.WorkerCounts...)
	c.explicit = map[string]bool{}
	for k, v := range o.explicit {
		c.explicit[k] = v
	}
	return c
}

// decodeValue stores a JSON value into the option pointed to by target.
// Integers must be written as whole JSON numbers.
func decodeValue(path string, raw json.RawMessage, target any) error {
	raw = bytes.TrimSpace(raw)
	bad := func(kind string) error { return fmt.Errorf("%s: must be %s", path, kind) }
	switch t := target.(type) {
	case *int:
		n, err := wholeNumber(raw)
		if err != nil {
			return bad("an integer")
		}
		*t = n
	case *[]int:
		var items []json.RawMessage
		if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
			return bad("a list of integers")
		}
		out := make([]int, 0, len(items))
		for _, item := range items {
			n, err := wholeNumber(bytes.TrimSpace(item))
			if err != nil {
				return bad("a list of integers")
			}
			out = append(out, n)
		}
		*t = out
	case *string:
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, t) != nil {
			return bad("a string")
		}
	case *[]string:
		var out []string
		if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &out) != nil {
			return bad("a list of strings")
		}
		if out == nil {
			out = []string{}
		}
		*t = out
	default:
		return fmt.Errorf("%s: unsupported option type", path)
	}
	return nil
}

func wholeNumber(raw []byte) (int, error) {
	if len(raw) == 0 || !(raw[0] == '-' || (raw[0] >= '0' && raw[0] <= '9')) {
		return 0, errors.New("not a number")
	}
	n, err := strconv.ParseInt(string(raw), 10, 32)
	return int(n), err
}

// checkJSON rejects duplicate object keys and trailing data.
func checkJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var walk func(path string) error
	walk = func(path string) error {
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
				name := k
				if path != "" {
					name = path + "." + k
				}
				if seen[k] {
					return fmt.Errorf("duplicate option %s", name)
				}
				seen[k] = true
				if err := walk(name); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(path); err != nil {
					return err
				}
			}
		}
		_, err = dec.Token()
		return err
	}
	if err := walk(""); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON document")
	}
	return nil
}

func objectMembers(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	var m map[string]json.RawMessage
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	return m, true
}

// ParseOptions reads a JSON options file. Omitted options keep their
// defaults; unknown options and invalid values are rejected.
func ParseOptions(data []byte) (Options, error) {
	o := DefaultOptions()
	o.explicit = map[string]bool{}
	if err := checkJSON(data); err != nil {
		return o, fmt.Errorf("calibration options: %w", err)
	}
	root, ok := objectMembers(data)
	if !ok {
		return o, errors.New("calibration options: the document must be a JSON object")
	}
	values := map[string]json.RawMessage{}
	for key, raw := range root {
		switch key {
		case "kafka", "udp", "control":
			members, ok := objectMembers(raw)
			if !ok {
				return o, fmt.Errorf("calibration options: %s must be an object", key)
			}
			for k, v := range members {
				values[key+"."+k] = v
			}
		default:
			values[key] = raw
		}
	}
	for _, path := range sortedKeys(values) {
		f, ok := fieldByPath(path)
		if !ok {
			return o, fmt.Errorf("calibration options: unknown option %s", path)
		}
		if err := decodeValue(path, values[path], f.value(&o)); err != nil {
			return o, fmt.Errorf("calibration options: %w", err)
		}
		o.explicit[path] = true
	}
	if err := o.Validate(); err != nil {
		return o, fmt.Errorf("calibration options: %w", err)
	}
	return o, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// MergeOptions combines local options with the other side's shared options.
// An option set explicitly on both sides must have the same value.
func MergeOptions(local Options, remote map[string]json.RawMessage) (Options, error) {
	merged := local.clone()
	for _, path := range sortedKeys(remote) {
		f, ok := fieldByPath(path)
		if !ok {
			return local, fmt.Errorf("calibration options: the other side sent unknown option %s", path)
		}
		if strings.HasPrefix(path, "control.") {
			return local, fmt.Errorf("calibration options: %s is local to each side and cannot be shared", path)
		}
		value := reflect.New(reflect.TypeOf(f.value(&merged)).Elem())
		if err := decodeValue(path, remote[path], value.Interface()); err != nil {
			return local, fmt.Errorf("calibration options from the other side: %w", err)
		}
		current := reflect.ValueOf(f.value(&merged)).Elem()
		if local.explicit[path] && !reflect.DeepEqual(current.Interface(), value.Elem().Interface()) {
			return local, fmt.Errorf("calibration options conflict: %s is %s on this side and %s on the other side",
				path, compactJSON(f.value(&merged)), compactJSON(value.Interface()))
		}
		current.Set(value.Elem())
		merged.explicit[path] = true
	}
	if err := merged.Validate(); err != nil {
		return local, fmt.Errorf("calibration options after merging both sides: %w", err)
	}
	return merged, nil
}

func compactJSON(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

// ResolveTopics chooses the topics to calibrate from the configured topic
// list or topic pattern.
func (o Options) ResolveTopics(configured []string, pattern *regexp.Regexp) ([]string, error) {
	if pattern != nil {
		if len(o.Topics) == 0 {
			return nil, errors.New("calibration options: topics must list the topics to calibrate when upstream uses a topic pattern")
		}
		for _, t := range o.Topics {
			if !pattern.MatchString(t) {
				return nil, fmt.Errorf("calibration options: topic %q does not match the configured topic pattern", t)
			}
		}
		return append([]string(nil), o.Topics...), nil
	}
	if len(o.Topics) == 0 {
		if len(configured) != 1 {
			return nil, fmt.Errorf("calibration options: %d topics are configured; topics must select the ones to calibrate", len(configured))
		}
		return append([]string(nil), configured...), nil
	}
	for _, t := range o.Topics {
		found := false
		for _, c := range configured {
			found = found || c == t
		}
		if !found {
			return nil, fmt.Errorf("calibration options: topic %q is not configured", t)
		}
	}
	return append([]string(nil), o.Topics...), nil
}
