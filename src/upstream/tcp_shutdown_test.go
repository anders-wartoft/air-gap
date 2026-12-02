package upstream

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"sitia.nu/airgap/src/internal/tcpack"
)

func TestTCPShutdownUnblocksWritesAtDeadline(t *testing.T) {
	writer, reader := net.Pipe()
	defer reader.Close()
	adapter := &TCPAdapter{conn: writer}
	writeDone := make(chan error, 1)
	go func() { writeDone <- adapter.SendMessage([]byte("blocked")) }()
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var stop sync.Once
	err := shutdownTCPUpstream(ctx, func() { stop.Do(func() {}) }, done, adapter, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown error = %v, want deadline exceeded", err)
	}
	select {
	case err := <-writeDone:
		if err == nil {
			t.Fatal("blocked write was reported delivered")
		}
	case <-time.After(time.Second):
		t.Fatal("shutdown left a TCP writer blocked")
	}
}

func TestTokenBucketShutdownCancelsPacing(t *testing.T) {
	bucket := NewTokenBucket(1)
	bucket.Take()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if bucket.TakeContext(ctx) {
		t.Fatal("cancelled pacing admitted a record")
	}

	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("pacing delayed shutdown")
	}
}

func TestTCPShutdownReportsFailedApplicationACK(t *testing.T) {
	writer, reader := net.Pipe()
	defer reader.Close()
	settings := tcpack.Defaults()
	settings.Mode = 20
	settings.TimeoutMs = 40
	client, err := tcpack.NewClient(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.Attach(writer)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := client.Track(ctx, writer, "topic_0_0"); err != nil {
		t.Fatal(err)
	}
	adapter := &TCPAdapter{conn: writer, acks: client}
	done := make(chan struct{})
	err = shutdownTCPUpstream(ctx, func() {
		go func() {
			defer close(done)
			adapter.ConfirmDelivery(ctx, "topic_0_0")
		}()
	}, done, adapter, nil)
	if err == nil {
		t.Fatal("shutdown reported success after an application ACK failed")
	}
	if ctx.Err() != nil {
		t.Fatal("test reached the overall drain deadline instead of the ACK deadline")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown lost the application ACK failure: %v", err)
	}
}
