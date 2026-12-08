package configure

import (
	"strings"
	"testing"
)

func defaults(t *testing.T) Values {
	t.Helper()
	v := Values{}
	for _, c := range Components() {
		v[c.Name] = c.Defaults()
	}
	return v
}

func hasIssue(issues []Issue, warning bool, text string, ref Ref) bool {
	for _, i := range issues {
		if i.Warning != warning || !strings.Contains(i.Message, text) {
			continue
		}
		for _, r := range i.Refs {
			if r == ref {
				return true
			}
		}
	}
	return false
}

func errorsOnly(issues []Issue) []Issue {
	var out []Issue
	for _, i := range issues {
		if !i.Warning {
			out = append(out, i)
		}
	}
	return out
}

func TestDefaultsAreCompatible(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatalf("defaults must be compatible: %v", errs)
	}
}

func TestResendTimeRangeMustBeOrdered(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["resend"]["from"] = "2026-02-01T00:00:00Z"
	v["resend"]["to"] = "2026-01-01T00:00:00Z"
	if !hasIssue(Check(v), false, "earlier", Ref{"resend", "to"}) {
		t.Fatal("reversed resend timestamps were accepted")
	}
	v["resend"]["to"] = ""
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatalf("empty cutoff must retain the runtime's now behavior: %v", errs)
	}
}

func TestKafkaTLSRequiresCertificateKeyAndCA(t *testing.T) {
	v := defaults(t)
	v["upstream"]["source"], v["upstream"]["topic"] = "kafka", "transfer"
	for _, component := range []string{"upstream", "resend", "downstream", "create"} {
		v[component]["caFile"] = "/certs/ca.crt"
		if !hasIssue(Check(v), false, "Kafka TLS requires", Ref{component, "certFile"}) {
			t.Errorf("%s accepted a CA-only configuration unsupported by the runtime", component)
		}
		v[component]["certFile"], v[component]["keyFile"] = "/certs/client.crt", "/certs/client.key"
	}
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatalf("complete TLS settings rejected: %v", errs)
	}
}

func TestSharedSettingsMustMatch(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["downstream"]["targetPort"] = "1235"
	v["upstream"]["targetPort"] = "1234"
	v["upstream"]["transport"] = "udp"
	v["downstream"]["transport"] = "tcp"
	issues := Check(v)
	if !hasIssue(issues, false, "targetPort", Ref{"downstream", "targetPort"}) {
		t.Fatalf("port mismatch not reported: %v", issues)
	}
	if !hasIssue(issues, false, "transport", Ref{"upstream", "transport"}) {
		t.Fatalf("transport mismatch not reported: %v", issues)
	}
	v = defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["create"]["topic"] = "holes"
	if !hasIssue(Check(v), false, "gap topic", Ref{"dedup", "GAP_TOPIC"}) {
		t.Fatal("gap topic mismatch not reported")
	}
}

func TestSharedListCoversPairedSettings(t *testing.T) {
	names := map[string]bool{}
	for _, s := range SharedSettings() {
		names[s.Name] = true
		for _, r := range s.Refs {
			if Find(r.Component).Setting(r.Key) == nil {
				t.Errorf("shared %s refers to unknown %s.%s", s.Name, r.Component, r.Key)
			}
		}
	}
	for _, want := range []string{"transport", "targetPort", "udpAuthEnabled", "udpAuthRecipientDN", "tcpAckMode", "sourceIdEnabled", "sourceId", "gapTopic", "rawTopicPrefix"} {
		if !names[want] {
			t.Errorf("shared setting %s missing", want)
		}
	}
}

func TestReceiverCapacityMustCoverSender(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["upstream"]["maxNrMessages"] = "8192"
	v["downstream"]["maxNrMessages"] = "4096"
	if !hasIssue(Check(v), false, "maxNrMessages", Ref{"downstream", "maxNrMessages"}) {
		t.Fatal("maxNrMessages capacity not checked")
	}
	v["downstream"]["maxNrMessages"] = "16384"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatalf("larger receiver limit is valid: %v", errs)
	}

	v = defaults(t)
	v["upstream"]["topic"] = "transfer"
	for _, c := range []string{"upstream", "downstream", "resend"} {
		v[c]["udpAuthEnabled"] = "true"
	}
	v["resend"]["udpAuthMaxExchangeBytes"] = "65536"
	if !hasIssue(Check(v), false, "udpAuthMaxExchangeBytes", Ref{"resend", "udpAuthMaxExchangeBytes"}) {
		t.Fatal("exchange size capacity not checked")
	}
	v["resend"]["udpAuthMaxExchangeBytes"] = "8192"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatalf("smaller sender limit is valid: %v", errs)
	}
}

func TestDedupMustSubscribeToDownstreamOutput(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "logs,metrics"
	v["dedup"]["RAW_TOPICS"] = "logs"
	if !hasIssue(Check(v), false, "metrics", Ref{"dedup", "RAW_TOPICS"}) {
		t.Fatalf("missing dedup topic not reported: %v", Check(v))
	}
	v["dedup"]["RAW_TOPICS"] = "logs,metrics"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatal(errs)
	}

	// Translations apply upstream and then downstream.
	v["upstream"]["topicTranslations"] = `{"logs":"wire"}`
	v["downstream"]["topicTranslations"] = `{"wire":"landed"}`
	v["dedup"]["RAW_TOPICS"] = "landed,metrics"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatal(errs)
	}

	// Source-ID mode bypasses downstream translations.
	for _, c := range []string{"upstream", "downstream", "resend", "dedup"} {
		s := SharedByName("sourceIdEnabled")
		for _, r := range s.Refs {
			if r.Component == c {
				v[c][r.Key] = "true"
			}
		}
	}
	v["upstream"]["sourceId"] = "site1"
	v["resend"]["sourceId"] = "site1"
	v["dedup"]["RAW_TOPICS"] = "raw-site1-wire,raw-site1-metrics"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatal(errs)
	}
	v["dedup"]["RAW_TOPICS"] = "raw-site1-*"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatal(errs)
	}
	v["dedup"]["RAW_TOPICS"] = "raw-other-*"
	if !hasIssue(Check(v), false, "RAW_TOPICS", Ref{"dedup", "RAW_TOPICS"}) {
		t.Fatal("wrong wildcard not reported")
	}

	v["upstream"]["topic"] = ""
	v["upstream"]["topicPattern"] = "^app-.*"
	v["dedup"]["RAW_TOPICS"] = "raw-site1-*"
	if !hasIssue(Check(v), true, "cannot be verified", Ref{"upstream", "topicPattern"}) {
		t.Fatalf("topicPattern must warn: %v", Check(v))
	}
}

func TestWildcardRequiresSourceMode(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["dedup"]["RAW_TOPICS"] = "raw-*"
	if !hasIssue(Check(v), false, "SOURCE_ID_ENABLED", Ref{"dedup", "RAW_TOPICS"}) {
		t.Fatalf("wildcard without source mode: %v", Check(v))
	}
}

func TestValidateReportsInvalidActiveValues(t *testing.T) {
	v := defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["upstream"]["targetPort"] = "notaport"
	if !hasIssue(Check(v), false, "targetPort", Ref{"upstream", "targetPort"}) {
		t.Fatal("invalid value not reported")
	}
	// Inactive settings are not validated: they are only preserved.
	v = defaults(t)
	v["upstream"]["topic"] = "transfer"
	v["upstream"]["tcpTLSPinIdleSeconds"] = "bogus"
	if errs := errorsOnly(Check(v)); len(errs) != 0 {
		t.Fatalf("inactive TCP setting validated for UDP: %v", errs)
	}
}
