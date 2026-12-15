package udpauth

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSettingsDefaults(t *testing.T) {
	s := NewSettings(RoleSender)
	if s.Enabled || !s.ImportEnabled || s.MaxKeyAgeSeconds != 3600 || s.ExpiryGraceSeconds != 300 ||
		s.FutureToleranceSeconds != 300 || s.ExchangeIntervalSeconds != 5 || s.PreannounceSeconds != 10 ||
		s.StatusIntervalSeconds != 60 || s.DirectoryCheckSeconds != 60 || s.SenderMaxExpiredSeconds != -1 ||
		s.RecipientMaxExpiredSeconds != -1 || s.CRLFailurePolicy != "warn" ||
		s.MaxDatagramsPerKey != 16777216 || s.MaxBytesPerKey != 68719476736 || s.MaxExchangeBytes != 16384 ||
		s.MaxExchangeFragments != 256 || s.MaxIncompleteExchanges != 128 ||
		s.ExchangeReassemblyTimeoutSeconds != 30 || s.ExchangeReassemblyMaxBytes != 4194304 ||
		s.MaxKeysPerSender != 64 || s.MaxKeysTotal != 4096 || s.StatusDatagramsPerSecond != 100 ||
		s.StatusBurstDatagrams != 200 {
		t.Fatalf("unexpected defaults: %+v", s)
	}
	if s.Explicit() {
		t.Fatal("defaults must not count as explicit configuration")
	}
}

