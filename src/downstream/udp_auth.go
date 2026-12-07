package downstream

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"sitia.nu/airgap/src/internal/udpauthrt"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udpauth"
)

var (
	udpAuthReceiver atomic.Pointer[udpauth.Receiver]
	udpAuthReloader *udpauthrt.Reloader
	udpAuthStop     chan struct{}
	udpAuthWG       sync.WaitGroup
)

// udpAuthStatusSink writes downstream-local and received STATUS text to the
// configured STATUS topic. It is replaceable for tests.
var udpAuthStatusSink = func(msg []byte) {
	sendMessage(protocol.TYPE_STATUS, "", config.topic, msg)
}

func reportUDPAuth(sev udpauth.Severity, cat udpauth.Category, msg string) {
	udpauthrt.Log(sev, cat, msg)
	udpAuthStatusSink([]byte(udpauthrt.Text(sev, cat, msg)))
}

// startUDPAuth creates the authenticated receiver when enabled and starts
// the periodic directory reload.
func startUDPAuth(c TransferConfiguration) error {
	if !c.udpAuth.Enabled {
		return nil
	}
	rc, err := c.udpAuth.ReceiverConfig()
	if err != nil {
		return err
	}
	rc.Report = reportUDPAuth
	r, err := udpauth.NewReceiver(rc)
	if err != nil {
		return err
	}
	udpAuthReceiver.Store(r)
	udpAuthReloader = &udpauthrt.Reloader{Reload: r.Reload, Report: reportUDPAuth}
	udpAuthStop = make(chan struct{})
	udpAuthWG.Add(1)
	go func(stop chan struct{}) {
		defer udpAuthWG.Done()
		udpAuthReloader.Every(time.Duration(c.udpAuth.DirectoryCheckSeconds)*time.Second, stop)
	}(udpAuthStop)
	return nil
}

func stopUDPAuth() {
	if udpAuthStop != nil {
		close(udpAuthStop)
		udpAuthWG.Wait()
		udpAuthStop = nil
	}
	udpAuthReceiver.Store(nil)
}

// sighupUDPAuth imports staged material and reloads all directories.
func sighupUDPAuth(c TransferConfiguration) {
	if udpAuthReceiver.Load() == nil {
		return
	}
	udpauthrt.Import(c.udpAuth, reportUDPAuth)
	udpAuthReloader.Run("SIGHUP")
}

// handleAuthenticatedUDP processes one datagram on an authenticated listener.
// Legacy and plaintext datagrams are rejected.
func handleAuthenticatedUDP(r *udpauth.Receiver, msg []byte) {
	res, err := r.Handle(msg)
	if err != nil {
		attrs := logging.Event(logging.EventUDPAuthReceive,
			logging.Failure(),
			logging.Int("airgap.message.size", int64(len(msg))),
		).Merge(logging.Err(err))
		if errors.Is(err, udpauth.ErrNotAGAU) {
			Logger.Warn(attrs, "Rejected non-authenticated datagram on an authenticated listener")
		} else {
			Logger.Warnf(attrs, "Rejected authenticated UDP datagram: %v", err)
		}
		return
	}
	switch res.Kind {
	case udpauth.ResultMessage:
		handleDecodedMessage(res.MessageType, res.ID, res.Payload, kafkaWriter)
	case udpauth.ResultStatus:
		text := res.Status.Label() + ": " + string(res.Status.Payload)
		Logger.Info(logging.Event(logging.EventUDPAuthStatus,
			logging.Str("airgap.udpauth.category", res.Status.Category.String()),
			logging.Str("airgap.udpauth.severity", res.Status.Severity.String()),
		), "Received "+text)
		udpAuthStatusSink([]byte(text))
	}
}

func udpAuthStats(stats map[string]any) {
	r := udpAuthReceiver.Load()
	if r == nil {
		return
	}
	s := r.Stats()
	stats["udp_auth_dropped_no_key_total"] = s.DroppedNoKey
	stats["udp_auth_exchanges_accepted_total"] = s.ExchangesAccepted
	stats["udp_auth_exchanges_rejected_total"] = s.ExchangesRejected
	stats["udp_auth_status_dropped_total"] = s.StatusDropped
	stats["udp_auth_data_rejected_total"] = s.DataRejected
}
