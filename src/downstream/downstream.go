package downstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"sitia.nu/airgap/src/internal/memory"
	"sitia.nu/airgap/src/internal/pinnedtls"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/mtu"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udp"
	"sitia.nu/airgap/src/version"
)

// Global state
var Logger = logging.Logger
var cache = protocol.CreateMessageCache()
var receivedEvents int64
var sentEvents int64
var totalReceived int64
var totalSent int64
var timeStart int64
var config TransferConfiguration
var BuildNumber string
var kafkaWriter KafkaWriter

// lastKeyExchangeNano records the Unix nanosecond of the most recently processed
// KEY_EXCHANGE message. Used to rate-limit RSA decryption: any attacker who can
// reach the downstream port could otherwise flood TYPE_KEY_EXCHANGE packets and
// pin a CPU core with repeated RSA-OAEP decrypt calls.
var lastKeyExchangeNano int64

// Transport status tracking
var transportStatusMu sync.Mutex
var transportStatus string = "running"         // "running" or error message
var previousTransportStatus string = "running" // Track previous status for change detection

// Kafka status tracking
var kafkaStatusMu sync.Mutex
var kafkaStatus string = "running"         // "running" or error message
var previousKafkaStatus string = "running" // Track previous status for change detection

func SetConfig(conf TransferConfiguration) {
	config = conf
	cache.SetLimits(conf.maxCacheEntries, uint16(conf.maxNrMessages))
}

func translateTopic(input string) string {
	if len(config.topicTranslations) == 0 {
		return input
	}
	if output, ok := config.translations[input]; ok {
		return output
	}
	return input
}

func validTopicComponent(value string, allowUnderscore bool) bool {
	if value == "" || value == "." || value == ".." {
		return false
	}
	for _, c := range value {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '.' || (allowUnderscore && c == '_')) {
			return false
		}
	}
	return true
}

func sourceRoute(parts []string, prefix string) (string, int32, error) {
	if len(parts) != 4 || !validTopicComponent(prefix, true) ||
		!validTopicComponent(parts[0], false) || !validTopicComponent(parts[1], false) {
		return "", 0, fmt.Errorf("invalid source identity")
	}
	partition, err := strconv.ParseInt(parts[2], 10, 32)
	if err != nil || partition < 0 {
		return "", 0, fmt.Errorf("invalid source partition %q", parts[2])
	}
	offset, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || offset < 0 {
		return "", 0, fmt.Errorf("invalid source offset %q", parts[3])
	}
	topic := prefix + "-" + parts[0] + "-" + parts[1]
	if len(topic) > 249 {
		return "", 0, fmt.Errorf("source raw topic exceeds Kafka's 249-byte limit")
	}
	return topic, int32(partition), nil
}

// UpdateKafkaStatus updates the Kafka connection status and logs changes
func UpdateKafkaStatus(newStatus string) {
	kafkaStatusMu.Lock()
	if kafkaStatus != newStatus {
		previousKafkaStatus = kafkaStatus
		kafkaStatus = newStatus
		if newStatus == "running" {
			Logger.InfoT(logging.Event(logging.EventKafkaConnectionRestored,
				logging.Str("airgap.kafka.status", newStatus),
			), "Kafka status restored to running (was: {airgap.kafka.status.previous})",
				logging.Str("airgap.kafka.status.previous", previousKafkaStatus))
		} else {
			Logger.ErrorT(logging.Event(logging.EventKafkaConnect,
				logging.Failure(),
			), "Kafka status changed to error: {airgap.kafka.status} (was: {airgap.kafka.status.previous})",
				logging.Str("airgap.kafka.status", newStatus),
				logging.Str("airgap.kafka.status.previous", previousKafkaStatus))
		}
	}
	kafkaStatusMu.Unlock()
}

