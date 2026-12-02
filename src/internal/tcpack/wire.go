package tcpack

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"time"

	"sitia.nu/airgap/src/protocol"
)

const (
	Version          = 1
	FrameType  uint8 = 7
	FrameID          = "TCP_ACK"
	MaxIDs           = 32
	headerSize       = 13 + len(FrameID)
	maxPayload       = 64512
)

type Message struct {
	Version int      `json:"version"`
	Kind    string   `json:"kind"`
	Batch   int      `json:"batch,omitempty"`
	Window  int      `json:"window,omitempty"`
	FlushMs int      `json:"flushMs,omitempty"`
	IDs     []string `json:"ids,omitempty"`
	Error   string   `json:"error,omitempty"`
}

func (m Message) validate() error {
	if m.Version != Version {
		return fmt.Errorf("unsupported TCP ACK version %d", m.Version)
	}
	switch m.Kind {
	case "hello", "accepted":
		if m.Batch < 1 || m.Batch > 65535 || m.Window < 1 || m.Window > 65535 || m.FlushMs < 1 || len(m.IDs) != 0 {
			return fmt.Errorf("invalid TCP ACK negotiation limits")
		}
	case "ack", "error":
		if len(m.IDs) == 0 || len(m.IDs) > MaxIDs {
			return fmt.Errorf("invalid TCP ACK identity count")
		}
		for _, id := range m.IDs {
			if len(id) == 0 || len(id) > 1024 {
				return fmt.Errorf("invalid TCP ACK identity length")
			}
		}
		if m.Kind == "error" && m.Error == "" {
			return fmt.Errorf("TCP ACK rejection has no reason")
		}
	case "rejected":
		if m.Error == "" {
			return fmt.Errorf("TCP ACK negotiation rejection has no reason")
		}
	default:
		return fmt.Errorf("unknown TCP ACK message kind %q", m.Kind)
	}
	return nil
}

func Encode(m Message) ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(payload) > maxPayload {
		return nil, fmt.Errorf("TCP ACK payload exceeds %d bytes", maxPayload)
	}
	frames, err := protocol.FormatMessageChecked(FrameType, FrameID, payload, 65535)
	if err != nil {
		return nil, err
	}
	if len(frames) != 1 {
		return nil, fmt.Errorf("TCP ACK control message must have one frame")
	}
	return frames[0], nil
}

func Decode(frame []byte) (Message, error) {
	var m Message
	if len(frame) < headerSize || frame[0] != FrameType ||
		binary.BigEndian.Uint16(frame[1:3]) != 1 || binary.BigEndian.Uint16(frame[3:5]) != 1 ||
		binary.BigEndian.Uint16(frame[5:7]) != uint16(len(FrameID)) || string(frame[7:7+len(FrameID)]) != FrameID {
		return m, fmt.Errorf("invalid TCP ACK control header")
	}
	length := int(binary.BigEndian.Uint16(frame[headerSize-2 : headerSize]))
	if length > maxPayload || len(frame) != headerSize+length {
		return m, fmt.Errorf("invalid TCP ACK control length")
	}
	payload := frame[headerSize:]
	if string(frame[headerSize-6:headerSize-2]) != protocol.CalculateChecksum(payload) {
		return m, fmt.Errorf("invalid TCP ACK checksum")
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return m, fmt.Errorf("decode TCP ACK: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return m, fmt.Errorf("trailing data in TCP ACK control message")
	}
	return m, m.validate()
}

func Read(reader io.Reader) (Message, error) {
	header := make([]byte, headerSize)
	if _, err := io.ReadFull(reader, header); err != nil {
		return Message{}, err
	}
	if header[0] != FrameType || binary.BigEndian.Uint16(header[5:7]) != uint16(len(FrameID)) {
		return Message{}, fmt.Errorf("peer did not send a TCP ACK frame")
	}
	length := int(binary.BigEndian.Uint16(header[headerSize-2:]))
	if length > maxPayload {
		return Message{}, fmt.Errorf("TCP ACK payload exceeds limit")
	}
	frame := make([]byte, headerSize+length)
	copy(frame, header)
	if _, err := io.ReadFull(reader, frame[headerSize:]); err != nil {
		return Message{}, err
	}
	return Decode(frame)
}

func Write(conn net.Conn, m Message, timeout time.Duration) error {
	frame, err := Encode(m)
	if err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(time.Now().Add(timeout)); err != nil {
		return err
	}
	n, err := conn.Write(frame)
	if err == nil && n != len(frame) {
		err = io.ErrShortWrite
	}
	return err
}

func Handshake(conn net.Conn, s Settings) (Message, error) {
	if err := conn.SetDeadline(time.Now().Add(s.Timeout())); err != nil {
		return Message{}, err
	}
	if err := Write(conn, Message{Version: Version, Kind: "hello", Batch: s.BatchSize(),
		Window: s.MaxInFlight, FlushMs: s.FlushIntervalMs}, s.Timeout()); err != nil {
		return Message{}, fmt.Errorf("request TCP ACK negotiation: %w", err)
	}
	reply, err := Read(conn)
	if err != nil {
		return reply, fmt.Errorf("TCP ACK negotiation failed (no socket-write fallback): %w", err)
	}
	if reply.Kind != "accepted" || reply.Batch > s.BatchSize() || reply.Window > s.MaxInFlight || reply.FlushMs > s.FlushIntervalMs {
		return reply, fmt.Errorf("TCP ACK negotiation rejected or incompatible: %s", reply.Error)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return reply, err
	}
	return reply, nil
}
