package nu.sitia.airgap.streams;

import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.nio.ByteBuffer;
import java.security.GeneralSecurityException;
import java.util.Arrays;
import java.util.Locale;
import java.util.Properties;
import javax.net.ssl.SSLContext;
import javax.net.ssl.SSLEngine;
import javax.net.ssl.SSLEngineResult;
import javax.net.ssl.SSLException;
import javax.net.ssl.SSLParameters;
import org.apache.kafka.common.security.ssl.DefaultSslEngineFactory;

/** Kafka's default trust/key handling with a hybrid-only JSSE client engine. */
public final class HybridSslEngineFactory extends DefaultSslEngineFactory {
    private static final String SETTING = "AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE";
    private static final String GROUP = "X25519MLKEM768";
    private static final int GROUP_ID = 0x11ec;

    static void configurePolicy(Properties props, String value) {
        if (value == null || value.equals("false")) {
            return;
        }
        if (!value.equals("true")) {
            throw new IllegalArgumentException(SETTING + " must be true or false");
        }
        String protocol = props.getProperty("security.protocol", "PLAINTEXT");
        if (!"SSL".equals(protocol) && !"SASL_SSL".equals(protocol)) {
            throw new IllegalArgumentException(SETTING + " requires Kafka security.protocol=SSL or SASL_SSL");
        }
        for (String key : props.stringPropertyNames()) {
            String lower = key.toLowerCase(Locale.ROOT);
            if (lower.contains(".ssl.") || lower.contains(".security.") || lower.contains(".sasl.")) {
                throw new IllegalArgumentException(SETTING + " disallows client-prefixed security settings: " + key);
            }
        }
        rejectOverride(props, "ssl.engine.factory.class", HybridSslEngineFactory.class.getName());
        rejectOverride(props, "ssl.provider", "SunJSSE");
        rejectOverride(props, "ssl.protocol", "TLSv1.3");
        rejectOverride(props, "ssl.enabled.protocols", "TLSv1.3");
        if (props.containsKey("security.providers")) {
            throw new IllegalArgumentException(SETTING + " disallows custom security.providers");
        }
        verifyRuntime();
        props.setProperty("ssl.engine.factory.class", HybridSslEngineFactory.class.getName());
        props.setProperty("ssl.provider", "SunJSSE");
        props.setProperty("ssl.protocol", "TLSv1.3");
        props.setProperty("ssl.enabled.protocols", "TLSv1.3");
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

    private static void applyPolicy(SSLEngine engine) {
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
            verifyClientHello(output);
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

    private static void verifyClientHello(ByteBuffer b) {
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
            while (b.hasRemaining()) {
                int type = u16(b);
                int length = u16(b);
                if (length > b.remaining()) throw unsupported(null);
                ByteBuffer ext = b.slice();
                ext.limit(length);
                skip(b, length);
                if (type == 10) {
                    if (groups || u16(ext) != 2 || u16(ext) != GROUP_ID || ext.hasRemaining()) throw unsupported(null);
                    groups = true;
                } else if (type == 51) {
                    int sharesLength = u16(ext);
                    if (share || sharesLength != ext.remaining() || u16(ext) != GROUP_ID) throw unsupported(null);
                    skip(ext, u16(ext));
                    if (ext.hasRemaining()) throw unsupported(null);
                    share = true;
                }
            }
            if (!groups || !share) throw unsupported(null);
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
