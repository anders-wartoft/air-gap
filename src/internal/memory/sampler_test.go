package memory

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

func testSampler(files map[string]string, limit int64, host bool) (*Sampler, *bool) {
	s := NewSampler(limit, host)
	meminfoRead := false
	s.pageSize = 4096
	s.readFile = func(name string) ([]byte, error) {
		if name == procMeminfoPath {
			meminfoRead = true
		}
		if value, ok := files[name]; ok {
			return []byte(value), nil
		}
		return nil, errors.New("not found")
	}
	return s, &meminfoRead
}

func TestAssignedCgroupIntegration(t *testing.T) {
	value := os.Getenv("AIRGAP_TEST_CGROUP_LIMIT_BYTES")
	if value == "" {
		t.Skip("requires a container with a known memory limit")
	}
	limit, err := strconv.ParseInt(value, 10, 64)
	if err != nil || limit <= 0 {
		t.Fatalf("invalid expected cgroup limit %q", value)
	}
	sample, err := NewSampler(0, false).Sample()
	if err != nil || sample.Limit != limit || sample.Current <= 0 || !strings.HasPrefix(sample.Source, "cgroup.") {
		t.Fatalf("actual cgroup sample = %+v, %v; want limit %d", sample, err, limit)
	}
}

func TestAssignedLimitSampling(t *testing.T) {
	tests := []struct {
		name       string
		files      map[string]string
		configured int64
		want       Sample
	}{
		{"v2 nested", map[string]string{
			procSelfCgroupPath:                      "0::/service\n",
			"/sys/fs/cgroup/service/memory.max":     "1000",
			"/sys/fs/cgroup/service/memory.current": "300",
		}, 0, Sample{300, 1000, "cgroup.v2"}},
		{"v1 capped", map[string]string{
			procSelfCgroupPath: "2:cpu,memory:/service\n",
			"/sys/fs/cgroup/memory/service/memory.limit_in_bytes": "1000",
			"/sys/fs/cgroup/memory/service/memory.usage_in_bytes": "300",
		}, 800, Sample{300, 800, "cgroup.v1+configured"}},
		{"unlimited v2", map[string]string{
			cgroupV2MemoryLimitPath: "max", cgroupV2MemoryCurrentPath: "300",
		}, 800, Sample{300, 800, "cgroup.v2+configured"}},
		{"unlimited v1", map[string]string{
			cgroupV1MemoryLimitPath: "9223372036854771712", cgroupV1MemoryCurrentPath: "300",
		}, 800, Sample{300, 800, "cgroup.v1+configured"}},
		{"configured RSS", map[string]string{
			procMeminfoPath: "MemTotal: 1 kB", procSelfStatmPath: "10 5",
		}, 8000, Sample{20480, 8000, "process.rss"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, hostRead := testSampler(tt.files, tt.configured, false)
			got, err := s.Sample()
			if err != nil || got != tt.want {
				t.Fatalf("Sample() = %+v, %v; want %+v", got, err, tt.want)
			}
			if *hostRead {
				t.Fatal("strict sampler read host memory")
			}
		})
	}
}

