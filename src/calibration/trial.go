package calibration

import (
	"fmt"
	"sort"
	"strings"

	"sitia.nu/airgap/src/configure"
)

// Side selects which component a trial configuration is for.
type Side int

const (
	UpstreamSide Side = iota
	DownstreamSide
)

// dropTrialSetting reports settings left out of temporary trial
// configurations: UDP authentication (calibration traffic is unauthenticated),
// file logging, and upstream record filters that would drop synthetic records.
func dropTrialSetting(name string, side Side) bool {
	switch {
	case strings.HasPrefix(name, "udpAuth"), name == "logFileName":
		return true
	case side == UpstreamSide && (name == "deliverFilter" || strings.HasPrefix(name, "inputFilter")):
		return true
	}
	return false
}

// TrialProperties derives a temporary trial properties file from an
// installation's properties and the trial overrides. TCP trials recover TCP
// settings that the configuration utility preserved as comments.
func TrialProperties(data []byte, side Side, overrides map[string]string) ([]byte, error) {
	entries, preserved, err := configure.ParseProperties(data)
	if err != nil {
		return nil, err
	}
	for k, v := range overrides {
		if strings.ContainsAny(k, "=\r\n#! \t") || k == "" {
			return nil, fmt.Errorf("invalid trial setting name %q", k)
		}
		if err := configure.CheckPropertyValue(v); err != nil {
			return nil, fmt.Errorf("trial setting %s: %w", k, err)
		}
	}
	values := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := values[k]; !ok {
			order = append(order, k)
		}
		values[k] = v
	}
	for _, e := range entries {
		if !dropTrialSetting(e.Name, side) {
			set(e.Name, e.Value)
		}
	}
	transport := values["transport"]
	if t, ok := overrides["transport"]; ok {
		transport = t
	}
	if transport == "tcp" {
		for _, e := range preserved {
			if _, active := values[e.Name]; active || e.Value == "" || dropTrialSetting(e.Name, side) {
				continue
			}
			set(e.Name, e.Value)
		}
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		set(k, overrides[k])
	}
	var b strings.Builder
	b.WriteString("# Temporary calibration trial configuration\n")
	for _, k := range order {
		fmt.Fprintf(&b, "%s=%s\n", k, values[k])
	}
	return []byte(b.String()), nil
}

func normalizedSetting(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, "_", ""))
}

// TrialEnvironment removes environment overrides under prefix that would
// override the trial settings or that trial configurations leave out.
func TrialEnvironment(env []string, prefix string, overridden []string) []string {
	skip := map[string]bool{}
	for _, k := range overridden {
		skip[normalizedSetting(k)] = true
	}
	var out []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if setting, ok := strings.CutPrefix(name, prefix); ok {
			if strings.HasPrefix(setting, "UDP_AUTH") || setting == "LOG_FILE_NAME" ||
				setting == "DELIVER_FILTER" || strings.HasPrefix(setting, "INPUT_FILTER") ||
				skip[normalizedSetting(setting)] {
				continue
			}
		}
		out = append(out, kv)
	}
	return out
}
