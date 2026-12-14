package nu.sitia.airgap.streams;

import static org.junit.jupiter.api.Assertions.*;

import java.io.InputStream;
import java.nio.ByteBuffer;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.security.KeyStore;
import java.util.Properties;
import java.util.UUID;
import javax.net.ssl.KeyManagerFactory;
import javax.net.ssl.SSLContext;
import javax.net.ssl.SSLEngine;
import javax.net.ssl.SSLEngineResult;
import javax.net.ssl.SSLException;
import javax.net.ssl.SSLParameters;
import org.apache.kafka.clients.admin.AdminClientConfig;
import org.apache.kafka.streams.StreamsConfig;
import org.junit.jupiter.api.Test;

class HybridSslEngineFactoryTest {
    private static Properties sslProps() {
        Properties props = new Properties();
        props.setProperty("security.protocol", "SSL");
        props.setProperty("bootstrap.servers", "localhost:9092");
        return props;
    }

    @Test
    void configurationFailsClosed() {
        assertThrows(IllegalArgumentException.class,
                () -> HybridSslEngineFactory.configurePolicy(new Properties(), "true"));
        for (String value : new String[] {"", "TRUE", " true", "invalid"}) {
            assertThrows(IllegalArgumentException.class,
                    () -> HybridSslEngineFactory.configurePolicy(sslProps(), value));
        }
        Properties unchanged = sslProps();
        HybridSslEngineFactory.configurePolicy(unchanged, null);
        HybridSslEngineFactory.configurePolicy(unchanged, "false");
        assertFalse(unchanged.containsKey("ssl.engine.factory.class"));
        for (String key : new String[] {"producer.security.protocol", "consumer.ssl.provider",
                "admin.ssl.engine.factory.class", "ssl.provider", "ssl.enabled.protocols",
                "ssl.engine.factory.class", "security.providers"}) {
            Properties props = sslProps();
            props.setProperty(key, "invalid");
            assertThrows(IllegalArgumentException.class, () -> HybridSslEngineFactory.configurePolicy(props, "true"), key);
        }
    }

    @Test
    void applicationRejectsPlaintextBeforeConnecting() throws Exception {
        String output = runStartupProbe(false);
        assertTrue(output.contains("requires Kafka security.protocol=SSL or SASL_SSL"), output);
    }

    private static String runStartupProbe(boolean ssl) throws Exception {
        ProcessBuilder builder = new ProcessBuilder(
                Paths.get(System.getProperty("java.home"), "bin", "java").toString(),
                "-cp", System.getProperty("java.class.path"), PartitionDedupApp.class.getName());
        builder.environment().keySet().removeIf(k -> k.startsWith("KAFKA_"));
        builder.environment().put("AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE", "true");
        if (ssl) builder.environment().put("KAFKA_SECURITY_PROTOCOL", "SSL");
        builder.redirectErrorStream(true);
        Process process = builder.start();
        try {
            assertTrue(process.waitFor(20, java.util.concurrent.TimeUnit.SECONDS), "application did not fail at startup");
            String output = new String(readAll(process.getInputStream()), java.nio.charset.StandardCharsets.UTF_8);
            assertNotEquals(0, process.exitValue(), output);
            return output;
        } finally {
            process.destroyForcibly();
        }
    }

