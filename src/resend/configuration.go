package resend

import (
	"bufio"
	"crypto/rsa"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"sitia.nu/airgap/src/inputfilter"
	"sitia.nu/airgap/src/internal/envoverride"
	"sitia.nu/airgap/src/internal/properties"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udpauth"
)

type TransferConfiguration struct {
	sourceIDEnabled              bool
	sourceID                     string
	sourceTopicTranslations      map[string]string
	id                           string                   // unique id for this resend
	nic                          string                   // network interface card
	targetIP                     string                   // target IP address
	targetPort                   int                      // target port
	payloadSize                  uint16                   // Maximum Transmission Unit - protocol headers
	from                         string                   // Start time for reading from Kafka
	to                           string                   // End time for reading from Kafka
	encryption                   bool                     // encryption on/off
	key                          []byte                   // symmetric key in use
	newkey                       []byte                   // a new symmetric key, when successfully sent, copy the value to key
	publicKey                    *rsa.PublicKey           // public key for encrypting the symmetric key
	publicKeyFile                string                   // file with the public key
	udpAuth                      udpauth.Settings         // authenticated UDP sender settings
	generateNewSymmetricKeyEvery int                      // seconds between key generation
	eps                          float64                  // events per second, -1 means no limit
	bootstrapServers             string                   // Kafka bootstrap servers
	topic                        string                   // Kafka topic
	groupID                      string                   // Kafka group ID
	logFileName                  string                   // log file name, redirect logging to a file from the console
	certFile                     string                   // Certificate to use to communicate with Kafka with TLS
	keyFile                      string                   // Key file to use for TLS
	caFile                       string                   // CA file to use for TLS
	keyPasswordFile              string                   // File containing the password to decrypt the key file
	logLevel                     string                   // log level: DEBUG, INFO, WARN, ERROR, FATAL
	limit                        string                   // limit the exported messages: all, first (all means no limit)
	resendFileName               string                   // output file name
	logStatistics                int                      // log statistics interval in seconds, 0 means no logging
	compressWhenLengthExceeds    int                      // compress messages when length exceeds this value, 0 means no compression
	partition                    int                      // Kafka partition to read from. Can only read from one partition at a time when manually configured
	partitionStartValue          int                      // value added to source partition number when sending message IDs downstream
	partitionStopValue           int                      // number of downstream partitions to serve, starting from partitionStartValue (0 = no upper bound)
	offsetFrom                   int64                    // offset to start reading from
	offsetTo                     int64                    // offset to stop reading at
	inputFilterRules             string                   // input filter rules (file path or inline)
	inputFilterDefaultAction     string                   // default action when no rules match (allow or deny)
	inputFilterTimeout           int                      // regex match timeout in milliseconds (default 100)
	inputFilter                  *inputfilter.InputFilter // input filter instance
}

var nextKeyGeneration time.Time
var keepRunning bool = true

// Log counters
var receivedEvents int64
var sentEvents int64
var totalReceived int64
var totalSent int64
var timeStart int64

// Start by logging to the console. If a log file is specified in the configuration file, use that
// instead. The log file will be created if it doesn't exist, and appended to if it does.
// Any errors creating the log file will be reported to the console.
var Logger = logging.Logger

// BuildNumber is set at build time via -ldflags
var BuildNumber = "dev"

type Stats struct {
	mu         sync.Mutex
	count      int64
	lastOffset int64
	lastTS     time.Time
}

func defaultConfiguration() TransferConfiguration {
	config := TransferConfiguration{}
	config.id = "Resend"
	config.logLevel = "INFO"
	config.logFileName = ""
	config.limit = "all" // default: no limit
	config.logStatistics = 0
	config.payloadSize = 1400            // default MTU (1500-protocol.HEADER_SIZE and some)
	config.from = "1970-01-01T00:00:00Z" // default: read from the beginning of time
	config.to = ""                       // default: read until the time this application started
	config.encryption = false
	config.key = nil
	config.newkey = nil
	config.publicKey = nil
	config.publicKeyFile = ""
	config.udpAuth = udpauth.NewSettings(udpauth.RoleSender)
	config.generateNewSymmetricKeyEvery = 0 // default: do not generate new keys
	config.eps = -1.0
	config.compressWhenLengthExceeds = 0 // default: no compression
	config.inputFilterDefaultAction = "allow"
	config.inputFilterTimeout = 100 // default: 100ms regex timeout
	// Command line overrides
	config.topic = ""
	config.partition = -1
	config.partitionStartValue = 0
	config.partitionStopValue = 0
	config.offsetFrom = -1
	config.offsetTo = -1

	return config
}

// configApplied describes a setting that has been read and applied, so a
// consumer can see which setting changed without parsing the body.
func configApplied(setting, value string) logging.Attrs {
	return logging.Event(logging.EventConfigApplied,
		logging.Str("airgap.config.setting", setting),
		logging.Str("airgap.config.value", value),
	)
}

// configInvalid describes a setting that failed validation.
func configInvalid(setting, value string) logging.Attrs {
	return logging.Event(logging.EventConfigInvalid,
		logging.Failure(),
		logging.Str("airgap.config.setting", setting),
		logging.Str("airgap.config.value", value),
	)
}

// configOverride describes a setting replaced by the environment or the
// command line. The source says which of the two did it.
func configOverride(source, setting, value string) logging.Attrs {
	return logging.Event(logging.EventConfigOverride,
		logging.Str("airgap.config.source", source),
		logging.Str("airgap.config.setting", setting),
		logging.Str("airgap.config.value", value),
	)
}

// errAttr carries the failure detail of an error onto an existing list.
func errAttr(err error) logging.Attr {
	return logging.ErrorType(err)
}

