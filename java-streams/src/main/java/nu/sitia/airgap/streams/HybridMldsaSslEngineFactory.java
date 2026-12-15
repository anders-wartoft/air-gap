package nu.sitia.airgap.streams;

import javax.net.ssl.SSLEngine;
import org.bouncycastle.jsse.BCSSLEngine;
import org.bouncycastle.jsse.BCSSLParameters;

/** Requires both hybrid key exchange and an ML-DSA broker leaf. */
public final class HybridMldsaSslEngineFactory extends MldsaSslEngineFactory {
    @Override
    public SSLEngine createClientSslEngine(String peerHost, int peerPort, String endpointIdentification) {
        SSLEngine engine = super.createClientSslEngine(peerHost, peerPort, endpointIdentification);
        applyHybridPolicy(engine);
        return engine;
    }

    static void applyHybridPolicy(SSLEngine engine) {
        if (!(engine instanceof BCSSLEngine)) {
            throw new IllegalStateException("hybrid ML-DSA policy requires a BCJSSE engine");
        }
        BCSSLEngine bc = (BCSSLEngine) engine;
        BCSSLParameters parameters = bc.getParameters();
        parameters.setNamedGroups(new String[] { "X25519MLKEM768" });
        parameters.setEarlyKeyShares(new String[] { "X25519MLKEM768" });
        parameters.setProtocols(new String[] { "TLSv1.3" });
        bc.setParameters(parameters);
        if (!java.util.Arrays.equals(new String[] { "X25519MLKEM768" }, bc.getParameters().getNamedGroups())) {
            throw new IllegalStateException("BCJSSE cannot enforce hybrid key exchange");
        }
    }
}
