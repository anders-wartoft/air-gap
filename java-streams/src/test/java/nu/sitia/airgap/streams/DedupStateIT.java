package nu.sitia.airgap.streams;

import nu.sitia.airgap.gapdetector.DetectorFixtures;
import nu.sitia.airgap.gapdetector.GapDetectorStore;
import org.apache.kafka.clients.admin.Admin;
import org.apache.kafka.clients.admin.AlterConfigOp;
import org.apache.kafka.clients.admin.ConfigEntry;
import org.apache.kafka.clients.admin.NewTopic;
import org.apache.kafka.clients.admin.NewPartitions;
import org.apache.kafka.clients.consumer.ConsumerConfig;
import org.apache.kafka.clients.consumer.KafkaConsumer;
import org.apache.kafka.clients.consumer.OffsetAndMetadata;
import org.apache.kafka.clients.producer.KafkaProducer;
import org.apache.kafka.clients.producer.ProducerRecord;
import org.apache.kafka.common.TopicPartition;
import org.apache.kafka.common.config.ConfigResource;
import org.apache.kafka.common.serialization.ByteArrayDeserializer;
import org.apache.kafka.common.serialization.ByteArraySerializer;
import org.apache.kafka.common.serialization.StringDeserializer;
import org.apache.kafka.common.serialization.StringSerializer;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

import java.nio.file.Files;
import java.nio.file.Path;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.net.ServerSocket;
import java.time.Duration;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;
import java.util.Properties;
import java.util.UUID;
import java.util.concurrent.TimeUnit;
import java.util.function.BooleanSupplier;

import static org.junit.jupiter.api.Assertions.*;

class DedupStateIT {
    @TempDir Path directory;
    private final String id = "dedup-state-" + UUID.randomUUID().toString().substring(0, 8);
    private final String input = id + "-input";
    private final String sourceInput = "raw-B-" + id;
    private final String output = id + "-output";
    private final String gaps = id + "-gaps";
    private final String changelog = id + "-" + PartitionDedupApp.STORE_GAP + "-changelog";
    private final List<Process> processes = new ArrayList<>();
    private final List<String> extraTopics = new ArrayList<>();
    private Admin admin;
    private String bootstrap;

    @BeforeEach
    void setup() throws Exception {
        bootstrap = System.getenv("DEDUP_TEST_BOOTSTRAP");
        assertNotNull(bootstrap, "Run via bash tests/env/verify-dedup-state.sh");
        admin = Admin.create(Map.of("bootstrap.servers", bootstrap));
        admin.createTopics(List.of(
                new NewTopic(input, 1, (short) 1),
                new NewTopic(sourceInput, 1, (short) 1),
                new NewTopic(output, 1, (short) 1),
                new NewTopic(gaps, 1, (short) 1).configs(Map.of("cleanup.policy", "compact")),
                new NewTopic(changelog, 1, (short) 1).configs(
                        Map.of("cleanup.policy", "delete", "retention.ms", "43200000"))))
                .all().get(30, TimeUnit.SECONDS);
    }

    @AfterEach
    void cleanup() throws Exception {
        for (Process process : processes) {
            if (process.isAlive()) process.destroyForcibly();
            assertTrue(process.waitFor(30, TimeUnit.SECONDS), "Child JVM did not exit");
        }
        Path logs = Path.of("target", "dedup-it-logs", id);
        Files.createDirectories(logs);
        try (java.util.stream.Stream<Path> files = Files.list(directory)) {
            for (Path file : (Iterable<Path>) files.filter(p -> p.toString().endsWith(".log"))::iterator) {
                Files.copy(file, logs.resolve(file.getFileName()));
            }
        }
        if (admin != null) {
            List<String> topics = new ArrayList<>(List.of(input, sourceInput, output, gaps, changelog));
            topics.addAll(extraTopics);
            admin.deleteTopics(topics).all().get(30, TimeUnit.SECONDS);
            admin.close(Duration.ofSeconds(5));
        }
    }

