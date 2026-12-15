package upstream

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sitia.nu/airgap/src/internal/udpauthtest"
	"sitia.nu/airgap/src/udpauth"
)

// lockedTransport is a concurrency-safe capture for the background ticker.
type lockedTransport struct {
	mu   sync.Mutex
	msgs [][]byte
}

func (l *lockedTransport) SendMessage(m []byte) error { return l.SendMessages([][]byte{m}) }
func (l *lockedTransport) SendMessages(ms [][]byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range ms {
		l.msgs = append(l.msgs, append([]byte(nil), m...))
	}
	return nil
}
func (l *lockedTransport) Close() error { return nil }
func (l *lockedTransport) snapshot() [][]byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([][]byte(nil), l.msgs...)
}

func authConfig(t *testing.T, f udpauthtest.Fixture) TransferConfiguration {
	t.Helper()
	c := DefaultConfiguration()
	c.udpAuth = f.Sender
	c.transport = "udp"
	c.payloadSize = 1400
	c.lostEventDirectory = t.TempDir()
	c.lostEventGuard = true
	return c
}

func useAuthConfig(t *testing.T, c TransferConfiguration, transport TransportClient) {
	t.Helper()
	saved := config
	config = c
	t.Cleanup(func() {
		stopUDPAuth()
		config = saved
	})
	if err := startUDPAuth(context.Background(), c, transport, int(c.payloadSize)); err != nil {
		t.Fatal(err)
	}
}

func receiveAll(t *testing.T, r *udpauth.Receiver, msgs [][]byte) (map[string][]byte, []udpauth.Status) {
	t.Helper()
	got := map[string][]byte{}
	var statuses []udpauth.Status
	for _, m := range msgs {
		res, err := r.Handle(m)
		if err != nil {
			t.Fatalf("receiver rejected upstream datagram: %v", err)
		}
		switch res.Kind {
		case udpauth.ResultMessage:
			got[res.ID] = append([]byte(nil), res.Payload...)
		case udpauth.ResultStatus:
			statuses = append(statuses, res.Status)
		}
	}
	return got, statuses
}

func TestUpstreamSendsAuthenticatedData(t *testing.T) {
	f := udpauthtest.Pair(t)
	transport := &lockedTransport{}
	useAuthConfig(t, authConfig(t, f), transport)

	payload := bytes.Repeat([]byte("authenticated "), 400) // several fragments
	if !kafkaHandlerWithContext(context.Background(), time.Time{}, transport, "t_0_1", nil, time.Now(), payload) {
		t.Fatal("event must be delivered once a traffic key is ready")
	}
	got, _ := receiveAll(t, f.NewReceiver(t), transport.snapshot())
	if !bytes.Equal(got["t_0_1"], payload) {
		t.Fatalf("received %d bytes for t_0_1, want %d", len(got["t_0_1"]), len(payload))
	}
}

func TestUpstreamStatusUsesAuthenticatedEnvelope(t *testing.T) {
	f := udpauthtest.Pair(t)
	c := authConfig(t, f)
	msgs, err := formatStatus(c, udpauth.CategoryStartup, udpauth.SeverityInfo, []byte("Upstream starting up"))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("formatStatus = %d messages, %v", len(msgs), err)
	}
	st, err := udpauth.DecodeStatus(msgs[0])
	if err != nil || string(st.Payload) != "Upstream starting up" || st.Category != udpauth.CategoryStartup {
		t.Fatalf("DecodeStatus = %+v, %v", st, err)
	}
	if err := sendMemoryStallStatus(&lockedTransport{}, c, "stall"); err != nil {
		t.Fatal(err)
	}
}

func TestUpstreamPausesWithoutRecipientCertificate(t *testing.T) {
	f := udpauthtest.Pair(t)
	if err := os.Remove(filepath.Join(f.Dirs["up-recip"], "recipient.crt")); err != nil {
		t.Fatal(err)
	}
	transport := &lockedTransport{}
	c := authConfig(t, f)
	useAuthConfig(t, c, transport)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if kafkaHandlerWithContext(ctx, time.Time{}, transport, "t_0_1", nil, time.Now(), []byte("x")) {
		t.Fatal("event must stay unacknowledged while no traffic key is usable")
	}
	var problem string
	for _, m := range transport.snapshot() {
		st, err := udpauth.DecodeStatus(m)
		if err != nil {
			t.Fatalf("only authenticated-envelope STATUS may be sent while paused: %v", err)
		}
		problem += string(st.Payload)
	}
	if !strings.Contains(problem, "no usable recipient certificate") {
		t.Fatalf("paused condition must be reported by STATUS; got %q", problem)
	}
	assertNoLostEvents(t, c.lostEventDirectory)
}

func TestUpstreamLeavesUnfittableIDUnacknowledged(t *testing.T) {
	f := udpauthtest.Pair(t)
	transport := &lockedTransport{}
	c := authConfig(t, f)
	// Smallest payload the sender accepts: one exchange fragment header plus
	// one Merkle proof level and one data byte.
	minPayload := udpauth.ExchangeFragmentHeaderSize + 32 + 1
	c.payloadSize = uint16(minPayload)
	useAuthConfig(t, c, transport)
	// The message ID alone exceeds the data capacity of a datagram.
	id := strings.Repeat("t", minPayload-udpauth.DataOverhead) + "_0_1"
	if kafkaHandlerWithContext(context.Background(), time.Time{}, transport, id, nil, time.Now(), []byte("x")) {
		t.Fatal("an ID that cannot fit must leave the event unacknowledged")
	}
	assertNoLostEvents(t, c.lostEventDirectory)
}

func TestUpstreamUDPAuthStartIsNoopWhenDisabled(t *testing.T) {
	transport := &lockedTransport{}
	c := DefaultConfiguration()
	c.payloadSize = 1400
	useAuthConfig(t, c, transport)
	if _, err := encodeForTransport("t_0_1", []byte("x"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := udpauth.DecodeStatus(mustStatus(t)); !errors.Is(err, udpauth.ErrNotAGAU) {
		t.Fatalf("legacy STATUS expected when disabled, got %v", err)
	}
}

func mustStatus(t *testing.T) []byte {
	t.Helper()
	msgs, err := formatStatus(config, udpauth.CategoryGeneral, udpauth.SeverityInfo, []byte("hello"))
	if err != nil || len(msgs) == 0 {
		t.Fatal(err)
	}
	return msgs[0]
}

func assertNoLostEvents(t *testing.T, dir string) {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("security pauses must not create lost-event guards; found %d files", len(entries))
	}
}
