package udpauth

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Role selects which authenticated-UDP settings a component accepts.
type Role int

const (
	// RoleSender is upstream and resend.
	RoleSender Role = iota + 1
	// RoleReceiver is downstream.
	RoleReceiver
)

const (
	roleSender   = 1 << RoleSender
	roleReceiver = 1 << RoleReceiver
	roleBoth     = roleSender | roleReceiver
)

// Defaults for receiver limits that are not separately configurable.
const (
	DefaultMaxMessageFragments  = 4096
	DefaultMaxReassemblyEntries = 1024
)

// Settings holds the udpAuth* configuration of one component.
type Settings struct {
	role     Role
	explicit map[string]bool

	Enabled                 bool
	Mode                    string
	CryptoProfile           string
	RecipientPublicKeyFile  string
	RecipientPrivateKeyFile string
	SenderDN                string
	RecipientDN             string
	IdentityDir             string
	IdentityKeyPasswordFile string
	RecipientCertDir        string
	SenderTrustMode         string
	SenderTrustDir          string
	AllowlistFile           string
	CRLDir                  string
	CRLFailurePolicy        string
	ImportEnabled           bool

	SenderMaxExpiredSeconds    int64
	RecipientMaxExpiredSeconds int64
	MaxKeyAgeSeconds           int64
	ExpiryGraceSeconds         int64
	FutureToleranceSeconds     int64
	ExchangeIntervalSeconds    int64
	PreannounceSeconds         int64
	StatusIntervalSeconds      int64
	DirectoryCheckSeconds      int64

	MaxDatagramsPerKey               int64
	MaxBytesPerKey                   int64
	MaxExchangeBytes                 int64
	MaxExchangeFragments             int64
	MaxIncompleteExchanges           int64
	ExchangeReassemblyTimeoutSeconds int64
	ExchangeReassemblyMaxBytes       int64
	MaxKeysPerSender                 int64
	MaxKeysTotal                     int64
	StatusDatagramsPerSecond         int64
	StatusBurstDatagrams             int64
}

type settingKind int

const (
	kindBool settingKind = iota
	kindDN
	kindPath
	kindOptionalPath
	kindEnum
	kindInt
)

type settingDef struct {
	name     string
	roles    int
	kind     settingKind
	min, max int64
	enum     []string
	str      func(*Settings) *string
	boolean  func(*Settings) *bool
	integer  func(*Settings) *int64
}

const unbounded = int64(1<<63 - 1)

const (
	DefaultMaxExchangeBytes           int64 = 16384
	DefaultHybridAuthMaxExchangeBytes int64 = 32768
)

// DefaultExchangeBytes returns the profile-specific per-exchange limit.
func DefaultExchangeBytes(profile, mode string) int64 {
	if profile == "hybrid-experimental" && mode == "authenticated" {
		return DefaultHybridAuthMaxExchangeBytes
	}
	return DefaultMaxExchangeBytes
}

func intDef(name string, roles int, min, max int64, f func(*Settings) *int64) settingDef {
	return settingDef{name: name, roles: roles, kind: kindInt, min: min, max: max, integer: f}
}

func strDef(name string, roles int, kind settingKind, f func(*Settings) *string) settingDef {
	return settingDef{name: name, roles: roles, kind: kind, str: f}
}