    private Process start(String state, String persistMs) throws Exception {
        return start(state, persistMs, "100");
    }

    private Process start(String state, String persistMs, String commitMs) throws Exception {
        return start(state, persistMs, commitMs, input, false);
    }

    private Process start(String state, String persistMs, String commitMs, String inputs, boolean sourceIds) throws Exception {
        return start(state, persistMs, commitMs, inputs, sourceIds, false);
    }

    private Process start(String state, String persistMs, String commitMs, String inputs, boolean sourceIds, boolean discovery) throws Exception {
        return start(state, persistMs, commitMs, inputs, sourceIds, discovery, "raw", true);
    }

    private Process start(String state, String persistMs, String commitMs, String inputs, boolean sourceIds, boolean discovery,
                          String rawPrefix, boolean failFast) throws Exception {
        Path log = directory.resolve(state + ".log");
        // RocksDB extracts JNI here; hardened hosts may mount /tmp with noexec.
        Path nativeTmp = Files.createDirectories(
                Path.of("target", "dedup-it-logs", id, state + "-tmp").toAbsolutePath());
        ProcessBuilder builder = new ProcessBuilder(
                Path.of(System.getProperty("java.home"), "bin", "java").toString(),
                "-Djava.io.tmpdir=" + nativeTmp,
                "-Dlog4j.configurationFile=" + getClass().getResource("/log4j2-dedup-it.xml"),
                "-cp", System.getProperty("surefire.test.class.path", System.getProperty("java.class.path")),
                PartitionDedupApp.class.getName());
        Map<String, String> env = builder.environment();
        // The child must not inherit deployment credentials or Kafka overrides.
        env.keySet().removeIf(k -> k.startsWith("KAFKA_"));
        env.putAll(Map.of(
                "BOOTSTRAP_SERVERS", bootstrap, "RAW_TOPICS", discovery ? rawPrefix + "-*" : inputs, "CLEAN_TOPIC", output,
                "GAP_TOPIC", gaps, "APPLICATION_ID", id, "STATE_DIR_CONFIG", directory.resolve(state).toString(),
                "WINDOW_SIZE", "5000000", "MAX_WINDOWS", "5200", "PERSIST_INTERVAL_MS", persistMs,
                "COMMIT_INTERVAL_MS", commitMs));
        env.put("INSTANCE_ID", "");
        env.put("SOURCE_ID_ENABLED", Boolean.toString(sourceIds));
        env.remove("RAW_TOPIC_DISCOVERY_ENABLED");
        env.put("RAW_TOPIC_PREFIX", rawPrefix);
        env.put("NUM_STANDBY_REPLICAS", "0");
        env.put("FAIL_FAST", Boolean.toString(failFast));
        env.put("KAFKA_CONSUMER_SESSION_TIMEOUT_MS", "6000");
        env.put("KAFKA_CONSUMER_HEARTBEAT_INTERVAL_MS", "1000");
        env.put("KAFKA_CONSUMER_AUTO_OFFSET_RESET", discovery ? "latest" : "earliest");
        env.put("KAFKA_CONSUMER_METADATA_MAX_AGE_MS", "5000");
        env.put("KAFKA_CLIENT_ID", "stream-" + state);
        builder.redirectErrorStream(true).redirectOutput(log.toFile());
        Process process = builder.start();
        processes.add(process);
        await(() -> {
            assertTrue(process.isAlive(), () -> read(log));
            return read(log).contains("Kafka Streams reached RUNNING");
        }, "Dedup startup; log: " + log);
        return process;
    }

    private static String read(Path log) {
        try {
            return Files.readString(log);
        } catch (java.io.IOException e) {
            throw new java.io.UncheckedIOException(e);
        }
    }