func TestHybridAuthenticatedExchangeLimitDefault(t *testing.T) {
	s := NewSettings(RoleSender)
	if s.MaxExchangeBytes != DefaultMaxExchangeBytes {
		t.Fatalf("classical default = %d", s.MaxExchangeBytes)
	}
	if _, err := s.Set("udpAuthCryptoProfile", "hybrid-experimental"); err != nil {
		t.Fatal(err)
	}
	if s.MaxExchangeBytes != DefaultHybridAuthMaxExchangeBytes {
		t.Fatalf("hybrid authenticated default = %d", s.MaxExchangeBytes)
	}
	if _, err := s.Set("udpAuthMode", "encryption-only"); err != nil {
		t.Fatal(err)
	}
	if s.MaxExchangeBytes != DefaultMaxExchangeBytes {
		t.Fatalf("hybrid encryption-only default = %d", s.MaxExchangeBytes)
	}
	if _, err := s.Set("udpAuthMaxExchangeBytes", "20000"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Set("udpAuthMode", "authenticated"); err != nil {
		t.Fatal(err)
	}
	if s.MaxExchangeBytes != 20000 {
		t.Fatalf("explicit exchange limit was overwritten: %d", s.MaxExchangeBytes)
	}

	beforeProfile := NewSettings(RoleSender)
	if _, err := beforeProfile.Set("udpAuthMaxExchangeBytes", "16000"); err != nil {
		t.Fatal(err)
	}
	if _, err := beforeProfile.Set("udpAuthCryptoProfile", "hybrid-experimental"); err != nil {
		t.Fatal(err)
	}
	if beforeProfile.MaxExchangeBytes != 16000 {
		t.Fatalf("explicit limit set before profile was overwritten: %d", beforeProfile.MaxExchangeBytes)
	}
}

func TestEncryptionOnlySettings(t *testing.T) {
	for _, tc := range []struct {
		role   Role
		values map[string]string
	}{
		{RoleSender, map[string]string{"udpAuthRecipientPublicKeyFile": "/public.pem"}},
		{RoleReceiver, map[string]string{"udpAuthRecipientPrivateKeyFile": "/private.pem"}},
		{RoleSender, map[string]string{"udpAuthRecipientDN": testRecipientDN, "udpAuthRecipientCertDir": "/certs"}},
		{RoleReceiver, map[string]string{"udpAuthRecipientDN": testRecipientDN, "udpAuthIdentityDir": "/identities"}},
	} {
		s := NewSettings(tc.role)
		tc.values["udpAuthEnabled"] = "true"
		tc.values["udpAuthMode"] = "encryption-only"
		for k, v := range tc.values {
			if _, err := s.Set(k, v); err != nil {
				t.Fatalf("%s: %v", k, err)
			}
		}
		if err := s.Validate(); err != nil {
			t.Errorf("role %v: %v", tc.role, err)
		}
		s.Set("udpAuthRecipientMaxExpiredSeconds", "1")
		if err := s.Validate(); err == nil {
			t.Error("encryption-only mode must reject expired-certificate allowance")
		}
	}
}

func TestSettingsSetIsRoleAware(t *testing.T) {
	sender, receiver := NewSettings(RoleSender), NewSettings(RoleReceiver)
	if handled, err := sender.Set("udpAuthSenderTrustMode", "ca"); !handled || err == nil {
		t.Fatalf("sender must reject receiver-only setting: handled=%v err=%v", handled, err)
	}
	if handled, err := receiver.Set("udpAuthSenderDN", "CN=x"); !handled || err == nil {
		t.Fatalf("receiver must reject sender-only setting: handled=%v err=%v", handled, err)
	}
	if handled, err := sender.Set("udpAuthNoSuchSetting", "1"); !handled || err == nil {
		t.Fatal("unknown udpAuth settings must be rejected")
	}
	if handled, _ := sender.Set("targetIP", "1.2.3.4"); handled {
		t.Fatal("non-udpAuth keys must be left to the component")
	}
	if _, err := receiver.Set("udpAuthSenderTrustMode", "pin"); err != nil || receiver.SenderTrustMode != "pin" {
		t.Fatalf("trust mode not applied: %v", err)
	}
	if !receiver.Explicit() {
		t.Fatal("a set udpAuth value is explicit configuration")
	}
}

func TestSettingsRejectInvalidValues(t *testing.T) {
	for _, tc := range []struct {
		role       Role
		key, value string
	}{
		{RoleSender, "udpAuthEnabled", "yes"},
		{RoleSender, "udpAuthImportEnabled", ""},
		{RoleSender, "udpAuthSenderMaxExpiredSeconds", "-2"},
		{RoleSender, "udpAuthMaxKeyAgeSeconds", "0"},
		{RoleSender, "udpAuthPreannounceSeconds", "-1"},
		{RoleSender, "udpAuthExchangeIntervalSeconds", "0"},
		{RoleSender, "udpAuthMaxDatagramsPerKey", "16777217"},
		{RoleSender, "udpAuthMaxBytesPerKey", "68719476737"},
		{RoleSender, "udpAuthMaxExchangeBytes", "0"},
		{RoleSender, "udpAuthSenderDN", "not a dn"},
		{RoleReceiver, "udpAuthMaxKeysTotal", "-5"},
		{RoleReceiver, "udpAuthSenderTrustMode", "both"},
		{RoleReceiver, "udpAuthCRLFailurePolicy", "ignore"},
		{RoleReceiver, "udpAuthStatusBurstDatagrams", "abc"},
		{RoleReceiver, "udpAuthRecipientDN", ""},
	} {
		s := NewSettings(tc.role)
		if _, err := s.Set(tc.key, tc.value); err == nil || !strings.Contains(err.Error(), tc.key) {
			t.Errorf("%s=%q must be rejected naming the setting; got %v", tc.key, tc.value, err)
		}
	}
}

func TestEnvironmentNames(t *testing.T) {
	for prop, want := range map[string]string{
		"udpAuthEnabled":                    "UDP_AUTH_ENABLED",
		"udpAuthSenderDN":                   "UDP_AUTH_SENDER_DN",
		"udpAuthCRLDir":                     "UDP_AUTH_CRL_DIR",
		"udpAuthCRLFailurePolicy":           "UDP_AUTH_CRL_FAILURE_POLICY",
		"udpAuthKeyPasswordFile":            "UDP_AUTH_KEY_PASSWORD_FILE",
		"udpAuthMaxKeyAgeSeconds":           "UDP_AUTH_MAX_KEY_AGE_SECONDS",
		"udpAuthRecipientMaxExpiredSeconds": "UDP_AUTH_RECIPIENT_MAX_EXPIRED_SECONDS",
	} {
		if got := EnvironmentName(prop); got != want {
			t.Errorf("EnvironmentName(%s) = %s, want %s", prop, got, want)
		}
	}
	names := map[string]bool{}
	for _, e := range Environment(RoleReceiver) {
		names[e.Property] = true
	}
	if !names["udpAuthSenderTrustMode"] || names["udpAuthSenderDN"] {
		t.Fatal("receiver environment list must be role specific")
	}
}

func TestApplyEnvironment(t *testing.T) {
	env := map[string]string{
		"AIRGAP_UPSTREAM_UDP_AUTH_ENABLED":           "true",
		"AIRGAP_UPSTREAM_UDP_AUTH_SENDER_DN":         "CN=upstream-1,OU=Diode,O=Example",
		"AIRGAP_UPSTREAM_UDP_AUTH_CRL_DIR":           "/ignored/for/sender",
		"AIRGAP_UPSTREAM_UDP_AUTH_IDENTITY_DIR":      "",
		"AIRGAP_UPSTREAM_UDP_AUTH_KEY_PASSWORD_FILE": "/etc/airgap/key.pwd",
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	s := NewSettings(RoleSender)
	s.IdentityDir = "/from/properties"
	applied, err := s.ApplyEnvironment("AIRGAP_UPSTREAM_", lookup, false)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Enabled || s.SenderDN != "CN=upstream-1,OU=Diode,O=Example" || s.IdentityDir != "/from/properties" {
		t.Fatalf("environment not applied correctly: %+v", s)
	}
	if len(applied) != 3 {
		t.Fatalf("applied = %v", applied)
	}
	if _, err := s.ApplyEnvironment("AIRGAP_UPSTREAM_", lookup, true); err == nil || !strings.Contains(err.Error(), "UDP_AUTH_IDENTITY_DIR") {
		t.Fatalf("empty override must be validated when opted in; got %v", err)
	}
	env["AIRGAP_UPSTREAM_UDP_AUTH_ENABLED"] = "maybe"
	fresh := NewSettings(RoleSender)
	if _, err := fresh.ApplyEnvironment("AIRGAP_UPSTREAM_", lookup, false); err == nil {
		t.Fatal("invalid environment value must be rejected")
	}
}

func validSender() Settings {
	s := NewSettings(RoleSender)
	for k, v := range map[string]string{
		"udpAuthEnabled": "true", "udpAuthSenderDN": testSenderDN, "udpAuthRecipientDN": testRecipientDN,
		"udpAuthIdentityDir": "/id", "udpAuthRecipientCertDir": "/recip",
		"udpAuthKeyPasswordFile": "/keys/passphrase",
	} {
		if _, err := s.Set(k, v); err != nil {
			panic(err)
		}
	}
	return s
}

func validReceiver(mode string) Settings {
	s := NewSettings(RoleReceiver)
	for k, v := range map[string]string{
		"udpAuthEnabled": "true", "udpAuthRecipientDN": testRecipientDN, "udpAuthIdentityDir": "/id",
		"udpAuthSenderTrustMode": mode, "udpAuthSenderTrustDir": "/trust",
	} {
		if _, err := s.Set(k, v); err != nil {
			panic(err)
		}
	}
	if mode == "pin" {
		s.Set("udpAuthSenderAllowlistFile", "/allow")
	}
	return s
}

func TestSettingsValidate(t *testing.T) {
	if err := NewSettings(RoleSender).Validate(); err != nil {
		t.Fatalf("disabled defaults must validate: %v", err)
	}
	if err := validSender().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ca", "pin"} {
		if err := validReceiver(mode).Validate(); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
	}
	cases := map[string]struct {
		s    Settings
		want string
	}{
		"missing sender DN":      {func() Settings { s := validSender(); s.SenderDN = ""; return s }(), "udpAuthSenderDN"},
		"missing recipient dir":  {func() Settings { s := validSender(); s.RecipientCertDir = ""; return s }(), "udpAuthRecipientCertDir"},
		"preannounce too long":   {func() Settings { s := validSender(); s.PreannounceSeconds = 3600; return s }(), "udpAuthPreannounceSeconds"},
		"missing trust mode":     {func() Settings { s := validReceiver("ca"); s.SenderTrustMode = ""; return s }(), "udpAuthSenderTrustMode"},
		"missing trust dir":      {func() Settings { s := validReceiver("ca"); s.SenderTrustDir = ""; return s }(), "udpAuthSenderTrustDir"},
		"pin without allowlist":  {func() Settings { s := validReceiver("pin"); s.AllowlistFile = ""; return s }(), "udpAuthSenderAllowlistFile"},
		"CRL dir in pin mode":    {func() Settings { s := validReceiver("pin"); s.Set("udpAuthCRLDir", "/crl"); return s }(), "udpAuthCRLDir"},
		"CRL policy in pin mode": {func() Settings { s := validReceiver("pin"); s.Set("udpAuthCRLFailurePolicy", "fail"); return s }(), "udpAuthCRLFailurePolicy"},
	}
	for name, tc := range cases {
		if err := tc.s.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want error naming %s, got %v", name, tc.want, err)
		}
	}
}

