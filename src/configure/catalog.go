// Package configure implements airgap-configure, the interactive factory
// utility that writes matching configuration files for upstream, resend,
// downstream, create and dedup.
package configure

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"sitia.nu/airgap/src/internal/tcpack"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udpauth"
)

// Kind classifies how a setting value is validated.
type Kind int

const (
	KindString Kind = iota
	KindInt
	KindBool
	KindEnum
	KindFloat
	KindJSON
)

// Setting describes one component setting.
type Setting struct {
	Key     string
	Env     string
	Default string
	// Suggest replaces Default as the prompt default when no generated
	// configuration exists yet.
	Suggest string
	Help    string
	Kind    Kind
	Min     int64
	Max     int64
	Choices []string
	// Sample is a valid non-default value, used to test the catalog.
	Sample string
	// OmitEmpty settings are written as preserved comments when empty,
	// because the component rejects an empty value.
	OmitEmpty bool
	// Logging settings are handled by the shared logging package.
	Logging bool
	// Deprecated settings are preserved but never prompted.
	Deprecated bool
	Secret     bool
	// Active reports whether the setting applies, given the component's values.
	Active func(map[string]string) bool

	auto     bool
	fold     bool
	emptyOK  bool
	validate func(string) error
}

// IsActive reports whether s applies to a component with values v.
func (s *Setting) IsActive(v map[string]string) bool {
	return s.Active == nil || s.Active(v)
}