    private static void await(BooleanSupplier condition, String description) throws Exception {
        long deadline = System.nanoTime() + Duration.ofSeconds(90).toNanos();
        while (System.nanoTime() < deadline) {
            if (condition.getAsBoolean()) return;
            Thread.sleep(100);
        }
        fail("Timed out: " + description);
    }

    private void send(String topic, String key, byte[] value) throws Exception {
        send(topic, 0, key, value);
    }

    private void send(String topic, int partition, String key, byte[] value) throws Exception {
        Properties props = new Properties();
        props.put("bootstrap.servers", bootstrap);
        props.put("max.request.size", "4194304");
        try (KafkaProducer<String, byte[]> producer = new KafkaProducer<>(
                props, new StringSerializer(), new ByteArraySerializer())) {
            producer.send(new ProducerRecord<>(topic, partition, key, value)).get(30, TimeUnit.SECONDS);
        }
    }

    private KafkaConsumer<String, byte[]> consumer(String topic) {
        Properties props = new Properties();
        props.put(ConsumerConfig.BOOTSTRAP_SERVERS_CONFIG, bootstrap);
        props.put(ConsumerConfig.ISOLATION_LEVEL_CONFIG, "read_committed");
        KafkaConsumer<String, byte[]> consumer = new KafkaConsumer<>(
                props, new StringDeserializer(), new ByteArrayDeserializer());
        consumer.assign(List.of(new TopicPartition(topic, 0)));
        consumer.seekToBeginning(consumer.assignment());
        return consumer;
    }

    private List<String> readThrough(String marker) throws Exception {
        List<String> keys = new ArrayList<>();
        try (KafkaConsumer<String, byte[]> consumer = consumer(output)) {
            await(() -> {
                consumer.poll(Duration.ofMillis(200)).forEach(r -> keys.add(r.key()));
                return keys.contains(marker);
            }, "committed output " + marker);
        }
        return keys;
    }

    @Test
    void committedOutputSurvivesHardCrashAndColdRestoreWithoutDuplicate() throws Exception {
        Process first = start("first", "600000");
        send(input, "export_0_1", new byte[] {1});
        assertEquals(List.of("export_0_1"), readThrough("export_0_1"));
        first.destroyForcibly();
        assertTrue(first.waitFor(30, TimeUnit.SECONDS));
        // Fresh local directory forces a read_committed changelog restoration.
        start("restored", "600000");
        send(input, "export_0_1", new byte[] {1});
        send(input, "export_0_2", new byte[] {2});
        assertEquals(List.of("export_0_1", "export_0_2"), readThrough("export_0_2"));
    }

    @Test
    void sourceIdsAreDeduplicatedWithoutChangingLegacyPassthrough() throws Exception {
        Process first = start("source-ids", "600000", "100", input + "," + sourceInput, true);
        String key = "B_" + id + "_0_1";
        send(input, key, new byte[] {1});
        send(input, key, new byte[] {1});
        send(input, "legacy_0_2", new byte[] {2});
        assertEquals(2, java.util.Collections.frequency(readThrough("legacy_0_2"), key));

        send(sourceInput, key, new byte[] {1});
        send(sourceInput, key, new byte[] {1});
        send(sourceInput, "B_" + id + "_0_2", new byte[] {2});
        assertEquals(3, java.util.Collections.frequency(readThrough("B_" + id + "_0_2"), key));
        first.destroyForcibly();
        assertTrue(first.waitFor(30, TimeUnit.SECONDS));
        start("source-ids-restored", "600000", "100", input + "," + sourceInput, true);
        send(sourceInput, key, new byte[] {1});
        send(sourceInput, "B_" + id + "_0_3", new byte[] {3});
        assertEquals(3, java.util.Collections.frequency(readThrough("B_" + id + "_0_3"), key));
    }