var settingDefs = []settingDef{
	{name: "udpAuthEnabled", roles: roleBoth, kind: kindBool, boolean: func(s *Settings) *bool { return &s.Enabled }},
	{name: "udpAuthMode", roles: roleBoth, kind: kindEnum, enum: []string{"authenticated", "encryption-only"}, str: func(s *Settings) *string { return &s.Mode }},
	{name: "udpAuthCryptoProfile", roles: roleBoth, kind: kindEnum, enum: []string{"classical", "hybrid-experimental"}, str: func(s *Settings) *string { return &s.CryptoProfile }},
	strDef("udpAuthRecipientPublicKeyFile", roleSender, kindOptionalPath, func(s *Settings) *string { return &s.RecipientPublicKeyFile }),
	strDef("udpAuthRecipientPrivateKeyFile", roleReceiver, kindOptionalPath, func(s *Settings) *string { return &s.RecipientPrivateKeyFile }),
	strDef("udpAuthSenderDN", roleSender, kindDN, func(s *Settings) *string { return &s.SenderDN }),
	strDef("udpAuthRecipientDN", roleBoth, kindDN, func(s *Settings) *string { return &s.RecipientDN }),
	strDef("udpAuthIdentityDir", roleBoth, kindPath, func(s *Settings) *string { return &s.IdentityDir }),
	strDef("udpAuthKeyPasswordFile", roleBoth, kindOptionalPath, func(s *Settings) *string { return &s.IdentityKeyPasswordFile }),
	strDef("udpAuthRecipientCertDir", roleSender, kindPath, func(s *Settings) *string { return &s.RecipientCertDir }),
	{name: "udpAuthSenderTrustMode", roles: roleReceiver, kind: kindEnum, enum: []string{"ca", "pin"}, str: func(s *Settings) *string { return &s.SenderTrustMode }},
	strDef("udpAuthSenderTrustDir", roleReceiver, kindPath, func(s *Settings) *string { return &s.SenderTrustDir }),
	strDef("udpAuthSenderAllowlistFile", roleReceiver, kindPath, func(s *Settings) *string { return &s.AllowlistFile }),
	strDef("udpAuthCRLDir", roleReceiver, kindOptionalPath, func(s *Settings) *string { return &s.CRLDir }),
	{name: "udpAuthCRLFailurePolicy", roles: roleReceiver, kind: kindEnum, enum: []string{"warn", "fail"}, str: func(s *Settings) *string { return &s.CRLFailurePolicy }},
	{name: "udpAuthImportEnabled", roles: roleBoth, kind: kindBool, boolean: func(s *Settings) *bool { return &s.ImportEnabled }},
	intDef("udpAuthSenderMaxExpiredSeconds", roleBoth, -1, unbounded, func(s *Settings) *int64 { return &s.SenderMaxExpiredSeconds }),
	intDef("udpAuthRecipientMaxExpiredSeconds", roleBoth, -1, unbounded, func(s *Settings) *int64 { return &s.RecipientMaxExpiredSeconds }),
	intDef("udpAuthMaxKeyAgeSeconds", roleBoth, 1, maxDurationSeconds, func(s *Settings) *int64 { return &s.MaxKeyAgeSeconds }),
	intDef("udpAuthExpiryGraceSeconds", roleReceiver, 0, maxDurationSeconds, func(s *Settings) *int64 { return &s.ExpiryGraceSeconds }),
	intDef("udpAuthFutureToleranceSeconds", roleReceiver, 0, maxDurationSeconds, func(s *Settings) *int64 { return &s.FutureToleranceSeconds }),
	intDef("udpAuthExchangeIntervalSeconds", roleSender, 1, maxDurationSeconds, func(s *Settings) *int64 { return &s.ExchangeIntervalSeconds }),
	intDef("udpAuthPreannounceSeconds", roleSender, 0, maxDurationSeconds, func(s *Settings) *int64 { return &s.PreannounceSeconds }),
	intDef("udpAuthStatusIntervalSeconds", roleSender, 1, maxDurationSeconds, func(s *Settings) *int64 { return &s.StatusIntervalSeconds }),
	intDef("udpAuthDirectoryCheckSeconds", roleBoth, 1, maxDurationSeconds, func(s *Settings) *int64 { return &s.DirectoryCheckSeconds }),
	intDef("udpAuthMaxDatagramsPerKey", roleSender, 1, DefaultMaxDatagramsPerKey, func(s *Settings) *int64 { return &s.MaxDatagramsPerKey }),
	intDef("udpAuthMaxBytesPerKey", roleSender, 1, DefaultMaxBytesPerKey, func(s *Settings) *int64 { return &s.MaxBytesPerKey }),
	intDef("udpAuthMaxExchangeBytes", roleBoth, 1, 1<<30, func(s *Settings) *int64 { return &s.MaxExchangeBytes }),
	intDef("udpAuthMaxExchangeFragments", roleBoth, 1, 0xffff, func(s *Settings) *int64 { return &s.MaxExchangeFragments }),
	intDef("udpAuthMaxIncompleteExchanges", roleReceiver, 1, 1<<30, func(s *Settings) *int64 { return &s.MaxIncompleteExchanges }),
	intDef("udpAuthExchangeReassemblyTimeoutSeconds", roleReceiver, 1, maxDurationSeconds, func(s *Settings) *int64 { return &s.ExchangeReassemblyTimeoutSeconds }),
	intDef("udpAuthExchangeReassemblyMaxBytes", roleReceiver, 1, 1<<40, func(s *Settings) *int64 { return &s.ExchangeReassemblyMaxBytes }),
	intDef("udpAuthMaxKeysPerSender", roleReceiver, 1, 1<<30, func(s *Settings) *int64 { return &s.MaxKeysPerSender }),
	intDef("udpAuthMaxKeysTotal", roleReceiver, 1, 1<<30, func(s *Settings) *int64 { return &s.MaxKeysTotal }),
	intDef("udpAuthStatusDatagramsPerSecond", roleReceiver, 1, 1<<30, func(s *Settings) *int64 { return &s.StatusDatagramsPerSecond }),
	intDef("udpAuthStatusBurstDatagrams", roleReceiver, 1, 1<<30, func(s *Settings) *int64 { return &s.StatusBurstDatagrams }),
}

