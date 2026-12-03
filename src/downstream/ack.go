package downstream

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"sync"
	"time"

	"sitia.nu/airgap/src/internal/tcpack"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
)

type confirmedKafkaWriter interface {
	KafkaWriter
	WriteConfirmed(string, string, int32, []byte, func(error)) error
}

type ackEvent struct {
	producing bool
	timer     *time.Timer
}

type tcpACKSession struct {
	ctx         context.Context
	cancel      context.CancelFunc
	conn        net.Conn
	settings    tcpack.Settings
	slots       chan struct{}
	cache       *protocol.MessageCache
	writer      confirmedKafkaWriter
	batcher     *tcpack.Batcher
	mu          sync.Mutex
	admissionMu sync.Mutex
	pending     map[string]*ackEvent
}

func logACKFailure(conn net.Conn, err error) {
	Logger.Errorf(logging.Event(logging.EventTCPReceive, logging.Failure(),
		logging.Str("client.address", conn.RemoteAddr().String())).Merge(logging.Err(err)), "TCP ACK session failed: %v", err)
}

func (t *TCPAdapter) negotiateACK(conn net.Conn, frame []byte) (*tcpACKSession, error) {
	hello, err := tcpack.Decode(frame)
	if err != nil {
		return nil, err
	}
	if hello.Kind != "hello" {
		return nil, fmt.Errorf("expected TCP ACK hello, received %q", hello.Kind)
	}
	timeout := t.ackSettings.Timeout()
	if timeout <= 0 {
		timeout = tcpack.Defaults().Timeout()
	}
	if !t.ackSettings.Enabled() {
		if err := tcpack.Write(conn, tcpack.Message{Version: tcpack.Version, Kind: "rejected",
			Error: "downstream application ACKs are disabled"}, timeout); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("downstream application ACKs are disabled")
	}
	writer, ok := kafkaWriter.(confirmedKafkaWriter)
	if !ok {
		return nil, fmt.Errorf("downstream Kafka writer cannot confirm production")
	}
	settings := t.ackSettings
	settings.Mode = min(hello.Batch, settings.BatchSize())
	settings.MaxInFlight = min(hello.Window, settings.MaxInFlight)
	settings.Mode = min(settings.Mode, settings.MaxInFlight)
	settings.FlushIntervalMs = min(hello.FlushMs, settings.FlushIntervalMs)
	if err := tcpack.Write(conn, tcpack.Message{Version: tcpack.Version, Kind: "accepted",
		Batch: settings.BatchSize(), Window: settings.MaxInFlight, FlushMs: settings.FlushIntervalMs}, timeout); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &tcpACKSession{ctx: ctx, cancel: cancel, conn: conn, settings: settings, slots: t.ackSlots,
		cache: protocol.CreateUnmanagedMessageCache(), writer: writer, pending: make(map[string]*ackEvent)}
	s.cache.SetLimits(settings.MaxInFlight, t.ackMaxFragments)
	s.batcher = tcpack.NewBatcher(conn, settings, s.writeACK, s.fail)
	return s, nil
}

func (s *tcpACKSession) fail(err error) {
	s.cancel()
	tcpack.CloseSocket(s.conn)
	logACKFailure(s.conn, err)
}

func (s *tcpACKSession) written(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if event := s.pending[id]; event != nil {
			event.timer.Stop()
			delete(s.pending, id)
			<-s.slots
		}
	}
}

func (s *tcpACKSession) writeACK(ids []string) error {
	// A peer can receive the ACK before Write returns; admission must wait
	// until those credits are released. Event deadlines use the separate mu.
	s.admissionMu.Lock()
	defer s.admissionMu.Unlock()
	if err := tcpack.Write(s.conn, tcpack.Message{Version: tcpack.Version, Kind: "ack", IDs: ids}, s.settings.Timeout()); err != nil {
		return err
	}
	s.written(ids)
	return nil
}

func (s *tcpACKSession) begin(id string) (bool, error) {
	s.admissionMu.Lock()
	s.mu.Lock()
	if event := s.pending[id]; event != nil {
		producing := event.producing
		s.mu.Unlock()
		s.admissionMu.Unlock()
		return !producing, nil
	}
	if len(s.pending) >= s.settings.MaxInFlight {
		s.mu.Unlock()
		s.admissionMu.Unlock()
		return false, fmt.Errorf("TCP ACK peer exceeded negotiated in-flight window")
	}
	s.mu.Unlock()
	s.admissionMu.Unlock()
	select {
	case s.slots <- struct{}{}:
	case <-s.ctx.Done():
		return false, s.ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		<-s.slots
		return false, s.ctx.Err()
	}
	event := &ackEvent{}
	s.pending[id] = event
	event.timer = time.AfterFunc(s.settings.Timeout(), func() {
		s.mu.Lock()
		expired := s.pending[id] == event && s.ctx.Err() == nil
		if expired {
			s.cancel()
		}
		s.mu.Unlock()
		if expired {
			s.fail(fmt.Errorf("TCP ACK event %q exceeded deadline: %w", id, context.DeadlineExceeded))
		}
	})
	return true, nil
}

func (s *tcpACKSession) Handle(frame []byte) error {
	isData := len(frame) > 0 && (protocol.IsMessageType(frame[0], protocol.TYPE_CLEARTEXT) ||
		protocol.IsMessageType(frame[0], protocol.TYPE_MESSAGE))
	if isData {
		if len(frame) < 13 {
			return fmt.Errorf("incomplete TCP ACK data header")
		}
		idLength := int(binary.BigEndian.Uint16(frame[5:7]))
		if idLength < 1 || idLength > 1024 || idLength > len(frame)-13 {
			return fmt.Errorf("invalid TCP ACK data identity")
		}
		id := string(frame[7 : 7+idLength])
		process, err := s.begin(id)
		if err != nil || !process {
			return err
		}
	}
	kind, id, payload, err := protocol.ParseMessage(frame, s.cache)
	if err != nil {
		return err
	}
	if kind == protocol.TYPE_MULTIPART {
		return nil
	}
	if isData {
		s.mu.Lock()
		s.pending[id].producing = true
		s.mu.Unlock()
		handleDecodedMessage(kind, id, payload, ackWriter{s})
	} else {
		handleDecodedMessage(kind, id, payload, s.writer)
	}
	return nil
}

type ackWriter struct{ session *tcpACKSession }

func (w ackWriter) Write(key, topic string, partition int32, payload []byte) error {
	s := w.session
	complete := func(err error) {
		if s.ctx.Err() != nil {
			return
		}
		if err := s.batcher.Complete(key, err); err != nil {
			s.fail(err)
		}
	}
	err := s.writer.WriteConfirmed(key, topic, partition, payload, complete)
	if err != nil {
		complete(err)
	}
	return err
}

func (s *tcpACKSession) Close() {
	s.cancel()
	s.batcher.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, event := range s.pending {
		event.timer.Stop()
		delete(s.pending, id)
		<-s.slots
	}
}
