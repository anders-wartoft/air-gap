package nu.sitia.airgap.streams;

import nu.sitia.airgap.logging.Attrs;
import nu.sitia.airgap.logging.Events;
import nu.sitia.airgap.logging.Log;

// File: PartitionDedupApp.java
// Build with Kafka Streams 3.9+ and Java 17+
//
// What this does
//  - Consumes from RAW_TOPICS where key = UDP offset (Long) and value = bytes (payload)
//  - Uses a per-partition state store to drop duplicates by UDP offset
//  - Invokes your gap detector (you plug in the implementation) to emit missing ranges
//  - Uses Kafka's key partitioning for CLEAN_TOPIC and GAP_TOPIC
//  - State is persisted in Kafka changelog topics (one state store per partition task)
//
// How to scale
//  - Run N identical app instances (same application.id), set num.stream.threads=1 per instance
//  - Kafka Streams will assign one input partition per active task/instance
//  - Configure num.standby.replicas >= 1 for warm failover of state
//
// Notes
//  - Exactly-once processing (EoS v2) is enabled in the sample config
//  - If you want topic compaction for CLEAN_TOPIC, configure that topic in Kafka (cleanup.policy=compact)
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

import org.apache.kafka.common.serialization.Serdes;
import org.apache.kafka.clients.admin.Admin;
import org.apache.kafka.clients.admin.AdminClientConfig;
import org.apache.kafka.clients.admin.AlterConfigOp;
import org.apache.kafka.clients.admin.ConfigEntry;
import org.apache.kafka.clients.admin.NewTopic;
import org.apache.kafka.clients.admin.NewPartitions;
import org.apache.kafka.common.config.ConfigResource;
import org.apache.kafka.common.config.TopicConfig;
import org.apache.kafka.common.errors.RetriableException;
import org.apache.kafka.common.errors.TopicExistsException;
import org.apache.kafka.common.errors.UnknownTopicOrPartitionException;
import org.apache.kafka.clients.consumer.ConsumerConfig;
import org.apache.kafka.streams.KafkaStreams;
import org.apache.kafka.streams.StreamsBuilder;
import org.apache.kafka.streams.StreamsConfig;
import org.apache.kafka.streams.Topology;
import org.apache.kafka.streams.errors.MissingSourceTopicException;
import org.apache.kafka.streams.errors.StreamsUncaughtExceptionHandler;
import org.apache.kafka.streams.kstream.Consumed;
import org.apache.kafka.streams.kstream.KStream;
import org.apache.kafka.streams.kstream.Named;
import org.apache.kafka.streams.state.KeyValueStore;
import org.apache.kafka.streams.state.StoreBuilder;
import org.apache.kafka.streams.state.Stores;
import org.apache.kafka.streams.state.KeyValueBytesStoreSupplier;
import org.apache.kafka.streams.processor.api.Record;
import org.apache.kafka.streams.processor.Cancellable;

import nu.sitia.airgap.gapdetector.GapDetector;
import nu.sitia.airgap.gapdetector.GapDetectorStore;

import java.time.Duration;
import java.net.InetAddress;
import java.net.URI;
import java.util.ArrayList;
import java.util.Collection;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Properties;
import java.util.UUID;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executors;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ThreadLocalRandom;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.io.InputStream;
import java.util.jar.Manifest;
import java.util.jar.Attributes;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.concurrent.atomic.AtomicReference;

import com.fasterxml.jackson.databind.ObjectMapper;
import org.roaringbitmap.RoaringBitmap;

public class PartitionDedupApp {
    private static final String APP_VERSION;
    private static final String BUILD_NUMBER;
    static {
        String ver = "unknown";
        String build = "unknown";
        try (InputStream is = PartitionDedupApp.class.getResourceAsStream("/META-INF/MANIFEST.MF")) {
            if (is != null) {
                Manifest mf = new Manifest(is);
                Attributes attrs = mf.getMainAttributes();
                String v = attrs.getValue("Implementation-Version");
                String b = attrs.getValue("Build-Number");
                if (v != null) ver = v;
                if (b != null) build = b;
            }
        } catch (Exception e) {
            // ignore; defaults remain "unknown"
        }
        APP_VERSION = ver;
        BUILD_NUMBER = build;
    }

    // Configurable window size and max windows for GapDetector
    public static final long WINDOW_SIZE = Long.parseLong(System.getenv().getOrDefault("WINDOW_SIZE", "5000000"));
    public static final int MAX_WINDOWS = Integer.parseInt(System.getenv().getOrDefault("MAX_WINDOWS", "5200"));

    // Track partitions currently assigned to this instance for the raw topic
    private static final java.util.Set<Integer> assignedRawPartitions = java.util.Collections
            .synchronizedSet(new java.util.HashSet<>());

    // SLF4J logger for this class
    static {
        // Keep Log4j alive until our shutdown hook has emitted its final warnings.
        System.setProperty("log4j.shutdownHookEnabled", "false");
    }

    private static final Logger LOG = LoggerFactory.getLogger(PartitionDedupApp.class);
    private static final String RUN_ID = UUID.randomUUID().toString().substring(0, 8);
    // Support multiple input topics for Merge/Fan-in pattern
    public static final String RAW_TOPICS = System.getenv().getOrDefault("RAW_TOPICS", "transfer");
    public static final String RAW_TOPIC_PREFIX = System.getenv().getOrDefault("RAW_TOPIC_PREFIX", "raw");
    public static final boolean SOURCE_ID_ENABLED = sourceIdEnabled(System.getenv().getOrDefault("SOURCE_ID_ENABLED", "false"));
    private static final boolean RAW_TOPIC_DISCOVERY = rawTopicDiscoveryEnabled(RAW_TOPICS);
    public static final String CLEAN_TOPIC = System.getenv().getOrDefault("CLEAN_TOPIC", "dedup"); // deduped output
                                                                                                   // topic

    static boolean sourceIdEnabled(String value) {
        if ("true".equalsIgnoreCase(value)) return true;
        if ("false".equalsIgnoreCase(value)) return false;
        throw new IllegalArgumentException("SOURCE_ID_ENABLED must be true or false");
    }

    static boolean rawTopicDiscoveryEnabled(String value) {
        if (!value.contains("*")) return false;
        if (!value.trim().matches("[A-Za-z0-9._-]+\\*")) {
            throw new IllegalArgumentException(
                    "RAW_TOPICS must be an explicit topic list or one literal prefix followed by '*'; "
                    + "mixed lists and wildcard patterns are not supported");
        }
        return true;
    }
    public static final String GAP_TOPIC = System.getenv().getOrDefault("GAP_TOPIC", "gaps"); // gap notifications topic
    public static final String BOOTSTRAP_SERVERS = System.getenv().getOrDefault("BOOTSTRAP_SERVERS",
            "kafka-downstream.sitia.nu:9092");
    public static final String STATE_DIR_CONFIG = System.getenv().getOrDefault("STATE_DIR_CONFIG",
            "/tmp/var/lib/kafka-streams/state");
    public static final String APPLICATION_ID = System.getenv().getOrDefault("APPLICATION_ID", "dedup-gap-app");
    public static final String INSTANCE_ID = System.getenv().getOrDefault("INSTANCE_ID", "");
    // Allow commit interval to be set via env var (default 5 seconds)
    public static final long COMMIT_INTERVAL_MS = Long
            .parseLong(System.getenv().getOrDefault("COMMIT_INTERVAL_MS", "5000"));

    // public static final String STORE_SEEN = "seen-offsets-store"; // key: Long
    // offset, value: byte (marker)
    public static final String STORE_GAP = "gap-tracker-store"; // gap detector needs its own state
    public static final String GAP_EMIT_INTERVAL_SEC = System.getenv().getOrDefault("GAP_EMIT_INTERVAL_SEC", "60");

    // Retained for configuration/JMX compatibility; state now updates per record.
    public static final long PERSIST_INTERVAL_MS = Long
            .parseLong(System.getenv().getOrDefault("PERSIST_INTERVAL_MS", "5000"));

        // If true, terminate the process on terminal Kafka Streams failures.
        public static final boolean FAIL_FAST = Boolean
            .parseBoolean(System.getenv().getOrDefault("FAIL_FAST", "false"));
        public static final long FAIL_FAST_STARTUP_TIMEOUT_MS = Long
            .parseLong(System.getenv().getOrDefault("FAIL_FAST_STARTUP_TIMEOUT_MS", "30000"));
        public static final long FAIL_FAST_CHECK_INTERVAL_MS = Long
            .parseLong(System.getenv().getOrDefault("FAIL_FAST_CHECK_INTERVAL_MS", "10000"));
        public static final long FAIL_FAST_CHECK_TIMEOUT_MS = Long
            .parseLong(System.getenv().getOrDefault("FAIL_FAST_CHECK_TIMEOUT_MS", "5000"));
        public static final long RETRY_BACKOFF_MS = Long
            .parseLong(System.getenv().getOrDefault("RETRY_BACKOFF_MS", "5000"));
        public static final long RETRY_BACKOFF_MAX_MS = Long
            .parseLong(System.getenv().getOrDefault("RETRY_BACKOFF_MAX_MS", "60000"));
        public static final int RETRY_BACKOFF_JITTER_PCT = Integer
            .parseInt(System.getenv().getOrDefault("RETRY_BACKOFF_JITTER_PCT", "20"));

    // Add environment variable for missing event reporting interval
    public static final long MISSING_REPORT_INTERVAL_SEC = Long
            .parseLong(System.getenv().getOrDefault("MISSING_REPORT_INTERVAL_SEC", "60"));

    public static final int NUM_STANDBY_REPLICAS = Integer
            .parseInt(System.getenv().getOrDefault("NUM_STANDBY_REPLICAS", "1"));

    /**
     * JMX MBean interface for exposing the Properties (props) variable
     */
    public interface PropsMBean {
        String getAllProperties();
    }

    /**
     * Implementation of the PropsMBean
     */
    public static class Props implements PropsMBean {
        private final Properties props;

        public Props(Properties props) {
            this.props = props;
        }

        @Override
        public String getAllProperties() {
            StringBuilder sb = new StringBuilder();
            for (String name : props.stringPropertyNames()) {
                sb.append(name).append("=").append(props.getProperty(name)).append("\n");
            }
            return sb.toString();
        }
    }

    /**
     * JMX MBean interface for PartitionDedupApp configuration
     */
    interface PartitionDedupAppConfigMBean {
        long getWindowSize();

        int getMaxWindows();

        String getRawTopics();

        String getCleanTopic();

        String getGapTopic();

        String getBootstrapServers();

        String getStateDirConfig();

        String getApplicationId();

        int getNumStreamThreads();

        int getNumStandbyReplicas();

        int getCommitIntervalMs();

        String getProcessingGuarantee();
    }

    /**
     * Implementation of the config MBean
     */
    static class PartitionDedupAppConfig implements PartitionDedupAppConfigMBean {
        public long getWindowSize() {
            return WINDOW_SIZE;
        }

