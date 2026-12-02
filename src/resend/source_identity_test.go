package resend

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sitia.nu/airgap/src/protocol"
)

type sourceResendKafka struct {
	mockKafkaClient
	offsetTopics []string
	readTopics   []string
}

func (m *sourceResendKafka) GetLastOffset(_ string, topic string, _ int) (int64, error) {
	m.offsetTopics = append(m.offsetTopics, topic)
	return 1, nil
}

func (m *sourceResendKafka) ReadToEndPartition(_ int, _ context.Context, _ string, topic string, _ string, _ int64,
	deliver func(string, []byte, time.Time, []byte) bool) error {
	m.readTopics = append(m.readTopics, topic)
	deliver(topic+"_0_1", nil, time.Now(), []byte("recovered"))
	return nil
}

func TestSourceIdentityResendRejectsUnsafeScope(t *testing.T) {
	for _, spec := range []struct {
		id, topic string
	}{
		{"", "133742_topic"},
		{"bad_id", "133742_topic"},
		{"133742", "topic"},
		{"133742", "133742_bad_topic"},
	} {
		conf := baseResendConfig()
		conf.sourceIDEnabled, conf.sourceID, conf.resendFileName = true, spec.id, "bundle.json"
		_, _, err := sourceScopedFilter(JsonFilter{Results: []GapResult{{Topic: spec.topic}}}, conf)
		if err == nil {
			t.Errorf("accepted id=%q topic=%q", spec.id, spec.topic)
		}
	}
	legacy := JsonFilter{Type: "all", Results: []GapResult{{Topic: "old_topic"}}}
	result, skipped, err := sourceScopedFilter(legacy, baseResendConfig())
	if err != nil || skipped != 0 || len(result.Results) != 1 || result.Results[0].Topic != "old_topic" {
		t.Fatalf("disabled mode changed legacy bundle: %+v, %d, %v", result, skipped, err)
	}
}

func TestSourceIdentityResendScopesBundleAndPreservesID(t *testing.T) {
	testSourceIdentityResend(t, "", "topic")
}

func TestSourceIdentityResendReversesTopicTranslation(t *testing.T) {
	testSourceIdentityResend(t, "topicTranslations={\"topic\":\"renamed\"}\n", "renamed")
}

func testSourceIdentityResend(t *testing.T, translations, wireTopic string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "resend.properties")
	if err := os.WriteFile(path, []byte("sourceIdEnabled=true\nsourceId=133742\n"+translations), 0600); err != nil {
		t.Fatal(err)
	}
	conf, err := readParameters(path, baseResendConfig())
	if err != nil {
		t.Fatal(err)
	}
	conf.resendFileName = filepath.Join(dir, "gaps.json")
	if err := os.WriteFile(conf.resendFileName, []byte(`{"type":"all","results":[
		{"topic":"133742_`+wireTopic+`","partition":0,"gaps":[[1,1]]},
		{"topic":"987654_`+wireTopic+`","partition":0,"gaps":[[1,1]]}
	]}`), 0600); err != nil {
		t.Fatal(err)
	}
	conf.to = "9999-12-31T23:59:59Z"
	client, transport := &sourceResendKafka{}, &mockUDPClient{}
	done := make(chan struct{})
	go RunResend(client, transport, conf, done)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("resend did not stop")
	}
	if len(client.offsetTopics) != 1 || client.offsetTopics[0] != "topic" ||
		len(client.readTopics) != 1 || client.readTopics[0] != "topic" {
		t.Fatalf("source mapping: offsets=%v reads=%v", client.offsetTopics, client.readTopics)
	}
	cache := protocol.CreateMessageCache()
	found := false
	for _, packet := range transport.sent {
		_, id, payload, err := protocol.ParseMessage(packet, cache)
		if err != nil {
			t.Fatal(err)
		}
		if string(payload) == "recovered" {
			found = true
			if id != "133742_"+wireTopic+"_0_1" {
				t.Fatalf("resend ID = %q", id)
			}
		}
	}
	if !found {
		t.Fatal("no recovered event was transmitted")
	}
}