    @Test
    void sourceNamespaceRejectsLegacyIdentityInsteadOfForwardingIt() throws Exception {
        Process process = start("invalid-source-id", "600000", "100", sourceInput, true);
        send(sourceInput, id + "_0_1", new byte[] {1});
        assertTrue(process.waitFor(30, TimeUnit.SECONDS),
                "Deduplicator must fail rather than process a legacy ID in the source namespace");
        assertNotEquals(0, process.exitValue(), "Malformed source identity must fail explicitly");
        assertTrue(read(directory.resolve("invalid-source-id.log")).contains("Invalid source identity"));
        try (KafkaConsumer<String, byte[]> consumer = consumer(output)) {
            assertTrue(consumer.poll(Duration.ofSeconds(2)).isEmpty(), "Invalid record must not be forwarded");
        }
    }

    @Test
    void legacyRawTopicsRemainPassthroughUntilSourceIdsAreEnabled() throws Exception {
        start("legacy-raw", "600000", "100", sourceInput, false);
        String key = "B_" + id + "_0_1";
        send(sourceInput, key, new byte[] {1});
        send(sourceInput, key, new byte[] {1});
        send(sourceInput, "legacy_0_2", new byte[] {2});
        assertEquals(2, java.util.Collections.frequency(readThrough("legacy_0_2"), key));
    }

    @Test
    void discoversNewRawTopicAndReadsRecordsProducedBeforeDiscovery() throws Exception {
        start("discovery", "600000", "100", input, true, true);
        String initial = "B_" + id + "_0_1";
        send(sourceInput, initial, new byte[] {1});
        assertTrue(readThrough(initial).contains(initial));

        String newTopic = "raw-C-" + id;
        admin.createTopics(List.of(new NewTopic(newTopic, 1, (short) 1))).all().get(30, TimeUnit.SECONDS);
        extraTopics.add(newTopic);
        String key = "C_" + id + "_0_1";
        String marker = "C_" + id + "_0_2";
        send(newTopic, key, new byte[] {1});
        send(newTopic, key, new byte[] {1});
        send(newTopic, marker, new byte[] {2});
        List<String> received = readThrough(marker);
        assertEquals(1, java.util.Collections.frequency(received, key));
    }

    private Process startEndpoint(String role, String name, int port, String settings) throws Exception {
        String bin = System.getenv("AIRGAP_DISCOVERY_BIN_DIR");
        assertNotNull(bin, "Run via bash tests/env/verify-dedup-state.sh");
        String nic = NetworkInterface.getByInetAddress(InetAddress.getByName("127.0.0.1")).getName();
        Path config = directory.resolve(name + ".properties");
        Files.writeString(config, "id=" + name + "\nnic=" + nic + "\n"
                + "targetIP=127.0.0.1\ntargetPort=" + port + "\ntransport=tcp\n"
                + "bootstrapServers=" + bootstrap + "\nsourceIdEnabled=true\n"
                + "logLevel=INFO\nlogStatistics=0\n" + settings);
        Path log = directory.resolve(name + ".log");
        ProcessBuilder builder = new ProcessBuilder(Path.of(bin, role).toString(), config.toString());
        String kafkaSetting = role.equals("upstream")
                ? "AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE" : "AIRGAP_DOWNSTREAM_BATCH_SIZE";
        String kafkaValue = System.getenv(kafkaSetting);
        builder.environment().keySet().removeIf(k -> k.startsWith("AIRGAP_"));
        if (kafkaValue != null) builder.environment().put(kafkaSetting, kafkaValue);
        Process process = builder.redirectErrorStream(true).redirectOutput(log.toFile()).start();
        processes.add(process);
        String ready = role.equals("upstream") ? "now up and running" : "TCP listener started";
        await(() -> {
            assertTrue(process.isAlive(), () -> read(log));
            return read(log).contains(ready);
        }, name + " startup");
        if (kafkaValue != null && !kafkaValue.isEmpty()) {
            String property = role.equals("upstream") ? "kafkaChannelBufferSize" : "batchSize";
            assertTrue(read(log).contains(property + ": " + kafkaValue), "Kafka batch setting must reach " + name);
        }
        return process;
    }

