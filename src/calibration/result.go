package calibration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sitia.nu/airgap/src/configure"
	"sitia.nu/airgap/src/internal/calibrationmeta"
)

// Profile names, in the order the stages run.
const (
	LegacyTCP    = "legacyTcp"
	ConfirmedTCP = "confirmedTcp"
	UDP          = "udp"
)

// Profiles lists every profile measured for a topic.
var Profiles = []string{LegacyTCP, ConfirmedTCP, UDP}

// Profile statuses.
const (
	StatusSucceeded = "success"
	StatusFailed    = "failed"
	StatusSkipped   = "skipped"
)

// ProfileResult is the outcome of one profile for one topic.
type ProfileResult struct {
	Status string           `json:"status"`
	Reason string           `json:"reason,omitempty"`
	Values map[string]int64 `json:"values,omitempty"`
	Events *EventCounts     `json:"events,omitempty"`
}

// EventCounts describes one measured run, not totals across a profile.
// Percent is the percentage of sent logical records not verified downstream.
type EventCounts struct {
	Sent    int64   `json:"sent"`
	Failed  int64   `json:"failed"`
	Percent float64 `json:"percent"`
}

// Result holds the schema version 2 calibration outcome.
type Result struct {
	Meta     calibrationmeta.Metadata
	topics   []string
	profiles map[string]map[string]*ProfileResult
}

// NewResult starts with every profile skipped.
func NewResult(topics []string) *Result {
	r := &Result{topics: append([]string(nil), topics...), profiles: map[string]map[string]*ProfileResult{}}
	for _, t := range topics {
		r.profiles[t] = map[string]*ProfileResult{}
		for _, p := range Profiles {
			r.profiles[t][p] = &ProfileResult{Status: StatusSkipped, Reason: "not measured"}
		}
	}
	return r
}

