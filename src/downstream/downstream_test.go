package downstream

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/protocol"
)

type recordedEvent struct {
	key       string
	topic     string
	partition int32
	payload   []byte
}

type recordingWriter struct{ events []recordedEvent }

func (w *recordingWriter) Write(key, topic string, partition int32, payload []byte) error {
	w.events = append(w.events, recordedEvent{key, topic, partition, append([]byte(nil), payload...)})
	return nil
}

func TestSourceIdentityRouting(t *testing.T) {
	savedConfig, savedWriter := config, kafkaWriter
	t.Cleanup(func() { config, kafkaWriter = savedConfig, savedWriter })
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("sourceIdEnabled=true\nrawTopicPrefix=raw\n"), 0600); err != nil {
		t.Fatal(err)
	}
	conf, err := readConfigurationFile(path, defaultConfiguration(), false)
	if err != nil {
		t.Fatal(err)
	}
	conf.topic = "fallback"
	SetConfig(conf)
	writer := &recordingWriter{}
	kafkaWriter = writer
	for _, id := range []string{"1337_transfer_2_42", "other_transfer_1_42", "transfer_0_2", "1337_transfer_-1_42"} {
		packets, err := protocol.FormatMessageChecked(protocol.TYPE_CLEARTEXT, id, []byte("event"), 1500)
		if err != nil {
			t.Fatal(err)
		}
		for _, packet := range packets {
			handleUdpMessage(packet)
		}
	}
	want := []recordedEvent{
		{"1337_transfer_2_42", "raw-1337-transfer", 2, []byte("event")},
		{"other_transfer_1_42", "raw-other-transfer", 1, []byte("event")},
		{"transfer_0_2", "transfer", 0, []byte("event")},
	}
	if !reflect.DeepEqual(writer.events, want) {
		t.Fatalf("routed events = %#v, want %#v", writer.events, want)
	}
}

func TestSourceIdentityRoutingConfiguration(t *testing.T) {
	conf := defaultConfiguration()
	if conf.sourceIDEnabled || conf.rawTopicPrefix != "raw" {
		t.Fatal("source routing must be disabled by default with the raw prefix")
	}
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("sourceIdEnabled=true\nrawTopicPrefix=raw-file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var err error
	conf, err = readConfigurationFile(path, conf, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_SOURCE_ID_ENABLED", "false")
	t.Setenv("AIRGAP_DOWNSTREAM_RAW_TOPIC_PREFIX", "raw-env")
	conf = overrideConfiguration(conf)
	conf = parseCommandLineOverrides([]string{"--sourceIdEnabled=true", "--rawTopicPrefix=raw_cli"}, conf)
	if !conf.sourceIDEnabled || conf.rawTopicPrefix != "raw_cli" {
		t.Fatalf("configuration overrides not applied: enabled=%t prefix=%q", conf.sourceIDEnabled, conf.rawTopicPrefix)
	}
	topic, partition, err := sourceRoute([]string{"1337", "transfer", "2", "42"}, conf.rawTopicPrefix)
	if err != nil || topic != "raw_cli-1337-transfer" || partition != 2 {
		t.Fatalf("configured prefix routing: topic=%q partition=%d err=%v", topic, partition, err)
	}
}

func TestSourceIdentityRequiresTopicProvisioner(t *testing.T) {
	savedConfig := config
	t.Cleanup(func() { config = savedConfig })
	config = defaultConfiguration()
	config.sourceIDEnabled = true
	producer := &statusProducer{records: make(chan *kgo.Record, 1)}
	kafka.SetProducer(producer, 1)
	t.Cleanup(kafka.CloseProducer)
	adapter := NewKafkaAdapter()
	if err := adapter.Write("1337_transfer_0_1", "raw-1337-transfer", 0, []byte("event")); err == nil {
		t.Fatal("source event was queued without verifying its raw topic")
	}
}

func TestRejectsRemovedUDPEncryptionFrames(t *testing.T) {
	savedConfig, savedWriter := config, kafkaWriter
	t.Cleanup(func() { config, kafkaWriter = savedConfig, savedWriter })
	config = defaultConfiguration()
	writer := &recordingWriter{}
	kafkaWriter = writer
	for _, kind := range []uint8{protocol.TYPE_MESSAGE, protocol.TYPE_MESSAGE | protocol.TYPE_COMPRESSED_GZIP, protocol.TYPE_KEY_EXCHANGE} {
		packets, err := protocol.FormatMessageChecked(kind, "transfer_0_1", []byte("legacy ciphertext"), 1500)
		if err != nil {
			t.Fatal(err)
		}
		for _, packet := range packets {
			handleUdpMessage(packet)
		}
	}
	if len(writer.events) != 0 {
		t.Fatalf("removed encrypted traffic was delivered: %#v", writer.events)
	}
	packets, err := protocol.FormatMessageChecked(protocol.TYPE_CLEARTEXT, "transfer_0_2", []byte("plaintext"), 1500)
	if err != nil {
		t.Fatal(err)
	}
	for _, packet := range packets {
		handleUdpMessage(packet)
	}
	if len(writer.events) != 1 || string(writer.events[0].payload) != "plaintext" {
		t.Fatalf("plaintext delivery no longer works: %#v", writer.events)
	}
}

// OBS: Before running the fuzzer, disable the checksum test in parser.go ParseMessage
func FuzzUdpMessageHandler(f *testing.F) {
	f.Fuzz(func(t *testing.T, packet []byte) {
		kafkaWriter = NewNullAdapter()
		handleUdpMessage(packet)
	})
}