    @Test
    void discoversUpstreamTopicAfterSighupAndDeduplicatesToCommonOutput() throws Exception {
        String prefix = "raw-" + id;
        Process dedup = start("end-to-end", "600000", "100", input, true, true, prefix, false);
        int port;
        try (ServerSocket socket = new ServerSocket(0, 1, InetAddress.getByName("127.0.0.1"))) {
            port = socket.getLocalPort();
        }
        Process downstream = startEndpoint("downstream", "discovery-ds", port,
                "target=kafka\ntopic=" + output + "\ninternalTopic=\n"
                + "rawTopicPrefix=" + prefix + "\nrawDefaultPartitions=1\n");
        List<Process> upstreams = new ArrayList<>();
        for (int i = 0; i < 2; i++) {
            upstreams.add(startEndpoint("upstream", "discovery-us-" + i, port,
                    "source=kafka\nsourceId=B\ntopicPattern=^" + id + "-(input|new)$\n"
                    + "groupID=" + id + "-sender-" + i + "\nfrom=1970-01-01T00:00:00+00:00\n"
                    + "sendingThreads=[{\"now\":0}]\nencryption=false\neps=-1\n"));
        }
        String initialKey = "B_" + input + "_0_0";
        String initialRaw = prefix + "-B-" + input;
        extraTopics.add(initialRaw);
        send(input, "original-key", new byte[] {1});
        assertEquals(List.of(initialKey), readThrough(initialKey));

        String newTopic = id + "-new";
        String newRaw = prefix + "-B-" + newTopic;
        assertFalse(admin.listTopics().names().get(30, TimeUnit.SECONDS).contains(newRaw));
        admin.createTopics(List.of(new NewTopic(newTopic, 1, (short) 1))).all().get(30, TimeUnit.SECONDS);
        extraTopics.addAll(List.of(newTopic, newRaw));
        for (int i = 0; i < 3; i++) send(newTopic, "original-key-" + i, new byte[] {(byte) (i + 2)});
        for (int i = 0; i < upstreams.size(); i++) {
            Process upstream = upstreams.get(i);
            Process signal = new ProcessBuilder("kill", "-HUP", Long.toString(upstream.pid())).start();
            assertTrue(signal.waitFor(5, TimeUnit.SECONDS), "SIGHUP command did not finish");
            assertEquals(0, signal.exitValue());
            Path log = directory.resolve("discovery-us-" + i + ".log");
            await(() -> {
                assertTrue(upstream.isAlive(), () -> read(log));
                return read(log).contains("SIGHUP handling completed");
            }, "upstream SIGHUP completion");
        }
        List<String> expected = List.of(initialKey, "B_" + newTopic + "_0_0",
                "B_" + newTopic + "_0_1", "B_" + newTopic + "_0_2");
        assertEquals(expected, readThrough(expected.get(expected.size() - 1)));
        for (String raw : List.of(initialRaw, newRaw)) {
            int recordCount = raw.equals(initialRaw) ? 2 : 6;
            try (KafkaConsumer<String, byte[]> rawConsumer = consumer(raw)) {
                TopicPartition partition = new TopicPartition(raw, 0);
                await(() -> rawConsumer.endOffsets(List.of(partition)).get(partition) == recordCount,
                        "both redundant upstreams delivered to " + raw);
            }
            long deadline = System.nanoTime() + Duration.ofSeconds(30).toNanos();
            boolean committed = false;
            while (System.nanoTime() < deadline) {
                Map<TopicPartition, OffsetAndMetadata> offsets = admin.listConsumerGroupOffsets(id).partitionsToOffsetAndMetadata()
                        .get(5, TimeUnit.SECONDS);
                OffsetAndMetadata offset = offsets.get(new TopicPartition(raw, 0));
                if (offset != null && offset.offset() == recordCount) {
                    committed = true;
                    break;
                }
                Thread.sleep(100);
            }
            assertTrue(committed, "Dedup must commit both copies from " + raw);
        }
        List<String> actual = new ArrayList<>();
        try (KafkaConsumer<String, byte[]> clean = consumer(output)) {
            TopicPartition partition = new TopicPartition(output, 0);
            long end = clean.endOffsets(List.of(partition)).get(partition);
            await(() -> {
                clean.poll(Duration.ofMillis(200)).forEach(record -> {
                    actual.add(record.key());
                    assertArrayEquals(new byte[] {(byte) (expected.indexOf(record.key()) + 1)}, record.value());
                });
                return clean.position(partition) >= end;
            }, "all committed clean output");
        }
        assertEquals(expected, actual, "Both raw topics share one clean topic with no duplicate output");
        assertTrue(dedup.isAlive(), "The original deduplicator must remain running");
        assertTrue(downstream.isAlive(), "The original downstream must remain running");
        upstreams.forEach(process -> assertTrue(process.isAlive(), "Original upstream must remain running"));
    }