const maxDurationSeconds = int64(1<<63-1) / int64(time.Second)

// NewSettings returns the defaults for role.
func NewSettings(role Role) Settings {
	return Settings{
		role: role, explicit: map[string]bool{}, Mode: "authenticated", CryptoProfile: "classical",
		CRLFailurePolicy: "warn", ImportEnabled: true,
		SenderMaxExpiredSeconds: -1, RecipientMaxExpiredSeconds: -1,
		MaxKeyAgeSeconds: 3600, ExpiryGraceSeconds: 300, FutureToleranceSeconds: 300,
		ExchangeIntervalSeconds: 5, PreannounceSeconds: 10, StatusIntervalSeconds: 60, DirectoryCheckSeconds: 60,
		MaxDatagramsPerKey: DefaultMaxDatagramsPerKey, MaxBytesPerKey: DefaultMaxBytesPerKey,
		MaxExchangeBytes:     DefaultExchangeBytes("classical", "authenticated"),
		MaxExchangeFragments: 256, MaxIncompleteExchanges: 128,
		ExchangeReassemblyTimeoutSeconds: 30, ExchangeReassemblyMaxBytes: 4 << 20,
		MaxKeysPerSender: 64, MaxKeysTotal: 4096, StatusDatagramsPerSecond: 100, StatusBurstDatagrams: 200,
	}
}

func roleBit(r Role) int { return 1 << r }

func findDef(name string) *settingDef {
	for i := range settingDefs {
		if settingDefs[i].name == name {
			return &settingDefs[i]
		}
	}
	return nil
}

// Properties lists the setting names applicable to role, in documentation order.
func Properties(role Role) []string {
	var out []string
	for _, d := range settingDefs {
		if d.roles&roleBit(role) != 0 {
			out = append(out, d.name)
		}
	}
	return out
}

// IsSetting reports whether key belongs to the udpAuth namespace.
func IsSetting(key string) bool { return strings.HasPrefix(key, "udpAuth") }