func TestAssignedLimitUsesMostPressuredCgroup(t *testing.T) {
	tests := []struct {
		name       string
		files      map[string]string
		configured int64
		want       Sample
	}{
		{"v2 unlimited leaf", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "max",
			"/sys/fs/cgroup/parent/leaf/memory.current": "100",
			"/sys/fs/cgroup/parent/memory.max":          "1000",
			"/sys/fs/cgroup/parent/memory.current":      "700",
			cgroupV2MemoryLimitPath:                     "5000",
			cgroupV2MemoryCurrentPath:                   "3000",
		}, 0, Sample{700, 1000, "cgroup.v2"}},
		{"v2 parent tighter than finite leaf", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "2000",
			"/sys/fs/cgroup/parent/leaf/memory.current": "100",
			"/sys/fs/cgroup/parent/memory.max":          "1000",
			"/sys/fs/cgroup/parent/memory.current":      "700",
		}, 800, Sample{700, 1000, "cgroup.v2"}},
		{"configured leaf cap tighter than parent", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "max",
			"/sys/fs/cgroup/parent/leaf/memory.current": "750",
			"/sys/fs/cgroup/parent/memory.max":          "5000",
			"/sys/fs/cgroup/parent/memory.current":      "2000",
		}, 800, Sample{750, 800, "cgroup.v2+configured"}},
		{"v2 leaf tighter than parent", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "500",
			"/sys/fs/cgroup/parent/leaf/memory.current": "400",
			"/sys/fs/cgroup/parent/memory.max":          "1000",
			"/sys/fs/cgroup/parent/memory.current":      "700",
		}, 0, Sample{400, 500, "cgroup.v2"}},
		{"larger parent closer to limit", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "500",
			"/sys/fs/cgroup/parent/leaf/memory.current": "100",
			"/sys/fs/cgroup/parent/memory.max":          "2000",
			"/sys/fs/cgroup/parent/memory.current":      "1800",
		}, 0, Sample{1800, 2000, "cgroup.v2"}},
		{"equal utilization prefers ancestor", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "500",
			"/sys/fs/cgroup/parent/leaf/memory.current": "250",
			"/sys/fs/cgroup/parent/memory.max":          "1000",
			"/sys/fs/cgroup/parent/memory.current":      "500",
		}, 0, Sample{500, 1000, "cgroup.v2"}},
		{"large limits compare without overflow", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "4000000000000000000",
			"/sys/fs/cgroup/parent/leaf/memory.current": "2000000000000000000",
			"/sys/fs/cgroup/parent/memory.max":          "8000000000000000000",
			"/sys/fs/cgroup/parent/memory.current":      "6000000000000000000",
		}, 0, Sample{6000000000000000000, 8000000000000000000, "cgroup.v2"}},
		{"v1 unlimited leaf", map[string]string{
			procSelfCgroupPath: "2:memory:/parent/leaf",
			"/sys/fs/cgroup/memory/parent/leaf/memory.limit_in_bytes": "9223372036854771712",
			"/sys/fs/cgroup/memory/parent/leaf/memory.usage_in_bytes": "100",
			"/sys/fs/cgroup/memory/parent/memory.limit_in_bytes":      "1000",
			"/sys/fs/cgroup/memory/parent/memory.usage_in_bytes":      "700",
		}, 0, Sample{700, 1000, "cgroup.v1"}},
		{"unlimited with configured limit uses leaf", map[string]string{
			procSelfCgroupPath:                          "0::/parent/leaf",
			"/sys/fs/cgroup/parent/leaf/memory.max":     "max",
			"/sys/fs/cgroup/parent/leaf/memory.current": "100",
			"/sys/fs/cgroup/parent/memory.max":          "max",
			"/sys/fs/cgroup/parent/memory.current":      "700",
		}, 800, Sample{100, 800, "cgroup.v2+configured"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, hostRead := testSampler(tt.files, tt.configured, false)
			got, err := s.Sample()
			if err != nil || got != tt.want || *hostRead {
				t.Fatalf("Sample() = %+v, %v, hostRead=%t; want %+v", got, err, *hostRead, tt.want)
			}
		})
	}
}

func TestAssignedLimitWithUnreadableUsageFails(t *testing.T) {
	for _, usage := range []string{"", "invalid", "-1"} {
		t.Run("usage="+usage, func(t *testing.T) {
			files := map[string]string{
				procSelfCgroupPath:                          "0::/parent/leaf",
				"/sys/fs/cgroup/parent/leaf/memory.max":     "max",
				"/sys/fs/cgroup/parent/leaf/memory.current": "100",
				"/sys/fs/cgroup/parent/memory.max":          "1000",
				procSelfStatmPath:                           "10 5",
				procMeminfoPath:                             "MemTotal: 1024 kB",
			}
			if usage != "" {
				files["/sys/fs/cgroup/parent/memory.current"] = usage
			}
			for _, configured := range []int64{0, 800} {
				s, hostRead := testSampler(files, configured, false)
				_, err := s.Sample()
				if err == nil || !strings.Contains(err.Error(), "assigned cgroup memory limit") ||
					!strings.Contains(err.Error(), "/sys/fs/cgroup/parent/memory.current") || *hostRead {
					t.Fatalf("configured=%d: error=%v hostRead=%t", configured, err, *hostRead)
				}
			}
		})
	}
	s, hostRead := testSampler(map[string]string{
		procSelfCgroupPath:                          "0::/parent/leaf",
		"/sys/fs/cgroup/parent/leaf/memory.max":     "500",
		"/sys/fs/cgroup/parent/leaf/memory.current": "450",
		"/sys/fs/cgroup/parent/memory.max":          "2000",
		procSelfStatmPath:                           "10 5",
	}, 0, false)
	if _, err := s.Sample(); err == nil || !strings.Contains(err.Error(), "/sys/fs/cgroup/parent/memory.current") || *hostRead {
		t.Fatalf("unreadable ancestor: error=%v hostRead=%t", err, *hostRead)
	}
}