    @Test
    void discoveryStartsWithoutRawTopicsAndPicksUpFirstTopic() throws Exception {
        String prefix = "raw-" + id;
        start("empty-discovery", "600000", "100", input, true, true, prefix, false);
        String newTopic = prefix + "-B-transfer";
        admin.createTopics(List.of(new NewTopic(newTopic, 1, (short) 1))).all().get(30, TimeUnit.SECONDS);
        extraTopics.add(newTopic);
        send(newTopic, "B_transfer_0_1", new byte[] {1});
        assertEquals(List.of("B_transfer_0_1"), readThrough("B_transfer_0_1"));
    }

    @Test
    void discoveryCreatesMissingGapTopicWithoutRawTopics() throws Exception {
        admin.deleteTopics(List.of(gaps)).all().get(30, TimeUnit.SECONDS);
        String prefix = "raw-" + id;
        start("empty-no-gaps", "600000", "100", input, true, true, prefix, false);
        assertEquals(1, admin.describeTopics(List.of(gaps)).allTopicNames()
                .get(30, TimeUnit.SECONDS).get(gaps).partitions().size());
        ConfigResource resource = new ConfigResource(ConfigResource.Type.TOPIC, gaps);
        assertEquals("compact", admin.describeConfigs(List.of(resource)).all()
                .get(30, TimeUnit.SECONDS).get(resource).get("cleanup.policy").value());
        String topic = prefix + "-B-transfer";
        admin.createTopics(List.of(new NewTopic(topic, 1, (short) 1))).all().get(30, TimeUnit.SECONDS);
        extraTopics.add(topic);
        send(topic, "B_transfer_0_1", new byte[] {1});
        assertEquals(List.of("B_transfer_0_1"), readThrough("B_transfer_0_1"));
    }

    @Test
    void discoveryRestoresStateAfterRawPartitionGrowthWithSinglePartitionSinks() throws Exception {
        Process first = start("growth", "600000", "100", input, true, true);
        String initial = "B_" + id + "_0_1";
        send(sourceInput, initial, new byte[] {1});
        assertEquals(List.of(initial), readThrough(initial));
        admin.createPartitions(Map.of(sourceInput, NewPartitions.increaseTo(5)))
                .all().get(30, TimeUnit.SECONDS);
        String key = "B_" + id + "_4_1";
        String marker = "B_" + id + "_4_2";
        send(sourceInput, 4, key, new byte[] {1});
        send(sourceInput, 4, key, new byte[] {1});
        send(sourceInput, 4, marker, new byte[] {2});
        assertEquals(List.of(initial, key, marker), readThrough(marker));
        first.destroyForcibly();
        assertTrue(first.waitFor(30, TimeUnit.SECONDS));
        start("growth-restored", "600000", "100", input, true, true);
        send(sourceInput, 4, key, new byte[] {1});
        String afterRestart = "B_" + id + "_4_3";
        send(sourceInput, 4, afterRestart, new byte[] {3});
        assertEquals(List.of(initial, key, marker, afterRestart), readThrough(afterRestart));
        assertEquals(1, admin.describeTopics(List.of(output, gaps)).allTopicNames()
                .get(30, TimeUnit.SECONDS).get(output).partitions().size());
    }