// Set applies one property. handled is false for keys outside the udpAuth
// namespace; unknown or inapplicable udpAuth keys are errors.
func (s *Settings) Set(key, value string) (handled bool, err error) {
	if !IsSetting(key) {
		return false, nil
	}
	d := findDef(key)
	if d == nil {
		return true, fmt.Errorf("unknown setting %s", key)
	}
	if d.roles&roleBit(s.role) == 0 {
		return true, fmt.Errorf("setting %s is not supported by this component", key)
	}
	switch d.kind {
	case kindBool:
		if value != "true" && value != "false" {
			return true, fmt.Errorf("%s must be true or false, got %q", key, value)
		}
		*d.boolean(s) = value == "true"
	case kindInt:
		n, perr := strconv.ParseInt(value, 10, 64)
		if perr != nil || n < d.min || n > d.max {
			if d.max == unbounded {
				return true, fmt.Errorf("%s must be an integer of at least %d, got %q", key, d.min, value)
			}
			return true, fmt.Errorf("%s must be an integer from %d to %d, got %q", key, d.min, d.max, value)
		}
		*d.integer(s) = n
	case kindEnum:
		ok := false
		for _, e := range d.enum {
			ok = ok || value == e
		}
		if !ok {
			return true, fmt.Errorf("%s must be one of %s, got %q", key, strings.Join(d.enum, ", "), value)
		}
		*d.str(s) = value
	case kindDN:
		if _, perr := ParseDN(value); perr != nil {
			return true, fmt.Errorf("%s: invalid RFC 4514 DN %q: %v", key, value, perr)
		}
		*d.str(s) = value
	case kindPath:
		if value == "" {
			return true, fmt.Errorf("%s must not be empty", key)
		}
		*d.str(s) = value
	case kindOptionalPath:
		*d.str(s) = value
	}
	if key == "udpAuthMode" || key == "udpAuthCryptoProfile" {
		s.refreshExchangeBytesDefault()
	}
	if s.explicit == nil {
		s.explicit = map[string]bool{}
	}
	s.explicit[key] = true
	return true, nil
}

func (s *Settings) refreshExchangeBytesDefault() {
	if s.explicit["udpAuthMaxExchangeBytes"] {
		return
	}
	s.MaxExchangeBytes = DefaultExchangeBytes(s.CryptoProfile, s.Mode)
}

// Value returns the current value of key formatted as a property value.
// ok is false for keys not applicable to this role.
func (s Settings) Value(key string) (string, bool) {
	d := findDef(key)
	if d == nil || d.roles&roleBit(s.role) == 0 {
		return "", false
	}
	switch d.kind {
	case kindBool:
		return strconv.FormatBool(*d.boolean(&s)), true
	case kindInt:
		return strconv.FormatInt(*d.integer(&s), 10), true
	default:
		return *d.str(&s), true
	}
}

// LogValue redacts the path to the UDP identity-key password file.
func (s Settings) LogValue(key string) string {
	if key == "udpAuthKeyPasswordFile" && s.IdentityKeyPasswordFile != "" {
		return "[set]"
	}
	value, _ := s.Value(key)
	return value
}

// LogEnvironmentValue returns a redacted value for an environment suffix.
func (s Settings) LogEnvironmentValue(name string) string {
	for _, key := range Properties(s.role) {
		if EnvironmentName(key) == name {
			return s.LogValue(key)
		}
	}
	return ""
}

// Explicit reports whether any udpAuth setting was configured.
func (s Settings) Explicit() bool { return len(s.explicit) > 0 }

// IsExplicit reports whether key was configured.
func (s Settings) IsExplicit(key string) bool { return s.explicit[key] }