// RunDownstream runs the downstream process
func RunDownstream(transportReceiver TransportReceiver, stopChan <-chan struct{}, shutdownBudget ...func() context.Context) {
	var workers sync.WaitGroup
	defer workers.Wait()
	timeStart = time.Now().Unix()

	if config.mtu == 0 {
		mtuValue, err := mtu.GetMTU(config.nic, fmt.Sprintf("%s:%d", config.targetIP, config.targetPort))
		if err != nil {
			Logger.Fatal(logging.Event(logging.EventConfigInvalid,
				logging.Str("airgap.config.setting", "mtu"),
				logging.Str("airgap.network.interface", config.nic),
			).Merge(logging.Err(err)), err)
		}
		config.mtu = uint16(mtuValue)
	}

	if config.logStatistics > 0 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			logStatistics(stopChan, transportReceiver)
		}()
	}

	Logger.Infof(logging.Event(logging.EventAppStart,
		logging.Str("airgap.build.number", BuildNumber),
	), "Downstream version: %s, build number: %s", version.GitVersion, BuildNumber)
	sendMessage(protocol.TYPE_STATUS, "", config.topic,
		fmt.Appendf(nil, "Downstream starting %s server on port %d", config.transport, config.targetPort))

	// Setup transport receiver
	transportReceiver.Setup(
		config.mtu,
		config.udpWorkers(),
		config.channelBufferSize,
		config.readBufferMultiplier,
		config.enableRxqOvfl,
	)
	listen := func() {
		transportReceiver.Listen(
			config.targetIP,
			config.targetPort,
			config.rcvBufSize,
			handleUdpMessage,
			config.mtu,
			stopChan,
		)
	}
	if config.transport == "tcp" {
		// TCP Listen installs the listener and launches its connection handlers.
		listen()
	} else {
		workers.Add(1)
		go func() {
			defer workers.Done()
			listen()
		}()
	}
	// Wait for stop signal
	<-stopChan
	if config.transport == "tcp" {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(config.tcpShutdownTimeoutMs)*time.Millisecond)
		defer cancel()
		if len(shutdownBudget) > 0 {
			ctx = shutdownBudget[0]()
		}
		var err error
		if receiver, ok := transportReceiver.(interface{ Shutdown(context.Context) error }); ok {
			err = receiver.Shutdown(ctx)
		} else {
			err = transportReceiver.Close()
		}
		if err != nil {
			Logger.Errorf(logging.Event(logging.EventTCPClose,
				logging.Failure(),
				logging.ErrorType(err),
			), "TCP receiver shutdown incomplete: %v", err)
		}
		return
	}

	// Give a small timeout to flush remaining messages
	time.Sleep(2 * time.Second)
}
func handleUdpMessage(msg []byte) {
	if r := udpAuthReceiver.Load(); r != nil {
		handleAuthenticatedUDP(r, msg)
		return
	}
	if pinnedtls.IsRotationFrame(msg) {
		Logger.Error(logging.Event(logging.EventTLSPinRotate,
			logging.Failure(),
			logging.Str("error.type", "rotation.unsupported.transport"),
			logging.Str("network.transport", config.transport),
		), "Pinned rotation rejected on non-control transport")
		return
	}
	messageType, messageID, payload, err := protocol.ParseMessage(msg, cache)
	if err != nil {
		Logger.Errorf(logging.Event(logging.EventProtocolDecode,
			logging.Int("airgap.message.size", int64(len(msg))),
		).Merge(logging.Err(err)), "Failed to parse message: %v", err)
		// Update transport status on parse errors
		transportStatusMu.Lock()
		newStatus := fmt.Sprintf("parse error: %v", err)
		if transportStatus != newStatus {
			previousTransportStatus = transportStatus
			transportStatus = newStatus
			Logger.Errorf(logging.Event(logging.EventProtocolDecode,
				logging.Failure(),
				logging.Str("airgap.transport.status", newStatus),
				logging.Str("airgap.transport.status.previous", previousTransportStatus),
			), "Transport status changed to error: %s (was: %s)", newStatus, previousTransportStatus)
		}
		transportStatusMu.Unlock()
		return
	}
	handleDecodedMessage(messageType, messageID, payload, kafkaWriter)
}

