package upstream

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"sitia.nu/airgap/src/filter"
	"sitia.nu/airgap/src/inputfilter"
	"sitia.nu/airgap/src/internal/envoverride"
	"sitia.nu/airgap/src/internal/pinnedtls"
	"sitia.nu/airgap/src/internal/properties"
	"sitia.nu/airgap/src/internal/tcpack"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udpauth"
)

type TransferConfiguration struct {
	sourceIDEnabled                     bool
	sourceID                            string
	topicPattern                        string
	id                                  string           // unique id for this upstream
	nic                                 string           // network interface card
	targetIP                            string           // target IP address
	targetPort                          int              // target port
	transport                           string           // transport protocol: udp or tcp (default: udp)
	bootstrapServers                    string           // Kafka bootstrap servers
	topic                               string           // Kafka topic
	groupID                             string           // Kafka group ID
	payloadSize                         uint16           // Maximum Length of payload before fragmentations starts
	from                                string           // Start time for reading from Kafka
	udpAuth                             udpauth.Settings // authenticated UDP sender settings
	source                              string           // source of the messages, kafka or random
	logFileName                         string           // log file name, redirect logging to a file from the console
	sendingThreads                      []map[string]int // array of objects with thread names and offsets
	certFile                            string           // Certificate to use to communicate with Kafka with TLS
	keyFile                             string           // Key file to use for TLS
	caFile                              string           // CA file to use for TLS
	keyPasswordFile                     string           // File containing the password to decrypt the key file
	kafkaTLSRequireHybridKeyExchange    bool
	kafkaTLSRequireMLDSAPeer            bool
	deliverFilter                       string                   // filter configuration
	topicTranslations                   string                   // topic translations in JSON format
	translations                        map[string]string        // map from input topic to output topic (derived from topicTranslations)
	filter                              *filter.Filter           // filter instance
	inputFilterRules                    string                   // input filter rules (file path or inline)
	inputFilterDefaultAction            string                   // default action when no rules match (allow or deny)
	inputFilterTimeout                  int                      // regex match timeout in milliseconds (default 100)
	inputFilter                         *inputfilter.InputFilter // input filter instance
	partitionStartValue                 int                      // value added to source partition number before sending
	eps                                 float64                  // events per second
	udpPacingDatagramsPerSecond         int
	udpPacingBytesPerSecond             int
	udpPacingBurstDatagrams             int
	explicitUDPPacing                   bool
	logLevel                            string // log level: DEBUG, INFO, WARN, ERROR, FATAL
	logStatistics                       int32  // log statistics every n seconds, 0 means no logging
	compressWhenLengthExceeds           int    // compress messages when length exceeds this value, 0 means no compression
	tcpRetryInterval                    int    // milliseconds between TCP send retries (default 1000)
	tcpAck                              tcpack.Settings
	tcpShutdownTimeoutMs                int    // overall TCP shutdown budget in milliseconds
	tcpRetryTimes                       int    // max TCP send retries, 0 = infinite (default 0)
	tcpRetryErrorLevel                  string // log level for TCP retry messages (default "WARN")
	tcpTLSEnabled                       bool   // enable TLS for TCP transport (default false)
	tcpTLSCertFile                      string // client certificate file for TCP mTLS
	tcpTLSKeyFile                       string // client private key file for TCP mTLS
	tcpTLSKeyPasswordFile               string // password file for encrypted TCP TLS key
	tcpTLSCAFile                        string // CA certificate file to verify downstream server cert
	tcpTLSServerCNRegex                 string // regex matched against server certificate CN; allows IP-based connections and load-balanced setups
	tcpTLSCipherSuites                  string // TLS protocol policy: empty or "TLS1.3" = TLS 1.3 only; comma-separated TLS 1.2 cipher names = TLS 1.2 with those suites
	tcpTLSRequireHybridKeyExchange      bool   // require X25519MLKEM768 for TCP TLS
	tcpTLSRequireMLDSAPeer              bool
	tcpTLSAuthMode                      string // TCP peer authentication mode: "ca" (default, CA-issued certificates) or "pinned" (exact SHA-256 public-key fingerprints, no CA)
	tcpTLSTrustedKeysDir                string // directory with JSON trust entries for pinned mode; holds the public keys of the downstream servers we accept
	tcpTLSRotationEnabled               bool   // allow acknowledged client identity rotation in pinned mode (default false: never switch identity without an explicit config change)
	tcpTLSPinIdleSeconds                int    // deactivate unused overlapping pins in memory after this many idle seconds; 0 (default) disables aging
	kafkaFetchDefaultBytes              int    // Maximum target bytes per fetch response; default 1 MiB
	kafkaMaxMessageBytes                int    // Maximum bytes requested per partition; must allow the broker's largest record batch
	kafkaChannelBufferSize              int    // Maximum records returned per Kafka poll; bounds records awaiting delivery
	kafkaMaxProcessingTimeMs            int    // Retained compatibility setting for the consumer's maximum processing interval
	kafkaDelayedReadBuffer              bool
	kafkaRetryInterval                  int    // milliseconds to wait after a transient Kafka consumer startup failure (default 5000)
	memoryLimitBytes                    int64  // explicit memory budget in bytes; 0 (default) auto-detects from the cgroup. May only lower a detected cgroup limit, never raise it
	memoryHighWatermarkPercent          int    // pause Kafka record admission when used memory reaches this percentage of the limit (default 80)
	memoryLowWatermarkPercent           int    // resume Kafka record admission when used memory falls back to this percentage of the limit (default 70); must be lower than the high watermark
	memoryCheckIntervalMs               int    // milliseconds between memory samples while deciding whether to pause or resume admission (default 100)
	memoryStallStatusIntervalSeconds    int    // repeat local warning and downstream STATUS while admission stays paused (default 60 seconds); 0 disables alerts
	goMemoryLimitPercent                int    // Go runtime soft memory target as a percentage of the limit (default 60); must be below the low watermark; 0 leaves the runtime limit unchanged
	memoryHighWatermarkLog              string // LEVEL:message written when Kafka record admission is paused, or NONE to stay silent. See messages.go for the template rules
	memoryLowWatermarkLog               string // LEVEL:message written when Kafka record admission resumes, or NONE (default) to stay silent
	maxEventBytes                       int    // largest Kafka record upstream will forward; larger records are replaced by an Airgap Lost Event guard. 0 (default) disables the ceiling
	maxNrMessages                       int    // maximum fragments the downstream accepts per message
	lostEventGuard                      bool   // emit an Airgap Lost Event guard in place of records that cannot be delivered, keeping the offset sequence continuous (default true)
	lostEvent                           string // LEVEL:message written when an event is lost, or NONE to stay silent. Lost-event placeholders are listed in lostEventContext
	airgapLostEventMessage              string // payload delivered in place of a lost record. Keep the AIRGAP LOST EVENT prefix so downstream can find every lost event
	airgapLostEventMessageFormat        string // rendering mode for airgapLostEventMessage: text (default) or json
	lostEventDirectory                  string // directory where the original payload of a lost event is written for forensics; empty disables it
	lostEventDirectoryCompressAfterDays int    // age in days after which stale files in lostEventDirectory are compressed to .zip (default 7)
	lostEventDirectoryDeleteAfterDays   int    // age in days after which stale files in lostEventDirectory are removed (default 60)
	lostMessageTruncatedMessage         string // LEVEL:message emitted when a lost-event file is removed or truncated to reclaim disk space; NONE disables it
	lostMessageTruncatedMessageFormat   string // rendering mode for lostMessageTruncatedMessage: text (default) or json
}

func DefaultConfiguration() TransferConfiguration {
	config := TransferConfiguration{}
	config.sourceID = "default"
	config.source = "random"
	config.logLevel = "INFO"
	config.id = "upstream-1"
	config.transport = "udp"
	config.logFileName = ""
	config.translations = make(map[string]string)
	config.payloadSize = 0 // default auto
	config.sendingThreads = []map[string]int{
		{"now": 0},
	}
	config.eps = -1 // default: no throttle
	config.udpPacingBurstDatagrams = 32
	config.logStatistics = 60
	config.compressWhenLengthExceeds = 0 // default: no compression
	config.inputFilterTimeout = 100      // default: 100ms regex timeout
	config.partitionStartValue = 0
	config.tcpRetryInterval = 1000 // default: 1 second between retries
	config.tcpAck = tcpack.Defaults()
	config.udpAuth = udpauth.NewSettings(udpauth.RoleSender)
	config.tcpShutdownTimeoutMs = 30000
	config.tcpRetryTimes = 0           // default: infinite retries
	config.tcpRetryErrorLevel = "WARN" // default: warn level for retry errors
	config.tcpTLSEnabled = false       // default: plain TCP
	config.tcpTLSCipherSuites = ""     // default: TLS 1.3 enforced
	config.tcpTLSAuthMode = "ca"
	config.kafkaFetchDefaultBytes = 1024 * 1024
	config.kafkaMaxMessageBytes = 100 * 1024 * 1024
	config.kafkaChannelBufferSize = 4
	config.kafkaMaxProcessingTimeMs = 30000
	config.kafkaDelayedReadBuffer = true
	config.kafkaRetryInterval = 5000
	config.memoryLimitBytes = 0
	config.memoryHighWatermarkPercent = 80
	config.memoryLowWatermarkPercent = 70
	config.memoryCheckIntervalMs = 100
	config.memoryStallStatusIntervalSeconds = 60
	config.goMemoryLimitPercent = 60
	config.memoryHighWatermarkLog = defaultMemoryHighWatermarkLog
	config.memoryLowWatermarkLog = defaultMemoryLowWatermarkLog
	config.maxEventBytes = 0
	config.maxNrMessages = int(protocol.DefaultMaxNrMessages)
	config.lostEventGuard = true
	config.lostEvent = defaultLostEvent
	config.airgapLostEventMessage = defaultAirgapLostEventMessage
	config.airgapLostEventMessageFormat = messageFormatText
	config.lostEventDirectory = defaultLostEventDirectory
	config.lostEventDirectoryCompressAfterDays = 7
	config.lostEventDirectoryDeleteAfterDays = 60
	config.lostMessageTruncatedMessage = defaultLostMessageTruncatedMessage
	config.lostMessageTruncatedMessageFormat = messageFormatText
	return config
}

// configAttrs builds the semantic attributes shared by all configuration
// records: the mandatory eventName, the setting name and, when known, the
// value the setting was given.
func configAttrs(event string, setting string, value interface{}) logging.Attrs {
	attrs := logging.Event(event, logging.Str("airgap.config.setting", setting))
	if value != nil {
		attrs = attrs.With(logging.Str("airgap.config.value", fmt.Sprintf("%v", value)))
	}
	return attrs
}

// configApplied describes a setting that was read and accepted.
func configApplied(setting string, value interface{}) logging.Attrs {
	return configAttrs(logging.EventConfigApplied, setting, value)
}

// configOverride describes a setting replaced by an environment variable or
// a command line flag, named by source.
func configOverride(setting string, source string, value interface{}) logging.Attrs {
	return configAttrs(logging.EventConfigOverride, setting, value).With(logging.Str("airgap.config.source", source))
}

// configInvalid describes a setting that was rejected.
func configInvalid(setting string, value interface{}) logging.Attrs {
	return configAttrs(logging.EventConfigInvalid, setting, value).With(logging.Failure())
}

// Parse the configuration file and return a TransferConfiguration struct.
func (c *TransferConfiguration) udpPacingSettings() map[string]*int {
	return map[string]*int{
		"udpPacingDatagramsPerSecond": &c.udpPacingDatagramsPerSecond,
		"udpPacingBytesPerSecond":     &c.udpPacingBytesPerSecond,
		"udpPacingBurstDatagrams":     &c.udpPacingBurstDatagrams,
	}
}

func setUDPPacingSetting(key, value string, dest *int) error {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return fmt.Errorf("%s must be a nonnegative integer, got %q", key, value)
	}
	*dest = n
	return nil
}

func (c TransferConfiguration) validateUDPPacing() error {
	datagrams, bytes := c.udpPacingDatagramsPerSecond, c.udpPacingBytesPerSecond
	if (datagrams != 0 || bytes != 0) && (datagrams <= 0 || bytes <= 0 || c.transport != "udp") {
		return fmt.Errorf("UDP pacing requires transport=udp and two positive rates (both zero disables it)")
	}
	if c.udpPacingBurstDatagrams < 1 || c.udpPacingBurstDatagrams > 256 {
		return fmt.Errorf("udpPacingBurstDatagrams must be 1..256")
	}
	return nil
}

// Batch tests pass a fallback, not an override of properties, env, or CLI.
func (c *TransferConfiguration) applyTestUDPPacing(value string) error {
	if value == "" || c.explicitUDPPacing || (c.transport != "" && c.transport != "udp") {
		return nil
	}
	var datagrams, bytes, burst int
	parts := strings.Split(value, ",")
	if len(parts) != 3 ||
		setUDPPacingSetting("datagrams/s", parts[0], &datagrams) != nil ||
		setUDPPacingSetting("bytes/s", parts[1], &bytes) != nil ||
		setUDPPacingSetting("burst", parts[2], &burst) != nil ||
		datagrams == 0 || bytes == 0 || burst < 1 || burst > 256 {
		return fmt.Errorf("invalid AIRGAP_TEST_UDP_PACING: expected positive datagrams/s,bytes/s,burst (burst 1..256)")
	}
	c.udpPacingDatagramsPerSecond, c.udpPacingBytesPerSecond, c.udpPacingBurstDatagrams = datagrams, bytes, burst
	return nil
}

