package nu.sitia.airgap.streams;

import javax.net.ssl.SSLEngine;
import org.apache.kafka.common.security.ssl.MldsaTrustSslEngineFactory;
import org.bouncycastle.jsse.BCSSLEngine;
import org.bouncycastle.jsse.BCSSLParameters;

/** Kafka's usual TLS configuration with an ML-DSA broker leaf requirement. */
public class MldsaSslEngineFactory extends MldsaTrustSslEngineFactory {
    @Override
    public SSLEngine createClientSslEngine(String peerHost, int peerPort, String endpointIdentification) {
        SSLEngine engine = super.createClientSslEngine(peerHost, peerPort, endpointIdentification);
        applyMldsaPolicy(engine);
        return engine;
    }

    static void applyMldsaPolicy(SSLEngine engine) {
        if (!(engine instanceof BCSSLEngine)) {
            throw new IllegalStateException("ML-DSA policy requires a BCJSSE engine");
        }
        BCSSLEngine bc = (BCSSLEngine) engine;
        BCSSLParameters parameters = bc.getParameters();
        parameters.setSignatureSchemes(new String[] { "mldsa44", "mldsa65", "mldsa87",
                "ed25519", "ed448", "ecdsa_secp256r1_sha256", "ecdsa_secp384r1_sha384",
                "ecdsa_secp521r1_sha512", "rsa_pss_rsae_sha256", "rsa_pss_rsae_sha384",
                "rsa_pss_rsae_sha512", "rsa_pss_pss_sha256", "rsa_pss_pss_sha384",
                "rsa_pss_pss_sha512", "rsa_pkcs1_sha256", "rsa_pkcs1_sha384", "rsa_pkcs1_sha512" });
        bc.setParameters(parameters);
    }
}