// Check validates a value as the component would.
func (s *Setting) Check(value string) error {
	if s.validate != nil {
		if err := s.validate(value); err != nil {
			return fmt.Errorf("%s: %w", s.Key, err)
		}
		return nil
	}
	if value == "" && s.emptyOK {
		return nil
	}
	switch s.Kind {
	case KindInt:
		if s.auto && value == "auto" {
			return nil
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < s.Min || n > s.Max {
			if s.Max == math.MaxInt64 {
				return fmt.Errorf("%s must be an integer of at least %d, got %q", s.Key, s.Min, value)
			}
			return fmt.Errorf("%s must be an integer from %d to %d, got %q", s.Key, s.Min, s.Max, value)
		}
	case KindBool:
		v := value
		if s.fold {
			v = strings.ToLower(v)
		}
		if v != "true" && v != "false" {
			return fmt.Errorf("%s must be true or false, got %q", s.Key, value)
		}
	case KindEnum:
		for _, c := range s.Choices {
			if value == c || (s.fold && strings.EqualFold(strings.TrimSpace(value), c)) {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of %s, got %q", s.Key, strings.Join(s.Choices, ", "), value)
	case KindFloat:
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			return fmt.Errorf("%s must be a number, got %q", s.Key, value)
		}
	case KindJSON:
		if !json.Valid([]byte(value)) {
			return fmt.Errorf("%s must be valid JSON, got %q", s.Key, value)
		}
	}
	return nil
}

// equal compares two values of s the way the component interprets them.
func (s *Setting) equal(a, b string) bool {
	if s.Kind == KindBool || s.fold {
		return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	return a == b
}

// Component describes one configurable component.
type Component struct {
	Name      string
	EnvPrefix string
	// Properties reports whether the component reads a properties file.
	Properties bool
	Settings   []Setting
	// Aliases maps accepted legacy property names to canonical keys.
	Aliases map[string]string
	// AliasEnv lists accepted legacy environment names.
	AliasEnv []string
	// aliasEnv maps legacy environment names to canonical keys.
	aliasEnv map[string]string
}

// Setting returns the setting with the given key, or nil.
func (c *Component) Setting(key string) *Setting {
	for i := range c.Settings {
		if c.Settings[i].Key == key {
			return &c.Settings[i]
		}
	}
	return nil
}

func (c *Component) settingByEnv(name string) *Setting {
	for i := range c.Settings {
		if c.Settings[i].Env == name {
			return &c.Settings[i]
		}
	}
	if key, ok := c.aliasEnv[name]; ok {
		return c.Setting(key)
	}
	return nil
}

// Defaults returns the component's own defaults.
func (c *Component) Defaults() map[string]string {
	out := make(map[string]string, len(c.Settings))
	for _, s := range c.Settings {
		out[s.Key] = s.Default
	}
	return out
}

func (c *Component) suggestions() map[string]string {
	out := c.Defaults()
	for _, s := range c.Settings {
		if s.Suggest != "" {
			out[s.Key] = s.Suggest
		}
	}
	return out
}

// Components returns the catalog in prompt and file order.
func Components() []*Component { return catalog }

// Find returns the named component, or nil.
func Find(name string) *Component {
	for _, c := range catalog {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// option adjusts a setting under construction.
type option func(*Setting)

func kind(k Kind) option      { return func(s *Setting) { s.Kind = k } }
func env(name string) option  { return func(s *Setting) { s.Env = name } }
func sample(v string) option  { return func(s *Setting) { s.Sample = v } }
func suggest(v string) option { return func(s *Setting) { s.Suggest = v } }
func active(f func(map[string]string) bool) option {
	return func(s *Setting) { s.Active = f }
}
func check(f func(string) error) option { return func(s *Setting) { s.validate = f } }
func rng(min, max int64) option {
	return func(s *Setting) { s.Kind, s.Min, s.Max = KindInt, min, max }
}
func atLeast(min int64) option { return rng(min, math.MaxInt64) }
func choices(c ...string) option {
	return func(s *Setting) { s.Kind, s.Choices = KindEnum, c }
}

var (
	omitEmpty  option = func(s *Setting) { s.OmitEmpty = true }
	deprecated option = func(s *Setting) { s.Deprecated = true }
	secret     option = func(s *Setting) { s.Secret = true }
	autoValue  option = func(s *Setting) { s.auto = true }
	fold       option = func(s *Setting) { s.fold = true }
	emptyOK    option = func(s *Setting) { s.emptyOK = true }
	boolean    option = kind(KindBool)
	float      option = kind(KindFloat)
	jsonValue  option = kind(KindJSON)
)

func setting(key, def, help string, opts ...option) Setting {
	s := Setting{Key: key, Default: def, Help: help}
	for _, o := range opts {
		o(&s)
	}
	if s.Sample == "" {
		s.Sample = defaultSample(&s)
	}
	return s
}

func defaultSample(s *Setting) string {
	switch s.Kind {
	case KindInt:
		if n, err := strconv.ParseInt(s.Default, 10, 64); err == nil && n < s.Max {
			return strconv.FormatInt(n+1, 10)
		}
		return strconv.FormatInt(s.Min, 10)
	case KindBool:
		if strings.EqualFold(s.Default, "true") {
			return "false"
		}
		return "true"
	case KindEnum:
		for _, c := range s.Choices {
			if !strings.EqualFold(c, s.Default) {
				return c
			}
		}
	case KindFloat:
		return "100"
	case KindJSON:
		return `{"sample":"wire"}`
	}
	return "/sample/" + s.Key
}

// Active-condition helpers.
func all(fs ...func(map[string]string) bool) func(map[string]string) bool {
	return func(v map[string]string) bool {
		for _, f := range fs {
			if !f(v) {
				return false
			}
		}
		return true
	}
}
func is(key, value string) func(map[string]string) bool {
	return func(v map[string]string) bool { return strings.EqualFold(v[key], value) }
}
func isNot(key, value string) func(map[string]string) bool {
	return func(v map[string]string) bool { return !strings.EqualFold(v[key], value) }
}

var (
	udpOnly   = isNot("transport", "tcp")
	tcpOnly   = is("transport", "tcp")
	kafkaOnly = is("source", "kafka")
)

func validRegexp(v string) error {
	_, err := regexp.Compile(v)
	return err
}

func validInt32(v string) error {
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil || n < 0 {
		return fmt.Errorf("must be an integer in 0..2147483647, got %q", v)
	}
	return nil
}

func validSendingThreads(v string) error {
	var threads []map[string]int
	if err := json.Unmarshal([]byte(v), &threads); err != nil {
		return fmt.Errorf("must be a JSON array of objects such as [{\"now\":0}]: %v", err)
	}
	return nil
}

func validTranslations(v string) error {
	if v == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(v), &m); err != nil {
		return fmt.Errorf("must be a JSON object of topic names, such as {\"in\":\"out\"}: %v", err)
	}
	return nil
}

var sizePattern = regexp.MustCompile(`^[0-9]+(B|KiB|MiB|GiB|TiB)?$`)

func validSize(v string) error {
	if !sizePattern.MatchString(v) {
		return fmt.Errorf("must be a byte count with an optional B, KiB, MiB, GiB or TiB suffix, got %q", v)
	}
	return nil
}

func validResendPayload(v string) error {
	if v == "auto" || v == "0" {
		return nil
	}
	n, err := strconv.Atoi(v)
	if max := 65507 - protocol.HEADER_SIZE; err != nil || n < 500 || n > max {
		return fmt.Errorf("must be auto, 0, or 500..%d, got %q", max, v)
	}
	return nil
}

var rawTopicsWildcard = regexp.MustCompile(`^[A-Za-z0-9._-]+\*$`)
var kafkaTopic = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func validRawTopics(v string) error {
	v = strings.TrimSpace(v)
	if strings.Contains(v, "*") {
		if !rawTopicsWildcard.MatchString(v) {
			return fmt.Errorf("a wildcard must be a single prefix ending in *, got %q", v)
		}
		return nil
	}
	for _, t := range strings.Split(v, ",") {
		if !kafkaTopic.MatchString(strings.TrimSpace(t)) {
			return fmt.Errorf("must be a comma-separated topic list or prefix*, got %q", v)
		}
	}
	return nil
}

func validHash(v string) error {
	t := strings.TrimSpace(v)
	if t == "" || strings.EqualFold(t, "none") || strings.EqualFold(t, "off") {
		return nil
	}
	norm := func(s string) string { return strings.ToLower(strings.ReplaceAll(s, "-", "")) }
	for _, a := range logging.SupportedHashAlgorithms() {
		if norm(a) == norm(t) {
			return nil
		}
	}
	return fmt.Errorf("must be none or one of %s, got %q", strings.Join(logging.SupportedHashAlgorithms(), ", "), v)
}

func validLogFormat(v string) error {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "text", "otel", "otlp", "otlp/json":
		return nil
	}
	return fmt.Errorf("must be text or otel, got %q", v)
}

func validHashChain(v string) error {
	t := strings.TrimSpace(v)
	if t == "" {
		return nil
	}
	if n, err := strconv.Atoi(t); err != nil || n < 0 {
		return fmt.Errorf("must be 0 or a positive integer, got %q", v)
	}
	return nil
}

var logLevels = []string{"DEBUG", "INFO", "WARN", "ERROR", "FATAL"}

func loggingSettings() []Setting {
	return []Setting{
		setting(logging.OptionFormat, "text", "Log output format: text or otel (OpenTelemetry JSON).", choices("text", "otel"), fold, check(validLogFormat)),
		setting(logging.OptionHash, "none", "Per-record log integrity hash algorithm, or none.", check(validHash), sample("sha256")),
		setting(logging.OptionHashChain, "0", "Anchor interval of the log hash chain; 0 disables chaining.", rng(0, math.MaxInt32), check(validHashChain)),
		setting(logging.OptionSigningCertificate, "", "Log-signing certificate file; empty disables log signing."),
		setting(logging.OptionSigningKey, "", "Private key file for the log-signing certificate.", secret),
		setting(logging.OptionSignerID, "", "Identifier of the machine or service that signs logs.", sample("signer-1")),
		setting(logging.OptionSigningEKU, "", "Extended key usage OID required in the log-signing certificate, if any.", sample("1.3.6.1.4.1.99999.1")),
	}
}

func udpAuthHelp(key string) string {
	help := map[string]string{
		"udpAuthEnabled":                          "Authenticate UDP traffic with signed sender keys.",
		"udpAuthSenderDN":                         "RFC 4514 DN of this sender's UDP authentication certificate.",
		"udpAuthRecipientDN":                      "RFC 4514 DN of the downstream recipient certificate.",
		"udpAuthIdentityDir":                      "Directory with this side's certificates and private keys; the valid certificate is selected automatically.",
		"udpAuthRecipientCertDir":                 "Directory with the recipient (downstream) certificates.",
		"udpAuthSenderTrustMode":                  "How downstream trusts senders: ca (issued by a trusted CA) or pin (exact certificates).",
		"udpAuthSenderTrustDir":                   "Directory with trusted sender CA or pinned certificates.",
		"udpAuthSenderAllowlistFile":              "File listing the sender DNs allowed to deliver data.",
		"udpAuthCRLDir":                           "Directory with CRLs for CA trust mode; empty disables CRL checks.",
		"udpAuthCRLFailurePolicy":                 "What to do when CRLs cannot be checked: warn or fail.",
		"udpAuthImportEnabled":                    "Import new certificates from the directories while running.",
		"udpAuthSenderMaxExpiredSeconds":          "Accept sender certificates expired up to this many seconds; -1 disables the exception.",
		"udpAuthRecipientMaxExpiredSeconds":       "Accept recipient certificates expired up to this many seconds; -1 disables the exception.",
		"udpAuthMaxKeyAgeSeconds":                 "Maximum age of a session key before it is replaced.",
		"udpAuthExpiryGraceSeconds":               "Grace period after a key expires during which traffic is still accepted.",
		"udpAuthFutureToleranceSeconds":           "Clock skew tolerance for keys valid in the future.",
		"udpAuthExchangeIntervalSeconds":          "Seconds between repeated key-exchange announcements.",
		"udpAuthPreannounceSeconds":               "Seconds a new key is announced before it is used.",
		"udpAuthStatusIntervalSeconds":            "Seconds between sender status datagrams.",
		"udpAuthDirectoryCheckSeconds":            "Seconds between checks of the certificate directories.",
		"udpAuthMaxDatagramsPerKey":               "Maximum datagrams authenticated with one session key.",
		"udpAuthMaxBytesPerKey":                   "Maximum bytes authenticated with one session key.",
		"udpAuthMaxExchangeBytes":                 "Maximum size of one key-exchange message; downstream must allow what senders produce.",
		"udpAuthMaxExchangeFragments":             "Maximum fragments in one key-exchange message.",
		"udpAuthMaxIncompleteExchanges":           "Maximum key exchanges being reassembled at once.",
		"udpAuthExchangeReassemblyTimeoutSeconds": "Seconds before an incomplete key exchange is discarded.",
		"udpAuthExchangeReassemblyMaxBytes":       "Maximum total bytes held for key-exchange reassembly.",
		"udpAuthMaxKeysPerSender":                 "Maximum session keys retained per sender.",
		"udpAuthMaxKeysTotal":                     "Maximum session keys retained in total.",
		"udpAuthStatusDatagramsPerSecond":         "Rate limit for processing sender status datagrams.",
		"udpAuthStatusBurstDatagrams":             "Burst allowance for sender status datagrams.",
	}[key]
	if help == "" {
		help = "UDP authentication setting " + key + "."
	}
	return help
}

func udpAuthSettings(role udpauth.Role, base func(map[string]string) bool) []Setting {
	defaults := udpauth.NewSettings(role)
	enabled := all(base, is("udpAuthEnabled", "true"))
	var out []Setting
	for _, key := range udpauth.Properties(role) {
		key := key
		def, _ := defaults.Value(key)
		probe := udpauth.NewSettings(role)
		_, emptyErr := probe.Set(key, "")
		s := Setting{
			Key: key, Default: def, Help: udpAuthHelp(key), OmitEmpty: emptyErr != nil,
			validate: func(v string) error {
				s := udpauth.NewSettings(role)
				_, err := s.Set(key, v)
				return err
			},
			Active: enabled,
		}
		switch key {
		case "udpAuthEnabled":
			s.Kind, s.Sample, s.Active = KindBool, "true", base
		case "udpAuthImportEnabled":
			s.Kind, s.Sample = KindBool, "false"
		case "udpAuthSenderDN", "udpAuthRecipientDN":
			s.Sample = `O=Example\, Inc.,CN=sample`
		case "udpAuthSenderTrustMode":
			s.Kind, s.Choices, s.Sample = KindEnum, []string{"ca", "pin"}, "pin"
		case "udpAuthCRLFailurePolicy":
			s.Kind, s.Choices, s.Sample = KindEnum, []string{"warn", "fail"}, "fail"
			s.Active = all(enabled, isNot("udpAuthSenderTrustMode", "pin"))
		case "udpAuthCRLDir":
			s.Sample = "/etc/airgap/udp-auth/crl"
			s.Active = all(enabled, isNot("udpAuthSenderTrustMode", "pin"))
		default:
			if n, err := strconv.ParseInt(def, 10, 64); err == nil {
				s.Kind = KindInt
				if n > 1 {
					s.Sample = strconv.FormatInt(n-1, 10)
				} else {
					s.Sample = strconv.FormatInt(n+2, 10)
				}
			} else {
				s.Sample = "/etc/airgap/udp-auth/" + key
			}
		}
		out = append(out, s)
	}
	return out
}

func tcpAckSettings() []Setting {
	d := tcpack.Defaults()
	itoa := strconv.Itoa
	return []Setting{
		setting("tcpAckMode", itoa(d.Mode), "0 acknowledges TCP delivery on socket write; 1..65535 waits for Kafka confirmation in batches of this size.", rng(0, 65535), active(tcpOnly), sample("32")),
		setting("tcpAckMaxInFlight", itoa(d.MaxInFlight), "Maximum unacknowledged confirmed-delivery batches in flight.", rng(1, 65535), active(tcpOnly)),
		setting("tcpAckTimeoutMs", itoa(d.TimeoutMs), "Milliseconds to wait for a confirmed-delivery acknowledgement.", atLeast(1), active(tcpOnly)),
		setting("tcpAckFlushIntervalMs", itoa(d.FlushIntervalMs), "Milliseconds before a partial acknowledgement batch is flushed; less than tcpAckTimeoutMs.", atLeast(1), active(tcpOnly)),
	}
}

func kafkaClientSettings(activeIf func(map[string]string) bool, topicSuggest string) []Setting {
	return []Setting{
		setting("bootstrapServers", "", "Kafka bootstrap servers, host:port[,host:port].", active(activeIf), sample("kafka:9092")),
		setting("topic", "", "Kafka topic, or comma-separated topics.", suggest(topicSuggest), sample("transfer")),
		setting("groupID", "", "Kafka consumer group ID.", active(activeIf)),
		setting("certFile", "", "Kafka client TLS certificate file.", active(activeIf)),
		setting("keyFile", "", "Kafka client TLS private key file.", active(activeIf), secret),
		setting("caFile", "", "Kafka CA certificate file.", active(activeIf)),
		setting("keyPasswordFile", "", "File with the passphrase for an encrypted Kafka key.", active(activeIf), secret),
	}
}

func prefixed(c *Component) *Component {
	c.aliasEnv = map[string]string{}
	for i := range c.Settings {
		s := &c.Settings[i]
		if s.Env != "" {
			continue
		}
		switch {
		case c.EnvPrefix == "":
			s.Env = s.Key
		case s.Logging:
			s.Env = c.EnvPrefix + logging.EnvironmentSuffix(s.Key)
		default:
			s.Env = c.EnvPrefix + udpauth.EnvironmentName(s.Key)
		}
	}
	for i := range c.Settings {
		s := &c.Settings[i]
		if !strings.HasPrefix(s.Env, c.EnvPrefix) {
			s.Env = c.EnvPrefix + s.Env
		}
	}
	return c
}

func withLogging(settings []Setting) []Setting {
	for _, s := range loggingSettings() {
		s.Logging = true
		settings = append(settings, s)
	}
	return settings
}

func upstreamComponent() *Component {
	tls := all(tcpOnly, is("tcpTLSEnabled", "true"))
	pinned := all(tls, is("tcpTLSAuthMode", "pinned"))
	notPinned := all(tls, isNot("tcpTLSAuthMode", "pinned"))
	encrypted := is("encryption", "true")
	s := []Setting{
		setting("id", "default_upstream", "Instance name used in logs and status messages.", sample("upstream-1")),
		setting("source", "random", "Event source: kafka, or random for test traffic.", choices("random", "kafka"), suggest("kafka")),
		setting("transport", "udp", "Transport to downstream: udp (through a diode) or tcp.", choices("udp", "tcp"), fold),
		setting("nic", "", "Network interface used to send.", sample("eth1")),
		setting("targetIP", "", "Downstream address to send to.", sample("192.0.2.10")),
		setting("targetPort", "0", "Downstream port to send to.", rng(0, 65535), suggest("1234"), sample("1234")),
		setting("payloadSize", "auto", "Maximum payload per datagram: auto, or bytes.", rng(0, 65535), autoValue, sample("1400")),
	}
	s = append(s, kafkaClientSettings(kafkaOnly, "transfer")...)
	s = append(s,
		setting("topicPattern", "", "Regular expression selecting source topics; requires sourceIdEnabled and an empty topic.", check(validRegexp), active(kafkaOnly), sample("^app-.*")),
		setting("topicTranslations", "", `JSON map renaming topics on the wire, such as {"in":"out"}.`, jsonValue, check(validTranslations)),
		setting("sourceIdEnabled", "false", "Route records into per-source raw topics downstream.", boolean),
		setting("sourceId", "default", "Kafka-safe source identifier used for per-source routing.", active(is("sourceIdEnabled", "true")), sample("site1")),
		setting("from", "", "Start reading Kafka from this RFC 3339 time; empty uses the committed offsets.", active(kafkaOnly), sample("2024-01-01T00:00:00Z")),
		setting("sendingThreads", `[{"now":0}]`, `JSON array of reader threads and their delays in seconds, such as [{"now":0}].`, jsonValue, check(validSendingThreads), active(kafkaOnly), sample(`[{"now":0},{"delayed":60}]`)),
		setting("deliverFilter", "", "Deliver only part of the stream, for parallel upstreams.", active(kafkaOnly), sample("1,2")),
		setting("partitionStartValue", "0", "First Kafka partition number handled by this upstream.", atLeast(0), active(kafkaOnly)),
		setting("logLevel", "INFO", "Log level.", choices(logLevels...), fold, sample("DEBUG")),
		setting("logFileName", "", "Log file; empty logs to the console.", sample("/var/log/airgap/upstream.log")),
		setting("logStatistics", "0", "Seconds between statistics log records; 0 disables them.", rng(0, math.MaxInt32-1)),
		setting("encryption", "false", "Encrypt payloads with a symmetric key exchanged using downstream's public key.", boolean),
		setting("publicKeyFile", "", "Downstream public key used for encryption.", active(encrypted)),
		setting("generateNewSymmetricKeyEvery", "", "Seconds between new symmetric keys (at least 2).", atLeast(2), omitEmpty, active(encrypted), sample("500")),
		setting("eps", "-1", "Maximum events per second; -1 disables throttling.", float),
		setting("compressWhenLengthExceeds", "0", "Compress payloads longer than this many bytes; 0 disables compression.", atLeast(0)),
		setting("inputFilterRules", "", "Input filter rules file or expression.", sample("/etc/airgap/filter.rules")),
		setting("inputFilterDefaultAction", "", "Action for records matching no filter rule: allow or deny.", choices("allow", "deny"), fold, emptyOK, sample("deny")),
		setting("inputFilterTimeout", "100", "Regular-expression timeout per record in milliseconds.", atLeast(1)),
		setting("kafkaFetchDefaultBytes", "1048576", "Kafka fetch size per partition in bytes.", atLeast(0), active(kafkaOnly)),
		setting("kafkaMaxMessageBytes", "104857600", "Largest Kafka message accepted, in bytes.", atLeast(0), active(kafkaOnly)),
		setting("kafkaChannelBufferSize", "4", "Kafka poll buffer size; tune with calibration.", atLeast(0), active(kafkaOnly)),
		setting("kafkaMaxProcessingTimeMs", "30000", "Kafka maximum processing time in milliseconds.", atLeast(0), active(kafkaOnly)),
		setting("kafkaDelayedReadBuffer", "true", "Buffer delayed reader threads.", boolean, active(kafkaOnly)),
		setting("kafkaRetryInterval", "5000", "Milliseconds between Kafka connection retries.", atLeast(0), active(kafkaOnly)),
		setting("memoryLimitBytes", "0", "Memory limit in bytes; 0 detects the limit automatically.", atLeast(0)),
		setting("memoryHighWatermarkPercent", "80", "Pause Kafka admission at this percent of the memory limit.", atLeast(0)),
		setting("memoryLowWatermarkPercent", "70", "Resume Kafka admission at this percent of the memory limit.", atLeast(0)),
		setting("memoryCheckIntervalMs", "100", "Milliseconds between memory checks.", atLeast(0)),
		setting("memoryStallStatusIntervalSeconds", "60", "Seconds between status records while admission is paused.", atLeast(0)),
		setting("goMemoryLimitPercent", "60", "Go runtime soft memory limit as a percent of the memory limit.", atLeast(0)),
		setting("memoryHighWatermarkLog", "WARN:Upstream {upstreamId} entering high memory watermark. Pausing Kafka record admission at {memoryCurrentBytes} of {memoryUsedLimitBytes} bytes ({memoryUsedPercent} percent, from {memorySource}).",
			"LEVEL:message logged at the high memory watermark, or NONE.", sample("NONE")),
		setting("memoryLowWatermarkLog", "NONE", "LEVEL:message logged at the low memory watermark, or NONE.", sample("INFO:Upstream {upstreamId} resumed")),
		setting("maxEventBytes", "0", "Largest event accepted in bytes; 0 uses the Kafka limit.", atLeast(0)),
		setting("maxNrMessages", strconv.Itoa(int(protocol.DefaultMaxNrMessages)), "Maximum fragments per message; downstream must allow at least this.", rng(1, 65535)),
		setting("lostEventGuard", "true", "Deliver a lost-event record in place of undeliverable events.", boolean),
		setting("lostEvent", "INFO:Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}. Original event file on upstream machine {upstream_id}: {lostEventFile}.",
			"LEVEL:message logged when an event is lost.", sample("NONE")),
		setting("airgapLostEventMessage", "AIRGAP LOST EVENT: Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}. Original event file on upstream machine {upstream_id}: {lostEventFile}. Max message length is {kafkaMaxMessageBytes}.",
			"Record delivered downstream in place of a lost event.", sample("AIRGAP LOST EVENT {topic_name}")),
		setting("airgapLostEventMessageFormat", "text", "Format of the lost-event record: text or json.", choices("text", "json"), fold),
		setting("lostEventDirectory", "/airgap/lost_events/", "Directory for the original payloads of lost events.", sample("/var/lib/airgap/lost/")),
		setting("lostEventDirectoryCompressAfterDays", "7", "Compress lost-event files after this many days.", atLeast(0)),
		setting("lostEventDirectoryDeleteAfterDays", "60", "Delete lost-event files after this many days.", atLeast(0)),
		setting("lostMessageTruncatedMessage", "AIRGAP LOST MESSAGE TRUNCATED: The message file {fileName} created on {fileDate} was truncated by upstream due to lack of disc space. Current disc free space is {diskFreeBytes} bytes and the truncated file was {fileSize} bytes.",
			"Record delivered when a lost-event file is truncated for disk space.", sample("TRUNCATED {fileName}")),
		setting("lostMessageTruncatedMessageFormat", "text", "Format of the truncation record: text or json.", choices("text", "json"), fold),
		setting("udpPacingDatagramsPerSecond", "0", "UDP pacing rate in datagrams per second; 0 with bytes 0 disables pacing. Tune with calibration.", atLeast(0), active(udpOnly), sample("40000")),
		setting("udpPacingBytesPerSecond", "0", "UDP pacing rate in bytes per second; 0 with datagrams 0 disables pacing.", atLeast(0), active(udpOnly), sample("48000000")),
		setting("udpPacingBurstDatagrams", "32", "UDP pacing burst size in datagrams.", rng(1, 256), active(udpOnly)),
		setting("tcpRetryInterval", "1000", "Milliseconds between TCP reconnection attempts.", atLeast(1), active(tcpOnly)),
		setting("tcpRetryTimes", "0", "TCP reconnection attempts; 0 retries forever.", atLeast(0), active(tcpOnly)),
		setting("tcpRetryErrorLevel", "WARN", "Log level for TCP retry errors.", choices("DEBUG", "INFO", "WARN", "ERROR"), fold, active(tcpOnly)),
		setting("tcpShutdownTimeoutMs", "30000", "Milliseconds to drain TCP delivery at shutdown.", rng(1, math.MaxInt64/1_000_000), active(tcpOnly)),
		setting("tcpTLSEnabled", "false", "Protect the TCP connection with TLS.", boolean, active(tcpOnly)),
		setting("tcpTLSAuthMode", "ca", "TLS peer authentication: ca (CA-issued certificates) or pinned (public-key fingerprints).", choices("ca", "pinned"), active(tls)),
		setting("tcpTLSCertFile", "", "TLS client certificate file.", active(tls)),
		setting("tcpTLSKeyFile", "", "TLS client private key file.", active(tls), secret),
		setting("tcpTLSKeyPasswordFile", "", "File with the passphrase for an encrypted TLS key.", active(tls), secret),
		setting("tcpTLSCAFile", "", "CA certificate that issued downstream's TLS certificate.", active(notPinned), env("TCP_TLS_CA_FILE")),
		setting("tcpTLSServerCNRegex", "", "Regular expression the downstream certificate CN must match.", check(validRegexp), active(notPinned), sample("^downstream$")),
		setting("tcpTLSCipherSuites", "", "TLS 1.2 cipher suites; empty enforces TLS 1.3.", active(tls), sample("TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384")),
		setting("tcpTLSTrustedKeysDir", "", "Directory of pinned downstream public keys.", active(pinned)),
		setting("tcpTLSRotationEnabled", "false", "Rotate pinned TLS keys automatically.", boolean, active(pinned)),
		setting("tcpTLSPinIdleSeconds", "0", "Seconds before an unused pinned key ages out; 0 disables ageing.", check(validInt32), kind(KindInt), active(pinned), sample("3600")),
	)
	s = append(s, tcpAckSettings()...)
	s = append(s, udpAuthSettings(udpauth.RoleSender, udpOnly)...)
	return prefixed(&Component{
		Name: "upstream", EnvPrefix: "AIRGAP_UPSTREAM_", Properties: true, Settings: withLogging(s),
		Aliases:  map[string]string{"tcpTLSServerName": "tcpTLSServerCNRegex"},
		AliasEnv: []string{"AIRGAP_UPSTREAM_TCP_TLS_SERVER_NAME"},
	}).withAliasEnv("AIRGAP_UPSTREAM_TCP_TLS_SERVER_NAME", "tcpTLSServerCNRegex")
}

func (c *Component) withAliasEnv(name, key string) *Component {
	c.aliasEnv[name] = key
	return c
}

func resendComponent() *Component {
	encrypted := is("encryption", "true")
	always := func(map[string]string) bool { return true }
	s := []Setting{
		setting("id", "Resend", "Instance name used in logs.", sample("resend-1")),
		setting("nic", "", "Network interface used to send.", sample("eth1")),
		setting("targetIP", "", "Downstream address to send to.", sample("192.0.2.10")),
		setting("targetPort", "0", "Downstream UDP port to send to.", rng(0, 65535), suggest("1234"), sample("1234")),
	}
	s = append(s, kafkaClientSettings(always, "transfer")...)
	s = append(s,
		setting("logLevel", "INFO", "Log level.", choices(logLevels...), fold, sample("DEBUG")),
		setting("logFileName", "", "Log file; empty logs to the console.", sample("/var/log/airgap/resend.log")),
		setting("limit", "all", "Resend all gaps, or only the first.", choices("all", "first"), fold),
		setting("resendFileName", "", "Gap file produced by create, listing what to resend.", env("RESULT_FILE_NAME"), sample("/var/lib/airgap/resend.json")),
		setting("logStatistics", "0", "Seconds between statistics log records; 0 disables them.", atLeast(0)),
		setting("from", "1970-01-01T00:00:00Z", "Resend records from this RFC 3339 time.", sample("2024-01-01T00:00:00Z")),
		setting("to", "", "Resend records up to this RFC 3339 time; empty means the start time.", sample("2024-02-01T00:00:00Z")),
		setting("encryption", "false", "Encrypt payloads with downstream's public key.", boolean, fold),
		setting("publicKeyFile", "", "Downstream public key used for encryption.", active(encrypted)),
		setting("generateNewSymmetricKeyEvery", "0", "Seconds between new symmetric keys; 0 keeps one key.", atLeast(0), active(encrypted)),
		setting("payloadSize", "1400", "Maximum payload per datagram: auto, 0, or 500..65459 bytes.", kind(KindInt), autoValue, check(validResendPayload), sample("1200")),
		setting("eps", "-1", "Maximum events per second; -1 disables throttling.", float),
		setting("compressWhenLengthExceeds", "0", "Compress payloads longer than this many bytes; 0 disables compression.", atLeast(0)),
		setting("partitionStartValue", "0", "First Kafka partition number handled.", atLeast(0)),
		setting("partitionStopValue", "0", "Last Kafka partition number handled.", atLeast(0)),
		setting("inputFilterRules", "", "Input filter rules file or expression.", sample("/etc/airgap/filter.rules")),
		setting("inputFilterDefaultAction", "allow", "Action for records matching no filter rule: allow or deny.", choices("allow", "deny"), fold),
		setting("inputFilterTimeout", "100", "Regular-expression timeout per record in milliseconds.", atLeast(1)),
		setting("sourceIdEnabled", "false", "Use upstream's per-source routing; must match upstream.", boolean),
		setting("sourceId", "", "Upstream's sourceId; must match upstream.", omitEmpty, suggest("default"), active(is("sourceIdEnabled", "true")), sample("site1")),
		setting("topicTranslations", "", `Upstream's topicTranslations JSON, needed in source mode.`, jsonValue, omitEmpty, sample(`{"logs":"wire"}`)),
	)
	s = append(s, udpAuthSettings(udpauth.RoleSender, always)...)
	return prefixed(&Component{Name: "resend", EnvPrefix: "AIRGAP_RESEND_", Properties: true, Settings: withLogging(s)})
}

func downstreamComponent() *Component {
	pinned := all(tcpOnly, is("tcpTLSAuthMode", "pinned"))
	notPinned := all(tcpOnly, isNot("tcpTLSAuthMode", "pinned"))
	s := []Setting{
		setting("id", "default_downstream", "Instance name used in logs and status messages.", sample("downstream-1")),
		setting("transport", "udp", "Transport from upstream: udp or tcp.", choices("udp", "tcp")),
		setting("target", "kafka", "Delivery target: kafka, cmd (stdout), or null (discard).", choices("kafka", "cmd", "null")),
		setting("nic", "", "Network interface to listen on.", sample("eth1")),
		setting("targetIP", "", "Address to listen on.", sample("0.0.0.0")),
		setting("targetPort", "0", "Port to listen on; must match upstream.", rng(0, 65535), suggest("1234"), sample("1234")),
		setting("mtu", "auto", "MTU of the receiving interface: auto, or bytes.", rng(0, 65535), autoValue, active(udpOnly), sample("1500")),
		setting("bootstrapServers", "", "Kafka bootstrap servers, host:port[,host:port].", sample("kafka:9092")),
		setting("clientId", "", "Kafka client ID.", sample("downstream-1")),
		setting("certFile", "", "Kafka client TLS certificate file."),
		setting("keyFile", "", "Kafka client TLS private key file.", secret),
		setting("caFile", "", "Kafka CA certificate file."),
		setting("keyPasswordFile", "", "File with the passphrase for an encrypted Kafka key.", secret),
		setting("internalTopic", "", "Kafka topic for downstream's own log records; empty disables it.", sample("airgap-status")),
		setting("topicTranslations", "", `JSON map renaming topics before writing to Kafka, such as {"wire":"out"}.`, jsonValue, check(validTranslations)),
		setting("sourceIdEnabled", "false", "Write records into per-source raw topics; must match upstream.", boolean),
		setting("rawTopicPrefix", "raw", "Prefix of per-source raw topics.", sample("rawdata")),
		setting("rawDefaultPartitions", "1", "Partitions of automatically created raw topics.", rng(1, math.MaxInt32)),
		setting("privateKeyFiles", "", "Glob of private keys used to decrypt encrypted traffic.", env("PRIVATE_KEY_GLOB"), active(udpOnly), secret, sample("/etc/airgap/keys/*.pem")),
		setting("logLevel", "INFO", "Log level.", choices(logLevels...), fold, sample("DEBUG")),
		setting("logFileName", "", "Log file; empty logs to the console.", sample("/var/log/airgap/downstream.log")),
		setting("logStatistics", "0", "Seconds between statistics log records (0..60); 0 disables them.", rng(0, 60)),
		setting("numReceivers", "", "Deprecated: use numWorkers.", atLeast(0), omitEmpty, deprecated, active(udpOnly), sample("5")),
		setting("numWorkers", "", "UDP worker goroutines; tune with calibration.", atLeast(1), omitEmpty, suggest("10"), active(udpOnly), sample("4")),
		setting("channelBufferSize", "16384", "Internal channel buffer size.", atLeast(1)),
		setting("memoryLimitBytes", "0", "Memory limit in bytes; 0 detects the limit automatically.", atLeast(0)),
		setting("kafkaRetryInterval", "5000", "Milliseconds between Kafka connection retries.", atLeast(1)),
		setting("producerCompression", "none", "Kafka producer compression: none, gzip, snappy, lz4 or zstd.", choices("none", "gzip", "snappy", "lz4", "zstd"), fold),
		setting("batchSize", "32", "Kafka producer batch size (1..512); tune with calibration.", rng(1, 512)),
		setting("readBufferMultiplier", "16", "UDP read buffer size as a multiple of the MTU.", rng(1, 65535), active(udpOnly)),
		setting("rcvBufSize", "4194304", "OS receive buffer size for UDP sockets in bytes.", atLeast(1), active(udpOnly)),
		setting("maximumDecompressSize", "268435456", "Largest decompressed payload, in bytes or with a KiB/MiB/GiB suffix.", check(validSize), sample("512MiB")),
		setting("maxCacheEntries", strconv.Itoa(int(protocol.DefaultMaxCacheEntries)), "Maximum messages being reassembled at once.", atLeast(1)),
		setting("maxNrMessages", strconv.Itoa(int(protocol.DefaultMaxNrMessages)), "Maximum fragments per message; at least upstream's value.", rng(1, 65535)),
		setting("maxTCPConnections", "256", "Maximum simultaneous TCP connections.", atLeast(1), active(tcpOnly)),
		setting("tcpShutdownTimeoutMs", "30000", "Milliseconds to drain TCP delivery at shutdown.", rng(1, math.MaxInt64/1_000_000), active(tcpOnly)),
		setting("keyExchangeMinIntervalSecs", "1", "Minimum seconds between accepted encryption key exchanges.", atLeast(0), active(udpOnly)),
		setting("enableRxqOvfl", "false", "Report kernel receive-queue drops (SO_RXQ_OVFL).", boolean, fold, active(udpOnly)),
		setting("tcpTLSAuthMode", "ca", "TLS peer authentication: ca or pinned.", choices("ca", "pinned"), active(tcpOnly)),
		setting("tcpTLSCertFile", "", "TLS server certificate file; empty uses plain TCP.", active(tcpOnly)),
		setting("tcpTLSKeyFile", "", "TLS server private key file.", active(tcpOnly), secret),
		setting("tcpTLSKeyPasswordFile", "", "File with the passphrase for an encrypted TLS key.", active(tcpOnly), secret),
		setting("tcpTLSCAFile", "", "CA certificate for verifying upstream client certificates.", active(notPinned), env("TCP_TLS_CA_FILE")),
		setting("tcpTLSClientAuth", "none", "TLS client authentication: none, allow or require.", choices("none", "allow", "require"), fold, active(tcpOnly)),
		setting("tcpTLSClientCNRegex", "", "Regular expression the upstream certificate CN must match.", check(validRegexp), active(notPinned), sample("^upstream$")),
		setting("tcpTLSCipherSuites", "", "TLS 1.2 cipher suites; empty enforces TLS 1.3.", active(tcpOnly), sample("TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384")),
		setting("tcpTLSTrustedKeysDir", "", "Directory of pinned upstream public keys.", active(pinned)),
		setting("tcpTLSAutomaticRotation", "false", "Rotate pinned TLS keys automatically.", boolean, active(pinned)),
		setting("tcpTLSPinIdleSeconds", "0", "Seconds before an unused pinned key ages out; 0 disables ageing.", check(validInt32), kind(KindInt), active(pinned), sample("3600")),
	}
	s = append(s, tcpAckSettings()...)
	s = append(s, udpAuthSettings(udpauth.RoleReceiver, udpOnly)...)
	return prefixed(&Component{
		Name: "downstream", EnvPrefix: "AIRGAP_DOWNSTREAM_", Properties: true, Settings: withLogging(s),
		Aliases: map[string]string{"topic": "internalTopic"},
	})
}

func createComponent() *Component {
	s := []Setting{
		setting("logLevel", "INFO", "Log level.", choices(logLevels...), fold, sample("DEBUG")),
		setting("logFileName", "", "Log file; empty logs to the console.", sample("/var/log/airgap/create.log")),
		setting("bootstrapServers", "", "Kafka bootstrap servers, host:port[,host:port].", sample("kafka:9092")),
		setting("topic", "", "Gap topic written by dedup.", suggest("gaps"), sample("gaps")),
		setting("groupID", "", "Kafka consumer group ID."),
		setting("certFile", "", "Kafka client TLS certificate file."),
		setting("keyFile", "", "Kafka client TLS private key file.", secret),
		setting("caFile", "", "Kafka CA certificate file."),
		setting("keyPasswordFile", "", "File with the passphrase for an encrypted Kafka key.", secret),
		setting("limit", "all", "Report all gaps, or only the first.", choices("all", "first"), fold),
		setting("resendFileName", "", "Gap file written for resend.", sample("/var/lib/airgap/resend.json")),
	}
	return prefixed(&Component{Name: "create", EnvPrefix: "AIRGAP_CREATE_", Properties: true, Settings: withLogging(s)})
}

func dedupComponent() *Component {
	sourceMode := is("SOURCE_ID_ENABLED", "true")
	s := []Setting{
		setting("BOOTSTRAP_SERVERS", "kafka-downstream.sitia.nu:9092", "Downstream Kafka bootstrap servers.", sample("kafka:9092")),
		setting("RAW_TOPICS", "transfer", "Comma-separated raw topics to deduplicate, or a single prefix* in source mode.", check(validRawTopics), sample("logs,metrics")),
		setting("RAW_TOPIC_PREFIX", "raw", "Prefix of per-source raw topics; must match downstream.", active(sourceMode), sample("rawdata")),
		setting("SOURCE_ID_ENABLED", "false", "Read per-source raw topics; must match downstream.", boolean, fold),
		setting("CLEAN_TOPIC", "dedup", "Output topic for deduplicated records.", sample("clean")),
		setting("GAP_TOPIC", "gaps", "Topic for gap reports read by create.", sample("holes")),
		setting("WINDOW_SIZE", "1000", "Offsets per deduplication window.", atLeast(1)),
		setting("MAX_WINDOWS", "5", "Windows retained per partition.", atLeast(1)),
		setting("STATE_DIR_CONFIG", "/tmp/var/lib/kafka-streams/state", "Kafka Streams state directory.", sample("/var/lib/dedup/state")),
		setting("APPLICATION_ID", "dedup-gap-app", "Kafka Streams application ID.", sample("dedup-1")),
		setting("INSTANCE_ID", "", "Instance name; empty uses the host name.", sample("dedup-a")),
		setting("COMMIT_INTERVAL_MS", "5000", "Kafka Streams commit interval in milliseconds.", atLeast(1)),
		setting("GAP_EMIT_INTERVAL_SEC", "60", "Seconds between gap reports.", atLeast(1)),
		setting("PERSIST_INTERVAL_MS", "5000", "Milliseconds between state persistence.", atLeast(1)),
		setting("FAIL_FAST", "false", "Exit when Kafka cannot be reached.", boolean, fold),
		setting("FAIL_FAST_STARTUP_TIMEOUT_MS", "30000", "Startup Kafka check timeout in milliseconds.", atLeast(1), active(is("FAIL_FAST", "true"))),
		setting("FAIL_FAST_CHECK_INTERVAL_MS", "10000", "Milliseconds between Kafka checks.", atLeast(1), active(is("FAIL_FAST", "true"))),
		setting("FAIL_FAST_CHECK_TIMEOUT_MS", "5000", "Kafka check timeout in milliseconds.", atLeast(1), active(is("FAIL_FAST", "true"))),
		setting("RETRY_BACKOFF_MS", "5000", "Initial retry backoff in milliseconds.", atLeast(0)),
		setting("RETRY_BACKOFF_MAX_MS", "60000", "Maximum retry backoff in milliseconds.", atLeast(0)),
		setting("RETRY_BACKOFF_JITTER_PCT", "20", "Retry backoff jitter in percent.", rng(0, 100)),
		setting("MISSING_REPORT_INTERVAL_SEC", "60", "Seconds between missing-topic reports.", atLeast(1)),
		setting("NUM_STANDBY_REPLICAS", "1", "Kafka Streams standby replicas.", atLeast(0)),
	}
	return prefixed(&Component{Name: "dedup", Settings: s})
}

var catalog = []*Component{upstreamComponent(), resendComponent(), downstreamComponent(), createComponent(), dedupComponent()}

// Shared names a setting that must have the same value in several components.
type Shared struct {
	Name string
	Help string
	Refs []Ref
	// ignoreEmpty skips components whose value is empty.
	ignoreEmpty bool
}

// Ref identifies a component setting.
type Ref struct {
	Component string
	Key       string
}

var shared = []Shared{
	{Name: "transport", Help: "Transport between upstream and downstream: udp or tcp.", Refs: []Ref{{"upstream", "transport"}, {"downstream", "transport"}}},
	{Name: "targetPort", Help: "Port downstream listens on and upstream and resend send to.", Refs: []Ref{{"upstream", "targetPort"}, {"downstream", "targetPort"}, {"resend", "targetPort"}}},
	{Name: "sourceIdEnabled", Help: "Per-source topic routing, used by upstream, resend, downstream and dedup.", Refs: []Ref{{"upstream", "sourceIdEnabled"}, {"downstream", "sourceIdEnabled"}, {"resend", "sourceIdEnabled"}, {"dedup", "SOURCE_ID_ENABLED"}}},
	{Name: "sourceId", Help: "Source identifier shared by upstream and resend.", Refs: []Ref{{"upstream", "sourceId"}, {"resend", "sourceId"}}},
	{Name: "udpAuthEnabled", Help: "Authenticated UDP, used by upstream, resend and downstream.", Refs: []Ref{{"upstream", "udpAuthEnabled"}, {"downstream", "udpAuthEnabled"}, {"resend", "udpAuthEnabled"}}},
	{Name: "udpAuthRecipientDN", Help: "RFC 4514 DN of downstream's UDP authentication certificate.", Refs: []Ref{{"upstream", "udpAuthRecipientDN"}, {"resend", "udpAuthRecipientDN"}, {"downstream", "udpAuthRecipientDN"}}},
	{Name: "tcpAckMode", Help: "TCP acknowledgement mode used by both sides.", Refs: []Ref{{"upstream", "tcpAckMode"}, {"downstream", "tcpAckMode"}}},
	{Name: "tcpAckMaxInFlight", Help: "TCP acknowledgement window used by both sides.", Refs: []Ref{{"upstream", "tcpAckMaxInFlight"}, {"downstream", "tcpAckMaxInFlight"}}},
	{Name: "rawTopicPrefix", Help: "Prefix of per-source raw topics, used by downstream and dedup.", Refs: []Ref{{"downstream", "rawTopicPrefix"}, {"dedup", "RAW_TOPIC_PREFIX"}}},
	{Name: "gapTopic", Help: "Kafka gap topic written by dedup and read by create.", Refs: []Ref{{"dedup", "GAP_TOPIC"}, {"create", "topic"}}, ignoreEmpty: true},
}

// SharedSettings lists settings asked once and applied to several components.
func SharedSettings() []Shared { return shared }

// SharedByName returns the named shared setting, or nil.
func SharedByName(name string) *Shared {
	for i := range shared {
		if shared[i].Name == name {
			return &shared[i]
		}
	}
	return nil
}

func sharedRef(component, key string) *Shared {
	for i := range shared {
		for _, r := range shared[i].Refs {
			if r.Component == component && r.Key == key {
				return &shared[i]
			}
		}
	}
	return nil
}