func handleDecodedMessage(messageType uint8, messageID string, payload []byte, writer KafkaWriter) {
	var err error
	// Message received successfully - restore running status if it was in error
	transportStatusMu.Lock()
	if transportStatus != "running" {
		previousTransportStatus = transportStatus
		transportStatus = "running"
		Logger.Infof(logging.Event(logging.EventTransportConnectionRestored,
			logging.Str("airgap.transport.status", transportStatus),
			logging.Str("airgap.transport.status.previous", previousTransportStatus),
		), "Transport status restored to running (was: %s)", previousTransportStatus)
	}
	transportStatusMu.Unlock()

	topic, partitionStr, _, err := protocol.ParseMessageId(messageID)
	partition := 0
	parts := strings.Split(messageID, "_")
	isData := protocol.IsMessageType(messageType, protocol.TYPE_CLEARTEXT) ||
		protocol.IsMessageType(messageType, protocol.TYPE_MESSAGE)
	if config.sourceIDEnabled && isData && len(parts) == 4 {
		var sourcePartition int32
		topic, sourcePartition, err = sourceRoute(parts, config.rawTopicPrefix)
		if err != nil {
			Logger.Errorf(logging.Event(logging.EventProtocolDecode, logging.Failure(),
				logging.Str("airgap.message.id", messageID)).Merge(logging.Err(err)), "Invalid source identity: %v", err)
			return
		}
		partition = int(sourcePartition)
	} else {
		if err != nil {
			topic = config.topic
			partitionStr = "0"
		}
		topic = translateTopic(topic)
		partition, _ = strconv.Atoi(partitionStr)
	}

	switch {
	case protocol.IsMessageType(messageType, protocol.TYPE_CLEARTEXT):
		msgAttrs := logging.Event(logging.EventMessageDeliver,
			logging.Str("airgap.message.id", messageID),
			logging.Str("messaging.destination.name", topic),
			logging.Decimal("messaging.destination.partition.id", int64(partition)),
		)
		if protocol.IsMessageType(messageType, protocol.TYPE_COMPRESSED_GZIP) {
			if Logger.CanLog(logging.DEBUG) {
				Logger.Debugf(msgAttrs.With(logging.Int("airgap.message.size", int64(len(payload)))),
					"Gzip, payload length %d", len(payload))
			}
			payload, err = protocol.DecompressGzip(payload, config.maximumDecompressSize)
			if err != nil {
				Logger.Errorf(msgAttrs.Merge(logging.Err(err)), "Decompress error: %v", err)
				sendMessage(protocol.TYPE_ERROR, messageID, config.topic, []byte(err.Error()))
				return
			}
			if Logger.CanLog(logging.DEBUG) {
				Logger.Debugf(msgAttrs.With(logging.Int("airgap.message.size", int64(len(payload)))),
					"unzipped, payload length %d", len(payload))
			}
		}
		if partition < 0 || partition > 2147483647 {
			Logger.Fatalf(msgAttrs.With(logging.Failure()),
				"Partition out of int32 range: %d", partition)
			os.Exit(1)
		}
		if len(payload) == 0 {
			Logger.Debugf(msgAttrs.With(logging.Int("airgap.message.size", 0)),
				"Writing empty payload for messageID=%s to topic=%s partition=%d, messageType=%d", messageID, topic, partition, messageType)
		}
		atomic.AddInt64(&receivedEvents, 1)
		atomic.AddInt64(&totalReceived, 1)
		if err := writer.Write(messageID, topic, int32(partition), payload); err != nil {
			if !errors.Is(err, kafka.ErrMemoryPressure) && !errors.Is(err, kafka.ErrDispatcherUnavailable) && !errors.Is(err, errSourceTopicUnavailable) {
				Logger.Errorf(msgAttrs.Merge(logging.Err(err)), "Cannot queue event for delivery: %v", err)
			}
			return
		}
		atomic.AddInt64(&sentEvents, 1)
		atomic.AddInt64(&totalSent, 1)

	case protocol.IsMessageType(messageType, protocol.TYPE_MESSAGE):
		msgAttrs := logging.Event(logging.EventCryptoDecrypt,
			logging.Str("airgap.message.id", messageID),
			logging.Str("messaging.destination.name", topic),
			logging.Decimal("messaging.destination.partition.id", int64(partition)),
		)
		decrypted, err := protocol.Decrypt(payload, config.key)
		if err != nil {
			Logger.Errorf(msgAttrs.Merge(logging.Err(err)), "Decrypt error: %v", err)
			sendMessage(protocol.TYPE_ERROR, messageID, config.topic, []byte(err.Error()))
			return
		}
		if protocol.IsMessageType(messageType, protocol.TYPE_COMPRESSED_GZIP) {
			decrypted, err = protocol.DecompressGzip(decrypted, config.maximumDecompressSize)
			if err != nil {
				Logger.Errorf(msgAttrs.Merge(logging.Err(err)), "Decompress after decrypt error: %v", err)
				sendMessage(protocol.TYPE_ERROR, messageID, config.topic, []byte(err.Error()))
				return
			}
		}
		if partition < 0 || partition > 2147483647 {
			Logger.Fatalf(msgAttrs.With(logging.Failure()),
				"Partition out of int32 range: %d", partition)
			os.Exit(1)
		}
		if len(decrypted) == 0 {
			Logger.Debugf(msgAttrs.With(logging.Int("airgap.message.size", 0)),
				"Writing empty decrypted payload for messageID=%s to topic=%s partition=%d", messageID, topic, partition)
		}
		atomic.AddInt64(&receivedEvents, 1)
		atomic.AddInt64(&totalReceived, 1)
		if err := writer.Write(messageID, topic, int32(partition), decrypted); err != nil {
			if !errors.Is(err, kafka.ErrMemoryPressure) && !errors.Is(err, kafka.ErrDispatcherUnavailable) && !errors.Is(err, errSourceTopicUnavailable) {
				Logger.Errorf(msgAttrs.Merge(logging.Err(err)), "Cannot queue event for delivery: %v", err)
			}
			return
		}
		atomic.AddInt64(&sentEvents, 1)
		atomic.AddInt64(&totalSent, 1)

	case protocol.IsMessageType(messageType, protocol.TYPE_KEY_EXCHANGE):
		now := time.Now().UnixNano()
		last := atomic.LoadInt64(&lastKeyExchangeNano)
		minInterval := int64(config.keyExchangeMinIntervalSecs) * int64(time.Second)
		if minInterval > 0 && now-last < minInterval {
			Logger.Warnf(logging.Event(logging.EventCryptoKeyLoad,
				logging.Failure(),
				logging.Str("error.type", "rate.limited"),
				logging.Int("airgap.crypto.key.exchange.min.interval.seconds", int64(config.keyExchangeMinIntervalSecs)),
			), "KEY_EXCHANGE rate limit: dropping duplicate key exchange request (< %ds since last)", config.keyExchangeMinIntervalSecs)
			return
		}
		atomic.StoreInt64(&lastKeyExchangeNano, now)
		keyFile := readNewKey(payload)
		sendMessage(protocol.TYPE_STATUS, "", config.topic, []byte("Updating symmetric key with: "+keyFile))

	case protocol.IsMessageType(messageType, protocol.TYPE_ERROR):
		sendMessage(protocol.TYPE_ERROR, messageID, config.topic, payload)

	case protocol.IsMessageType(messageType, protocol.TYPE_MULTIPART):
		return

	default:
		sendMessage(protocol.TYPE_MESSAGE, "", config.topic, payload)
	}
}