// ParseResult reads a validated version-2 calibration result.
func ParseResult(data []byte) (*Result, error) {
	parsed, err := configure.ParseCalibration(data)
	if err != nil {
		return nil, err
	}
	if parsed.SchemaVersion != 2 {
		return nil, fmt.Errorf("resuming calibration requires schemaVersion 2")
	}
	var doc struct {
		Topics map[string]map[string]*ProfileResult `json:"topics"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	r := NewResult(parsed.TopicNames())
	r.Meta = parsed.Meta.Clone()
	r.profiles = doc.Topics
	return r, nil
}

// ReuseSuccesses copies successful profiles for this result's selected topics.
// Failed, skipped, and unrelated profiles are left for a new run.
func (r *Result) ReuseSuccesses(previous *Result) {
	if previous == nil {
		return
	}
	r.Meta = previous.Meta.Clone()
	for key := range r.Meta {
		if strings.HasPrefix(key, LegacyTCP+"MedianEPS.") || strings.HasPrefix(key, ConfirmedTCP+"MedianEPS.") {
			delete(r.Meta, key)
		}
	}
	for _, topic := range r.topics {
		for _, p := range Profiles {
			if pr := previous.Profile(topic, p); pr.Status == StatusSucceeded {
				r.SetSuccess(topic, p, pr.Values)
				if p == LegacyTCP || p == ConfirmedTCP {
					key := medianEPSKey(topic, p)
					if value, ok := previous.Meta[key]; ok {
						r.Meta[key] = value
					}
				}
			}
		}
	}
}

func medianEPSKey(topic, profile string) string {
	return profile + "MedianEPS." + topic
}

func (r *Result) clearMedianEPS(topic, profile string) {
	if profile == LegacyTCP || profile == ConfirmedTCP {
		delete(r.Meta, medianEPSKey(topic, profile))
	}
}

func (r *Result) setMedianEPS(topic, profile string, eps float64) {
	if r.Meta == nil {
		r.Meta = make(calibrationmeta.Metadata)
	}
	r.Meta[medianEPSKey(topic, profile)] = fmt.Sprintf("%.2f", eps)
}

// sanitizeReason keeps the first non-empty line, so multi-line error output
// such as process logs cannot leak into the result file.
func sanitizeReason(reason, fallback string) string {
	for _, line := range strings.Split(strings.ReplaceAll(reason, "\r", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			reason = line
			break
		}
	}
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" {
		return fallback
	}
	return reason
}

func (r *Result) profile(topic, p string) *ProfileResult {
	if r.profiles[topic] == nil {
		r.topics = append(r.topics, topic)
		r.profiles[topic] = map[string]*ProfileResult{}
	}
	pr := r.profiles[topic][p]
	if pr == nil {
		pr = &ProfileResult{}
		r.profiles[topic][p] = pr
	}
	return pr
}

// SetSuccess records the recommendations for a profile.
func (r *Result) SetSuccess(topic, p string, values map[string]int64) {
	v := make(map[string]int64, len(values))
	for k, n := range values {
		v[k] = n
	}
	*r.profile(topic, p) = ProfileResult{Status: StatusSucceeded, Values: v}
	r.clearMedianEPS(topic, p)
}

// SetFailed records a failed profile with the first line of reason.
func (r *Result) SetFailed(topic, p, reason string) {
	*r.profile(topic, p) = ProfileResult{Status: StatusFailed, Reason: sanitizeReason(reason, "failed without a reported reason")}
	r.clearMedianEPS(topic, p)
}

// SetSkipped records a profile that was not measured.
func (r *Result) SetSkipped(topic, p, reason string) {
	*r.profile(topic, p) = ProfileResult{Status: StatusSkipped, Reason: sanitizeReason(reason, "not measured")}
	r.clearMedianEPS(topic, p)
}

// Profile returns a copy of one profile's outcome.
func (r *Result) Profile(topic, p string) ProfileResult {
	pr := r.profiles[topic][p]
	if pr == nil {
		return ProfileResult{Status: StatusSkipped, Reason: "not measured"}
	}
	out := *pr
	if pr.Events != nil {
		events := *pr.Events
		out.Events = &events
	}
	if pr.Values != nil {
		out.Values = map[string]int64{}
		for k, v := range pr.Values {
			out.Values[k] = v
		}
	}
	return out
}

// Complete reports whether every profile of every topic succeeded.
func (r *Result) Complete() bool {
	if len(r.topics) == 0 {
		return false
	}
	for _, t := range r.topics {
		for _, p := range Profiles {
			if r.Profile(t, p).Status != StatusSucceeded {
				return false
			}
		}
	}
	return true
}

// Problems lists the profiles that did not succeed, for error messages.
func (r *Result) Problems() []string {
	var out []string
	for _, t := range r.topics {
		for _, p := range Profiles {
			if pr := r.Profile(t, p); pr.Status != StatusSucceeded {
				out = append(out, fmt.Sprintf("%s/%s %s: %s", t, p, pr.Status, pr.Reason))
			}
		}
	}
	return out
}

// MarshalJSON writes schema version 2.
func (r *Result) MarshalJSON() ([]byte, error) {
	topics := map[string]map[string]*ProfileResult{}
	for _, t := range r.topics {
		topics[t] = r.profiles[t]
	}
	return json.Marshal(struct {
		SchemaVersion int                                  `json:"schemaVersion"`
		Meta          calibrationmeta.Metadata             `json:"meta,omitempty"`
		Topics        map[string]map[string]*ProfileResult `json:"topics"`
	}{SchemaVersion: 2, Meta: r.Meta, Topics: topics})
}

// PartialPath is where an incomplete result is written instead of output.
func PartialPath(output string) string {
	return strings.TrimSuffix(output, ".json") + ".partial.json"
}

// Write saves a complete result to output, or an incomplete one to
// PartialPath(output), replacing the file atomically with mode 0600.
func (r *Result) Write(output string) (string, error) {
	path := output
	if !r.Complete() {
		path = PartialPath(output)
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".calibration-*.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(name, path); err != nil {
		return "", err
	}
	return path, nil
}
