package upstream

import (
	"context"
	"fmt"
	"net"

	"sitia.nu/airgap/src/internal/tcpack"
)

func (t *TCPAdapter) negotiateACK(conn net.Conn) (int, error) {
	if t.acks == nil {
		return 0, nil
	}
	reply, err := tcpack.Handshake(conn, t.ackSettings)
	return reply.Window, err
}

func (t *TCPAdapter) SendEvent(ctx context.Context, id string, frames [][]byte) error {
	if t.acks == nil {
		return fmt.Errorf("TCP application ACKs are not enabled")
	}
	if !t.ensureConnected() {
		return fmt.Errorf("TCP ACK peer unavailable or unsupported at %s", t.addr)
	}
	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	owner, err := t.acks.Track(ctx, conn, id)
	if err != nil || !owner {
		return err
	}
	if err := t.SendMessages(frames); err != nil {
		t.acks.Fail(conn, err)
		tcpack.CloseSocket(conn)
		t.acks.Abandon(id)
		return err
	}
	return nil
}

func (t *TCPAdapter) ConfirmDelivery(ctx context.Context, id string) error {
	if t.acks == nil {
		return fmt.Errorf("TCP application ACKs are not enabled")
	}
	err := t.acks.Wait(ctx, id)
	if err != nil {
		t.recordDrainFailure(fmt.Errorf("unconfirmed TCP event %q: %w", id, err))
	}
	return err
}

func (t *TCPAdapter) beginDrain() {
	t.mu.Lock()
	t.draining = true
	t.drainErr = nil
	t.mu.Unlock()
}

func (t *TCPAdapter) recordDrainFailure(err error) {
	t.mu.Lock()
	if t.draining && t.drainErr == nil {
		t.drainErr = err
	}
	t.mu.Unlock()
}

func (t *TCPAdapter) drainFailure() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.drainErr
}
