package downstream

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"sitia.nu/airgap/src/internal/tcpack"
	"sitia.nu/airgap/src/protocol"
)

type confirmedWrite struct {
	key      string
	complete func(error)
}

type confirmationWriter struct{ writes chan confirmedWrite }

type delayedACKWrite struct {
	net.Conn
	release <-chan struct{}
}

func (c delayedACKWrite) Write(data []byte) (int, error) {
	n, err := c.Conn.Write(data)
	<-c.release
	return n, err
}

func TestACKAdmissionWaitsForDeliveredACKCreditRelease(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	defer conn.Close()
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	settings := tcpack.Defaults()
	settings.Mode, settings.MaxInFlight = 1, 1
	session := &tcpACKSession{ctx: ctx, cancel: cancel, conn: delayedACKWrite{conn, release},
		settings: settings, slots: make(chan struct{}, 1), pending: make(map[string]*ackEvent)}
	if _, err := session.begin("first"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.written([]string{"first", "second"}) })
	written := make(chan error, 1)
	go func() { written <- session.writeACK([]string{"first"}) }()
	if _, err := tcpack.Read(peer); err != nil {
		close(release)
		t.Fatal(err)
	}
	admitted := make(chan error, 1)
	go func() {
		_, err := session.begin("second")
		admitted <- err
	}()
	select {
	case err := <-admitted:
		close(release)
		t.Fatalf("admission completed before ACK write released credit: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-admitted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("next event was not admitted after ACK credit release")
	}
}

func (w *confirmationWriter) Write(string, string, int32, []byte) error { return nil }

func (w *confirmationWriter) WriteConfirmed(key, _ string, _ int32, _ []byte, complete func(error)) error {
	w.writes <- confirmedWrite{key, complete}
	return nil
}

func ackTestConnection(t *testing.T, mode int) (net.Conn, *confirmationWriter, *TCPAdapter) {
	t.Helper()
	oldConfig, oldWriter := config, kafkaWriter
	config = defaultConfiguration()
	config.tcpAck.Mode = mode
	writer := &confirmationWriter{writes: make(chan confirmedWrite, 256)}
	kafkaWriter = writer
	receiver := NewTCPAdapter(config)
	server, client := net.Pipe()
	receiver.connections = map[net.Conn]struct{}{server: {}}
	receiver.activeConns.Add(1)
	receiver.wg.Add(1)
	go receiver.handleConnection(server, func([]byte) {}, make(chan struct{}))
	t.Cleanup(func() {
		client.Close()
		receiver.wg.Wait()
		config, kafkaWriter = oldConfig, oldWriter
		if len(receiver.ackSlots) != 0 {
			t.Errorf("closed ACK connection leaked %d event credits", len(receiver.ackSlots))
		}
	})
	return client, writer, receiver
}

