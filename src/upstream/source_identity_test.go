package upstream

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"sitia.nu/airgap/src/protocol"
)

func TestSourceIdentityConfiguredEventID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("sourceIdEnabled=true\nsourceId=133742\n"), 0600); err != nil {
		t.Fatal(err)
	}
	conf, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	conf.partitionStartValue = 2
	conf.topicTranslations = `{"transfer":"renamed"}`
	conf.translations = map[string]string{"transfer": "renamed"}
	saved := config
	t.Cleanup(func() { config = saved })
	SetConfig(conf)
	if got := transformMessageID("transfer_1_99"); got != "133742_renamed_3_99" {
		t.Fatalf("source event ID = %q, want 133742_renamed_3_99", got)
	}
}

func TestSourceIdentityTopicPatternConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("sourceIdEnabled=true\nsourceId=133742\ntopicPattern=^transfer.*$\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadParameters(path, DefaultConfiguration()); err != nil {
		t.Fatal(err)
	}
}

func TestSourceIdentityGeneratedRequiresExactConfirmation(t *testing.T) {
	conf := DefaultConfiguration()
	conf.sourceIDEnabled = true
	conf.sourceIDFile = filepath.Join(t.TempDir(), "source-id")
	if err := conf.resolveSourceIdentity(); err == nil || !strings.Contains(err.Error(), "verify uniqueness") {
		t.Fatalf("generation must stop before transmission: %v", err)
	}
	data, err := os.ReadFile(conf.sourceIDFile)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(string(data))
	if !regexp.MustCompile(`^[1-9][0-9]{5}$`).MatchString(id) {
		t.Fatalf("generated identity = %q", id)
	}
	info, err := os.Stat(conf.sourceIDFile)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("source identity permissions = %v, error %v", info, err)
	}
	if err := conf.resolveSourceIdentity(); err == nil {
		t.Fatal("restart accepted unconfirmed identity")
	}
	conf.sourceIDConfirmed = id
	for i := 0; i < 2; i++ {
		conf.sourceID = ""
		if err := conf.resolveSourceIdentity(); err != nil || conf.sourceID != id {
			t.Fatalf("restart identity=%q, err=%v; want %s", conf.sourceID, err, id)
		}
	}
	conf.sourceID = ""
	if err := os.Remove(conf.sourceIDFile); err != nil {
		t.Fatal(err)
	}
	if err := conf.resolveSourceIdentity(); err == nil || !strings.Contains(err.Error(), "restore") {
		t.Fatalf("missing confirmed identity was replaced: %v", err)
	}
	if _, err := os.Stat(conf.sourceIDFile); !os.IsNotExist(err) {
		t.Fatalf("missing confirmed file was recreated: %v", err)
	}
}

func TestSourceIdentityRejectsInvalidConfiguration(t *testing.T) {
	for _, id := range []string{"bad_id", ".", "..", "contains space", strings.Repeat("x", 65)} {
		conf := DefaultConfiguration()
		conf.sourceIDEnabled, conf.sourceID = true, id
		if err := conf.resolveSourceIdentity(); err == nil {
			t.Errorf("accepted sourceId %q", id)
		}
	}
	conf := DefaultConfiguration()
	if _, err := conf.setSourceSetting("sourceIdEnabled", "maybe"); err == nil {
		t.Fatal("accepted invalid sourceIdEnabled")
	}
	t.Setenv("AIRGAP_UPSTREAM_SOURCE_ID", "133742")
	t.Setenv("AIRGAP_UPSTREAM_SOURCE_ID_ENABLED", "true")
	conf = parseCommandLineOverrides([]string{"--sourceId=987654"}, overrideConfiguration(conf))
	if err := conf.resolveSourceIdentity(); err != nil || conf.sourceID != "987654" {
		t.Fatalf("source identity overrides: %+v, %v", conf.sourceID, err)
	}
}

func TestSourceIdentityAllEventPayloads(t *testing.T) {
	saved := config
	t.Cleanup(func() { config = saved })
	for _, encrypted := range []bool{false, true} {
		for _, kind := range []string{"normal", "empty", "lost"} {
			t.Run(fmtSourceCase(encrypted, kind), func(t *testing.T) {
				config = DefaultConfiguration()
				config.sourceIDEnabled, config.sourceID = true, "133742"
				config.payloadSize = 1400
				config.encryption = encrypted
				config.key = []byte("0123456789abcdef0123456789abcdef")
				config.lostEventDirectory = ""
				payload := []byte("event")
				if kind == "empty" {
					payload = []byte{}
				}
				if kind == "lost" {
					config.maxEventBytes = 1
				}
				transport := &captureTransport{}
				if !kafkaHandlerWithContext(context.Background(), time.Time{}, transport,
					"transfer_0_7", nil, time.Now(), payload) {
					t.Fatal("event was not delivered")
				}
				cache := protocol.CreateMessageCache()
				found := false
				for _, packet := range transport.messages {
					kindByte, id, body, err := protocol.ParseMessage(packet, cache)
					if err != nil {
						t.Fatal(err)
					}
					if protocol.IsMessageType(kindByte, protocol.TYPE_STATUS) || body == nil {
						continue
					}
					found = true
					if id != "133742_transfer_0_7" {
						t.Fatalf("event identity = %q", id)
					}
					if encrypted {
						body, err = protocol.Decrypt(body, config.key)
						if err != nil {
							t.Fatal(err)
						}
					}
					if kind == "lost" && !strings.HasPrefix(string(body), lostEventPrefix) {
						t.Fatalf("missing lost event guard: %q", body)
					}
				}
				if !found {
					t.Fatal("no data event captured")
				}
			})
		}
	}
}

func fmtSourceCase(encrypted bool, kind string) string {
	if encrypted {
		return "encrypted/" + kind
	}
	return "cleartext/" + kind
}