// Parse the configuration file and return a TransferConfiguration struct.
func readParameters(fileName string, result TransferConfiguration) (TransferConfiguration, error) {
	if fileName == "" {
		// No file, return default configuration
		return result, nil
	}

	file, err := os.Open(fileName)
	if fileName == "" {
		// No file, return default configuration
		return result, nil
	}
	if err != nil {
		// No file, but that's ok. Maybe the user only uses environment variables
		Logger.Fatalf(logging.Event(logging.EventConfigLoad,
			logging.Failure(),
			logging.Str("file.path", fileName),
			errAttr(err),
		), "File: %s not found.", fileName)
		return result, nil
	}
	defer file.Close()

	Logger.Info(logging.Event(logging.EventConfigLoad,
		logging.Str("file.path", fileName),
	), "Reading configuration from file "+fileName)

	scanner := bufio.NewScanner(file)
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

		if handled, err := result.udpAuth.Set(key, value); handled {
			if err != nil {
				return result, fmt.Errorf("%s: %w", fileName, err)
			}
			Logger.Infof(configApplied(key, value), "%s: %s", key, value)
			continue
		}
		if handled, err := result.setSourceSetting(key, value); handled {
			if err != nil {
				return result, err
			}
			continue
		}
		switch key {
		case "id":
			result.id = value
			logging.Logger.SetInstanceID(value)
		case logging.OptionFormat, logging.OptionHash, logging.OptionHashChain,
			logging.OptionSigningCertificate, logging.OptionSigningKey,
			logging.OptionSignerID, logging.OptionSigningEKU:
			if _, err := logging.ApplyOption(key, value); err != nil {
				return result, err
			}
		case "nic":
			result.nic = value
		case "targetIP":
			result.targetIP = value
		case "targetPort":
			result.targetPort, err = strconv.Atoi(value)
		case "logFileName":
			result.logFileName = value
			Logger.Infof(configApplied("logFileName", value), "logFileName: %s", value)
		case "bootstrapServers":
			result.bootstrapServers = value
			Logger.Infof(configApplied("bootstrapServers", value), "bootstrapServers: %s", value)
		case "topic":
			result.topic = value
			Logger.Infof(configApplied("topic", value), "topic: %s", value)
		case "groupID":
			result.groupID = value
		case "logLevel":
			result.logLevel = strings.ToUpper(value)
			Logger.Infof(configApplied("logLevel", value), "logLevel: %s", result.logLevel)
		case "certFile":
			result.certFile = value
			Logger.Infof(configApplied("certFile", value), "certFile: %s", value)
		case "keyFile":
			result.keyFile = value
			Logger.Infof(configApplied("keyFile", value), "keyFile: %s", value)
		case "caFile":
			result.caFile = value
			Logger.Infof(configApplied("caFile", value), "caFile: %s", value)
		case "keyPasswordFile":
			result.keyPasswordFile = value
		case "limit":
			result.limit = strings.ToLower(value)
		case "resendFileName":
			result.resendFileName = value
		case "logStatistics":
			result.logStatistics, err = strconv.Atoi(value)
			if err != nil {
				Logger.Fatalf(configInvalid("logStatistics", value).With(errAttr(err)),
					"Error parsing logStatistics: %v", err)
			}
			if result.logStatistics < 0 {
				result.logStatistics = 0
			}
			Logger.Infof(configApplied("logStatistics", value), "logStatistics: %d", result.logStatistics)
		case "from":
			result.from = value
			Logger.Infof(configApplied("from", value), "from: %s", result.from)
		case "to":
			result.to = value
			Logger.Infof(configApplied("to", value), "to: %s", result.to)
		case "encryption":
			result.encryption = strings.ToLower(value) == "true"
			Logger.Infof(configApplied("encryption", value), "encryption: %t", result.encryption)
		case "publicKeyFile":
			result.publicKeyFile = value
			Logger.Infof(configApplied("publicKeyFile", value), "publicKeyFile: %s", result.publicKeyFile)
		case "generateNewSymmetricKeyEvery":
			result.generateNewSymmetricKeyEvery, err = strconv.Atoi(value)
			if err != nil {
				Logger.Fatalf(configInvalid("generateNewSymmetricKeyEvery", value).With(errAttr(err)),
					"Error parsing generateNewSymmetricKeyEvery: %v", err)
			}
			if result.generateNewSymmetricKeyEvery < 0 {
				result.generateNewSymmetricKeyEvery = 0
			}
			Logger.Infof(configApplied("generateNewSymmetricKeyEvery", value), "generateNewSymmetricKeyEvery: %d", result.generateNewSymmetricKeyEvery)
		case "payloadSize":
			if value == "auto" {
				result.payloadSize = 0
			} else {
				tmp, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("payloadSize", value).With(errAttr(err)),
						"Error in config payloadSize. Illegal value: %s. Legal values are 'auto' or a two byte integer", value)
				} else if tmp < 0 || tmp > 65535 {
					Logger.Fatalf(configInvalid("payloadSize", value),
						"Error in config payloadSize. Illegal value: %s. Legal values are 'auto' or 0-65535", value)
				} else {
					result.payloadSize = uint16(tmp)
				}
			}
			if result.payloadSize < 500 || result.payloadSize > 65507-protocol.HEADER_SIZE {
				if result.payloadSize != 0 { // auto-detect payloadSize when payloadSize=0
					Logger.Fatalf(configInvalid("payloadSize", value),
						"Error in config payloadSize. Illegal value: %d. Legal values are between 500 and %d", result.payloadSize, 65507-protocol.HEADER_SIZE)
				}
			}
			Logger.Infof(configApplied("payloadSize", value), "payloadSize: %d", result.payloadSize)
		case "eps":
			result.eps, err = strconv.ParseFloat(value, 64)
			if err != nil {
				Logger.Fatalf(configInvalid("eps", value).With(errAttr(err)),
					"Error parsing eps: %v", err)
			}
			if result.eps < -1 {
				result.eps = -1
			}
			Logger.Infof(configApplied("eps", value), "eps: %f", result.eps)
		case "compressWhenLengthExceeds":
			tmp, err := strconv.Atoi(value)
			if err != nil {
				Logger.Fatalf(configInvalid("compressWhenLengthExceeds", value).With(errAttr(err)),
					"Error in config compressWhenLengthExceeds. Illegal value: %s. Legal values are a non-negative integer", value)
			} else {
				if tmp < 0 {
					Logger.Fatalf(configInvalid("compressWhenLengthExceeds", value),
						"Error in config compressWhenLengthExceeds. Illegal value: %s. Legal values are a non-negative integer", value)
				} else {
					result.compressWhenLengthExceeds = tmp
					Logger.Infof(configApplied("compressWhenLengthExceeds", value), "compressWhenLengthExceeds: %d", result.compressWhenLengthExceeds)
				}
			}
		case "partitionStartValue":
			v, err := strconv.Atoi(value)
			if err != nil {
				Logger.Fatalf(configInvalid("partitionStartValue", value).With(errAttr(err)),
					"Error in config partitionStartValue. Illegal value: %s. Legal values are a non-negative integer", value)
			}
			if v < 0 {
				Logger.Fatalf(configInvalid("partitionStartValue", value),
					"Error in config partitionStartValue. Illegal value: %s. Legal values are a non-negative integer", value)
			}
			result.partitionStartValue = v
			Logger.Infof(configApplied("partitionStartValue", value), "partitionStartValue: %d", result.partitionStartValue)
		case "partitionStopValue":
			v, err := strconv.Atoi(value)
			if err != nil {
				Logger.Fatalf(configInvalid("partitionStopValue", value).With(errAttr(err)),
					"Error in config partitionStopValue. Illegal value: %s. Legal values are a non-negative integer", value)
			}
			if v < 0 {
				Logger.Fatalf(configInvalid("partitionStopValue", value),
					"Error in config partitionStopValue. Illegal value: %s. Legal values are a non-negative integer", value)
			}
			result.partitionStopValue = v
			Logger.Infof(configApplied("partitionStopValue", value), "partitionStopValue: %d", result.partitionStopValue)
		case "inputFilterRules":
			result.inputFilterRules = value
			Logger.Infof(configApplied("inputFilterRules", value), "inputFilterRules: %s", value)
		case "inputFilterDefaultAction":
			result.inputFilterDefaultAction = strings.ToLower(value)
			Logger.Infof(configApplied("inputFilterDefaultAction", value), "inputFilterDefaultAction: %s", result.inputFilterDefaultAction)
		case "inputFilterTimeout":
			tmp, err := strconv.Atoi(value)
			if err != nil || tmp <= 0 {
				Logger.Fatalf(configInvalid("inputFilterTimeout", value),
					"Error in config inputFilterTimeout. Illegal value: %s. Legal values are a positive integer (milliseconds)", value)
			}
			result.inputFilterTimeout = tmp
			Logger.Infof(configApplied("inputFilterTimeout", value), "inputFilterTimeout: %d", result.inputFilterTimeout)
		default:
			Logger.Infof(configInvalid(key, value), "Unknown configuration key: %s", key)
		}
	}

	if err := scanner.Err(); err != nil {
		return result, err
	}

	return result, nil
}