func TestNoAssignedLimitDoesNotUseHost(t *testing.T) {
	for _, limit := range []string{"max", "invalid", "0"} {
		t.Run(limit, func(t *testing.T) {
			s, hostRead := testSampler(map[string]string{
				cgroupV2MemoryLimitPath: limit, cgroupV2MemoryCurrentPath: "123",
				procMeminfoPath: "MemTotal: 1024 kB", procSelfStatmPath: "10 5",
			}, 0, false)
			_, err := s.Sample()
			if err == nil || !strings.Contains(err.Error(), "no usable assigned") {
				t.Fatalf("expected assigned-limit error, got %v", err)
			}
			if *hostRead {
				t.Fatal("strict sampler read host memory")
			}
		})
	}
	s, hostRead := testSampler(map[string]string{
		cgroupV1MemoryLimitPath:   "9223372036854771712",
		cgroupV1MemoryCurrentPath: "123",
	}, 0, false)
	if _, err := s.Sample(); err == nil || !strings.Contains(err.Error(), "no usable assigned") || *hostRead {
		t.Fatalf("unlimited v1: error=%v hostRead=%t", err, *hostRead)
	}
}

func TestPublicSamplerUsesUnlimitedV1WithHostFallback(t *testing.T) {
	s, hostRead := testSampler(map[string]string{
		cgroupV1MemoryLimitPath: "9223372036854771712", cgroupV1MemoryCurrentPath: "300",
	}, 800, true)
	got, err := s.Sample()
	if err != nil || got != (Sample{300, 800, "cgroup.v1+configured"}) || *hostRead {
		t.Fatalf("Sample() = %+v, %v, hostRead=%t", got, err, *hostRead)
	}
}

func TestLegacySamplerPreservesUnlimitedV1Fallback(t *testing.T) {
	s, _ := testSampler(map[string]string{
		cgroupV1MemoryLimitPath: "9223372036854771712", cgroupV1MemoryCurrentPath: "300",
		procMeminfoPath: "MemTotal: 1024 kB", procSelfStatmPath: "10 5",
	}, 0, true)
	legacy := NewLegacySamplerWithReader(800, s.readFile, 4096)
	got, err := legacy.Sample()
	if err != nil || got != (Sample{20480, 800, "process.rss"}) {
		t.Fatalf("legacy Sample() = %+v, %v", got, err)
	}
}

func TestLegacySamplerStillFallsBackWhenCgroupUsageUnreadable(t *testing.T) {
	s, _ := testSampler(map[string]string{
		cgroupV2MemoryLimitPath: "1000",
		procMeminfoPath:         "MemTotal: 1024 kB", procSelfStatmPath: "10 5",
	}, 0, true)
	legacy := NewLegacySamplerWithReader(0, s.readFile, 4096)
	got, err := legacy.Sample()
	if err != nil || got != (Sample{20480, 1048576, "process.rss"}) {
		t.Fatalf("legacy Sample() = %+v, %v", got, err)
	}
}

func TestFallbackSources(t *testing.T) {
	s, hostRead := testSampler(map[string]string{
		procMeminfoPath: "MemTotal: 1024 kB", procSelfStatmPath: "10 5",
	}, 0, true)
	got, err := s.Sample()
	if err != nil || got != (Sample{20480, 1048576, "process.rss"}) || !*hostRead {
		t.Fatalf("host fallback = %+v, %v, hostRead=%t", got, err, *hostRead)
	}

	s, hostRead = testSampler(nil, 8000, false)
	got, err = s.Sample()
	if err != nil || got.Limit != 8000 || got.Current <= 0 || got.Source != "runtime.sys" || *hostRead {
		t.Fatalf("runtime fallback = %+v, %v, hostRead=%t", got, err, *hostRead)
	}
}
