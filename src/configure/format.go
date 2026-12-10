package configure

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"sitia.nu/airgap/src/internal/properties"
)

// Values holds setting values by component name and key.
type Values map[string]map[string]string

// Entry is one name=value assignment read from a file.
type Entry struct {
	Name  string
	Value string
}

// preservedPrefix marks assignments kept for later runs but ignored by the
// components, such as settings for the transport not in use.
const preservedPrefix = "# airgap-configure: "

const emptyOverrides = "EMPTY_ENV_OVERRIDES"

// kafkaPassthrough is the prefix dedup converts into Kafka client settings.
const kafkaPassthrough = "KAFKA_"

var (
	envSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]*$`)
	envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// QuoteEnv quotes a value so bash and systemd EnvironmentFile read it back
// unchanged.
func QuoteEnv(v string) (string, error) {
	switch {
	case strings.ContainsAny(v, "\n\r\x00"):
		return "", fmt.Errorf("value contains a line break and cannot be written to an environment file")
	case envSafe.MatchString(v):
		return v, nil
	case !strings.Contains(v, "'"):
		return "'" + v + "'", nil
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range v {
		if strings.ContainsRune("\\\"$`", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	b.WriteByte('"')
	return b.String(), nil
}

func parseEnvValue(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	switch raw[0] {
	case '\'':
		end := strings.IndexByte(raw[1:], '\'')
		if end < 0 {
			return "", fmt.Errorf("unterminated single quote")
		}
		if rest := raw[end+2:]; rest != "" {
			return "", fmt.Errorf("unexpected text %q after quoted value", rest)
		}
		return raw[1 : end+1], nil
	case '"':
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			c := raw[i]
			switch {
			case c == '\\' && i+1 < len(raw) && strings.IndexByte("\\\"$`", raw[i+1]) >= 0:
				i++
				b.WriteByte(raw[i])
			case c == '"':
				if rest := raw[i+1:]; rest != "" {
					return "", fmt.Errorf("unexpected text %q after quoted value", rest)
				}
				return b.String(), nil
			case c == '$' || c == '`':
				return "", fmt.Errorf("unescaped %c in double-quoted value", c)
			default:
				b.WriteByte(c)
			}
		}
		return "", fmt.Errorf("unterminated double quote")
	}
	if strings.ContainsAny(raw, " \t'\"`$\\;&|<>()") {
		return "", fmt.Errorf("value %q must be quoted", raw)
	}
	return raw, nil
}

func parseEnvAssignment(line string) (Entry, error) {
	if strings.HasPrefix(line, "export ") {
		return Entry{}, fmt.Errorf("export is not supported by systemd EnvironmentFile")
	}
	name, raw, ok := strings.Cut(line, "=")
	if !ok || !envName.MatchString(name) {
		return Entry{}, fmt.Errorf("expected NAME=value")
	}
	value, err := parseEnvValue(raw)
	if err != nil {
		return Entry{}, fmt.Errorf("%s: %w", name, err)
	}
	return Entry{name, value}, nil
}

// ParseEnv reads an environment file. Preserved assignments are returned
// separately; other comments and blank lines are skipped.
func ParseEnv(data []byte) (entries, preserved []Entry, err error) {
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimLeft(strings.TrimSuffix(line, "\r"), " \t")
		target := &entries
		if strings.HasPrefix(line, preservedPrefix) {
			line, target = strings.TrimPrefix(line, preservedPrefix), &preserved
		} else if line == "" || line[0] == '#' {
			continue
		}
		e, err := parseEnvAssignment(line)
		if err != nil {
			return nil, nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		*target = append(*target, e)
	}
	return entries, preserved, nil
}

// ParseProperties reads a properties file with the components' syntax.
func ParseProperties(data []byte) (entries, preserved []Entry, err error) {
	for n, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		target := &entries
		if strings.HasPrefix(trimmed, preservedPrefix) {
			line, target = strings.TrimPrefix(trimmed, preservedPrefix), &preserved
		} else if line = properties.StripComment(line); line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, nil, fmt.Errorf("line %d: expected key=value", n+1)
		}
		*target = append(*target, Entry{key, strings.TrimSpace(value)})
	}
	return entries, preserved, nil
}

