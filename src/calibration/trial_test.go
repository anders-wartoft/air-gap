package calibration

import (
	"reflect"
	"strings"
	"testing"

	"sitia.nu/airgap/src/configure"
)

func propertyMap(t *testing.T, data []byte) map[string]string {
	t.Helper()
	entries, _, err := configure.ParseProperties(data)
	if err != nil {
		t.Fatalf("trial properties do not parse: %v\n%s", err, data)
	}
	out := map[string]string{}
	for _, e := range entries {
		if _, dup := out[e.Name]; dup {
			t.Fatalf("duplicate key %s in\n%s", e.Name, data)
		}
		out[e.Name] = e.Value
	}
	return out
}

const upstreamProps = `# upstream
id=up
transport=udp
topic=logs,metrics
topicPattern=false
kafkaChannelBufferSize=8
logFileName=/var/log/airgap/upstream.log
deliverFilter=1,2
inputFilterRules=drop:.*
udpAuthCertDir=/etc/airgap/certs
udpAuthKeyPassword=secret
# airgap-configure: tcpTLSCertFile=/etc/airgap/tls.crt
# airgap-configure: tcpTLSKeyFile=/etc/airgap/tls.key
# airgap-configure: tcpAckMode=16
bootstrapServers=kafka:9092
`

func TestUpstreamTrialProperties(t *testing.T) {
	data, err := TrialProperties([]byte(upstreamProps), UpstreamSide, map[string]string{
		"transport": "tcp", "topic": "logs", "topicPattern": "false", "kafkaChannelBufferSize": "32", "tcpAckMode": "0",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := propertyMap(t, data)
	want := map[string]string{
		"id": "up", "transport": "tcp", "topic": "logs", "topicPattern": "false", "kafkaChannelBufferSize": "32",
		"tcpAckMode": "0", "bootstrapServers": "kafka:9092",
		"tcpTLSCertFile": "/etc/airgap/tls.crt", "tcpTLSKeyFile": "/etc/airgap/tls.key",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("trial properties\n got %v\nwant %v", got, want)
	}
	if strings.Contains(string(data), "secret") {
		t.Fatal("udpAuth secrets copied into the trial file")
	}
}

func TestUDPTrialDoesNotRecoverTLS(t *testing.T) {
	data, err := TrialProperties([]byte(upstreamProps), UpstreamSide, map[string]string{"transport": "udp"})
	if err != nil {
		t.Fatal(err)
	}
	if got := propertyMap(t, data); got["tcpTLSCertFile"] != "" || got["transport"] != "udp" {
		t.Fatalf("udp trial properties: %v", got)
	}
}

func TestDownstreamTrialPropertiesKeepRouting(t *testing.T) {
	props := "id=down\ntransport=tcp\nbatchSize=4\nrawTopicPrefix=raw\nsourceIdEnabled=true\nudpAuthTrustDir=/etc/t\nlogFileName=/x\n"
	data, err := TrialProperties([]byte(props), DownstreamSide, map[string]string{"transport": "udp", "numWorkers": "2"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"id": "down", "transport": "udp", "numWorkers": "2", "batchSize": "4",
		"rawTopicPrefix": "raw", "sourceIdEnabled": "true"}
	if got := propertyMap(t, data); !reflect.DeepEqual(got, want) {
		t.Fatalf("downstream trial properties\n got %v\nwant %v", got, want)
	}
}

func TestTrialPropertiesRejectsUnsafeOverride(t *testing.T) {
	if _, err := TrialProperties([]byte("id=x\n"), UpstreamSide, map[string]string{"topic": "a\nbootstrapServers=evil"}); err == nil {
		t.Fatal("override with newline accepted")
	}
}

func TestTrialEnvironment(t *testing.T) {
	env := []string{
		"PATH=/bin",
		"AIRGAP_UPSTREAM_BOOTSTRAP_SERVERS=kafka:9092",
		"AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE=8",
		"AIRGAP_UPSTREAM_TCP_ACK_MODE=16",
		"AIRGAP_UPSTREAM_TCP_ACK_MAX_IN_FLIGHT=99",
		"AIRGAP_UPSTREAM_UDP_AUTH_KEY_PASSWORD=secret",
		"AIRGAP_UPSTREAM_LOG_FILE_NAME=/var/log/x",
		"AIRGAP_UPSTREAM_TOPIC=a,b",
		"AIRGAP_DOWNSTREAM_BATCH_SIZE=1",
	}
	got := TrialEnvironment(env, "AIRGAP_UPSTREAM_", []string{"kafkaChannelBufferSize", "tcpAckMode", "tcpAckMaxInFlight", "topic"})
	want := []string{"PATH=/bin", "AIRGAP_UPSTREAM_BOOTSTRAP_SERVERS=kafka:9092", "AIRGAP_DOWNSTREAM_BATCH_SIZE=1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("trial environment\n got %v\nwant %v", got, want)
	}
}