    @Test
    void discoverySurvivesActiveInstanceFailureWithoutDuplicating() throws Exception {
        Process first = start("failover-first", "600000", "100", input, true, true);
        String key = "B_" + id + "_0_1";
        send(sourceInput, key, new byte[] {1});
        assertEquals(List.of(key), readThrough(key));
        Process second = start("failover-second", "600000", "100", input, true, true);

        String owner = null;
        long deadline = System.nanoTime() + Duration.ofSeconds(45).toNanos();
        while (System.nanoTime() < deadline && owner == null) {
            org.apache.kafka.clients.admin.ConsumerGroupDescription group = admin.describeConsumerGroups(List.of(id))
                    .describedGroups().get(id).get(10, TimeUnit.SECONDS);
            if (group.members().size() == 2) {
                for (org.apache.kafka.clients.admin.MemberDescription member : group.members()) {
                    if (member.assignment().topicPartitions().contains(new TopicPartition(sourceInput, 0))) {
                        owner = member.clientId();
                    }
                }
            }
            if (owner == null) Thread.sleep(100);
        }
        assertNotNull(owner, "Two instances must join and assign the raw partition");
        Process active;
        if (owner.contains("failover-first")) active = first;
        else if (owner.contains("failover-second")) active = second;
        else throw new AssertionError("Unexpected active consumer client id: " + owner);
        active.destroyForcibly();
        assertTrue(active.waitFor(30, TimeUnit.SECONDS));
        send(sourceInput, key, new byte[] {1});
        String marker = "B_" + id + "_0_2";
        send(sourceInput, marker, new byte[] {2});
        assertEquals(List.of(key, marker), readThrough(marker));
    }

    @Test
    void fragmentedLegacyHistoryMigratesAndCommitsUnderDefaultProducerLimit() throws Exception {
        byte[] fixture = DedupPersistenceTest.legacy(DetectorFixtures.largeDetector());
        assertTrue(fixture.length > 1_048_576);
        send(changelog, "export_0", fixture);
        Process process = start("migration", "200");
        send(input, "export_0_9999999", new byte[] {1});
        assertEquals(List.of("export_0_9999999"), readThrough("export_0_9999999"));
        assertTrue(process.isAlive(), "Oversized state must not kill Streams");
        process.destroyForcibly();
        assertTrue(process.waitFor(30, TimeUnit.SECONDS));
        start("migration-restored", "200");
        send(input, "export_0_0", new byte[] {1});
        send(input, "export_0_9999999", new byte[] {1});
        send(input, "export_0_10000000", new byte[] {2});
        assertEquals(List.of("export_0_9999999", "export_0_10000000"),
                readThrough("export_0_10000000"));
        try (KafkaConsumer<String, byte[]> consumer = consumer(changelog)) {
            long end = consumer.endOffsets(consumer.assignment()).values().iterator().next();
            List<String> migrated = new ArrayList<>();
            await(() -> {
                consumer.poll(Duration.ofMillis(200)).forEach(r -> {
                    if (!"export_0".equals(r.key()) && r.value() != null) {
                        assertTrue(r.value().length <= GapDetectorStore.BLOCK_BYTES, "Unbounded changelog value");
                        migrated.add(r.key());
                    }
                });
                return consumer.position(new TopicPartition(changelog, 0)) >= end;
            }, "bounded committed changelog");
            assertFalse(migrated.isEmpty(), "Migration must write versioned state records");
        }
    }

