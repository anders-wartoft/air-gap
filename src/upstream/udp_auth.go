package upstream

import (
	"context"
	"fmt"
	"sync/atomic"

	"sitia.nu/airgap/src/internal/udpauthrt"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udpauth"
)

var udpAuthRuntime atomic.Pointer[udpauthrt.SenderRuntime]

// formatStatus frames a STATUS message for the configured transport mode.
func formatStatus(c TransferConfiguration, cat udpauth.Category, sev udpauth.Severity, text []byte) ([][]byte, error) {
	if c.udpAuth.Enabled {
		return [][]byte{udpauth.EncodeStatus(cat, sev, string(text), int(c.payloadSize))}, nil
	}
	return protocol.FormatMessageChecked(protocol.TYPE_STATUS, "STATUS", text, c.payloadSize)
}

// startUDPAuth starts the authenticated sender when enabled. Its loops run
// until ctx is done or stopUDPAuth is called.
func startUDPAuth(ctx context.Context, c TransferConfiguration, transport TransportClient, payloadSize int) error {
	if !c.udpAuth.Enabled {
		return nil
	}
	rt, err := udpauthrt.StartSender(ctx, udpauthrt.SenderOptions{
		Settings:    c.udpAuth,
		PayloadSize: payloadSize,
		Label:       fmt.Sprintf("Upstream %s", c.id),
		Send:        transport.SendMessages,
	})
	if err != nil {
		return err
	}
	udpAuthRuntime.Store(rt)
	return nil
}

func stopUDPAuth() {
	if rt := udpAuthRuntime.Swap(nil); rt != nil {
		rt.Stop()
	}
}

func sighupUDPAuth() {
	if rt := udpAuthRuntime.Load(); rt != nil {
		rt.SIGHUP()
	}
}

// encodeAuthenticated encrypts a message, failing closed with
// udpauth.ErrNotReady when no sender runs so legacy framing is never used.
func encodeAuthenticated(id string, payload []byte, isCompressed bool) ([][]byte, error) {
	rt := udpAuthRuntime.Load()
	if rt == nil {
		return nil, udpauth.ErrNotReady
	}
	return rt.Encode(id, payload, isCompressed, config.maxNrMessages)
}

// waitForUDPAuth retries encoding while authenticated UDP is paused.
func waitForUDPAuth(ctx context.Context, id string, payload []byte, isCompressed bool) ([][]byte, error) {
	rt := udpAuthRuntime.Load()
	if rt == nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return rt.EncodeWait(ctx, id, payload, isCompressed, config.maxNrMessages)
}
