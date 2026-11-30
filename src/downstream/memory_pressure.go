package downstream

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"sitia.nu/airgap/src/internal/memory"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
)

type downstreamMemorySampler interface {
	Sample() (memory.Sample, error)
}

type memoryShedder interface {
	SetMemoryPressure(bool) uint64
	MemoryDrops() uint64
}

type memoryMonitor struct {
	sampler        downstreamMemorySampler
	receiver       memoryShedder
	config         TransferConfiguration
	previous       float64
	shedding       bool
	startDrop      uint64
	startKafkaDrop uint64
	sampleErr      bool
	reclaiming     atomic.Bool
}

func (m *memoryMonitor) status(message string) {
	if m.config.target != "kafka" || m.config.topic == "" {
		return
	}
	payload := fmt.Appendf(nil, "%s %s %s", protocol.GetTimestamp(), m.config.id, message)
	if err := kafka.TryWriteToKafka(uuid.NewString(), m.config.topic, 0, payload); err != nil {
		Logger.Warnf(logging.Event(logging.EventMemoryThrottle).Merge(logging.Err(err)),
			"Memory pressure STATUS not queued: %v", err)
	}
}

func (m *memoryMonitor) sample() {
	sample, err := m.sampler.Sample()
	if err != nil {
		if !m.sampleErr {
			Logger.Warnf(logging.Event(logging.EventMemoryThrottle).Merge(logging.Err(err)),
				"Downstream memory monitoring unavailable: %v", err)
		}
		m.sampleErr = true
		return
	}
	if sample.Limit <= 0 || sample.Current < 0 {
		if !m.sampleErr {
			Logger.Warn(logging.Event(logging.EventMemoryThrottle), "Downstream memory monitoring received an invalid sample")
		}
		m.sampleErr = true
		return
	}
	if m.sampleErr {
		Logger.Info(logging.Event(logging.EventMemoryThrottle), "Downstream memory monitoring restored")
		m.sampleErr = false
	}
	percent := 100 * float64(sample.Current) / float64(sample.Limit)
	detail := fmt.Sprintf("%.1f%% (%d of %d bytes; %s)", percent, sample.Current, sample.Limit, sample.Source)
	if percent > 80 && m.previous <= 80 {
		Logger.Warnf(logging.Event(logging.EventMemoryThrottle), "Downstream memory exceeds 80%%: %s", detail)
	}
	if percent > 90 && m.previous <= 90 {
		message := "Downstream memory exceeds 90%: " + detail
		Logger.Error(logging.Event(logging.EventMemoryThrottle), message)
		m.status(message)
	}
	if percent > 95 && m.previous <= 95 {
		message := "Downstream memory exceeds 95%: " + detail
		if m.receiver != nil && !m.shedding {
			m.startDrop = m.receiver.MemoryDrops()
			m.startKafkaDrop = kafka.MemoryPressureDrops()
			kafka.SetMemoryPressure(true)
			dropped := m.receiver.SetMemoryPressure(true)
			m.shedding = true
			message += fmt.Sprintf("; purged %d queued UDP data datagrams and shedding incoming data", dropped)
		} else if m.receiver == nil {
			message += "; UDP shedding is unavailable for TCP"
		}
		Logger.Error(logging.Event(logging.EventMemoryThrottle), message)
		m.status(message)
		if m.reclaiming.CompareAndSwap(false, true) {
			go func() {
				debug.FreeOSMemory()
				m.reclaiming.Store(false)
			}()
		}
	} else if m.shedding && percent < 90 {
		kafka.SetMemoryPressure(false)
		m.receiver.SetMemoryPressure(false)
		m.shedding = false
		Logger.Infof(logging.Event(logging.EventMemoryThrottle),
			"Downstream memory below 90%%: %s; resumed UDP data after shedding %d datagrams and %d events awaiting Kafka admission",
			detail, m.receiver.MemoryDrops()-m.startDrop, kafka.MemoryPressureDrops()-m.startKafkaDrop)
	}
	m.previous = percent
}

func (m *memoryMonitor) run(ctx context.Context) {
	m.sample()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.sample()
		}
	}
}
