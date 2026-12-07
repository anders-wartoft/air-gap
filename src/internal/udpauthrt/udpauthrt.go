// Package udpauthrt connects the udpauth package to the component runtimes:
// logging, SIGHUP imports, and directory reloads.
package udpauthrt

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/udpauth"
)

// Text formats a locally generated report for logs and STATUS.
func Text(sev udpauth.Severity, cat udpauth.Category, msg string) string {
	return fmt.Sprintf("udpAuth severity=%s category=%s: %s", sev, cat, msg)
}

// Log writes a report to the process log at the matching level.
func Log(sev udpauth.Severity, cat udpauth.Category, msg string) {
	attrs := logging.Event(logging.EventUDPAuth,
		logging.Str("airgap.udpauth.category", cat.String()),
		logging.Str("airgap.udpauth.severity", sev.String()),
	)
	text := Text(sev, cat, msg)
	switch sev {
	case udpauth.SeverityError:
		logging.Logger.Error(attrs.With(logging.Failure()), text)
	case udpauth.SeverityWarning:
		logging.Logger.Warn(attrs, text)
	default:
		logging.Logger.Info(attrs, text)
	}
}

// Reloader runs reloads and reports failures and recoveries. Periodic
// failures are reported on change; SIGHUP outcomes are always reported.
type Reloader struct {
	Reload func() error
	Report udpauth.ReportFunc

	mu     sync.Mutex
	failed bool
}

// Run performs one reload. trigger names the cause, such as "SIGHUP".
func (r *Reloader) Run(trigger string) {
	err := r.Reload()
	r.mu.Lock()
	wasFailed := r.failed
	r.failed = err != nil
	r.mu.Unlock()
	explicit := trigger == "SIGHUP"
	switch {
	case err != nil && (explicit || !wasFailed):
		r.Report(udpauth.SeverityError, udpauth.CategoryCertificate, fmt.Sprintf("%s reload failed: %v", trigger, err))
	case err == nil && wasFailed:
		r.Report(udpauth.SeverityInfo, udpauth.CategoryCertificate, trigger+" reload succeeded after failure")
	case err == nil && explicit:
		r.Report(udpauth.SeverityInfo, udpauth.CategoryCertificate, trigger+" reload succeeded")
	}
}

// Every runs periodic reloads until stop is closed.
func (r *Reloader) Every(interval time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			r.Run("periodic")
		}
	}
}

// Summarize describes one destination's import outcome.
func Summarize(dest string, rep udpauth.ImportReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "import into %s: imported=%d already-present=%d skipped=%d rejected=%d conflicts=%d",
		dest, len(rep.Imported), len(rep.AlreadyPresent), len(rep.Skipped), len(rep.Rejected), len(rep.Conflicts))
	for _, r := range rep.Rejected {
		b.WriteString("; rejected " + r)
	}
	for _, c := range rep.Conflicts {
		b.WriteString("; conflict " + c)
	}
	return b.String()
}

// Import runs the SIGHUP imports for s and reports each destination.
func Import(s udpauth.Settings, report udpauth.ReportFunc) {
	if !s.Enabled || !s.ImportEnabled {
		return
	}
	reports, err := s.Import(time.Now())
	dests := make([]string, 0, len(reports))
	for d := range reports {
		dests = append(dests, d)
	}
	sort.Strings(dests)
	for _, d := range dests {
		rep := reports[d]
		sev := udpauth.SeverityInfo
		if len(rep.Rejected)+len(rep.Conflicts) > 0 {
			sev = udpauth.SeverityWarning
		}
		report(sev, udpauth.CategoryCertificate, Summarize(d, rep))
	}
	if err != nil {
		report(udpauth.SeverityError, udpauth.CategoryCertificate, err.Error())
	}
}

// Limiter forwards reports to Next, suppressing a repeat of a forwarded
// report until Interval has passed. An info report (a recovery) clears the
// history so that a following failure is forwarded at once.
type Limiter struct {
	Interval time.Duration
	Now      func() time.Time
	Next     udpauth.ReportFunc

	mu   sync.Mutex
	sent map[string]time.Time
}

// Report implements udpauth.ReportFunc.
func (l *Limiter) Report(sev udpauth.Severity, cat udpauth.Category, msg string) {
	now := time.Now
	if l.Now != nil {
		now = l.Now
	}
	t := now()
	key := Text(sev, cat, msg)
	l.mu.Lock()
	if last, ok := l.sent[key]; ok && t.Sub(last) < l.Interval {
		l.mu.Unlock()
		return
	}
	if l.sent == nil || sev == udpauth.SeverityInfo {
		l.sent = map[string]time.Time{}
	}
	for k, last := range l.sent {
		if t.Sub(last) >= l.Interval {
			delete(l.sent, k)
		}
	}
	l.sent[key] = t
	l.mu.Unlock()
	l.Next(sev, cat, msg)
}
