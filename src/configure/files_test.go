package configure

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadEmptyDirectoryStartsAtGenerationOne(t *testing.T) {
	loaded, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Next != 1 {
		t.Fatalf("Next = %d", loaded.Next)
	}
	if loaded.Values["upstream"]["id"] != "default_upstream" || loaded.Values["dedup"]["GAP_TOPIC"] != "gaps" {
		t.Fatalf("defaults not loaded: %v", loaded.Values["upstream"]["id"])
	}
}

func TestLoadDropsInertLegacyUDPSettings(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "encryption=false\npublicKeyFile=\ngenerateNewSymmetricKeyEvery=0\n# airgap-configure: publicKeyFile=/unused.pem\n")
	writeFile(t, dir, "resend-1.env", "AIRGAP_RESEND_ENCRYPTION=false\nAIRGAP_RESEND_PUBLIC_KEY_FILE=\n# airgap-configure: AIRGAP_RESEND_ENCRYPTION=true\n")
	writeFile(t, dir, "downstream-1.properties", "privateKeyFiles=\nkeyExchangeMinIntervalSecs=0\n")
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := Write(dir, loaded.Next, loaded.Values, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, removed := range []string{"encryption=", "publicKeyFile=", "privateKeyFiles=", "generateNewSymmetricKeyEvery=", "keyExchangeMinIntervalSecs=", "AIRGAP_RESEND_ENCRYPTION", "AIRGAP_RESEND_PUBLIC_KEY_FILE"} {
			if strings.Contains(string(data), removed) {
				t.Errorf("%s still writes removed setting %s", path, removed)
			}
		}
	}
}

func TestLoadRejectsActiveLegacyUDPSettings(t *testing.T) {
	for name, content := range map[string]string{
		"upstream-1.properties":   "encryption=true\n",
		"resend-1.properties":     "publicKeyFile=/old.pem\n",
		"downstream-1.properties": "privateKeyFiles=/old/*.pem\n",
		"upstream-1.env":          "AIRGAP_UPSTREAM_ENCRYPTION=true\n",
		"resend-1.env":            "AIRGAP_RESEND_PUBLIC_KEY_FILE=/old.pem\n",
		"downstream-1.env":        "AIRGAP_DOWNSTREAM_PRIVATE_KEY_GLOB=/old/*.pem\n",
	} {
		dir := t.TempDir()
		writeFile(t, dir, name, content)
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "removed legacy") {
			t.Errorf("%s must fail instead of silently downgrading: %v", name, err)
		}
	}
}
func TestLoadUsesHighestGenerationPerComponent(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-3.properties", "id=old\n")
	writeFile(t, dir, "upstream-3.env", "AIRGAP_UPSTREAM_NIC=eth9\n")
	writeFile(t, dir, "upstream-5.properties", "id=new\n")
	writeFile(t, dir, "downstream-2.env", "AIRGAP_DOWNSTREAM_ID=down\n")
	writeFile(t, dir, "dedup-7.env", "GAP_TOPIC=holes\n")
	writeFile(t, dir, "notes-9.env", "garbage\n")
	writeFile(t, dir, "upstream-x.env", "garbage\n")
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Next != 8 {
		t.Fatalf("Next = %d, want 8", loaded.Next)
	}
	if got := loaded.Values["upstream"]["id"]; got != "new" {
		t.Fatalf("upstream id = %q", got)
	}
	if got := loaded.Values["upstream"]["nic"]; got != "" {
		t.Fatalf("older generation file must be ignored, nic = %q", got)
	}
	if loaded.Values["downstream"]["id"] != "down" || loaded.Values["dedup"]["GAP_TOPIC"] != "holes" {
		t.Fatalf("values = %v %v", loaded.Values["downstream"]["id"], loaded.Values["dedup"]["GAP_TOPIC"])
	}
	if loaded.Generations["upstream"] != 5 || loaded.Generations["resend"] != 0 {
		t.Fatalf("generations = %v", loaded.Generations)
	}
}

