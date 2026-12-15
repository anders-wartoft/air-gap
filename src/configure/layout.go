package configure

import (
	"fmt"
	"strings"

	"sitia.nu/airgap/src/udpauth"
)

type settingSection struct {
	name string
	keys string
}

const (
	ackKeys      = "tcpAckMode tcpAckMaxInFlight tcpAckTimeoutMs tcpAckFlushIntervalMs"
	kafkaTLSKeys = "certFile keyFile keyPasswordFile caFile kafkaTLSRequireHybridKeyExchange kafkaTLSRequireMLDSAPeer"
	filterKeys   = "inputFilterRules inputFilterDefaultAction inputFilterTimeout"
)

// outputSections follows the startup summaries without changing prompt order.
func outputSections(c *Component) []settingSection {
	var sections []settingSection
	var udpRole udpauth.Role
	logKeys := "logLevel logFileName"
	switch c.Name {
	case "upstream":
		sections = []settingSection{
			{"Identity and source", "sourceIdEnabled sourceId topicPattern id source"},
			{"Transport", "nic targetIP targetPort transport payloadSize " +
				"udpPacingDatagramsPerSecond udpPacingBytesPerSecond udpPacingBurstDatagrams " +
				"compressWhenLengthExceeds maxNrMessages"},
			{"TCP and TLS", ackKeys + " tcpRetryInterval tcpShutdownTimeoutMs tcpRetryTimes tcpRetryErrorLevel " +
				"tcpTLSEnabled tcpTLSAuthMode tcpTLSRequireHybridKeyExchange tcpTLSRequireMLDSAPeer tcpTLSRotationEnabled tcpTLSPinIdleSeconds tcpTLSTrustedKeysDir " +
				"tcpTLSCertFile tcpTLSKeyFile tcpTLSKeyPasswordFile tcpTLSCAFile tcpTLSServerCNRegex tcpTLSCipherSuites"},
			{"Kafka", "bootstrapServers topic groupID topicTranslations kafkaFetchDefaultBytes kafkaMaxMessageBytes " +
				"kafkaChannelBufferSize kafkaMaxProcessingTimeMs kafkaDelayedReadBuffer kafkaRetryInterval"},
			{"Kafka TLS", kafkaTLSKeys},
			{"Delivery and selection", "from eps sendingThreads partitionStartValue"},
			{"Filtering", "deliverFilter " + filterKeys},
			{"Buffers and memory", "memoryLimitBytes memoryHighWatermarkPercent memoryLowWatermarkPercent " +
				"memoryCheckIntervalMs memoryStallStatusIntervalSeconds goMemoryLimitPercent maxEventBytes"},
			{"Recovery", "lostEventGuard lostEventDirectory lostEventDirectoryCompressAfterDays lostEventDirectoryDeleteAfterDays"},
		}
		udpRole = udpauth.RoleSender
		logKeys += " logStatistics lostEvent airgapLostEventMessage airgapLostEventMessageFormat " +
			"memoryHighWatermarkLog memoryLowWatermarkLog lostMessageTruncatedMessage lostMessageTruncatedMessageFormat"
	case "downstream":
		sections = []settingSection{
			{"Identity and source", "id target sourceIdEnabled"},
			{"Transport", "transport nic targetIP targetPort mtu maximumDecompressSize maxNrMessages enableRxqOvfl"},
			{"TCP and TLS", ackKeys + " tcpShutdownTimeoutMs maxTCPConnections tcpTLSCertFile tcpTLSKeyFile " +
				"tcpTLSKeyPasswordFile tcpTLSCAFile tcpTLSClientAuth tcpTLSClientCNRegex tcpTLSAuthMode " +
				"tcpTLSRequireHybridKeyExchange tcpTLSRequireMLDSAPeer tcpTLSAutomaticRotation tcpTLSPinIdleSeconds tcpTLSTrustedKeysDir tcpTLSCipherSuites"},
			{"Kafka", "bootstrapServers clientId topicTranslations rawTopicPrefix rawDefaultPartitions " +
				"batchSize kafkaRetryInterval producerCompression internalTopic"},
			{"Kafka TLS", kafkaTLSKeys},
			{"Buffers and memory", "numWorkers numReceivers channelBufferSize memoryLimitBytes readBufferMultiplier rcvBufSize maxCacheEntries"},
		}
		udpRole = udpauth.RoleReceiver
		logKeys += " logStatistics"
	case "resend":
		sections = []settingSection{
			{"Identity and source", "sourceIdEnabled sourceId id"},
			{"Transport", "nic targetIP targetPort payloadSize compressWhenLengthExceeds"},
			{"Kafka", "bootstrapServers topic groupID topicTranslations"},
			{"Kafka TLS", kafkaTLSKeys},
			{"Delivery and selection", "limit resendFileName from to eps partitionStartValue partitionStopValue"},
			{"Filtering", filterKeys},
		}
		udpRole = udpauth.RoleSender
		logKeys += " logStatistics"
	case "create":
		sections = []settingSection{
			{"Kafka", "bootstrapServers topic groupID"},
			{"Kafka TLS", kafkaTLSKeys},
			{"Delivery and selection", "limit resendFileName"},
		}
	default:
		return nil
	}
	if udpRole != 0 {
		sections = append(sections, settingSection{"UDP security", strings.Join(udpauth.Properties(udpRole), " ")})
	}
	for _, s := range c.Settings {
		if s.Logging {
			logKeys += " " + s.Key
		}
	}
	return append(sections, settingSection{"Logging", logKeys})
}

type groupedSetting struct {
	section string
	setting *Setting
}

func outputSettings(c *Component) ([]groupedSetting, error) {
	sections := outputSections(c)
	if len(sections) == 0 {
		settings := make([]groupedSetting, 0, len(c.Settings))
		for i := range c.Settings {
			settings = append(settings, groupedSetting{setting: &c.Settings[i]})
		}
		return settings, nil
	}
	settings := make([]groupedSetting, 0, len(c.Settings))
	seen := make(map[string]bool, len(c.Settings))
	for _, section := range sections {
		for _, key := range strings.Fields(section.keys) {
			s := c.Setting(key)
			if s == nil || seen[key] {
				return nil, fmt.Errorf("%s: unknown or duplicate setting %s in output section %s", c.Name, key, section.name)
			}
			seen[key] = true
			settings = append(settings, groupedSetting{section.name, s})
		}
	}
	for _, s := range c.Settings {
		if !seen[s.Key] {
			return nil, fmt.Errorf("%s: setting %s has no output section", c.Name, s.Key)
		}
	}
	return settings, nil
}