func overrideConfiguration(config TransferConfiguration) TransferConfiguration {
	prefix := "AIRGAP_RESEND_"
	applied, err := config.udpAuth.ApplyEnvironment(prefix, os.LookupEnv, os.Getenv(prefix+"EMPTY_ENV_OVERRIDES") == "true")
	if err != nil {
		Logger.Fatal(configInvalid("udpAuth", "environment").Merge(logging.Err(err)), err)
	}
	for _, name := range applied {
		Logger.Info(configOverride("environment", name, os.Getenv(name)), "Overriding UDP authentication configuration with environment variable "+name)
	}
	for setting, suffix := range map[string]string{
		"sourceId": "SOURCE_ID", "sourceIdEnabled": "SOURCE_ID_ENABLED",
		"topicTranslations": "TOPIC_TRANSLATIONS",
	} {
		if value, ok := os.LookupEnv(prefix + suffix); ok {
			if _, err := config.setSourceSetting(setting, value); err != nil {
				Logger.Fatal(configInvalid(setting, value), err)
			}
		}
	}

	Logger.Info(logging.Event(logging.EventConfigOverride,
		logging.Str("airgap.config.source", "environment"),
		logging.Str("airgap.config.prefix", prefix),
	), "Checking configuration from environment variables...")
	if id, ok := envoverride.Lookup(prefix, "ID"); ok {
		Logger.Info(configOverride("environment", "id", id), "Overriding id with environment variable: "+prefix+"ID"+" with value: "+id)
		config.id = id
	}
	if nic, ok := envoverride.Lookup(prefix, "NIC"); ok {
		Logger.Info(configOverride("environment", "nic", nic), "Overriding nic with environment variable: "+prefix+"NIC"+" with value: "+nic)
		config.nic = nic
	}
	if targetIP, ok := envoverride.Lookup(prefix, "TARGET_IP"); ok {
		Logger.Info(configOverride("environment", "targetIP", targetIP), "Overriding targetIP with environment variable: "+prefix+"TARGET_IP"+" with value: "+targetIP)
		config.targetIP = targetIP
	}
	if targetPort, ok := envoverride.Lookup(prefix, "TARGET_PORT"); ok {
		value, err := strconv.Atoi(targetPort)
		if err != nil {
			Logger.Fatalf(configInvalid("targetPort", targetPort).With(errAttr(err)),
				"Error parsing TARGET_PORT environment variable: %v", err)
		}
		Logger.Info(configOverride("environment", "targetPort", targetPort), "Overriding targetPort with environment variable: "+prefix+"TARGET_PORT"+" with value: "+targetPort)
		config.targetPort = value
	}
	if bootstrapServers, ok := envoverride.Lookup(prefix, "BOOTSTRAP_SERVERS"); ok {
		Logger.Info(configOverride("environment", "bootstrapServers", bootstrapServers), "Overriding bootstrapServers with environment variable: "+prefix+"BOOTSTRAP_SERVERS"+" with value: "+bootstrapServers)
		config.bootstrapServers = bootstrapServers
	}
	if topic, ok := envoverride.Lookup(prefix, "TOPIC"); ok {
		Logger.Info(configOverride("environment", "topic", topic), "Overriding topic with environment variable: "+prefix+"TOPIC"+" with value: "+topic)
		config.topic = topic
	}
	if groupID, ok := envoverride.Lookup(prefix, "GROUP_ID"); ok {
		Logger.Info(configOverride("environment", "groupID", groupID), "Overriding groupID with environment variable: "+prefix+"GROUP_ID"+" with value: "+groupID)
		config.groupID = groupID
	}
	if logLevel, ok := envoverride.Lookup(prefix, "LOG_LEVEL"); ok {
		Logger.Info(configOverride("environment", "logLevel", logLevel), "Overriding logLevel with environment variable: "+prefix+"LOG_LEVEL"+" with value: "+logLevel)
		config.logLevel = logLevel
	}
	if logFileName, ok := envoverride.Lookup(prefix, "LOG_FILE_NAME"); ok {
		Logger.Info(configOverride("environment", "logFileName", logFileName), "Overriding logFileName with environment variable: "+prefix+"LOG_FILE_NAME"+" with value: "+logFileName)
		config.logFileName = logFileName
	}
	if err := logging.ApplyEnvironmentOptions(prefix); err != nil {
		Logger.Fatalf(logging.Event(logging.EventConfigInvalid,
			logging.Failure(),
			logging.Str("airgap.config.source", "environment"),
			errAttr(err),
		), "%v", err)
	}
	if certFile, ok := envoverride.Lookup(prefix, "CERT_FILE"); ok {
		Logger.Info(configOverride("environment", "certFile", certFile), "Overriding certFile with environment variable: "+prefix+"CERT_FILE"+" with value: "+certFile)
		config.certFile = certFile
	}
	if keyFile, ok := envoverride.Lookup(prefix, "KEY_FILE"); ok {
		Logger.Info(configOverride("environment", "keyFile", keyFile), "Overriding keyFile with environment variable: "+prefix+"KEY_FILE"+" with value: "+keyFile)
		config.keyFile = keyFile
	}
	if caFile, ok := envoverride.Lookup(prefix, "CA_FILE"); ok {
		Logger.Info(configOverride("environment", "caFile", caFile), "Overriding caFile with environment variable: "+prefix+"CA_FILE"+" with value: "+caFile)
		config.caFile = caFile
	}
	if keyPasswordFile, ok := envoverride.Lookup(prefix, "KEY_PASSWORD_FILE"); ok {
		Logger.Info(logging.Event(logging.EventConfigOverride,
			logging.Str("airgap.config.source", "environment"),
			logging.Str("airgap.config.setting", "keyPasswordFile"),
		), "Overriding keyPasswordFile with environment variable: "+prefix+"KEY_PASSWORD_FILE")
		config.keyPasswordFile = keyPasswordFile
	}
	if limit, ok := envoverride.Lookup(prefix, "LIMIT"); ok {
		Logger.Info(configOverride("environment", "limit", limit), "Overriding limit with environment variable: "+prefix+"LIMIT"+" with value: "+limit)
		config.limit = strings.ToLower(limit)
	}
	if resendFileName, ok := envoverride.Lookup(prefix, "RESULT_FILE_NAME"); ok {
		Logger.Info(configOverride("environment", "resendFileName", resendFileName), "Overriding resendFileName with environment variable: "+prefix+"RESULT_FILE_NAME"+" with value: "+resendFileName)
		config.resendFileName = resendFileName
	}
	if logStatistics, ok := envoverride.Lookup(prefix, "LOG_STATISTICS"); ok {
		value, err := strconv.Atoi(logStatistics)
		if err != nil {
			Logger.Fatalf(configInvalid("logStatistics", logStatistics).With(errAttr(err)),
				"Error parsing LOG_STATISTICS environment variable: %v", err)
		}
		if value < 0 {
			value = 0
		}
		Logger.Info(configOverride("environment", "logStatistics", logStatistics), "Overriding logStatistics with environment variable: "+prefix+"LOG_STATISTICS"+" with value: "+logStatistics)
		config.logStatistics = value
	}
	if from, ok := envoverride.Lookup(prefix, "FROM"); ok {
		Logger.Info(configOverride("environment", "from", from), "Overriding from with environment variable: "+prefix+"FROM"+" with value: "+from)
		config.from = from
	}
	if to, ok := envoverride.Lookup(prefix, "TO"); ok {
		Logger.Info(configOverride("environment", "to", to),
			"Overriding to with environment vairable: "+prefix+"TO"+" with value: "+to)
		config.to = to
	}
	if encryption, ok := envoverride.Lookup(prefix, "ENCRYPTION"); ok {
		value := strings.ToLower(encryption) == "true"
		Logger.Info(configOverride("environment", "encryption", encryption), "Overriding encryption with environment variable: "+prefix+"ENCRYPTION"+" with value: "+encryption)
		config.encryption = value
	}
	if publicKeyFile, ok := envoverride.Lookup(prefix, "PUBLIC_KEY_FILE"); ok {
		Logger.Info(configOverride("environment", "publicKeyFile", publicKeyFile), "Overriding publicKeyFile with environment variable: "+prefix+"PUBLIC_KEY_FILE"+" with value: "+publicKeyFile)
		config.publicKeyFile = publicKeyFile
	}
	if generateNewSymmetricKeyEvery, ok := envoverride.Lookup(prefix, "GENERATE_NEW_SYMMETRIC_KEY_EVERY"); ok {
		value, err := strconv.Atoi(generateNewSymmetricKeyEvery)
		if err != nil {
			Logger.Fatalf(configInvalid("generateNewSymmetricKeyEvery", generateNewSymmetricKeyEvery).With(errAttr(err)),
				"Error parsing GENERATE_NEW_SYMMETRIC_KEY_EVERY environment variable: %v", err)
		}
		if value < 0 {
			value = 0
		}
		Logger.Info(configOverride("environment", "generateNewSymmetricKeyEvery", generateNewSymmetricKeyEvery), "Overriding generateNewSymmetricKeyEvery with environment variable: "+prefix+"GENERATE_NEW_SYMMETRIC_KEY_EVERY"+" with value: "+generateNewSymmetricKeyEvery)
		config.generateNewSymmetricKeyEvery = value
	}
	if payloadSize, ok := envoverride.Lookup(prefix, "PAYLOAD_SIZE"); ok {
		if payloadSize == "auto" {
			config.payloadSize = 0
		} else {
			value, err := strconv.Atoi(payloadSize)
			if err != nil {
				Logger.Fatalf(configInvalid("payloadSize", payloadSize).With(errAttr(err)),
					"Error parsing PAYLOAD_SIZE environment variable: %v", err)
			}
			if value < 500 || value > 65507-protocol.HEADER_SIZE {
				if value != 0 { // auto-detect payloadSize when payloadSize=0
					Logger.Fatalf(configInvalid("payloadSize", payloadSize),
						"Error in config payloadSize. Illegal value: %d. Legal values are between 500 and %d", value, 65507-protocol.HEADER_SIZE)
				}
			}
			if value < 0 || value > 65535 {
				Logger.Fatalf(configInvalid("payloadSize", payloadSize),
					"Error in config payloadSize. Illegal value: %d. Legal values must fit in uint16 (0-65535)", value)
				os.Exit(1)
			}
			Logger.Info(configOverride("environment", "payloadSize", payloadSize), "Overriding payloadSize with environment variable: "+prefix+"PAYLOAD_SIZE"+" with value: "+payloadSize)
			// Safe: value is checked to fit in uint16 above, and Logger.Fatalf terminates execution if not.
			// codeql[incorrect-integer-conversion]: value is checked and fatal error terminates on overflow
			config.payloadSize = uint16(value)
		}
	}
	if eps, ok := envoverride.Lookup(prefix, "EPS"); ok {
		value, err := strconv.ParseFloat(eps, 64)
		if err != nil {
			Logger.Fatalf(configInvalid("eps", eps).With(errAttr(err)),
				"Error parsing EPS environment variable: %v", err)
		}
		if value < -1 {
			value = -1
		}
		Logger.Info(configOverride("environment", "eps", eps), "Overriding eps with environment variable: "+prefix+"EPS"+" with value: "+eps)
		config.eps = value
	}
	if compressWhenLengthExceeds, ok := envoverride.Lookup(prefix, "COMPRESS_WHEN_LENGTH_EXCEEDS"); ok {
		if compressWhenLengthExceedsInt, err := strconv.Atoi(compressWhenLengthExceeds); err == nil {
			Logger.Info(configOverride("environment", "compressWhenLengthExceeds", compressWhenLengthExceeds), "Overriding compressWhenLengthExceeds with environment variable: "+prefix+"COMPRESS_WHEN_LENGTH_EXCEEDS"+" with value: "+compressWhenLengthExceeds)
			config.compressWhenLengthExceeds = compressWhenLengthExceedsInt
		}
	}
	if partitionStartValue, ok := envoverride.Lookup(prefix, "PARTITION_START_VALUE"); ok {
		value, err := strconv.Atoi(partitionStartValue)
		if err != nil {
			Logger.Fatalf(configInvalid("partitionStartValue", partitionStartValue).With(errAttr(err)),
				"Error parsing PARTITION_START_VALUE environment variable: %v", err)
		}
		if value < 0 {
			Logger.Fatalf(configInvalid("partitionStartValue", partitionStartValue),
				"Error parsing PARTITION_START_VALUE environment variable: %s must be a non-negative integer", partitionStartValue)
		}
		Logger.Info(configOverride("environment", "partitionStartValue", partitionStartValue), "Overriding partitionStartValue with environment variable: "+prefix+"PARTITION_START_VALUE"+" with value: "+partitionStartValue)
		config.partitionStartValue = value
	}
	if partitionStopValue, ok := envoverride.Lookup(prefix, "PARTITION_STOP_VALUE"); ok {
		value, err := strconv.Atoi(partitionStopValue)
		if err != nil {
			Logger.Fatalf(configInvalid("partitionStopValue", partitionStopValue).With(errAttr(err)),
				"Error parsing PARTITION_STOP_VALUE environment variable: %v", err)
		}
		if value < 0 {
			Logger.Fatalf(configInvalid("partitionStopValue", partitionStopValue),
				"Error parsing PARTITION_STOP_VALUE environment variable: %s must be a non-negative integer", partitionStopValue)
		}
		Logger.Info(configOverride("environment", "partitionStopValue", partitionStopValue), "Overriding partitionStopValue with environment variable: "+prefix+"PARTITION_STOP_VALUE"+" with value: "+partitionStopValue)
		config.partitionStopValue = value
	}
	if inputFilterRules, ok := envoverride.Lookup(prefix, "INPUT_FILTER_RULES"); ok {
		Logger.Info(configOverride("environment", "inputFilterRules", inputFilterRules), "Overriding inputFilterRules with environment variable: "+prefix+"INPUT_FILTER_RULES"+" with value: "+inputFilterRules)
		config.inputFilterRules = inputFilterRules
	}
	if inputFilterDefaultAction, ok := envoverride.Lookup(prefix, "INPUT_FILTER_DEFAULT_ACTION"); ok {
		Logger.Info(configOverride("environment", "inputFilterDefaultAction", inputFilterDefaultAction), "Overriding inputFilterDefaultAction with environment variable: "+prefix+"INPUT_FILTER_DEFAULT_ACTION"+" with value: "+inputFilterDefaultAction)
		config.inputFilterDefaultAction = strings.ToLower(inputFilterDefaultAction)
	}
	if inputFilterTimeout, ok := envoverride.Lookup(prefix, "INPUT_FILTER_TIMEOUT"); ok {
		value, err := strconv.Atoi(inputFilterTimeout)
		if err != nil || value <= 0 {
			Logger.Fatalf(configInvalid("inputFilterTimeout", inputFilterTimeout),
				"Error parsing INPUT_FILTER_TIMEOUT environment variable: %v", err)
		}
		Logger.Info(configOverride("environment", "inputFilterTimeout", inputFilterTimeout), "Overriding inputFilterTimeout with environment variable: "+prefix+"INPUT_FILTER_TIMEOUT"+" with value: "+inputFilterTimeout)
		config.inputFilterTimeout = value
	}

	return config
}