func sendACKTestEvent(t *testing.T, conn net.Conn, client *tcpack.Client, id string) {
	t.Helper()
	if owner, err := client.Track(context.Background(), conn, id); err != nil || !owner {
		t.Fatalf("register %s: owner=%v error=%v", id, owner, err)
	}
	frames, err := protocol.FormatMessageChecked(protocol.TYPE_CLEARTEXT, id, []byte("event"), 1500)
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range frames {
		if _, err := conn.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
}

func TestACKTCPWaitsForKafkaAndFlushesPartialBatch(t *testing.T) {
	conn, writer, _ := ackTestConnection(t, 20)
	settings := tcpack.Defaults()
	settings.Mode = 20
	negotiated, err := tcpack.Handshake(conn, settings)
	if err != nil {
		t.Fatal(err)
	}
	client, err := tcpack.NewClient(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.Attach(conn, negotiated.Window)
	sendACKTestEvent(t, conn, client, "topic_0_0")
	produced := <-writer.writes
	conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if reply, err := tcpack.Read(conn); err == nil {
		t.Fatalf("socket acceptance caused a premature ACK: %+v", reply)
	}
	conn.SetReadDeadline(time.Now().Add(time.Second))
	start := time.Now()
	produced.complete(nil)
	reply, err := tcpack.Read(conn)
	if err != nil || reply.Kind != "ack" || len(reply.IDs) != 1 {
		t.Fatalf("Kafka-confirmed partial batch=%+v error=%v", reply, err)
	}
	if elapsed := time.Since(start); elapsed > 250*time.Millisecond {
		t.Fatalf("partial ACK waited for batch size 20: %s", elapsed)
	}
	if err := client.Receive(conn, reply); err != nil {
		t.Fatal(err)
	}
	if err := client.Wait(context.Background(), "topic_0_0"); err != nil {
		t.Fatal(err)
	}
}

func TestACKTCPKafkaFailurePreservesOnlyEarlierConfirmedEvents(t *testing.T) {
	conn, writer, _ := ackTestConnection(t, 20)
	settings := tcpack.Defaults()
	settings.Mode = 20
	if _, err := tcpack.Handshake(conn, settings); err != nil {
		t.Fatal(err)
	}
	client, err := tcpack.NewClient(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.Attach(conn)
	sendACKTestEvent(t, conn, client, "topic_0_0")
	sendACKTestEvent(t, conn, client, "topic_0_1")
	first, second := <-writer.writes, <-writer.writes
	first.complete(nil)
	second.complete(errors.New("Kafka unavailable"))
	conn.SetReadDeadline(time.Now().Add(time.Second))
	reply, err := tcpack.Read(conn)
	if err != nil || reply.Kind != "ack" || len(reply.IDs) != 1 || reply.IDs[0] != first.key {
		t.Fatalf("expected earlier Kafka-confirmed ACK, reply=%+v error=%v", reply, err)
	}
	if err := client.Receive(conn, reply); err != nil {
		t.Fatal(err)
	}
	rejection, err := tcpack.Read(conn)
	if err != nil || rejection.Kind != "error" {
		t.Fatalf("failed Kafka result was not rejected: %+v error=%v", rejection, err)
	}
	if err := client.Receive(conn, rejection); err == nil {
		t.Fatal("Kafka failure was accepted as a confirmation")
	}
	if err := client.Wait(context.Background(), first.key); err != nil {
		t.Fatalf("previously confirmed event was lost: %v", err)
	}
	if err := client.Wait(context.Background(), second.key); err == nil {
		t.Fatal("failed event was confirmed")
	}
}

func TestACKTCPDisabledPeerNeverFallsBackToSocketWrites(t *testing.T) {
	conn, writer, _ := ackTestConnection(t, 0)
	settings := tcpack.Defaults()
	settings.Mode = 20
	if _, err := tcpack.Handshake(conn, settings); err == nil {
		t.Fatal("ACK-requesting client negotiated a disabled peer")
	}
	if len(writer.writes) != 0 {
		t.Fatal("failed negotiation forwarded records to Kafka")
	}
}

func TestACKTCPLostReturnChannelDoesNotConfirmDelivery(t *testing.T) {
	conn, writer, _ := ackTestConnection(t, 20)
	settings := tcpack.Defaults()
	settings.Mode = 20
	settings.TimeoutMs = 100
	if _, err := tcpack.Handshake(conn, settings); err != nil {
		t.Fatal(err)
	}

	client, err := tcpack.NewClient(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.Attach(conn)
	sendACKTestEvent(t, conn, client, "topic_0_0")
	(<-writer.writes).complete(nil)
	// Do not read the return channel, even though Kafka production succeeded.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := client.Wait(ctx, "topic_0_0"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost ACK confirmed delivery or did not expire: %v", err)
	}
}

func TestACKTCPFragmentsCannotMixAcrossConnections(t *testing.T) {
	first, writer, receiver := ackTestConnection(t, 20)
	settings := tcpack.Defaults()
	settings.Mode = 20
	if _, err := tcpack.Handshake(first, settings); err != nil {
		t.Fatal(err)
	}
	server, second := net.Pipe()
	t.Cleanup(func() { second.Close() })
	receiver.closeMutex.Lock()
	receiver.connections[server] = struct{}{}
	receiver.closeMutex.Unlock()
	receiver.activeConns.Add(1)
	receiver.wg.Add(1)
	go receiver.handleConnection(server, func([]byte) {}, make(chan struct{}))
	if _, err := tcpack.Handshake(second, settings); err != nil {
		t.Fatal(err)
	}
	frames, err := protocol.FormatMessageChecked(protocol.TYPE_CLEARTEXT, "topic_0_0", []byte("0123456789abcdef"), 30)
	if err != nil || len(frames) != 2 {
		t.Fatalf("fragment fixture: parts=%d error=%v", len(frames), err)
	}
	if _, err := first.Write(frames[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Write(frames[1]); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writer.writes:
		t.Fatal("fragments from different TCP connections assembled one event")
	case <-time.After(20 * time.Millisecond):
	}
	if _, err := first.Write(frames[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Write(frames[0]); err != nil {
		t.Fatal(err)
	}
	(<-writer.writes).complete(nil)
	(<-writer.writes).complete(nil)
	for _, conn := range []net.Conn{first, second} {
		conn.SetReadDeadline(time.Now().Add(time.Second))
		reply, err := tcpack.Read(conn)
		if err != nil || reply.Kind != "ack" || len(reply.IDs) != 1 || reply.IDs[0] != "topic_0_0" {
			t.Fatalf("connection-scoped ACK=%+v error=%v", reply, err)
		}
	}
}