// logStatistics logs periodic stats about received/sent messages
func logStatistics(stopChan <-chan struct{}, receiver TransportReceiver) {
	interval := time.Duration(config.logStatistics) * time.Second
	Logger.Infof(logging.Event(logging.EventStatsReport,
		logging.Int("airgap.stats.interval.seconds", int64(config.logStatistics)),
	), "Starting statistics logger with interval %v", interval)
	for {
		select {
		case <-stopChan:
			return
		case <-time.After(interval):
			recv := atomic.SwapInt64(&receivedEvents, 0)
			sent := atomic.SwapInt64(&sentEvents, 0)

			// Get current transport and Kafka status
			transportStatusMu.Lock()
			transportStatus := transportStatus
			transportStatusMu.Unlock()

			kafkaStatusMu.Lock()
			kafkaStatus := kafkaStatus
			kafkaStatusMu.Unlock()

			// Get SO_RXQ_OVFL drop counts if enabled
			var rxqOvflDrops, rxqOvflDropsTotal uint64
			if config.enableRxqOvfl {
				rxqOvflDrops = udp.RxqOvflDrops.Swap(0)
				rxqOvflDropsTotal = udp.RxqOvflDropsTotal.Load()
			}

			stats := map[string]any{
				"id":                                   config.id,
				"time":                                 time.Now().Unix(),
				"time_start":                           timeStart,
				"interval":                             config.logStatistics,
				"received":                             recv,
				"sent":                                 sent,
				"eps":                                  recv / int64(config.logStatistics),
				"total_received":                       atomic.LoadInt64(&totalReceived),
				"total_sent":                           atomic.LoadInt64(&totalSent),
				"transport_status":                     transportStatus,
				"kafka_status":                         kafkaStatus,
				"cache_entries":                        cache.GetCacheSize(),
				"memory_pressure_active":               kafka.MemoryPressureActive(),
				"memory_pressure_dropped_events_total": kafka.MemoryPressureDrops(),
			}

			// Only include SO_RXQ_OVFL stats if enabled
			if config.enableRxqOvfl {
				stats["SO_RXQ_OVFL"] = rxqOvflDrops
				stats["SO_RXQ_OVFL_TOTAL"] = rxqOvflDropsTotal
			}
			udpAuthStats(stats)
			if config.transport == "udp" {
				stats["udp_read_batches_total"] = udp.ReadBatchesTotal.Load()
				stats["udp_read_datagrams_total"] = udp.ReadDatagramsTotal.Load()
				stats["udp_queue_batches_high_water"] = udp.QueueBatchesHighWater.Load()
				if shedder, ok := receiver.(memoryShedder); ok {
					stats["memory_pressure_dropped_datagrams_total"] = shedder.MemoryDrops()
				}
			}

			if Logger.CanLog(logging.INFO) {
				b, _ := json.Marshal(stats)
				Logger.Info(logging.Event(logging.EventStatsReport,
					logging.Str("airgap.instance.id", config.id),
					logging.Int("airgap.stats.interval.seconds", int64(config.logStatistics)),
					logging.Int("airgap.message.count", recv),
					logging.Int("airgap.message.sent", sent),
					logging.Int("airgap.stats.eps", recv/int64(config.logStatistics)),
					logging.Int("airgap.message.total.received", atomic.LoadInt64(&totalReceived)),
					logging.Int("airgap.message.total.sent", atomic.LoadInt64(&totalSent)),
					logging.Str("airgap.transport.status", transportStatus),
					logging.Str("airgap.kafka.status", kafkaStatus),
					logging.Int("airgap.cache.entries", int64(cache.GetCacheSize())),
				), "STATISTICS: "+string(b))

			}
		}
	}
}

