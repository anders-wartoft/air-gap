package resend

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sitia.nu/airgap/src/internal/udpauthtest"
	"sitia.nu/airgap/src/udpauth"
)

func writeResendProperties(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "resend.properties")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validResendUDPAuth = "udpAuthEnabled=true\n" +
	"udpAuthSenderDN=CN=upstream-1,OU=Diode,O=Example\n" +
	"udpAuthRecipientDN=CN=downstream-1,OU=Diode,O=Example\n" +
	"udpAuthIdentityDir=/etc/airgap/udp-auth/identity\n" +
	"udpAuthRecipientCertDir=/etc/airgap/udp-auth/recipient\n"

func TestRemovedUDPEncryptionConfiguration(t *testing.T) {
	if mode, value, ok := strings.Cut(os.Getenv("AIRGAP_TEST_REMOVED_UDP"), ":"); ok {
		c := defaultConfiguration()
		switch mode {
		case "file":
			os.Args = []string{"resend", writeResendProperties(t, "encryption="+value+"\n")}
			Main("test")
		case "env":
			overrideConfiguration(c)
		case "cli":
			parseCommandLineOverrides([]string{"--encryption=" + value}, c)
		}
		return
	}
	for _, mode := range []string{"file", "env", "cli"} {
		for _, value := range []string{"true", "false"} {
			if mode == "file" && value == "false" {
				continue
			}
			t.Run(mode+"/"+value, func(t *testing.T) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestRemovedUDPEncryptionConfiguration$")
				cmd.Env = append(os.Environ(), "AIRGAP_TEST_REMOVED_UDP="+mode+":"+value)
				if mode == "env" {
					cmd.Env = append(cmd.Env, "AIRGAP_RESEND_ENCRYPTION="+value)
				}
				out, err := cmd.CombinedOutput()
				if value == "true" && (err == nil || !strings.Contains(string(out), "removed legacy")) {
					t.Fatalf("active legacy setting must fail with migration guidance: %v\n%s", err, out)
				}
				if value == "false" && err != nil {
					t.Fatalf("inert legacy setting must remain compatible: %v\n%s", err, out)
				}
			})
		}
	}
}

func TestResendUDPAuthRejectsReceiverOnlySetting(t *testing.T) {
	path := writeResendProperties(t, "udpAuthSenderAllowlistFile=/a\n")
	if _, err := readParameters(path, defaultConfiguration()); err == nil || !strings.Contains(err.Error(), "udpAuthSenderAllowlistFile") {
		t.Fatalf("resend must reject the receiver-only udpAuthSenderAllowlistFile; got %v", err)
	}
}

func TestResendUDPAuthPropertiesEnvironmentAndCommandLine(t *testing.T) {
	c, err := readParameters(writeResendProperties(t, validResendUDPAuth), defaultConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIRGAP_RESEND_UDP_AUTH_PREANNOUNCE_SECONDS", "2")
	c = overrideConfiguration(c)
	c = parseCommandLineOverrides([]string{"--udpAuthExchangeIntervalSeconds=1"}, c)
	a := c.udpAuth
	if !a.Enabled || a.RecipientDN != "CN=downstream-1,OU=Diode,O=Example" || a.PreannounceSeconds != 2 || a.ExchangeIntervalSeconds != 1 {
		t.Fatalf("udpAuth = %+v", a)
	}
	if err := validateUDPAuth(c); err != nil {
		t.Fatal(err)
	}
	if _, err := readParameters(writeResendProperties(t, "encryption=true\n"), defaultConfiguration()); err == nil || !strings.Contains(err.Error(), "removed legacy") {
		t.Fatalf("removed encryption must be rejected even without udpAuth; got %v", err)
	}
}

type resendCapture struct {
	mu   sync.Mutex
	sent [][]byte
}

func (r *resendCapture) SendMessage(m []byte) error { return r.SendMessages([][]byte{m}) }
func (r *resendCapture) SendMessages(ms [][]byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range ms {
		r.sent = append(r.sent, append([]byte(nil), m...))
	}
	return nil
}
func (r *resendCapture) Close() error { return nil }
func (r *resendCapture) snapshot() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]byte(nil), r.sent...)
}

func authResendConfig(t *testing.T, f udpauthtest.Fixture) TransferConfiguration {
	t.Helper()
	conf := baseResendConfig()
	conf.udpAuth = f.Sender
	conf.resendFileName = filepath.Join(t.TempDir(), "gaps.json")
	if err := os.WriteFile(conf.resendFileName, []byte(`{"type":"all","results":[{"topic":"topic","partition":0,"gaps":[[1,1]]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	conf.to = "9999-12-31T23:59:59Z"
	return conf
}

func TestResendSendsAuthenticatedData(t *testing.T) {
	f := udpauthtest.Pair(t)
	transport := &resendCapture{}
	done := make(chan struct{})
	go RunResend(&sourceResendKafka{}, transport, authResendConfig(t, f), done)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("resend did not stop")
	}
	r := f.NewReceiver(t)
	found := false
	for _, m := range transport.snapshot() {
		res, err := r.Handle(m)
		if err != nil {
			t.Fatalf("receiver rejected resend datagram: %v", err)
		}
		if res.Kind == udpauth.ResultMessage && res.ID == "topic_0_1" && string(res.Payload) == "recovered" {
			found = true
		}
	}
	if !found {
		t.Fatal("no authenticated recovered event was transmitted")
	}
}

func TestResendPausesWithoutRecipientCertificate(t *testing.T) {
	f := udpauthtest.Pair(t)
	if err := os.Remove(filepath.Join(f.Dirs["up-recip"], "recipient.crt")); err != nil {
		t.Fatal(err)
	}
	transport := &resendCapture{}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go runResend(ctx, &sourceResendKafka{}, transport, authResendConfig(t, f), done)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("resend did not stop after cancellation")
	}
	var statuses string
	for _, m := range transport.snapshot() {
		st, err := udpauth.DecodeStatus(m)
		if err != nil {
			t.Fatalf("only authenticated-envelope STATUS may be sent while paused: %v", err)
		}
		statuses += string(st.Payload)
	}
	if !strings.Contains(statuses, "no usable recipient certificate") {
		t.Fatalf("paused condition must be reported; got %q", statuses)
	}
}
