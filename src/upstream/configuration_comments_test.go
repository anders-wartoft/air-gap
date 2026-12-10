package upstream

import (
	"bytes"
	"os"
	"os/exec"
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
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("logStatistics=5\ntargetIP=127.0.0.1\nlogFileName=from-file.log\ntopic=transfer\nlogLevel=INFO\n"), 0600); err != nil {
		t.Fatal(err)
	}
	conf, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_UPSTREAM_LOG_FILE_NAME", "from-environment.log")
	conf = overrideConfiguration(conf)
	conf = parseCommandLineOverrides([]string{"--logStatistics=7"}, conf)
	logConfiguration(conf)

	text := buf.String()
	last := -1
	for _, want := range []string{
		"Configuration:", "Identity and source:", "Transport:", "targetIP: 127.0.0.1",
		"Kafka:", "topic: transfer", "Logging:", "logLevel: INFO",
		"logFileName: from-environment.log", "logStatistics: 7 seconds", "logFormat: text",
	} {
		index := strings.Index(text, want)
		if index <= last {
			t.Fatalf("missing or misplaced %q in %s", want, text)
		}
		last = index
	}
	if strings.Contains(text, "from-file.log") || strings.Contains(text, "logStatistics: 5") {
		t.Fatalf("INFO output contains superseded values: %s", text)
	}
}

func TestTCPShutdownTimeoutConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("tcpShutdownTimeoutMs=1234\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	if c.tcpShutdownTimeoutMs != 1234 {
		t.Fatal("property timeout was not applied")
	}
	t.Setenv("AIRGAP_UPSTREAM_TCP_RETRY_INTERVAL", "")
	t.Setenv("AIRGAP_UPSTREAM_TCP_SHUTDOWN_TIMEOUT_MS", "2345")
	c = overrideConfiguration(c)
	if c.tcpShutdownTimeoutMs != 2345 {
		t.Fatal("shutdown environment override depends on unrelated retry configuration")
	}
	c = parseCommandLineOverrides([]string{"--tcpShutdownTimeoutMs=3456"}, c)
	if c.tcpShutdownTimeoutMs != 3456 {
		t.Fatal("command line did not override shutdown timeout")
	}
	for _, value := range []string{"0", "-1", "9223372036854775807"} {
		if err := os.WriteFile(path, []byte("tcpShutdownTimeoutMs="+value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadParameters(path, DefaultConfiguration()); err == nil {
			t.Fatalf("accepted invalid shutdown timeout %s", value)
		}
	}
}

func TestConfigurationComments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	contents := "# Configuration\n  # eps=invalid\n\n" +
		"id=tcp#1  # TCP output\neps=10\t# events per second\n"
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}

	config, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	if config.id != "tcp#1" || config.eps != 10 {
		t.Fatalf("unexpected configuration: id=%q, eps=%v", config.id, config.eps)
	}
}

func TestKafkaTopicNamesRejectUnderscores(t *testing.T) {
	if topic, ok := os.LookupEnv("AIRGAP_TEST_TOPIC_VALIDATION"); ok {
		c := DefaultConfiguration()
		c.id, c.nic, c.targetIP, c.targetPort = "test", "lo", "127.0.0.1", 1234
		c.source, c.bootstrapServers, c.topic, c.groupID = "kafka", "127.0.0.1:9092", topic, "test"
		checkConfiguration(c)
		return
	}

	for _, tc := range []struct {
		topic string
		valid bool
	}{
		{"transfer", true},
		{"transfer,another-topic", true},
		{"bad_topic", false},
		{"transfer,bad_topic", false},
	} {
		t.Run(tc.topic, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestKafkaTopicNamesRejectUnderscores$")
			cmd.Env = append(os.Environ(), "AIRGAP_TEST_TOPIC_VALIDATION="+tc.topic)
			output, err := cmd.CombinedOutput()
			if tc.valid && err != nil {
				t.Fatalf("valid topic rejected: %v\n%s", err, output)
			}
			if !tc.valid && (err == nil || !strings.Contains(string(output), "underscore")) {
				t.Fatalf("invalid topic not rejected with an explicit error: %v\n%s", err, output)
			}
		})
	}
}

func TestUDPPacingConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("transport=udp\neps=10\nudpPacingDatagramsPerSecond=12000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	if err := config.validateUDPPacing(); err == nil {
		t.Fatal("accepted only one configured rate")
	}
	t.Setenv("AIRGAP_UPSTREAM_UDPPACINGBYTESPERSECOND", "14000000")
	config = overrideConfiguration(config)
	config = parseCommandLineOverrides([]string{"--udpPacingBurstDatagrams=16"}, config)
	if err := config.validateUDPPacing(); err != nil {
		t.Fatal(err)
	}
	if config.eps != 10 || config.udpPacingDatagramsPerSecond != 12000 ||
		config.udpPacingBytesPerSecond != 14000000 || config.udpPacingBurstDatagrams != 16 {
		t.Fatal("pacing settings not applied independently of eps")
	}
	config.transport = "tcp"
	if err := config.validateUDPPacing(); err == nil {
		t.Fatal("accepted UDP pacing for TCP")
	}
}

func TestUDPPacingEnvironmentPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upstream.properties")
	if err := os.WriteFile(path, []byte("transport=udp\nudpPacingDatagramsPerSecond=12000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := ReadParameters(path, DefaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_UPSTREAM_UDPPACINGDATAGRAMSPERSECOND", "13000")
	t.Setenv("AIRGAP_UPSTREAM_UDP_PACING_DATAGRAMS_PER_SECOND", "29000")
	t.Setenv("AIRGAP_UPSTREAM_UDP_PACING_BYTES_PER_SECOND", "40600000")
	t.Setenv("AIRGAP_UPSTREAM_UDP_PACING_BURST_DATAGRAMS", "48")
	config = overrideConfiguration(config)
	if config.udpPacingDatagramsPerSecond != 29000 || config.udpPacingBytesPerSecond != 40600000 ||
		config.udpPacingBurstDatagrams != 48 {
		t.Fatal("canonical environment variables did not override property and legacy environment values")
	}
	config = parseCommandLineOverrides([]string{"--udpPacingDatagramsPerSecond=30000"}, config)
	if err := config.applyTestUDPPacing("20000,28000000,32"); err != nil {
		t.Fatal(err)
	}
	if config.udpPacingDatagramsPerSecond != 30000 || config.udpPacingBytesPerSecond != 40600000 ||
		config.udpPacingBurstDatagrams != 48 {
		t.Fatal("CLI did not take precedence or test defaults replaced environment values")
	}

	t.Setenv("AIRGAP_UPSTREAM_UDP_PACING_DATAGRAMS_PER_SECOND", "0")
	t.Setenv("AIRGAP_UPSTREAM_UDP_PACING_BYTES_PER_SECOND", "0")
	config = overrideConfiguration(config)
	if err := config.validateUDPPacing(); err != nil || config.udpPacingDatagramsPerSecond != 0 ||
		config.udpPacingBytesPerSecond != 0 {
		t.Fatalf("zero rates should disable pacing: %v", err)
	}
}
