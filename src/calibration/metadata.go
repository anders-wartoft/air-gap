package calibration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"sitia.nu/airgap/src/internal/calibrationmeta"
	"sitia.nu/airgap/src/version"
)

func calibrationSysctl(name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/sbin/sysctl", "-n", name).Output()
}

func calibrationHardwareMetadata(goos string, readFile func(string) ([]byte, error), sysctl func(string) ([]byte, error), logf func(string, ...any)) calibrationmeta.Metadata {
	meta := calibrationmeta.Metadata{"cores": json.Number(strconv.Itoa(runtime.NumCPU()))}
	var ram, processor []byte
	var ramErr, processorErr error
	switch goos {
	case "linux":
		ram, ramErr = readFile("/proc/meminfo")
		if ramErr == nil {
			ram = []byte(calibrationProcValue(ram, "MemTotal"))
		}
		processor, processorErr = readFile("/proc/cpuinfo")
		if processorErr == nil {
			processor = []byte(calibrationProcessor(processor))
		}
	case "darwin":
		ram, ramErr = sysctl("hw.memsize")
		processor, processorErr = sysctl("machdep.cpu.brand_string")
	default:
		ramErr = fmt.Errorf("hardware metadata is unsupported on %s", goos)
		processorErr = ramErr
	}
	if ramErr == nil {
		value := strings.TrimSpace(string(ram))
		multiplier := uint64(1)
		if goos == "linux" {
			fields := strings.Fields(value)
			if len(fields) != 2 || fields[1] != "kB" {
				ramErr = errors.New("expected MemTotal in kB")
			} else {
				value, multiplier = fields[0], 1024
			}
		}
		if ramErr == nil {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil || n == 0 || n > uint64(1<<63-1)/multiplier {
				ramErr = fmt.Errorf("invalid total RAM %q", value)
			} else {
				meta["ramBytes"] = json.Number(strconv.FormatUint(n*multiplier, 10))
				meta["RAM"] = fmt.Sprintf("%.2f GiB", float64(n*multiplier)/(1<<30))
			}
		}
	}
	if processorErr == nil {
		if value := strings.TrimSpace(string(processor)); value != "" {
			meta["processor"] = value
		} else {
			processorErr = errors.New("processor model is unavailable")
		}
	}
	for _, field := range []struct {
		name string
		err  error
	}{{"ramBytes", ramErr}, {"processor", processorErr}} {
		if field.err != nil {
			logf("WARNING: reading calibration %s metadata: %v", field.name, field.err)
		}
	}
	return meta
}

func calibrationProcValue(data []byte, keys ...string) string {
	for _, key := range keys {
		for _, line := range strings.Split(string(data), "\n") {
			name, value, ok := strings.Cut(line, ":")
			if ok && strings.TrimSpace(name) == key && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}

func calibrationProcessor(data []byte) string {
	if model := calibrationProcValue(data, "model name", "Hardware", "Processor"); model != "" {
		return model
	}
	implementer := calibrationProcValue(data, "CPU implementer")
	part := calibrationProcValue(data, "CPU part")
	if implementer != "" && part != "" {
		return fmt.Sprintf("ARM implementer %s, part %s", implementer, part)
	}
	return ""
}

// MachineMetadata describes the local endpoint, using its configured interface.
func MachineMetadata(id, nic, build string, logf func(string, ...any)) calibrationmeta.Metadata {
	meta := calibrationHardwareMetadata(runtime.GOOS, os.ReadFile, calibrationSysctl, logf)
	meta["id"], meta["interface"] = id, nic
	meta["version"], meta["build"] = version.GitVersion, build
	meta["os"], meta["arch"] = runtime.GOOS, runtime.GOARCH
	if hostname, err := os.Hostname(); err != nil {
		logf("WARNING: reading calibration hostname: %v", err)
	} else {
		meta["hostname"] = hostname
	}
	iface, err := net.InterfaceByName(nic)
	if err != nil {
		logf("WARNING: reading calibration interface %q: %v", nic, err)
		return meta
	}
	addrs, err := iface.Addrs()
	if err != nil {
		logf("WARNING: reading calibration interface %q addresses: %v", nic, err)
		return meta
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP.IsUnspecified() || ipNet.IP.IsMulticast() {
			continue
		}
		if v4 := ipNet.IP.To4(); v4 != nil {
			meta["ip"] = v4.String()
			return meta
		}
		if meta["ip"] == nil {
			meta["ip"] = ipNet.IP.String()
		}
	}
	if meta["ip"] == nil {
		logf("WARNING: no IP address found on calibration interface %q", nic)
	}
	return meta
}
