package udpauthdocker

import (
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sitia.nu/airgap/src/udpauth"
)

func TestExperimentalHybridProcesses(t *testing.T) {
	for _, mode := range []string{"encryption-only", "authenticated"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			sender, receiver := hybridConfigs(t, mode)
			topic := f.topic("hybrid")
			f.createTopics(t, topic, f.dest)
			port := freeUDPPort(t)
			down := f.downstream(t, "tc65-down", port, fmt.Sprintf(`{"%s":"%s"}`, topic, f.dest), receiver)
			down.waitLog(t, "hybrid UDP is experimental", 10*time.Second)
			f.produce(t, topic, "hybrid", 0, 5)
			up := f.upstream(t, "tc65-up", topic, port, sender)
			up.waitLog(t, "hybrid UDP is experimental", 10*time.Second)
			f.waitReceived(t, values("hybrid", 0, 5), 60*time.Second)
			gaps := filepath.Join(t.TempDir(), "gaps.json")
			if err := os.WriteFile(gaps, fmt.Appendf(nil, `{"type":"all","results":[{"topic":"%s","partition":0,"gaps":[[0,2]]}]}`, topic), 0600); err != nil {
				t.Fatal(err)
			}
			resend := start(t, "resend", "tc65-resend", fmt.Sprintf(`id=tc65-resend
nic=lo
targetIP=127.0.0.1
targetPort=%d
bootstrapServers=%s
topic=%s
groupID=%s-resend
resendFileName=%s
from=1970-01-01T00:00:00Z
limit=all
payloadSize=1400
eps=-1
logLevel=INFO
%s`, port, f.broker, topic, topic, gaps, sender))
			resend.waitLog(t, "hybrid UDP is experimental", 10*time.Second)
			if err := resend.wait(t, 60*time.Second); err != nil {
				t.Fatalf("resend failed: %v", err)
			}
			f.waitReceived(t, map[string]int{"hybrid-0": 2, "hybrid-1": 2, "hybrid-2": 2}, 30*time.Second)
		})
	}
}

func TestExperimentalHybridUDPThroughput(t *testing.T) {
	for _, mode := range []string{"encryption-only", "authenticated"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			sender, receiver := hybridConfigs(t, mode)
			runUDPThroughput(t, f, "TC65_UDP_PERF", mode, sender, receiver)
		})
	}
}

func hybridConfigs(t *testing.T, mode string) (string, string) {
	t.Helper()
	dirs := mkdirs(t, t.TempDir(), "recipient", "identity", "trust")
	public, private, err := udpauth.GenerateHybridRecipientKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	publicPath := filepath.Join(dirs["recipient"], "recipient.pub")
	privatePath := filepath.Join(dirs["recipient"], "recipient.key")
	if err := os.WriteFile(publicPath, public, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privatePath, private, 0600); err != nil {
		t.Fatal(err)
	}
	common := "udpAuthEnabled=true\nudpAuthCryptoProfile=hybrid-experimental\nudpAuthImportEnabled=false\nudpAuthMode=" + mode + "\n"
	sender := common + "udpAuthRecipientPublicKeyFile=" + publicPath + "\nudpAuthPreannounceSeconds=1\nudpAuthExchangeIntervalSeconds=1\n"
	receiver := common + "udpAuthRecipientPrivateKeyFile=" + privatePath + "\n"
	if mode == "authenticated" {
		key, err := mldsa.GenerateKey(mldsa.MLDSA65())
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{
			SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "tc65-upstream", Organization: []string{"TC65"}},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
		}
		cert, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		secret, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
		certPath := filepath.Join(dirs["identity"], "sender.crt")
		if err := os.WriteFile(certPath, certPEM, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirs["identity"], "sender.key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dirs["trust"], "sender.crt"), certPEM, 0644); err != nil {
			t.Fatal(err)
		}
		dn := subject(t, certPath)
		allowlist := filepath.Join(dirs["trust"], "allowlist")
		if err := os.WriteFile(allowlist, []byte(dn+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		sender += "udpAuthSenderDN=" + dn + "\nudpAuthIdentityDir=" + dirs["identity"] + "\n"
		receiver += "udpAuthSenderTrustMode=pin\nudpAuthSenderTrustDir=" + dirs["trust"] + "\nudpAuthSenderAllowlistFile=" + allowlist + "\n"
	}
	return sender, receiver
}