// EnvironmentName converts a property name to its environment suffix, for
// example udpAuthCRLDir to UDP_AUTH_CRL_DIR.
func EnvironmentName(property string) string {
	r := []rune(property)
	var b strings.Builder
	for i, c := range r {
		if i > 0 && unicode.IsUpper(c) {
			prev := r[i-1]
			nextLower := i+1 < len(r) && unicode.IsLower(r[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToUpper(c))
	}
	return b.String()
}

// EnvironmentSetting maps a property to its environment suffix.
type EnvironmentSetting struct{ Property, Name string }

// Environment lists the environment suffixes applicable to role.
func Environment(role Role) []EnvironmentSetting {
	var out []EnvironmentSetting
	for _, p := range Properties(role) {
		out = append(out, EnvironmentSetting{p, EnvironmentName(p)})
	}
	return out
}

// ApplyEnvironment applies prefix+NAME overrides. Empty values are ignored
// unless emptyOverrides is set, in which case they are validated normally.
// It returns the applied variable names.
func (s *Settings) ApplyEnvironment(prefix string, lookup func(string) (string, bool), emptyOverrides bool) ([]string, error) {
	var applied []string
	var errs []error
	for _, e := range Environment(s.role) {
		name := prefix + e.Name
		v, ok := lookup(name)
		if !ok || (v == "" && !emptyOverrides) {
			continue
		}
		if _, err := s.Set(e.Property, v); err != nil {
			errs = append(errs, fmt.Errorf("environment variable %s: %w", name, err))
			continue
		}
		applied = append(applied, name)
	}
	return applied, errors.Join(errs...)
}

// Validate checks cross-setting rules. Disabled settings are valid.
func (s Settings) Validate() error {
	if !s.Enabled {
		return nil
	}
	var errs []error
	require := func(v, name string) {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required when udpAuthEnabled=true", name))
		}
	}
	dn := func(v, name string) {
		if v == "" {
			require(v, name)
		} else if _, err := ParseDN(v); err != nil {
			errs = append(errs, fmt.Errorf("%s: %v", name, err))
		}
	}
	if s.CryptoProfile != "classical" && s.CryptoProfile != "hybrid-experimental" {
		return fmt.Errorf("invalid udpAuthCryptoProfile %q", s.CryptoProfile)
	}
	if s.CryptoProfile == "hybrid-experimental" {
		if s.ImportEnabled {
			errs = append(errs, errors.New("udpAuthImportEnabled must be false for hybrid-experimental; provision keys directly"))
		}
		if s.IsExplicit("udpAuthSenderMaxExpiredSeconds") && s.SenderMaxExpiredSeconds != 0 {
			errs = append(errs, errors.New("hybrid-experimental requires udpAuthSenderMaxExpiredSeconds=0"))
		}
		if s.RecipientDN != "" || s.RecipientCertDir != "" {
			errs = append(errs, errors.New("hybrid-experimental requires raw recipient keys, not recipient certificate settings"))
		}
		switch s.role {
		case RoleSender:
			require(s.RecipientPublicKeyFile, "udpAuthRecipientPublicKeyFile")
			if s.PreannounceSeconds >= s.MaxKeyAgeSeconds {
				errs = append(errs, errors.New("udpAuthPreannounceSeconds must be less than udpAuthMaxKeyAgeSeconds"))
			}
			if s.Mode == "authenticated" {
				dn(s.SenderDN, "udpAuthSenderDN")
				require(s.IdentityDir, "udpAuthIdentityDir")
			} else if s.SenderDN != "" || s.IdentityDir != "" {
				errs = append(errs, errors.New("sender identity settings are not used in encryption-only mode"))
			}
		case RoleReceiver:
			require(s.RecipientPrivateKeyFile, "udpAuthRecipientPrivateKeyFile")
			if s.IdentityDir != "" {
				errs = append(errs, errors.New("recipient identity directory is not used with hybrid recipient keys"))
			}
			if s.Mode == "authenticated" {
				require(s.SenderTrustDir, "udpAuthSenderTrustDir")
				require(s.AllowlistFile, "udpAuthSenderAllowlistFile")
				switch s.SenderTrustMode {
				case "pin":
					for _, k := range []string{"udpAuthCRLDir", "udpAuthCRLFailurePolicy"} {
						if s.explicit[k] {
							errs = append(errs, fmt.Errorf("%s is not supported with udpAuthSenderTrustMode=pin", k))
						}
					}
				case "ca":
				default:
					errs = append(errs, errors.New("udpAuthSenderTrustMode must be ca or pin"))
				}
			} else if s.SenderTrustMode != "" || s.SenderTrustDir != "" || s.AllowlistFile != "" || s.CRLDir != "" {
				errs = append(errs, errors.New("sender trust settings are not used in encryption-only mode"))
			}
		}
		if s.Mode != "authenticated" && s.Mode != "encryption-only" {
			errs = append(errs, fmt.Errorf("invalid udpAuthMode %q", s.Mode))
		}
		return errors.Join(errs...)
	}
	if s.Mode == "encryption-only" {
		if s.RecipientMaxExpiredSeconds > 0 {
			errs = append(errs, errors.New("udpAuthRecipientMaxExpiredSeconds cannot permit expired certificates in encryption-only mode"))
		}
		switch s.role {
		case RoleSender:
			if s.PreannounceSeconds >= s.MaxKeyAgeSeconds {
				errs = append(errs, errors.New("udpAuthPreannounceSeconds must be less than udpAuthMaxKeyAgeSeconds"))
			}
			if s.RecipientPublicKeyFile != "" {
				if s.RecipientCertDir != "" || s.RecipientDN != "" {
					errs = append(errs, errors.New("udpAuthRecipientPublicKeyFile cannot be combined with recipient certificate settings"))
				}
			} else {
				dn(s.RecipientDN, "udpAuthRecipientDN")
				require(s.RecipientCertDir, "udpAuthRecipientCertDir")
			}
			if s.SenderDN != "" || s.IdentityDir != "" {
				errs = append(errs, errors.New("sender identity settings are not used in encryption-only mode"))
			}
		case RoleReceiver:
			if s.RecipientPrivateKeyFile != "" {
				if s.IdentityDir != "" || s.RecipientDN != "" {
					errs = append(errs, errors.New("udpAuthRecipientPrivateKeyFile cannot be combined with recipient certificate settings"))
				}
			} else {
				dn(s.RecipientDN, "udpAuthRecipientDN")
				require(s.IdentityDir, "udpAuthIdentityDir")
			}
			if s.SenderTrustMode != "" || s.SenderTrustDir != "" || s.AllowlistFile != "" || s.CRLDir != "" {
				errs = append(errs, errors.New("sender trust settings are not used in encryption-only mode"))
			}
		}
		return errors.Join(errs...)
	}
	if s.Mode != "authenticated" {
		return fmt.Errorf("invalid udpAuthMode %q", s.Mode)
	}
	if s.RecipientPublicKeyFile != "" || s.RecipientPrivateKeyFile != "" {
		errs = append(errs, errors.New("raw recipient keys require udpAuthMode=encryption-only"))
	}
	dn(s.RecipientDN, "udpAuthRecipientDN")
	require(s.IdentityDir, "udpAuthIdentityDir")
	switch s.role {
	case RoleSender:
		dn(s.SenderDN, "udpAuthSenderDN")
		require(s.RecipientCertDir, "udpAuthRecipientCertDir")
		if s.PreannounceSeconds >= s.MaxKeyAgeSeconds {
			errs = append(errs, fmt.Errorf("udpAuthPreannounceSeconds (%d) must be less than udpAuthMaxKeyAgeSeconds (%d)", s.PreannounceSeconds, s.MaxKeyAgeSeconds))
		}
	case RoleReceiver:
		require(s.SenderTrustDir, "udpAuthSenderTrustDir")
		switch s.SenderTrustMode {
		case "":
			errs = append(errs, errors.New("udpAuthSenderTrustMode must be set to ca or pin when udpAuthEnabled=true"))
		case "pin":
			require(s.AllowlistFile, "udpAuthSenderAllowlistFile")
			for _, k := range []string{"udpAuthCRLDir", "udpAuthCRLFailurePolicy"} {
				if s.explicit[k] {
					errs = append(errs, fmt.Errorf("%s is not supported with udpAuthSenderTrustMode=pin", k))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// CheckTransport rejects explicit udpAuth settings with TCP.
func (s Settings) CheckTransport(transport string) error {
	if transport == "tcp" && s.Explicit() {
		return errors.New("udpAuth settings are not supported with transport=tcp; remove them or use transport=udp")
	}
	return nil
}

func seconds(n int64) time.Duration { return time.Duration(n) * time.Second }

// SenderConfig builds the runtime configuration for upstream or resend.
func (s Settings) SenderConfig(payloadSize int) (SenderConfig, error) {
	if err := s.Validate(); err != nil {
		return SenderConfig{}, err
	}
	var sdn, rdn DN
	var err error
	if s.SenderDN != "" {
		sdn, err = ParseDN(s.SenderDN)
		if err != nil {
			return SenderConfig{}, err
		}
	}
	if s.RecipientDN != "" {
		rdn, err = ParseDN(s.RecipientDN)
		if err != nil {
			return SenderConfig{}, err
		}
	}
	senderMaxExpired := s.SenderMaxExpiredSeconds
	if s.CryptoProfile == "hybrid-experimental" {
		senderMaxExpired = 0
	}
	return SenderConfig{
		EncryptionOnly: s.Mode == "encryption-only", HybridExperimental: s.CryptoProfile == "hybrid-experimental", RecipientPublicKeyFile: s.RecipientPublicKeyFile,
		SenderDN: sdn, RecipientDN: rdn, IdentityDir: s.IdentityDir,
		IdentityKeyPasswordFile: s.IdentityKeyPasswordFile, RecipientCertDir: s.RecipientCertDir,
		SenderMaxExpired: senderMaxExpired, RecipientMaxExpired: s.RecipientMaxExpiredSeconds,
		MaxKeyAge: seconds(s.MaxKeyAgeSeconds), Preannounce: seconds(s.PreannounceSeconds),
		ExchangeInterval:   seconds(s.ExchangeIntervalSeconds),
		MaxDatagramsPerKey: uint64(s.MaxDatagramsPerKey), MaxBytesPerKey: uint64(s.MaxBytesPerKey),
		MaxExchangeBytes: int(s.MaxExchangeBytes), MaxExchangeFragments: int(s.MaxExchangeFragments),
		PayloadSize: payloadSize,
	}, nil
}

// ReceiverConfig builds the runtime configuration for downstream.
func (s Settings) ReceiverConfig() (ReceiverConfig, error) {
	if err := s.Validate(); err != nil {
		return ReceiverConfig{}, err
	}
	var rdn DN
	var mode TrustMode
	var err error
	if s.RecipientDN != "" {
		rdn, err = ParseDN(s.RecipientDN)
		if err != nil {
			return ReceiverConfig{}, err
		}
	}
	if s.Mode != "encryption-only" {
		mode, err = ParseTrustMode(s.SenderTrustMode)
		if err != nil {
			return ReceiverConfig{}, err
		}
	}
	policy, err := ParseCRLPolicy(s.CRLFailurePolicy)
	if err != nil {
		return ReceiverConfig{}, err
	}
	senderMaxExpired := s.SenderMaxExpiredSeconds
	if s.CryptoProfile == "hybrid-experimental" {
		senderMaxExpired = 0
	}
	return ReceiverConfig{
		EncryptionOnly: s.Mode == "encryption-only", HybridExperimental: s.CryptoProfile == "hybrid-experimental", RecipientPrivateKeyFile: s.RecipientPrivateKeyFile,
		RecipientDN: rdn, IdentityDir: s.IdentityDir, IdentityKeyPasswordFile: s.IdentityKeyPasswordFile,
		TrustMode: mode, SenderTrustDir: s.SenderTrustDir,
		AllowlistFile: s.AllowlistFile, CRLDir: s.CRLDir, CRLFailurePolicy: policy,
		SenderMaxExpired: senderMaxExpired, RecipientMaxExpired: s.RecipientMaxExpiredSeconds,
		MaxKeyAge: seconds(s.MaxKeyAgeSeconds), ExpiryGrace: seconds(s.ExpiryGraceSeconds),
		FutureTolerance:  seconds(s.FutureToleranceSeconds),
		MaxExchangeBytes: int(s.MaxExchangeBytes), MaxExchangeFragments: int(s.MaxExchangeFragments),
		MaxIncompleteExchanges:     int(s.MaxIncompleteExchanges),
		ExchangeReassemblyTimeout:  seconds(s.ExchangeReassemblyTimeoutSeconds),
		ExchangeReassemblyMaxBytes: int(s.ExchangeReassemblyMaxBytes),
		MaxKeysPerSender:           int(s.MaxKeysPerSender), MaxKeysTotal: int(s.MaxKeysTotal),
		StatusDatagramsPerSecond: float64(s.StatusDatagramsPerSecond),
		StatusBurstDatagrams:     float64(s.StatusBurstDatagrams),
		MaxMessageFragments:      DefaultMaxMessageFragments, MaxReassemblyEntries: DefaultMaxReassemblyEntries,
	}, nil
}

// Import runs the SIGHUP imports applicable to the role and returns the
// reports keyed by destination directory. It does nothing when the feature
// or imports are disabled. Each destination is attempted independently.
func (s Settings) Import(now time.Time) (map[string]ImportReport, error) {
	reports := map[string]ImportReport{}
	if !s.Enabled || !s.ImportEnabled {
		return reports, nil
	}
	if s.CryptoProfile == "hybrid-experimental" {
		return reports, errors.New("automatic certificate import is not supported for hybrid-experimental; provision keys and certificates directly")
	}
	if s.Mode == "encryption-only" && (s.RecipientPublicKeyFile != "" || s.RecipientPrivateKeyFile != "") {
		return reports, nil
	}
	var errs []error
	run := func(dest string, f func() (ImportReport, error)) {
		rep, err := f()
		reports[dest] = rep
		if err != nil {
			errs = append(errs, fmt.Errorf("import into %s: %w", dest, err))
		}
	}
	identityDN := s.RecipientDN
	if s.role == RoleSender && s.Mode != "encryption-only" {
		identityDN = s.SenderDN
	}
	if s.Mode == "encryption-only" && s.role == RoleSender {
		recipient, err := ParseDN(s.RecipientDN)
		if err != nil {
			return reports, err
		}
		run(s.RecipientCertDir, func() (ImportReport, error) {
			return ImportPublic(s.RecipientCertDir, recipient.Equal, now)
		})
		return reports, errors.Join(errs...)
	}
	dn, err := ParseDN(identityDN)
	if err != nil {
		return reports, err
	}
	run(s.IdentityDir, func() (ImportReport, error) {
		return importIdentity(s.IdentityDir, dn, now, s.IdentityKeyPasswordFile)
	})
	switch {
	case s.role == RoleSender:
		recipient, err := ParseDN(s.RecipientDN)
		if err != nil {
			return reports, err
		}
		run(s.RecipientCertDir, func() (ImportReport, error) {
			return ImportPublic(s.RecipientCertDir, recipient.Equal, now)
		})
	case s.SenderTrustMode == "pin":
		run(s.SenderTrustDir, func() (ImportReport, error) {
			allow, err := LoadAllowlist(s.AllowlistFile)
			if err != nil {
				return ImportReport{}, err
			}
			return ImportPublic(s.SenderTrustDir, func(d DN) bool { return containsDN(allow, d) }, now)
		})
	}
	return reports, errors.Join(errs...)
}
