package tcpack

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"
)

func testSettings() Settings {
	s := Defaults()
	s.Mode = 32
	return s
}

func TestACKModesRequirePositiveBatchSize(t *testing.T) {
	for _, mode := range []int{-1, 0, 1, 100, 65535, 65536} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			settings := Defaults()
			settings.Mode = mode
			valid := mode >= 0 && mode <= 65535
			if err := settings.Validate(); (err == nil) != valid {
				t.Fatalf("mode %d validation: %v", mode, err)
			}
			client, err := NewClient(settings)
			wantClient := valid && mode > 0
			if (err == nil) != wantClient {
				t.Fatalf("mode %d created ACK client=%t, want %t: %v", mode, client != nil, wantClient, err)
			}
			if client != nil {
				client.Close()
			}
		})
	}
}

func TestACKCompletedReceiptTimerCannotFailOtherEvents(t *testing.T) {
	c, err := NewClient(testSettings())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	c.Attach(conn)
	ctx := context.Background()
	if _, err := c.Track(ctx, conn, "first"); err != nil {
		t.Fatal(err)
	}
	r := c.pending["first"]
	if _, err := c.Track(ctx, conn, "second"); err != nil {
		t.Fatal(err)
	}
	if err := c.Receive(conn, Message{Version: Version, Kind: "ack", IDs: []string{"first"}}); err != nil {
		t.Fatal(err)
	}
	c.expire("first", r)
	if err := c.Receive(conn, Message{Version: Version, Kind: "ack", IDs: []string{"second"}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx, "second"); err != nil {
		t.Fatalf("a completed event's timer failed its neighbor: %v", err)
	}
}
func TestACKRequiresAnExplicitConfirmationAndBoundsFlight(t *testing.T) {
	s := testSettings()
	s.MaxInFlight = 1
	client, err := NewClient(s)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	client.Attach(conn)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if owner, err := client.Track(ctx, conn, "source_topic_0_0"); err != nil || !owner {
		t.Fatalf("track first: owner=%v error=%v", owner, err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := client.Track(ctx, conn, "source_topic_0_1")
		second <- err
	}()
	select {
	case err := <-second:
		t.Fatalf("in-flight limit was bypassed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if err := client.Receive(conn, Message{Version: Version, Kind: "ack", IDs: []string{"source_topic_0_0"}}); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if err := client.Wait(ctx, "source_topic_0_0"); err != nil {
		t.Fatal(err)
	}
	client.Fail(conn, errors.New("Kafka did not confirm the second event"))
	if err := client.Wait(ctx, "source_topic_0_1"); err == nil {
		t.Fatal("unconfirmed event was accepted as delivered")
	}
}

func TestACKFromAnOldConnectionCannotConfirmNewWork(t *testing.T) {
	client, err := NewClient(testSettings())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	old, oldPeer := net.Pipe()
	defer old.Close()
	defer oldPeer.Close()
	current, currentPeer := net.Pipe()
	defer current.Close()
	defer currentPeer.Close()
	client.Attach(current)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := client.Track(ctx, current, "topic_0_0"); err != nil {
		t.Fatal(err)
	}
	if err := client.Receive(old, Message{Version: Version, Kind: "ack", IDs: []string{"topic_0_0"}}); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := client.Wait(ctx, "topic_0_0"); !errors.Is(err, context.Canceled) {
		t.Fatalf("old connection confirmed an event: %v", err)
	}
}

func TestACKDuplicatesShareOneConfirmedIdentity(t *testing.T) {
	client, err := NewClient(testSettings())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	client.Attach(conn)
	ctx := context.Background()
	for i := range 2 {
		owner, err := client.Track(ctx, conn, "topic_0_0")
		if err != nil || owner != (i == 0) {
			t.Fatalf("duplicate tracking: owner=%v error=%v", owner, err)
		}
	}
	if err := client.Receive(conn, Message{Version: Version, Kind: "ack", IDs: []string{"topic_0_0"}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := client.Wait(ctx, "topic_0_0"); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.Wait(ctx, "topic_0_0"); err == nil {
		t.Fatal("missing confirmation silently succeeded")
	}
}
