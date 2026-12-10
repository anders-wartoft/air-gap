package downstream

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sitia.nu/airgap/src/logging"
)

func TestGroupedStartupConfiguration(t *testing.T) {
	var buf bytes.Buffer
	writer, level, format := logging.StdLogger.Writer(), Logger.GetLogLevel(), Logger.GetFormat()
	logging.StdLogger.SetOutput(&buf)
	Logger.SetLogLevel("INFO")
	if err := Logger.SetFormat("text"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		logging.StdLogger.SetOutput(writer)
		Logger.SetLogLevel(level)
		if err := Logger.SetFormat(format); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("logFileName=from-file.log\ntransport=tcp\ntarget=kafka\nlogLevel=INFO\nclientId=grouped-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	conf, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_LOG_FILE_NAME", "from-environment.log")
	conf = overrideConfiguration(conf)
	logConfiguration(conf)

	text := buf.String()
	last := -1
	for _, want := range []string{
		"Configuration for build", "Identity and source:", "Transport:", "transport: tcp",
		"TCP and TLS:", "TCP ACK settings:", "Kafka:", "clientId: grouped-test",
		"Logging:", "logLevel: INFO", "logFileName: from-environment.log",
		"logStatistics:", "logFormat: text",
	} {
		index := strings.Index(text, want)
		if index <= last {
			t.Fatalf("missing or misplaced %q in %s", want, text)
		}
		last = index
	}
	if strings.Contains(text, "from-file.log") || strings.Count(text, "internalTopic:") != 1 ||
		strings.Count(text, "topicTranslations:") != 1 {
		t.Fatalf("INFO output contains obsolete or duplicate values: %s", text)
	}
}

func TestTCPACKConfigurationOverrides(t *testing.T) {
	defaults := defaultConfiguration()
	if defaults.tcpAck.Mode != 0 || defaults.tcpAck.Enabled() {
		t.Fatalf("default configuration must retain socket-write delivery: %+v", defaults.tcpAck)
	}
	path := filepath.Join(t.TempDir(), "downstream.properties")
	if err := os.WriteFile(path, []byte("transport=tcp\ntarget=kafka\ntcpAckMode=20\ntcpAckMaxInFlight=64\ntcpAckTimeoutMs=3000\ntcpAckFlushIntervalMs=15\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfigurationFile(path, defaultConfiguration(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_DOWNSTREAM_TCP_ACK_MODE", "32")
	c = overrideConfiguration(c)
	if c.tcpAck.Mode != 32 || c.tcpAck.MaxInFlight != 64 || c.tcpAck.TimeoutMs != 3000 || c.tcpAck.FlushIntervalMs != 15 {
		t.Fatalf("property/environment ACK configuration = %+v", c.tcpAck)
	}
	c = parseCommandLineOverrides([]string{"--tcpAckMode=1", "--tcpAckMaxInFlight=1"}, c)
	if c.tcpAck.Mode != 1 || c.tcpAck.MaxInFlight != 1 || !c.tcpAck.Enabled() {
		t.Fatalf("command-line per-event ACK configuration = %+v", c.tcpAck)
	}
	c = parseCommandLineOverrides([]string{"--tcpAckMode=0"}, c)
	if c.tcpAck.Enabled() {
		t.Fatalf("mode 0 must disable application ACKs: %+v", c.tcpAck)
	}
}