// Main launches the downstream application
func Main(build string) {
	if len(os.Args) > 1 && os.Args[1] == "--calibrate" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := calibrateHelper(ctx, os.Args[2:], os.Stderr)
		stop()
		if err != nil {
			fmt.Fprintln(os.Stderr, "downstream --calibrate:", err)
			os.Exit(1)
		}
		return
	}
	if handled, err := pinnedtls.GenerateCommand(os.Args[1:], "server", os.Stdout); handled {
		if err != nil {
			Logger.Fatal(logging.Event(logging.EventTLSPinVerify).Merge(logging.Err(err)), err)
		}
		return
	}
	BuildNumber = build
	Logger.Infof(logging.Event(logging.EventAppStart), "Downstream version: %s starting up...", version.GitVersion)
	Logger.Infof(logging.Event(logging.EventAppStart,
		logging.Str("airgap.build.number", BuildNumber),
	), "Build number: %s", BuildNumber)

	var fileName string
	var overrideArgs []string
	// Parse command line: first non-dashed argument is the property file, --key=value args are overrides.
	for _, arg := range os.Args[1:] {
		if strings.HasPrefix(arg, "--") {
			overrideArgs = append(overrideArgs, arg)
		} else if fileName == "" {
			fileName = arg
		} else {
			Logger.Fatal(logging.Event(logging.EventConfigInvalid,
				logging.Failure(),
				logging.Str("airgap.config.setting", "propertyFile"),
				logging.Str("airgap.config.value", arg),
			), "Too many non-dashed command line parameters. Only one property file allowed.")
		}
	}

	configuration := defaultConfiguration()
	configuration, err := readConfiguration(fileName, configuration)
	if err != nil {
		Logger.Fatalf(logging.Event(logging.EventConfigLoad,
			logging.Str("file.path", fileName),
		).Merge(logging.Err(err)), "Failed to read configuration: %v", err)
	}
	configuration = overrideConfiguration(configuration)
	configuration = parseCommandLineOverrides(overrideArgs, configuration)
	resolved := configuration
	if configuration.tcpTLSAuthMode == "pinned" {
		if err := pinnedtls.ValidateReloadFile(fileName); err != nil {
			Logger.Fatal(logging.Event(logging.EventConfigInvalid,
				logging.Str("file.path", fileName),
				logging.Str("airgap.config.setting", "tcpTLSAuthMode"),
				logging.Str("airgap.config.value", configuration.tcpTLSAuthMode),
			).Merge(logging.Err(err)), err)
		}
	}
	configuration = checkConfiguration(configuration)
	config = configuration

	if config.logFileName != "" {
		Logger.Infof(logging.Event(logging.EventAppStart,
			logging.Int("process.pid", int64(os.Getpid())),
		), "pid:%d", os.Getpid())
		Logger.Info(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "logFileName"),
			logging.Str("file.path", config.logFileName),
		), "Configuring log to: "+config.logFileName)
		Logger.Infof(logging.Event(logging.EventAppStart,
			logging.Str("airgap.build.number", BuildNumber),
		), "Downstream version: %s, build number: %s", version.GitVersion, BuildNumber)
		Logger.Info(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "logFileName"),
			logging.Str("file.path", config.logFileName),
		), "Log to file started up")
	}

	// Log config after any log file is attached so the values reach the file.
	logConfiguration(config)
	Logger.Info(logging.Event(logging.EventConfigApplied), "Configuration OK")

	if config.mtu == 0 {
		mtuValue, err := mtu.GetMTU(config.nic, fmt.Sprintf("%s:%d", config.targetIP, config.targetPort))
		if err != nil {
			Logger.Fatal(logging.Event(logging.EventConfigInvalid,
				logging.Str("airgap.config.setting", "mtu"),
				logging.Str("airgap.network.interface", config.nic),
			).Merge(logging.Err(err)), err)
		}
		config.mtu = uint16(mtuValue)
	}

	if config.logStatistics > 0 {
		// stats logger will use stopChan below
	}

	// Setup adapters
	var receiver TransportReceiver
	switch config.transport {
	case "tcp":
		Logger.Info(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "transport"),
			logging.Str("airgap.config.value", "tcp"),
		), "Using TCP receiver adapter")
		receiver = NewTCPAdapter(config)
	default:
		Logger.Info(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "transport"),
			logging.Str("airgap.config.value", "udp"),
		), "Using UDP receiver adapter")
		receiver = NewUDPAdapter(config)
	}
	shutdownRequested := false
	defer func() {
		receiver.Close()
		if shutdownRequested {
			config.WarnProductionConfiguration("shutdown")
		}
	}()

	// Register shutdown before Kafka startup, which may wait for a local broker.
	startupCtx, stopStartup := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopStartup()
	hup := make(chan os.Signal, 1)
	sigterm := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	signal.Notify(sigterm, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(hup)
	defer signal.Stop(sigterm)

	monitorCtx, stopMonitor := context.WithCancel(context.Background())
	monitorDone := make(chan struct{})
	var shedder memoryShedder
	if udpReceiver, ok := receiver.(*UDPAdapter); ok {
		shedder = udpReceiver
	}
	monitor := &memoryMonitor{sampler: memory.NewSampler(config.memoryLimitBytes, false), receiver: shedder, config: config}
	go func() {
		defer close(monitorDone)
		monitor.run(monitorCtx)
	}()
	defer func() {
		stopMonitor()
		<-monitorDone
		if monitor.shedding {
			kafka.SetMemoryPressure(false)
		}
	}()

	switch config.target {
	case "cmd":
		Logger.Info(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "target"),
			logging.Str("airgap.config.value", "cmd"),
		), "Using command line Kafka adapter")
		kafkaWriter = NewCmdAdapter()
	case "null":
		Logger.Info(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "target"),
			logging.Str("airgap.config.value", "null"),
		), "Using null adapter for performance testing")
		kafkaWriter = NewNullAdapter()
	default:
		Logger.Info(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "target"),
			logging.Str("airgap.config.value", config.target),
		), "Using Kafka adapter")
		kafkaWriter = NewKafkaAdapter()
		kafka.StopBackgroundThread()
		if err := connectToKafka(startupCtx, config); err != nil {
			if startupCtx.Err() != nil {
				Logger.Info(logging.Event(logging.EventAppShutdown), "Kafka startup canceled by shutdown signal")
				return
			}
			Logger.Fatalf(logging.Event(logging.EventKafkaConnect,
				logging.Str("server.address", config.bootstrapServers),
			).Merge(logging.Err(err)), "Error creating producer: %v", err)
			return
		}
		kafka.StartBackgroundThread()
		defer kafka.StopBackgroundThread()
	}

	if err := startUDPAuth(config); err != nil {
		Logger.Fatal(logging.Event(logging.EventConfigInvalid,
			logging.Str("airgap.config.setting", "udpAuthEnabled"),
		).Merge(logging.Err(err)), err)
	}
	defer stopUDPAuth()
	stopChan := make(chan struct{})
	done := make(chan struct{})
	var shutdownContext context.Context
	finish := func() {
		shutdownRequested = true
		if config.transport == "tcp" {
			ctx, cancel := context.WithTimeout(context.Background(), time.Duration(config.tcpShutdownTimeoutMs)*time.Millisecond)
			defer cancel()
			shutdownContext = ctx
			stopAbort := context.AfterFunc(ctx, kafka.AbortProducer)
			defer stopAbort()
			close(stopChan)
			<-done
			if ctx.Err() == nil {
				sendMessage(protocol.TYPE_STATUS, "", config.topic,
					fmt.Appendf(nil, "Downstream %s terminating by signal...", config.id))
			}
			if config.target == "kafka" {
				if err := kafka.CloseProducerContext(ctx); err != nil {
					Logger.Errorf(logging.Event(logging.EventAppShutdown, logging.Failure()).Merge(logging.Err(err)),
						"Kafka shutdown incomplete: %v", err)
				}
			}
			return
		}
		sendMessage(protocol.TYPE_STATUS, "", config.topic,
			fmt.Appendf(nil, "Downstream %s terminating by signal...", config.id))
		close(stopChan)
		<-done
		receiver.Close()
		kafka.FlushCache()
		kafka.StopBackgroundThread()
		if config.target == "kafka" {
			kafka.CloseProducer()
		}
	}

	go func() {
		RunDownstream(receiver, stopChan, func() context.Context { return shutdownContext })
		close(done)
	}()

	for {
		select {
		case <-sigterm:
			Logger.Infof(logging.Event(logging.EventAppShutdown,
				logging.Str("airgap.shutdown.reason", "SIGTERM"),
				logging.Str("airgap.instance.id", config.id),
			), "Received SIGTERM, shutting down")
			finish()
			return
		case <-hup:
			hupAttrs := logging.Event(logging.EventAppReload,
				logging.Str("airgap.shutdown.reason", "SIGHUP"),
				logging.Str("file.path", config.logFileName),
			)
			Logger.Infof(hupAttrs, "SIGHUP received: reopening logs with name %s and reloading TLS certificates", config.logFileName)
			if config.logFileName != "" {
				Logger.Infof(hupAttrs, "Reopening logs for logrotate. New name: %s", config.logFileName)
				if err := Logger.SetLogFile(config.logFileName); err != nil {
					Logger.Errorf(hupAttrs.Merge(logging.Err(err)), "Failed reopening log file: %v", err)
				}
			}
			if fileName != "" {
				rotation, err := Logger.ReloadSigningCertificate(fileName)
				if err != nil {
					Logger.Errorf(logging.Event(
						logging.EventLogSigningCertificateRotate,
						logging.Failure(),
						logging.Str("file.path", fileName),
						logging.ErrorType(err),
					), "Log-signing certificate reload failed: %v", err)
				} else if rotation.Authenticated {
					sendMessage(protocol.TYPE_STATUS, "", config.topic, rotation.Status)
				}
			}
			sighupUDPAuth(config)
			if tcpAdapter, ok := receiver.(*TCPAdapter); ok {
				var err error
				if tcpAdapter.pinned {
					err = reloadPinnedConfiguration(fileName, overrideArgs, &resolved, tcpAdapter)
				} else {
					err = tcpAdapter.ReloadTLSCert()
				}
				if err != nil {
					Logger.Errorf(logging.Event(logging.EventTLSCertReload,
						logging.Str("file.path", fileName),
					).Merge(logging.Err(err)), "TLS certificate reload failed: %v", err)
				}
			}
			Logger.Info(hupAttrs, "SIGHUP handling completed")
		case <-done:
			Logger.Info(logging.Event(logging.EventAppStop,
				logging.Str("airgap.instance.id", config.id),
			), "RunDownstream finished, exiting")
			finish()
			return
		}
	}
}