        public int getMaxWindows() {
            return MAX_WINDOWS;
        }

        private final Properties props;

        PartitionDedupAppConfig(Properties props) {
            this.props = props;
        }

        public String getRawTopics() {
            return RAW_TOPICS;
        }

        public String getCleanTopic() {
            return CLEAN_TOPIC;
        }

        public String getGapTopic() {
            return GAP_TOPIC;
        }

        public String getBootstrapServers() {
            return BOOTSTRAP_SERVERS;
        }

        public String getStateDirConfig() {
            return STATE_DIR_CONFIG;
        }

        public String getApplicationId() {
            return props.getProperty(StreamsConfig.APPLICATION_ID_CONFIG, "dedup-gap-app");
        }

        public int getNumStreamThreads() {
            return Integer.parseInt(props.getProperty(StreamsConfig.NUM_STREAM_THREADS_CONFIG, "1"));
        }

        public int getNumStandbyReplicas() {
            return Integer.parseInt(props.getProperty(StreamsConfig.NUM_STANDBY_REPLICAS_CONFIG, "1"));
        }

        public int getCommitIntervalMs() {
            return Integer.parseInt(props.getProperty(StreamsConfig.COMMIT_INTERVAL_MS_CONFIG, "60000"));
        }

        public String getProcessingGuarantee() {
            return props.getProperty(StreamsConfig.PROCESSING_GUARANTEE_CONFIG, "exactly_once_v2");
        }

        public int getGapEmitIntervalSec() {
            return Integer.parseInt(GAP_EMIT_INTERVAL_SEC);
        }

        public long getPersistIntervalMs() {
            return PERSIST_INTERVAL_MS;
        }
    }

    /**
     * JMX MBean interface for GapDetector statistics
     */
    public interface GapDetectorStatsMBean {
        int getNumGapDetectors();

        String[] getGapDetectorKeys();

        String getGapDetectorWindows(String key);
    }

    /**
     * Implementation of the MBean for JMX
     */
    public static class GapDetectorStats implements GapDetectorStatsMBean {
        private final Map<String, GapDetector> gapDetectors;

        public GapDetectorStats(Map<String, GapDetector> gapDetectors) {
            this.gapDetectors = gapDetectors;
        }

        @Override
        public int getNumGapDetectors() {
            return gapDetectors.size();
        }

        @Override
        public String[] getGapDetectorKeys() {
            return gapDetectors.keySet().toArray(new String[0]);
        }

        @Override
        public String getGapDetectorWindows(String key) {
            GapDetector gd = gapDetectors.get(key);
            if (gd == null)
                return "Not found";
            StringBuilder sb = new StringBuilder();
            for (Map<String, Number> win : gd.listWindows()) {
                sb.append(win.toString()).append("\n");
            }
            return sb.toString();
        }
    }

    private static Attrs configAttrs(String setting, Object value) {
        return Attrs.event(Events.CONFIG_APPLIED)
                .with("airgap.config.setting", setting)
                .with("airgap.config.value", String.valueOf(value));
    }