func ReadParameters(fileName string, result TransferConfiguration) (TransferConfiguration, error) {
	if fileName == "" {
		// No file, return default configuration
		return result, nil
	}
	Logger.Info(logging.Event(logging.EventConfigLoad,
		logging.Str("file.path", fileName),
	), "Reading configuration from file "+fileName)
	file, err := os.Open(fileName)
	if err != nil {
		return result, fmt.Errorf("read configuration %s: %w", fileName, err)
	}
	defer file.Close()

	Logger.Info(logging.Event(logging.EventConfigLoad,
		logging.Str("file.path", fileName),
	), "Reading configuration from file "+fileName)

	scanner := bufio.NewScanner(file)
	pacingSettings := result.udpPacingSettings()
	for scanner.Scan() {
		line := properties.StripComment(scanner.Text())
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		if handled, err := properties.RemovedUDPEncryption(key, value); handled {
			if err != nil {
				return result, fmt.Errorf("%s: %w", fileName, err)
			}
			continue
		}
		if handled, err := result.udpAuth.Set(key, value); handled {
			if err != nil {
				return result, fmt.Errorf("%s: %w", fileName, err)
			}
			logValue := result.udpAuth.LogValue(key)
			Logger.Debugf(configApplied(key, logValue), "%s: %s", key, logValue)
			continue
		}
		if handled, err := result.setSourceSetting(key, value); handled {
			if err != nil {
				return result, err
			}
			continue
		}
		if dest := pacingSettings[key]; dest != nil {
			result.explicitUDPPacing = true
			if err := setUDPPacingSetting(key, value, dest); err != nil {
				return result, err
			}
			continue
		}
		switch key {
		case "eps":
			tmp, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return result, fmt.Errorf("Error in config eps. Illegal value: %s. Legal values are float >= -1", value)
			} else {
				result.eps = tmp
				Logger.Debugf(configApplied("eps", tmp), "eps: %f", tmp)
			}
		case "id":
			result.id = value
			logging.Logger.SetInstanceID(value)
			Logger.Debugf(configApplied("id", value), "id: %s", value)
		case logging.OptionFormat, logging.OptionHash, logging.OptionHashChain,
			logging.OptionSigningCertificate, logging.OptionSigningKey,
			logging.OptionSignerID, logging.OptionSigningEKU:
			if _, err := logging.ApplyOption(key, value); err != nil {
				return result, err
			}
			Logger.Debugf(configApplied(key, value), "%s: %s", key, value)
		case "payloadSize":
			if value == "auto" {
				result.payloadSize = 0
			} else {
				tmp, err := strconv.Atoi(value)
				if err != nil {
					return result, fmt.Errorf("Error in config payloadSize. Illegal value: %s. Legal values are 'auto' or a two byte integer", value)
				} else if tmp < 0 || tmp > 65535 {
					return result, fmt.Errorf("Error in config payloadSize. Illegal value: %s. Legal values are 'auto' or 0-65535", value)
				} else {
					result.payloadSize = uint16(tmp)
				}
			}
			Logger.Debugf(configApplied("payloadSize", result.payloadSize), "payloadSize: %d", result.payloadSize)
		case "nic":
			result.nic = value
			Logger.Debugf(configApplied("nic", value), "nic: %s", value)
		case "topicTranslations":
			// Json like {"inputTopic1":"outputTopic1","inputTopic2":"outputTopic2"}
			result.topicTranslations = value
		case "logFileName":
			result.logFileName = value
			Logger.Debugf(configApplied("logFileName", value), "logFileName: %s", value)
		case "targetIP":
			result.targetIP = value
			Logger.Debugf(configApplied("targetIP", value), "targetIP: %s", value)
		case "targetPort":
			tmp, err := strconv.Atoi(value)
			if err != nil {
				return result, fmt.Errorf("Error in config targetPort. Illegal value: %s. Legal values are 0-65535", value)
			} else {
				if tmp < 0 || tmp > 65535 {
					return result, fmt.Errorf("Error in config targetPort. Illegal value: %s. Legal values are 0-65535", value)
				} else {
					result.targetPort = tmp
				}
			}
			Logger.Debugf(configApplied("targetPort", result.targetPort), "targetPort: %d", result.targetPort)
		case "transport":
			transport := strings.ToLower(value)
			if transport != "udp" && transport != "tcp" {
				return result, fmt.Errorf("Error in config transport. Illegal value: %s. Legal values are 'udp' or 'tcp'", value)
			}
			result.transport = transport
			Logger.Debugf(configApplied("transport", result.transport), "transport: %s", result.transport)
		case "bootstrapServers":
			result.bootstrapServers = value
			Logger.Debugf(configApplied("bootstrapServers", value), "bootstrapServers: %s", value)
		case "topic":
			result.topic = value
			Logger.Debugf(configApplied("topic", value), "topic: %s", value)
		case "groupID":
			result.groupID = value
		case "from":
			result.from = value
			Logger.Debugf(configApplied("from", value), "from: %s", value)
		case "source":
			if value == "kafka" || value == "random" {
				result.source = value
			} else {
				return result, fmt.Errorf("Unknown source %s. Legal values are 'kafka' or 'random'.", value)
			}
			Logger.Debugf(configApplied("source", value), "source: %s", value)
		case "logLevel":
			result.logLevel = strings.ToUpper(value)
			Logger.Debugf(configApplied("logLevel", result.logLevel), "logLevel: %s", result.logLevel)
		case "sendingThreads":
			// Remove the old value for result.sendingThreads
			result.sendingThreads = nil
			// Read the new ones
			if err := json.Unmarshal([]byte(value), &result.sendingThreads); err != nil {
				return result, fmt.Errorf("Error in config sendingThreads. Illegal value: %s. Legal values are an array of objects", value)
			}
			Logger.Debugf(configApplied("sendingThreads", result.sendingThreads), "sendingThreads: %v", result.sendingThreads)

		case "certFile":
			result.certFile = value
			Logger.Debugf(configApplied("certFile", value), "certFile: %s", value)
		case "keyFile":
			result.keyFile = value
			Logger.Debugf(configApplied("keyFile", value), "keyFile: %s", value)
		case "caFile":
			result.caFile = value
			Logger.Debugf(configApplied("caFile", value), "caFile: %s", value)
		case "keyPasswordFile":
			result.keyPasswordFile = value
		case "kafkaTLSRequireHybridKeyExchange":
			result.kafkaTLSRequireHybridKeyExchange, err = kafka.ParseHybridKeyExchange(value)
			if err != nil {
				return result, err
			}
		case "kafkaTLSRequireMLDSAPeer":
			result.kafkaTLSRequireMLDSAPeer, err = kafka.ParseMLDSAPeer(value)
			if err != nil {
				return result, err
			}
		case "deliverFilter":
			result.deliverFilter = value
			Logger.Debugf(configApplied("deliverFilter", value), "deliverFilter: %s", value)
		case "logStatistics":
			tmp, err := strconv.Atoi(value)
			if err != nil {
				return result, fmt.Errorf("Error in config logStatistics. Illegal value: %s. Legal values are a non-negative integer", value)
			} else {
				if tmp < 0 {
					return result, fmt.Errorf("Error in config logStatistics. Illegal value: %s. Legal values are a non-negative integer", value)
				} else if tmp > math.MaxInt32 {
					return result, fmt.Errorf("Error in config logStatistics. Illegal value: %s. Legal values are a non-negative integer below %d", value, math.MaxInt32)
				} else {
					// Safe: tmp is checked to fit in int32 above, and Logger.Fatalf terminates execution if not.
					// codeql[incorrect-integer-conversion]: value is checked and fatal error terminates on overflow
					result.logStatistics = int32(tmp)
					Logger.Debugf(configApplied("logStatistics", result.logStatistics), "logStatistics: %d", result.logStatistics)
				}
			}
		case "compressWhenLengthExceeds":
			tmp, err := strconv.Atoi(value)
			if err != nil {
				return result, fmt.Errorf("Error in config compressWhenLengthExceeds. Illegal value: %s. Legal values are a non-negative integer", value)
			} else {
				if tmp < 0 {
					return result, fmt.Errorf("Error in config compressWhenLengthExceeds. Illegal value: %s. Legal values are a non-negative integer", value)
				} else {
					result.compressWhenLengthExceeds = tmp
					Logger.Debugf(configApplied("compressWhenLengthExceeds", result.compressWhenLengthExceeds), "compressWhenLengthExceeds: %d", result.compressWhenLengthExceeds)
				}
			}
		case "kafkaFetchDefaultBytes", "kafkaMaxMessageBytes", "kafkaChannelBufferSize", "kafkaMaxProcessingTimeMs", "kafkaRetryInterval",
			"memoryHighWatermarkPercent", "memoryLowWatermarkPercent",
			"memoryCheckIntervalMs", "memoryStallStatusIntervalSeconds", "goMemoryLimitPercent", "maxEventBytes", "maxNrMessages":
			tmp, err := strconv.Atoi(value)
			if err != nil || tmp < 0 {
				return result, fmt.Errorf("Error in config %s. Illegal value: %s. Legal values are non-negative integers", key, value)
			}
			if key == "maxNrMessages" && (tmp < 1 || tmp > math.MaxUint16) {
				return result, fmt.Errorf("invalid maxNrMessages %s: legal values are 1-65535", value)
			}
			switch key {
			case "kafkaFetchDefaultBytes":
				result.kafkaFetchDefaultBytes = tmp
			case "kafkaMaxMessageBytes":
				result.kafkaMaxMessageBytes = tmp
			case "kafkaChannelBufferSize":
				result.kafkaChannelBufferSize = tmp
			case "kafkaMaxProcessingTimeMs":
				result.kafkaMaxProcessingTimeMs = tmp
			case "kafkaRetryInterval":
				result.kafkaRetryInterval = tmp
			case "memoryHighWatermarkPercent":
				result.memoryHighWatermarkPercent = tmp
			case "memoryLowWatermarkPercent":
				result.memoryLowWatermarkPercent = tmp
			case "memoryCheckIntervalMs":
				result.memoryCheckIntervalMs = tmp
			case "memoryStallStatusIntervalSeconds":
				result.memoryStallStatusIntervalSeconds = tmp
			case "goMemoryLimitPercent":
				result.goMemoryLimitPercent = tmp
			case "maxEventBytes":
				result.maxEventBytes = tmp
			case "maxNrMessages":
				result.maxNrMessages = tmp
			}
			Logger.Debugf(configApplied(key, tmp), "%s: %d", key, tmp)
		case "kafkaDelayedReadBuffer", "lostEventGuard":
			tmp, err := strconv.ParseBool(value)
			if err != nil {
				return result, fmt.Errorf("Error in config %s. Illegal value: %s. Legal values are true or false", key, value)
			}
			if key == "kafkaDelayedReadBuffer" {
				result.kafkaDelayedReadBuffer = tmp
			} else {
				result.lostEventGuard = tmp
			}
			Logger.Debugf(configApplied(key, tmp), "%s: %t", key, tmp)
		case "lostEvent":
			result.lostEvent = value
			Logger.Debugf(configApplied("lostEvent", value), "lostEvent: %s", value)
		case "airgapLostEventMessage":
			result.airgapLostEventMessage = value
			Logger.Debugf(configApplied("airgapLostEventMessage", value), "airgapLostEventMessage: %s", value)
		case "airgapLostEventMessageFormat":
			value = strings.ToLower(strings.TrimSpace(value))
			if value != messageFormatText && value != messageFormatJSON {
				return result, fmt.Errorf("Error in config airgapLostEventMessageFormat. Illegal value: %s. Legal values are text or json", value)
			}
			result.airgapLostEventMessageFormat = value
			Logger.Debugf(configApplied("airgapLostEventMessageFormat", value), "airgapLostEventMessageFormat: %s", value)
		case "memoryHighWatermarkLog":
			result.memoryHighWatermarkLog = value
			Logger.Debugf(configApplied("memoryHighWatermarkLog", value), "memoryHighWatermarkLog: %s", value)
		case "memoryLowWatermarkLog":
			result.memoryLowWatermarkLog = value
			Logger.Debugf(configApplied("memoryLowWatermarkLog", value), "memoryLowWatermarkLog: %s", value)
		case "lostEventDirectory":
			result.lostEventDirectory = value
			Logger.Debugf(configApplied("lostEventDirectory", value), "lostEventDirectory: %s", value)
		case "lostEventDirectoryCompressAfterDays":
			tmp, err := strconv.Atoi(value)
			if err != nil || tmp < 0 {
				return result, fmt.Errorf("Error in config lostEventDirectoryCompressAfterDays. Illegal value: %s. Legal values are non-negative integers", value)
			}
			result.lostEventDirectoryCompressAfterDays = tmp
			Logger.Debugf(configApplied("lostEventDirectoryCompressAfterDays", tmp), "lostEventDirectoryCompressAfterDays: %d", tmp)
		case "lostEventDirectoryDeleteAfterDays":
			tmp, err := strconv.Atoi(value)
			if err != nil || tmp < 0 {
				return result, fmt.Errorf("Error in config lostEventDirectoryDeleteAfterDays. Illegal value: %s. Legal values are non-negative integers", value)
			}
			result.lostEventDirectoryDeleteAfterDays = tmp
			Logger.Debugf(configApplied("lostEventDirectoryDeleteAfterDays", tmp), "lostEventDirectoryDeleteAfterDays: %d", tmp)
		case "lostMessageTruncatedMessage":
			result.lostMessageTruncatedMessage = value
			Logger.Debugf(configApplied("lostMessageTruncatedMessage", value), "lostMessageTruncatedMessage: %s", value)
		case "lostMessageTruncatedMessageFormat":
			value = strings.ToLower(strings.TrimSpace(value))
			if value != messageFormatText && value != messageFormatJSON {
				return result, fmt.Errorf("Error in config lostMessageTruncatedMessageFormat. Illegal value: %s. Legal values are text or json", value)
			}
			result.lostMessageTruncatedMessageFormat = value
			Logger.Debugf(configApplied("lostMessageTruncatedMessageFormat", value), "lostMessageTruncatedMessageFormat: %s", value)
		case "memoryLimitBytes":
			tmp, err := strconv.ParseInt(value, 10, 64)
			if err != nil || tmp < 0 {
				return result, fmt.Errorf("Error in config memoryLimitBytes. Illegal value: %s. Legal values are non-negative integers", value)
			}
			result.memoryLimitBytes = tmp
			Logger.Debugf(configApplied(key, tmp), "%s: %d", key, tmp)
		case "inputFilterRules":
			result.inputFilterRules = value
			Logger.Debugf(configApplied("inputFilterRules", value), "inputFilterRules: %s", value)
		case "inputFilterDefaultAction":
			result.inputFilterDefaultAction = strings.ToLower(value)
			Logger.Debugf(configApplied("inputFilterDefaultAction", result.inputFilterDefaultAction), "inputFilterDefaultAction: %s", result.inputFilterDefaultAction)
		case "inputFilterTimeout":
			tmp, err := strconv.Atoi(value)
			if err != nil {
				return result, fmt.Errorf("Error in config inputFilterTimeout. Illegal value: %s. Legal values are a positive integer (milliseconds)", value)
			} else {
				if tmp <= 0 {
					return result, fmt.Errorf("Error in config inputFilterTimeout. Illegal value: %s. Legal values are a positive integer (milliseconds)", value)
				} else {
					result.inputFilterTimeout = tmp
					Logger.Debugf(configApplied("inputFilterTimeout", result.inputFilterTimeout), "inputFilterTimeout: %d", result.inputFilterTimeout)
				}
			}
		case "partitionStartValue":
			tmp, err := strconv.Atoi(value)
			if err != nil {
				return result, fmt.Errorf("Error in config partitionStartValue. Illegal value: %s. Legal values are a non-negative integer", value)
			} else {
				if tmp < 0 {
					return result, fmt.Errorf("Error in config partitionStartValue. Illegal value: %s. Legal values are a non-negative integer", value)
				} else {
					result.partitionStartValue = tmp
					Logger.Debugf(configApplied("partitionStartValue", result.partitionStartValue), "partitionStartValue: %d", result.partitionStartValue)
				}
			}
		case "tcpAckMode", "tcpAckMaxInFlight", "tcpAckTimeoutMs", "tcpAckFlushIntervalMs":
			if err := result.tcpAck.Set(key, value); err != nil {
				return result, err
			}
		case "tcpRetryInterval":
			tmp, err := strconv.Atoi(value)
			if err != nil || tmp <= 0 {
				return result, fmt.Errorf("Error in config tcpRetryInterval. Illegal value: %s. Legal values are a positive integer (milliseconds)", value)
			} else {
				result.tcpRetryInterval = tmp
				Logger.Debugf(configApplied("tcpRetryInterval", tmp), "tcpRetryInterval: %d", tmp)
			}
		case "tcpShutdownTimeoutMs":
			tmp, err := strconv.Atoi(value)
			if err != nil || tmp <= 0 || int64(tmp) > math.MaxInt64/int64(time.Millisecond) {
				return result, fmt.Errorf("invalid tcpShutdownTimeoutMs %q: must be positive milliseconds within time.Duration range", value)
			}
			result.tcpShutdownTimeoutMs = tmp
		case "tcpRetryTimes":
			tmp, err := strconv.Atoi(value)
			if err != nil || tmp < 0 {
				return result, fmt.Errorf("Error in config tcpRetryTimes. Illegal value: %s. Legal values are a non-negative integer (0 = infinite)", value)
			} else {
				result.tcpRetryTimes = tmp
				Logger.Debugf(configApplied("tcpRetryTimes", tmp), "tcpRetryTimes: %d", tmp)
			}
		case "tcpRetryErrorLevel":
			level := strings.ToUpper(value)
			switch level {
			case "DEBUG", "INFO", "WARN", "ERROR":
				result.tcpRetryErrorLevel = level
				Logger.Debugf(configApplied("tcpRetryErrorLevel", level), "tcpRetryErrorLevel: %s", level)
			default:
				return result, fmt.Errorf("Error in config tcpRetryErrorLevel. Illegal value: %s. Legal values are DEBUG, INFO, WARN, ERROR", value)
			}
		case "tcpTLSEnabled":
			tmp, err := strconv.ParseBool(value)
			if err != nil {
				return result, fmt.Errorf("Error in config tcpTLSEnabled. Illegal value: %s. Legal values are true or false", value)
			} else {
				result.tcpTLSEnabled = tmp
				Logger.Debugf(configApplied("tcpTLSEnabled", tmp), "tcpTLSEnabled: %t", tmp)
			}
		case "tcpTLSCertFile":
			result.tcpTLSCertFile = value
			Logger.Debugf(configApplied("tcpTLSCertFile", value), "tcpTLSCertFile: %s", value)
		case "tcpTLSKeyFile":
			result.tcpTLSKeyFile = value
			Logger.Debugf(configApplied("tcpTLSKeyFile", value), "tcpTLSKeyFile: %s", value)
		case "tcpTLSKeyPasswordFile":
			result.tcpTLSKeyPasswordFile = value
		case "tcpTLSCAFile":
			result.tcpTLSCAFile = value
			Logger.Debugf(configApplied("tcpTLSCAFile", value), "tcpTLSCAFile: %s", value)
		case "tcpTLSServerName":
			// Legacy name, still accepted
			result.tcpTLSServerCNRegex = value
			Logger.Debugf(configApplied("tcpTLSServerCNRegex", value), "tcpTLSServerCNRegex (via tcpTLSServerName): %s", value)
		case "tcpTLSServerCNRegex":
			result.tcpTLSServerCNRegex = value
			Logger.Debugf(configApplied("tcpTLSServerCNRegex", value), "tcpTLSServerCNRegex: %s", value)
		case "tcpTLSCipherSuites":
			result.tcpTLSCipherSuites = value
			Logger.Debugf(configApplied("tcpTLSCipherSuites", value), "tcpTLSCipherSuites: %s", value)
		case "tcpTLSRequireHybridKeyExchange":
			if value != "true" && value != "false" {
				return result, fmt.Errorf("invalid tcpTLSRequireHybridKeyExchange; expected true or false")
			}
			result.tcpTLSRequireHybridKeyExchange = value == "true"
		case "tcpTLSRequireMLDSAPeer":
			if value != "true" && value != "false" {
				return result, fmt.Errorf("invalid tcpTLSRequireMLDSAPeer; expected true or false")
			}
			result.tcpTLSRequireMLDSAPeer = value == "true"
		case "tcpTLSAuthMode":
			result.tcpTLSAuthMode = value
		case "tcpTLSTrustedKeysDir":
			result.tcpTLSTrustedKeysDir = value
		case "tcpTLSRotationEnabled":
			if value != "true" && value != "false" {
				return result, fmt.Errorf("invalid tcpTLSRotationEnabled; expected true or false")
			}
			result.tcpTLSRotationEnabled = value == "true"
		case "tcpTLSPinIdleSeconds":
			seconds, err := pinnedtls.ParsePinIdleSeconds(value)
			if err != nil {
				return result, err
			}
			result.tcpTLSPinIdleSeconds = seconds
		default:
			return result, fmt.Errorf("Unknown configuration key: %s", key)
		}
	}

	if result.source == "kafka" {
		// Check the sending threads
		if len(result.sendingThreads) == 0 {
			Logger.Debug(configApplied("sendingThreads", "[{'now': 0}]"), "No sendingThreads found. Adding default: sendingThreads: [{'now': 0}]")
			result.sendingThreads = []map[string]int{
				{"now": 0},
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return result, err
	}

	return result, nil
}

func overrideConfiguration(config TransferConfiguration) TransferConfiguration {
	prefix := "AIRGAP_UPSTREAM_"
	hybrid, err := kafka.HybridKeyExchangeFromEnvironment(config.kafkaTLSRequireHybridKeyExchange, prefix+"KAFKA_TLS_REQUIRE_HYBRID_KEY_EXCHANGE")
	if err != nil {
		Logger.Fatal(configInvalid("kafkaTLSRequireHybridKeyExchange", nil), err)
	}
	config.kafkaTLSRequireHybridKeyExchange = hybrid
	mldsaPeer, err := kafka.MLDSAPeerFromEnvironment(config.kafkaTLSRequireMLDSAPeer, prefix+"KAFKA_TLS_REQUIRE_MLDSA_PEER")
	if err != nil {
		Logger.Fatal(configInvalid("kafkaTLSRequireMLDSAPeer", nil), err)
	}
	config.kafkaTLSRequireMLDSAPeer = mldsaPeer

	Logger.Info(logging.Event(logging.EventConfigOverride,
		logging.Str("airgap.config.source", "environment"),
	), "Checking configuration from environment variables...")
	if err := properties.CheckRemovedUDPEnvironment(prefix, os.LookupEnv); err != nil {
		Logger.Fatal(configInvalid("legacyUDPEncryption", "environment").Merge(logging.Err(err)), err)
	}
	applied, err := config.udpAuth.ApplyEnvironment(prefix, os.LookupEnv, os.Getenv(prefix+"EMPTY_ENV_OVERRIDES") == "true")
	if err != nil {
		Logger.Fatal(configInvalid("udpAuth", "environment").Merge(logging.Err(err)), err)
	}
	for _, name := range applied {
		value := config.udpAuth.LogEnvironmentValue(strings.TrimPrefix(name, prefix))
		Logger.Debug(configOverride(name, name, value), "Overriding UDP authentication configuration with environment variable "+name)
	}
	for _, setting := range tcpack.Environment {
		if value, ok := envoverride.Lookup(prefix, setting.Name); ok {
			if err := config.tcpAck.Set(setting.Property, value); err != nil {
				Logger.Fatal(configInvalid(setting.Property, value), err)
			}
			Logger.Debug(configOverride(setting.Property, prefix+setting.Name, value), "Overriding TCP acknowledgement configuration")
		}
	}
	for setting, suffix := range map[string]string{
		"sourceIdEnabled": "SOURCE_ID_ENABLED", "sourceId": "SOURCE_ID",
		"topicPattern": "TOPIC_PATTERN",
	} {
		if value, ok := os.LookupEnv(prefix + suffix); ok {
			if _, err := config.setSourceSetting(setting, value); err != nil {
				Logger.Fatal(configInvalid(setting, value), err)
			}
		}
	}
	pacingSettings := config.udpPacingSettings()
	for key, suffix := range map[string]string{
		"udpPacingDatagramsPerSecond": "UDP_PACING_DATAGRAMS_PER_SECOND",
		"udpPacingBytesPerSecond":     "UDP_PACING_BYTES_PER_SECOND",
		"udpPacingBurstDatagrams":     "UDP_PACING_BURST_DATAGRAMS",
	} {
		name := prefix + suffix
		value, ok := os.LookupEnv(name)
		if !ok {
			name = prefix + strings.ToUpper(key)
			value, ok = os.LookupEnv(name)
		}
		if ok {
			config.explicitUDPPacing = true
			if err := setUDPPacingSetting(name, value, pacingSettings[key]); err != nil {
				Logger.Fatal(configInvalid(key, value), err)
			}
		}
	}
	if eps, ok := envoverride.Lookup(prefix, "EPS"); ok {
		if epsFloat, err := strconv.ParseFloat(eps, 64); err == nil {
			Logger.Debug(configOverride("eps", prefix+"EPS", eps), "Overriding eps with environment variable: "+prefix+"EPS"+" with value: "+eps)
			config.eps = epsFloat
		}
	}

	if id, ok := envoverride.Lookup(prefix, "ID"); ok {
		Logger.Debug(configOverride("id", prefix+"ID", id), "Overriding id with environment variable: "+prefix+"ID"+" with value: "+id)
		config.id = id
	}

	if nic, ok := envoverride.Lookup(prefix, "NIC"); ok {
		Logger.Debug(configOverride("nic", prefix+"NIC", nic), "Overriding nic with environment variable: "+prefix+"NIC"+" with value: "+nic)
		config.nic = nic
	}

	if targetIP, ok := envoverride.Lookup(prefix, "TARGET_IP"); ok {
		Logger.Debug(configOverride("targetIP", prefix+"TARGET_IP", targetIP), "Overriding targetIP with environment variable: "+prefix+"TARGET_IP"+" with value: "+targetIP)
		config.targetIP = targetIP
	}

	if targetPort, ok := envoverride.Lookup(prefix, "TARGET_PORT"); ok {
		if port, err := strconv.Atoi(targetPort); err == nil {
			Logger.Debug(configOverride("targetPort", prefix+"TARGET_PORT", targetPort), "Overriding targetPort with environment variable: "+prefix+"TARGET_PORT"+" with value: "+targetPort)
			config.targetPort = port
		}
	}
	if transport, ok := envoverride.Lookup(prefix, "TRANSPORT"); ok {
		transport = strings.ToLower(transport)
		if transport == "udp" || transport == "tcp" {
			Logger.Debug(configOverride("transport", prefix+"TRANSPORT", transport), "Overriding transport with environment variable: "+prefix+"TRANSPORT"+" with value: "+transport)
			config.transport = transport
		}
	}
	if bootstrapServers, ok := envoverride.Lookup(prefix, "BOOTSTRAP_SERVERS"); ok {
		Logger.Debug(configOverride("bootstrapServers", prefix+"BOOTSTRAP_SERVERS", bootstrapServers), "Overriding bootstrapServers with environment variable: "+prefix+"BOOTSTRAP_SERVERS"+" with value: "+bootstrapServers)
		config.bootstrapServers = bootstrapServers
	}
	if topic, ok := envoverride.Lookup(prefix, "TOPIC"); ok {
		Logger.Debug(configOverride("topic", prefix+"TOPIC", topic), "Overriding topic with environment variable: "+prefix+"TOPIC"+" with value: "+topic)
		config.topic = topic
	}
	if groupID, ok := envoverride.Lookup(prefix, "GROUP_ID"); ok {
		Logger.Debug(configOverride("groupID", prefix+"GROUP_ID", groupID), "Overriding groupID with environment variable: "+prefix+"GROUP_ID"+" with value: "+groupID)
		config.groupID = groupID
	}
	if payloadSize, ok := envoverride.Lookup(prefix, "PAYLOAD_SIZE"); ok {
		Logger.Debug(configOverride("payloadSize", prefix+"PAYLOAD_SIZE", payloadSize), "Overriding payloadSize with environment variable: "+prefix+"PAYLOAD_SIZE"+" with value: "+payloadSize)
		if payloadSize == "auto" {
			config.payloadSize = 0
		} else if payloadSizeInt, err := strconv.Atoi(payloadSize); err == nil {
			if payloadSizeInt < 0 || payloadSizeInt > 65535 {
				Logger.Fatalf(configInvalid("PAYLOAD_SIZE", payloadSize), "Error in config PAYLOAD_SIZE. Illegal value: %s. Legal values are 'auto' or 0-65535", payloadSize)
				os.Exit(1)
			}
			// Safe: payloadSizeInt is checked to fit in uint16 above, and Logger.Fatalf terminates execution if not.
			// codeql[incorrect-integer-conversion]: value is checked and fatal error terminates on overflow
			config.payloadSize = uint16(payloadSizeInt)
		}
	}
	if topicTranslations, ok := envoverride.Lookup(prefix, "TOPIC_TRANSLATIONS"); ok {
		Logger.Debug(configOverride("topicTranslations", prefix+"TOPIC_TRANSLATIONS", topicTranslations), "Overriding topicTranslations with environment variable: "+prefix+"TOPIC_TRANSLATIONS"+" with value: "+topicTranslations)
		config.topicTranslations = topicTranslations
	}
	if from, ok := envoverride.Lookup(prefix, "FROM"); ok {
		Logger.Debug(configOverride("from", prefix+"FROM", from), "Overriding from with environment variable: "+prefix+"FROM"+" with value: "+from)
		config.from = from
	}
	if logLevel, ok := envoverride.Lookup(prefix, "LOG_LEVEL"); ok {
		Logger.Debug(configOverride("logLevel", prefix+"LOG_LEVEL", logLevel), "Overriding logLevel with environment variable: "+prefix+"LOG_LEVEL"+" with value: "+logLevel)
		config.logLevel = logLevel
	}
	if logFileName, ok := envoverride.Lookup(prefix, "LOG_FILE_NAME"); ok {
		Logger.Debug(configOverride("logFileName", prefix+"LOG_FILE_NAME", logFileName), "Overriding logFileName with environment variable: "+prefix+"LOG_FILE_NAME"+" with value: "+logFileName)
		config.logFileName = logFileName
	}
	if err := logging.ApplyEnvironmentOptions(prefix); err != nil {
		Logger.Fatalf(configInvalid("loggingOptions", prefix).With(logging.ErrorType(err)), "%v", err)
	}
	if sendingThreads, ok := envoverride.Lookup(prefix, "SENDING_THREADS"); ok {
		Logger.Debug(configOverride("sendingThreads", prefix+"SENDING_THREADS", sendingThreads), "Overriding sendingThreads with environment variable: "+prefix+"SENDING_THREADS"+" with value: "+sendingThreads)
		if err := json.Unmarshal([]byte(sendingThreads), &config.sendingThreads); err != nil {
			Logger.Fatalf(configInvalid("sendingThreads", sendingThreads).With(logging.ErrorType(err)), "Error parsing SENDING_THREADS: %v", err)
		}
	}
	if certFile, ok := envoverride.Lookup(prefix, "CERT_FILE"); ok {
		Logger.Debug(configOverride("certFile", prefix+"CERT_FILE", certFile), "Overriding certFile with environment variable: "+prefix+"CERT_FILE"+" with value: "+certFile)
		config.certFile = certFile
	}
	if keyFile, ok := envoverride.Lookup(prefix, "KEY_FILE"); ok {
		Logger.Debug(configOverride("keyFile", prefix+"KEY_FILE", keyFile), "Overriding keyFile with environment variable: "+prefix+"KEY_FILE"+" with value: "+keyFile)
		config.keyFile = keyFile
	}
	if caFile, ok := envoverride.Lookup(prefix, "CA_FILE"); ok {
		Logger.Debug(configOverride("caFile", prefix+"CA_FILE", caFile), "Overriding caFile with environment variable: "+prefix+"CA_FILE"+" with value: "+caFile)
		config.caFile = caFile
	}
	if keyPasswordFile, ok := envoverride.Lookup(prefix, "KEY_PASSWORD_FILE"); ok {
		config.keyPasswordFile = keyPasswordFile
	}
	if source, ok := envoverride.Lookup(prefix, "SOURCE"); ok {
		Logger.Debug(configOverride("source", prefix+"SOURCE", source), "Overriding source with environment variable: "+prefix+"SOURCE"+" with value: "+source)
		config.source = source
	}
	if deliverFilter, ok := envoverride.Lookup(prefix, "DELIVER_FILTER"); ok {
		Logger.Debug(configOverride("deliverFilter", prefix+"DELIVER_FILTER", deliverFilter), "Overriding deliverFilter with environment variable: "+prefix+"DELIVER_FILTER"+" with value: "+deliverFilter)
		config.deliverFilter = deliverFilter
	}
	if logStatistics, ok := envoverride.Lookup(prefix, "LOG_STATISTICS"); ok {
		if logStatisticsInt, err := strconv.Atoi(logStatistics); err == nil {
			if logStatisticsInt < 0 || logStatisticsInt > math.MaxInt32 {
				Logger.Fatalf(configInvalid("LOG_STATISTICS", logStatistics), "Error in config LOG_STATISTICS. Illegal value: %s. Legal values are a non-negative integer below %d", logStatistics, math.MaxInt32)
				os.Exit(1)
			}
			Logger.Debug(configOverride("logStatistics", prefix+"LOG_STATISTICS", logStatistics), "Overriding logStatistics with environment variable: "+prefix+"LOG_STATISTICS"+" with value: "+logStatistics)
			// Safe: logStatisticsInt is checked to fit in int32 above, and Logger.Fatalf terminates execution if not.
			// codeql[incorrect-integer-conversion]: value is checked and fatal error terminates on overflow
			config.logStatistics = int32(logStatisticsInt)
		}
	}
	if compressWhenLengthExceeds, ok := envoverride.Lookup(prefix, "COMPRESS_WHEN_LENGTH_EXCEEDS"); ok {
		if compressWhenLengthExceedsInt, err := strconv.Atoi(compressWhenLengthExceeds); err == nil {
			Logger.Debug(configOverride("compressWhenLengthExceeds", prefix+"COMPRESS_WHEN_LENGTH_EXCEEDS", compressWhenLengthExceeds), "Overriding compressWhenLengthExceeds with environment variable: "+prefix+"COMPRESS_WHEN_LENGTH_EXCEEDS"+" with value: "+compressWhenLengthExceeds)
			config.compressWhenLengthExceeds = compressWhenLengthExceedsInt
		}
	}
	applyIntEnvironment(prefix, "KAFKA_FETCH_DEFAULT_BYTES", "kafkaFetchDefaultBytes", &config.kafkaFetchDefaultBytes)
	applyIntEnvironment(prefix, "KAFKA_MAX_MESSAGE_BYTES", "kafkaMaxMessageBytes", &config.kafkaMaxMessageBytes)
	applyIntEnvironment(prefix, "KAFKA_CHANNEL_BUFFER_SIZE", "kafkaChannelBufferSize", &config.kafkaChannelBufferSize)
	applyIntEnvironment(prefix, "KAFKA_MAX_PROCESSING_TIME_MS", "kafkaMaxProcessingTimeMs", &config.kafkaMaxProcessingTimeMs)
	const delayedReadBufferEnv = "KAFKA_DELAYED_READ_BUFFER"
	if value, ok := envoverride.Lookup(prefix, delayedReadBufferEnv); ok {
		env := prefix + delayedReadBufferEnv
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			Logger.Fatalf(configInvalid("kafkaDelayedReadBuffer", value).With(logging.Str("airgap.config.source", env)),
				"Error in environment variable %s. Illegal value: %s. Legal values are true or false", env, value)
		}
		Logger.Debugf(configOverride("kafkaDelayedReadBuffer", env, value), "Overriding kafkaDelayedReadBuffer with %s=%t", env, enabled)
		config.kafkaDelayedReadBuffer = enabled
	}
	applyIntEnvironment(prefix, "KAFKA_RETRY_INTERVAL", "kafkaRetryInterval", &config.kafkaRetryInterval)
	applyInt64Environment(prefix, "MEMORY_LIMIT_BYTES", "memoryLimitBytes", &config.memoryLimitBytes)
	applyIntEnvironment(prefix, "MEMORY_HIGH_WATERMARK_PERCENT", "memoryHighWatermarkPercent", &config.memoryHighWatermarkPercent)
	applyIntEnvironment(prefix, "MEMORY_LOW_WATERMARK_PERCENT", "memoryLowWatermarkPercent", &config.memoryLowWatermarkPercent)
	applyIntEnvironment(prefix, "MEMORY_CHECK_INTERVAL_MS", "memoryCheckIntervalMs", &config.memoryCheckIntervalMs)
	applyIntEnvironment(prefix, "MEMORY_STALL_STATUS_INTERVAL_SECONDS", "memoryStallStatusIntervalSeconds", &config.memoryStallStatusIntervalSeconds)
	applyIntEnvironment(prefix, "GO_MEMORY_LIMIT_PERCENT", "goMemoryLimitPercent", &config.goMemoryLimitPercent)
	applyIntEnvironment(prefix, "MAX_EVENT_BYTES", "maxEventBytes", &config.maxEventBytes)
	applyIntEnvironment(prefix, "MAX_NR_MESSAGES", "maxNrMessages", &config.maxNrMessages)
	if v, ok := envoverride.Lookup(prefix, "LOST_EVENT_GUARD"); ok {
		tmp, err := strconv.ParseBool(v)
		if err != nil {
			Logger.Fatalf(configInvalid("lostEventGuard", v).With(logging.Str("airgap.config.source", prefix+"LOST_EVENT_GUARD")), "Error in environment variable %sLOST_EVENT_GUARD. Illegal value: %s. Legal values are true or false", prefix, v)
		}
		Logger.Debug(configOverride("lostEventGuard", prefix+"LOST_EVENT_GUARD", v), "Overriding lostEventGuard with environment variable: "+prefix+"LOST_EVENT_GUARD with value: "+v)
		config.lostEventGuard = tmp
	}
	applyStringEnvironment(prefix, "LOST_EVENT", "lostEvent", &config.lostEvent)
	applyStringEnvironment(prefix, "AIRGAP_LOST_EVENT_MESSAGE", "airgapLostEventMessage", &config.airgapLostEventMessage)
	applyStringEnvironment(prefix, "AIRGAP_LOST_EVENT_MESSAGE_FORMAT", "airgapLostEventMessageFormat", &config.airgapLostEventMessageFormat)
	applyStringEnvironment(prefix, "MEMORY_HIGH_WATERMARK_LOG", "memoryHighWatermarkLog", &config.memoryHighWatermarkLog)
	applyStringEnvironment(prefix, "MEMORY_LOW_WATERMARK_LOG", "memoryLowWatermarkLog", &config.memoryLowWatermarkLog)
	applyStringEnvironment(prefix, "LOST_EVENT_DIRECTORY", "lostEventDirectory", &config.lostEventDirectory)
	applyIntEnvironment(prefix, "LOST_EVENT_DIRECTORY_COMPRESS_AFTER_DAYS", "lostEventDirectoryCompressAfterDays", &config.lostEventDirectoryCompressAfterDays)
	applyIntEnvironment(prefix, "LOST_EVENT_DIRECTORY_DELETE_AFTER_DAYS", "lostEventDirectoryDeleteAfterDays", &config.lostEventDirectoryDeleteAfterDays)
	applyStringEnvironment(prefix, "LOST_MESSAGE_TRUNCATED_MESSAGE", "lostMessageTruncatedMessage", &config.lostMessageTruncatedMessage)
	applyStringEnvironment(prefix, "LOST_MESSAGE_TRUNCATED_MESSAGE_FORMAT", "lostMessageTruncatedMessageFormat", &config.lostMessageTruncatedMessageFormat)
	if inputFilterRules, ok := envoverride.Lookup(prefix, "INPUT_FILTER_RULES"); ok {
		Logger.Debug(configOverride("inputFilterRules", prefix+"INPUT_FILTER_RULES", inputFilterRules), "Overriding inputFilterRules with environment variable: "+prefix+"INPUT_FILTER_RULES"+" with value: "+inputFilterRules)
		config.inputFilterRules = inputFilterRules
	}
	if inputFilterDefaultAction, ok := envoverride.Lookup(prefix, "INPUT_FILTER_DEFAULT_ACTION"); ok {
		Logger.Debug(configOverride("inputFilterDefaultAction", prefix+"INPUT_FILTER_DEFAULT_ACTION", inputFilterDefaultAction), "Overriding inputFilterDefaultAction with environment variable: "+prefix+"INPUT_FILTER_DEFAULT_ACTION"+" with value: "+inputFilterDefaultAction)
		config.inputFilterDefaultAction = strings.ToLower(inputFilterDefaultAction)
	}
	if inputFilterTimeout, ok := envoverride.Lookup(prefix, "INPUT_FILTER_TIMEOUT"); ok {
		if inputFilterTimeoutInt, err := strconv.Atoi(inputFilterTimeout); err == nil {
			if inputFilterTimeoutInt > 0 {
				Logger.Debug(configOverride("inputFilterTimeout", prefix+"INPUT_FILTER_TIMEOUT", inputFilterTimeout), "Overriding inputFilterTimeout with environment variable: "+prefix+"INPUT_FILTER_TIMEOUT"+" with value: "+inputFilterTimeout)
				config.inputFilterTimeout = inputFilterTimeoutInt
			}
		}
	}
	if partitionStartValue, ok := envoverride.Lookup(prefix, "PARTITION_START_VALUE"); ok {
		if partitionStartValueInt, err := strconv.Atoi(partitionStartValue); err == nil {
			if partitionStartValueInt < 0 {
				Logger.Fatalf(configInvalid("partitionStartValue", partitionStartValue).With(logging.Str("airgap.config.source", prefix+"PARTITION_START_VALUE")), "Error in environment variable AIRGAP_UPSTREAM_PARTITION_START_VALUE. Illegal value: %s. Legal values are a non-negative integer", partitionStartValue)
			}
			Logger.Debug(configOverride("partitionStartValue", prefix+"PARTITION_START_VALUE", partitionStartValue), "Overriding partitionStartValue with environment variable: "+prefix+"PARTITION_START_VALUE"+" with value: "+partitionStartValue)
			config.partitionStartValue = partitionStartValueInt
		}
	}
	if tcpRetryInterval, ok := envoverride.Lookup(prefix, "TCP_RETRY_INTERVAL"); ok {
		if v, err := strconv.Atoi(tcpRetryInterval); err == nil && v > 0 {
			Logger.Debug(configOverride("tcpRetryInterval", prefix+"TCP_RETRY_INTERVAL", tcpRetryInterval), "Overriding tcpRetryInterval with environment variable: "+prefix+"TCP_RETRY_INTERVAL"+" with value: "+tcpRetryInterval)
			config.tcpRetryInterval = v
		}
	}
	if value, ok := envoverride.Lookup(prefix, "TCP_SHUTDOWN_TIMEOUT_MS"); ok {
		v, err := strconv.Atoi(value)
		if err != nil || v <= 0 || int64(v) > math.MaxInt64/int64(time.Millisecond) {
			Logger.Fatalf(configInvalid("tcpShutdownTimeoutMs", value), "Invalid %sTCP_SHUTDOWN_TIMEOUT_MS: %s", prefix, value)
		}
		Logger.Debug(configOverride("tcpShutdownTimeoutMs", prefix+"TCP_SHUTDOWN_TIMEOUT_MS", value), "Overriding TCP shutdown timeout")
		config.tcpShutdownTimeoutMs = v
	}
	if tcpRetryTimes, ok := envoverride.Lookup(prefix, "TCP_RETRY_TIMES"); ok {
		if v, err := strconv.Atoi(tcpRetryTimes); err == nil && v >= 0 {
			Logger.Debug(configOverride("tcpRetryTimes", prefix+"TCP_RETRY_TIMES", tcpRetryTimes), "Overriding tcpRetryTimes with environment variable: "+prefix+"TCP_RETRY_TIMES"+" with value: "+tcpRetryTimes)
			config.tcpRetryTimes = v
		}
	}
	if tcpRetryErrorLevel, ok := envoverride.Lookup(prefix, "TCP_RETRY_ERROR_LEVEL"); ok {
		level := strings.ToUpper(tcpRetryErrorLevel)
		switch level {
		case "DEBUG", "INFO", "WARN", "ERROR":
			Logger.Debug(configOverride("tcpRetryErrorLevel", prefix+"TCP_RETRY_ERROR_LEVEL", tcpRetryErrorLevel), "Overriding tcpRetryErrorLevel with environment variable: "+prefix+"TCP_RETRY_ERROR_LEVEL"+" with value: "+tcpRetryErrorLevel)
			config.tcpRetryErrorLevel = level
		default:
			Logger.Fatalf(configInvalid("tcpRetryErrorLevel", tcpRetryErrorLevel).With(logging.Str("airgap.config.source", prefix+"TCP_RETRY_ERROR_LEVEL")), "Error in environment variable AIRGAP_UPSTREAM_TCP_RETRY_ERROR_LEVEL. Illegal value: %s. Legal values are DEBUG, INFO, WARN, ERROR", tcpRetryErrorLevel)
		}
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_ENABLED"); ok {
		tmp, err := strconv.ParseBool(v)
		if err != nil {
			Logger.Fatalf(configInvalid("tcpTLSEnabled", v).With(logging.Str("airgap.config.source", prefix+"TCP_TLS_ENABLED")), "Error in environment variable %sTCP_TLS_ENABLED. Illegal value: %s. Legal values are true or false", prefix, v)
		}
		Logger.Debug(configOverride("tcpTLSEnabled", prefix+"TCP_TLS_ENABLED", v), "Overriding tcpTLSEnabled with environment variable: "+prefix+"TCP_TLS_ENABLED with value: "+v)
		config.tcpTLSEnabled = tmp
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_CERT_FILE"); ok {
		Logger.Debug(configOverride("tcpTLSCertFile", prefix+"TCP_TLS_CERT_FILE", v), "Overriding tcpTLSCertFile with environment variable: "+prefix+"TCP_TLS_CERT_FILE with value: "+v)
		config.tcpTLSCertFile = v
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_KEY_FILE"); ok {
		Logger.Debug(configOverride("tcpTLSKeyFile", prefix+"TCP_TLS_KEY_FILE", v), "Overriding tcpTLSKeyFile with environment variable: "+prefix+"TCP_TLS_KEY_FILE with value: "+v)
		config.tcpTLSKeyFile = v
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_KEY_PASSWORD_FILE"); ok {
		Logger.Debug(configOverride("tcpTLSKeyPasswordFile", prefix+"TCP_TLS_KEY_PASSWORD_FILE", nil), "Overriding tcpTLSKeyPasswordFile with environment variable: "+prefix+"TCP_TLS_KEY_PASSWORD_FILE")
		config.tcpTLSKeyPasswordFile = v
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_CA_FILE"); ok {
		Logger.Debug(configOverride("tcpTLSCAFile", prefix+"TCP_TLS_CA_FILE", v), "Overriding tcpTLSCAFile with environment variable: "+prefix+"TCP_TLS_CA_FILE with value: "+v)
		config.tcpTLSCAFile = v
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_SERVER_NAME"); ok {
		Logger.Debug(configOverride("tcpTLSServerCNRegex", prefix+"TCP_TLS_SERVER_NAME", v), "Overriding tcpTLSServerCNRegex with environment variable: "+prefix+"TCP_TLS_SERVER_NAME with value: "+v)
		config.tcpTLSServerCNRegex = v
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_SERVER_CN_REGEX"); ok {
		Logger.Debug(configOverride("tcpTLSServerCNRegex", prefix+"TCP_TLS_SERVER_CN_REGEX", v), "Overriding tcpTLSServerCNRegex with environment variable: "+prefix+"TCP_TLS_SERVER_CN_REGEX with value: "+v)
		config.tcpTLSServerCNRegex = v
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_CIPHER_SUITES"); ok {
		Logger.Debug(configOverride("tcpTLSCipherSuites", prefix+"TCP_TLS_CIPHER_SUITES", v), "Overriding tcpTLSCipherSuites with environment variable: "+prefix+"TCP_TLS_CIPHER_SUITES with value: "+v)
		config.tcpTLSCipherSuites = v
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_REQUIRE_HYBRID_KEY_EXCHANGE"); ok {
		if v != "true" && v != "false" {
			Logger.Fatal(configInvalid("tcpTLSRequireHybridKeyExchange", v), "invalid TCP_TLS_REQUIRE_HYBRID_KEY_EXCHANGE; expected true or false")
		}
		config.tcpTLSRequireHybridKeyExchange = v == "true"
	}
	if v, ok := envoverride.Lookup(prefix, "TCP_TLS_REQUIRE_MLDSA_PEER"); ok {
		if v != "true" && v != "false" {
			Logger.Fatal(configInvalid("tcpTLSRequireMLDSAPeer", v), "invalid TCP_TLS_REQUIRE_MLDSA_PEER; expected true or false")
		}
		config.tcpTLSRequireMLDSAPeer = v == "true"
	}
	if v, present := os.LookupEnv(prefix + "TCP_TLS_AUTH_MODE"); present {
		config.tcpTLSAuthMode = v
	}
	if v, present := os.LookupEnv(prefix + "TCP_TLS_PIN_IDLE_SECONDS"); present {
		seconds, err := pinnedtls.ParsePinIdleSeconds(v)
		if err != nil {
			Logger.Fatal(configInvalid("tcpTLSPinIdleSeconds", v).With(logging.Str("airgap.config.source", prefix+"TCP_TLS_PIN_IDLE_SECONDS")), err)
		}
		config.tcpTLSPinIdleSeconds = seconds
	}
	if v, present := os.LookupEnv(prefix + "TCP_TLS_ROTATION_ENABLED"); present {
		if v != "true" && v != "false" {
			Logger.Fatal(configInvalid("tcpTLSRotationEnabled", v).With(logging.Str("airgap.config.source", prefix+"TCP_TLS_ROTATION_ENABLED")), "invalid TCP_TLS_ROTATION_ENABLED; expected true or false")
		}
		config.tcpTLSRotationEnabled = v == "true"
	}
	if v, present := os.LookupEnv(prefix + "TCP_TLS_TRUSTED_KEYS_DIR"); present {
		config.tcpTLSTrustedKeysDir = v
	}

	return config
}