func TestSettingsCheckTransport(t *testing.T) {
	if err := validSender().CheckTransport("udp"); err != nil {
		t.Fatal(err)
	}
	if err := validSender().CheckTransport("tcp"); err == nil {
		t.Fatal("explicit udpAuth settings with TCP must be rejected")
	}
	s := NewSettings(RoleSender)
	s.Set("udpAuthEnabled", "false")
	if err := s.CheckTransport("tcp"); err == nil {
		t.Fatal("even udpAuthEnabled=false is an explicit setting rejected with TCP")
	}
	if err := NewSettings(RoleSender).CheckTransport("tcp"); err != nil {
		t.Fatalf("defaults are compatible with TCP: %v", err)
	}
}

func TestSettingsBuildConfigs(t *testing.T) {
	s := validSender()
	s.Set("udpAuthPreannounceSeconds", "0")
	sc, err := s.SenderConfig(1400)
	if err != nil {
		t.Fatal(err)
	}
	if sc.SenderDN.String() != testSenderDN || sc.MaxKeyAge != time.Hour || sc.Preannounce != 0 ||
		sc.ExchangeInterval != 5*time.Second || sc.PayloadSize != 1400 || sc.SenderMaxExpired != -1 ||
		sc.IdentityKeyPasswordFile != "/keys/passphrase" {
		t.Fatalf("sender config: %+v", sc)
	}
	r := validReceiver("ca")
	r.Set("udpAuthCRLFailurePolicy", "fail")
	r.Set("udpAuthKeyPasswordFile", "/keys/passphrase")
	rc, err := r.ReceiverConfig()
	if err != nil {
		t.Fatal(err)
	}
	if rc.TrustMode != TrustCA || rc.CRLFailurePolicy != CRLFail || rc.ExpiryGrace != 5*time.Minute ||
		rc.ExchangeReassemblyTimeout != 30*time.Second || rc.MaxKeysTotal != 4096 ||
		rc.StatusBurstDatagrams != 200 || rc.IdentityKeyPasswordFile != "/keys/passphrase" {
		t.Fatalf("receiver config: %+v", rc)
	}
	if got := r.LogValue("udpAuthKeyPasswordFile"); got != "[set]" {
		t.Fatalf("password-file log value = %q", got)
	}
	if got := r.LogEnvironmentValue("UDP_AUTH_KEY_PASSWORD_FILE"); got != "[set]" {
		t.Fatalf("password-file environment log value = %q", got)
	}
}

