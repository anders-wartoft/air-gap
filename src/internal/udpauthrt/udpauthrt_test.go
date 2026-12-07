package udpauthrt

import (
	"errors"
	"strings"
	"testing"
	"time"

	"sitia.nu/airgap/src/udpauth"
)

type reports struct{ list []string }

func (r *reports) add(sev udpauth.Severity, cat udpauth.Category, msg string) {
	r.list = append(r.list, Text(sev, cat, msg))
}

func TestReloadReportsFailureOnceAndRecovery(t *testing.T) {
	var got reports
	results := []error{nil, errors.New("directory unreadable"), errors.New("directory unreadable"), nil, nil}
	r := &Reloader{Reload: func() error { e := results[0]; results = results[1:]; return e }, Report: got.add}
	for range 5 {
		r.Run("periodic")
	}
	want := []string{
		"udpAuth severity=error category=certificate: periodic reload failed: directory unreadable",
		"udpAuth severity=info category=certificate: periodic reload succeeded after failure",
	}
	if strings.Join(got.list, "\n") != strings.Join(want, "\n") {
		t.Fatalf("reports:\n%s", strings.Join(got.list, "\n"))
	}
}

func TestSIGHUPAlwaysReportsOutcome(t *testing.T) {
	var got reports
	r := &Reloader{Reload: func() error { return nil }, Report: got.add}
	r.Run("SIGHUP")
	if len(got.list) != 1 || !strings.Contains(got.list[0], "severity=info") || !strings.Contains(got.list[0], "SIGHUP reload succeeded") {
		t.Fatalf("reports = %q", got.list)
	}
}

func TestImportReportsRejectedMaterial(t *testing.T) {
	var got reports
	s := udpauth.NewSettings(udpauth.RoleReceiver)
	Import(s, got.add)
	if len(got.list) != 0 {
		t.Fatalf("disabled feature must not import: %q", got.list)
	}
	summary := Summarize("/dest", udpauth.ImportReport{Imported: []string{"a"}, Rejected: []string{"bad.pem: encrypted"}})
	if !strings.Contains(summary, "/dest") || !strings.Contains(summary, "imported=1") || !strings.Contains(summary, "bad.pem: encrypted") {
		t.Fatalf("summary = %q", summary)
	}
}

func TestLimiterRepeatsAtIntervalAndPassesChanges(t *testing.T) {
	var got reports
	now := time.Unix(1000, 0)
	l := &Limiter{Interval: time.Minute, Now: func() time.Time { return now }, Next: got.add}
	cert := udpauth.CategoryCertificate
	l.Report(udpauth.SeverityError, cert, "no usable sender certificate")
	l.Report(udpauth.SeverityError, cert, "no usable sender certificate")
	now = now.Add(30 * time.Second)
	l.Report(udpauth.SeverityError, cert, "no usable sender certificate")
	l.Report(udpauth.SeverityWarning, cert, "using expired sender certificate")
	now = now.Add(31 * time.Second)
	l.Report(udpauth.SeverityError, cert, "no usable sender certificate")
	l.Report(udpauth.SeverityInfo, cert, "usable again")
	l.Report(udpauth.SeverityError, cert, "no usable sender certificate")
	if len(got.list) != 5 {
		t.Fatalf("reports:\n%s", strings.Join(got.list, "\n"))
	}
}
