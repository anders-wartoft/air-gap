package resend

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
func formatStatus(c TransferConfiguration, cat udpauth.Category, sev udpauth.Severity, text []byte) [][]byte {
	if c.udpAuth.Enabled {
		return [][]byte{udpauth.EncodeStatus(cat, sev, string(text), int(c.payloadSize))}
	}
	return protocol.FormatMessage(protocol.TYPE_STATUS, "STATUS", text, c.payloadSize)
}

// startUDPAuth starts the authenticated sender when enabled. It returns nil
// when udpAuth is disabled.
func startUDPAuth(ctx context.Context, c TransferConfiguration, udpClient UDPClient) (*udpauthrt.SenderRuntime, error) {
	if !c.udpAuth.Enabled {
		return nil, nil
	}
	rt, err := udpauthrt.StartSender(ctx, udpauthrt.SenderOptions{
		Settings:    c.udpAuth,
		PayloadSize: int(c.payloadSize),
		Label:       fmt.Sprintf("Resend %s", c.id),
		Send:        udpClient.SendMessages,
	})
	if err != nil {
		return nil, err
	}
	udpAuthRuntime.Store(rt)
	return rt, nil
}

func stopUDPAuth(rt *udpauthrt.SenderRuntime) {
	if rt == nil {
		return
	}
	udpAuthRuntime.CompareAndSwap(rt, nil)
	rt.Stop()
}

func sighupUDPAuth() {
	if rt := udpAuthRuntime.Load(); rt != nil {
		rt.SIGHUP()
	}
}