// CheckPropertyValue reports whether v survives a properties round trip.
func CheckPropertyValue(v string) error {
	switch {
	case strings.ContainsAny(v, "\n\r"):
		return fmt.Errorf("value contains a line break")
	case strings.TrimSpace(v) != v:
		return fmt.Errorf("value has leading or trailing whitespace")
	case strings.Contains(v, " #") || strings.Contains(v, "\t#"):
		return fmt.Errorf("value contains a # comment marker after whitespace")
	}
	return nil
}

// Options controls how files are written.
type Options struct {
	// Minimal omits every setting whose value equals its default; the
	// components then use their built-in default for it.
	Minimal bool
}

// omitted reports whether a setting is left out of the file entirely.
func (o Options) omitted(s *Setting, values map[string]string) bool {
	return o.Minimal && s.equal(values[s.Key], s.Default)
}

const minimalHeader = "# Written with --minimal: settings at their default value are omitted.\n"

// written reports whether a setting is written as an active assignment.
func written(s *Setting, values map[string]string) bool {
	return s.IsActive(values) && !(s.OmitEmpty && values[s.Key] == "")
}

func helpComment(b *bytes.Buffer, s *Setting) {
	fmt.Fprintf(b, "\n# %s", strings.ReplaceAll(s.Help, "\n", "\n# "))
	if s.Default != "" {
		fmt.Fprintf(b, " Default: %s", s.Default)
	}
	b.WriteByte('\n')
}

const header = "# Generated by airgap-configure. Lines starting with '" + preservedPrefix +
	"' keep inactive values for later runs and are ignored by the component.\n"

// FormatProperties renders a component's values as a properties file.
func FormatProperties(c *Component, values map[string]string, o Options) ([]byte, error) {
	settings, err := outputSettings(c)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(header)
	if o.Minimal {
		b.WriteString(minimalHeader)
	}
	section := ""
	for _, item := range settings {
		s := item.setting
		v := values[s.Key]
		if err := CheckPropertyValue(v); err != nil {
			return nil, fmt.Errorf("%s.%s cannot be written as a property: %w", c.Name, s.Key, err)
		}
		if o.omitted(s, values) {
			continue
		}
		if item.section != section {
			fmt.Fprintf(&b, "\n# %s:\n", item.section)
			section = item.section
		}
		helpComment(&b, s)
		if !written(s, values) {
			b.WriteString(preservedPrefix)
		}
		fmt.Fprintf(&b, "%s=%s\n", s.Key, v)
	}
	return b.Bytes(), nil
}

// FormatEnv renders a component's values as an environment file.
func FormatEnv(c *Component, values map[string]string, o Options) ([]byte, error) {
	settings, err := outputSettings(c)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(header)
	if o.Minimal {
		b.WriteString(minimalHeader)
	}
	if c.EnvPrefix != "" {
		b.WriteString("\n# Explicitly empty values below override defaults and properties.\n")
		fmt.Fprintf(&b, "%s%s=true\n", c.EnvPrefix, emptyOverrides)
	}
	section := ""
	for _, item := range settings {
		s := item.setting
		q, err := QuoteEnv(values[s.Key])
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", c.Name, s.Key, err)
		}
		if o.omitted(s, values) {
			continue
		}
		if item.section != section {
			fmt.Fprintf(&b, "\n# %s:\n", item.section)
			section = item.section
		}
		helpComment(&b, s)
		if !written(s, values) {
			b.WriteString(preservedPrefix)
		}
		fmt.Fprintf(&b, "%s=%s\n", s.Env, q)
	}
	if extra := passthroughKeys(c, values); len(extra) > 0 {
		b.WriteString("\n# Kafka client settings passed through to dedup.\n")
		for _, k := range extra {
			q, err := QuoteEnv(values[k])
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", c.Name, k, err)
			}
			fmt.Fprintf(&b, "%s=%s\n", k, q)
		}
	}
	return b.Bytes(), nil
}

func passthroughKeys(c *Component, values map[string]string) []string {
	if c.EnvPrefix != "" {
		return nil
	}
	var keys []string
	for k := range values {
		if strings.HasPrefix(k, kafkaPassthrough) && c.Setting(k) == nil {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}