func TestSettingsValueRoundTrip(t *testing.T) {
	s := NewSettings(RoleReceiver)
	if v, ok := s.Value("udpAuthMaxKeysTotal"); !ok || v != "4096" {
		t.Fatalf("default value = %q, %v", v, ok)
	}
	for _, kv := range [][2]string{{"udpAuthEnabled", "true"}, {"udpAuthSenderTrustMode", "pin"}, {"udpAuthCRLDir", ""}, {"udpAuthMaxKeysTotal", "7"}} {
		if _, err := s.Set(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
		if v, _ := s.Value(kv[0]); v != kv[1] {
			t.Errorf("%s = %q, want %q", kv[0], v, kv[1])
		}
	}
	if _, ok := s.Value("udpAuthSenderDN"); ok {
		t.Error("sender-only setting must not have a receiver value")
	}
}

func TestSettingsImportByRole(t *testing.T) {
	setAll := func(s *Settings, kv map[string]string) {
		for k, v := range kv {
			if _, err := s.Set(k, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	senderCert, senderKey := newCert(t, certOpts{name: senderName()})
	recipCert, recipKey := newCert(t, certOpts{name: recipientName()})

	// Sender: identity pair for the sender DN, public certificate for the recipient DN.
	upID, upIDStage := newImportDest(t)
	upRecip, upRecipStage := newImportDest(t)
	writePair(t, upIDStage, "s", senderKey, senderCert)
	writePair(t, upIDStage, "r", recipKey, recipCert)
	writeCert(t, upRecipStage, "r", recipCert)
	writeCert(t, upRecipStage, "s", senderCert)
	up := NewSettings(RoleSender)
	setAll(&up, map[string]string{"udpAuthEnabled": "true", "udpAuthSenderDN": testSenderDN, "udpAuthRecipientDN": testRecipientDN,
		"udpAuthIdentityDir": upID, "udpAuthRecipientCertDir": upRecip})
	reports, err := up.Import(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(reports[upID].Imported) != 1 || len(reports[upRecip].Imported) != 1 {
		t.Fatalf("sender reports = %+v", reports)
	}
	if _, err := os.Stat(filepath.Join(upRecip, fpHex(senderCert)+".crt")); err == nil {
		t.Fatal("sender must import recipient certificates only for the recipient DN")
	}

	// Receiver in pin mode: identity pair for the recipient DN, allowlisted pins.
	downID, downIDStage := newImportDest(t)
	downTrust, downTrustStage := newImportDest(t)
	writePair(t, downIDStage, "r", recipKey, recipCert)
	writeCert(t, downTrustStage, "s", senderCert)
	writeCert(t, downTrustStage, "r", recipCert)
	allow := filepath.Join(t.TempDir(), "allow.txt")
	writeFile(t, allow, []byte(testSenderDN+"\n"))
	down := NewSettings(RoleReceiver)
	setAll(&down, map[string]string{"udpAuthEnabled": "true", "udpAuthRecipientDN": testRecipientDN, "udpAuthIdentityDir": downID,
		"udpAuthSenderTrustMode": "pin", "udpAuthSenderTrustDir": downTrust, "udpAuthSenderAllowlistFile": allow})
	reports, err = down.Import(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(reports[downID].Imported) != 1 || len(reports[downTrust].Imported) != 1 {
		t.Fatalf("receiver reports = %+v", reports)
	}

	// Disabled imports do nothing.
	disabled := down
	setAll(&disabled, map[string]string{"udpAuthImportEnabled": "false"})
	if reports, err := disabled.Import(time.Now()); err != nil || len(reports) != 0 {
		t.Fatalf("disabled import = %+v, %v", reports, err)
	}
}
