package tcpack

import (
	"fmt"
	"math"
	"strconv"
	"time"
)

type Settings struct {
	Mode            int
	MaxInFlight     int
	TimeoutMs       int
	FlushIntervalMs int
}

func Defaults() Settings {
	return Settings{Mode: 0, MaxInFlight: 256, TimeoutMs: 5000, FlushIntervalMs: 10}
}

func (s Settings) Enabled() bool          { return s.Mode > 0 && s.MaxInFlight > 0 }
func (s Settings) BatchSize() int         { return max(1, s.Mode) }
func (s Settings) Timeout() time.Duration { return time.Duration(s.TimeoutMs) * time.Millisecond }

func (s Settings) Validate() error {
	if s.Mode < 0 || s.Mode > math.MaxUint16 {
		return fmt.Errorf("tcpAckMode must be 0 (socket-write delivery) or 1..65535 (Kafka-confirmed ACK batch size)")
	}
	if s.MaxInFlight < 1 || s.MaxInFlight > math.MaxUint16 {
		return fmt.Errorf("tcpAckMaxInFlight must be 1..65535")
	}
	if s.TimeoutMs <= 0 || int64(s.TimeoutMs) > math.MaxInt64/int64(time.Millisecond) {
		return fmt.Errorf("tcpAckTimeoutMs must be positive milliseconds within time.Duration range")
	}
	if s.FlushIntervalMs <= 0 || s.FlushIntervalMs >= s.TimeoutMs {
		return fmt.Errorf("tcpAckFlushIntervalMs must be positive and less than tcpAckTimeoutMs")
	}
	return nil
}

func (s *Settings) Set(key, value string) error {
	n, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("invalid %s %q: %w", key, value, err)
	}
	switch key {
	case "tcpAckMode":
		s.Mode = n
	case "tcpAckMaxInFlight":
		s.MaxInFlight = n
	case "tcpAckTimeoutMs":
		s.TimeoutMs = n
	case "tcpAckFlushIntervalMs":
		s.FlushIntervalMs = n
	default:
		return fmt.Errorf("unknown TCP ACK setting %q", key)
	}
	return nil
}

var Environment = []struct{ Property, Name string }{
	{"tcpAckMode", "TCP_ACK_MODE"},
	{"tcpAckMaxInFlight", "TCP_ACK_MAX_IN_FLIGHT"},
	{"tcpAckTimeoutMs", "TCP_ACK_TIMEOUT_MS"},
	{"tcpAckFlushIntervalMs", "TCP_ACK_FLUSH_INTERVAL_MS"},
}