// parseCommandLineOverrides parses --name=value arguments and applies them to the config struct
func parseCommandLineOverrides(args []string, config TransferConfiguration) TransferConfiguration {
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			kv := strings.SplitN(arg[2:], "=", 2)
			if len(kv) != 2 {
				Logger.Warnf(configInvalid("", arg).With(logging.Str("airgap.config.source", "command-line")),
					"Ignoring malformed command line override: %s", arg)
				continue
			}
			key := kv[0]
			value := kv[1]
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
			found := true
			switch key {
			case "id":
				config.id = value
				logging.Logger.SetInstanceID(value)
			case logging.OptionFormat, logging.OptionHash, logging.OptionHashChain,
				logging.OptionSigningCertificate, logging.OptionSigningKey,
				logging.OptionSignerID, logging.OptionSigningEKU:
				if _, err := logging.ApplyOption(key, value); err != nil {
					logging.Logger.Fatal(configInvalid(key, value).With(
						logging.Str("airgap.config.source", "command-line"),
						errAttr(err),
					), err)
				}
			case "nic":
				config.nic = value
			case "targetIP":
				config.targetIP = value
			case "targetPort":
				v, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("targetPort", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing targetPort command line argument: %v", err)
				}
				config.targetPort = v
			case "bootstrapServers":
				config.bootstrapServers = value
			case "topic":
				config.topic = value
			case "groupID":
				config.groupID = value
			case "logFileName":
				config.logFileName = value
			case "certFile":
				config.certFile = value
			case "keyFile":
				config.keyFile = value
			case "caFile":
				config.caFile = value
			case "keyPasswordFile":
				config.keyPasswordFile = value
				Logger.Info(configOverride("command-line", key, "[set]"),
					"Overriding keyPasswordFile with command line argument: --keyPasswordFile=[set]")
				continue
			case "logLevel":
				config.logLevel = strings.ToUpper(value)
			case "limit":
				config.limit = strings.ToLower(value)
			case "resendFileName":
				config.resendFileName = value
			case "logStatistics":
				v, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("logStatistics", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing logStatistics command line argument: %v", err)
				}
				if v < 0 {
					v = 0
				}
				config.logStatistics = v
			case "from":
				config.from = value
			case "to":
				config.to = value
			case "encryption":
				config.encryption = strings.ToLower(value) == "true"
			case "publicKeyFile":
				config.publicKeyFile = value
			case "generateNewSymmetricKeyEvery":
				v, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("generateNewSymmetricKeyEvery", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing generateNewSymmetricKeyEvery command line argument: %v", err)
				}
				if v < 0 {
					v = 0
				}
				config.generateNewSymmetricKeyEvery = v
			case "payloadSize":
				if value == "auto" {
					config.payloadSize = 0
					break
				}
				payloadSize, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("payloadSize", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing payloadSize command line argument: %v", err)
				}
				if payloadSize < 500 || payloadSize > 65507-protocol.HEADER_SIZE {
					if payloadSize != 0 { // auto-detect payloadSize when payloadSize=0
						Logger.Fatalf(configInvalid("payloadSize", value).With(logging.Str("airgap.config.source", "command-line")),
							"Error in config payloadSize. Illegal value: %d. Legal values are between 500 and %d", payloadSize, 65507-protocol.HEADER_SIZE)
					}
				}
				if payloadSize < 0 || payloadSize > 65535 {
					Logger.Fatalf(configInvalid("payloadSize", value).With(logging.Str("airgap.config.source", "command-line")),
						"Error in config payloadSize. Illegal value: %d. Legal values must fit in uint16 (0-65535)", payloadSize)
					os.Exit(1)
				}
				// Safe: payloadSize is checked to fit in uint16 above, and Logger.Fatalf terminates execution if not.
				config.payloadSize = uint16(payloadSize)
			case "eps":
				v, err := strconv.ParseFloat(value, 64)
				if err != nil {
					Logger.Fatalf(configInvalid("eps", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing eps command line argument: %v", err)
				}
				if v < -1 {
					v = -1
				}
				config.eps = v
			case "compressWhenLengthExceeds":
				compressWhenLengthExceeds, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("compressWhenLengthExceeds", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing compressWhenLengthExceeds value %s. Legal values are positive integers", value)
				}
				config.compressWhenLengthExceeds = compressWhenLengthExceeds
			case "partition":
				v, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("partition", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing partition command line argument: %v", err)
				}
				if v < 0 {
					Logger.Fatalf(configInvalid("partition", value).With(logging.Str("airgap.config.source", "command-line")),
						"Error parsing partition command line argument: %s must be a positive integer", value)
				}
				config.partition = v
			case "offsetFrom":
				v, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					Logger.Fatalf(configInvalid("offsetFrom", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing offsetFrom command line argument: %v", err)
				}
				if v < 0 {
					Logger.Fatalf(configInvalid("offsetFrom", value).With(logging.Str("airgap.config.source", "command-line")),
						"Error parsing offsetFrom command line argument: %s must be a positive integer", value)
				}
				config.offsetFrom = v
			case "offsetTo":
				v, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					Logger.Fatalf(configInvalid("offsetTo", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing offsetTo command line argument: %v", err)
				}
				if v < -1 {
					Logger.Fatalf(configInvalid("offsetTo", value).With(logging.Str("airgap.config.source", "command-line")),
						"Error parsing offsetTo command line argument: %s must be >= -1", value)
				}
				config.offsetTo = v
			case "partitionStartValue":
				v, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("partitionStartValue", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing partitionStartValue command line argument: %v", err)
				}
				if v < 0 {
					Logger.Fatalf(configInvalid("partitionStartValue", value).With(logging.Str("airgap.config.source", "command-line")),
						"Error parsing partitionStartValue command line argument: %s must be a non-negative integer", value)
				}
				config.partitionStartValue = v
			case "partitionStopValue":
				v, err := strconv.Atoi(value)
				if err != nil {
					Logger.Fatalf(configInvalid("partitionStopValue", value).With(logging.Str("airgap.config.source", "command-line"), errAttr(err)),
						"Error parsing partitionStopValue command line argument: %v", err)
				}
				if v < 0 {
					Logger.Fatalf(configInvalid("partitionStopValue", value).With(logging.Str("airgap.config.source", "command-line")),
						"Error parsing partitionStopValue command line argument: %s must be a non-negative integer", value)
				}
				config.partitionStopValue = v
			case "inputFilterRules":
				config.inputFilterRules = value
			case "inputFilterDefaultAction":
				config.inputFilterDefaultAction = strings.ToLower(value)
			case "inputFilterTimeout":
				v, err := strconv.Atoi(value)
				if err != nil || v <= 0 {
					Logger.Fatalf(configInvalid("inputFilterTimeout", value).With(logging.Str("airgap.config.source", "command-line")),
						"Error parsing inputFilterTimeout command line argument: must be a positive integer (milliseconds)")
				}
				config.inputFilterTimeout = v
			default:
				found = false
				Logger.Warnf(configInvalid(key, value).With(logging.Str("airgap.config.source", "command-line")),
					"Unknown command line override: %s", key)
			}
			if found {
				Logger.Infof(configOverride("command-line", key, value),
					"Overriding %s with command line argument: --%s=%s", key, key, value)
			}
		}
	}
	return config
}

// Check the configuration. On fail, will terminate the application
func checkConfiguration(result TransferConfiguration) TransferConfiguration {
	Logger.Info(logging.Event(logging.EventConfigParse),
		"Validating the configuration...")

	if result.id == "" {
		Logger.Fatalf(configInvalid("id", result.id).With(logging.Str("error.type", "missing.required")),
			"Missing required configuration: id")
	}
	if result.nic == "" {
		Logger.Fatalf(configInvalid("nic", result.nic).With(logging.Str("error.type", "missing.required")),
			"Missing required configuration: nic")
	}
	if result.targetIP == "" {
		Logger.Fatalf(configInvalid("targetIP", result.targetIP).With(logging.Str("error.type", "missing.required")),
			"Missing required configuration: targetIP")
	}
	if result.targetPort == 0 {
		Logger.Fatalf(configInvalid("targetPort", strconv.Itoa(result.targetPort)).With(logging.Str("error.type", "missing.required")),
			"Missing required configuration: targetPort")
	}
	if result.logFileName != "" {
		// Check that the logFileName is a valid file name
		file, err := os.OpenFile(result.logFileName, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			Logger.Fatalf(configInvalid("logFileName", result.logFileName).With(logging.Str("file.path", result.logFileName), errAttr(err)),
				"Cannot open log file '%s' for writing: %v", result.logFileName, err)
		}
		defer file.Close()
		// Check that we can write to that file
		if _, err := file.WriteString(""); err != nil {
			Logger.Fatalf(configInvalid("logFileName", result.logFileName).With(logging.Str("file.path", result.logFileName), errAttr(err)),
				"Cannot write to log file '%s': %v", result.logFileName, err)
		}
	}
	if result.logLevel != "" {
		Logger.SetLogLevel(result.logLevel)
		var tmp = Logger.GetLogLevel()
		if (tmp == result.logLevel) == false {
			Logger.Fatalf(configInvalid("logLevel", result.logLevel),
				"Error in config logLevel. Illegal value: %s. Legal values are TRACE, DEBUG, INFO, WARN, ERROR, FATAL", result.logLevel)
		} else {
			Logger.Infof(configApplied("logLevel", tmp),
				"logLevel: %s", tmp)
		}
	}
	// if one of certFile, keyFile or caFile is given, they all must be
	if result.certFile != "" || result.keyFile != "" || result.caFile != "" {
		if result.certFile == "" {
			Logger.Fatalf(configInvalid("certFile", result.certFile).With(logging.Str("error.type", "missing.required")),
				"Missing required configuration: certFile")
		}
		if result.keyFile == "" {
			Logger.Fatalf(configInvalid("keyFile", result.keyFile).With(logging.Str("error.type", "missing.required")),
				"Missing required configuration: keyFile")
		}
		if result.caFile == "" {
			Logger.Fatalf(configInvalid("caFile", result.caFile).With(logging.Str("error.type", "missing.required")),
				"Missing required configuration: caFile")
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
	if result.limit != "all" && result.limit != "first" {
		Logger.Fatalf(configInvalid("limit", result.limit),
			"Error in config limit. Illegal value: %s. Legal values are all, first", result.limit)
	}
	if result.resendFileName != "" {
		// Check that the resendFileName is a valid file name and that we can read from it
		file, err := os.OpenFile(result.resendFileName, os.O_RDONLY, 0644)
		if err != nil {
			Logger.Fatalf(configInvalid("resendFileName", result.resendFileName).With(logging.Str("file.path", result.resendFileName), errAttr(err)),
				"Cannot open result file '%s' for reading: %v", result.resendFileName, err)
		}
		defer file.Close()
	}
	if err := validateUDPAuth(result); err != nil {
		Logger.Fatal(configInvalid("udpAuth", strconv.FormatBool(result.udpAuth.Enabled)).Merge(logging.Err(err)), err)
	}
	if result.encryption {
		if result.publicKeyFile == "" {
			Logger.Fatalf(configInvalid("publicKeyFile", result.publicKeyFile).With(logging.Str("error.type", "missing.required")),
				"encryption is enabled, but publicKeyFile is not set")
		} else {
			pubKey := readPublicKey(result.publicKeyFile)
			if pubKey == nil {
				Logger.Fatalf(logging.Event(logging.EventCryptoKeyLoad,
					logging.Failure(),
					logging.Str("file.path", result.publicKeyFile),
				),
					"Failed to load public key from file '%s'", result.publicKeyFile)
			}
			result.publicKey = pubKey
			Logger.Infof(logging.Event(logging.EventCryptoKeyLoad,
				logging.Str("file.path", result.publicKeyFile),
			),
				"Loaded public key from file '%s'", result.publicKeyFile)
		}
		if result.generateNewSymmetricKeyEvery < 0 {
			Logger.Fatalf(configInvalid("generateNewSymmetricKeyEvery", strconv.Itoa(result.generateNewSymmetricKeyEvery)),
				"Error in config generateNewSymmetricKeyEvery. Illegal value: %d. Legal values are 0 or higher", result.generateNewSymmetricKeyEvery)
		}
		if result.generateNewSymmetricKeyEvery > 0 {
			nextKeyGeneration = time.Now().Add(time.Duration(result.generateNewSymmetricKeyEvery) * time.Second)
			Logger.Infof(configApplied("generateNewSymmetricKeyEvery", strconv.Itoa(result.generateNewSymmetricKeyEvery)),
				"New symmetric keys will be generated every %d seconds", result.generateNewSymmetricKeyEvery)
		} else {
			Logger.Info(configApplied("generateNewSymmetricKeyEvery", strconv.Itoa(result.generateNewSymmetricKeyEvery)),
				"The same symmetric key will be used for the entire session")
		}
		Logger.Info(logging.Event(logging.EventCryptoKeyLoad),
			"Symmetric key generated")
	} else {
		Logger.Info(configApplied("encryption", strconv.FormatBool(result.encryption)),
			"encryption is disabled")
	}
	if result.payloadSize < 500 || result.payloadSize > 65507 {
		if result.payloadSize != 0 { // auto-detect payloadSize when payloadSize=0
			Logger.Fatalf(configInvalid("payloadSize", strconv.Itoa(int(result.payloadSize))),
				"Error in config payloadSize. Illegal value: %d. Legal values are between 500 and %d", result.payloadSize, 65507-protocol.HEADER_SIZE)
		}
	}
	if result.eps < -1 {
		Logger.Fatalf(configInvalid("eps", strconv.FormatFloat(result.eps, 'f', -1, 64)),
			"Error in config eps. Illegal value: %v. Legal values are -1 or higher", result.eps)
	}
	if result.partitionStartValue < 0 {
		Logger.Fatalf(configInvalid("partitionStartValue", strconv.Itoa(result.partitionStartValue)),
			"Error in config partitionStartValue. Illegal value: %d. Legal values are 0 or higher", result.partitionStartValue)
	}
	if result.partitionStopValue < 0 {
		Logger.Fatalf(configInvalid("partitionStopValue", strconv.Itoa(result.partitionStopValue)),
			"Error in config partitionStopValue. Illegal value: %d. Legal values are 0 or higher", result.partitionStopValue)
	}

	// Set up input filtering based on payload content
	if result.inputFilterRules != "" {
		var err error
		timeout := time.Duration(result.inputFilterTimeout) * time.Millisecond
		result.inputFilter, err = inputfilter.LoadFilterRules(result.inputFilterRules, result.inputFilterDefaultAction, timeout)
		if err != nil {
			Logger.Fatalf(configInvalid("inputFilterRules", result.inputFilterRules).With(errAttr(err)),
				"Error loading input filter rules: %v", err)
		}
		Logger.Info(configApplied("inputFilterRules", result.inputFilterRules),
			"Input filtering is enabled")
		Logger.Info(configApplied("inputFilterRules", result.inputFilterRules),
			result.inputFilter.GetRulesSummary())
	} else {
		result.inputFilter = nil
		Logger.Info(configApplied("inputFilterRules", result.inputFilterRules),
			"No input filtering is enabled.")
	}

	if result.logFileName != "" {
		if err := Logger.SetLogFile(result.logFileName); err != nil {
			Logger.Fatal(configInvalid("logFileName", result.logFileName).With(logging.Str("file.path", result.logFileName), errAttr(err)),
				err)
		}
	}
	result.WarnProductionConfiguration("startup")
	return result
}

func logConfiguration(config TransferConfiguration) {
	Logger.Infof(configApplied("sourceIdEnabled", strconv.FormatBool(config.sourceIDEnabled)), "sourceIdEnabled: %t", config.sourceIDEnabled)
	if config.sourceIDEnabled {
		Logger.Infof(configApplied("sourceId", config.sourceID), "sourceId: %s", config.sourceID)
	}
	Logger.Info(logging.Event(logging.EventConfigApplied),
		"Configuration:")
	Logger.Infof(configApplied("id", config.id),
		"  id: %s", config.id)
	Logger.Infof(configApplied("nic", config.nic),
		"  nic: %s", config.nic)
	Logger.Infof(configApplied("targetIP", config.targetIP),
		"  targetIP: %s", config.targetIP)
	Logger.Infof(configApplied("targetPort", strconv.Itoa(config.targetPort)),
		"  targetPort: %d", config.targetPort)
	Logger.Infof(configApplied("logLevel", config.logLevel),
		"  logLevel: %s", config.logLevel)
	Logger.Infof(configApplied("logFileName", config.logFileName),
		"  logFileName: %s", config.logFileName)
	Logger.Infof(configApplied("bootstrapServers", config.bootstrapServers),
		"  bootstrapServers: %s", config.bootstrapServers)
	Logger.Infof(configApplied("topic", config.topic),
		"  topic: %s", config.topic)
	Logger.Infof(configApplied("groupID", config.groupID),
		"  groupID: %s", config.groupID)
	Logger.Infof(configApplied("limit", config.limit),
		"  limit: %s", config.limit)
	Logger.Infof(configApplied("certFile", config.certFile),
		"  certFile: %s", config.certFile)
	Logger.Infof(configApplied("keyFile", config.keyFile),
		"  keyFile: %s", config.keyFile)
	Logger.Info(configApplied("keyPasswordFile", "[set]"),
		"  keyPasswordFile: [set]")
	Logger.Infof(configApplied("caFile", config.caFile),
		"  caFile: %s", config.caFile)
	Logger.Infof(configApplied("resendFileName", config.resendFileName),
		"  resendFileName: %s", config.resendFileName)
	Logger.Infof(configApplied("logStatistics", strconv.Itoa(config.logStatistics)),
		"  logStatistics: %d", config.logStatistics)
	Logger.Infof(configApplied("from", config.from),
		"  from: %s", config.from)
	Logger.Infof(configApplied("to", config.to),
		"  to: %s", config.to)
	Logger.Infof(configApplied("encryption", strconv.FormatBool(config.encryption)),
		"  encryption: %t", config.encryption)
	Logger.Infof(configApplied("eps", strconv.FormatFloat(config.eps, 'f', -1, 64)),
		"  eps: %f", config.eps)
	for _, key := range udpauth.Properties(udpauth.RoleSender) {
		value, _ := config.udpAuth.Value(key)
		Logger.Infof(configApplied(key, value), "  %s: %s", key, value)
	}
	if config.encryption {
		Logger.Infof(configApplied("publicKeyFile", config.publicKeyFile),
			"  publicKeyFile: %s", config.publicKeyFile)
		Logger.Infof(configApplied("generateNewSymmetricKeyEvery", strconv.Itoa(config.generateNewSymmetricKeyEvery)),
			"  generateNewSymmetricKeyEvery: %d", config.generateNewSymmetricKeyEvery)
	}
	Logger.Infof(configApplied("payloadSize", strconv.Itoa(int(config.payloadSize))),
		"  payloadSize: %d", config.payloadSize)
	Logger.Infof(configApplied("compressWhenLengthExceeds", strconv.Itoa(config.compressWhenLengthExceeds)),
		"  compressWhenLengthExceeds: %d bytes", config.compressWhenLengthExceeds)
	Logger.Infof(configApplied("partition", strconv.Itoa(config.partition)),
		"  partition: %d", config.partition)
	Logger.Infof(configApplied("partitionStartValue", strconv.Itoa(config.partitionStartValue)),
		"  partitionStartValue: %d", config.partitionStartValue)
	Logger.Infof(configApplied("partitionStopValue", strconv.Itoa(config.partitionStopValue)),
		"  partitionStopValue: %d", config.partitionStopValue)
	Logger.Infof(configApplied("offsetFrom", strconv.FormatInt(config.offsetFrom, 10)),
		"  offsetFrom: %d", config.offsetFrom)
	Logger.Infof(configApplied("offsetTo", strconv.FormatInt(config.offsetTo, 10)),
		"  offsetTo: %d", config.offsetTo)
	Logger.Infof(configApplied("inputFilterRules", config.inputFilterRules),
		"  inputFilterRules: %s", config.inputFilterRules)
	Logger.Infof(configApplied("inputFilterDefaultAction", config.inputFilterDefaultAction),
		"  inputFilterDefaultAction: %s", config.inputFilterDefaultAction)
	Logger.Infof(configApplied("inputFilterTimeout", strconv.Itoa(config.inputFilterTimeout)),
		"  inputFilterTimeout: %dms", config.inputFilterTimeout)
}

// validateUDPAuth checks the authenticated UDP settings. Resend always uses UDP.
func validateUDPAuth(c TransferConfiguration) error {
	if err := c.udpAuth.Validate(); err != nil {
		return err
	}
	return c.udpAuth.CheckTransport("udp", c.encryption || c.publicKeyFile != "")
}
