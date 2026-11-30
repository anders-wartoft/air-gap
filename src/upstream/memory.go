package upstream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"sitia.nu/airgap/src/internal/memory"
)

const (
	cgroupV2MemoryLimitPath   = "/sys/fs/cgroup/memory.max"
	cgroupV2MemoryCurrentPath = "/sys/fs/cgroup/memory.current"
	cgroupV1MemoryLimitPath   = "/sys/fs/cgroup/memory/memory.limit_in_bytes"
	cgroupV1MemoryCurrentPath = "/sys/fs/cgroup/memory/memory.usage_in_bytes"
	procMeminfoPath           = "/proc/meminfo"
	procSelfStatmPath         = "/proc/self/statm"
	procSelfCgroupPath        = "/proc/self/cgroup"
)

type memorySample struct {
	current int64
	limit   int64
	source  string
}

// defaultMemoryHighWatermarkLog is written when Kafka record admission is
// paused because memory use reached the high watermark.
const defaultMemoryHighWatermarkLog = "WARN:Upstream {upstreamId} entering high memory watermark. " +
	"Pausing Kafka record admission at {memoryCurrentBytes} of {memoryUsedLimitBytes} bytes " +
	"({memoryUsedPercent} percent, from {memorySource})."

// defaultMemoryLowWatermarkLog is NONE: the high watermark is the event worth
// alerting on, and a pause that resolves itself does not need a record. Set it
// to a LEVEL:message value to measure how long throttling lasted.
const defaultMemoryLowWatermarkLog = messageDisabled

// memoryWatermarkContext returns the placeholders a watermark message can use
// on top of the configuration:
//
//	{memoryCurrentBytes}    memory in use when the watermark was crossed
//	{memoryUsedLimitBytes}  limit the watermarks are measured against
//	{memoryUsedPercent}     the first as a percentage of the second
//	{memorySource}          where the limit came from, for example cgroup.v2
//
// memoryLimitBytes is deliberately not overridden here: it keeps meaning the
// configured value, while memoryUsedLimitBytes is the limit actually in force.
func memoryWatermarkContext(sample memorySample) map[string]string {
	percent := "0"
	if sample.limit > 0 {
		percent = strconv.FormatInt(sample.current*100/sample.limit, 10)
	}
	return map[string]string{
		"memoryCurrentBytes":   strconv.FormatInt(sample.current, 10),
		"memoryUsedLimitBytes": strconv.FormatInt(sample.limit, 10),
		"memoryUsedPercent":    percent,
		"memorySource":         sample.source,
	}
}

type memorySampler interface {
	Sample() (memorySample, error)
}

// systemMemorySampler adapts the shared sampler to the upstream controller.
// The reader and page size remain injectable for existing upstream tests.
type systemMemorySampler struct {
	configuredLimit int64
	readFile        func(string) ([]byte, error)
	pageSize        int64
}

func newSystemMemorySampler(configuredLimit int64) *systemMemorySampler {
	return &systemMemorySampler{configuredLimit: configuredLimit, readFile: os.ReadFile, pageSize: int64(os.Getpagesize())}
}

func (s *systemMemorySampler) Sample() (memorySample, error) {
	sample, err := memory.NewLegacySamplerWithReader(s.configuredLimit, s.readFile, s.pageSize).Sample()
	if err != nil {
		return memorySample{}, err
	}
	source := sample.Source
	if source == "runtime.sys" {
		source = "process.rss"
	}
	return memorySample{current: sample.Current, limit: sample.Limit, source: source}, nil
}

type memoryTransition func(throttled bool, sample memorySample)

type memoryController struct {
	sampler       memorySampler
	highPercent   int64
	lowPercent    int64
	checkInterval time.Duration
	onTransition  memoryTransition

	mu           sync.Mutex
	throttled    bool
	reclaiming   bool
	lastReclaim  time.Time
	pausedSince  time.Time
	lastStatus   time.Time
	sample       memorySample
	healthyUntil time.Time
}

func newMemoryController(
	sampler memorySampler,
	highPercent, lowPercent int,
	checkInterval time.Duration,
	onTransition memoryTransition,
) *memoryController {
	return &memoryController{
		sampler:       sampler,
		highPercent:   int64(highPercent),
		lowPercent:    int64(lowPercent),
		checkInterval: checkInterval,
		onTransition:  onTransition,
	}
}

func (c *memoryController) observeLocked(sample memorySample, now time.Time) bool {
	wasThrottled := c.throttled
	c.sample = sample
	if c.throttled {
		if belowPercent(sample.current, sample.limit, c.lowPercent) {
			c.throttled = false
			c.pausedSince, c.lastStatus = time.Time{}, time.Time{}
		}
	} else if atOrAbovePercent(sample.current, sample.limit, c.highPercent) {
		c.throttled = true
		c.pausedSince, c.lastStatus = now, time.Time{}
	}
	return wasThrottled != c.throttled
}

func (c *memoryController) Wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		c.mu.Lock()
		// Share healthy samples for at most 1 ms across partition claims.
		// Throttled claims still resample, including immediately after reclaim.
		if !c.throttled && time.Now().Before(c.healthyUntil) {
			c.mu.Unlock()
			return nil
		}
		sample, err := c.sampler.Sample()
		if err != nil {
			c.mu.Unlock()
			return fmt.Errorf("sample memory pressure: %w", err)
		}

		changed := c.observeLocked(sample, time.Now())
		isThrottled := c.throttled
		if !isThrottled {
			interval := c.checkInterval
			if interval > time.Millisecond {
				interval = time.Millisecond
			}
			c.healthyUntil = time.Now().Add(interval)
		}
		// All partition claims share this controller. Reclaim at most once
		// per second, never concurrently, while keeping cgroup admission closed.
		reclaim := isThrottled && !c.reclaiming && time.Since(c.lastReclaim) >= time.Second
		if reclaim {
			c.reclaiming = true
		}
		c.mu.Unlock()

		if changed && c.onTransition != nil {
			c.onTransition(isThrottled, sample)
		}
		if !isThrottled {
			return nil
		}
		if reclaim {
			// Paused readers may allocate too little to trigger GC. GC alone
			// does not promptly return idle heap pages counted by memory.current.
			debug.FreeOSMemory()
			c.mu.Lock()
			c.reclaiming = false
			c.lastReclaim = time.Now()
			c.mu.Unlock()
			continue
		}

		timer := time.NewTimer(c.checkInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func validateGoMemoryHeadroom(percent, lowPercent int) error {
	if percent < 0 || percent > 100 {
		return fmt.Errorf("invalid goMemoryLimitPercent: %d; legal values are 0-100", percent)
	}
	if percent != 0 && percent >= lowPercent {
		return fmt.Errorf("goMemoryLimitPercent (%d) must be below memoryLowWatermarkPercent (%d) to leave headroom for non-Go memory; 0 leaves the runtime limit unchanged",
			percent, lowPercent)
	}
	return nil
}

func atOrAbovePercent(current, limit, percent int64) bool {
	return limit > 0 && current >= limit*percent/100
}

func belowPercent(current, limit, percent int64) bool {
	return limit > 0 && current <= limit*percent/100
}

func applyGoMemoryLimit(sampler memorySampler, percent int) (int64, error) {
	if percent <= 0 {
		return debug.SetMemoryLimit(-1), nil
	}
	sample, err := sampler.Sample()
	if err != nil {
		return 0, err
	}
	limit := sample.limit * int64(percent) / 100
	if limit <= 0 {
		return 0, errors.New("calculated Go memory limit is not positive")
	}
	debug.SetMemoryLimit(limit)
	return limit, nil
}
