package nu.sitia.airgap.streams;

import static org.junit.jupiter.api.Assertions.*;

import java.io.InputStream;
import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.net.Socket;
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
    void goTlsInteropWhenRequested() throws Exception {
        if (!Boolean.getBoolean("airgap.test.goInterop")) return;
        Process server = new ProcessBuilder("go", "run", "../tests/env/lib/pqtlsfixture/interop")
                .redirectError(ProcessBuilder.Redirect.INHERIT).start();
        try {
            BufferedReader lineReader = new BufferedReader(new InputStreamReader(server.getInputStream(),
                    java.nio.charset.StandardCharsets.UTF_8));
            String line = lineReader.readLine();
            assertNotNull(line, "Go TLS fixture did not start");
            String[] parts = line.split(" ", 4);
            assertEquals(4, parts.length);
            Properties props = sslProps();
            HybridSslEngineFactory.configurePolicy(props, null, null, "true");
            props.setProperty("ssl.truststore.type", "PEM");
            props.setProperty("ssl.truststore.certificates", new String(
                    java.util.Base64.getDecoder().decode(parts[1]), java.nio.charset.StandardCharsets.US_ASCII));
            byte[] clientCert = java.util.Base64.getDecoder().decode(parts[2]);
            String clientKey = new String(java.util.Base64.getDecoder().decode(parts[3]),
                    java.nio.charset.StandardCharsets.US_ASCII);
            byte[] keyDER = java.util.Base64.getMimeDecoder().decode(clientKey
                    .replace("-----BEGIN PRIVATE KEY-----", "").replace("-----END PRIVATE KEY-----", ""));
            java.security.PrivateKey key = java.security.KeyFactory.getInstance("ML-DSA-65", "BC")
                    .generatePrivate(new java.security.spec.PKCS8EncodedKeySpec(keyDER));
            java.security.cert.Certificate cert = java.security.cert.CertificateFactory.getInstance("X.509", "BC")
                    .generateCertificate(new java.io.ByteArrayInputStream(clientCert));
            KeyStore store = KeyStore.getInstance("PKCS12", "BC");
            store.load(null, null);
            store.setKeyEntry("client", key, "changeit".toCharArray(), new java.security.cert.Certificate[] {cert});
            Path clientStore = Files.createTempFile("airgap-java-pq-", ".p12");
            try {
                try (java.io.OutputStream output = Files.newOutputStream(clientStore)) {
                    store.store(output, "changeit".toCharArray());
                }
                props.setProperty("ssl.keystore.type", "PKCS12");
                props.setProperty("ssl.keystore.location", clientStore.toAbsolutePath().toString());
                props.setProperty("ssl.keystore.password", "changeit");
                props.setProperty("ssl.key.password", "changeit");
                HybridMldsaSslEngineFactory factory = new HybridMldsaSslEngineFactory();
                java.util.Map<String, Object> config = new java.util.HashMap<>(new AdminClientConfig(props).values());
                factory.configure(config);
                try (Socket socket = new Socket("127.0.0.1", Integer.parseInt(parts[0]))) {
                    socket.setSoTimeout(10000);
                    handshakeSocket(factory.createClientSslEngine("localhost", socket.getPort(), "HTTPS"), socket);
                    assertFalse(factory.shouldBeRebuilt(config));
                    long modified = Files.getLastModifiedTime(clientStore).toMillis();
                    Files.setLastModifiedTime(clientStore, java.nio.file.attribute.FileTime.fromMillis(modified + 5000));
                    assertTrue(factory.shouldBeRebuilt(config), "keystore changes must trigger a rebuild");
                } finally {
                    factory.close();
                }
            } finally {
                Files.deleteIfExists(clientStore);
            }
            assertTrue(server.waitFor(15, java.util.concurrent.TimeUnit.SECONDS));
            assertEquals(0, server.exitValue(), "Go TLS fixture rejected handshake");
        } finally {
            if (server.isAlive()) {
                server.destroyForcibly();
                server.waitFor();
            }
        }
    }

    private static void handshakeSocket(SSLEngine engine, Socket socket) throws Exception {
        ByteBuffer incoming = ByteBuffer.allocate(65536);
        ByteBuffer outgoing = ByteBuffer.allocate(65536);
        ByteBuffer application = ByteBuffer.allocate(65536);
        engine.beginHandshake();
        for (int i = 0; i < 1000; i++) {
            switch (engine.getHandshakeStatus()) {
                case NEED_TASK:
                    Runnable task;
                    while ((task = engine.getDelegatedTask()) != null) task.run();
                    break;
                case NEED_WRAP:
                    outgoing.clear();
                    SSLEngineResult wrapped = engine.wrap(ByteBuffer.allocate(0), outgoing);
                    if (wrapped.getStatus() != SSLEngineResult.Status.OK) throw new SSLException(wrapped.toString());
                    socket.getOutputStream().write(outgoing.array(), 0, outgoing.position());
                    break;
                case NEED_UNWRAP:
                    if (incoming.position() == 0) {
                        int count = socket.getInputStream().read(incoming.array());
                        if (count < 0) throw new SSLException("TLS peer closed");
                        incoming.position(count);
                    }
                    incoming.flip();
                    SSLEngineResult unwrapped = engine.unwrap(incoming, application);
                    incoming.compact();
                    if (unwrapped.getStatus() == SSLEngineResult.Status.BUFFER_UNDERFLOW) {
                        int offset = incoming.position();
                        int count = socket.getInputStream().read(incoming.array(), offset, incoming.remaining());
                        if (count < 0) throw new SSLException("TLS peer closed");
                        incoming.position(offset + count);
                    } else if (unwrapped.getStatus() != SSLEngineResult.Status.OK) {
                        throw new SSLException(unwrapped.toString());
                    }
                    break;
                case NOT_HANDSHAKING:
                    return;
                default:
                    throw new SSLException("unexpected handshake state " + engine.getHandshakeStatus());
            }
        }
        throw new SSLException("TLS handshake stalled");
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
    void postQuantumPolicyReachesStreamsClientsAndProbe() throws Exception {
        Properties props = sslProps();
        HybridSslEngineFactory.configurePolicy(props, null, null, "true");
        props.setProperty("application.id", "pq-test");
        StreamsConfig streams = new StreamsConfig(props);
        for (java.util.Map<String, Object> clientProps : java.util.Arrays.asList(
                streams.getMainConsumerConfigs("group", "client", 0),
                streams.getRestoreConsumerConfigs("client"),
                streams.getGlobalConsumerConfigs("client"),
                streams.getProducerConfigs("client"),
                streams.getAdminConfigs("client"))) {
            assertEquals(HybridMldsaSslEngineFactory.class.getName(), clientProps.get("ssl.engine.factory.class"));
            assertEquals("BCJSSE", clientProps.get("ssl.provider"));
            assertEquals("X.509", clientProps.get("ssl.keymanager.algorithm"));
        }
        java.lang.reflect.Method method = PartitionDedupApp.class.getDeclaredMethod("createAdminProps", Properties.class);
        method.setAccessible(true);
        Properties probe = (Properties) method.invoke(null, props);
        assertEquals(HybridMldsaSslEngineFactory.class.getName(), probe.getProperty("ssl.engine.factory.class"));
        assertEquals("BCJSSE", probe.getProperty("ssl.provider"));
        assertEquals("X.509", probe.getProperty("ssl.keymanager.algorithm"));
    }

        @Test
        void mldsaAndPostQuantumPolicyValidation() {
            assertThrows(IllegalArgumentException.class,
                    () -> HybridSslEngineFactory.configurePolicy(sslProps(), null, "invalid", null));
            assertThrows(IllegalArgumentException.class,
                    () -> HybridSslEngineFactory.configurePolicy(new Properties(), null, "true", null));
            assertThrows(IllegalArgumentException.class,
                    () -> HybridSslEngineFactory.configurePolicy(sslProps(), "false", null, "true"));
            assertThrows(IllegalArgumentException.class,
                    () -> HybridSslEngineFactory.configurePolicy(sslProps(), null, "false", "true"));
            Properties plain = new Properties();
            HybridSslEngineFactory.configurePolicy(plain, null, null, "true");
            assertFalse(plain.containsKey("ssl.engine.factory.class"));
            plain.setProperty("producer.security.protocol", "SSL");
            assertThrows(IllegalArgumentException.class,
                    () -> HybridSslEngineFactory.configurePolicy(plain, null, null, "true"));
        }

        @Test
        void mldsaBrokerPolicyPreservesTrustAndHostnameValidation() throws Exception {
            Properties props = sslProps();
            HybridSslEngineFactory.configurePolicy(props, null, "true", null);
            Path mldsa = Paths.get("target", "mldsa-test-" + UUID.randomUUID() + ".p12");
            Path rsa = Paths.get("target", "mldsa-rsa-test-" + UUID.randomUUID() + ".p12");
            try {
                makeStore(mldsa, "ML-DSA-65");
                makeStore(rsa, "RSA");
                props.setProperty("ssl.truststore.location", mldsa.toAbsolutePath().toString());
                props.setProperty("ssl.truststore.password", "changeit");
                props.setProperty("ssl.truststore.type", "PKCS12");
                MldsaSslEngineFactory factory = new MldsaSslEngineFactory();
                factory.configure(new AdminClientConfig(props).values());
                try {
                    handshake(factory.createClientSslEngine("localhost", 9092, "HTTPS"), server(serverContext(mldsa), null));
                    assertThrows(SSLException.class, () -> handshake(
                            factory.createClientSslEngine("wrong.example", 9092, "HTTPS"), server(serverContext(mldsa), null)));
                    assertThrows(SSLException.class, () -> handshake(
                            factory.createClientSslEngine("localhost", 9092, "HTTPS"), server(serverContext(rsa), null)));
                } finally {
                    factory.close();
                }
                Properties pq = sslProps();
                HybridSslEngineFactory.configurePolicy(pq, null, null, "true");
                pq.setProperty("ssl.truststore.location", mldsa.toAbsolutePath().toString());
                pq.setProperty("ssl.truststore.password", "changeit");
                pq.setProperty("ssl.truststore.type", "PKCS12");
                HybridMldsaSslEngineFactory combined = new HybridMldsaSslEngineFactory();
                combined.configure(new AdminClientConfig(pq).values());
                try {
                    handshake(combined.createClientSslEngine("localhost", 9092, "HTTPS"),
                            server(serverContext(mldsa), "X25519MLKEM768"));
                    assertThrows(SSLException.class, () -> handshake(
                            combined.createClientSslEngine("localhost", 9092, "HTTPS"),
                            server(serverContext(mldsa), "x25519")));
                } finally {
                    combined.close();
                }
                props.setProperty("ssl.truststore.location", rsa.toAbsolutePath().toString());
                MldsaSslEngineFactory rsaFactory = new MldsaSslEngineFactory();
                rsaFactory.configure(new AdminClientConfig(props).values());
                try {
                    SSLEngine client = rsaFactory.createClientSslEngine("localhost", 9092, "HTTPS");
                    SSLEngine server = server(serverContext(rsa), null);
                    assertThrows(SSLException.class, () -> handshake(client, server));
                } finally {
                    rsaFactory.close();
                }
            } finally {
                Files.deleteIfExists(mldsa);
                Files.deleteIfExists(rsa);
            }
        }

        private static void makeStore(Path path, String algorithm) throws Exception {
            java.util.List<String> command = new java.util.ArrayList<>(java.util.Arrays.asList(
                    Paths.get(System.getProperty("java.home"), "bin", "keytool").toString(),
                    "-genkeypair", "-alias", "server", "-keyalg", algorithm,
                    "-dname", "CN=localhost", "-ext", "SAN=dns:localhost",
                    "-validity", "1", "-storetype", "PKCS12", "-keystore", path.toString(),
                    "-storepass", "changeit", "-keypass", "changeit", "-noprompt"));
            if (algorithm.startsWith("ML-DSA")) {
                command.addAll(java.util.Arrays.asList("-sigalg", algorithm, "-providerclass",
                        "org.bouncycastle.jce.provider.BouncyCastleProvider", "-providerpath",
                        Paths.get(org.bouncycastle.jce.provider.BouncyCastleProvider.class
                                .getProtectionDomain().getCodeSource().getLocation().toURI()).toString()));
            }
            Process keytool = new ProcessBuilder(command).redirectErrorStream(true).start();
            byte[] output = readAll(keytool.getInputStream());
            assertEquals(0, keytool.waitFor(), new String(output, java.nio.charset.StandardCharsets.UTF_8));
        }

        private static SSLContext serverContext(Path store) throws Exception {
            KeyStore keys = KeyStore.getInstance("PKCS12", "BC");
            try (InputStream input = Files.newInputStream(store)) {
                keys.load(input, "changeit".toCharArray());
            }
            KeyManagerFactory managers = KeyManagerFactory.getInstance("X.509", "BCJSSE");
            managers.init(keys, "changeit".toCharArray());
            SSLContext context = SSLContext.getInstance("TLSv1.3", "BCJSSE");
            context.init(managers.getKeyManagers(), null, null);
            return context;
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
        if (group != null && !(server instanceof org.bouncycastle.jsse.BCSSLEngine)) {
            SSLParameters.class.getMethod("setNamedGroups", String[].class).invoke(params, (Object) new String[] {group});
        }
        params.setProtocols(new String[] {"TLSv1.3"});
        server.setSSLParameters(params);
        if (server instanceof org.bouncycastle.jsse.BCSSLEngine) {
            org.bouncycastle.jsse.BCSSLEngine bc = (org.bouncycastle.jsse.BCSSLEngine) server;
            org.bouncycastle.jsse.BCSSLParameters bcParams = bc.getParameters();
            if (group != null) {
                bcParams.setNamedGroups(new String[] {group});
            }
            bcParams.setSignatureSchemes(new String[] {"mldsa44", "mldsa65", "mldsa87",
                    "rsa_pss_rsae_sha256", "rsa_pss_rsae_sha384", "rsa_pss_rsae_sha512",
                    "rsa_pkcs1_sha256", "rsa_pkcs1_sha384", "rsa_pkcs1_sha512"});
            bc.setParameters(bcParams);
        }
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
