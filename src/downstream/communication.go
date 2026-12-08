package downstream

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
)

// Send a message to Kafka or stdout
func sendMessage(messageType uint8, id string, topic string, message []byte) {
	// If topic is "" then the configuration prohibits sending messages
	if topic == "" {
		if Logger.CanLog(logging.DEBUG) {
			Logger.Debugf(logging.Event(logging.EventMessageDeliver,
				logging.Str("airgap.message.id", id),
				logging.Int("airgap.message.size", int64(len(message))),
			), "Not sending message %s since topic name is empty", string(message))
		}
		return
	}
	partition := int32(0)
	// If no id, just create one
	var messageKey string
	if id == "" {
		messageKey = uuid.New().String()
	} else {
		messageKey = id
	}
	if Logger.CanLog(logging.DEBUG) {
		deliver := logging.Event(logging.EventMessageDeliver,
			logging.Str("messaging.destination.name", topic),
			logging.Str("airgap.message.id", messageKey),
			logging.Int("airgap.message.size", int64(len(message))),
		)
		Logger.Debugf(deliver, "id: %s", id)
		// Print the first 40 bytes of the message, add ... if truncated
		preview := string(message)
		var limit = 60
		if len(message) > limit {
			preview = string(message[:limit]) + "..."
		}
		Logger.Debugf(deliver.With(
			logging.Str("airgap.instance.id", config.id),
			logging.Str("airgap.target", config.target),
		), "%s Sending cleartext message to %s: '%s' on topic: %s", config.id, config.target, preview, topic)
	}
	// If this is an error message, prepend a timestamp
	var toSend []byte = message
	if protocol.IsMessageType(messageType, protocol.TYPE_ERROR) || protocol.IsMessageType(messageType, protocol.TYPE_STATUS) {
		toSend = fmt.Appendf(nil, "%s %s %s", protocol.GetTimestamp(), config.id, string(message))
		Logger.Info(logging.Event(logging.EventMessageDeliver,
			logging.Str("messaging.destination.name", topic),
			logging.Str("airgap.message.id", messageKey),
			logging.Str("airgap.instance.id", config.id),
		), string(toSend))
	}

	// Send the data to Kafka
	if config.target == "kafka" {
		if kafka.MemoryPressureActive() {
			if err := kafka.TryWriteToKafka(messageKey, topic, partition, toSend); err != nil {
				Logger.Warnf(logging.Event(logging.EventKafkaProduce).Merge(logging.Err(err)), "Internal message not queued during memory pressure: %v", err)
			}
		} else if err := kafka.WriteToKafka(messageKey, topic, partition, toSend); err != nil {
			Logger.Warnf(logging.Event(logging.EventKafkaProduce).Merge(logging.Err(err)), "Internal message not queued: %v", err)
		}
	} else {
		// send to stdout
		os.Stdout.Write(toSend)
		os.Stdout.Write([]byte("\n"))
	}
}

// producerCompressionCodecs maps the validated producerCompression setting to
// franz-go codecs, always falling back to no compression when the broker does
// not support the preferred codec.
func producerCompressionCodecs(name string) []kgo.CompressionCodec {
	var codec kgo.CompressionCodec
	switch name {
	case "gzip":
		codec = kgo.GzipCompression()
	case "snappy":
		codec = kgo.SnappyCompression()
	case "lz4":
		codec = kgo.Lz4Compression()
	case "zstd":
		codec = kgo.ZstdCompression()
	default:
		return []kgo.CompressionCodec{kgo.NoCompression()}
	}
	return []kgo.CompressionCodec{codec, kgo.NoCompression()}
}

func connectToKafka(ctx context.Context, config TransferConfiguration) error {
	Logger.Infof(logging.Event(logging.EventKafkaConnect,
		logging.Str("server.address", config.bootstrapServers),
		logging.Str("messaging.kafka.client.id", config.clientID),
	), "Connecting to %s\n", config.bootstrapServers)

	if config.certFile != "" || config.keyFile != "" || config.caFile != "" {
		Logger.Info(logging.Event(logging.EventKafkaConnect,
			logging.Str("server.address", config.bootstrapServers),
			logging.Str("file.path", config.certFile),
		), "Using TLS for Kafka")
		_, err := kafka.SetTLSConfigParameters(config.certFile, config.keyFile, config.caFile, config.keyPasswordFile)
		if err != nil {
			Logger.Panicf(logging.Event(logging.EventTLSHandshake,
				logging.Str("file.path", config.certFile),
			).Merge(logging.Err(err)),
				"Error setting TLS config parameters: %v", err)
		}
	}
	opts, err := kafka.FranzClientOptions(config.bootstrapServers, config.clientID)
	if err != nil {
		return err
	}
	requiredAcks := kgo.LeaderAck()
	if config.tcpAck.Enabled() {
		requiredAcks = kgo.AllISRAcks()
	}
	opts = append(opts,
		kgo.RecordPartitioner(kgo.ManualPartitioner()),
		kgo.RequiredAcks(requiredAcks),
		kgo.DisableIdempotentWrite(),
		kgo.MaxProduceRequestsInflightPerBroker(5),
		kgo.RecordRetries(3),
		kgo.RecordDeliveryTimeout(5*time.Second),
		kgo.MaxBufferedRecords(config.batchSize),
		kgo.DialTimeout(30*time.Second),
		kgo.ProducerBatchCompression(producerCompressionCodecs(config.producerCompression)...),
	)
	producer, err := newKafkaProducerWithRetry(ctx, config.bootstrapServers,
		time.Duration(config.kafkaRetryInterval)*time.Millisecond, func() (kafka.Producer, error) {
			client, err := kgo.NewClient(opts...)
			if err != nil {
				return nil, err
			}
			return client, nil
		})
	if err != nil {
		return err
	}
	if config.sourceIDEnabled {
		admin, ok := producer.(sourceTopicClient)
		if !ok {
			producer.Close()
			return fmt.Errorf("Kafka producer does not support source topic administration")
		}
		adapter, ok := kafkaWriter.(*KafkaAdapter)
		if !ok {
			producer.Close()
			return fmt.Errorf("source topic provisioning requires the Kafka adapter")
		}
		adapter.provisioner = newSourceTopicProvisioner(admin, config.rawDefaultPartitions)
	}
	Logger.Infof(logging.Event(logging.EventKafkaConnect,
		logging.Str("server.address", config.bootstrapServers),
		logging.Int("airgap.kafka.batch.size", int64(config.batchSize)),
	), "Connected to Kafka. Creating startup message...\n")
	kafka.SetProducer(producer, config.batchSize, UpdateKafkaStatus)
	return nil
}
