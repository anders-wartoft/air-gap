package calibration

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestCalibrationHardwareMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, goos, memory, cpu, wantRAM, wantHumanRAM, wantCPU string
	}{
		{"linux-amd64", "linux", "MemFree: 1 kB\nMemTotal: 16777216 kB\n", "processor: 0\nmodel name: Lab CPU\n", "17179869184", "16.00 GiB", "Lab CPU"},
		{"linux-arm", "linux", "MemTotal: 1048576 kB", "processor: 0\nHardware: Lab ARM\n", "1073741824", "1.00 GiB", "Lab ARM"},
		{"linux-arm-id", "linux", "MemTotal: 1048576 kB", "processor: 0\nCPU implementer: 0x61\nCPU part: 0x000\n", "1073741824", "1.00 GiB", "ARM implementer 0x61, part 0x000"},
		{"macos", "darwin", "17179869184\n", "Apple M4\n", "17179869184", "16.00 GiB", "Apple M4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readFile := func(path string) ([]byte, error) {
				switch path {
				case "/proc/meminfo":
					return []byte(tc.memory), nil
				case "/proc/cpuinfo":
					return []byte(tc.cpu), nil
				default:
					t.Fatalf("unexpected file %s", path)
					return nil, nil
				}
			}
			sysctl := func(key string) ([]byte, error) {
				switch key {
				case "hw.memsize":
					return []byte(tc.memory), nil
				case "machdep.cpu.brand_string":
					return []byte(tc.cpu), nil
				default:
					t.Fatalf("unexpected sysctl %s", key)
					return nil, nil
				}
			}
			meta := calibrationHardwareMetadata(tc.goos, readFile, sysctl, func(format string, args ...any) {
				t.Errorf(format, args...)
			})
			if meta["ramBytes"] != json.Number(tc.wantRAM) || meta["processor"] != tc.wantCPU ||
				meta["cores"] != json.Number(strconv.Itoa(runtime.NumCPU())) || meta["RAM"] != tc.wantHumanRAM {
				t.Fatalf("hardware metadata = %v", meta)
			}
		})
	}
}

func TestCalibrationHardwareMetadataWarnsAndKeepsAvailableFields(t *testing.T) {
	for _, memory := range []string{"MemTotal: 0 kB", "MemTotal: -1 kB", "MemTotal: 2 MB", "MemFree: 10 kB", "MemTotal: 18446744073709551615 kB"} {
		t.Run(memory, func(t *testing.T) {
			var warnings []string
			meta := calibrationHardwareMetadata("linux", func(path string) ([]byte, error) {
				if path == "/proc/meminfo" {
					return []byte(memory), nil
				}
				return []byte("model name: Lab CPU"), nil
			}, nil, func(format string, args ...any) {
				warnings = append(warnings, fmt.Sprintf(format, args...))
			})
			if _, ok := meta["ramBytes"]; ok || meta["processor"] != "Lab CPU" ||
				len(warnings) != 1 || !strings.Contains(warnings[0], "ramBytes") {
				t.Fatalf("metadata = %v; warnings = %v", meta, warnings)
			}
		})
	}
	var warnings []string
	failed := func(string) ([]byte, error) { return nil, errors.New("access denied") }
	meta := calibrationHardwareMetadata("darwin", failed, failed, func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})
	if len(meta) != 1 || meta["cores"] == nil || len(warnings) != 2 {
		t.Fatalf("metadata = %v; warnings = %v", meta, warnings)
	}
}