func TestLoadRejectsMalformedSelectedFile(t *testing.T) {
	for name, content := range map[string]string{
		"upstream-2.properties": "unknownSetting=1\n",
		"downstream-1.env":      "AIRGAP_DOWNSTREAM_ID='broken\n",
		"create-4.properties":   "limit\n",
		"dedup-1.env":           "WINDOW_SIZE=notanumber\n",
	} {
		dir := t.TempDir()
		writeFile(t, dir, name, content)
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func TestLoadIgnoresMalformedOlderGeneration(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "broken line\n")
	writeFile(t, dir, "upstream-2.properties", "id=ok\n")
	if _, err := Load(dir); err != nil {
		t.Fatal(err)
	}
}

func TestLoadEnvironmentOverridesPropertiesAndWarns(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "nic=eth0\nlogFileName=/var/log/a.log\n")
	writeFile(t, dir, "upstream-1.env", "AIRGAP_UPSTREAM_NIC=eth1\nAIRGAP_UPSTREAM_LOG_FILE_NAME=\n")
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Values["upstream"]["nic"] != "eth1" {
		t.Fatalf("env must override properties, nic = %q", loaded.Values["upstream"]["nic"])
	}
	// Without the opt-in, an empty environment value does not override.
	if loaded.Values["upstream"]["logFileName"] != "/var/log/a.log" {
		t.Fatalf("logFileName = %q", loaded.Values["upstream"]["logFileName"])
	}
	warnings := strings.Join(loaded.Warnings, "\n")
	if !strings.Contains(warnings, "AIRGAP_UPSTREAM_NIC") || !strings.Contains(warnings, "nic") {
		t.Fatalf("warnings = %q", warnings)
	}
	if strings.Contains(warnings, "eth0") || strings.Contains(warnings, "eth1") {
		t.Fatalf("warnings must not print values: %q", warnings)
	}

	writeFile(t, dir, "upstream-2.properties", "logFileName=/var/log/a.log\n")
	writeFile(t, dir, "upstream-2.env", "AIRGAP_UPSTREAM_EMPTY_ENV_OVERRIDES=true\nAIRGAP_UPSTREAM_LOG_FILE_NAME=\n")
	loaded, err = Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Values["upstream"]["logFileName"] != "" {
		t.Fatalf("opted-in empty env must override, got %q", loaded.Values["upstream"]["logFileName"])
	}
}

func TestLoadRecoversPreservedComments(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "upstream-1.properties", "transport=tcp\n# airgap-configure: udpAuthRecipientDN=CN=down\n")
	writeFile(t, dir, "downstream-1.env", "# airgap-configure: AIRGAP_DOWNSTREAM_TCP_TLS_CA_FILE=/ca.pem\n")
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Values["upstream"]["udpAuthRecipientDN"] != "CN=down" || loaded.Values["downstream"]["tcpTLSCAFile"] != "/ca.pem" {
		t.Fatalf("preserved values not recovered")
	}
}

func TestLoadAcceptsDeprecatedAlias(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "downstream-1.properties", "topic=status\n")
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Values["downstream"]["internalTopic"] != "status" {
		t.Fatalf("internalTopic = %q", loaded.Values["downstream"]["internalTopic"])
	}
}

func TestWriteCreatesOwnerOnlyFilesAndRoundTrips(t *testing.T) {
	dir := t.TempDir()
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Values["upstream"]["udpAuthSenderDN"] = "O=Example\\, Inc.,CN=up"
	loaded.Values["upstream"]["id"] = "it's $up"
	loaded.Values["dedup"]["KAFKA_SASL_JAAS_CONFIG"] = "secret value"
	paths, err := Write(dir, loaded.Next, loaded.Values, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"upstream-1.properties", "upstream-1.env", "resend-1.properties", "resend-1.env",
		"downstream-1.properties", "downstream-1.env", "create-1.properties", "create-1.env", "dedup-1.env"}
	if len(paths) != len(want) {
		t.Fatalf("paths = %v", paths)
	}
	for _, name := range want {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v", name, info.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "dedup-1.properties")); !os.IsNotExist(err) {
		t.Fatal("dedup is environment-only")
	}
	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.Next != 2 {
		t.Fatalf("Next = %d", again.Next)
	}
	for _, c := range Components() {
		for key, value := range loaded.Values[c.Name] {
			if again.Values[c.Name][key] != value {
				t.Fatalf("%s.%s = %q after reload, want %q", c.Name, key, again.Values[c.Name][key], value)
			}
		}
	}
	if len(again.Warnings) != 0 {
		t.Fatalf("a consistent set must not warn: %v", again.Warnings)
	}
}

func TestWriteNeverOverwritesAndCleansUp(t *testing.T) {
	dir := t.TempDir()
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "create-1.env", "keep me\n")
	if _, err := Write(dir, 1, loaded.Values, Options{}); err == nil {
		t.Fatal("existing file must not be overwritten")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "create-1.env"))
	if string(data) != "keep me\n" {
		t.Fatal("existing file changed")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("incomplete files left behind: %v", names)
	}
}

func TestCheckDirectory(t *testing.T) {
	if err := CheckDirectory(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing directory must fail")
	}
	file := filepath.Join(t.TempDir(), "file")
	writeFile(t, filepath.Dir(file), "file", "")
	if err := CheckDirectory(file); err == nil {
		t.Fatal("a file is not a directory")
	}
	if os.Geteuid() != 0 {
		ro := t.TempDir()
		if err := os.Chmod(ro, 0o500); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(ro, 0o700)
		if err := CheckDirectory(ro); err == nil {
			t.Fatal("read-only directory must fail")
		}
	}
	if err := CheckDirectory(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