// applyStringEnvironment overrides a free-text setting from the environment.
// An empty variable is treated as unset unless the EMPTY_ENV_OVERRIDES opt-in
// is set; the empty value is then validated like any other.
func applyStringEnvironment(prefix, environmentName, setting string, destination *string) {
	raw, ok := envoverride.Lookup(prefix, environmentName)
	if !ok {
		return
	}
	Logger.Debug(configOverride(setting, prefix+environmentName, raw),
		"Overriding "+setting+" with environment variable: "+prefix+environmentName+" with value: "+raw)
	*destination = raw
}

func applyIntEnvironment(prefix, environmentName, setting string, destination *int) {
	raw, ok := envoverride.Lookup(prefix, environmentName)
	if !ok {
		return
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		Logger.Fatalf(configInvalid(setting, raw).With(logging.Str("airgap.config.source", prefix+environmentName)),
			"Error in environment variable %s%s. Illegal value: %s. Legal values are non-negative integers", prefix, environmentName, raw)
	}
	Logger.Debug(configOverride(setting, prefix+environmentName, raw),
		"Overriding "+setting+" with environment variable: "+prefix+environmentName+" with value: "+raw)
	*destination = value
}

func applyInt64Environment(prefix, environmentName, setting string, destination *int64) {
	raw, ok := envoverride.Lookup(prefix, environmentName)
	if !ok {
		return
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		Logger.Fatalf(configInvalid(setting, raw).With(logging.Str("airgap.config.source", prefix+environmentName)),
			"Error in environment variable %s%s. Illegal value: %s. Legal values are non-negative integers", prefix, environmentName, raw)
	}
	Logger.Debug(configOverride(setting, prefix+environmentName, raw),
		"Overriding "+setting+" with environment variable: "+prefix+environmentName+" with value: "+raw)
	*destination = value
}