    public static void main(String[] args) {
        System.out.println("Starting PartitionDedupApp " + APP_VERSION + " build " + BUILD_NUMBER + " ... runId=" + RUN_ID);
        Properties props = new Properties();
        props.put(StreamsConfig.APPLICATION_ID_CONFIG, APPLICATION_ID);
        props.put(StreamsConfig.BOOTSTRAP_SERVERS_CONFIG, BOOTSTRAP_SERVERS);
        props.put(StreamsConfig.DEFAULT_KEY_SERDE_CLASS_CONFIG, Serdes.String().getClass());
        props.put(StreamsConfig.DEFAULT_VALUE_SERDE_CLASS_CONFIG, Serdes.ByteArray().getClass());

        // One stream thread per instance so each instance maps cleanly to a partition
        // task
        props.put(StreamsConfig.NUM_STREAM_THREADS_CONFIG, 1);

        // Enable exactly-once to avoid double-emits on retried commits
        props.put(StreamsConfig.PROCESSING_GUARANTEE_CONFIG, StreamsConfig.EXACTLY_ONCE_V2);

        // Faster, cooperative rebalances (minimize disruption)
        // props.put(StreamsConfig.UPGRADE_FROM_CONFIG, null); // ensure not upgrading
        // legacy
        props.put(StreamsConfig.STATE_DIR_CONFIG, STATE_DIR_CONFIG);

        // Warm standby replicas for faster failover of state (tune as desired)
        props.put(StreamsConfig.NUM_STANDBY_REPLICAS_CONFIG, NUM_STANDBY_REPLICAS);

        // Controls transactional commits, including output, input offsets and dedup state.
        props.put(StreamsConfig.COMMIT_INTERVAL_MS_CONFIG, COMMIT_INTERVAL_MS);

        // Allow Kafka client security/tls/sasl configuration via environment variables.
        // Any environment variable starting with KAFKA_ will be converted to a Kafka
        // property
        // by lowercasing the name and replacing '_' with '.'. Example:
        // KAFKA_SECURITY_PROTOCOL=SSL -> security.protocol=SSL
        // KAFKA_SASL_MECHANISM=PLAIN -> sasl.mechanism=PLAIN
        // KAFKA_SASL_JAAS_CONFIG=org.apache.kafka.common.security.plain.PlainLoginModule
        // required ...
        // KAFKA_SSL_TRUSTSTORE_LOCATION=/etc/kafka/client.truststore.jks ->
        // ssl.truststore.location=...
        for (Map.Entry<String, String> e : System.getenv().entrySet()) {
            String k = e.getKey();
            if (k.startsWith("KAFKA_")) {
                String propName = k.substring("KAFKA_".length()).toLowerCase().replace('_', '.');
                String propVal = e.getValue();
                props.put(propName, propVal);
                // Redact values for any keys that contain PASSWORD (case-insensitive) when
                // logging
                String displayVal = propVal;
                if (k.toUpperCase().contains("PASSWORD") || propName.toUpperCase().contains("PASSWORD")) {
                    displayVal = "********";
                }
                Log.debug(LOG, configAttrs(propName, displayVal)
                        .with("airgap.config.source", k), "Injected Kafka property from env {} -> {}={}", k, propName, displayVal);
            }
        }
        HybridSslEngineFactory.configurePolicy(props, System.getenv("AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE"),
                System.getenv("AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER"),
                System.getenv("AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY"));
        configureStaticMembership(props, INSTANCE_ID);

        validateRuntimeConfiguration();
        props.setProperty("WINDOW_SIZE", Long.toString(WINDOW_SIZE));
        props.setProperty("MAX_WINDOWS", Integer.toString(MAX_WINDOWS));

        Log.info(LOG, Attrs.event(Events.APP_START)
                .with("airgap.build.number", BUILD_NUMBER)
                .with("airgap.run.id", RUN_ID),
                "Starting PartitionDedupApp {} build {} ... runId={}", APP_VERSION, BUILD_NUMBER, RUN_ID);

        Log.info(LOG, configAttrs("bootstrapServers", BOOTSTRAP_SERVERS), "BOOTSTRAP_SERVERS={}", BOOTSTRAP_SERVERS);
        Log.info(LOG, configAttrs("rawTopics", RAW_TOPICS),
                "RAW_TOPICS={}, discovery={}, RAW_TOPIC_PREFIX={}", RAW_TOPICS, RAW_TOPIC_DISCOVERY, RAW_TOPIC_PREFIX);
        Log.info(LOG, configAttrs("cleanTopic", CLEAN_TOPIC), "CLEAN_TOPIC={}", CLEAN_TOPIC);
        Log.info(LOG, configAttrs("gapTopic", GAP_TOPIC), "GAP_TOPIC={}", GAP_TOPIC);
        Log.info(LOG, configAttrs("stateDir", STATE_DIR_CONFIG), "STATE_DIR_CONFIG={}", STATE_DIR_CONFIG);
        Log.info(LOG, configAttrs("windowSize", WINDOW_SIZE), "WINDOW_SIZE={}", WINDOW_SIZE);
        Log.info(LOG, configAttrs("maxWindows", MAX_WINDOWS), "MAX_WINDOWS={}", MAX_WINDOWS);
        Log.info(LOG, configAttrs("gapEmitIntervalSec", GAP_EMIT_INTERVAL_SEC), "GAP_EMIT_INTERVAL_SEC={}", GAP_EMIT_INTERVAL_SEC);
        Log.info(LOG, configAttrs("missingReportIntervalSec", MISSING_REPORT_INTERVAL_SEC), "MISSING_REPORT_INTERVAL_SEC={}", MISSING_REPORT_INTERVAL_SEC);
        Log.info(LOG, configAttrs("persistIntervalMs", PERSIST_INTERVAL_MS),
                "PERSIST_INTERVAL_MS={} (deprecated; dedup state updates per record)", PERSIST_INTERVAL_MS);
        Log.info(LOG, configAttrs("failFast", FAIL_FAST), "FAIL_FAST={}", FAIL_FAST);
        Log.info(LOG, configAttrs("failFastStartupTimeoutMs", FAIL_FAST_STARTUP_TIMEOUT_MS), "FAIL_FAST_STARTUP_TIMEOUT_MS={}", FAIL_FAST_STARTUP_TIMEOUT_MS);
        Log.info(LOG, configAttrs("failFastCheckIntervalMs", FAIL_FAST_CHECK_INTERVAL_MS), "FAIL_FAST_CHECK_INTERVAL_MS={}", FAIL_FAST_CHECK_INTERVAL_MS);
        Log.info(LOG, configAttrs("failFastCheckTimeoutMs", FAIL_FAST_CHECK_TIMEOUT_MS), "FAIL_FAST_CHECK_TIMEOUT_MS={}", FAIL_FAST_CHECK_TIMEOUT_MS);
        Log.info(LOG, configAttrs("retryBackoffMs", RETRY_BACKOFF_MS), "RETRY_BACKOFF_MS={}", RETRY_BACKOFF_MS);
        Log.info(LOG, configAttrs("retryBackoffMaxMs", RETRY_BACKOFF_MAX_MS), "RETRY_BACKOFF_MAX_MS={}", RETRY_BACKOFF_MAX_MS);
        Log.info(LOG, configAttrs("retryBackoffJitterPct", RETRY_BACKOFF_JITTER_PCT), "RETRY_BACKOFF_JITTER_PCT={}", RETRY_BACKOFF_JITTER_PCT);
        Log.info(LOG, configAttrs("applicationId", props.get(StreamsConfig.APPLICATION_ID_CONFIG)), "Application ID: {}", props.get(StreamsConfig.APPLICATION_ID_CONFIG));
        Log.info(LOG, configAttrs("groupInstanceId", props.getOrDefault(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG, "<dynamic>")), "Group Instance ID: {}", props.getOrDefault(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG, "<dynamic>"));
        Log.info(LOG, configAttrs("numStreamThreads", props.get(StreamsConfig.NUM_STREAM_THREADS_CONFIG)), "Num Stream Threads: {}", props.get(StreamsConfig.NUM_STREAM_THREADS_CONFIG));
        Log.info(LOG, configAttrs("numStandbyReplicas", props.get(StreamsConfig.NUM_STANDBY_REPLICAS_CONFIG)), "Num Standby Replicas: {} (min instances needed: {})", props.get(StreamsConfig.NUM_STANDBY_REPLICAS_CONFIG), (NUM_STANDBY_REPLICAS + 1) + " × partitions");
        Log.info(LOG, configAttrs("processingGuarantee", props.get(StreamsConfig.PROCESSING_GUARANTEE_CONFIG)), "Processing Guarantee: {}", props.get(StreamsConfig.PROCESSING_GUARANTEE_CONFIG));
        Log.info(LOG, configAttrs("commitIntervalMs", props.get(StreamsConfig.COMMIT_INTERVAL_MS_CONFIG)), "Commit Interval (ms): {}", props.get(StreamsConfig.COMMIT_INTERVAL_MS_CONFIG));
        Log.info(LOG, configAttrs("stateDir", props.get(StreamsConfig.STATE_DIR_CONFIG)), "State Dir: {}", props.get(StreamsConfig.STATE_DIR_CONFIG));
        Log.info(LOG, Attrs.event(Events.CONFIG_APPLIED)
                .with("airgap.run.id", RUN_ID)
                .with("messaging.kafka.topics.count", RAW_TOPICS.split(",").length)
                .with("airgap.fail_fast.enabled", FAIL_FAST)
                .with("airgap.connectivity.monitor", FAIL_FAST ? "enabled" : "disabled")
                .with("messaging.kafka.security.protocol", resolveKafkaSecurityMode(props)),
                "Startup capability summary: runId={}, topicsCount={}, failFast={}, connectivityMonitor={}, kafkaSecurity={}",
            RUN_ID,
            RAW_TOPICS.split(",").length,
            FAIL_FAST,
            FAIL_FAST ? "enabled" : "disabled",
            resolveKafkaSecurityMode(props));

        // Register DynamicMBean for exposing each property as a JMX attribute
        JmxSupport.registerPropsMBean(props, RAW_TOPICS, CLEAN_TOPIC, GAP_TOPIC, APPLICATION_ID, assignedRawPartitions,
                WINDOW_SIZE, MAX_WINDOWS);

        AtomicBoolean terminateRequested = new AtomicBoolean(false);
        AtomicReference<KafkaStreams> currentStreamsRef = new AtomicReference<>();
        AtomicInteger processExitCode = new AtomicInteger(0);
        AtomicBoolean shutdownWarningsEmitted = new AtomicBoolean(false);
        AtomicBoolean jvmShutdown = new AtomicBoolean(false);
        CountDownLatch lifecycleFinished = new CountDownLatch(1);
        Thread mainThread = Thread.currentThread();

        Thread shutdownHook = new Thread(() -> {
            jvmShutdown.set(true);
            terminateRequested.set(true);
            mainThread.interrupt();
            KafkaStreams currentStreams = currentStreamsRef.get();
            if (currentStreams != null) {
                try {
                    currentStreams.close(Duration.ofSeconds(10));
                } catch (Exception e) {
                    Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT), "Error while closing Kafka Streams in JVM shutdown hook", e);
                }
            }
            try {
                lifecycleFinished.await();
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT), "Interrupted waiting for dedup lifecycle cleanup", e);
            }
            if (shutdownWarningsEmitted.compareAndSet(false, true)) {
                warnProductionConfiguration(props, "shutdown");
            }
            org.apache.logging.log4j.LogManager.shutdown();
        }, "streams-shutdown-hook");

        try {
            Runtime.getRuntime().addShutdownHook(shutdownHook);
            warnProductionConfiguration(props, "startup");

            int restartAttempt = 0;
            while (!terminateRequested.get()) {
                restartAttempt++;

                if (!FAIL_FAST && !RAW_TOPIC_DISCOVERY) {
                    List<String> missingSourceTopics = getMissingSourceTopics(props);
                    if (!missingSourceTopics.isEmpty()) {
                        long retryDelayMs = applyJitter(Math.max(0L, RETRY_BACKOFF_MS));
                        Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).failure(), "Source topics missing: {}. Delaying startup and retrying in {} ms",
                                missingSourceTopics,
                                retryDelayMs);
                        try {
                            Thread.sleep(retryDelayMs);
                        } catch (InterruptedException e) {
                            Thread.currentThread().interrupt();
                            terminateRequested.set(true);
                            break;
                        }
                        continue;
                    }
                }

                final int discoveryPartitions = RAW_TOPIC_DISCOVERY ? ensureDiscoveryChangelogPartitions(props) : 0;
                if ((RAW_TOPIC_DISCOVERY && discoveryPartitions == 0)
                        || !ensureGapTopicCompaction(props) || !ensureChangelogCompaction(props)) {
                    try {
                        Thread.sleep(applyJitter(Math.max(1L, RETRY_BACKOFF_MS)));
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        terminateRequested.set(true);
                        break;
                    }
                    continue;
                }

                Topology topology = buildTopology();
                KafkaStreams streams = new KafkaStreams(topology, props);
                currentStreamsRef.set(streams);

                CountDownLatch shutdownLatch = new CountDownLatch(1);
                CountDownLatch runningLatch = new CountDownLatch(1);
                AtomicBoolean shuttingDown = new AtomicBoolean(false);
                AtomicInteger exitCode = new AtomicInteger(0);
                AtomicInteger retryAttempt = new AtomicInteger(0);
                AtomicInteger knownDiscoveryPartitions = new AtomicInteger(discoveryPartitions);
                ScheduledExecutorService failFastScheduler = null;

                Log.info(LOG, Attrs.event(Events.KAFKA_REBALANCE), "Starting KafkaStreams instance (runId={}, attempt={}, FAIL_FAST={})", RUN_ID, restartAttempt,
                    FAIL_FAST);

                try {
                    streams.setStateListener((newState, oldState) -> {
                        Log.debug(LOG, Attrs.event(Events.KAFKA_REBALANCE), "Kafka Streams state transition: {} -> {}", oldState, newState);

                        if (newState == KafkaStreams.State.RUNNING) {
                            runningLatch.countDown();
                            retryAttempt.set(0);
                            Log.info(LOG, Attrs.event(Events.KAFKA_CONNECT), "Kafka Streams reached RUNNING (runId={})", RUN_ID);
                        }

                        if (newState == KafkaStreams.State.ERROR && FAIL_FAST) {
                            initiateShutdown("Kafka Streams entered ERROR state", streams, shutdownLatch, shuttingDown,
                                    exitCode, 1);
                        }

                        if (newState == KafkaStreams.State.NOT_RUNNING) {
                            shutdownLatch.countDown();
                        }
                    });

                    streams.setUncaughtExceptionHandler(exception -> {
                        Log.error(LOG, Attrs.event(Events.KAFKA_CONNECT), "Uncaught Streams exception", exception);
                        if (RAW_TOPIC_DISCOVERY) {
                            int partitions = ensureDiscoveryChangelogPartitions(props);
                            if (partitions > 0 && partitions > knownDiscoveryPartitions.getAndSet(partitions)) {
                                Log.warn(LOG, Attrs.event(Events.KAFKA_REBALANCE),
                                        "Raw partition count grew; changelog expansion verified, replacing stream thread");
                                return StreamsUncaughtExceptionHandler.StreamThreadExceptionResponse.REPLACE_THREAD;
                            }
                        }
                        if (FAIL_FAST) {
                            initiateShutdown("Uncaught Streams exception", streams, shutdownLatch, shuttingDown,
                                    exitCode, 1);
                            return StreamsUncaughtExceptionHandler.StreamThreadExceptionResponse.SHUTDOWN_CLIENT;
                        }

                        if (exception instanceof MissingSourceTopicException) {
                            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT),
                                    "Source topics are not available yet (or Kafka metadata is temporarily unavailable). "
                                            + "Retrying stream thread with backoff because FAIL_FAST=false");
                        } else {
                            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT), "Retrying stream thread with backoff because FAIL_FAST=false");
                        }

                        int attempt = retryAttempt.incrementAndGet();
                        long backoffNoJitter = calculateBackoffNoJitter(attempt);
                        long backoffWithJitter = applyJitter(backoffNoJitter);

                        Log.info(LOG, Attrs.event(Events.KAFKA_CONNECT), "Retry attempt={} sleeping {} ms (base={} ms, max={} ms, jitter={}%)",
                                attempt,
                                backoffWithJitter,
                                backoffNoJitter,
                                RETRY_BACKOFF_MAX_MS,
                                RETRY_BACKOFF_JITTER_PCT);

                        try {
                            Thread.sleep(backoffWithJitter);
                        } catch (InterruptedException interruptedException) {
                            Thread.currentThread().interrupt();
                            Log.warn(LOG, Attrs.event(Events.KAFKA_REBALANCE), "Retry backoff interrupted; replacing stream thread immediately");
                        }

                        return StreamsUncaughtExceptionHandler.StreamThreadExceptionResponse.REPLACE_THREAD;
                    });

                    streams.start();
                    Log.info(LOG, Attrs.event(Events.APP_READY)
                            .with("airgap.run.id", RUN_ID)
                            .with("airgap.fail_fast.enabled", FAIL_FAST),
                            "PartitionDedupApp started (runId={}, FAIL_FAST={})", RUN_ID, FAIL_FAST);

                    if (FAIL_FAST) {
                        boolean started = awaitRunningOrShutdown(runningLatch, shutdownLatch, shuttingDown,
                                FAIL_FAST_STARTUP_TIMEOUT_MS);
                        if (started) {
                            failFastScheduler = startFailFastConnectivityMonitor(props, shuttingDown);
                        }
                    }

                    if (!shuttingDown.get()) {
                        Collection<org.apache.kafka.streams.StreamsMetadata> storeMetadata = streams
                                .streamsMetadataForStore(STORE_GAP);
                        Log.debug(LOG, Attrs.event(Events.STATE_STORE)
                                .with("db.system", "kafka_streams")
                                .with("db.namespace", STORE_GAP), "All metadata for store {}: {}", STORE_GAP, storeMetadata);
                    }

                    shutdownLatch.await();
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    terminateRequested.set(true);
                    initiateShutdown("Main thread interrupted", streams, shutdownLatch, shuttingDown, exitCode, 1);
                } catch (Exception e) {
                    Log.error(LOG, Attrs.event(Events.KAFKA_CONNECT), "KafkaStreams lifecycle error", e);
                    if (FAIL_FAST) {
                        terminateRequested.set(true);
                        initiateShutdown("FAIL_FAST lifecycle error", streams, shutdownLatch, shuttingDown, exitCode,
                                1);
                    } else {
                        initiateShutdown("Lifecycle error with FAIL_FAST=false; restarting", streams, shutdownLatch,
                                shuttingDown, exitCode, 0);
                    }
                } finally {
                    if (failFastScheduler != null) {
                        stopMonitor(failFastScheduler);
                    }
                    shuttingDown.set(true);
                    boolean interrupted = Thread.interrupted();
                    try {
                        streams.close();
                    } catch (Exception closeError) {
                        Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT), "Error while closing Kafka Streams in finally block", closeError);
                    } finally {
                        if (interrupted) {
                            Thread.currentThread().interrupt();
                        }
                    }
                    currentStreamsRef.compareAndSet(streams, null);
                }

                if (exitCode.get() != 0) {
                    processExitCode.compareAndSet(0, exitCode.get());
                    terminateRequested.set(true);
                }

                if (terminateRequested.get()) {
                    break;
                }

                if (FAIL_FAST) {
                    Log.info(LOG, Attrs.event(Events.KAFKA_CONNECT), "FAIL_FAST=true and KafkaStreams stopped; terminating process");
                    break;
                }

                long restartDelayMs = applyJitter(Math.max(0L, RETRY_BACKOFF_MS));
                Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).failure(), "KafkaStreams reached NOT_RUNNING; restarting in {} ms (runId={}, attempt={})",
                        restartDelayMs,
                    RUN_ID,
                        restartAttempt);
                try {
                    Thread.sleep(restartDelayMs);
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    terminateRequested.set(true);
                    break;
                }
            }
        } finally {
            try {
                Runtime.getRuntime().removeShutdownHook(shutdownHook);
            } catch (IllegalStateException ignored) {
                // JVM is already shutting down
            } catch (Exception removeHookError) {
                Log.debug(LOG, Attrs.event(Events.APP_SHUTDOWN), "Failed to remove shutdown hook", removeHookError);
            }

            lifecycleFinished.countDown();
            if (!jvmShutdown.get() && shutdownWarningsEmitted.compareAndSet(false, true)) {
                warnProductionConfiguration(props, "shutdown");
                org.apache.logging.log4j.LogManager.shutdown();
            }
            if (!jvmShutdown.get() && processExitCode.get() != 0) {
                System.exit(processExitCode.get());
            }
        }
    }

    static void stopMonitor(ScheduledExecutorService scheduler) {
        scheduler.shutdownNow();
        boolean interrupted = Thread.interrupted();
        try {
            while (!scheduler.isTerminated()) {
                try {
                    scheduler.awaitTermination(1, TimeUnit.SECONDS);
                } catch (InterruptedException e) {
                    interrupted = true;
                }
            }
        } finally {
            if (interrupted) {
                Thread.currentThread().interrupt();
            }
        }
    }

    static void warnProductionConfiguration(Properties effective, String phase) {
        long windowSize = Long.parseLong(effective.getProperty("WINDOW_SIZE"));
        int maxWindows = Integer.parseInt(effective.getProperty("MAX_WINDOWS"));
        String capacity = java.math.BigInteger.valueOf(windowSize)
                .multiply(java.math.BigInteger.valueOf(maxWindows)).toString();
        if (windowSize < 1000) {
            productionWarning(phase, "WINDOW_SIZE", Long.toString(windowSize),
                    "Small windows roll quickly; retained capacity " + capacity
                    + " offsets per partition may let late events bypass deduplication.");
        }
        if (maxWindows < 500) {
            productionWarning(phase, "MAX_WINDOWS", Integer.toString(maxWindows),
                    "Short history retains " + capacity
                    + " offsets per partition; delayed resends may bypass deduplication.");
        }
        String stateDir = effective.getProperty("state.dir", "");
        java.nio.file.Path path = java.nio.file.Paths.get(stateDir).normalize();
        if (path.startsWith("/tmp") || path.startsWith("/var/tmp")) {
            productionWarning(phase, "state.dir", stateDir,
                    "Temporary local state may be removed and require restoration.");
        }
        String standby = String.valueOf(effective.getOrDefault("num.standby.replicas", "0"));
        if (Integer.parseInt(standby) == 0) {
            productionWarning(phase, "num.standby.replicas", standby,
                    "No warm standby state is available for failover.");
        }
        String security = effective.getProperty("security.protocol", "PLAINTEXT");
        if ("PLAINTEXT".equals(security) || "SASL_PLAINTEXT".equals(security)) {
            productionWarning(phase, "security.protocol", security,
                    "Kafka transport is unencrypted even when SASL authentication is used.");
        }
    }

    private static void productionWarning(String phase, String setting, String value, String risk) {
        org.apache.logging.log4j.core.Logger logger =
                (org.apache.logging.log4j.core.Logger) org.apache.logging.log4j.LogManager.getLogger(PartitionDedupApp.class);
        Log.warn(logger, Attrs.event(Events.CONFIG_PRODUCTION_WARNING)
                .with("airgap.config.phase", phase)
                .with("airgap.config.setting", setting)
                .with("airgap.config.value", value)
                .with("airgap.config.risk", risk),
                "[PRODUCTION-CONFIG] phase=" + phase + " setting=" + setting
                        + " value=" + value + " risk=" + risk);
    }

    private static String resolveKafkaSecurityMode(Properties props) {
        String securityProtocol = props.getProperty("security.protocol", "PLAINTEXT");
        String saslMechanism = props.getProperty("sasl.mechanism");
        if (saslMechanism != null && !saslMechanism.isBlank()) {
            return securityProtocol + "+SASL(" + saslMechanism + ")";
        }
        return securityProtocol;
    }

    private static long calculateBackoffNoJitter(int attempt) {
        int normalizedAttempt = Math.max(1, attempt);
        long baseBackoff = Math.max(0L, RETRY_BACKOFF_MS);
        long maxBackoff = Math.max(baseBackoff, RETRY_BACKOFF_MAX_MS);

        if (normalizedAttempt <= 1) {
            return baseBackoff;
        }

        int exponent = Math.min(normalizedAttempt - 1, 30);
        long multiplier = 1L << exponent;

        if (baseBackoff == 0L) {
            return 0L;
        }

        if (multiplier > Long.MAX_VALUE / baseBackoff) {
            return maxBackoff;
        }

        long candidate = baseBackoff * multiplier;
        return Math.min(maxBackoff, candidate);
    }

    private static long applyJitter(long backoffMs) {
        if (backoffMs <= 0L) {
            return 0L;
        }

        int jitterPct = Math.max(0, RETRY_BACKOFF_JITTER_PCT);
        if (jitterPct == 0) {
            return backoffMs;
        }

        double jitterFraction = jitterPct / 100.0;
        long delta = Math.max(1L, Math.round(backoffMs * jitterFraction));
        long minDelay = Math.max(0L, backoffMs - delta);
        long maxDelay = Math.max(minDelay, backoffMs + delta);

        return ThreadLocalRandom.current().nextLong(minDelay, maxDelay + 1);
    }

    private static void validateRuntimeConfiguration() {
        if (RAW_TOPIC_DISCOVERY) rawTopicPattern();
        validateRuntimeConfigurationValues(
                RETRY_BACKOFF_MS,
                RETRY_BACKOFF_MAX_MS,
                RETRY_BACKOFF_JITTER_PCT,
                FAIL_FAST,
                FAIL_FAST_STARTUP_TIMEOUT_MS,
                FAIL_FAST_CHECK_INTERVAL_MS,
                FAIL_FAST_CHECK_TIMEOUT_MS);
    }

    static void validateRuntimeConfigurationValues(
            long retryBackoffMs,
            long retryBackoffMaxMs,
            int retryBackoffJitterPct,
            boolean failFast,
            long failFastStartupTimeoutMs,
            long failFastCheckIntervalMs,
            long failFastCheckTimeoutMs) {
        if (retryBackoffMs < 0L) {
            throw new IllegalArgumentException("RETRY_BACKOFF_MS must be >= 0");
        }
        if (retryBackoffMaxMs < retryBackoffMs) {
            throw new IllegalArgumentException("RETRY_BACKOFF_MAX_MS must be >= RETRY_BACKOFF_MS");
        }
        if (retryBackoffJitterPct < 0 || retryBackoffJitterPct > 100) {
            throw new IllegalArgumentException("RETRY_BACKOFF_JITTER_PCT must be between 0 and 100");
        }

        if (failFast) {
            if (failFastStartupTimeoutMs <= 0L) {
                throw new IllegalArgumentException("FAIL_FAST_STARTUP_TIMEOUT_MS must be > 0 when FAIL_FAST=true");
            }
            if (failFastCheckIntervalMs <= 0L) {
                throw new IllegalArgumentException("FAIL_FAST_CHECK_INTERVAL_MS must be > 0 when FAIL_FAST=true");
            }
            if (failFastCheckTimeoutMs <= 0L) {
                throw new IllegalArgumentException("FAIL_FAST_CHECK_TIMEOUT_MS must be > 0 when FAIL_FAST=true");
            }
        }
    }

    static void configureStaticMembership(Properties props, String instanceId) {
        if (instanceId == null || instanceId.trim().isEmpty()
                || props.containsKey(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG)) {
            return;
        }
        props.put(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG, instanceId.trim());
    }

    static boolean awaitRunningOrShutdown(CountDownLatch runningLatch, CountDownLatch shutdownLatch,
            AtomicBoolean shuttingDown, long diagnosticIntervalMs) throws InterruptedException {
        while (!shuttingDown.get() && shutdownLatch.getCount() > 0L) {
            if (runningLatch.await(diagnosticIntervalMs, TimeUnit.MILLISECONDS)) {
                return true;
            }
            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT), "Kafka Streams has not reached RUNNING after {} ms; state restoration or rebalancing is still "
                    + "in progress, so startup will continue", diagnosticIntervalMs);
        }
        return runningLatch.getCount() == 0L;
    }

    private static void initiateShutdown(String reason, KafkaStreams streams, CountDownLatch shutdownLatch,
            AtomicBoolean shuttingDown, AtomicInteger exitCode, int newExitCode) {
        if (!shuttingDown.compareAndSet(false, true)) {
            return;
        }

        if (newExitCode != 0) {
            exitCode.compareAndSet(0, newExitCode);
        }

        Log.info(LOG, Attrs.event(Events.APP_SHUTDOWN)
                .with("airgap.shutdown.reason", reason), "Initiating shutdown: {}", reason);
        try {
            streams.close(Duration.ofSeconds(10));
        } catch (Exception e) {
            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT), "Error while closing Kafka Streams during shutdown", e);
        } finally {
            shutdownLatch.countDown();
        }
    }

    private static ScheduledExecutorService startFailFastConnectivityMonitor(Properties streamProps,
            AtomicBoolean shuttingDown) {
        Properties adminProps = createAdminProps(streamProps);
        AtomicInteger probeCounter = new AtomicInteger(0);
        AtomicBoolean connectivityFailure = new AtomicBoolean(false);

        ScheduledExecutorService scheduler = Executors.newSingleThreadScheduledExecutor(r -> {
            Thread t = new Thread(r, "fail-fast-kafka-monitor");
            t.setDaemon(true);
            return t;
        });

        scheduler.scheduleAtFixedRate(() -> {
            if (shuttingDown.get()) {
                return;
            }

            List<String> unresolvedHosts = getUnresolvedBootstrapHosts(streamProps);
            if (!unresolvedHosts.isEmpty()) {
                if (connectivityFailure.compareAndSet(false, true)) {
                    Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECTION_FAILED)
                            .with("server.address", unresolvedHosts.toString())
                            .failure(), "Kafka connectivity degraded: bootstrap DNS resolution failed for hosts {}; "
                            + "Kafka Streams will continue reconnecting", unresolvedHosts);
                } else {
                    Log.debug(LOG, Attrs.event(Events.KAFKA_CONNECT), "Kafka connectivity remains degraded: unresolved bootstrap hosts {}", unresolvedHosts);
                }
                return;
            }

            Admin admin = null;
            try {
                admin = Admin.create(adminProps);
                long start = System.nanoTime();
                admin.describeCluster().nodes().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS);
                int count = probeCounter.incrementAndGet();
                if (connectivityFailure.compareAndSet(true, false)) {
                    Log.info(LOG, Attrs.event(Events.KAFKA_CONNECTION_RESTORED)
                            .with("airgap.run.id", RUN_ID)
                            .with("airgap.probe.count", count), "Kafka connectivity restored (runId={}, probeCount={})", RUN_ID, count);
                }
                if (LOG.isDebugEnabled() && (count == 1 || count % 6 == 0)) {
                    long durationMs = TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - start);
                    Log.debug(LOG, Attrs.event(Events.KAFKA_CONNECT), "FAIL_FAST connectivity probe ok (runId={}, probeCount={}, durationMs={})",
                            RUN_ID,
                            count,
                            durationMs);
                }
            } catch (Exception e) {
                if (connectivityFailure.compareAndSet(false, true)) {
                    Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).exception(e), "Kafka connectivity check failed; Kafka Streams will continue reconnecting", e);
                } else {
                    Log.debug(LOG, Attrs.event(Events.KAFKA_CONNECT), "Kafka connectivity remains degraded", e);
                }
            } finally {
                closeProbeAdmin(admin);
            }
        }, 0, FAIL_FAST_CHECK_INTERVAL_MS, TimeUnit.MILLISECONDS);

        return scheduler;
    }

    private static List<String> getUnresolvedBootstrapHosts(Properties streamProps) {
        String bootstrapServers = streamProps.getProperty(StreamsConfig.BOOTSTRAP_SERVERS_CONFIG, "");
        List<String> unresolvedHosts = new ArrayList<>();

        for (String server : bootstrapServers.split(",")) {
            String trimmed = server.trim();
            if (trimmed.isEmpty()) {
                continue;
            }

            String host = extractHostFromBootstrapServer(trimmed);
            if (host == null || host.isEmpty()) {
                unresolvedHosts.add(trimmed);
                continue;
            }

            try {
                InetAddress.getAllByName(host);
            } catch (Exception e) {
                unresolvedHosts.add(host);
            }
        }

        return unresolvedHosts;
    }

    private static String extractHostFromBootstrapServer(String bootstrapServer) {
        String candidate = bootstrapServer.trim();
        if (candidate.isEmpty()) {
            return "";
        }

        try {
            if (candidate.contains("://")) {
                URI uri = URI.create(candidate);
                return uri.getHost();
            }

            if (candidate.startsWith("[")) {
                int endBracket = candidate.indexOf(']');
                if (endBracket > 1) {
                    return candidate.substring(1, endBracket);
                }
                return candidate;
            }

            int lastColon = candidate.lastIndexOf(':');
            if (lastColon > 0) {
                return candidate.substring(0, lastColon);
            }

            return candidate;
        } catch (Exception e) {
            Log.debug(LOG, Attrs.event(Events.KAFKA_CONNECT), "Unable to parse bootstrap server entry '{}': {}", bootstrapServer, e.getMessage());
            return candidate;
        }
    }

    /**
     * Closes a connectivity probe AdminClient without blocking the monitor thread.
     * An unbounded {@code close()} waits for pending calls to finish, which during a
     * Kafka outage delays the next probe by up to the admin API timeout.
     */
    private static void closeProbeAdmin(Admin admin) {
        if (admin == null) {
            return;
        }

        try {
            admin.close(Duration.ZERO);
        } catch (Exception closeError) {
            Log.debug(LOG, Attrs.event(Events.KAFKA_CONNECT), "Error closing connectivity probe admin client", closeError);
        }
    }

    private static Properties createAdminProps(Properties streamProps) {
        Properties adminProps = new Properties();
        adminProps.put(AdminClientConfig.BOOTSTRAP_SERVERS_CONFIG,
                streamProps.getProperty(StreamsConfig.BOOTSTRAP_SERVERS_CONFIG));

        for (String key : streamProps.stringPropertyNames()) {
            if (key.startsWith("security.") || key.startsWith("ssl.") || key.startsWith("sasl.")) {
                adminProps.put(key, streamProps.getProperty(key));
            }
        }

        // Keep the probe bounded by FAIL_FAST_CHECK_TIMEOUT_MS instead of the admin
        // client defaults (request 30s, API 60s), so an outage is reported promptly.
        String probeTimeout = Long.toString(FAIL_FAST_CHECK_TIMEOUT_MS);
        adminProps.put(AdminClientConfig.REQUEST_TIMEOUT_MS_CONFIG, probeTimeout);
        adminProps.put(AdminClientConfig.DEFAULT_API_TIMEOUT_MS_CONFIG, probeTimeout);

        return adminProps;
    }

    private static List<String> getMissingSourceTopics(Properties streamProps) {
        List<String> configuredTopics = new ArrayList<>();
        for (String topic : RAW_TOPICS.split(",")) {
            String trimmed = topic.trim();
            if (!trimmed.isEmpty()) {
                configuredTopics.add(trimmed);
            }
        }

        if (configuredTopics.isEmpty()) {
            return List.of("<none configured in RAW_TOPICS>");
        }

        Properties adminProps = createAdminProps(streamProps);
        Admin admin = Admin.create(adminProps);
        try {
            java.util.Set<String> existingTopics = admin.listTopics().names()
                    .get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS);

            List<String> missingTopics = new ArrayList<>();
            for (String configuredTopic : configuredTopics) {
                if (!existingTopics.contains(configuredTopic)) {
                    missingTopics.add(configuredTopic);
                }
            }
            return missingTopics;
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT), "Interrupted verifying source topics before startup", e);
            return configuredTopics;
        } catch (Exception e) {
            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).exception(e), "Unable to verify source topics before startup; treating as unavailable and retrying", e);
            return configuredTopics;
        } finally {
            admin.close(Duration.ofSeconds(5));
        }
    }

    static boolean ensureChangelogCompaction(Properties props) {
        String topic = props.getProperty(StreamsConfig.APPLICATION_ID_CONFIG) + "-" + STORE_GAP + "-changelog";
        return ensureTopicCompaction(props, topic, false);
    }

    static boolean ensureGapTopicCompaction(Properties props) {
        return ensureTopicCompaction(props, GAP_TOPIC, true);
    }

    private static boolean ensureTopicCompaction(Properties props, String topic, boolean gapTopic) {
        ConfigResource resource = new ConfigResource(ConfigResource.Type.TOPIC, topic);
        Admin admin = Admin.create(createAdminProps(props));
        try {
            org.apache.kafka.clients.admin.Config config;
            try {
                config = admin.describeConfigs(List.of(resource))
                        .all().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS).get(resource);
            } catch (java.util.concurrent.ExecutionException missing) {
                if (!gapTopic || !(missing.getCause() instanceof UnknownTopicOrPartitionException)) throw missing;
                List<String> sourceTopics = new ArrayList<>();
                if (RAW_TOPIC_DISCOVERY) {
                    java.util.regex.Pattern pattern = rawTopicPattern();
                    for (String source : admin.listTopics().names().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS)) {
                        if (pattern.matcher(source).matches()) sourceTopics.add(source);
                    }
                } else {
                    for (String source : RAW_TOPICS.split(",")) {
                        if (!source.trim().isEmpty()) sourceTopics.add(source.trim());
                    }
                }
                Map<String, org.apache.kafka.clients.admin.TopicDescription> descriptions = sourceTopics.isEmpty()
                        ? Map.of() : admin.describeTopics(sourceTopics).allTopicNames()
                                .get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS);
                int partitions = descriptions.values().stream()
                        .mapToInt(description -> description.partitions().size()).max()
                        .orElse(1);
                try {
                    admin.createTopics(List.of(new NewTopic(topic, partitions, (short) -1)
                            .configs(Map.of(TopicConfig.CLEANUP_POLICY_CONFIG, TopicConfig.CLEANUP_POLICY_COMPACT))))
                            .all().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS);
                    Log.info(LOG, Attrs.event(Events.CONFIG_APPLIED).with("messaging.destination.name", topic),
                            "Created gap topic with cleanup.policy=compact and {} partitions", partitions);
                } catch (java.util.concurrent.ExecutionException e) {
                    // Another instance may have created it. Always verify existing topics too.
                    if (!(e.getCause() instanceof TopicExistsException)) throw e;
                }
                config = admin.describeConfigs(List.of(resource))
                        .all().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS).get(resource);
            }
            String policy = config.get(TopicConfig.CLEANUP_POLICY_CONFIG).value();
            if (!TopicConfig.CLEANUP_POLICY_COMPACT.equals(policy)) {
                Log.warn(LOG, Attrs.event(Events.CONFIG_APPLIED).with("messaging.destination.name", topic),
                        "Repairing {} cleanup.policy from {} to compact before processing; "
                                + "gap snapshots and dedup history require compaction",
                        gapTopic ? "gap topic" : "changelog", policy);
                admin.incrementalAlterConfigs(Map.of(resource, List.of(new AlterConfigOp(
                        new ConfigEntry(TopicConfig.CLEANUP_POLICY_CONFIG, TopicConfig.CLEANUP_POLICY_COMPACT),
                        AlterConfigOp.OpType.SET)))).all().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS);
            }
            return true;
        } catch (java.util.concurrent.ExecutionException e) {
            if (!gapTopic && e.getCause() instanceof UnknownTopicOrPartitionException) {
                // Kafka Streams creates a missing changelog with the explicit compact policy.
                return true;
            }
            if (e.getCause() instanceof RetriableException) {
                Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).exception(e.getCause()),
                        "Cannot verify compaction policy for {} yet; delaying startup until Kafka is available", topic);
                return false;
            }
            throw new IllegalStateException("Cannot verify/repair cleanup.policy=compact for " + topic
                    + "; check DescribeConfigs/AlterConfigs permissions"
                    + (gapTopic ? " and Create permission for a missing gap topic" : ""), e.getCause());
        } catch (java.util.concurrent.TimeoutException e) {
            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).exception(e),
                    "Timed out verifying compaction policy for {}; delaying startup until Kafka is available", topic);
            return false;
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            return false;
        } finally {
            admin.close(Duration.ofSeconds(5));
        }
    }

    private static int ensureDiscoveryChangelogPartitions(Properties props) {
        String topic = props.getProperty(StreamsConfig.APPLICATION_ID_CONFIG) + "-" + STORE_GAP + "-changelog";
        Admin admin = Admin.create(createAdminProps(props));
        try {
            java.util.regex.Pattern pattern = rawTopicPattern();
            List<String> sources = new ArrayList<>();
            for (String name : admin.listTopics().names().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS)) {
                if (pattern.matcher(name).matches()) sources.add(name);
            }
            int required = 1;
            if (!sources.isEmpty()) {
                required = admin.describeTopics(sources).allTopicNames()
                        .get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS).values().stream()
                        .mapToInt(description -> description.partitions().size()).max().orElse(1);
            }
            int actual;
            try {
                actual = admin.describeTopics(List.of(topic)).allTopicNames()
                        .get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS).get(topic).partitions().size();
            } catch (java.util.concurrent.ExecutionException missing) {
                if (!(missing.getCause() instanceof UnknownTopicOrPartitionException)) throw missing;
                try {
                    admin.createTopics(List.of(new NewTopic(topic, required, (short) -1)
                            .configs(Map.of(TopicConfig.CLEANUP_POLICY_CONFIG, TopicConfig.CLEANUP_POLICY_COMPACT))))
                            .all().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS);
                } catch (java.util.concurrent.ExecutionException race) {
                    if (!(race.getCause() instanceof TopicExistsException)) throw race;
                }
                actual = admin.describeTopics(List.of(topic)).allTopicNames()
                        .get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS).get(topic).partitions().size();
            }
            if (actual < required) {
                try {
                    admin.createPartitions(Map.of(topic, NewPartitions.increaseTo(required)))
                            .all().get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS);
                } catch (java.util.concurrent.ExecutionException race) {
                    if (!(race.getCause() instanceof org.apache.kafka.common.errors.InvalidPartitionsException)) throw race;
                }
                actual = admin.describeTopics(List.of(topic)).allTopicNames()
                        .get(FAIL_FAST_CHECK_TIMEOUT_MS, TimeUnit.MILLISECONDS).get(topic).partitions().size();
            }
            if (actual != required) {
                throw new IllegalStateException("Changelog " + topic + " has " + actual
                        + " partitions, but raw topics require " + required
                        + "; do not delete or shrink source topics under an existing application ID");
            }
            return required;
        } catch (java.util.concurrent.ExecutionException e) {
            if (e.getCause() instanceof RetriableException) {
                Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).exception(e.getCause()),
                        "Cannot verify discovery changelog partitions yet");
                return 0;
            }
            throw new IllegalStateException("Cannot provision discovery changelog " + topic
                    + "; check Describe/Create/Alter topic permissions", e.getCause());
        } catch (java.util.concurrent.TimeoutException e) {
            Log.warn(LOG, Attrs.event(Events.KAFKA_CONNECT).exception(e),
                    "Timed out verifying discovery changelog partitions");
            return 0;
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            return 0;
        } finally {
            admin.close(Duration.ofSeconds(5));
        }
    }

    public static Topology buildTopology() {
        StreamsBuilder builder = new StreamsBuilder();

        // Persistent store for our gap detector
        KeyValueBytesStoreSupplier gapSupplier = Stores.persistentKeyValueStore(STORE_GAP);
        StoreBuilder<KeyValueStore<String, byte[]>> gapStoreBuilder = Stores
                .keyValueStoreBuilder(gapSupplier, Serdes.String(), Serdes.ByteArray())
                .withCachingEnabled()
                .withLoggingEnabled(Map.of(TopicConfig.CLEANUP_POLICY_CONFIG, TopicConfig.CLEANUP_POLICY_COMPACT));
        builder.addStateStore(gapStoreBuilder);

        KStream<String, byte[]> mergedSource;
        if (RAW_TOPIC_DISCOVERY) {
            mergedSource = builder.stream(rawTopicPattern(),
                    Consumed.with(Serdes.String(), Serdes.ByteArray())
                            .withOffsetResetPolicy(Topology.AutoOffsetReset.EARLIEST));
        } else {
            List<KStream<String, byte[]>> streams = new ArrayList<>();
            for (String topic : RAW_TOPICS.split(",")) {
                if (!topic.trim().isEmpty()) {
                    streams.add(builder.stream(topic.trim(), Consumed.with(Serdes.String(), Serdes.ByteArray())));
                }
            }
            if (streams.isEmpty()) {
                throw new IllegalArgumentException("No input topics specified in RAW_TOPICS");
            }
            mergedSource = streams.get(0);
            for (int i = 1; i < streams.size(); i++) {
                mergedSource = mergedSource.merge(streams.get(i));
            }
        }

        // Send merged stream to the processor
        mergedSource.process(
                () -> new DedupAndGapProcessor(),
                Named.as("dedup-gap"),
                STORE_GAP);

        Topology topology = builder.build();

        // Explicit sinks
        topology.addSink("deduped-sink", CLEAN_TOPIC,
                Serdes.String().serializer(), Serdes.ByteArray().serializer(), "dedup-gap");
        topology.addSink("gaps-sink", GAP_TOPIC,
                Serdes.String().serializer(), Serdes.ByteArray().serializer(), "dedup-gap");

        return topology;
    }

    private static java.util.regex.Pattern rawTopicPattern() {
        if (!SOURCE_ID_ENABLED) {
            throw new IllegalArgumentException("A RAW_TOPICS wildcard requires SOURCE_ID_ENABLED=true");
        }
        if (!RAW_TOPIC_PREFIX.matches("[A-Za-z0-9._-]+")) {
            throw new IllegalArgumentException("RAW_TOPIC_PREFIX must be a nonempty Kafka topic prefix");
        }
        String selection = RAW_TOPICS.trim();
        String prefix = selection.substring(0, selection.length() - 1);
        if (!prefix.startsWith(RAW_TOPIC_PREFIX + "-")) {
            throw new IllegalArgumentException(
                    "RAW_TOPICS wildcard must stay within the RAW_TOPIC_PREFIX + '-' source namespace");
        }
        return java.util.regex.Pattern.compile("^(?!(?:"
                + java.util.regex.Pattern.quote(CLEAN_TOPIC) + "|" + java.util.regex.Pattern.quote(GAP_TOPIC)
                + ")$)(?!" + java.util.regex.Pattern.quote(APPLICATION_ID + "-") + ")"
                + java.util.regex.Pattern.quote(prefix) + ".*$");
    }

    /**
     * Transformer that performs per-partition dedup via a state store and consults
     * a GapDetector.
     * It forwards unique records to CLEAN_TOPIC and gap signals to GAP_TOPIC
     * as the input record using ProcessorContext.
     */
    public static class DedupAndGapProcessor
            implements org.apache.kafka.streams.processor.api.Processor<String, byte[], String, byte[]> {
        private int partition = -1;
        private static final Logger LOG = LoggerFactory.getLogger(DedupAndGapProcessor.class);
        private final long windowSize;
        private final int maxWindows;
        private final boolean sourceIdsEnabled;
        private final String rawTopicPrefix;

        private org.apache.kafka.streams.processor.api.ProcessorContext<String, byte[]> context;
        private KeyValueStore<String, byte[]> gapStore;
        private GapDetectorStore detectorStore;
        private Map<String, GapDetector> gapDetectors = new HashMap<>();
        // Legacy gap-topic keys ("topic_partition:windowMin") of windows restored from state.
        private final java.util.Set<String> restoredLegacyGapKeys = new java.util.HashSet<>();
        private Cancellable emitSchedule;

        private static final Map<Integer, Long> lastTotalMissing = new java.util.concurrent.ConcurrentHashMap<>();

        private static final Map<Integer, Long> lastReceived = new java.util.concurrent.ConcurrentHashMap<>();
        private static final Map<Integer, Long> lastEmitted = new java.util.concurrent.ConcurrentHashMap<>();
        private static final Map<Integer, Long> totalReceived = new java.util.concurrent.ConcurrentHashMap<>();
        private static final Map<Integer, Long> totalEmitted = new java.util.concurrent.ConcurrentHashMap<>();
        private static final Map<Integer, Long> totalDuplicates = new java.util.concurrent.ConcurrentHashMap<>();
        private static final Map<Integer, Long> totalGapFill = new java.util.concurrent.ConcurrentHashMap<>();
        private static final Map<Integer, Long> totalBelowRange = new java.util.concurrent.ConcurrentHashMap<>();
        private static final Map<Integer, Long> totalNonStandardKeyPassthrough = new java.util.concurrent.ConcurrentHashMap<>();
        // Removed unused reportScheduled field
        // Use the shared ObjectMapper instance for reporting
        private static final ObjectMapper REPORT_MAPPER = new ObjectMapper();

        public DedupAndGapProcessor() {
            this(SOURCE_ID_ENABLED, RAW_TOPIC_PREFIX);
        }

        DedupAndGapProcessor(boolean sourceIdsEnabled, String rawTopicPrefix) {
            this.windowSize = WINDOW_SIZE;
            this.maxWindows = MAX_WINDOWS;
            this.sourceIdsEnabled = sourceIdsEnabled;
            this.rawTopicPrefix = rawTopicPrefix;
            // Register DynamicMBean for gapDetectors
            Log.info(LOG, Attrs.event(Events.STATS_REPORT), "Registering Processor MBean");
            JmxSupport.registerProcessorMBean(this);
        }

        public Map<String, GapDetector> getGapDetectors() {
            return gapDetectors;
        }

        @Override
        @SuppressWarnings("unchecked")
        public void init(org.apache.kafka.streams.processor.api.ProcessorContext<String, byte[]> context) {
            this.context = context;
            this.partition = context.taskId().partition();
            Log.debug(LOG, Attrs.event(Events.KAFKA_REBALANCE)
                    .with("messaging.destination.partition.id", String.valueOf(partition)), "Initializing DedupAndGapProcessor for partition {}", partition);
            assignedRawPartitions.add(partition);
            Log.info(LOG, Attrs.event(Events.KAFKA_REBALANCE)
                    .with("messaging.destination.partition.id", String.valueOf(partition))
                    .with("airgap.run.id", RUN_ID)
                    .with("messaging.kafka.active_partitions.count", assignedRawPartitions.size()),
                    "Task assigned partition {} (runId={}); active partitions now {}",
                    partition,
                    RUN_ID,
                    assignedRawPartitions);

            this.gapStore = (KeyValueStore<String, byte[]>) context.getStateStore(STORE_GAP);

            this.detectorStore = new GapDetectorStore(gapStore);
            try {
                gapDetectors = detectorStore.restore();
            } catch (RuntimeException e) {
                Log.error(LOG, Attrs.event(Events.STATE_STORE).failure(),
                        "Failed to restore dedup state for task {}; refusing to reset history", context.taskId(), e);
                throw e;
            }
            for (Map.Entry<String, GapDetector> entry : gapDetectors.entrySet()) {
                for (GapDetector.Window w : entry.getValue().getWindows()) {
                    restoredLegacyGapKeys.add(entry.getKey() + ":" + w.getMinOffset());
                }
            }
            JmxSupport.registerProcessorMBean(this);

            Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "Emit gap: Started gap detection for partition {}", partition);
            // Emit gaps only for this partition’s detector
            long emitIntervalMs = Long.parseLong(GAP_EMIT_INTERVAL_SEC) * 1000;
            this.emitSchedule = this.context.schedule(
                    java.time.Duration.ofMillis(emitIntervalMs),
                    org.apache.kafka.streams.processor.PunctuationType.WALL_CLOCK_TIME,
                    ts -> emitGapsForPartition(partition));

            // Schedule missing-report once per partition
            context.schedule(
                    java.time.Duration.ofSeconds(MISSING_REPORT_INTERVAL_SEC),
                    org.apache.kafka.streams.processor.PunctuationType.WALL_CLOCK_TIME,
                    ts -> logMissingEventsForThisPartition());
        }

        @Override
        /** Close the processor and release resources */
        public void close() {
            if (emitSchedule != null) {
                emitSchedule.cancel();
                emitSchedule = null;
            }
            if (partition >= 0) {
                assignedRawPartitions.remove(partition);
                Log.info(LOG, Attrs.event(Events.KAFKA_REBALANCE)
                        .with("messaging.destination.partition.id", String.valueOf(partition))
                        .with("airgap.run.id", RUN_ID)
                        .with("messaging.kafka.active_partitions.count", assignedRawPartitions.size()),
                        "Task released partition {} (runId={}); active partitions now {}",
                        partition,
                        RUN_ID,
                        assignedRawPartitions);
            }
        }

        public int getPartition() {
            return this.partition;
        }

        /** Emit gaps for all detectors. */
        private void emitGapsForPartition(int partition) {
            // Count missing messages for this partition
            // For this GapDetector, get current gaps
            Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "[GAP-DEBUG] Partition {}: gapDetectors keys: {}", partition, gapDetectors.keySet());
            int windowsScanned = 0;
            int windowsEmitted = 0;
            long rangesEmitted = 0;
            long missingOffsetsInRanges = 0;
            for (Map.Entry<String, GapDetector> entry : gapDetectors.entrySet()) {
                Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "[GAP-DEBUG] Checking detector key {} for partition {}", entry.getKey(), partition);
                String key = entry.getKey(); // key is topic_partition
                if (!key.endsWith("_" + partition)) {
                    continue; // Skip detectors not for this partition
                }
                // Extract topic from key (always use topic from event key, not RAW_TOPICS)
                int lastUnderscore = key.lastIndexOf('_');
                String topic = (lastUnderscore > 0) ? key.substring(0, lastUnderscore) : key;
                Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "[GAP-DEBUG] Key accepted for partition {}: {} (topic: {})", partition, key, topic);
                GapDetector detector = entry.getValue();
                Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "GapDetector address for key {}: {}", key, System.identityHashCode(detector));
                // Log total missing count for this partition
                Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "Partition {}: Total missing messages detected: {}", partition, detector.getMissingCounts());

                List<GapDetector.Window> windows = detector.getWindows();
                // For all windows, find gaps
                // Sticky empty emission logic: emit empty gaps once when gaps become empty,
                // reset if non-empty
                for (GapDetector.Window window : windows) {
                    windowsScanned++;
                    List<List<Long>> gaps = window.findGapsFiltered(detector.getMinReceived());
                    long windowMin = window.getMinOffset();
                    String gapKey = gapKey(topic, partition, windowMin);
                    if (window.lastEmittedNonEmpty == null)
                        window.lastEmittedNonEmpty = new boolean[] { true };
                    boolean wasNonEmpty = window.lastEmittedNonEmpty[0];
                    if (!gaps.isEmpty() || wasNonEmpty) {
                        try {
                            byte[] payload = gapListToBinaryPayload(windowMin, window.getMaxOffset(), gaps);
                            context.forward(new Record<>(gapKey, payload, System.currentTimeMillis()),
                                    "gaps-sink");
                            Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "Emitted binary gap payload for window {} ({} bytes, {} gap ranges)",
                                    gapKey, payload.length, gaps.size());
                            windowsEmitted++;
                            rangesEmitted += gaps.size();
                            for (List<Long> gap : gaps) {
                                if (gap.size() == 1) {
                                    missingOffsetsInRanges += 1;
                                } else if (gap.size() == 2) {
                                    missingOffsetsInRanges += (gap.get(1) - gap.get(0) + 1);
                                }
                            }
                        } catch (Exception e) {
                            Log.error(LOG, Attrs.event(Events.GAP_DETECTED), "Failed to serialize gaps for window {}", gapKey, e);
                        }
                        // Track whether this window had non-empty gaps: reset to false when gaps
                        // become empty so we don't keep emitting redundant empty-gap messages.
                        window.lastEmittedNonEmpty[0] = !gaps.isEmpty();
                    }
                }
            }
            if (LOG.isDebugEnabled()) {
                Log.debug(LOG, Attrs.event(Events.GAP_DETECTED),
                        "Gap emission cycle summary (partition={}, windowsScanned={}, windowsEmitted={}, rangesEmitted={}, missingOffsetsInRanges={})",
                        partition,
                        windowsScanned,
                        windowsEmitted,
                        rangesEmitted,
                        missingOffsetsInRanges);
            }
        }

        @Override
        public void process(org.apache.kafka.streams.processor.api.Record<String, byte[]> record) {
            String key = record.key();
            byte[] value = record.value();
            if (key == null)
                return; // nothing we can do
            String[] parts = key.split("_");
            if (sourceIdsEnabled && parts.length == 4 && !context.recordMetadata().isPresent()) {
                throw new IllegalStateException("Cannot classify source identity without input topic metadata: " + key);
            }
            String inputTopic = context.recordMetadata().map(metadata -> metadata.topic()).orElse("");
            boolean sourceIdentity = sourceIdsEnabled && inputTopic.startsWith(rawTopicPrefix + "-");
            if (sourceIdentity && parts.length != 4) {
                throw new IllegalArgumentException("Invalid source identity " + key + " in raw topic " + inputTopic);
            }
            if (sourceIdentity && !inputTopic.equals(rawTopicPrefix + "-" + parts[0] + "-" + parts[1])) {
                throw new IllegalArgumentException("Source identity " + key + " does not match raw topic " + inputTopic);
            }
            if (parts.length != 3 && !sourceIdentity) {
                // Non-standard keys are expected for internal passthrough records
                Log.trace(LOG, Attrs.event(Events.MESSAGE_DELIVER), "Non-standard key passthrough key='{}', partsCount={}",
                        key,
                        parts.length);
                totalNonStandardKeyPassthrough.merge(this.partition, 1L, Long::sum);
                // Don't forward empty payloads even for non-standard keys
                boolean emptyPayload = (value == null || value.length == 0);
                if (!emptyPayload) {
                    context.forward(new Record<>(key, value, record.timestamp()), "deduped-sink");
                } else {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_FILTER), "Dropping empty-payload non-standard key {}", key);
                }
                return;
            }
            String topic = sourceIdentity ? parts[0] + "_" + parts[1] : parts[0];
            int partitionIndex = sourceIdentity ? 2 : 1;
            int offsetIndex = sourceIdentity ? 3 : 2;
            int partition;
            long offset;
            try {
                partition = Integer.parseInt(parts[partitionIndex]);
                offset = Long.parseLong(parts[offsetIndex]);
                if (sourceIdentity && (partition < 0 || offset < 0)) {
                    throw new NumberFormatException("partition and offset must be non-negative");
                }
            } catch (NumberFormatException e) {
                if (sourceIdentity) {
                    throw new IllegalArgumentException("Invalid source identity " + key + " in raw topic " + inputTopic, e);
                }
                // Non-standard keys are expected for internal passthrough records
                Log.trace(LOG, Attrs.event(Events.MESSAGE_DELIVER),
                        "Non-standard key passthrough key='{}' (partitionPart='{}', offsetPart='{}', reason='{}')",
                        key,
                        parts[partitionIndex],
                        parts[offsetIndex],
                        e.getMessage());
                totalNonStandardKeyPassthrough.merge(this.partition, 1L, Long::sum);
                // Don't forward empty payloads even for non-standard keys
                boolean emptyPayload = (value == null || value.length == 0);
                if (!emptyPayload) {
                    context.forward(new Record<>(key, value, record.timestamp()), "deduped-sink");
                } else {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_FILTER), "Dropping empty-payload non-standard key {} (parse error)", key);
                }
                return;
            }
            Log.trace(LOG, Attrs.event(Events.KAFKA_CONSUME)
                    .with("messaging.destination.name", topic)
                    .with("messaging.destination.partition.id", String.valueOf(partition))
                    .with("messaging.kafka.offset", offset),
                    "Processing record from topic={}, partition={}, offset={}", topic, partition, offset);
            String topicPartition = topic + "_" + partition;

            // Increment received counter
            totalReceived.merge(partition, 1L, Long::sum);

            GapDetector gapDetector = gapDetectors.get(topicPartition);
            if (gapDetector == null) {
                Log.warn(LOG, Attrs.event(Events.GAP_DETECTED).failure(), "No GapDetector found for topicPartition {}, creating a new one", topicPartition);
                gapDetector = new GapDetector(topic, windowSize, maxWindows);
                gapDetectors.put(topicPartition, gapDetector);
                Log.debug(LOG, Attrs.event(Events.GAP_DETECTED), "Registered GapDetector for key: {}", topicPartition);
                // Always re-register the MBean when a new detector is added so JMX sees all
                // partitions
                JmxSupport.registerProcessorMBean(this);
                Log.debug(LOG, Attrs.event(Events.STATS_REPORT), "Re-registered Processor MBean after adding new partition: {}. Current keys: {}",
                        topicPartition, gapDetectors.keySet());
            }

            // A purged window is out of scope: late arrivals are no longer deduplicated
            // for it, so its gap record is deleted with a tombstone to keep the
            // compacted gap topic bounded to the active windows.
            int alreadyReceived = gapDetector.check(offset, window -> {
                try {
                    long windowMin = window.getMinOffset();
                    long missing = countMissing(window.findGaps());
                    for (String tombstoneKey : tombstoneKeysForPurgedWindow(topic, partition, windowMin, restoredLegacyGapKeys)) {
                        context.forward(new Record<String, byte[]>(tombstoneKey, null, record.timestamp()), "gaps-sink");
                    }
                    if (missing > 0) {
                        Log.warn(LOG, Attrs.event(Events.GAP_REPORT)
                                .with("messaging.destination.name", topic)
                                .with("messaging.destination.partition.id", String.valueOf(partition))
                                .with("airgap.gap.window.min", windowMin)
                                .with("airgap.gap.window.max", window.getMaxOffset())
                                .with("airgap.gap.missing.count", missing),
                                "Window {}-{} for {}:{} left the detection range with {} missing offsets; its gap record was removed and these offsets will not be included in resend bundles. Increase MAX_WINDOWS or WINDOW_SIZE if gaps must stay resendable longer",
                                windowMin, window.getMaxOffset(), topic, partition, missing);
                    } else {
                        Log.debug(LOG, Attrs.event(Events.GAP_REPORT)
                                .with("airgap.gap.window.min", windowMin),
                                "Removed gap record for purged gap-free window {}:{}:{}", topic, partition, windowMin);
                    }
                } catch (OutOfMemoryError oom) {
                    String errorMessage = "OutOfMemoryError while emitting gaps for purged window. Consider increasing MAX_WINDOWS or reducing WINDOW_SIZE. "
                            + oom;
                    Log.error(LOG, Attrs.event(Events.GAP_DETECTED), errorMessage);
                    String dedupedKey = key + ":oom";
                    context.forward(new Record<>(dedupedKey, errorMessage.getBytes(), record.timestamp()),
                            "deduped-sink");
                } catch (Exception e) {
                    Log.error(LOG, Attrs.event(Events.GAP_DETECTED), "Failed to write tombstone for purged window", e);
                }
            });

            try {
                if (alreadyReceived != 1 || detectorStore.requiresMigration(topicPartition)) {
                    detectorStore.persist(topicPartition, gapDetector, offset);
                }
            } catch (RuntimeException e) {
                Log.error(LOG, Attrs.event(Events.STATE_STORE).failure().with("db.record.key", topicPartition),
                        "Failed to persist dedup state; aborting record processing", e);
                throw e;
            }

            // * alreadyReceived is 1 if this number was already received, 0 if it’s newly
            // received and -1 if it fills a gap.
            // * If the number is less than the lowest known offset, it is considered unseen
            // and -2 is returned.
            //
            // Events with a zero-length payload were sent by upstream with their content
            // intentionally cleared by the input filter. They must still be registered with
            // the gap detector (done above via gapDetector.check) so no gap is reported, but
            // they must NOT be forwarded to the clean topic.
            boolean emptyPayload = (value == null || value.length == 0);
            if (alreadyReceived == 1) {
                Log.trace(LOG, Attrs.event(Events.MESSAGE_FILTER), "Key already seen {}", key);
                totalDuplicates.merge(partition, 1L, Long::sum);
            } else if (alreadyReceived == 0) {
                if (emptyPayload) {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_FILTER), "Dropping empty-payload (filtered) key {}", key);
                } else {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_DELIVER)
                            .with("messaging.message.id", key), "Forwarding unique key {}", key);
                    context.forward(new Record<>(key, value, record.timestamp()), "deduped-sink");
                    totalEmitted.merge(partition, 1L, Long::sum);
                }
            } else if (alreadyReceived == -1) {
                if (emptyPayload) {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_FILTER)
                            .with("messaging.message.id", key)
                            .with("airgap.filter.action", "drop"), "Dropping empty-payload (filtered) gap-fill key {}", key);
                } else {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_DELIVER)
                            .with("messaging.message.id", key)
                            .with("airgap.delivery.reason", "gap_fill"), "Key {} fills a gap, forwarding", key);
                    context.forward(new Record<>(key, value, record.timestamp()), "deduped-sink");
                    totalEmitted.merge(partition, 1L, Long::sum);
                    totalGapFill.merge(partition, 1L, Long::sum);
                }
            } else if (alreadyReceived == -2) {
                if (emptyPayload) {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_FILTER), "Dropping empty-payload (filtered) below-range key {}", key);
                } else {
                    Log.trace(LOG, Attrs.event(Events.MESSAGE_DELIVER)
                            .with("messaging.message.id", key)
                            .with("airgap.delivery.reason", "below_known_range"), "Key {} is below known range, forwarding", key);
                    context.forward(new Record<>(key, value, record.timestamp()), "deduped-sink");
                    totalEmitted.merge(partition, 1L, Long::sum);
                    totalBelowRange.merge(partition, 1L, Long::sum);
                }
            } else {
                Log.error(LOG, Attrs.event(Events.GAP_DETECTED), "Unexpected return value {} from gapDetector.check for key {}", alreadyReceived, key);
            }
        }

        /**
         * Log missing event stats for all handled partitions in this instance as JSON.
         */
        private void logMissingEventsForThisPartition() {
            int part = this.partition;
            Map<String, Object> report = new LinkedHashMap<>();
            report.put("report_time", System.currentTimeMillis());
            report.put("partition", part);

            long totalMissing = 0;
            for (GapDetector gd : gapDetectors.values()) {
                totalMissing += gd.getMissingCounts();
            }

            long deltaMissing = totalMissing - lastTotalMissing.getOrDefault(part, 0L);
            lastTotalMissing.put(part, totalMissing);

            long received = totalReceived.getOrDefault(part, 0L);
            long deltaReceived = received - lastReceived.getOrDefault(part, 0L);
            lastReceived.put(part, received);

            long emitted = totalEmitted.getOrDefault(part, 0L);
            long deltaEmitted = emitted - lastEmitted.getOrDefault(part, 0L);
            lastEmitted.put(part, emitted);

            report.put("total_missing", totalMissing);
            report.put("delta_missing", deltaMissing);
            report.put("total_received", received);
            report.put("delta_received", deltaReceived);
            report.put("total_emitted", emitted);
            report.put("delta_emitted", deltaEmitted);
            report.put("total_duplicates", totalDuplicates.getOrDefault(part, 0L));
            report.put("total_gap_fill", totalGapFill.getOrDefault(part, 0L));
            report.put("total_below_range", totalBelowRange.getOrDefault(part, 0L));
            report.put("total_non_standard_key_passthrough", totalNonStandardKeyPassthrough.getOrDefault(part, 0L));
            report.put("eps", deltaReceived / MISSING_REPORT_INTERVAL_SEC);

            try {
                String json = REPORT_MAPPER.writeValueAsString(List.of(report));
                Log.info(LOG, Attrs.event(Events.GAP_REPORT), "[MISSING-REPORT] {}", json);
                if (LOG.isDebugEnabled()) {
                    Log.debug(LOG, Attrs.event(Events.GAP_DETECTED),
                            "Partition flow summary (partition={}, deltaReceived={}, deltaEmitted={}, duplicates={}, gapFill={}, belowRange={}, nonStandardKeyPassthrough={})",
                            part,
                            deltaReceived,
                            deltaEmitted,
                            totalDuplicates.getOrDefault(part, 0L),
                            totalGapFill.getOrDefault(part, 0L),
                            totalBelowRange.getOrDefault(part, 0L),
                            totalNonStandardKeyPassthrough.getOrDefault(part, 0L));
                }
            } catch (Exception e) {
                Log.error(LOG, Attrs.event(Events.GAP_REPORT), "Failed to serialize missing report JSON", e);
            }
        }

    }


    /** Gap-topic key for a window: {@code topic:partition:windowMin}. */
    static String gapKey(String topic, int partition, long windowMin) {
        return topic + ":" + partition + ":" + windowMin;
    }

    /** Gap-topic key written by dedup 0.1.10 and earlier: {@code topic_partition:windowMin}. */
    static String legacyGapKey(String topic, int partition, long windowMin) {
        return topic + "_" + partition + ":" + windowMin;
    }

    /**
     * Keys to tombstone when a window is purged from the gap detector. The
     * current key is always deleted, with or without gaps. The legacy key is
     * deleted once if the window was restored from state, since a pre-upgrade
     * dedup may have written a record for it.
     */
    static List<String> tombstoneKeysForPurgedWindow(String topic, int partition, long windowMin,
            java.util.Set<String> restoredLegacyGapKeys) {
        List<String> keys = new ArrayList<>(2);
        keys.add(gapKey(topic, partition, windowMin));
        String legacy = legacyGapKey(topic, partition, windowMin);
        if (restoredLegacyGapKeys.remove(legacy)) {
            keys.add(legacy);
        }
        return keys;
    }

    static long countMissing(List<List<Long>> gaps) {
        long missing = 0;
        for (List<Long> gap : gaps) {
            if (gap.size() == 1) {
                missing += 1;
            } else if (gap.size() == 2) {
                missing += gap.get(1) - gap.get(0) + 1;
            }
        }
        return missing;
    }

    /**
     * Build the binary gap-topic payload for a window.
     *
     * <p>Wire format (big-endian):
     * <pre>
     *   [1 byte]  version = 1
     *   [8 bytes] windowMin  (long)
     *   [8 bytes] windowMax  (long)
     *   [N bytes] 32-bit RoaringBitmap (portable format) of MISSING relative positions
     * </pre>
     *
     * <p>Fragmented bitmaps approach ceil(windowSize / 8) bytes plus Roaring
     * headers and this 17-byte header. Kafka keys and batch headers also count
     * toward producer/topic limits; size both with margin for the largest window.
     *
     * @param windowMin  absolute start offset of the window
     * @param windowMax  absolute end offset of the window (inclusive)
     * @param gaps       compact relative-offset gap list from GapDetector
     * @return serialized binary payload
     */
    static byte[] gapListToBinaryPayload(long windowMin, long windowMax,
            List<List<Long>> gaps) throws java.io.IOException {
        RoaringBitmap gapBitmap = new RoaringBitmap();
        for (List<Long> gap : gaps) {
            if (gap.size() == 1) {
                gapBitmap.add(gap.get(0).intValue());
            } else if (gap.size() == 2) {
                // add(long rangeStart, long rangeEnd) is exclusive at the end
                gapBitmap.add(gap.get(0), gap.get(1) + 1L);
            }
        }
        gapBitmap.runOptimize();

        java.io.ByteArrayOutputStream bos = new java.io.ByteArrayOutputStream();
        java.io.DataOutputStream dos = new java.io.DataOutputStream(bos);
        dos.writeByte(1);          // version
        dos.writeLong(windowMin);
        dos.writeLong(windowMax);
        gapBitmap.serialize(dos);
        dos.flush();
        return bos.toByteArray();
    }
}

/*
 * =============================
 * HOW TO RUN (example)
 * =============================
 * 1) Ensure topics exist with the same partition count:
 * kafka-topics.sh --create --topic topic1-raw --partitions 6
 * --replication-factor 3 --bootstrap-server <bs>
 * kafka-topics.sh --create --topic topic2-clean --partitions 6
 * --replication-factor 3 --bootstrap-server <bs>
 * kafka-topics.sh --create --topic topic1-gaps --partitions 6
 * --replication-factor 3 --bootstrap-server <bs>
 *
 * 2) Build and run N app instances with the SAME application.id
 * (udp-dedupe-gap-app) and num.stream.threads=1
 * Each instance will take ownership of a subset of partitions; if a node dies,
 * tasks move automatically.
 *
 * 3) For faster failover, set StreamsConfig.NUM_STANDBY_REPLICAS_CONFIG>=1 so
 * state is replicated to standby tasks.
 *
 * 4) If you want compaction on topic2-clean: set cleanup.policy=compact on the
 * broker for that topic.
 */
