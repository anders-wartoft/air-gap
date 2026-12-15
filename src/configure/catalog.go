// Package configure implements airgap-configure, the interactive factory
// utility that writes matching configuration files for upstream, resend,
// downstream, create and dedup.
package configure

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	// SuggestFrom reuses a prior component's current value as the prompt
	// default when this setting still has its own default.
	SuggestFrom *Ref
	Help        string
	Kind        Kind
	Min         int64
	Max         int64
	Choices     []string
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
	if strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("%s must be a single line without NUL characters", s.Key)
	}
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
		if n, err := strconv.ParseFloat(value, 64); err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return fmt.Errorf("%s must be a number, got %q", s.Key, value)
		}
	case KindJSON:
		if !json.Valid([]byte(value)) {
			return fmt.Errorf("%s must be valid JSON, got %q", s.Key, value)
		}
	}
	return nil
}

func (s *Setting) promptHelp() string {
	help := s.Help
	switch s.Kind {
	case KindBool:
		help += "\nValid values: true or false."
	case KindEnum:
		help += "\nValid values: " + strings.Join(s.Choices, ", ") + "."
	case KindInt:
		if s.validate == nil {
			help += fmt.Sprintf("\nValid values: integer from %d to %d", s.Min, s.Max)
			if s.auto {
				help += ", or auto"
			}
			help += "."
		}
	}
	if s.Sample != "" {
		help += "\nExample: " + s.Sample
	}
	return help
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
func suggestFrom(component, key string) option {
	if component == "" {
		return func(*Setting) {}
	}
	return func(s *Setting) { s.SuggestFrom = &Ref{Component: component, Key: key} }
}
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
	if len(threads) == 0 {
		return fmt.Errorf("must contain at least one reader, such as [{\"now\":0}]")
	}
	for _, thread := range threads {
		if len(thread) != 1 {
			return fmt.Errorf("each reader must have one name and one delay in seconds")
		}
		for name := range thread {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("reader names must not be empty")
			}
		}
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
	if m == nil {
		return fmt.Errorf("must be a JSON object, not null")
	}
	return nil
}

func validTimestamp(v string) error {
	if v == "" {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, v); err != nil {
		return fmt.Errorf("must be an RFC 3339 timestamp with a timezone, such as 2026-01-02T03:04:05Z: %w", err)
	}
	return nil
}

func validResendFrom(v string) error {
	if v == "" {
		return fmt.Errorf("a start timestamp is required; use 1970-01-01T00:00:00Z to include all history")
	}
	return validTimestamp(v)
}

func validEPS(v string) error {
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < -1 {
		return fmt.Errorf("must be a finite number of at least -1; for example 10000, or -1 for no throttling")
	}
	return nil
}

var hostNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func validHost(v string) error {
	if v == "" {
		return nil
	}
	if _, err := netip.ParseAddr(v); err == nil {
		return nil
	}
	if len(v) > 253 || !hostNamePattern.MatchString(v) {
		return fmt.Errorf("must be an IP address or hostname without a URL scheme, path or port")
	}
	return nil
}

func validBootstrapServers(v string) error {
	if v == "" {
		return nil
	}
	for _, address := range strings.Split(v, ",") {
		host, port, err := net.SplitHostPort(strings.TrimSpace(address))
		n, portErr := strconv.Atoi(port)
		if err != nil || host == "" || validHost(host) != nil || portErr != nil || n < 1 || n > 65535 {
			return fmt.Errorf("must be comma-separated host:port entries, such as kafka:9092 or [2001:db8::1]:9093 (ports 1..65535)")
		}
	}
	return nil
}

func validOID(v string) error {
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ".")
	arcs := make([]int64, len(parts))
	for i, part := range parts {
		n, err := strconv.ParseInt(part, 10, 32)
		if err != nil || n < 0 {
			return fmt.Errorf("must be a numeric dotted OID, such as 1.3.6.1.4.1.99999.1")
		}
		arcs[i] = n
	}
	if len(arcs) < 2 || arcs[0] > 2 || (arcs[0] < 2 && arcs[1] > 39) {
		return fmt.Errorf("must be a valid numeric dotted OID, such as 1.3.6.1.4.1.99999.1")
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
		setting(logging.OptionHash, "none", "Add a digest to each log record so its contents can be checked later. Valid algorithms: none, "+strings.Join(logging.SupportedHashAlgorithms(), ", ")+". Names are case-insensitive. Use otel logFormat to retain the structured integrity fields for verification; a hash alone does not authenticate its author.", check(validHash), sample("sha256")),
		setting(logging.OptionHashChain, "0", "Chain successive log records and emit an anchor every N records. 0 disables chaining; for example 100 anchors every 100 records. Enable a hash algorithm first. Signed anchors provide stronger evidence than an unsigned chain.", rng(0, math.MaxInt32), check(validHashChain), sample("100")),
		setting(logging.OptionSigningCertificate, "", "PEM certificate identifying the log signer; empty disables signing. Provision its matching private key below and retain the verification certificate outside this host. This is separate from Kafka TLS and UDP authentication certificates.", sample("/etc/airgap/log-signing/signer.crt")),
		setting(logging.OptionSigningKey, "", "PEM private key matching log-signing-cert. Keep it readable only by the service account; never enter key contents here.", secret, sample("/etc/airgap/log-signing/signer.key")),
		setting(logging.OptionSignerID, "", "Identifier of the machine or service that signs logs.", sample("signer-1")),
		setting(logging.OptionSigningEKU, "", "Optional numeric extended-key-usage OID required in the log-signing certificate. Ask your CA for your organization's log-signing policy OID; empty imposes no extra EKU requirement. Do not enter a textual name such as clientAuth.", check(validOID), sample("1.3.6.1.4.1.99999.1")),
	}
}