// parseCommandLineOverrides parses --name=value arguments and applies them to the config struct.
func parseCommandLineOverrides(args []string, config TransferConfiguration) TransferConfiguration {
	pacingSettings := config.udpPacingSettings()
	for _, arg := range args {
		if !strings.HasPrefix(arg, "--") {
			continue
		}
		kv := strings.SplitN(arg[2:], "=", 2)
		if len(kv) != 2 {
			Logger.Warnf(configInvalid("commandLineOverride", arg).With(logging.Str("airgap.config.source", "command-line")), "Ignoring malformed command line override: %s", arg)
			continue
		}
		key := kv[0]
		value := kv[1]
		if handled, err := properties.RemovedUDPEncryption(key, value); handled {
			if err != nil {
				Logger.Fatal(configInvalid(key, value).Merge(logging.Err(err)), err)
			}
			continue
		}
		if handled, err := config.udpAuth.Set(key, value); handled {
			if err != nil {
				Logger.Fatal(configInvalid(key, value).Merge(logging.Err(err)), err)
			}
			continue
		}
		if handled, err := config.setSourceSetting(key, value); handled {
			if err != nil {
				Logger.Fatal(configInvalid(key, value), err)
			}
			continue
		}
		if dest := pacingSettings[key]; dest != nil {
			config.explicitUDPPacing = true
			if err := setUDPPacingSetting(key, value, dest); err != nil {
				Logger.Fatal(configInvalid(key, value), err)
			}
			continue
		}
		switch key {
		case "id":
			config.id = value
			logging.Logger.SetInstanceID(value)
		case logging.OptionFormat, logging.OptionHash, logging.OptionHashChain,
			logging.OptionSigningCertificate, logging.OptionSigningKey,
			logging.OptionSignerID, logging.OptionSigningEKU:
			if _, err := logging.ApplyOption(key, value); err != nil {
				Logger.Fatal(configInvalid(key, value).With(logging.Str("airgap.config.source", "command-line")), err)
			}
		case "nic":
			config.nic = value
		case "targetIP":
			config.targetIP = value
		case "targetPort":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 || v > 65535 {
				Logger.Fatalf(configInvalid("targetPort", value), "Error parsing --targetPort: %s", value)
			}
			config.targetPort = v
		case "transport":
			t := strings.ToLower(value)
			if t != "udp" && t != "tcp" {
				Logger.Fatalf(configInvalid("transport", value).With(logging.Str("airgap.config.source", "command-line")), "Unknown --transport %s. Legal values are: udp, tcp", value)
			}
			config.transport = t
		case "bootstrapServers":
			config.bootstrapServers = value
		case "topic":
			config.topic = value
		case "groupID":
			config.groupID = value
		case "payloadSize":
			if value == "auto" {
				config.payloadSize = 0
			} else {
				v, err := strconv.Atoi(value)
				if err != nil || v < 0 || v > 65535 {
					Logger.Fatalf(configInvalid("payloadSize", value), "Error parsing --payloadSize: %s", value)
				}
				config.payloadSize = uint16(v) // Safe: bounds checked above [0, 65535]
			}
		case "topicTranslations":
			config.topicTranslations = value
		case "from":
			config.from = value
		case "logLevel":
			config.logLevel = strings.ToUpper(value)
		case "logFileName":
			config.logFileName = value
		case "sendingThreads":
			if err := json.Unmarshal([]byte(value), &config.sendingThreads); err != nil {
				Logger.Fatalf(configInvalid("sendingThreads", err), "Error parsing --sendingThreads: %v", err)
			}
		case "certFile":
			config.certFile = value
		case "keyFile":
			config.keyFile = value
		case "caFile":
			config.caFile = value
		case "kafkaTLSRequireHybridKeyExchange":
			parsed, err := kafka.ParseHybridKeyExchange(value)
			if err != nil {
				Logger.Fatal(configInvalid("kafkaTLSRequireHybridKeyExchange", value), err)
			}
			config.kafkaTLSRequireHybridKeyExchange = parsed
		case "kafkaTLSRequireMLDSAPeer":
			parsed, err := kafka.ParseMLDSAPeer(value)
			if err != nil {
				Logger.Fatal(configInvalid("kafkaTLSRequireMLDSAPeer", value), err)
			}
			config.kafkaTLSRequireMLDSAPeer = parsed
		case "keyPasswordFile":
			config.keyPasswordFile = value
		case "source":
			config.source = value
		case "deliverFilter":
			config.deliverFilter = value
		case "logStatistics":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid("logStatistics", value), "Error parsing --logStatistics: %s", value)
			}
			if v > math.MaxInt32 {
				Logger.Fatalf(configInvalid("logStatistics", v), "Error parsing --logStatistics: value %d exceeds max int32", v)
			}
			config.logStatistics = int32(v) // Safe: bounds checked above
		case "compressWhenLengthExceeds":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid("compressWhenLengthExceeds", value), "Error parsing --compressWhenLengthExceeds: %s", value)
			}
			config.compressWhenLengthExceeds = v
		case "kafkaFetchDefaultBytes", "kafkaMaxMessageBytes", "kafkaChannelBufferSize", "kafkaMaxProcessingTimeMs", "kafkaRetryInterval",
			"memoryHighWatermarkPercent", "memoryLowWatermarkPercent",
			"memoryCheckIntervalMs", "memoryStallStatusIntervalSeconds", "goMemoryLimitPercent", "maxEventBytes", "maxNrMessages":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid(key, value), "Error parsing --%s: %s. Legal values are non-negative integers", key, value)
			}
			if key == "maxNrMessages" && (v < 1 || v > math.MaxUint16) {
				Logger.Fatalf(configInvalid(key, value), "Error parsing --maxNrMessages: %s. Legal values are 1-65535", value)
			}
			switch key {
			case "kafkaFetchDefaultBytes":
				config.kafkaFetchDefaultBytes = v
			case "kafkaMaxMessageBytes":
				config.kafkaMaxMessageBytes = v
			case "kafkaChannelBufferSize":
				config.kafkaChannelBufferSize = v
			case "kafkaMaxProcessingTimeMs":
				config.kafkaMaxProcessingTimeMs = v
			case "kafkaRetryInterval":
				config.kafkaRetryInterval = v
			case "memoryHighWatermarkPercent":
				config.memoryHighWatermarkPercent = v
			case "memoryLowWatermarkPercent":
				config.memoryLowWatermarkPercent = v
			case "memoryCheckIntervalMs":
				config.memoryCheckIntervalMs = v
			case "memoryStallStatusIntervalSeconds":
				config.memoryStallStatusIntervalSeconds = v
			case "goMemoryLimitPercent":
				config.goMemoryLimitPercent = v
			case "maxEventBytes":
				config.maxEventBytes = v
			case "maxNrMessages":
				config.maxNrMessages = v
			}
		case "kafkaDelayedReadBuffer", "lostEventGuard":
			v, err := strconv.ParseBool(value)
			if err != nil {
				Logger.Fatalf(configInvalid(key, value), "Error parsing --%s: %s. Legal values are true or false", key, value)
			}
			if key == "kafkaDelayedReadBuffer" {
				config.kafkaDelayedReadBuffer = v
			} else {
				config.lostEventGuard = v
			}
		case "lostEvent":
			config.lostEvent = value
		case "airgapLostEventMessage":
			config.airgapLostEventMessage = value
		case "airgapLostEventMessageFormat":
			config.airgapLostEventMessageFormat = strings.ToLower(strings.TrimSpace(value))
		case "memoryHighWatermarkLog":
			config.memoryHighWatermarkLog = value
		case "memoryLowWatermarkLog":
			config.memoryLowWatermarkLog = value
		case "lostEventDirectory":
			config.lostEventDirectory = value
		case "lostEventDirectoryCompressAfterDays":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid(key, value), "Error parsing --lostEventDirectoryCompressAfterDays: %s. Legal values are non-negative integers", value)
			}
			config.lostEventDirectoryCompressAfterDays = v
		case "lostEventDirectoryDeleteAfterDays":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid(key, value), "Error parsing --lostEventDirectoryDeleteAfterDays: %s. Legal values are non-negative integers", value)
			}
			config.lostEventDirectoryDeleteAfterDays = v
		case "lostMessageTruncatedMessage":
			config.lostMessageTruncatedMessage = value
		case "lostMessageTruncatedMessageFormat":
			config.lostMessageTruncatedMessageFormat = strings.ToLower(strings.TrimSpace(value))
		case "memoryLimitBytes":
			v, err := strconv.ParseInt(value, 10, 64)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid(key, value), "Error parsing --memoryLimitBytes: %s. Legal values are non-negative integers", value)
			}
			config.memoryLimitBytes = v
		case "inputFilterRules":
			config.inputFilterRules = value
		case "inputFilterDefaultAction":
			config.inputFilterDefaultAction = strings.ToLower(value)
		case "inputFilterTimeout":
			v, err := strconv.Atoi(value)
			if err != nil || v <= 0 {
				Logger.Fatalf(configInvalid("inputFilterTimeout", value), "Error parsing --inputFilterTimeout: %s", value)
			}
			config.inputFilterTimeout = v
		case "partitionStartValue":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid("partitionStartValue", value), "Error parsing --partitionStartValue: %s", value)
			}
			config.partitionStartValue = v
		case "eps":
			v, err := strconv.ParseFloat(value, 64)
			if err != nil || v < -1 {
				Logger.Fatalf(configInvalid("eps", value), "Error parsing --eps: %s. Legal values are float >= -1", value)
			}
			config.eps = v
		case "tcpAckMode", "tcpAckMaxInFlight", "tcpAckTimeoutMs", "tcpAckFlushIntervalMs":
			if err := config.tcpAck.Set(key, value); err != nil {
				Logger.Fatal(configInvalid(key, value), err)
			}
		case "tcpRetryInterval":
			v, err := strconv.Atoi(value)
			if err != nil || v <= 0 {
				Logger.Fatalf(configInvalid("tcpRetryInterval", value), "Error parsing --tcpRetryInterval: %s", value)
			}
			config.tcpRetryInterval = v
		case "tcpShutdownTimeoutMs":
			v, err := strconv.Atoi(value)
			if err != nil || v <= 0 || int64(v) > math.MaxInt64/int64(time.Millisecond) {
				Logger.Fatalf(configInvalid("tcpShutdownTimeoutMs", value), "Invalid --tcpShutdownTimeoutMs: %s", value)
			}
			config.tcpShutdownTimeoutMs = v
		case "tcpRetryTimes":
			v, err := strconv.Atoi(value)
			if err != nil || v < 0 {
				Logger.Fatalf(configInvalid("tcpRetryTimes", value), "Error parsing --tcpRetryTimes: %s", value)
			}
			config.tcpRetryTimes = v
		case "tcpRetryErrorLevel":
			level := strings.ToUpper(value)
			switch level {
			case "DEBUG", "INFO", "WARN", "ERROR":
				config.tcpRetryErrorLevel = level
			default:
				Logger.Fatalf(configInvalid("tcpRetryErrorLevel", value).With(logging.Str("airgap.config.source", "command-line")), "Error in --tcpRetryErrorLevel. Illegal value: %s. Legal values are DEBUG, INFO, WARN, ERROR", value)
			}
		case "tcpTLSEnabled":
			v, err := strconv.ParseBool(value)
			if err != nil {
				Logger.Fatalf(configInvalid("tcpTLSEnabled", value), "Error parsing --tcpTLSEnabled: %s. Legal values are true or false", value)
			}
			config.tcpTLSEnabled = v
		case "tcpTLSCertFile":
			config.tcpTLSCertFile = value
		case "tcpTLSKeyFile":
			config.tcpTLSKeyFile = value
		case "tcpTLSKeyPasswordFile":
			config.tcpTLSKeyPasswordFile = value
		case "tcpTLSCAFile":
			config.tcpTLSCAFile = value
		case "tcpTLSServerName", "tcpTLSServerCNRegex":
			config.tcpTLSServerCNRegex = value
		case "tcpTLSCipherSuites":
			config.tcpTLSCipherSuites = value
		case "tcpTLSRequireHybridKeyExchange":
			if value != "true" && value != "false" {
				Logger.Fatal(configInvalid("tcpTLSRequireHybridKeyExchange", value), "invalid --tcpTLSRequireHybridKeyExchange; expected true or false")
			}
			config.tcpTLSRequireHybridKeyExchange = value == "true"
		case "tcpTLSRequireMLDSAPeer":
			if value != "true" && value != "false" {
				Logger.Fatal(configInvalid("tcpTLSRequireMLDSAPeer", value), "invalid --tcpTLSRequireMLDSAPeer; expected true or false")
			}
			config.tcpTLSRequireMLDSAPeer = value == "true"
		case "tcpTLSAuthMode":
			config.tcpTLSAuthMode = value
		case "tcpTLSTrustedKeysDir":
			config.tcpTLSTrustedKeysDir = value
		case "tcpTLSRotationEnabled":
			if value != "true" && value != "false" {
				Logger.Fatal(configInvalid("tcpTLSRotationEnabled", value).With(logging.Str("airgap.config.source", "command-line")), "invalid --tcpTLSRotationEnabled; expected true or false")
			}
			config.tcpTLSRotationEnabled = value == "true"
		case "tcpTLSPinIdleSeconds":
			seconds, err := pinnedtls.ParsePinIdleSeconds(value)
			if err != nil {
				Logger.Fatal(configInvalid("tcpTLSPinIdleSeconds", value).With(logging.Str("airgap.config.source", "command-line")), err)
			}
			config.tcpTLSPinIdleSeconds = seconds
		default:
			Logger.Warnf(configInvalid(key, value).With(logging.Str("airgap.config.source", "command-line")), "Unknown command line override: --%s", key)
		}
	}
	return config
}