    @Test
    void realKafkaEngineHandshakeOrExplicitUnsupportedError() throws Exception {
        Properties props = sslProps();
        try {
            HybridSslEngineFactory.configurePolicy(props, "true");
        } catch (IllegalStateException unsupported) {
            assertTrue(unsupported.getMessage().contains("cannot enforce"), unsupported.toString());
            if (Boolean.getBoolean("airgap.test.requireHybrid")) throw unsupported;
            String output = runStartupProbe(true);
            assertTrue(output.contains("cannot enforce"), output);
            System.out.println("Hybrid TLS unsupported by this JVM: " + unsupported.getMessage());
            return;
        }
        assertEquals(HybridSslEngineFactory.class.getName(), props.getProperty("ssl.engine.factory.class"));
        props.setProperty("application.id", "hybrid-test");
        StreamsConfig streams = new StreamsConfig(props);
        for (java.util.Map<String, Object> clientProps : java.util.Arrays.asList(
                streams.getMainConsumerConfigs("group", "client", 0),
                streams.getRestoreConsumerConfigs("client"),
                streams.getGlobalConsumerConfigs("client"),
                streams.getProducerConfigs("client"),
                streams.getAdminConfigs("client"))) {
            assertEquals(HybridSslEngineFactory.class.getName(), clientProps.get("ssl.engine.factory.class"));
            assertEquals("SunJSSE", clientProps.get("ssl.provider"));
            assertEquals("SSL", clientProps.get("security.protocol"));
        }
        java.lang.reflect.Method adminPropsMethod = PartitionDedupApp.class.getDeclaredMethod("createAdminProps", Properties.class);
        adminPropsMethod.setAccessible(true);
        Properties probeProps = (Properties) adminPropsMethod.invoke(null, props);
        assertEquals(HybridSslEngineFactory.class.getName(), probeProps.getProperty("ssl.engine.factory.class"));
        assertEquals("SunJSSE", probeProps.getProperty("ssl.provider"));
        Path store = Paths.get("target", "hybrid-test-" + UUID.randomUUID() + ".p12");
        try {
            Process keytool = new ProcessBuilder(
                    Paths.get(System.getProperty("java.home"), "bin", "keytool").toString(),
                    "-genkeypair", "-alias", "server", "-keyalg", "RSA", "-keysize", "2048",
                    "-dname", "CN=localhost", "-ext", "SAN=dns:localhost",
                    "-validity", "1", "-storetype", "PKCS12", "-keystore", store.toString(),
                    "-storepass", "changeit", "-keypass", "changeit", "-noprompt")
                    .redirectErrorStream(true).start();
            byte[] output = readAll(keytool.getInputStream());
            assertEquals(0, keytool.waitFor(), new String(output, java.nio.charset.StandardCharsets.UTF_8));

            KeyStore keys = KeyStore.getInstance("PKCS12");
            try (InputStream input = Files.newInputStream(store)) {
                keys.load(input, "changeit".toCharArray());
            }
            KeyManagerFactory managers = KeyManagerFactory.getInstance(KeyManagerFactory.getDefaultAlgorithm());
            managers.init(keys, "changeit".toCharArray());
            SSLContext serverContext = SSLContext.getInstance("TLSv1.3", "SunJSSE");
            serverContext.init(managers.getKeyManagers(), null, null);

            props.setProperty("ssl.truststore.location", store.toAbsolutePath().toString());
            props.setProperty("ssl.truststore.password", "changeit");
            props.setProperty("ssl.truststore.type", "PKCS12");
            HybridSslEngineFactory factory = new HybridSslEngineFactory();
            factory.configure(new AdminClientConfig(props).values());
            try {
                SSLEngine client = factory.createClientSslEngine("localhost", 9092, "HTTPS");
                SSLEngine server = server(serverContext, "X25519MLKEM768");
                handshake(client, server);
                assertEquals("TLSv1.3", client.getSession().getProtocol());

                SSLEngine classicalClient = factory.createClientSslEngine("localhost", 9092, "HTTPS");
                SSLEngine classicalServer = server(serverContext, "x25519");
                assertThrows(SSLException.class, () -> handshake(classicalClient, classicalServer));

                SSLEngine oldClient = factory.createClientSslEngine("localhost", 9092, "HTTPS");
                SSLEngine oldServer = server(serverContext, "x25519");
                oldServer.setEnabledProtocols(new String[] {"TLSv1.2"});
                assertThrows(SSLException.class, () -> handshake(oldClient, oldServer));
            } finally {
                factory.close();
            }
        } finally {
            Files.deleteIfExists(store);
        }
    }

    private static byte[] readAll(InputStream input) throws java.io.IOException {
        java.io.ByteArrayOutputStream output = new java.io.ByteArrayOutputStream();
        byte[] buffer = new byte[4096];
        int n;
        while ((n = input.read(buffer)) != -1) output.write(buffer, 0, n);
        return output.toByteArray();
    }

    private static SSLEngine server(SSLContext context, String group) throws Exception {
        SSLEngine server = context.createSSLEngine();
        server.setUseClientMode(false);
        SSLParameters params = server.getSSLParameters();
        SSLParameters.class.getMethod("setNamedGroups", String[].class).invoke(params, (Object) new String[] {group});
        params.setProtocols(new String[] {"TLSv1.3"});
        server.setSSLParameters(params);
        return server;
    }

    private static void handshake(SSLEngine client, SSLEngine server) throws SSLException {
        ByteBuffer toClient = ByteBuffer.allocate(65536);
        ByteBuffer toServer = ByteBuffer.allocate(65536);
        ByteBuffer app = ByteBuffer.allocate(65536);
        client.beginHandshake();
        server.beginHandshake();
        for (int i = 0; i < 1000; i++) {
            step(client, toClient, toServer, app);
            step(server, toServer, toClient, app);
            if (client.getHandshakeStatus() == SSLEngineResult.HandshakeStatus.NOT_HANDSHAKING
                    && server.getHandshakeStatus() == SSLEngineResult.HandshakeStatus.NOT_HANDSHAKING) return;
        }
        throw new AssertionError("TLS handshake stalled");
    }

    private static void step(SSLEngine engine, ByteBuffer incoming, ByteBuffer outgoing, ByteBuffer app) throws SSLException {
        SSLEngineResult.HandshakeStatus status = engine.getHandshakeStatus();
        if (status == SSLEngineResult.HandshakeStatus.NEED_TASK) {
            Runnable task;
            while ((task = engine.getDelegatedTask()) != null) task.run();
        } else if (status == SSLEngineResult.HandshakeStatus.NEED_WRAP) {
            SSLEngineResult result = engine.wrap(ByteBuffer.allocate(0), outgoing);
            if (result.getStatus() != SSLEngineResult.Status.OK) throw new SSLException(result.toString());
        } else if (status == SSLEngineResult.HandshakeStatus.NEED_UNWRAP && incoming.position() > 0) {
            incoming.flip();
            SSLEngineResult result = engine.unwrap(incoming, app);
            incoming.compact();
            if (result.getStatus() == SSLEngineResult.Status.CLOSED
                    || result.getStatus() == SSLEngineResult.Status.BUFFER_OVERFLOW) throw new SSLException(result.toString());
        }
    }
}
