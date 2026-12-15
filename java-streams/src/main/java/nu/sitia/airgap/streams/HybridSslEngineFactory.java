package nu.sitia.airgap.streams;

import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.nio.ByteBuffer;
import java.security.GeneralSecurityException;
import java.security.Provider;
import java.security.Security;
import java.util.Arrays;
import java.util.Locale;
import java.util.Properties;
import javax.net.ssl.SSLContext;
import javax.net.ssl.KeyManagerFactory;
import javax.net.ssl.SSLEngine;
import javax.net.ssl.SSLEngineResult;
import javax.net.ssl.SSLException;
import javax.net.ssl.SSLParameters;
import org.apache.kafka.common.security.ssl.DefaultSslEngineFactory;
import org.bouncycastle.jce.provider.BouncyCastleProvider;
import org.bouncycastle.jsse.provider.BouncyCastleJsseProvider;

/** Kafka's default trust/key handling with a hybrid-only JSSE client engine. */
public final class HybridSslEngineFactory extends DefaultSslEngineFactory {
    private static final String SETTING = "AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE";
    private static final String MLDSA_SETTING = "AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER";
    private static final String PQ_SETTING = "AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY";
    private static final String GROUP = "X25519MLKEM768";
    private static final int GROUP_ID = 0x11ec;

    static void configurePolicy(Properties props, String value) {
        configurePolicy(props, value, null, null);
    }

    private static boolean booleanSetting(String name, String value) {
        if (value == null || value.equals("false")) {
            return false;
        }
        if (!value.equals("true")) {
            throw new IllegalArgumentException(name + " must be true or false");
        }
        return true;
    }

    static void configurePolicy(Properties props, String hybridValue, String mldsaValue, String pqValue) {
        boolean hybrid = booleanSetting(SETTING, hybridValue);
        boolean mldsa = booleanSetting(MLDSA_SETTING, mldsaValue);
        boolean pq = booleanSetting(PQ_SETTING, pqValue);
        if (!hybrid && !mldsa && !pq) {
            return;
        }
        if (pq && ("false".equals(hybridValue) || "false".equals(mldsaValue))) {
            throw new IllegalArgumentException(PQ_SETTING + " conflicts with an explicitly disabled PQ policy");
        }
        String protocol = props.getProperty("security.protocol", "PLAINTEXT");
        for (String key : props.stringPropertyNames()) {
            String lower = key.toLowerCase(Locale.ROOT);
            if (lower.contains(".ssl.") || lower.contains(".security.") || lower.contains(".sasl.")) {
                throw new IllegalArgumentException("PQ TLS policy disallows client-prefixed security settings: " + key);
            }
        }
        boolean tls = "SSL".equals(protocol) || "SASL_SSL".equals(protocol);
        if (!tls) {
            if (hybrid || mldsa) {
                throw new IllegalArgumentException((hybrid ? SETTING : MLDSA_SETTING)
                        + " requires Kafka security.protocol=SSL or SASL_SSL");
            }
            return;
        }
        hybrid |= pq;
        mldsa |= pq;
        String factory = hybrid && mldsa ? HybridMldsaSslEngineFactory.class.getName()
                : hybrid ? HybridSslEngineFactory.class.getName() : MldsaSslEngineFactory.class.getName();
        rejectOverride(props, "ssl.engine.factory.class", factory);
        String provider = mldsa ? "BCJSSE" : "SunJSSE";
        rejectOverride(props, "ssl.provider", provider);
        rejectOverride(props, "ssl.protocol", "TLSv1.3");
        rejectOverride(props, "ssl.enabled.protocols", "TLSv1.3");
        if (props.containsKey("security.providers")) {
            throw new IllegalArgumentException(SETTING + " disallows custom security.providers");
        }
        if (mldsa) {
            registerProviders();
            rejectOverride(props, "ssl.keymanager.algorithm", "X.509");
            try {
                if (!"BCJSSE".equals(KeyManagerFactory.getInstance("X.509").getProvider().getName())) {
                    throw new IllegalStateException("ML-DSA policy requires the BCJSSE X.509 key manager");
                }
            } catch (GeneralSecurityException e) {
                throw new IllegalStateException("BCJSSE X.509 key manager is unavailable", e);
            }
            props.setProperty("ssl.keymanager.algorithm", "X.509");
        }
        if (hybrid && !mldsa) {
            verifyRuntime();
        }
        if (mldsa) {
            verifyBcRuntime(hybrid);
        }
        props.setProperty("ssl.engine.factory.class", factory);
        props.setProperty("ssl.provider", provider);
        props.setProperty("ssl.protocol", "TLSv1.3");
        props.setProperty("ssl.enabled.protocols", "TLSv1.3");
    }

    private static synchronized void registerProviders() {
        Provider bc = Security.getProvider("BC");
        if (bc == null) {
            bc = new BouncyCastleProvider();
            Security.addProvider(bc);
        }
        if (!(bc instanceof BouncyCastleProvider)) {
            throw new IllegalStateException("BC provider name is occupied by a different provider");
        }
        Provider jsse = Security.getProvider("BCJSSE");
        if (jsse == null) {
            Security.addProvider(new BouncyCastleJsseProvider(bc));
            jsse = Security.getProvider("BCJSSE");
        }
        if (!(jsse instanceof BouncyCastleJsseProvider)) {
            throw new IllegalStateException("BCJSSE provider name is occupied by a different provider");
        }
    }