// Check the configuration. On fail, will terminate the application
func validateUDPAuth(c TransferConfiguration) error {
	if err := c.udpAuth.Validate(); err != nil {
		return err
	}
	return c.udpAuth.CheckTransport(c.transport)
}

// CheckParameters loads a file and applies the startup parameter checks without
// starting the service. Run it in a subprocess: validation failures can exit.
func CheckParameters(fileName string) error {
	conf, err := ReadParameters(fileName, DefaultConfiguration())
	if err != nil {
		return err
	}
	checkConfiguration(overrideConfiguration(conf))
	return nil
}

func checkConfiguration(result TransferConfiguration) TransferConfiguration {
	Logger.Info(logging.Event(logging.EventConfigParse), "Validating the configuration...")
	if err := result.tcpAck.Validate(); err != nil {
		Logger.Fatal(configInvalid("tcpAck", fmt.Sprint(result.tcpAck)), err)
	}
	if result.tcpAck.Enabled() && (result.transport != "tcp" || result.source != "kafka" || !result.lostEventGuard) {
		Logger.Fatal(configInvalid("tcpAckMode", result.tcpAck.Mode),
			"TCP application ACKs require transport=tcp, source=kafka and lostEventGuard=true")
	}

	// Must have an id
	if result.id == "" {
		Logger.Fatal(configInvalid("id", nil), "Missing required configuration: id")
	}
	if result.nic == "" {
		Logger.Fatal(configInvalid("nic", nil), "Missing required configuration: nic")
	}
	if result.logFileName != "" {
		// Check that the logFileName is a valid file name
		if err := logging.CheckLogFile(result.logFileName); err != nil {
			Logger.Fatalf(configInvalid("logFileName", result.logFileName).With(logging.Str("file.path", result.logFileName), logging.ErrorType(err)), "Cannot open log file '%s' for writing: %v", result.logFileName, err)
		}
	}
	if result.source != "kafka" && result.source != "random" {
		Logger.Fatalf(configInvalid("source", result.source), "Unknown source %s. Legal values are 'kafka' or 'random'.", result.source)
	}
	if result.targetIP == "" {
		Logger.Fatal(configInvalid("targetIP", nil), "Missing required configuration: targetIP")
	}
	if result.targetPort < 0 || result.targetPort > 65535 {
		Logger.Fatalf(configInvalid("targetPort", result.targetPort), "Invalid targetPort: %d. Legal values are 0-65535", result.targetPort)
	}
	// Set default transport if not specified
	if result.transport == "" {
		result.transport = "udp"
		Logger.Debug(configApplied("transport", "udp"), "transport not specified, using default: udp")
	}
	if err := validateUDPAuth(result); err != nil {
		Logger.Fatal(configInvalid("udpAuth", strconv.FormatBool(result.udpAuth.Enabled)).Merge(logging.Err(err)), err)
	}
	if err := result.validateUDPPacing(); err != nil {
		Logger.Fatal(configInvalid("udpPacing", nil), err)
	}
	if result.source == "kafka" {
		if result.bootstrapServers == "" {
			Logger.Fatal(configInvalid("bootstrapServers", nil), "Missing required configuration: bootstrapServers")
		}
		if err := result.validateTopicSelection(); err != nil {
			Logger.Fatal(configInvalid("topicPattern", result.topicPattern), err)
		}
		if result.topic == "" && result.topicPattern == "" {
			Logger.Fatal(configInvalid("topic", nil), "Missing required configuration: topic")
		}
		for _, topic := range strings.Split(result.topic, ",") {
			if strings.Contains(topic, "_") {
				Logger.Fatalf(configInvalid("topic", topic), "Kafka topic name %q contains an underscore; underscores are not supported", strings.TrimSpace(topic))
			}
		}
		if result.groupID == "" {
			Logger.Fatal(configInvalid("groupID", nil), "Missing required configuration: groupID")
		}
	}
	if result.source != "kafka" && result.source != "random" {
		Logger.Fatalf(configInvalid("source", result.source), "Unknown source %s. Legal values are 'kafka' or 'random'.", result.source)
	}
	if result.logLevel != "" {
		Logger.SetLogLevel(result.logLevel)
		var tmp = Logger.GetLogLevel()
		if (tmp == result.logLevel) == false {
			Logger.Fatalf(configInvalid("logLevel", result.logLevel), "Error in config logLevel. Illegal value: %s. Legal values are TRACE, DEBUG, INFO, WARN, ERROR, FATAL", result.logLevel)
		} else {
			Logger.Debugf(configApplied("logLevel", tmp), "logLevel: %s", tmp)
		}
	}
	if len(result.sendingThreads) == 0 {
		Logger.Fatalf(configInvalid("sendingThreads", result.sendingThreads), "Error in config sendingThreads. Illegal value: %v. Legal values are an array of objects", result.sendingThreads)
	}

	// if one of certFile, keyFile or caFile is given, they all must be
	if result.certFile != "" || result.keyFile != "" || result.caFile != "" {
		if result.certFile == "" {
			Logger.Fatalf(configInvalid("certFile", nil), "Missing required configuration: certFile")
		}
		if result.keyFile == "" {
			Logger.Fatalf(configInvalid("keyFile", nil), "Missing required configuration: keyFile")
		}
		if result.caFile == "" {
			Logger.Fatalf(configInvalid("caFile", nil), "Missing required configuration: caFile")
		}
	}
	if result.keyPasswordFile != "" && (result.keyFile != "" || result.certFile != "" || result.caFile != "") {
		// Make sure this file exists and is readable without exposing its path.
		file, err := os.Open(result.keyPasswordFile)
		if err != nil {
			Logger.Fatal(configInvalid("keyPasswordFile", "[redacted]").With(logging.Error("file.unreadable")),
				"Cannot open configured keyPasswordFile; verify that it exists and is readable")
		}
		defer file.Close()
	}
	if result.topicTranslations != "" {
		if err := json.Unmarshal([]byte(result.topicTranslations), &result.translations); err != nil {
			Logger.Fatalf(configInvalid("topicTranslations", result.topicTranslations), "Error in config topicTranslations. Illegal value: %s. Legal values are JSON objects 'from': 'to', ...", result.topicTranslations)
		}
	}
	if result.partitionStartValue < 0 {
		Logger.Fatalf(configInvalid("partitionStartValue", result.partitionStartValue), "Error in config partitionStartValue. Illegal value: %d. Legal values are a non-negative integer", result.partitionStartValue)
	}
	if result.tcpRetryInterval <= 0 {
		Logger.Fatalf(configInvalid("tcpRetryInterval", result.tcpRetryInterval), "Error in config tcpRetryInterval. Illegal value: %d. Legal values are a positive integer (milliseconds)", result.tcpRetryInterval)
	}
	if result.tcpRetryTimes < 0 {
		Logger.Fatalf(configInvalid("tcpRetryTimes", result.tcpRetryTimes), "Error in config tcpRetryTimes. Illegal value: %d. Legal values are a non-negative integer (0 = infinite)", result.tcpRetryTimes)
	}
	if result.kafkaFetchDefaultBytes <= 0 || result.kafkaFetchDefaultBytes > math.MaxInt32 {
		Logger.Fatalf(configInvalid("kafkaFetchDefaultBytes", result.kafkaFetchDefaultBytes),
			"Invalid kafkaFetchDefaultBytes: %d. Legal values are 1-%d", result.kafkaFetchDefaultBytes, math.MaxInt32)
	}
	if result.kafkaMaxMessageBytes < result.kafkaFetchDefaultBytes || result.kafkaMaxMessageBytes > math.MaxInt32 {
		Logger.Fatalf(configInvalid("kafkaMaxMessageBytes", result.kafkaMaxMessageBytes),
			"Invalid kafkaMaxMessageBytes: %d. It must be between kafkaFetchDefaultBytes (%d) and %d",
			result.kafkaMaxMessageBytes, result.kafkaFetchDefaultBytes, math.MaxInt32)
	}
	if result.kafkaChannelBufferSize <= 0 {
		Logger.Fatalf(configInvalid("kafkaChannelBufferSize", result.kafkaChannelBufferSize),
			"Invalid kafkaChannelBufferSize: %d. Legal values are positive integers", result.kafkaChannelBufferSize)
	}
	maxProcessingTimeMs := int64(math.MaxInt64 / int64(time.Millisecond))
	if result.kafkaMaxProcessingTimeMs <= 0 || int64(result.kafkaMaxProcessingTimeMs) > maxProcessingTimeMs {
		Logger.Fatalf(configInvalid("kafkaMaxProcessingTimeMs", result.kafkaMaxProcessingTimeMs),
			"Invalid kafkaMaxProcessingTimeMs: %d. Legal values are 1-%d", result.kafkaMaxProcessingTimeMs, maxProcessingTimeMs)
	}
	if result.kafkaRetryInterval <= 0 || int64(result.kafkaRetryInterval) > maxProcessingTimeMs {
		Logger.Fatalf(configInvalid("kafkaRetryInterval", result.kafkaRetryInterval),
			"Invalid kafkaRetryInterval: %d. Legal values are 1-%d milliseconds", result.kafkaRetryInterval, maxProcessingTimeMs)
	}
	if result.memoryLimitBytes < 0 {
		Logger.Fatalf(configInvalid("memoryLimitBytes", result.memoryLimitBytes),
			"Invalid memoryLimitBytes: %d. Legal values are non-negative integers", result.memoryLimitBytes)
	}
	if result.memoryLowWatermarkPercent <= 0 ||
		result.memoryHighWatermarkPercent <= result.memoryLowWatermarkPercent ||
		result.memoryHighWatermarkPercent > 100 {
		Logger.Fatalf(configInvalid("memoryWatermarks", fmt.Sprintf("%d/%d", result.memoryLowWatermarkPercent, result.memoryHighWatermarkPercent)),
			"Invalid memory watermarks: low=%d high=%d. Required: 0 < low < high <= 100",
			result.memoryLowWatermarkPercent, result.memoryHighWatermarkPercent)
	}
	if result.memoryCheckIntervalMs <= 0 {
		Logger.Fatalf(configInvalid("memoryCheckIntervalMs", result.memoryCheckIntervalMs),
			"Invalid memoryCheckIntervalMs: %d. Legal values are positive integers", result.memoryCheckIntervalMs)
	}
	if err := validateGoMemoryHeadroom(result.goMemoryLimitPercent, result.memoryLowWatermarkPercent); err != nil {
		Logger.Fatalf(configInvalid("goMemoryLimitPercent", result.goMemoryLimitPercent),
			"Invalid memory configuration: %v", err)
	}
	if err := validateMemoryStallInterval(result.memoryStallStatusIntervalSeconds); err != nil {
		Logger.Fatalf(configInvalid("memoryStallStatusIntervalSeconds", result.memoryStallStatusIntervalSeconds),
			"Invalid memory stall interval: %v", err)
	}
	validateMessageSpec("memoryHighWatermarkLog", result.memoryHighWatermarkLog, logging.WARN)
	validateMessageSpec("memoryLowWatermarkLog", result.memoryLowWatermarkLog, logging.INFO)
	validateMessageSpec("lostEvent", result.lostEvent, logging.INFO)
	validateMessageSpec("lostMessageTruncatedMessage", result.lostMessageTruncatedMessage, logging.WARN)
	result.airgapLostEventMessageFormat = strings.ToLower(strings.TrimSpace(result.airgapLostEventMessageFormat))
	result.lostMessageTruncatedMessageFormat = strings.ToLower(strings.TrimSpace(result.lostMessageTruncatedMessageFormat))
	if err := validatePayloadTemplate(result.airgapLostEventMessageFormat, result.airgapLostEventMessage); err != nil {
		Logger.Fatalf(configInvalid("airgapLostEventMessage", result.airgapLostEventMessage).With(logging.ErrorType(err)),
			"Invalid airgapLostEventMessage for format=%s: %v", result.airgapLostEventMessageFormat, err)
	}
	if err := validatePayloadTemplate(result.lostMessageTruncatedMessageFormat, "{}"); err != nil {
		Logger.Fatalf(configInvalid("lostMessageTruncatedMessageFormat", result.lostMessageTruncatedMessageFormat).With(logging.ErrorType(err)),
			"Invalid lostMessageTruncatedMessageFormat: %v", err)
	}
	truncatedSpec := parseMessageSpec(result.lostMessageTruncatedMessage, logging.WARN)
	if truncatedSpec.enabled {
		if err := validatePayloadTemplate(result.lostMessageTruncatedMessageFormat, truncatedSpec.template); err != nil {
			Logger.Fatalf(configInvalid("lostMessageTruncatedMessage", result.lostMessageTruncatedMessage).With(logging.ErrorType(err)),
				"Invalid lostMessageTruncatedMessage for format=%s: %v", result.lostMessageTruncatedMessageFormat, err)
		}
	}
	if result.lostEventDirectoryCompressAfterDays < 0 {
		Logger.Fatalf(configInvalid("lostEventDirectoryCompressAfterDays", result.lostEventDirectoryCompressAfterDays), "Invalid lostEventDirectoryCompressAfterDays: %d. Legal values are non-negative integers", result.lostEventDirectoryCompressAfterDays)
	}
	if result.lostEventDirectoryDeleteAfterDays < 0 {
		Logger.Fatalf(configInvalid("lostEventDirectoryDeleteAfterDays", result.lostEventDirectoryDeleteAfterDays), "Invalid lostEventDirectoryDeleteAfterDays: %d. Legal values are non-negative integers", result.lostEventDirectoryDeleteAfterDays)
	}
	if result.maxNrMessages < 1 || result.maxNrMessages > math.MaxUint16 {
		Logger.Fatalf(configInvalid("maxNrMessages", result.maxNrMessages), "Invalid maxNrMessages: %d. Legal values are 1-65535", result.maxNrMessages)
	}
	// Records larger than kafkaMaxMessageBytes are skipped by the Kafka client
	// before upstream ever sees them, so no lost-event guard can be produced
	// for them. Keeping maxEventBytes below that ceiling makes every oversized
	// record visible downstream instead of silently disappearing.
	if result.maxEventBytes > 0 && result.kafkaMaxMessageBytes > 0 && result.maxEventBytes > result.kafkaMaxMessageBytes {
		Logger.Warnf(configInvalid("maxEventBytes", result.maxEventBytes),
			"maxEventBytes (%d) is larger than kafkaMaxMessageBytes (%d). Records between the two sizes are skipped by the Kafka client and cannot be replaced by a lost-event guard",
			result.maxEventBytes, result.kafkaMaxMessageBytes)
	}
	switch result.tcpRetryErrorLevel {
	case "DEBUG", "INFO", "WARN", "ERROR":
		// valid
	default:
		Logger.Fatalf(configInvalid("tcpRetryErrorLevel", result.tcpRetryErrorLevel), "Error in config tcpRetryErrorLevel. Illegal value: %s. Legal values are DEBUG, INFO, WARN, ERROR", result.tcpRetryErrorLevel)
	}
	// Validate TCP TLS configuration
	if err := result.validateTLSMode(); err != nil {
		Logger.Fatal(configInvalid("tcpTLSAuthMode", result.tcpTLSAuthMode).With(logging.ErrorType(err)), err)
	}
	if result.tcpTLSAuthMode == "pinned" {
		if _, err := result.BuildTLSConfig(); err != nil {
			Logger.Fatal(configInvalid("tcpTLSAuthMode", result.tcpTLSAuthMode).With(logging.Str("file.path", result.tcpTLSTrustedKeysDir), logging.ErrorType(err)), err)
		}
	}
	if result.tcpTLSEnabled {
		if result.transport != "tcp" {
			Logger.Fatal(configInvalid("tcpTLSEnabled", result.tcpTLSEnabled).With(logging.Str("airgap.config.transport", result.transport)), "Error: tcpTLSEnabled=true requires transport=tcp")
		}
		if result.tcpTLSAuthMode != "pinned" && result.tcpTLSCAFile == "" {
			Logger.Fatal(configInvalid("tcpTLSCAFile", nil), "Missing required configuration: tcpTLSCAFile (required when tcpTLSEnabled=true)")
		}
	}
	if result.tcpTLSCertFile != "" || result.tcpTLSKeyFile != "" {
		if result.tcpTLSCertFile == "" {
			Logger.Fatal(configInvalid("tcpTLSCertFile", nil), "Missing required configuration: tcpTLSCertFile (required when tcpTLSKeyFile is set)")
		}
		if result.tcpTLSKeyFile == "" {
			Logger.Fatal(configInvalid("tcpTLSKeyFile", nil), "Missing required configuration: tcpTLSKeyFile (required when tcpTLSCertFile is set)")
		}
	}
	// Set up a filtering scheme, if configured. You can filter every other, third, fifth message etc
	// by setting filterConfig to a string like "2,3,22,23,42,43". This will send messages 2 and 3
	// of every group of 23 messages. The last group (42,43) is just to verify that the user has
	// entered the correct configuration.
	// If deliverFilter is empty, no filtering is done.
	// The deliverFilter can also be set from the environment variable AIRGAP_UPSTREAM_DELIVER_FILTER
	if result.deliverFilter != "" {
		var err error
		result.filter, err = filter.NewFilter(result.deliverFilter)
		if err != nil {
			Logger.Fatalf(configInvalid("deliverFilter", result.deliverFilter).With(logging.ErrorType(err)), "Error in deliverFilter: %v", err)
		}
		Logger.Debugf(configApplied("deliverFilter", result.deliverFilter).With(logging.Bool("airgap.filter.enabled", true)), "Filtering is enabled with configuration: %s", result.deliverFilter)
		Logger.Debugf(logging.Event(logging.EventMessageFilter,
			logging.Str("airgap.config.setting", "filter"),
			logging.Str("airgap.config.value", fmt.Sprintf("%v", result.filter)),
		), "config.filter is %v", result.filter)
	} else {
		result.filter = nil
		Logger.Debug(logging.Event(logging.EventMessageFilter,
			logging.Str("airgap.config.setting", "deliverFilter"),
			logging.Bool("airgap.filter.enabled", false),
		), "No filtering is enabled.")
	}

	// Set up input filtering based on payload content
	if result.inputFilterRules != "" {
		var err error
		timeout := time.Duration(result.inputFilterTimeout) * time.Millisecond
		result.inputFilter, err = inputfilter.LoadFilterRules(result.inputFilterRules, result.inputFilterDefaultAction, timeout)
		if err != nil {
			Logger.Fatalf(configInvalid("inputFilterRules", result.inputFilterRules).With(logging.Str("file.path", result.inputFilterRules), logging.ErrorType(err)), "Error loading input filter rules: %v", err)
		}
		Logger.Debug(logging.Event(logging.EventMessageFilter,
			logging.Str("airgap.config.setting", "inputFilterRules"),
			logging.Str("airgap.config.value", result.inputFilterRules),
			logging.Bool("airgap.filter.enabled", true),
		), "Input filtering is enabled")
		Logger.Debug(logging.Event(logging.EventMessageFilter,
			logging.Str("airgap.config.setting", "inputFilterRules"),
			logging.Str("airgap.filter.default_action", result.inputFilterDefaultAction),
		), result.inputFilter.GetRulesSummary())
	} else {
		result.inputFilter = nil
		Logger.Debug(logging.Event(logging.EventMessageFilter,
			logging.Str("airgap.config.setting", "inputFilterRules"),
			logging.Bool("airgap.filter.enabled", false),
		), "No input filtering is enabled.")
	}
	Logger.Infof(logging.Event(logging.EventAppStart,
		logging.Int("airgap.process.pid", int64(os.Getpid())),
	), "pid:%d", os.Getpid())

	if result.logFileName != "" {
		if err := Logger.SetLogFile(result.logFileName); err != nil {
			Logger.Fatal(configInvalid("logFileName", result.logFileName).With(logging.Str("file.path", result.logFileName), logging.ErrorType(err)), err)
		}
	}
	result.WarnProductionConfiguration("startup")
	return result
}