func udpAuthHelp(key string) string {
	help := map[string]string{
		"udpAuthEnabled":                          "Enable encrypted UDP on upstream, resend and downstream together. false sends plaintext UDP.",
		"udpAuthMode":                             "authenticated verifies sender identities; encryption-only does not authenticate senders or prevent replay. Use the same mode on all participants.",
		"udpAuthCryptoProfile":                    "classical or hybrid-experimental. The hybrid profile is unreviewed and not for production; use the same profile on every participant.",
		"udpAuthRecipientPublicKeyFile":           "Recipient public key file, used instead of recipient certificate settings. Classical profile: PEM P-256 key, encryption-only mode. hybrid-experimental profile: AGAU MLKEM768-X25519 PEM key from airgap-udp-hybrid-keygen, required in both modes.",
		"udpAuthRecipientPrivateKeyFile":          "Recipient private key file, used instead of recipient certificate settings; keep it on downstream only. Classical profile: PEM P-256 key, encryption-only mode. hybrid-experimental profile: AGAU MLKEM768-X25519 PEM key from airgap-udp-hybrid-keygen, required in both modes.",
		"udpAuthSenderDN":                         "Exact RFC 4514 subject DN of this sender's certificate, such as CN=upstream-1,O=Example. It identifies the sender, not a Kafka broker. Downstream must allow this DN. Run airgap-cert-subject /path/to/sender.crt to print the exact DN from the certificate file.",
		"udpAuthRecipientDN":                      "Exact RFC 4514 subject DN of downstream's recipient certificate. Run airgap-cert-subject /path/to/downstream.crt to print it. For encryption-only with raw keys, enter - to leave this empty.",
		"udpAuthIdentityDir":                      "Local directory containing this side's identity certificates and matching encrypted private keys. Ask the CA for non-CA P-256 leaf certificates (CA:FALSE), keyUsage=keyAgreement, and either no extendedKeyUsage or anyExtendedKeyUsage. A Kafka clientAuth-only certificate is not suitable. Several certificates with overlapping notBefore/notAfter validity periods allow automatic rotation.",
		"udpAuthKeyPasswordFile":                  "Local text file containing the passphrase for encrypted private keys in udpAuthIdentityDir. Enter its path, not the password. Restrict access to the service account and provision it before startup.",
		"udpAuthRecipientCertDir":                 "Directory containing downstream's public recipient certificates, never its private key. Copy valid and upcoming recipient certificates here before rotation; the sender selects a usable certificate automatically.",
		"udpAuthSenderTrustMode":                  "How downstream verifies senders: ca validates against trusted CA certificates, while pin trusts the exact sender certificates you provision. The sender-DN allowlist still controls which identities may deliver records.",
		"udpAuthSenderTrustDir":                   "Local directory containing trusted sender CA certificates in ca mode, or exact public sender certificates in pin mode. Do not copy sender private keys to downstream.",
		"udpAuthSenderAllowlistFile":              "Local text file listing the exact RFC 4514 subject DNs of senders permitted to deliver data. Use one allowed DN per line; provision upstream and resend identities as needed. Run airgap-cert-subject /path/to/sender.crt for each sender certificate and copy each output DN onto its own line. Enter the allowlist file's path here, not a DN.",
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
	authenticated := all(enabled, isNot("udpAuthMode", "encryption-only"))
	encryptionOnly := all(enabled, is("udpAuthMode", "encryption-only"))
	hybrid := all(enabled, is("udpAuthCryptoProfile", "hybrid-experimental"))
	var out []Setting
	for _, key := range udpauth.Properties(role) {
		key := key
		def, _ := defaults.Value(key)
		probe := udpauth.NewSettings(role)
		_, emptyErr := probe.Set(key, "")
		s := Setting{
			Key: key, Default: def, Help: udpAuthHelp(key), OmitEmpty: emptyErr != nil,
			Secret: key == "udpAuthKeyPasswordFile",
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
		case "udpAuthMode":
			s.Kind, s.Choices, s.Sample = KindEnum, []string{"authenticated", "encryption-only"}, "encryption-only"
		case "udpAuthCryptoProfile":
			s.Kind, s.Choices, s.Sample = KindEnum, []string{"classical", "hybrid-experimental"}, "hybrid-experimental"
		case "udpAuthRecipientPublicKeyFile", "udpAuthRecipientPrivateKeyFile":
			s.Active = func(values map[string]string) bool { return encryptionOnly(values) || hybrid(values) }
			s.Sample = "/etc/airgap/udp-auth/" + key
		case "udpAuthImportEnabled":
			s.Kind, s.Sample = KindBool, "false"
		case "udpAuthSenderMaxExpiredSeconds":
			s.Kind, s.Sample = KindInt, "0"
			s.Active = all(enabled, isNot("udpAuthCryptoProfile", "hybrid-experimental"))
		case "udpAuthSenderDN", "udpAuthRecipientDN":
			s.Sample = `O=Example\, Inc.,CN=sample`
			if key == "udpAuthSenderDN" {
				s.Active = authenticated
			} else {
				s.Active = all(enabled, isNot("udpAuthCryptoProfile", "hybrid-experimental"))
			}
		case "udpAuthSenderTrustMode":
			s.Kind, s.Choices, s.Sample = KindEnum, []string{"ca", "pin"}, "pin"
			s.Active = authenticated
		case "udpAuthSenderTrustDir", "udpAuthSenderAllowlistFile":
			s.Sample = "/etc/airgap/udp-auth/" + key
			s.Active = authenticated
		case "udpAuthCRLFailurePolicy":
			s.Kind, s.Choices, s.Sample = KindEnum, []string{"warn", "fail"}, "fail"
			s.Active = all(authenticated, isNot("udpAuthSenderTrustMode", "pin"))
		case "udpAuthCRLDir":
			s.Sample = "/etc/airgap/udp-auth/crl"
			s.Active = all(authenticated, isNot("udpAuthSenderTrustMode", "pin"))
		case "udpAuthIdentityDir":
			s.Sample = "/etc/airgap/udp-auth/identity"
			if role == udpauth.RoleSender {
				s.Active = authenticated
			} else {
				s.Active = all(enabled, isNot("udpAuthCryptoProfile", "hybrid-experimental"), is("udpAuthRecipientPrivateKeyFile", ""))
			}
		case "udpAuthRecipientCertDir":
			s.Sample = "/etc/airgap/udp-auth/recipients"
			s.Active = all(enabled, isNot("udpAuthCryptoProfile", "hybrid-experimental"), is("udpAuthRecipientPublicKeyFile", ""))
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

const kafkaCertHelp = "Air-gap can encrypt communication with Kafka using TLS. This PEM client certificate lets Kafka authenticate air-gap. Ask your CA for a currently valid non-CA leaf (basicConstraints=CA:FALSE), keyUsage=digitalSignature, extendedKeyUsage=clientAuth, and a subject DN matching the Kafka principal/ACL policy. Include intermediate certificates after the leaf; Kafka must trust the issuing CA. This implementation requires certFile, keyFile and caFile together for Kafka TLS; leave all three empty for plaintext. This is not a UDP authentication certificate."
const kafkaKeyHelp = "Local PEM private-key file matching the Kafka client certificate. Prefer an encrypted key and provide its passphrase-file path below. The service account needs read access; keep the key off the opposite side of the diode. Enter a path, not key contents."
const kafkaCAHelp = "Local PEM bundle of trusted CA certificates used to verify Kafka broker certificates. Broker certificates must be valid for their advertised DNS names or IP addresses (SAN) and serverAuth. Configure this together with certFile and keyFile; this implementation does not support a CA-only Kafka TLS configuration. Leave all three empty for plaintext Kafka."
const kafkaPasswordHelp = "Local text file containing the passphrase for the encrypted Kafka private key. Enter the filename, never the password itself; for example /etc/stream/certs/client.key.pwd. Restrict it to the service account. Leave empty only when no encrypted client key is used."
const kafkaMLDSAHelp = "Require an ML-DSA Kafka broker leaf certificate and TLS 1.3. Normal CA and hostname validation still apply. A classical CA remains a classical trust dependency, and this does not require hybrid key exchange; enable that separately."
const kafkaHybridHelp = "Require TLS 1.3 hybrid X25519MLKEM768 for Kafka. It combines classical and post-quantum key exchange to help protect encrypted traffic against future quantum attacks; it does not require post-quantum certificate authentication."

func kafkaClientSettings(activeIf func(map[string]string) bool, topicSuggest, inheritFrom, groupSuggest string) []Setting {
	return []Setting{
		setting("bootstrapServers", "", "Kafka bootstrap addresses as host:port[,host:port], without http:// or kafka://. Use the source cluster for upstream/resend. Each advertised broker address must be reachable; typically 9092 is plaintext and 9093 is TLS, but ask the Kafka administrator.", active(activeIf), suggestFrom(inheritFrom, "bootstrapServers"), check(validBootstrapServers), sample("kafka:9092")),
		setting("topic", "", "Source Kafka topic or comma-separated topic list. Existing records are allowed. Leave empty only when selecting topics with topicPattern; empty does not mean that the Kafka topic must contain no data.", suggest(topicSuggest), suggestFrom(inheritFrom, "topic"), sample("transfer")),
		setting("groupID", "", "Kafka consumer group name used to track reader offsets. Coordinate groups with existing deployments to avoid unexpectedly resuming from another reader's committed offsets.", active(activeIf), suggest(groupSuggest), sample("airgap-source")),
		setting("certFile", "", kafkaCertHelp, active(activeIf), suggestFrom(inheritFrom, "certFile"), sample("/etc/stream/certs/client.crt")),
		setting("keyFile", "", kafkaKeyHelp, active(activeIf), suggestFrom(inheritFrom, "keyFile"), secret, sample("/etc/stream/certs/client.key")),
		setting("caFile", "", kafkaCAHelp, active(activeIf), suggestFrom(inheritFrom, "caFile"), sample("/etc/stream/certs/ca-certificate.crt")),
		setting("keyPasswordFile", "", kafkaPasswordHelp, active(activeIf), suggestFrom(inheritFrom, "keyPasswordFile"), secret, sample("/etc/stream/certs/client.key.pwd")),
		setting("kafkaTLSRequireHybridKeyExchange", "false", kafkaHybridHelp, boolean, active(activeIf)),
		setting("kafkaTLSRequireMLDSAPeer", "false", kafkaMLDSAHelp, boolean, active(activeIf)),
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
	s := []Setting{
		setting("id", "upstream-1", "Instance name used in logs and status messages.", sample("upstream-2")),
		setting("source", "random", "Event source: kafka, or random for test traffic.", choices("random", "kafka"), suggest("kafka")),
		setting("transport", "udp", "Transport to downstream: udp (through a diode) or tcp.", choices("udp", "tcp"), fold),
		setting("nic", "", "Local network interface connected to the downstream transport, such as eth1 on Linux or en0 on macOS. This is an interface name, not an IP address; it is used for interface/MTU selection.", sample("eth1")),
		setting("targetIP", "", "Downstream destination IP address or hostname reachable over the chosen transport. Use the receiving machine's address, not the local sender address. Do not include a scheme or port.", check(validHost), sample("192.0.2.10")),
		setting("targetPort", "0", "Downstream port to send to.", rng(0, 65535), suggest("1234"), sample("1234")),
		setting("payloadSize", "auto", "Maximum payload per datagram: auto, or bytes.", rng(0, 65535), autoValue, sample("1400")),
	}
	s = append(s, kafkaClientSettings(kafkaOnly, "transfer", "", "upstream-1")...)
	s = append(s,
		setting("topicPattern", "", "Optional Go regular expression selecting multiple source topics, such as ^app-.*. Requires sourceIdEnabled=true and an empty topic setting (enter - there). For a single existing topic such as transfer, leave this empty.", check(validRegexp), active(kafkaOnly), sample("^app-.*")),
		setting("topicTranslations", "", `JSON map renaming topics on the wire, such as {"in":"out"}.`, jsonValue, check(validTranslations)),
		setting("sourceIdEnabled", "false", "Route records into per-source raw topics downstream.", boolean),
		setting("sourceId", "default", "Kafka-safe source identifier used for per-source routing.", active(is("sourceIdEnabled", "true")), sample("site1")),
		setting("from", "", "Start reading Kafka from this RFC 3339 timestamp, including timezone Z or +01:00. Leave empty and press Enter for normal operation:\n- With saved progress for that Kafka consumer group: resumes where it previously stopped.\n- Without saved progress: starts from the oldest records still available in Kafka, including existing data in your topic (for example, transfer).\nEmpty does not mean start from now.", check(validTimestamp), active(kafkaOnly), sample("2026-01-01T00:00:00Z")),
		setting("sendingThreads", `[{"now":0}]`, `JSON array of reader threads and their delays in seconds, such as [{"now":0}].`, jsonValue, check(validSendingThreads), active(kafkaOnly), sample(`[{"now":0},{"delayed":60}]`)),
		setting("deliverFilter", "", "Leave empty and press Enter to deliver the whole stream (normal operation and calibration). For parallel upstreams only, list three repetitions of the positions to deliver, separated by commas. For example, 1,3,5 delivers odd positions and a complementary upstream with 2,4,6 delivers even positions. The number of entries must be divisible by three; 1,2 is not valid. Enter - to clear an existing filter.", active(kafkaOnly), sample("1,3,5")),
		setting("partitionStartValue", "0", "Deprecated: first Kafka partition number handled by this upstream.", atLeast(0), deprecated, active(kafkaOnly)),
		setting("logLevel", "INFO", "Log level.", choices(logLevels...), fold, sample("DEBUG")),
		setting("logFileName", "", "Log file; empty logs to the console.", sample("/var/log/airgap/upstream.log")),
		setting("logStatistics", "60", "Seconds between statistics log records; 0 disables them.", rng(0, math.MaxInt32-1)),
		setting("eps", "-1", "Maximum events per second; -1 disables throttling. This is an event-rate limit, separate from UDP datagram/byte pacing. Use calibration to choose a sustainable rate.", float, check(validEPS)),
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
		setting("memoryHighWatermarkPercent", "80", "Pause Kafka admission at this percent of the memory limit. Keep it above the low watermark to avoid rapid pause/resume cycles.", rng(0, 100)),
		setting("memoryLowWatermarkPercent", "70", "Resume Kafka admission below this percent of the memory limit. Keep headroom above the Go soft limit so garbage collection can allow admission to resume.", rng(0, 100)),
		setting("memoryCheckIntervalMs", "100", "Milliseconds between memory checks.", atLeast(0)),
		setting("memoryStallStatusIntervalSeconds", "60", "Seconds between status records while admission is paused.", atLeast(0)),
		setting("goMemoryLimitPercent", "60", "Go runtime soft memory limit as a percent of the process/container limit. Keep below the low watermark; 0 preserves the inherited Go memory limit.", rng(0, 100)),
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
		setting("tcpTLSRequireHybridKeyExchange", "false", "Require TLS 1.3 hybrid X25519MLKEM768 key exchange; this does not require post-quantum peer authentication.", boolean, active(tls)),
		setting("tcpTLSRequireMLDSAPeer", "false", "Require an ML-DSA downstream TLS certificate in CA mode. Classical CA signatures remain classical; this does not require hybrid key exchange.", boolean, active(notPinned)),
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
	always := func(map[string]string) bool { return true }
	s := []Setting{
		setting("id", "resend-1", "Instance name used in logs.", sample("resend-2")),
		setting("nic", "", "Local interface used by resend. Normally this is the same diode-facing interface as upstream, so its answer is offered as the default.", suggestFrom("upstream", "nic"), sample("eth1")),
		setting("targetIP", "", "Downstream destination IP address or hostname for resent events. Normally use the same receiver as upstream; its answer is offered as the default.", suggestFrom("upstream", "targetIP"), check(validHost), sample("192.0.2.10")),
		setting("targetPort", "0", "Downstream UDP port to send to.", rng(0, 65535), suggest("1234"), sample("1234")),
	}
	s = append(s, kafkaClientSettings(always, "", "upstream", "resend-1")...)
	s = append(s,
		setting("logLevel", "INFO", "Log level.", choices(logLevels...), fold, sample("DEBUG")),
		setting("logFileName", "", "Log file; empty logs to the console.", sample("/var/log/airgap/resend.log")),
		setting("limit", "all", "Resend all gaps, or only the first.", choices("all", "first"), fold),
		setting("resendFileName", "", "Gap file produced by create, listing what to resend.", env("RESULT_FILE_NAME"), sample("/var/lib/airgap/resend.json")),
		setting("logStatistics", "60", "Seconds between statistics log records; 0 disables them.", atLeast(0)),
		setting("from", "1970-01-01T00:00:00Z", "Include resend records from this RFC 3339 timestamp. The default includes all available history; records must still match gaps from the resend file. Specify a timezone, such as Z for UTC.", check(validResendFrom), sample("2026-01-01T00:00:00Z")),
		setting("to", "", "Include resend records up to this RFC 3339 timestamp. Empty means now, captured once at the start of this resend run, not the from timestamp and not a continually moving cutoff. Enter - to clear a previously configured cutoff.", check(validTimestamp), sample("2026-02-01T00:00:00Z")),
		setting("payloadSize", "1400", "Maximum payload per datagram: auto, 0, or 500..65459 bytes.", kind(KindInt), autoValue, check(validResendPayload), sample("1200")),
		setting("eps", "-1", "Maximum resend events per second; -1 disables throttling. Limit recovery traffic if upstream is simultaneously using the diode to avoid overwhelming downstream.", float, check(validEPS)),
		setting("compressWhenLengthExceeds", "0", "Compress payloads longer than this many bytes; 0 disables compression.", atLeast(0)),
		setting("partitionStartValue", "0", "Deprecated: first Kafka partition number handled.", atLeast(0), deprecated),
		setting("partitionStopValue", "0", "Deprecated: partition-range filter; 0 handles all partitions in the resend file.", atLeast(0), deprecated),
		setting("inputFilterRules", "", "Input filter rules file or expression.", sample("/etc/airgap/filter.rules")),
		setting("inputFilterDefaultAction", "allow", "Action for records matching no filter rule: allow or deny.", choices("allow", "deny"), fold),
		setting("inputFilterTimeout", "100", "Regular-expression timeout per record in milliseconds.", atLeast(1)),
		setting("sourceIdEnabled", "false", "Use upstream's per-source routing; must match upstream.", boolean),
		setting("sourceId", "", "Upstream's sourceId; must match upstream.", omitEmpty, suggest("default"), active(is("sourceIdEnabled", "true")), sample("site1")),
		setting("topicTranslations", "", `JSON object with the same source-to-wire topic renaming as upstream, for example {"logs":"wire"}. Leave empty when topics are not renamed; source-mode resend must reconstruct the same event identities.`, jsonValue, check(validTranslations), omitEmpty, sample(`{"logs":"wire"}`)),
	)
	s = append(s, udpAuthSettings(udpauth.RoleSender, always)...)
	return prefixed(&Component{Name: "resend", EnvPrefix: "AIRGAP_RESEND_", Properties: true, Settings: withLogging(s)})
}

func downstreamComponent() *Component {
	pinned := all(tcpOnly, is("tcpTLSAuthMode", "pinned"))
	notPinned := all(tcpOnly, isNot("tcpTLSAuthMode", "pinned"))
	s := []Setting{
		setting("id", "downstream-1", "Instance name used in logs and status messages.", sample("downstream-2")),
		setting("transport", "udp", "Transport from upstream: udp or tcp.", choices("udp", "tcp")),
		setting("target", "kafka", "Delivery target: kafka, cmd (stdout), or null (discard).", choices("kafka", "cmd", "null")),
		setting("nic", "", "Network interface to listen on.", sample("eth1")),
		setting("targetIP", "", "Local IP address to bind on downstream. Upstream's destination address is offered as the default because it normally names this receiving interface. The address must belong to downstream; override it if upstream uses a NAT or virtual destination address, or use 0.0.0.0 to listen on all IPv4 interfaces.", suggestFrom("upstream", "targetIP"), check(validHost), sample("0.0.0.0")),
		setting("targetPort", "0", "Port to listen on; must match upstream.", rng(0, 65535), suggest("1234"), sample("1234")),
		setting("mtu", "auto", "MTU of the receiving interface: auto, or bytes.", rng(0, 65535), autoValue, active(udpOnly), sample("1500")),
		setting("bootstrapServers", "", "Destination Kafka cluster receiving delivered records. Enter host:port[,host:port] without a URL scheme; use addresses reachable from downstream, not the upstream source cluster.", check(validBootstrapServers), sample("kafka:9092")),
		setting("clientId", "", "Kafka client ID.", suggest("downstream-1"), sample("downstream-2")),
		setting("certFile", "", kafkaCertHelp, sample("/etc/stream/certs/client.crt")),
		setting("keyFile", "", kafkaKeyHelp, secret, sample("/etc/stream/certs/client.key")),
		setting("caFile", "", kafkaCAHelp, sample("/etc/stream/certs/ca-certificate.crt")),
		setting("keyPasswordFile", "", kafkaPasswordHelp, secret, sample("/etc/stream/certs/client.key.pwd")),
		setting("kafkaTLSRequireHybridKeyExchange", "false", kafkaHybridHelp, boolean),
		setting("kafkaTLSRequireMLDSAPeer", "false", kafkaMLDSAHelp, boolean),
		setting("internalTopic", "", "Kafka topic for downstream's own log records; empty disables it.", sample("airgap-status")),
		setting("topicTranslations", "", `JSON map renaming topics before writing to Kafka, such as {"wire":"out"}.`, jsonValue, check(validTranslations)),
		setting("sourceIdEnabled", "false", "Write records into per-source raw topics; must match upstream.", boolean),
		setting("rawTopicPrefix", "raw", "Prefix of per-source raw topics.", sample("rawdata")),
		setting("rawDefaultPartitions", "1", "Partitions of automatically created raw topics.", rng(1, math.MaxInt32)),
		setting("logLevel", "INFO", "Log level.", choices(logLevels...), fold, sample("DEBUG")),
		setting("logFileName", "", "Log file; empty logs to the console.", sample("/var/log/airgap/downstream.log")),
		setting("logStatistics", "60", "Seconds between statistics log records (0..60); 0 disables them.", rng(0, 60)),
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
		setting("enableRxqOvfl", "false", "Report kernel receive-queue drops (SO_RXQ_OVFL).", boolean, fold, active(udpOnly)),
		setting("tcpTLSAuthMode", "ca", "TLS peer authentication: ca or pinned.", choices("ca", "pinned"), active(tcpOnly)),
		setting("tcpTLSCertFile", "", "PEM server certificate for the TCP link from upstream. Ask the CA for a currently valid non-CA certificate with digitalSignature and serverAuth, plus SANs covering the DNS name/IP used by upstream. Include intermediates after the leaf and use the matching key below. Empty uses unencrypted TCP.", active(tcpOnly), sample("/etc/airgap/tls/downstream.crt")),
		setting("tcpTLSKeyFile", "", "TLS server private key file.", active(tcpOnly), secret),
		setting("tcpTLSKeyPasswordFile", "", "File with the passphrase for an encrypted TLS key.", active(tcpOnly), secret),
		setting("tcpTLSCAFile", "", "CA certificate for verifying upstream client certificates.", active(notPinned), env("TCP_TLS_CA_FILE")),
		setting("tcpTLSClientAuth", "none", "TLS client authentication: none, allow or require.", choices("none", "allow", "require"), fold, active(tcpOnly)),
		setting("tcpTLSClientCNRegex", "", "Regular expression the upstream certificate CN must match.", check(validRegexp), active(notPinned), sample("^upstream$")),
		setting("tcpTLSCipherSuites", "", "TLS 1.2 cipher suites; empty enforces TLS 1.3.", active(tcpOnly), sample("TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384")),
		setting("tcpTLSRequireHybridKeyExchange", "false", "Require TLS 1.3 hybrid X25519MLKEM768 key exchange; this does not require post-quantum peer authentication.", boolean, active(tcpOnly)),
		setting("tcpTLSRequireMLDSAPeer", "false", "Require an ML-DSA upstream TLS certificate in CA mode; set tcpTLSClientAuth=require and configure tcpTLSCAFile. Classical CA signatures remain classical.", boolean, active(notPinned)),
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
		setting("bootstrapServers", "", "Kafka cluster containing dedup's gap-report topic. Usually this is downstream's Kafka cluster, so its answer is the default. Enter host:port[,host:port] without a URL scheme.", suggestFrom("downstream", "bootstrapServers"), check(validBootstrapServers), sample("kafka:9092")),
		setting("topic", "", "Gap topic written by dedup.", suggest("gaps"), sample("gaps")),
		setting("groupID", "", "Kafka consumer group used by create while collecting gap reports; choose a name reserved for this recovery workflow.", suggest("create-1"), sample("airgap-create")),
		setting("certFile", "", kafkaCertHelp, suggestFrom("downstream", "certFile"), sample("/etc/stream/certs/client.crt")),
		setting("keyFile", "", kafkaKeyHelp, suggestFrom("downstream", "keyFile"), secret, sample("/etc/stream/certs/client.key")),
		setting("caFile", "", kafkaCAHelp, suggestFrom("downstream", "caFile"), sample("/etc/stream/certs/ca-certificate.crt")),
		setting("keyPasswordFile", "", kafkaPasswordHelp, suggestFrom("downstream", "keyPasswordFile"), secret, sample("/etc/stream/certs/client.key.pwd")),
		setting("kafkaTLSRequireHybridKeyExchange", "false", kafkaHybridHelp, boolean),
		setting("kafkaTLSRequireMLDSAPeer", "false", kafkaMLDSAHelp, boolean),
		setting("limit", "all", "Report all gaps, or only the first.", choices("all", "first"), fold),
		setting("resendFileName", "", "Gap file written for resend.", sample("/var/lib/airgap/resend.json")),
	}
	return prefixed(&Component{Name: "create", EnvPrefix: "AIRGAP_CREATE_", Properties: true, Settings: withLogging(s)})
}

func dedupComponent() *Component {
	sourceMode := is("SOURCE_ID_ENABLED", "true")
	s := []Setting{
		setting("BOOTSTRAP_SERVERS", "kafka-downstream.sitia.nu:9092", "Downstream Kafka cluster holding raw input topics, deduplicated output and gap reports. Enter host:port[,host:port]; configure Kafka Streams TLS separately through its Kafka configuration passthrough when needed.", check(validBootstrapServers), sample("kafka:9092")),
		setting("AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY", "false", "Require hybrid key exchange and ML-DSA broker authentication on configured Kafka TLS connections. This does not enable TLS.", boolean),
		setting("AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE", "", kafkaHybridHelp+" Leave empty to inherit the combined dedup PQ setting.", boolean, omitEmpty),
		setting("AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER", "", "Optionally require an ML-DSA broker leaf. Leave empty to inherit the combined dedup PQ setting.", boolean, omitEmpty),
		setting("RAW_TOPICS", "transfer", "Comma-separated raw topics to deduplicate, or a single prefix* in source mode.", check(validRawTopics), sample("logs,metrics")),
		setting("RAW_TOPIC_PREFIX", "raw", "Prefix of per-source raw topics; must match downstream.", active(sourceMode), sample("rawdata")),
		setting("SOURCE_ID_ENABLED", "false", "Read per-source raw topics; must match downstream.", boolean, fold),
		setting("CLEAN_TOPIC", "dedup", "Output topic for deduplicated records.", sample("clean")),
		setting("GAP_TOPIC", "gaps", "Topic for gap reports read by create.", sample("holes")),
		setting("WINDOW_SIZE", "5000000", "Number of source offsets covered by each deduplication window, not a time interval. Together with MAX_WINDOWS, the defaults retain at least 30 days at 10,000 events/second per source partition, including window-alignment headroom. Larger windows can increase serialized gap-report size; check Kafka message-size limits.", rng(1, math.MaxInt32)),
		setting("MAX_WINDOWS", "5200", "Maximum windows retained per source partition. Older windows and their gap reports are purged, so missing events outside this range are no longer available for normal resend. With WINDOW_SIZE=5000000, 5200 windows cover 26 billion offsets (at least 30 days at 10,000 EPS). Plan memory, local state and Kafka storage for every partition; faster input shortens the time covered.", rng(1, math.MaxInt32)),
		setting("STATE_DIR_CONFIG", "/tmp/var/lib/kafka-streams/state", "Local Kafka Streams state directory. Use durable storage writable by the service account in production; /tmp may be cleared on reboot. Size disk and Kafka changelogs for the retained windows across all partitions.", sample("/var/lib/dedup/state")),
		setting("APPLICATION_ID", "dedup-gap-app", "Kafka Streams application/group ID and internal-topic namespace. All instances sharing one deduplication application must use the same value; changing it creates a separate state namespace and can reprocess data.", sample("dedup-1")),
		setting("INSTANCE_ID", "", "Instance name; empty uses the host name.", sample("dedup-a")),
		setting("COMMIT_INTERVAL_MS", "5000", "Kafka Streams commit interval in milliseconds.", atLeast(1)),
		setting("GAP_EMIT_INTERVAL_SEC", "60", "Seconds between gap reports.", atLeast(1)),
		setting("PERSIST_INTERVAL_MS", "5000", "Legacy compatibility setting exposed in JMX; it no longer schedules snapshots. Kafka Streams commits input offsets, output and deduplication state together using COMMIT_INTERVAL_MS.", atLeast(1)),
		setting("FAIL_FAST", "false", "Exit on terminal Kafka Streams errors when true. False enables recovery/retry; temporary Kafka unavailability is diagnosed rather than treated as immediate data loss.", boolean, fold),
		setting("FAIL_FAST_STARTUP_TIMEOUT_MS", "30000", "Diagnostic interval while waiting for Kafka Streams to reach RUNNING. Recovery continues after this interval; it is not a hard startup deadline.", atLeast(1), active(is("FAIL_FAST", "true"))),
		setting("FAIL_FAST_CHECK_INTERVAL_MS", "10000", "Milliseconds between Kafka checks.", atLeast(1), active(is("FAIL_FAST", "true"))),
		setting("FAIL_FAST_CHECK_TIMEOUT_MS", "5000", "Kafka check timeout in milliseconds.", atLeast(1), active(is("FAIL_FAST", "true"))),
		setting("RETRY_BACKOFF_MS", "5000", "Base wait before dedup retries startup or restarts a stopped Kafka Streams instance, in milliseconds (5000 = 5 seconds). With FAIL_FAST=false, repeated startup exceptions use exponential backoff: by default 5, 10, 20, 40, then 60 seconds before jitter. Some retry paths, such as waiting for missing source topics, use only the base delay. Keep 5000 normally; a shorter wait increases retry load and logging during outages. 0 removes the base wait and can cause rapid retry loops.", atLeast(0), sample("10000")),
		setting("RETRY_BACKOFF_MAX_MS", "60000", "Maximum exponential retry delay before jitter, in milliseconds (60000 = 1 minute). Must be at least RETRY_BACKOFF_MS. After repeated startup failures with FAIL_FAST=false, the delay doubles until this limit is reached instead of growing indefinitely. Jitter is applied afterwards, so the actual wait can exceed this value: 60000 with 20 percent jitter gives 48 to 72 seconds. This is not a Kafka request timeout or an event-processing delay.", atLeast(0), sample("120000")),
		setting("RETRY_BACKOFF_JITTER_PCT", "20", "Random variation added to retry delays so multiple dedup instances do not all reconnect simultaneously after an outage. A value of 20 varies each wait by up to 20 percent below or above its base: a 5-second delay becomes approximately 4 to 6 seconds. 0 disables jitter. Keep 20 normally, especially when running several dedup instances.", rng(0, 100), sample("10")),
		setting("MISSING_REPORT_INTERVAL_SEC", "60", "Seconds between each input partition's [MISSING-REPORT] log entries. These report missing records and processing statistics, including received/emitted records, duplicates, filled gaps and EPS; they do not report missing Kafka topics. 60 means about one report per partition per minute; 300 reduces log volume to about one every five minutes. This controls monitoring logs only, not gap retention, automatic resending, or gap publication to Kafka (GAP_EMIT_INTERVAL_SEC).", atLeast(1), sample("300")),
		setting("NUM_STANDBY_REPLICAS", "1", "Requested number of extra warm copies of Kafka Streams dedup/gap state on other running dedup instances with the same APPLICATION_ID. 1 requests one standby per active task and needs at least two instances to place both copies. Warm state can shorten failover, but uses additional disk, memory and Kafka traffic. Use 0 for a single-instance deployment; after failure it restores state from Kafka changelogs instead of taking over a warm copy. This is not the Kafka topic replication factor and does not create extra dedup instances.", atLeast(0), sample("0")),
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
	{Name: "udpAuthEnabled", Help: "UDP authentication and AES-256-GCM encryption, enabled consistently for upstream, resend and downstream.", Refs: []Ref{{"upstream", "udpAuthEnabled"}, {"downstream", "udpAuthEnabled"}, {"resend", "udpAuthEnabled"}}},
	{Name: "udpAuthMode", Help: "UDP encrypted mode: authenticated or encryption-only. Must match on all participants.", Refs: []Ref{{"upstream", "udpAuthMode"}, {"downstream", "udpAuthMode"}, {"resend", "udpAuthMode"}}},
	{Name: "udpAuthCryptoProfile", Help: "UDP crypto profile: classical or hybrid-experimental. Must match on all participants.", Refs: []Ref{{"upstream", "udpAuthCryptoProfile"}, {"downstream", "udpAuthCryptoProfile"}, {"resend", "udpAuthCryptoProfile"}}},
	{Name: "udpAuthRecipientDN", Help: "RFC 4514 DN of downstream's UDP recipient certificate; leave empty for raw keys.", Refs: []Ref{{"upstream", "udpAuthRecipientDN"}, {"resend", "udpAuthRecipientDN"}, {"downstream", "udpAuthRecipientDN"}}},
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
