// Package memory samples cgroup or process memory against an effective limit.
package memory

import (
	"errors"
	"fmt"
	"math/bits"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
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

// Sample contains current memory usage and its effective limit in bytes.
// Source identifies the usage source: cgroup.v1, cgroup.v2, process.rss,
// or runtime.sys (Go runtime memory, not RSS). A cgroup source has a
// +configured suffix when its limit was supplied or capped by configuration.
type Sample struct {
	Current int64
	Limit   int64
	Source  string
}

// Sampler reads memory usage and determines an effective limit.
type Sampler struct {
	configuredLimit   int64
	allowHostFallback bool
	readFile          func(string) ([]byte, error)
	pageSize          int64
	legacyUnlimited   bool
}

// NewSampler creates a sampler. A positive configuredLimit caps an assigned
// cgroup limit. If allowHostFallback is false, host memory is never used as
// the limit. Without a usable assigned or configured limit, Sample returns
// an error. In strict mode, each finite cgroup limit is paired with that
// cgroup's usage; a configured cap applies to the leaf cgroup only. Unreadable
// usage for a finite limit is an error. If no cgroup usage is available for a
// configured limit, process RSS or runtime memory is used.
func NewSampler(configuredLimit int64, allowHostFallback bool) *Sampler {
	return &Sampler{
		configuredLimit:   configuredLimit,
		allowHostFallback: allowHostFallback,
		readFile:          os.ReadFile,
		pageSize:          int64(os.Getpagesize()),
	}
}

// NewLegacySamplerWithReader preserves upstream's original handling of v1
// unlimited limits while allowing its existing file-reader test hooks.
func NewLegacySamplerWithReader(configuredLimit int64, readFile func(string) ([]byte, error), pageSize int64) *Sampler {
	s := NewSampler(configuredLimit, true)
	s.readFile, s.pageSize, s.legacyUnlimited = readFile, pageSize, true
	return s
}

// Sample returns the latest usage and limit, or an error if no usable limit
// or usage can be obtained.
func (s *Sampler) Sample() (Sample, error) {
	if !s.allowHostFallback {
		return s.sampleAssigned()
	}
	for _, candidate := range s.cgroupCandidates() {
		sample, _, ok := s.sampleCgroup(candidate.limitPath, candidate.currentPath, candidate.source)
		if ok {
			return s.applyConfiguredLimit(sample), nil
		}
	}

	limit, err := s.systemMemoryTotal()
	if err != nil && s.configuredLimit <= 0 {
		return Sample{}, err
	}
	if s.configuredLimit > 0 && (limit <= 0 || s.configuredLimit < limit) {
		limit = s.configuredLimit
	}
	current, source, err := s.processRSS()
	if err != nil {
		return Sample{}, err
	}
	if limit <= 0 {
		return Sample{}, errors.New("no usable memory limit found")
	}
	return Sample{Current: current, Limit: limit, Source: source}, nil
}

// sampleAssigned considers each ancestor because an unlimited child can
// still be constrained by a parent, whose usage includes other descendants.
func (s *Sampler) sampleAssigned() (Sample, error) {
	candidates := s.cgroupCandidates()
	if len(candidates) > 2 {
		candidates = candidates[:len(candidates)-2]
	}
	seen := make(map[string]bool)
	var chosen Sample
	haveChosen := false
	configuredApplied := false
	var unlimited []cgroupCandidate
	for _, candidate := range candidates {
		root := "/sys/fs/cgroup"
		if candidate.source == "cgroup.v1" {
			root = "/sys/fs/cgroup/memory"
		}
		for base := path.Dir(candidate.limitPath); ; base = path.Dir(base) {
			ancestor := cgroupCandidate{
				limitPath:   path.Join(base, path.Base(candidate.limitPath)),
				currentPath: path.Join(base, path.Base(candidate.currentPath)),
				source:      candidate.source,
			}
			if !seen[ancestor.limitPath] {
				seen[ancestor.limitPath] = true
				raw, err := s.readFile(ancestor.limitPath)
				if err == nil {
					text := strings.TrimSpace(string(raw))
					limit, parseErr := strconv.ParseInt(text, 10, 64)
					isUnlimited := text == "max" || (candidate.source == "cgroup.v1" && parseErr == nil && limit >= 1<<60)
					if isUnlimited {
						unlimited = append(unlimited, ancestor)
					}
					leafCap := base == path.Dir(candidate.limitPath) && !configuredApplied && s.configuredLimit > 0
					if (isUnlimited && leafCap) || (!isUnlimited && parseErr == nil && limit > 0) {
						current, err := s.cgroupCurrent(ancestor.currentPath)
						if err != nil {
							return Sample{}, fmt.Errorf("read usage for assigned cgroup memory limit at %s: %w", ancestor.limitPath, err)
						}
						sample := Sample{Current: current, Limit: limit, Source: ancestor.source}
						if leafCap {
							configuredApplied = true
							if isUnlimited || s.configuredLimit < limit {
								sample.Limit = s.configuredLimit
								sample.Source += "+configured"
							}
						}
						if !haveChosen || atLeastAsUtilized(sample, chosen) {
							chosen, haveChosen = sample, true
						}
					}
				}
			}
			if base == root {
				break
			}
		}
	}

	if haveChosen {
		return chosen, nil
	}
	if s.configuredLimit <= 0 {
		return Sample{}, errors.New("no usable assigned memory limit found (cgroup or configured limit required)")
	}
	for _, candidate := range unlimited {
		if current, err := s.cgroupCurrent(candidate.currentPath); err == nil {
			return Sample{Current: current, Limit: s.configuredLimit, Source: candidate.source + "+configured"}, nil
		}
	}
	current, source, err := s.processRSS()
	if err != nil {
		return Sample{}, err
	}
	return Sample{Current: current, Limit: s.configuredLimit, Source: source}, nil
}

// Compare utilization without overflow or rounding near a watermark.
func atLeastAsUtilized(a, b Sample) bool {
	aHigh, aLow := bits.Mul64(uint64(a.Current), uint64(b.Limit))
	bHigh, bLow := bits.Mul64(uint64(b.Current), uint64(a.Limit))
	return aHigh > bHigh || (aHigh == bHigh && aLow >= bLow)
}

func (s *Sampler) cgroupCurrent(currentPath string) (int64, error) {
	raw, err := s.readFile(currentPath)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", currentPath, err)
	}
	current, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || current < 0 {
		return 0, fmt.Errorf("invalid cgroup memory usage in %s", currentPath)
	}
	return current, nil
}