func logConfiguration(config TransferConfiguration) {
	Logger.Info(logging.Event(logging.EventConfigLoad), "Configuration:")
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Identity and source:")
	Logger.Infof(configApplied("sourceIdEnabled", config.sourceIDEnabled), "  sourceIdEnabled: %t", config.sourceIDEnabled)
	if config.sourceIDEnabled {
		Logger.Infof(configApplied("sourceId", config.sourceID), "  sourceId: %s", config.sourceID)
		Logger.Infof(configApplied("topicPattern", config.topicPattern), "  topicPattern: %s", config.topicPattern)
	}
	Logger.Infof(configApplied("id", config.id), "  id: %s", config.id)
	Logger.Infof(configApplied("source", config.source), "  source: %s", config.source)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Transport:")
	Logger.Infof(configApplied("nic", config.nic), "  nic: %s", config.nic)
	Logger.Infof(configApplied("targetIP", config.targetIP), "  targetIP: %s", config.targetIP)
	Logger.Infof(configApplied("targetPort", config.targetPort), "  targetPort: %d", config.targetPort)
	Logger.Infof(configApplied("transport", config.transport), "  transport: %s", config.transport)
	Logger.Infof(configApplied("payloadSize", config.payloadSize), "  payloadSize: %d", config.payloadSize)
	if config.transport == "udp" {
		Logger.Infof(configApplied("udpPacing", config.udpPacingDatagramsPerSecond),
			"  UDP pacing: %d datagrams/s, %d payload bytes/s, burst %d datagrams (0 rates = disabled)",
			config.udpPacingDatagramsPerSecond, config.udpPacingBytesPerSecond, config.udpPacingBurstDatagrams)
	}
	Logger.Infof(configApplied("compressWhenLengthExceeds", config.compressWhenLengthExceeds), "  compressWhenLengthExceeds: %d bytes", config.compressWhenLengthExceeds)
	Logger.Infof(configApplied("maxNrMessages", config.maxNrMessages), "  maxNrMessages: %d", config.maxNrMessages)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  TCP and TLS:")
	Logger.Infof(configApplied("tcpAckMode", config.tcpAck.Mode),
		"TCP ACK settings: mode=%d maxInFlight=%d timeoutMs=%d flushIntervalMs=%d",
		config.tcpAck.Mode, config.tcpAck.MaxInFlight, config.tcpAck.TimeoutMs, config.tcpAck.FlushIntervalMs)
	if config.transport == "tcp" {
		tcpRetryTimesStr := "infinite"
		if config.tcpRetryTimes > 0 {
			tcpRetryTimesStr = strconv.Itoa(config.tcpRetryTimes)
		}
		Logger.Infof(configApplied("tcpRetryInterval", config.tcpRetryInterval), "  tcpRetryInterval: %dms", config.tcpRetryInterval)
		Logger.Infof(configApplied("tcpShutdownTimeoutMs", config.tcpShutdownTimeoutMs), "  tcpShutdownTimeoutMs: %d", config.tcpShutdownTimeoutMs)
		Logger.Infof(configApplied("tcpRetryTimes", tcpRetryTimesStr), "  tcpRetryTimes: %s", tcpRetryTimesStr)
		Logger.Infof(configApplied("tcpRetryErrorLevel", config.tcpRetryErrorLevel), "  tcpRetryErrorLevel: %s", config.tcpRetryErrorLevel)
		Logger.Infof(configApplied("tcpTLSEnabled", config.tcpTLSEnabled), "  tcpTLSEnabled: %t", config.tcpTLSEnabled)
		Logger.Infof(configApplied("tcpTLSAuthMode", config.tcpTLSAuthMode), "  tcpTLSAuthMode: %s", config.tcpTLSAuthMode)
		Logger.Infof(configApplied("tcpTLSRequireHybridKeyExchange", config.tcpTLSRequireHybridKeyExchange), "  tcpTLSRequireHybridKeyExchange: %t", config.tcpTLSRequireHybridKeyExchange)
		Logger.Infof(configApplied("tcpTLSRequireMLDSAPeer", config.tcpTLSRequireMLDSAPeer), "  tcpTLSRequireMLDSAPeer: %t", config.tcpTLSRequireMLDSAPeer)
		if config.tcpTLSRequireMLDSAPeer {
			Logger.Warn(logging.Event(logging.EventConfigApplied), "ML-DSA peer policy does not require post-quantum CA signatures or key exchange")
		}
		Logger.Infof(configApplied("tcpTLSRotationEnabled", config.tcpTLSRotationEnabled), "  tcpTLSRotationEnabled: %t", config.tcpTLSRotationEnabled)
		Logger.Infof(configApplied("tcpTLSPinIdleSeconds", config.tcpTLSPinIdleSeconds), "  tcpTLSPinIdleSeconds: %d", config.tcpTLSPinIdleSeconds)
		Logger.Infof(configApplied("tcpTLSTrustedKeysDir", config.tcpTLSTrustedKeysDir), "  tcpTLSTrustedKeysDir: %s", config.tcpTLSTrustedKeysDir)
		if config.tcpTLSEnabled {
			Logger.Infof(configApplied("tcpTLSCertFile", config.tcpTLSCertFile), "  tcpTLSCertFile: %s", config.tcpTLSCertFile)
			Logger.Infof(configApplied("tcpTLSKeyFile", config.tcpTLSKeyFile), "  tcpTLSKeyFile: %s", config.tcpTLSKeyFile)
			Logger.Infof(configApplied("tcpTLSCAFile", config.tcpTLSCAFile), "  tcpTLSCAFile: %s", config.tcpTLSCAFile)
			if config.tcpTLSServerCNRegex != "" {
				Logger.Infof(configApplied("tcpTLSServerCNRegex", config.tcpTLSServerCNRegex), "  tcpTLSServerCNRegex: %s", config.tcpTLSServerCNRegex)
			}
			upper := strings.ToUpper(strings.TrimSpace(config.tcpTLSCipherSuites))
			if upper == "" || upper == "TLS1.3" {
				Logger.Info(configApplied("tcpTLSCipherSuites", "TLS 1.3 (enforced)"), "  tcpTLS protocol: TLS 1.3 (enforced)")
			} else {
				Logger.Infof(configApplied("tcpTLSCipherSuites", config.tcpTLSCipherSuites), "  tcpTLS protocol: TLS 1.2 with cipher suites: %s", config.tcpTLSCipherSuites)
			}
		}
	}
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Kafka:")
	Logger.Infof(configApplied("bootstrapServers", config.bootstrapServers), "  bootstrapServers: %s", config.bootstrapServers)
	Logger.Infof(configApplied("topic", config.topic), "  topic: %s", config.topic)
	Logger.Infof(configApplied("groupID", config.groupID), "  groupID: %s", config.groupID)
	Logger.Infof(configApplied("topicTranslations", config.topicTranslations), "  topicTranslations: %s", config.topicTranslations)
	Logger.Infof(configApplied("kafkaFetchDefaultBytes", config.kafkaFetchDefaultBytes), "  kafkaFetchDefaultBytes: %d", config.kafkaFetchDefaultBytes)
	Logger.Infof(configApplied("kafkaMaxMessageBytes", config.kafkaMaxMessageBytes), "  kafkaMaxMessageBytes: %d", config.kafkaMaxMessageBytes)
	Logger.Infof(configApplied("kafkaChannelBufferSize", config.kafkaChannelBufferSize), "  kafkaChannelBufferSize: %d", config.kafkaChannelBufferSize)
	Logger.Infof(configApplied("kafkaMaxProcessingTimeMs", config.kafkaMaxProcessingTimeMs), "  kafkaMaxProcessingTimeMs: %d", config.kafkaMaxProcessingTimeMs)
	Logger.Infof(configApplied("kafkaDelayedReadBuffer", config.kafkaDelayedReadBuffer), "  kafkaDelayedReadBuffer: %t", config.kafkaDelayedReadBuffer)
	Logger.Infof(configApplied("kafkaRetryInterval", config.kafkaRetryInterval), "  kafkaRetryInterval: %dms", config.kafkaRetryInterval)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Kafka TLS:")
	Logger.Infof(configApplied("certFile", config.certFile), "  certFile: %s", config.certFile)
	Logger.Infof(configApplied("keyFile", config.keyFile), "  keyFile: %s", config.keyFile)
	Logger.Info(configApplied("keyPasswordFile", "[set]"), "  keyPasswordFile: [set]")
	Logger.Infof(configApplied("caFile", config.caFile), "  caFile: %s", config.caFile)
	Logger.Infof(configApplied("kafkaTLSRequireHybridKeyExchange", config.kafkaTLSRequireHybridKeyExchange), "  kafkaTLSRequireHybridKeyExchange: %t", config.kafkaTLSRequireHybridKeyExchange)
	Logger.Infof(configApplied("kafkaTLSRequireMLDSAPeer", config.kafkaTLSRequireMLDSAPeer), "  kafkaTLSRequireMLDSAPeer: %t", config.kafkaTLSRequireMLDSAPeer)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Delivery and selection:")
	Logger.Infof(configApplied("from", config.from), "  from: %s", config.from)
	Logger.Infof(configApplied("eps", config.eps), "  eps: %f", config.eps)
	if len(config.sendingThreads) > 0 {
		for i, thread := range config.sendingThreads {
			for name, offset := range thread {
				Logger.Infof(configApplied("sendingThread", name), "  sendingThread[%d]: name=%s, offset=%d seconds", i, name, offset)
			}
		}
	}
	Logger.Infof(configApplied("partitionStartValue", config.partitionStartValue), "  partitionStartValue: %d", config.partitionStartValue)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Filtering:")
	Logger.Infof(configApplied("deliverFilter", config.deliverFilter), "  deliverFilter: %s", config.deliverFilter)
	Logger.Infof(configApplied("inputFilterRules", config.inputFilterRules), "  inputFilterRules: %s", config.inputFilterRules)
	Logger.Infof(configApplied("inputFilterDefaultAction", config.inputFilterDefaultAction), "  inputFilterDefaultAction: %s", config.inputFilterDefaultAction)
	Logger.Infof(configApplied("inputFilterTimeout", config.inputFilterTimeout), "  inputFilterTimeout: %dms", config.inputFilterTimeout)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Buffers and memory:")
	Logger.Infof(configApplied("memoryLimitBytes", config.memoryLimitBytes), "  memoryLimitBytes: %d", config.memoryLimitBytes)
	Logger.Infof(configApplied("memoryHighWatermarkPercent", config.memoryHighWatermarkPercent), "  memoryHighWatermarkPercent: %d", config.memoryHighWatermarkPercent)
	Logger.Infof(configApplied("memoryLowWatermarkPercent", config.memoryLowWatermarkPercent), "  memoryLowWatermarkPercent: %d", config.memoryLowWatermarkPercent)
	Logger.Infof(configApplied("memoryCheckIntervalMs", config.memoryCheckIntervalMs), "  memoryCheckIntervalMs: %d", config.memoryCheckIntervalMs)
	Logger.Infof(configApplied("memoryStallStatusIntervalSeconds", config.memoryStallStatusIntervalSeconds), "  memoryStallStatusIntervalSeconds: %d", config.memoryStallStatusIntervalSeconds)
	Logger.Infof(configApplied("goMemoryLimitPercent", config.goMemoryLimitPercent), "  goMemoryLimitPercent: %d", config.goMemoryLimitPercent)
	Logger.Infof(configApplied("maxEventBytes", config.maxEventBytes), "  maxEventBytes: %d", config.maxEventBytes)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Recovery:")
	Logger.Infof(configApplied("lostEventGuard", config.lostEventGuard), "  lostEventGuard: %t", config.lostEventGuard)
	Logger.Infof(configApplied("lostEventDirectory", config.lostEventDirectory), "  lostEventDirectory: %s", config.lostEventDirectory)
	Logger.Infof(configApplied("lostEventDirectoryCompressAfterDays", config.lostEventDirectoryCompressAfterDays), "  lostEventDirectoryCompressAfterDays: %d", config.lostEventDirectoryCompressAfterDays)
	Logger.Infof(configApplied("lostEventDirectoryDeleteAfterDays", config.lostEventDirectoryDeleteAfterDays), "  lostEventDirectoryDeleteAfterDays: %d", config.lostEventDirectoryDeleteAfterDays)
	Logger.Info(logging.Event(logging.EventConfigLoad), "  UDP security:")
	for _, key := range udpauth.Properties(udpauth.RoleSender) {
		value := config.udpAuth.LogValue(key)
		Logger.Infof(configApplied(key, value), "  %s: %s", key, value)
	}
	Logger.Info(logging.Event(logging.EventConfigLoad), "  Logging:")
	Logger.Infof(configApplied("logLevel", config.logLevel), "  logLevel: %s", config.logLevel)
	Logger.Infof(configApplied("logFileName", config.logFileName), "  logFileName: %s", config.logFileName)
	Logger.Infof(configApplied("logStatistics", config.logStatistics), "  logStatistics: %d seconds", config.logStatistics)
	Logger.Infof(configApplied("lostEvent", config.lostEvent), "  lostEvent: %s", config.lostEvent)
	Logger.Infof(configApplied("airgapLostEventMessage", config.airgapLostEventMessage), "  airgapLostEventMessage: %s", config.airgapLostEventMessage)
	Logger.Infof(configApplied("airgapLostEventMessageFormat", config.airgapLostEventMessageFormat), "  airgapLostEventMessageFormat: %s", config.airgapLostEventMessageFormat)
	Logger.Infof(configApplied("memoryHighWatermarkLog", config.memoryHighWatermarkLog), "  memoryHighWatermarkLog: %s", config.memoryHighWatermarkLog)
	Logger.Infof(configApplied("memoryLowWatermarkLog", config.memoryLowWatermarkLog), "  memoryLowWatermarkLog: %s", config.memoryLowWatermarkLog)
	Logger.Infof(configApplied("lostMessageTruncatedMessage", config.lostMessageTruncatedMessage), "  lostMessageTruncatedMessage: %s", config.lostMessageTruncatedMessage)
	Logger.Infof(configApplied("lostMessageTruncatedMessageFormat", config.lostMessageTruncatedMessageFormat), "  lostMessageTruncatedMessageFormat: %s", config.lostMessageTruncatedMessageFormat)
	Logger.LogConfigurationOptions()
}