    private static void verifyBcRuntime(boolean hybrid) {
        try {
            SSLContext context = SSLContext.getInstance("TLSv1.3", "BCJSSE");
            context.init(null, null, null);
            SSLEngine engine = context.createSSLEngine("localhost", 443);
            engine.setUseClientMode(true);
            MldsaSslEngineFactory.applyMldsaPolicy(engine);
            if (hybrid) {
                HybridMldsaSslEngineFactory.applyHybridPolicy(engine);
            }
            engine.beginHandshake();
            ByteBuffer output = ByteBuffer.allocate(65536);
            SSLEngineResult result = engine.wrap(ByteBuffer.allocate(0), output);
            if (result.getStatus() != SSLEngineResult.Status.OK) {
                throw new IllegalStateException("BCJSSE cannot enforce the requested PQ TLS policy");
            }
            output.flip();
            verifyClientHello(output, hybrid, true);
        } catch (GeneralSecurityException | SSLException e) {
            throw new IllegalStateException("BCJSSE cannot enforce the requested PQ TLS policy", e);
        }
    }

    private static void rejectOverride(Properties props, String key, String allowed) {
        String configured = props.getProperty(key);
        if (configured != null && !allowed.equals(configured.trim())) {
            throw new IllegalArgumentException(SETTING + " requires " + key + "=" + allowed);
        }
    }

    private static IllegalStateException unsupported(Throwable cause) {
        return new IllegalStateException(SETTING + " requires SunJSSE TLS 1.3 with working "
                + GROUP + " support; this JVM/provider cannot enforce it", cause);
    }

    static void applyPolicy(SSLEngine engine) {
        try {
            SSLParameters params = engine.getSSLParameters();
            Method setter = SSLParameters.class.getMethod("setNamedGroups", String[].class);
            setter.invoke(params, (Object) new String[] { GROUP });
            params.setProtocols(new String[] { "TLSv1.3" });
            engine.setSSLParameters(params);
            Method getter = SSLParameters.class.getMethod("getNamedGroups");
            if (!Arrays.equals(new String[] { GROUP }, (String[]) getter.invoke(engine.getSSLParameters()))) {
                throw unsupported(null);
            }
        } catch (NoSuchMethodException | IllegalAccessException | InvocationTargetException | IllegalArgumentException e) {
            throw unsupported(e);
        }
    }

    private static void verifyRuntime() {
        try {
            SSLContext context = SSLContext.getInstance("TLSv1.3", "SunJSSE");
            context.init(null, null, null);
            SSLEngine engine = context.createSSLEngine("localhost", 443);
            engine.setUseClientMode(true);
            applyPolicy(engine);
            engine.beginHandshake();
            ByteBuffer output = ByteBuffer.allocate(65536);
            SSLEngineResult result = engine.wrap(ByteBuffer.allocate(0), output);
            if (result.getStatus() != SSLEngineResult.Status.OK) {
                throw unsupported(null);
            }
            // Some providers accept unknown named groups but silently omit them.
            output.flip();
            verifyClientHello(output, true, false);
        } catch (GeneralSecurityException | SSLException e) {
            throw unsupported(e);
        }
    }

    private static int u8(ByteBuffer b) {
        return b.get() & 0xff;
    }

    private static int u16(ByteBuffer b) {
        return b.getShort() & 0xffff;
    }

    private static void skip(ByteBuffer b, int length) {
        if (length < 0 || length > b.remaining()) {
            throw unsupported(null);
        }
        b.position(b.position() + length);
    }

    private static void verifyClientHello(ByteBuffer b, boolean requireHybrid, boolean requireMldsa) {
        try {
            if (u8(b) != 22) throw unsupported(null);
            skip(b, 2);
            int recordLength = u16(b);
            if (recordLength != b.remaining() || u8(b) != 1) throw unsupported(null);
            int handshakeLength = (u8(b) << 16) | (u8(b) << 8) | u8(b);
            if (handshakeLength != b.remaining()) throw unsupported(null);
            skip(b, 34);
            skip(b, u8(b));
            skip(b, u16(b));
            skip(b, u8(b));
            int extensions = u16(b);
            if (extensions != b.remaining()) throw unsupported(null);
            boolean groups = false;
            boolean share = false;
            boolean mldsa = false;
            boolean signaturesSeen = false;
            while (b.hasRemaining()) {
                int type = u16(b);
                int length = u16(b);
                if (length > b.remaining()) throw unsupported(null);
                ByteBuffer ext = b.slice();
                ext.limit(length);
                skip(b, length);
                if (type == 13 && requireMldsa) {
                    if (signaturesSeen || u16(ext) != ext.remaining() || ext.remaining() % 2 != 0) throw unsupported(null);
                    signaturesSeen = true;
                    while (ext.hasRemaining()) {
                        int scheme = u16(ext);
                        mldsa |= scheme == 0x0904 || scheme == 0x0905 || scheme == 0x0906;
                    }
                } else if (type == 10 && requireHybrid) {
                    if (groups || u16(ext) != 2 || u16(ext) != GROUP_ID || ext.hasRemaining()) throw unsupported(null);
                    groups = true;
                } else if (type == 51 && requireHybrid) {
                    int sharesLength = u16(ext);
                    if (share || sharesLength != ext.remaining() || u16(ext) != GROUP_ID) throw unsupported(null);
                    skip(ext, u16(ext));
                    if (ext.hasRemaining()) throw unsupported(null);
                    share = true;
                }
            }
            if ((requireHybrid && (!groups || !share)) || (requireMldsa && !mldsa)) throw unsupported(null);
        } catch (java.nio.BufferUnderflowException | IllegalArgumentException e) {
            throw unsupported(e);
        }
    }

    @Override
    public SSLEngine createClientSslEngine(String peerHost, int peerPort, String endpointIdentification) {
        SSLEngine engine = super.createClientSslEngine(peerHost, peerPort, endpointIdentification);
        applyPolicy(engine);
        return engine;
    }
}