    @Test
    void existingDeleteOnlyChangelogIsRepairedBeforeProcessing() throws Exception {
        start("policy", "600000");
        ConfigResource resource = new ConfigResource(ConfigResource.Type.TOPIC, changelog);
        String policy = admin.describeConfigs(List.of(resource)).all().get(30, TimeUnit.SECONDS)
                .get(resource).get("cleanup.policy").value();
        assertEquals("compact", policy, "A delete-only changelog can erase the last durable state");
    }

    @Test
    void newChangelogUsesCompactionDespiteDeleteOnlyBrokerDefault() throws Exception {
        admin.deleteTopics(List.of(changelog)).all().get(30, TimeUnit.SECONDS);
        start("new-topic", "600000");
        ConfigResource resource = new ConfigResource(ConfigResource.Type.TOPIC, changelog);
        assertEquals("compact", admin.describeConfigs(List.of(resource)).all().get(30, TimeUnit.SECONDS)
                .get(resource).get("cleanup.policy").value());
    }

    @Test
    void existingGapTopicPoliciesAreRepairedBeforeProcessing() throws Exception {
        ConfigResource resource = new ConfigResource(ConfigResource.Type.TOPIC, gaps);
        for (String policy : List.of("delete", "compact,delete")) {
            admin.incrementalAlterConfigs(Map.of(resource, List.of(new AlterConfigOp(
                    new ConfigEntry("cleanup.policy", policy), AlterConfigOp.OpType.SET))))
                    .all().get(30, TimeUnit.SECONDS);
            Process process = start("gap-policy-" + policy.replace(',', '-'), "600000");
            org.apache.kafka.clients.admin.Config config = admin.describeConfigs(List.of(resource))
                    .all().get(30, TimeUnit.SECONDS).get(resource);
            assertEquals("compact", config.get("cleanup.policy").value());
            process.destroy();
            assertTrue(process.waitFor(30, TimeUnit.SECONDS), "Dedup did not stop");
        }
    }

    @Test
    void newGapTopicUsesCompactionDespiteDeleteOnlyBrokerDefault() throws Exception {
        admin.deleteTopics(List.of(gaps)).all().get(30, TimeUnit.SECONDS);
        start("new-gap-topic", "600000");
        ConfigResource resource = new ConfigResource(ConfigResource.Type.TOPIC, gaps);
        assertEquals("compact", admin.describeConfigs(List.of(resource)).all().get(30, TimeUnit.SECONDS)
                .get(resource).get("cleanup.policy").value());
        assertEquals(1, admin.describeTopics(List.of(gaps)).allTopicNames().get(30, TimeUnit.SECONDS)
                .get(gaps).partitions().size());
    }

    @Test
    void uncommittedOutputIsAbortedAndReplayedExactlyOnceAfterCrash() throws Exception {
        Process first = start("uncommitted", "600000", "5000");
        send(input, "export_0_1", new byte[] {1});
        try (KafkaConsumer<String, byte[]> observer = uncommittedConsumer()) {
            await(() -> !observer.poll(Duration.ofMillis(200)).isEmpty(), "uncommitted first output");
        }
        try (KafkaConsumer<String, byte[]> committed = consumer(output)) {
            assertTrue(committed.poll(Duration.ofMillis(100)).isEmpty(),
                    "Crash must occur before the first transaction commits");
        }
        first.destroyForcibly();
        assertTrue(first.waitFor(30, TimeUnit.SECONDS));
        start("replayed", "600000");
        send(input, "export_0_1", new byte[] {1});
        send(input, "export_0_2", new byte[] {2});
        assertEquals(List.of("export_0_1", "export_0_2"), readThrough("export_0_2"));
    }

    private KafkaConsumer<String, byte[]> uncommittedConsumer() {
        KafkaConsumer<String, byte[]> observer = new KafkaConsumer<>(
                Map.of("bootstrap.servers", bootstrap, "isolation.level", "read_uncommitted"),
                new StringDeserializer(), new ByteArrayDeserializer());
        observer.assign(List.of(new TopicPartition(output, 0)));
        observer.seekToBeginning(observer.assignment());
        return observer;
    }
}