type cgroupCandidate struct {
	limitPath   string
	currentPath string
	source      string
}

func (s *Sampler) cgroupCandidates() []cgroupCandidate {
	candidates := make([]cgroupCandidate, 0, 4)
	if raw, err := s.readFile(procSelfCgroupPath); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
			if len(fields) != 3 {
				continue
			}
			group := strings.TrimPrefix(path.Clean("/"+fields[2]), "/")
			if fields[0] == "0" && fields[1] == "" {
				base := path.Join("/sys/fs/cgroup", group)
				candidates = append(candidates, cgroupCandidate{
					limitPath:   path.Join(base, "memory.max"),
					currentPath: path.Join(base, "memory.current"),
					source:      "cgroup.v2",
				})
			}
			for _, controller := range strings.Split(fields[1], ",") {
				if controller == "memory" {
					base := path.Join("/sys/fs/cgroup/memory", group)
					candidates = append(candidates, cgroupCandidate{
						limitPath:   path.Join(base, "memory.limit_in_bytes"),
						currentPath: path.Join(base, "memory.usage_in_bytes"),
						source:      "cgroup.v1",
					})
					break
				}
			}
		}
	}
	candidates = append(candidates,
		cgroupCandidate{
			limitPath:   cgroupV2MemoryLimitPath,
			currentPath: cgroupV2MemoryCurrentPath,
			source:      "cgroup.v2",
		},
		cgroupCandidate{
			limitPath:   cgroupV1MemoryLimitPath,
			currentPath: cgroupV1MemoryCurrentPath,
			source:      "cgroup.v1",
		},
	)
	return candidates
}

func (s *Sampler) sampleCgroup(limitPath, currentPath, source string) (Sample, int64, bool) {
	limitRaw, err := s.readFile(limitPath)
	if err != nil {
		return Sample{}, 0, false
	}
	limitText := strings.TrimSpace(string(limitRaw))
	if limitText == "" {
		return Sample{}, 0, false
	}
	var limit int64
	if limitText != "max" {
		limit, err = strconv.ParseInt(limitText, 10, 64)
		if err != nil || limit <= 0 {
			return Sample{}, 0, false
		}
		if limit >= 1<<60 {
			if s.legacyUnlimited {
				return Sample{}, 0, false
			}
			limit = 0
		}
	}
	assignedLimit := limit
	if limit == 0 {
		if s.configuredLimit <= 0 {
			return Sample{}, 0, false
		}
		limit = s.configuredLimit
		source += "+configured"
	}
	currentRaw, err := s.readFile(currentPath)
	if err != nil {
		return Sample{}, assignedLimit, false
	}
	current, err := strconv.ParseInt(strings.TrimSpace(string(currentRaw)), 10, 64)
	if err != nil || current < 0 {
		return Sample{}, assignedLimit, false
	}
	return Sample{Current: current, Limit: limit, Source: source}, assignedLimit, true
}

func (s *Sampler) applyConfiguredLimit(sample Sample) Sample {
	if s.configuredLimit > 0 && s.configuredLimit < sample.Limit {
		sample.Limit = s.configuredLimit
		sample.Source += "+configured"
	}
	return sample
}

func (s *Sampler) systemMemoryTotal() (int64, error) {
	raw, err := s.readFile(procMeminfoPath)
	if err != nil {
		return 0, fmt.Errorf("read system memory: %w", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "MemTotal:" {
			kib, parseErr := strconv.ParseInt(fields[1], 10, 64)
			if parseErr != nil {
				return 0, fmt.Errorf("parse MemTotal: %w", parseErr)
			}
			return kib * 1024, nil
		}
	}
	return 0, errors.New("MemTotal missing from /proc/meminfo")
}

func (s *Sampler) processRSS() (int64, string, error) {
	raw, err := s.readFile(procSelfStatmPath)
	if err != nil {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.Sys), "runtime.sys", nil
	}
	fields := strings.Fields(string(raw))
	if len(fields) < 2 {
		return 0, "", errors.New("resident pages missing from /proc/self/statm")
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("parse resident pages: %w", err)
	}
	return pages * s.pageSize, "process.rss", nil
}
