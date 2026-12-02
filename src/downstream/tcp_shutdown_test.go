package downstream

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"sitia.nu/airgap/src/protocol"
)

func TestTCPShutdownTimeoutConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("tcpShutdownTimeoutMs=1234\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfiguration(path, defaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	if c.tcpShutdownTimeoutMs != 1234 {
		t.Fatal("property timeout was not applied")
	}
	t.Setenv("AIRGAP_DOWNSTREAM_TCP_SHUTDOWN_TIMEOUT_MS", "2345")
	c = overrideConfiguration(c)
	if c.tcpShutdownTimeoutMs != 2345 {
		t.Fatal("environment timeout was not applied")
	}
	c = parseCommandLineOverrides([]string{"--tcpShutdownTimeoutMs=3456"}, c)
	if c.tcpShutdownTimeoutMs != 3456 {
		t.Fatal("command line did not override shutdown timeout")
	}
	for _, value := range []string{"0", "-1", "9223372036854775807"} {
		if err := os.WriteFile(path, []byte("tcpShutdownTimeoutMs="+value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readConfiguration(path, defaultConfiguration()); err == nil {
			t.Fatalf("accepted invalid shutdown timeout %s", value)
		}
	}
}

type readyTCPReceiver struct {
	*TCPAdapter
	ready chan struct{}
}

func TestTCPShutdownDrainsBufferedFrames(t *testing.T) {
	receiver := &TCPAdapter{maxConnections: 10}
	started, release := make(chan struct{}), make(chan struct{})
	var firstCallback, released sync.Once
	unblock := func() { released.Do(func() { close(release) }) }
	received := make(chan []byte, 2)
	stop := make(chan struct{})
	receiver.Listen("127.0.0.1", 0, 0, func(msg []byte) {
		firstCallback.Do(func() { close(started); <-release })
		received <- msg
	}, 1500, stop)
	defer func() { unblock(); receiver.Close() }()
	conn, err := net.Dial("tcp", receiver.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	first := protocol.FormatMessage(protocol.TYPE_STATUS, "STATUS", []byte("first"), 1500)[0]
	second := protocol.FormatMessage(protocol.TYPE_STATUS, "STATUS", []byte("second"), 1500)[0]
	if _, err := conn.Write(append(first, second...)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first callback did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	close(stop)
	go func() { done <- receiver.Shutdown(ctx) }()
	// Release only after the listener is closed, while the first callback
	// still owns the connection and the second frame is buffered.
	for {
		probe, err := net.DialTimeout("tcp", receiver.listener.Addr().String(), 20*time.Millisecond)
		if err != nil {
			break
		}
		probe.Close()
		if ctx.Err() != nil {
			unblock()
			t.Fatal("listener remained open during shutdown")
		}
	}
	unblock()
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(received) != 2 {
		t.Fatalf("drained %d frames, want both complete frames", len(received))
	}
}

func TestTCPShutdownBoundsIdleConnectionsAndConcurrentCalls(t *testing.T) {
	receiver := &TCPAdapter{maxConnections: 10}
	receiver.Listen("127.0.0.1", 0, 0, func([]byte) {}, 1500, make(chan struct{}))
	conn, err := net.Dial("tcp", receiver.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	defer receiver.Close()
	deadline := time.Now().Add(time.Second)
	for receiver.activeConns.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("idle connection was not accepted")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- receiver.Shutdown(ctx) }()
	}
	for range 2 {
		select {
		case err := <-results:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("idle drain error = %v, want deadline exceeded", err)
			}
		case <-time.After(time.Second):
			t.Fatal("idle connection exceeded shutdown deadline")
		}
	}
}

func (r *readyTCPReceiver) Listen(ip string, port, rcvBufSize int, callback func([]byte),
	mtu uint16, stop <-chan struct{}) {
	r.TCPAdapter.Listen(ip, port, rcvBufSize, callback, mtu, stop)
	close(r.ready)
}

func TestTCPShutdownDoesNotSleepAfterConnectionsFinish(t *testing.T) {
	previousConfig := config
	t.Cleanup(func() { config = previousConfig })
	config = defaultConfiguration()
	config.transport, config.target, config.targetIP = "tcp", "null", "127.0.0.1"
	config.targetPort, config.mtu = 0, 1500
	receiver := &readyTCPReceiver{
		TCPAdapter: NewTCPAdapter(config),
		ready:      make(chan struct{}),
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		RunDownstream(receiver, stop)
		close(done)
	}()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			close(stop)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("downstream shutdown did not finish")
		}
	})
	select {
	case <-receiver.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("TCP listener startup timed out")
	}
	address := receiver.listener.Addr().String()
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	close(stop)
	stopped = true

	deadline := time.Now().Add(time.Second)
	for {
		probe, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err != nil {
			break
		}
		probe.Close()
		if time.Now().After(deadline) {
			t.Fatal("TCP listener still accepts connections during the flush delay")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown retained a fixed flush delay instead of joining finished connections")
	}
}
