package org.apache.kafka.common.security.ssl;

import java.io.ByteArrayInputStream;
import java.net.Socket;
import java.security.Key;
import java.security.KeyFactory;
import java.security.KeyStore;
import java.security.KeyStoreException;
import java.security.NoSuchAlgorithmException;
import java.security.PrivateKey;
import java.security.cert.CertificateException;
import java.security.cert.CertificateFactory;
import java.security.cert.X509Certificate;
import java.security.spec.PKCS8EncodedKeySpec;
import java.util.Enumeration;
import javax.net.ssl.SSLEngine;
import javax.net.ssl.TrustManager;
import javax.net.ssl.TrustManagerFactory;
import javax.net.ssl.X509ExtendedTrustManager;
import org.apache.kafka.common.config.types.Password;
import org.apache.kafka.common.errors.InvalidConfigurationException;
import org.bouncycastle.asn1.x509.SubjectPublicKeyInfo;

/**
 * Bridges Kafka's package-private SecurityStore type so the existing trust
 * manager can be wrapped while retaining Kafka's keystore change detection.
 */
public class MldsaTrustSslEngineFactory extends DefaultSslEngineFactory {
    @Override
    protected SecurityStore createKeystore(String type, String path, Password password, Password keyPassword,
            Password privateKey, Password certificateChain) {
        SecurityStore original = super.createKeystore(type, path, password, keyPassword, privateKey, certificateChain);
        if (original == null) {
            return null;
        }
        try {
            KeyStore source = original.get();
            boolean needsConversion = false;
            Enumeration<String> aliases = source.aliases();
            while (aliases.hasMoreElements()) {
                String alias = aliases.nextElement();
                java.security.cert.Certificate certificate = source.getCertificate(alias);
                if (source.isKeyEntry(alias) && certificate != null
                        && mldsaAlgorithm(certificate) != null) {
                    needsConversion = true;
                }
            }
            if (!needsConversion) {
                return original;
            }
            final char[] passwordChars = original.keyPassword() == null ? new char[0] : original.keyPassword();
            KeyStore converted = KeyStore.getInstance("PKCS12", "BC");
            converted.load(null, null);
            CertificateFactory certificates = CertificateFactory.getInstance("X.509", "BC");
            aliases = source.aliases();
            while (aliases.hasMoreElements()) {
                String alias = aliases.nextElement();
                if (!source.isKeyEntry(alias)) {
                    converted.setCertificateEntry(alias, source.getCertificate(alias));
                    continue;
                }
                Key key = source.getKey(alias, original.keyPassword());
                java.security.cert.Certificate[] chain = source.getCertificateChain(alias);
                if (key == null || chain == null || chain.length == 0) {
                    throw new KeyStoreException("client key entry has no private key or certificate chain");
                }
                String algorithm = mldsaAlgorithm(chain[0]);
                if (algorithm != null) {
                    if (!(key instanceof PrivateKey) || key.getEncoded() == null) {
                        throw new KeyStoreException("ML-DSA client key must be exportable in PKCS#8 format");
                    }
                    key = KeyFactory.getInstance(algorithm, "BC")
                            .generatePrivate(new PKCS8EncodedKeySpec(key.getEncoded()));
                    for (int i = 0; i < chain.length; i++) {
                        chain[i] = certificates.generateCertificate(new ByteArrayInputStream(chain[i].getEncoded()));
                    }
                }
                converted.setKeyEntry(alias, key, passwordChars, chain);
            }
            final KeyStore normalized = converted;
            return new SecurityStore() {
                public KeyStore get() { return normalized; }
                public char[] keyPassword() { return passwordChars.clone(); }
                public boolean modified() { return original.modified(); }
            };
        } catch (java.security.GeneralSecurityException | java.io.IOException e) {
            throw new InvalidConfigurationException("Cannot load ML-DSA client keystore", e);
        }
    }

