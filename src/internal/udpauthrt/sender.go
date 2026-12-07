package udpauthrt

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/udpauth"
)

// ErrIDTooLong marks a message ID that can never fit in an authenticated
// datagram. Callers leave such events unacknowledged.
var ErrIDTooLong = errors.New("message ID does not fit in an authenticated UDP datagram")

// RetryInterval is how often EncodeWait retries while sending is paused.
var RetryInterval = 100 * time.Millisecond

// SenderOptions configures StartSender.
type SenderOptions struct {
	Settings    udpauth.Settings
	PayloadSize int
	Label       string // STATUS text prefix, such as "Upstream upstream-1"
	Send        func([][]byte) error
}

// SenderRuntime runs an authenticated sender for upstream and resend: key
// exchanges, repeated condition STATUS and directory reloads.
type SenderRuntime struct {
	sender   *udpauth.Sender
	settings udpauth.Settings
	reloader *Reloader
	report   udpauth.ReportFunc
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// StartSender creates the sender, sends the first key exchange and starts
// its loops, which run until ctx is done or Stop is called.
func StartSender(ctx context.Context, o SenderOptions) (*SenderRuntime, error) {
	cfg, err := o.Settings.SenderConfig(o.PayloadSize)
	if err != nil {
		return nil, err
	}
	limiter := &Limiter{
		Interval: time.Duration(o.Settings.StatusIntervalSeconds) * time.Second,
		Next: func(sev udpauth.Severity, cat udpauth.Category, msg string) {
			Log(sev, cat, msg)
			status := udpauth.EncodeStatus(cat, sev, fmt.Sprintf("%s: %s", o.Label, msg), o.PayloadSize)
			if err := o.Send([][]byte{status}); err != nil {
				logging.Logger.Warnf(logging.Event(logging.EventUDPAuthSend, logging.Failure(), logging.ErrorType(err)),
					"Could not send udpAuth STATUS: %v", err)
			}
		},
	}
	cfg.Report = limiter.Report
	sender, err := udpauth.NewSender(cfg)
	if err != nil {
		return nil, err
	}
	r := &SenderRuntime{
		sender:   sender,
		settings: o.Settings,
		reloader: &Reloader{Reload: sender.Reload, Report: limiter.Report},
		report:   limiter.Report,
		stop:     make(chan struct{}),
	}
	exchanges := func() {
		if ex := sender.Tick(); len(ex) > 0 {
			if err := o.Send(ex); err != nil {
				logging.Logger.Warnf(logging.Event(logging.EventUDPAuthSend, logging.Failure(), logging.ErrorType(err)),
					"Could not send udpAuth key exchange: %v", err)
			}
		}
	}
	exchanges()

	done := make(chan struct{})
	r.wg.Add(3)
	go func() {
		defer r.wg.Done()
		defer close(done)
		select {
		case <-ctx.Done():
		case <-r.stop:
		}
	}()
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				exchanges()
				if sev, msg := sender.Condition(); msg != "" {
					limiter.Report(sev, udpauth.CategoryCertificate, msg)
				}
			}
		}
	}()
	go func() {
		defer r.wg.Done()
		r.reloader.Every(time.Duration(o.Settings.DirectoryCheckSeconds)*time.Second, done)
	}()
	return r, nil
}

// Stop ends the loops and waits for them.
func (r *SenderRuntime) Stop() {
	r.stopOnce.Do(func() { close(r.stop) })
	r.wg.Wait()
}

// SIGHUP imports staged certificates and reloads the directories.
func (r *SenderRuntime) SIGHUP() {
	Import(r.settings, r.report)
	r.reloader.Run("SIGHUP")
}

// Encode encrypts one message. maxFragments limits the datagram count when
// positive. It returns udpauth.ErrNotReady while sending is paused.
func (r *SenderRuntime) Encode(id string, payload []byte, compressed bool, maxFragments int) ([][]byte, error) {
	capacity := r.sender.FragmentCapacity(id)
	if capacity < 1 {
		return nil, fmt.Errorf("%w: id=%s (%d bytes)", ErrIDTooLong, id, len(id))
	}
	if n := (len(payload) + capacity - 1) / capacity; maxFragments > 0 && n > maxFragments {
		return nil, fmt.Errorf("message framing failed: %d fragments exceed the limit of %d", n, maxFragments)
	}
	return r.sender.Encode(id, payload, compressed)
}

// EncodeWait is Encode that retries while sending is paused, returning the
// context error if ctx ends first.
func (r *SenderRuntime) EncodeWait(ctx context.Context, id string, payload []byte, compressed bool, maxFragments int) ([][]byte, error) {
	for {
		messages, err := r.Encode(id, payload, compressed, maxFragments)
		if !errors.Is(err, udpauth.ErrNotReady) {
			return messages, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(RetryInterval):
		}
	}
}
