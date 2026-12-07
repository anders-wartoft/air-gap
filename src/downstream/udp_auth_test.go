package downstream

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sitia.nu/airgap/src/internal/udpauthtest"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udpauth"
)

// authenticatedPair provisions a pinned upstream/downstream pair and returns
// a sender plus the downstream configuration accepting it.
func authenticatedPair(t *testing.T) (*udpauth.Sender, TransferConfiguration) {
	t.Helper()
	f := udpauthtest.Pair(t)
	sc, err := f.Sender.SenderConfig(1400)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := udpauth.NewSender(sc)
	if err != nil {
		t.Fatal(err)
	}
	c := defaultConfiguration()
	c.udpAuth = f.Receiver
	return sender, c
}

type statusRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (r *statusRecorder) record(msg []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, string(msg))
}

func (r *statusRecorder) joined() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.msgs, "\n")
}

func TestAuthenticatedUDPDelivery(t *testing.T) {
	savedConfig, savedWriter, savedSink := config, kafkaWriter, udpAuthStatusSink
	t.Cleanup(func() {
		config, kafkaWriter, udpAuthStatusSink = savedConfig, savedWriter, savedSink
		stopUDPAuth()
	})
	sender, c := authenticatedPair(t)
	statuses := &statusRecorder{}
	udpAuthStatusSink = statuses.record
	SetConfig(c)
	writer := &recordingWriter{}
	kafkaWriter = writer
	if err := startUDPAuth(c); err != nil {
		t.Fatal(err)
	}

	// Legacy datagrams are rejected by an authenticated listener.
	legacy, err := protocol.FormatMessageChecked(protocol.TYPE_CLEARTEXT, "transfer_0_1", []byte("legacy"), 1400)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range legacy {
		handleUdpMessage(p)
	}

	for _, d := range sender.Tick() {
		handleUdpMessage(d)
	}
	datagrams, err := sender.Encode("transfer_0_2", []byte("authenticated"), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range datagrams {
		handleUdpMessage(d)
	}
	handleUdpMessage(udpauth.EncodeStatus(udpauth.CategoryCertificate, udpauth.SeverityWarning, "sender certificate expired", 1400))

	if len(writer.events) != 1 || writer.events[0].key != "transfer_0_2" || writer.events[0].topic != "transfer" ||
		string(writer.events[0].payload) != "authenticated" {
		t.Fatalf("events = %#v", writer.events)
	}
	got := statuses.joined()
	if !strings.Contains(got, "unauthenticated category=certificate severity=warning") || !strings.Contains(got, "sender certificate expired") {
		t.Fatalf("STATUS output = %q", got)
	}
}

func TestAuthenticatedUDPReportsMissingRecipientKey(t *testing.T) {
	savedSink := udpAuthStatusSink
	t.Cleanup(func() { udpAuthStatusSink = savedSink; stopUDPAuth() })
	_, c := authenticatedPair(t)
	os.Remove(filepath.Join(c.udpAuth.IdentityDir, "recipient.key"))
	statuses := &statusRecorder{}
	udpAuthStatusSink = statuses.record
	if err := startUDPAuth(c); err != nil {
		t.Fatal(err)
	}
	if got := statuses.joined(); !strings.Contains(got, "severity=error") || !strings.Contains(got, "no usable recipient certificate") {
		t.Fatalf("missing recipient key must be reported locally, got %q", got)
	}
}