    private static String mldsaAlgorithm(java.security.cert.Certificate certificate) {
        String oid = SubjectPublicKeyInfo.getInstance(certificate.getPublicKey().getEncoded())
                .getAlgorithm().getAlgorithm().getId();
        if ("2.16.840.1.101.3.4.3.17".equals(oid)) return "ML-DSA-44";
        if ("2.16.840.1.101.3.4.3.18".equals(oid)) return "ML-DSA-65";
        if ("2.16.840.1.101.3.4.3.19".equals(oid)) return "ML-DSA-87";
        return null;
    }

    @Override
    protected TrustManager[] getTrustManagers(SecurityStore store, String algorithm)
            throws NoSuchAlgorithmException, KeyStoreException {
        TrustManagerFactory factory;
        try {
            factory = TrustManagerFactory.getInstance(algorithm, "BCJSSE");
        } catch (java.security.NoSuchProviderException e) {
            throw new KeyStoreException("BCJSSE provider is unavailable", e);
        }
        factory.init(store == null ? null : store.get());
        TrustManager[] managers = factory.getTrustManagers();
        int wrapped = 0;
        for (int i = 0; i < managers.length; i++) {
            if (managers[i] instanceof X509ExtendedTrustManager) {
                managers[i] = new MldsaTrustManager((X509ExtendedTrustManager) managers[i]);
                wrapped++;
            } else if (managers[i] instanceof javax.net.ssl.X509TrustManager) {
                throw new KeyStoreException("ML-DSA policy requires an X509ExtendedTrustManager");
            }
        }
        if (wrapped != 1) {
            throw new KeyStoreException("ML-DSA policy requires exactly one X509ExtendedTrustManager");
        }
        return managers;
    }

    private static final class MldsaTrustManager extends X509ExtendedTrustManager {
        private final X509ExtendedTrustManager delegate;

        MldsaTrustManager(X509ExtendedTrustManager delegate) {
            this.delegate = delegate;
        }

        private static void requireMldsa(X509Certificate[] chain) throws CertificateException {
            if (chain == null || chain.length == 0 || chain[0] == null || chain[0].getPublicKey() == null) {
                throw new CertificateException("Kafka broker did not present a leaf public key");
            }
            String algorithm = chain[0].getPublicKey().getAlgorithm();
            if (!"ML-DSA".equals(algorithm) && !"ML-DSA-44".equals(algorithm)
                    && !"ML-DSA-65".equals(algorithm) && !"ML-DSA-87".equals(algorithm)) {
                throw new CertificateException("Kafka broker leaf public key must use ML-DSA");
            }
        }

        @Override
        public void checkServerTrusted(X509Certificate[] chain, String authType) throws CertificateException {
            delegate.checkServerTrusted(chain, authType);
            requireMldsa(chain);
        }

        @Override
        public void checkServerTrusted(X509Certificate[] chain, String authType, Socket socket) throws CertificateException {
            delegate.checkServerTrusted(chain, authType, socket);
            requireMldsa(chain);
        }

        @Override
        public void checkServerTrusted(X509Certificate[] chain, String authType, SSLEngine engine) throws CertificateException {
            delegate.checkServerTrusted(chain, authType, engine);
            requireMldsa(chain);
        }

        @Override
        public void checkClientTrusted(X509Certificate[] chain, String authType) throws CertificateException {
            delegate.checkClientTrusted(chain, authType);
        }

        @Override
        public void checkClientTrusted(X509Certificate[] chain, String authType, Socket socket) throws CertificateException {
            delegate.checkClientTrusted(chain, authType, socket);
        }

        @Override
        public void checkClientTrusted(X509Certificate[] chain, String authType, SSLEngine engine) throws CertificateException {
            delegate.checkClientTrusted(chain, authType, engine);
        }

        @Override
        public X509Certificate[] getAcceptedIssuers() {
            return delegate.getAcceptedIssuers();
        }
    }
}
