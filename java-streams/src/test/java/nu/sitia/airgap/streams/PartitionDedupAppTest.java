package nu.sitia.airgap.streams;

import static org.junit.jupiter.api.Assertions.assertDoesNotThrow;
import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.lang.reflect.Method;
import java.util.Properties;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.atomic.AtomicBoolean;

import org.apache.kafka.clients.consumer.ConsumerConfig;
import org.junit.jupiter.api.Test;

class PartitionDedupAppTest {

    @Test
    void discoveryTopologyMatchesOnlyRawTopics() throws Exception {
        for (String prefix : new String[] {"raw", "raw.test"}) {
            Process process = topologyProbe(prefix + "-*", true, prefix, PatternProbe.class);
            String output = new String(process.getInputStream().readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
            assertEquals(0, process.exitValue(), output);
        }
    }

    @Test
    void explicitTopicListDoesNotEnableDiscovery() throws Exception {
        Process process = topologyProbe("transfer, transfer-backup", false, "raw", ExplicitTopicsProbe.class);
        String output = new String(process.getInputStream().readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
        assertEquals(0, process.exitValue(), output);
    }

    @Test
    void discoveryCanSelectOneSourceWithinNamespace() throws Exception {
        Process process = topologyProbe(" raw-1337-* ", true, "raw", PatternProbe.class);
        String output = new String(process.getInputStream().readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
        assertEquals(0, process.exitValue(), output);
    }

    private Process topologyProbe(String topics, boolean sourceIds, String prefix, Class<?> probe) throws Exception {
        ProcessBuilder builder = new ProcessBuilder(
                java.nio.file.Path.of(System.getProperty("java.home"), "bin", "java").toString(),
                "-cp", System.getProperty("java.class.path"), probe.getName());
        builder.environment().remove("RAW_TOPIC_DISCOVERY_ENABLED");
        builder.environment().put("SOURCE_ID_ENABLED", Boolean.toString(sourceIds));
        builder.environment().put("RAW_TOPIC_PREFIX", prefix);
        builder.environment().put("RAW_TOPICS", topics);
        builder.environment().put("CLEAN_TOPIC", prefix + "-clean");
        builder.environment().put("GAP_TOPIC", prefix + "-gaps");
        builder.environment().put("APPLICATION_ID", prefix + "-dedup-app");
        builder.redirectErrorStream(true);
        Process process = builder.start();
        assertTrue(process.waitFor(30, TimeUnit.SECONDS), "Topology probe did not exit");
        return process;
    }

    @Test
    void discoveryRejectsDisabledSourceIdentityMode() throws Exception {
        Process process = topologyProbe("raw-*", false, "raw", PatternProbe.class);
        String output = new String(process.getInputStream().readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
        assertTrue(process.exitValue() != 0 && output.contains("SOURCE_ID_ENABLED"), output);
    }

    @Test
    void discoveryRejectsTopicsOutsideSourceNamespace() throws Exception {
        Process process = topologyProbe("unrelated-*", true, "raw", PatternProbe.class);
        String output = new String(process.getInputStream().readAllBytes(), java.nio.charset.StandardCharsets.UTF_8);
        assertTrue(process.exitValue() != 0 && output.contains("RAW_TOPIC_PREFIX"), output);
    }

    public static class ExplicitTopicsProbe {
        public static void main(String[] args) {
            java.util.Set<String> topics = new java.util.HashSet<>();
            PartitionDedupApp.buildTopology().describe().subtopologies().stream()
                    .flatMap(topology -> topology.nodes().stream())
                    .filter(org.apache.kafka.streams.TopologyDescription.Source.class::isInstance)
                    .map(org.apache.kafka.streams.TopologyDescription.Source.class::cast)
                    .forEach(source -> {
                        if (source.topicPattern() != null) throw new AssertionError("Unexpected pattern subscription");
                        topics.addAll(source.topicSet());
                    });
            if (!topics.equals(java.util.Set.of("transfer", "transfer-backup"))) {
                throw new AssertionError("Explicit input topics changed: " + topics);
            }
        }
    }

    public static class PatternProbe {
        public static void main(String[] args) {
            java.util.List<org.apache.kafka.streams.TopologyDescription.Source> sources =
                    PartitionDedupApp.buildTopology().describe().subtopologies().stream()
                    .flatMap(topology -> topology.nodes().stream())
                    .filter(org.apache.kafka.streams.TopologyDescription.Source.class::isInstance)
                    .map(org.apache.kafka.streams.TopologyDescription.Source.class::cast)
                    .collect(java.util.stream.Collectors.toList());
            if (sources.size() != 1 || sources.get(0).topicPattern() == null) {
                throw new AssertionError("Expected one raw-topic pattern source: " + sources);
            }
            java.util.regex.Pattern pattern = sources.get(0).topicPattern();
            String prefix = PartitionDedupApp.RAW_TOPIC_PREFIX;
            for (String name : new String[] {prefix + "-1337-transfer", prefix + "-1337-transfer.2"}) {
                if (!pattern.matcher(name).matches()) throw new AssertionError("Missing raw topic: " + name);
            }
            for (String name : new String[] {"legacy", prefix + "-clean", prefix + "-gaps",
                    prefix + "-dedup-app-store-changelog", prefix.replace('.', 'X') + "X1337-transfer",
                    prefix + "1337-transfer"}) {
                if (pattern.matcher(name).matches()) throw new AssertionError("Unexpected topic: " + name);
            }
            if (prefix.contains(".") && pattern.matcher(prefix.replace('.', 'X') + "-1337-transfer").matches()) {
                throw new AssertionError("Topic prefix was interpreted as a regex: " + pattern);
            }
            boolean allSources = PartitionDedupApp.RAW_TOPICS.trim().equals(prefix + "-*");
            if (pattern.matcher(prefix + "-9876-transfer").matches() != allSources) {
                throw new AssertionError("RAW_TOPICS selection was not respected: " + pattern);
            }
        }
    }

    @Test
    void sourceIdentitySettingRejectsMisspellings() {
        assertTrue(PartitionDedupApp.sourceIdEnabled("true"));
        assertTrue(!PartitionDedupApp.sourceIdEnabled("false"));
        assertThrows(IllegalArgumentException.class, () -> PartitionDedupApp.sourceIdEnabled("ture"));
    }

    @Test
    void wildcardSelectionRejectsMixedOrMalformedPatterns() {
        assertTrue(PartitionDedupApp.rawTopicDiscoveryEnabled(" raw-* "));
        assertTrue(!PartitionDedupApp.rawTopicDiscoveryEnabled("transfer,transfer-backup"));
        for (String selection : new String[] {"*", "raw-*suffix", "raw-**", "raw-*,legacy", "raw-*,other-*"}) {
            IllegalArgumentException error = assertThrows(IllegalArgumentException.class,
                    () -> PartitionDedupApp.rawTopicDiscoveryEnabled(selection), selection);
            assertTrue(error.getMessage().contains("RAW_TOPICS"), error.getMessage());
        }
    }

    @Test
    void validateRuntimeConfigurationAcceptsNominalValues() {
        assertDoesNotThrow(() -> PartitionDedupApp.validateRuntimeConfigurationValues(
                5000L, 60000L, 20, true, 30000L, 10000L, 5000L));
    }

    @Test
    void validateRuntimeConfigurationRejectsNegativeRetryBackoff() {
        IllegalArgumentException ex = assertThrows(IllegalArgumentException.class,
                () -> PartitionDedupApp.validateRuntimeConfigurationValues(
                        -1L, 60000L, 20, false, 0L, 0L, 0L));
        assertTrue(ex.getMessage().contains("RETRY_BACKOFF_MS"));
    }

    @Test
    void validateRuntimeConfigurationRejectsMaxLowerThanBase() {
        IllegalArgumentException ex = assertThrows(IllegalArgumentException.class,
                () -> PartitionDedupApp.validateRuntimeConfigurationValues(
                        60000L, 5000L, 20, false, 0L, 0L, 0L));
        assertTrue(ex.getMessage().contains("RETRY_BACKOFF_MAX_MS"));
    }

    @Test
    void validateRuntimeConfigurationRejectsJitterOutOfRange() {
        IllegalArgumentException exLow = assertThrows(IllegalArgumentException.class,
                () -> PartitionDedupApp.validateRuntimeConfigurationValues(
                        5000L, 60000L, -1, false, 0L, 0L, 0L));
        assertTrue(exLow.getMessage().contains("RETRY_BACKOFF_JITTER_PCT"));

        IllegalArgumentException exHigh = assertThrows(IllegalArgumentException.class,
                () -> PartitionDedupApp.validateRuntimeConfigurationValues(
                        5000L, 60000L, 101, false, 0L, 0L, 0L));
        assertTrue(exHigh.getMessage().contains("RETRY_BACKOFF_JITTER_PCT"));
    }

    @Test
    void validateRuntimeConfigurationRejectsNonPositiveFailFastTimeouts() {
        IllegalArgumentException exStartup = assertThrows(IllegalArgumentException.class,
                () -> PartitionDedupApp.validateRuntimeConfigurationValues(
                        5000L, 60000L, 20, true, 0L, 10000L, 5000L));
        assertTrue(exStartup.getMessage().contains("FAIL_FAST_STARTUP_TIMEOUT_MS"));

        IllegalArgumentException exInterval = assertThrows(IllegalArgumentException.class,
                () -> PartitionDedupApp.validateRuntimeConfigurationValues(
                        5000L, 60000L, 20, true, 30000L, 0L, 5000L));
        assertTrue(exInterval.getMessage().contains("FAIL_FAST_CHECK_INTERVAL_MS"));

        IllegalArgumentException exCheckTimeout = assertThrows(IllegalArgumentException.class,
                () -> PartitionDedupApp.validateRuntimeConfigurationValues(
                        5000L, 60000L, 20, true, 30000L, 10000L, 0L));
        assertTrue(exCheckTimeout.getMessage().contains("FAIL_FAST_CHECK_TIMEOUT_MS"));
    }

    @Test
    void validateRuntimeConfigurationAllowsNonPositiveFailFastValuesWhenDisabled() {
        assertDoesNotThrow(() -> PartitionDedupApp.validateRuntimeConfigurationValues(
                5000L, 60000L, 20, false, 0L, 0L, 0L));
    }

    @Test
    void configureStaticMembershipUsesInstanceId() {
        Properties props = new Properties();

        PartitionDedupApp.configureStaticMembership(props, " dedup-1 ");

        assertEquals("dedup-1", props.getProperty(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG));
    }

    @Test
    void configureStaticMembershipPreservesExplicitKafkaSetting() {
        Properties props = new Properties();
        props.setProperty(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG, "explicit-member");

        PartitionDedupApp.configureStaticMembership(props, "dedup-1");

        assertEquals("explicit-member", props.getProperty(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG));
    }

    @Test
    void configureStaticMembershipLeavesMissingInstanceIdDynamic() {
        Properties props = new Properties();

        PartitionDedupApp.configureStaticMembership(props, " ");

        assertTrue(!props.containsKey(ConsumerConfig.GROUP_INSTANCE_ID_CONFIG));
    }

    @Test
    void startupWaitReturnsWhenRunning() throws Exception {
        CountDownLatch runningLatch = new CountDownLatch(0);

        boolean running = PartitionDedupApp.awaitRunningOrShutdown(
                runningLatch, new CountDownLatch(1), new AtomicBoolean(false), 1L);

        assertTrue(running);
    }

    @Test
    void startupWaitReturnsWhenShutdownStarts() throws Exception {
        boolean running = PartitionDedupApp.awaitRunningOrShutdown(
                new CountDownLatch(1), new CountDownLatch(0), new AtomicBoolean(true), 1L);

        assertTrue(!running);
    }

    @Test
    void calculateBackoffNoJitterScalesAndCaps() throws Exception {
        Method method = PartitionDedupApp.class.getDeclaredMethod("calculateBackoffNoJitter", int.class);
        method.setAccessible(true);

        long base = Math.max(0L, PartitionDedupApp.RETRY_BACKOFF_MS);
        long max = Math.max(base, PartitionDedupApp.RETRY_BACKOFF_MAX_MS);

        long first = (Long) method.invoke(null, 1);
        assertEquals(base, first);

        long secondExpected = Math.min(max, base == 0L ? 0L : base * 2L);
        long second = (Long) method.invoke(null, 2);
        assertEquals(secondExpected, second);

        long hugeAttempt = (Long) method.invoke(null, 100);
        assertTrue(hugeAttempt <= max);
    }

    @Test
    void applyJitterStaysWithinExpectedRange() throws Exception {
        Method method = PartitionDedupApp.class.getDeclaredMethod("applyJitter", long.class);
        method.setAccessible(true);

        long value = 1000L;
        int jitterPct = Math.max(0, PartitionDedupApp.RETRY_BACKOFF_JITTER_PCT);

        if (jitterPct == 0) {
            long jittered = (Long) method.invoke(null, value);
            assertEquals(value, jittered);
            return;
        }

        long delta = Math.max(1L, Math.round(value * (jitterPct / 100.0)));
        long min = Math.max(0L, value - delta);
        long max = value + delta;

        for (int i = 0; i < 100; i++) {
            long jittered = (Long) method.invoke(null, value);
            assertTrue(jittered >= min && jittered <= max,
                    "Jittered value out of range: " + jittered + " not in [" + min + ", " + max + "]");
        }
    }

    @Test
    void extractHostFromBootstrapServerParsesCommonFormats() throws Exception {
        Method method = PartitionDedupApp.class.getDeclaredMethod("extractHostFromBootstrapServer", String.class);
        method.setAccessible(true);

        assertEquals("kafka.example.local", method.invoke(null, "kafka.example.local:9092"));
        assertEquals("my-broker", method.invoke(null, "PLAINTEXT://my-broker:9092"));
        assertEquals("2001:db8::1", method.invoke(null, "[2001:db8::1]:9092"));
        assertEquals("raw-host", method.invoke(null, "raw-host"));
    }

    @Test
    void purgedWindowAlwaysTombstonesCurrentGapKey() {
        java.util.Set<String> restored = new java.util.HashSet<>();
        assertEquals(java.util.List.of("export:48:5000"),
                PartitionDedupApp.tombstoneKeysForPurgedWindow("export", 48, 5000L, restored));
    }

    @Test
    void purgedRestoredWindowAlsoTombstonesLegacyKeyOnce() {
        java.util.Set<String> restored = new java.util.HashSet<>(java.util.Set.of("my_topic_2:0"));
        assertEquals(java.util.List.of("my_topic:2:0", "my_topic_2:0"),
                PartitionDedupApp.tombstoneKeysForPurgedWindow("my_topic", 2, 0L, restored));
        assertTrue(restored.isEmpty());
        assertEquals(java.util.List.of("my_topic:2:0"),
                PartitionDedupApp.tombstoneKeysForPurgedWindow("my_topic", 2, 0L, restored));
    }

    @Test
    void countMissingCountsSinglesAndRanges() {
        assertEquals(5L, PartitionDedupApp.countMissing(java.util.List.of(
                java.util.List.of(3L), java.util.List.of(10L, 13L))));
        assertEquals(0L, PartitionDedupApp.countMissing(java.util.List.of()));
    }
}
