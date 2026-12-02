package upstream

import (
	"context"
	"os"
	"path/filepath"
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

func TestSourceIdentityDefaultsWithoutPersistentState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "upstream.properties")
	if err := os.WriteFile(path, []byte("sourceIdEnabled=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	saved := config
	t.Cleanup(func() { config = saved })
	for range 2 {
		conf, err := ReadParameters(path, DefaultConfiguration())
		if err != nil {
			t.Fatal(err)
		}
		if err := conf.resolveSourceIdentity(); err != nil {
			t.Fatalf("default source identity required enrolment: %v", err)
		}
		SetConfig(conf)
		if got := transformMessageID("transfer_0_42"); got != "default_transfer_0_42" {
			t.Fatalf("default source event ID = %q", got)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("source configuration created persistent state: entries=%v error=%v", entries, err)
	}
}

func TestSourceIdentityRejectsRemovedEnrolmentSettings(t *testing.T) {
	for _, setting := range []string{"sourceIdFile=source-id", "sourceIdConfirmed=133742"} {
		t.Run(setting, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "upstream.properties")
			if err := os.WriteFile(path, []byte(setting+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadParameters(path, DefaultConfiguration()); err == nil {
				t.Fatal("removed identity-enrolment setting was silently accepted")
			}
		})
	}
}

func TestSourceIdentityRejectsInvalidConfiguration(t *testing.T) {
	for _, id := range []string{"", "bad_id", ".", "..", "contains space", strings.Repeat("x", 65)} {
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
