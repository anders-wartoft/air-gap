package downstream

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sitia.nu/airgap/src/internal/pinnedtls"
	"sitia.nu/airgap/src/internal/tcpack"
	"sitia.nu/airgap/src/kafka"
	"sitia.nu/airgap/src/logging"
	"sitia.nu/airgap/src/protocol"
	"sitia.nu/airgap/src/udp"
)

// UDPAdapter is a thin wrapper around the optimized UDP receiver.
type UDPAdapter struct {
	inner *udp.UDPAdapterLinux
}

// NewUDPAdapter creates a new instance with parameters from TransferConfiguration.
func NewUDPAdapter(config TransferConfiguration) *UDPAdapter {
	addr := fmt.Sprintf("%s:%d", config.targetIP, config.targetPort)
	a := &UDPAdapter{inner: udp.NewUDPAdapterLinux(addr)}
	a.inner.SetPressureFilter(func(packet []byte) bool {
		return len(packet) > 0 && (packet[0] == protocol.TYPE_STATUS || packet[0] == protocol.TYPE_ERROR)
	})

	a.inner.Setup(
		config.mtu,
		config.udpWorkers(),
		config.channelBufferSize,
		config.readBufferMultiplier,
		config.enableRxqOvfl,
	)

	return a
}

func (a *UDPAdapter) SetMemoryPressure(active bool) uint64 {
	return a.inner.SetMemoryPressure(active)
}

func (a *UDPAdapter) MemoryDrops() uint64 {
	return a.inner.MemoryDrops()
}

// Setup allows overriding tuning parameters at runtime (e.g., from CLI or config reload).
func (a *UDPAdapter) Setup(
	mtu uint16,
	numWorkers int,
	channelBufferSize int,
	readBufferMultiplier uint16,
	enableRxqOvfl bool,
) {
	a.inner.Setup(mtu, numWorkers, channelBufferSize, readBufferMultiplier, enableRxqOvfl)
}

// Listen delegates to UDPAdapterLinux.Listen, converting stopChan to a proper channel.
func (a *UDPAdapter) Listen(
	address string,
	port int,
	rcvBufSize int,
	callback func([]byte),
	payloadSize uint16,
	stopChan <-chan struct{},
) {
	realStop := make(chan struct{})
	if stopChan != nil {
		go func() {
			<-stopChan
			close(realStop)
		}()
	}
	a.inner.Listen(address, port, rcvBufSize, callback, realStop)
}

// Close gracefully shuts down the UDP listener.
func (a *UDPAdapter) Close() error {
	return a.inner.Close()
}

//
// ────────────────────────────── TCP Adapter ───────────────────────────────
//

// TCPAdapter implements TransportReceiver for TCP connections.
// It listens for incoming TCP connections and parses messages from the same protocol format as UDP.
type TCPAdapter struct {
	ackSettings     tcpack.Settings
	ackSlots        chan struct{}
	ackMaxFragments uint16
	listener        net.Listener
	stopChan        <-chan struct{}
	wg              sync.WaitGroup
	closed          bool
	closeMutex      sync.Mutex
	connections     map[net.Conn]struct{}
	activeConns     atomic.Int64
	maxConnections  int // configured via maxTCPConnections; caps goroutine exhaustion
	readBufferSize  int
	tlsConfig       *tls.Config    // nil for plain TCP
	clientCNRegex   *regexp.Regexp // nil if no CN validation required
	// TLS cert hot-reload: file paths stored so ReloadTLSCert can re-read them on SIGHUP
	certFile          string
	keyFile           string
	keyPasswordFile   string
	certPtr           atomic.Pointer[tls.Certificate] // serves every new TLS handshake
	pinned            bool
	pinManager        *pinnedtls.Manager
	rotationMu        sync.Mutex
	trustedDir        string
	automaticRotation bool
}

// buildDownstreamTLSConfig constructs a *tls.Config for the downstream TCP server.
// certFile and keyFile are required. caFile is required when clientAuth is "allow" or "require".
//
// cipherSuites controls the TLS protocol version policy:
//   - empty string or "TLS1.3" → enforce TLS 1.3 only (recommended, NIST-approved suites only)
//   - comma-separated cipher suite names → use TLS 1.2 with those specific NIST-approved suites;
//     only names from crypto/tls.CipherSuites() are accepted
func buildDownstreamTLSConfig(certFile, keyFile, keyPasswordFile, caFile, clientAuth, cipherSuites string) (*tls.Config, error) {
	cert, err := kafka.LoadTLSCertificate(certFile, keyFile, keyPasswordFile)
	if err != nil {
		return nil, fmt.Errorf("tcpTLS: failed to load server certificate: %w", err)
	}

	cfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
	}

	// Apply TLS version and cipher suite policy
	upper := strings.ToUpper(strings.TrimSpace(cipherSuites))
	if upper == "" || upper == "TLS1.3" {
		// Enforce TLS 1.3 only. Cipher suites for 1.3 are fixed by the standard
		// (TLS_AES_128_GCM_SHA256, TLS_AES_256_GCM_SHA384, TLS_CHACHA20_POLY1305_SHA256)
		// and cannot be configured — all are NIST-approved.
		cfg.MinVersion = tls.VersionTLS13
	} else {
		// TLS 1.2 with caller-specified NIST-approved cipher suites
		cfg.MinVersion = tls.VersionTLS12
		ids, err := parseDownstreamCipherSuites(cipherSuites)
		if err != nil {
			return nil, fmt.Errorf("tcpTLS: %w", err)
		}
		cfg.CipherSuites = ids
	}

	// Set client auth policy
	switch clientAuth {
	case "require":
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	case "allow":
		cfg.ClientAuth = tls.RequestClientCert
	default: // "none"
		cfg.ClientAuth = tls.NoClientCert
	}

	// Load CA pool for verifying client certificates
	if caFile != "" {
		caCert, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("tcpTLS: failed to read CA file %q: %w", caFile, err)
		}
		caPool := x509.NewCertPool()
		if !caPool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("tcpTLS: no valid CA certificates found in %q", caFile)
		}
		cfg.ClientCAs = caPool
	}

	return cfg, nil
}

// parseDownstreamCipherSuites converts a comma-separated list of cipher suite names to IDs.
// Only cipher suites from tls.CipherSuites() (Go's secure list) are accepted.
func parseDownstreamCipherSuites(csv string) ([]uint16, error) {
	secure := tls.CipherSuites()
	byName := make(map[string]uint16, len(secure))
	for _, cs := range secure {
		byName[cs.Name] = cs.ID
	}
	var ids []uint16
	for _, name := range strings.Split(csv, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		id, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("unknown or insecure cipher suite %q; use a name from crypto/tls.CipherSuites()", name)
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("tcpTLSCipherSuites is set but contains no valid entries")
	}
	return ids, nil
}

// NewTCPAdapter creates a new TCP receiver adapter
func NewTCPAdapter(config TransferConfiguration) *TCPAdapter {
	adapter := &TCPAdapter{
		ackSettings:       config.tcpAck,
		ackMaxFragments:   uint16(config.maxNrMessages),
		maxConnections:    config.maxTCPConnections,
		pinned:            config.tcpTLSAuthMode == "pinned",
		trustedDir:        config.tcpTLSTrustedKeysDir,
		automaticRotation: config.tcpTLSAutomaticRotation,
	}
	if config.tcpAck.Enabled() {
		adapter.ackSlots = make(chan struct{}, config.tcpAck.MaxInFlight)
	}

	if config.tcpTLSCertFile != "" {
		tlsBase := logging.Event(logging.EventTLSPinVerify,
			logging.Str("file.path", config.tcpTLSCertFile),
			logging.Str("airgap.tls.trusted.dir", config.tcpTLSTrustedKeysDir),
		)
		if adapter.pinned {
			if err := pinnedtls.ValidateRotationStore(config.tcpTLSTrustedKeysDir); err != nil {
				Logger.Fatal(tlsBase.Merge(logging.Err(err)), err)
			}
			snapshot, err := pinnedtls.Prepare(config.tcpTLSCertFile, config.tcpTLSKeyFile, config.tcpTLSTrustedKeysDir, true)
			if err != nil {
				Logger.Fatal(tlsBase.Merge(logging.Err(err)), err)
			}
			if config.tcpTLSRequireHybridKeyExchange {
				snapshot.RequireHybridKeyExchange()
			}
			adapter.pinManager, err = pinnedtls.NewManager(snapshot)
			if err != nil {
				Logger.Fatal(tlsBase.Merge(logging.Err(err)), err)
			}
			adapter.tlsConfig = adapter.pinManager.ServerConfig()
			adapter.pinManager.StartAging(config.tcpTLSPinIdleSeconds, func(fingerprints []string) {
				Logger.Infof(logging.Event(logging.EventTLSPinAging,
					logging.Str("airgap.tls.pin.role", "client"),
					logging.Int("airgap.tls.pin.purged", int64(len(fingerprints))),
					logging.Int("airgap.tls.pin.idle.seconds", int64(config.tcpTLSPinIdleSeconds)),
				), "Pinned TLS idle aging: role=client purged=%v; disk unchanged, SIGHUP restores pins", fingerprints)
			})
			return adapter
		}
		tlsCfg, err := config.BuildTLSConfig()
		if err != nil {
			Logger.Fatalf(logging.Event(logging.EventConfigInvalid,
				logging.Str("airgap.config.setting", "tcpTLSCertFile"),
				logging.Str("airgap.config.value", config.tcpTLSCertFile),
			).Merge(logging.Err(err)),
				"Error building TCP TLS configuration: %v", err)
		}
		// Store cert files for hot-reload on SIGHUP
		adapter.certFile = config.tcpTLSCertFile
		adapter.keyFile = config.tcpTLSKeyFile
		adapter.keyPasswordFile = config.tcpTLSKeyPasswordFile
		// Move the initial cert into the atomic pointer and wire up GetCertificate
		// so every new handshake picks up the latest cert without restarting.
		initialCert := tlsCfg.Certificates[0]
		adapter.certPtr.Store(&initialCert)
		tlsCfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return adapter.certPtr.Load(), nil
		}
		tlsCfg.Certificates = nil
		adapter.tlsConfig = tlsCfg
		Logger.Infof(logging.Event(logging.EventConfigApplied,
			logging.Str("airgap.config.setting", "tcpTLSClientAuth"),
			logging.Str("airgap.config.value", config.tcpTLSClientAuth),
			logging.Str("file.path", config.tcpTLSCertFile),
		), "TCP TLS configured: clientAuth=%s", config.tcpTLSClientAuth)
	}

	if config.tcpTLSClientCNRegex != "" {
		re, err := regexp.Compile(config.tcpTLSClientCNRegex)
		if err != nil {
			Logger.Fatalf(logging.Event(logging.EventConfigInvalid,
				logging.Str("airgap.config.setting", "tcpTLSClientCNRegex"),
				logging.Str("airgap.config.value", config.tcpTLSClientCNRegex),
			).Merge(logging.Err(err)),
				"Invalid tcpTLSClientCNRegex %q: %v", config.tcpTLSClientCNRegex, err)
		}
		adapter.clientCNRegex = re
	}

	return adapter
}

// Setup initializes the TCP adapter (no-op for TCP as it doesn't need tuning like UDP)
func (t *TCPAdapter) Setup(
	mtu uint16,
	_ int,
	_ int,
	readBufferMultiplier uint16,
	_ bool, // enableRxqOvfl unused for TCP
) {
	size := uint32(mtu) * uint32(readBufferMultiplier)
	if size > 65536 {
		size = 65536
	}
	t.readBufferSize = int(size)
	if t.readBufferSize < 4096 {
		t.readBufferSize = 4096
	}
}

// Listen starts listening for incoming TCP connections on the specified address and port
// It accepts connections and reads messages using the same message parsing as UDP
func (t *TCPAdapter) Listen(
	ip string,
	port int,
	_ int, // rcvBufSize unused for TCP
	callback func([]byte),
	_ uint16, // mtu unused for TCP
	stopChan <-chan struct{},
) {
	addr := fmt.Sprintf("%s:%d", ip, port)
	listenAttrs := logging.Event(logging.EventTCPListen,
		logging.Str("server.address", ip),
		logging.Int("server.port", int64(port)),
	)
	var listener net.Listener
	var err error
	if t.tlsConfig != nil {
		listener, err = tls.Listen("tcp", addr, t.tlsConfig)
		if err != nil {
			Logger.Fatalf(listenAttrs.With(logging.Bool("airgap.tls.enabled", true)).Merge(logging.Err(err)),
				"Failed to listen on TLS TCP %s: %v", addr, err)
		}
		Logger.Infof(listenAttrs.With(logging.Bool("airgap.tls.enabled", true)),
			"TLS TCP listener started on %s", addr)
	} else {
		listener, err = net.Listen("tcp", addr)
		if err != nil {
			Logger.Fatalf(listenAttrs.With(logging.Bool("airgap.tls.enabled", false)).Merge(logging.Err(err)),
				"Failed to listen on TCP %s: %v", addr, err)
		}
		Logger.Infof(listenAttrs.With(logging.Bool("airgap.tls.enabled", false)),
			"TCP listener started on %s", addr)
	}

	t.listener = listener
	t.stopChan = stopChan

	// Accept connections in a goroutine
	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		for {
			select {
			case <-stopChan:
				return
			default:
			}

			// Set a timeout for Accept so we can check stopChan periodically.
			// For TLS listeners the underlying type is *tls.listener (not *net.TCPListener),
			// so we use the net.Listener SetDeadline method via a type assertion to net.Conn,
			// or simply call the listener's own deadline setter.
			if dl, ok := listener.(interface{ SetDeadline(time.Time) error }); ok {
				dl.SetDeadline(time.Now().Add(1 * time.Second))
			}

			conn, err := listener.Accept()
			if err != nil {
				// Check if this is a timeout (expected during normal shutdown)
				if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
					continue
				}
				// If we're stopping, don't log the error
				if t.isClosed() {
					return
				}
				Logger.Warnf(logging.Event(logging.EventTCPAccept,
					logging.Failure(),
					logging.Str("server.address", addr),
					logging.ErrorType(err),
				), "Error accepting TCP connection: %v", err)
				continue
			}
			select {
			case <-stopChan:
				conn.Close()
				return
			default:
			}

			// Handle each connection in its own goroutine
			if t.activeConns.Add(1) > int64(t.maxConnections) {
				t.activeConns.Add(-1)
				conn.Close()
				Logger.Warnf(logging.Event(logging.EventTCPAccept,
					logging.Failure(),
					logging.Str("client.address", conn.RemoteAddr().String()),
					logging.Int("airgap.tcp.connections.max", int64(t.maxConnections)),
				), "Max TCP connections (%d) reached, rejecting connection from %s", t.maxConnections, conn.RemoteAddr())
				continue
			}
			t.closeMutex.Lock()
			if t.closed {
				t.closeMutex.Unlock()
				t.activeConns.Add(-1)
				conn.Close()
				return
			}
			if t.connections == nil {
				t.connections = make(map[net.Conn]struct{})
			}
			t.connections[conn] = struct{}{}
			t.closeMutex.Unlock()
			Logger.Debugf(logging.Event(logging.EventTCPAccept,
				logging.Str("client.address", conn.RemoteAddr().String()),
				logging.Int("airgap.tcp.connections.active", t.activeConns.Load()),
			), "[TLS downstream] Accepted TCP connection from %s (active: %d)", conn.RemoteAddr(), t.activeConns.Load())
			t.wg.Add(1)
			go t.handleConnection(conn, callback, stopChan)
		}
	}()
}

// tlsVersionName returns a human-readable TLS version string for a ConnectionState.Version value.
func tlsVersionName(v uint16) string {
	switch v {
	case tls.VersionTLS10:
		return "TLS 1.0"
	case tls.VersionTLS11:
		return "TLS 1.1"
	case tls.VersionTLS12:
		return "TLS 1.2"
	case tls.VersionTLS13:
		return "TLS 1.3"
	default:
		return fmt.Sprintf("TLS 0x%04x", v)
	}
}

// ReloadTLSCert re-reads the server certificate and key from disk and atomically
// replaces the live certificate. Existing connections are not affected; the new
// cert is used for every handshake that starts after this call returns.
// Intended to be called from the SIGHUP handler.
func (t *TCPAdapter) ReloadTLSCert() error {
	if t.pinned {
		return fmt.Errorf("pinned TLS requires complete configuration reload, not certificate-only reload")
	}
	if t.tlsConfig == nil {
		return nil // TLS not enabled
	}
	cert, err := kafka.LoadTLSCertificate(t.certFile, t.keyFile, t.keyPasswordFile)
	if err != nil {
		return fmt.Errorf("[TLS downstream] certificate reload failed: %w", err)
	}
	t.certPtr.Store(&cert)
	Logger.Infof(logging.Event(logging.EventTLSCertReload,
		logging.Str("file.path", t.certFile),
	), "[TLS downstream] Server certificate reloaded from %s", t.certFile)
	return nil
}

// logTLSHandshakeError logs a TLS handshake failure with a human-readable hint.
func logTLSHandshakeError(remoteAddr string, err error) {
	msg := err.Error()
	base := logging.Event(logging.EventTLSHandshake,
		logging.Failure(),
		logging.Str("client.address", remoteAddr),
		logging.Error("_OTHER"),
	)
	switch {
	case strings.Contains(msg, "RSA key larger than"):
		Logger.Errorf(base.With(logging.Str("error.type", "certificate.key.oversized")),
			"[TLS downstream] Handshake failed from %s: client certificate has an oversized RSA key — regenerate with a 2048- or 4096-bit key (%s)", remoteAddr, msg)
	case strings.Contains(msg, "certificate has expired") || strings.Contains(msg, "certificate is not yet valid"):
		Logger.Errorf(base.With(logging.Str("error.type", "certificate.validity")),
			"[TLS downstream] Handshake failed from %s: certificate validity period error — check system clock and certificate dates (%s)", remoteAddr, msg)
	case strings.Contains(msg, "certificate signed by unknown authority") || strings.Contains(msg, "x509: "):
		Logger.Errorf(base.With(logging.Str("error.type", "certificate.chain")),
			"[TLS downstream] Handshake failed from %s: certificate chain error — check tcpTLSCAFile matches the client's issuing CA (%s)", remoteAddr, msg)
	case strings.Contains(msg, "bad certificate") || strings.Contains(msg, "unknown certificate"):
		Logger.Warnf(base.With(logging.Str("error.type", "certificate.rejected")),
			"[TLS downstream] Handshake failed from %s: remote rejected our server certificate — check tcpTLSCertFile/tcpTLSKeyFile on this side (%s)", remoteAddr, msg)
	case strings.Contains(msg, "no certificate"):
		Logger.Warnf(base.With(logging.Str("error.type", "certificate.missing")),
			"[TLS downstream] Handshake failed from %s: client sent no certificate (clientAuth=require needs a client cert) (%s)", remoteAddr, msg)
	default:
		Logger.Warnf(base, "[TLS downstream] Handshake failed from %s: %s", remoteAddr, msg)
	}
}

// logClientKeyInfo logs the public key type and size of a peer certificate at DEBUG level.
func logClientKeyInfo(cert *x509.Certificate) {
	switch pub := cert.PublicKey.(type) {
	case interface{ Size() int }: // *rsa.PublicKey
		bits := pub.Size() * 8
		Logger.Debugf(logging.Event(logging.EventTLSHandshake,
			logging.Str("tls.client.certificate.key.type", "RSA"),
			logging.Int("tls.client.certificate.key.bits", int64(bits)),
		), "[TLS downstream] Client cert public key: RSA %d-bit", bits)
		if bits > 8192 {
			Logger.Errorf(logging.Event(logging.EventTLSHandshake,
				logging.Failure(),
				logging.Str("error.type", "certificate.key.oversized"),
				logging.Str("tls.client.certificate.key.type", "RSA"),
				logging.Int("tls.client.certificate.key.bits", int64(bits)),
			), "[TLS downstream] Client cert RSA key is %d bits — Go rejects RSA keys > 8192 bits. Regenerate the client certificate with a 2048- or 4096-bit key.", bits)
		}
	default:
		Logger.Debugf(logging.Event(logging.EventTLSHandshake,
			logging.Str("tls.client.certificate.key.type", fmt.Sprintf("%T", cert.PublicKey)),
		), "[TLS downstream] Client cert public key type: %T", cert.PublicKey)
	}
}

// handleConnection reads messages from a TCP connection and invokes the callback
func (t *TCPAdapter) handleConnection(conn net.Conn, callback func([]byte), stopChan <-chan struct{}) {
	defer t.wg.Done()
	defer func() {
		t.closeMutex.Lock()
		delete(t.connections, conn)
		t.closeMutex.Unlock()
	}()
	defer t.activeConns.Add(-1)
	defer conn.Close()
	if tlsConn, ok := conn.(*tls.Conn); ok && t.pinManager != nil {
		defer t.pinManager.Forget(tlsConn)
	}

	remoteAddr := conn.RemoteAddr().String()
	peerAttrs := logging.Event(logging.EventTLSHandshake,
		logging.Str("client.address", remoteAddr),
	)

	// For TLS connections, verify the client CN if a regex is configured
	if t.clientCNRegex != nil {
		if tlsConn, ok := conn.(*tls.Conn); ok {
			// Complete the TLS handshake so we can inspect peer certificates
			Logger.Debugf(peerAttrs, "[TLS downstream] Starting handshake with %s", remoteAddr)
			if err := tlsConn.Handshake(); err != nil {
				logTLSHandshakeError(remoteAddr, err)
				return
			}
			state := tlsConn.ConnectionState()
			Logger.Debugf(peerAttrs.With(
				logging.Int("tls.client.certificate.chain.length", int64(len(state.PeerCertificates))),
				logging.Str("tls.protocol.version", tlsVersionName(state.Version)),
				logging.Str("tls.cipher", tls.CipherSuiteName(state.CipherSuite)),
				logging.Str("airgap.tls.key_exchange", state.CurveID.String()),
			), "[TLS downstream] Handshake complete with %s, peer certs: %d, %s / %s / key exchange %s", remoteAddr, len(state.PeerCertificates), tlsVersionName(state.Version), tls.CipherSuiteName(state.CipherSuite), state.CurveID)
			if len(state.PeerCertificates) == 0 {
				Logger.Warnf(peerAttrs.With(
					logging.Failure(),
					logging.Str("error.type", "certificate.missing"),
				), "[TLS downstream] No client certificate presented from %s (clientAuth=require) — rejecting", remoteAddr)
				return
			}
			leaf := state.PeerCertificates[0]
			Logger.Debugf(peerAttrs.With(logging.Str("tls.client.certificate.subject", leaf.Subject.String())),
				"[TLS downstream] Client cert subject: %s", leaf.Subject.String())
			Logger.Debugf(peerAttrs.With(logging.Str("tls.client.certificate.issuer", leaf.Issuer.String())),
				"[TLS downstream] Client cert issuer:  %s", leaf.Issuer.String())
			Logger.Debugf(peerAttrs.With(logging.Str("tls.client.certificate.cn", leaf.Subject.CommonName)),
				"[TLS downstream] Client cert CN:      %s", leaf.Subject.CommonName)
			logClientKeyInfo(leaf)
			cn := leaf.Subject.CommonName
			if !t.clientCNRegex.MatchString(cn) {
				Logger.Warnf(peerAttrs.With(
					logging.Failure(),
					logging.Str("error.type", "certificate.cn.rejected"),
					logging.Str("tls.client.certificate.cn", cn),
					logging.Str("airgap.tls.cn.pattern", t.clientCNRegex.String()),
				), "[TLS downstream] Client CN %q from %s rejected by pattern %q — update tcpTLSClientCNRegex or regenerate the client certificate", cn, remoteAddr, t.clientCNRegex.String())
				return
			}
			Logger.Infof(peerAttrs.With(
				logging.Str("tls.client.certificate.cn", cn),
				logging.Str("airgap.tls.cn.pattern", t.clientCNRegex.String()),
			), "[TLS downstream] Authenticated client CN %q from %s (pattern %q)", cn, remoteAddr, t.clientCNRegex.String())
		}
	} else if t.tlsConfig != nil {
		// TLS without CN regex: still log handshake details at DEBUG
		if tlsConn, ok := conn.(*tls.Conn); ok {
			Logger.Debugf(peerAttrs, "[TLS downstream] Starting handshake with %s (no CN check)", remoteAddr)
			if err := tlsConn.Handshake(); err != nil {
				logTLSHandshakeError(remoteAddr, err)
				return
			}
			if t.pinManager != nil {
				peer, err := t.pinManager.Admit(tlsConn)
				if err != nil {
					logTLSHandshakeError(remoteAddr, err)
					return
				}
				state := tlsConn.ConnectionState()
				Logger.Infof(logging.Event(logging.EventTLSPinVerify,
					logging.Str("client.address", remoteAddr),
					logging.Str("airgap.tls.pin.peer", peer.Peer),
					logging.Str("airgap.tls.pin.fingerprint", pinnedtls.Fingerprint(state.PeerCertificates[0].RawSubjectPublicKeyInfo)),
				), "Pinned TLS authenticated client peer=%s fingerprint=%s", peer.Peer,
					pinnedtls.Fingerprint(state.PeerCertificates[0].RawSubjectPublicKeyInfo))
			}
			state := tlsConn.ConnectionState()
			Logger.Debugf(peerAttrs.With(
				logging.Int("tls.client.certificate.chain.length", int64(len(state.PeerCertificates))),
				logging.Str("tls.protocol.version", tlsVersionName(state.Version)),
				logging.Str("tls.cipher", tls.CipherSuiteName(state.CipherSuite)),
				logging.Str("airgap.tls.key_exchange", state.CurveID.String()),
			), "[TLS downstream] Handshake complete with %s, peer certs: %d, %s / %s / key exchange %s", remoteAddr, len(state.PeerCertificates), tlsVersionName(state.Version), tls.CipherSuiteName(state.CipherSuite), state.CurveID)
			if len(state.PeerCertificates) > 0 {
				leaf := state.PeerCertificates[0]
				Logger.Debugf(peerAttrs.With(logging.Str("tls.client.certificate.cn", leaf.Subject.CommonName)),
					"[TLS downstream] Client cert CN: %s", leaf.Subject.CommonName)
				logClientKeyInfo(leaf)
				if t.pinManager == nil {
					Logger.Infof(peerAttrs.With(
						logging.Str("tls.client.certificate.cn", leaf.Subject.CommonName),
						logging.Str("airgap.tls.auth.mode", "ca"),
					), "[TLS downstream] Authenticated client CN %q from %s (CA-chain only)", leaf.Subject.CommonName, remoteAddr)
				}
			} else {
				Logger.Infof(peerAttrs.With(logging.Str("airgap.tls.auth.mode", "one-way")),
					"[TLS downstream] TLS connection established with %s (one-way TLS, no client cert)", remoteAddr)
			}
		}
	}

	readBufferSize := t.readBufferSize
	if readBufferSize < 4096 {
		readBufferSize = 4096
	}
	reader := bufio.NewReaderSize(conn, readBufferSize)
	var rotation pinnedtls.RotationSession
	var ackSession *tcpACKSession
	defer func() {
		if ackSession != nil {
			ackSession.Close()
		}
	}()
	legacyDataSeen := false
	Logger.Infof(logging.Event(logging.EventTCPConnection,
		logging.Str("client.address", remoteAddr),
		logging.Int("airgap.tcp.connections.active", t.activeConns.Load()),
	), "New TCP connection from %s", remoteAddr)

	for {
		// An idle connection is healthy. Poll for shutdown until the first
		// byte arrives, then bound completion of the entire frame.
		var msg []byte
		err := conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err == nil {
			_, err = reader.Peek(1)
			if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				continue
			}
		}
		if err == nil {
			err = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		}
		if err == nil {
			msg, err = t.readMessage(reader)
		}
		if err != nil {
			if t.isClosed() {
				return
			}
			Logger.Debugf(logging.Event(logging.EventTCPReceive,
				logging.Failure(),
				logging.Str("client.address", remoteAddr),
				logging.ErrorType(err),
			), "TCP read error from %s: %v", remoteAddr, err)
			return
		}

		if len(msg) > 0 {
			if msg[0] == tcpack.FrameType {
				if ackSession != nil || legacyDataSeen {
					logACKFailure(conn, fmt.Errorf("TCP ACK negotiation must precede data"))
					return
				}
				ackSession, err = t.negotiateACK(conn, msg)
				if err != nil {
					logACKFailure(conn, err)
					return
				}
				continue
			}
			if pinnedtls.IsRotationFrame(msg) {
				rotationAttrs := logging.Event(logging.EventTLSPinRotate,
					logging.Str("client.address", remoteAddr),
				)
				if t.pinManager == nil {
					Logger.Error(rotationAttrs.With(
						logging.Failure(),
						logging.Str("error.type", "rotation.unsupported.transport"),
					), "Pinned rotation rejected: requires pinned TLS TCP")
					return
				}
				message, err := pinnedtls.DecodeRotationFrame(msg)
				if err != nil {
					Logger.Errorf(rotationAttrs.With(logging.Str("error.type", "rotation.malformed")).Merge(logging.Err(err)),
						"Pinned rotation malformed frame: %v", err)
					return
				}
				t.rotationMu.Lock()
				response := t.pinManager.HandleRotation(&rotation, conn.(*tls.Conn), message, t.trustedDir, t.automaticRotation)
				t.rotationMu.Unlock()
				if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
					Logger.Errorf(rotationAttrs.Merge(logging.Err(err)),
						"Pinned rotation response deadline: %v", err)
					return
				}
				if err := pinnedtls.WriteRotation(conn, response); err != nil {
					Logger.Errorf(rotationAttrs.Merge(logging.Err(err)),
						"Pinned rotation response write: %v", err)
					return
				}
				Logger.Infof(rotationAttrs.With(
					logging.Str("airgap.tls.pin.rotation.kind", response.Kind),
					logging.Str("airgap.tls.pin.role", "client"),
					logging.Str("airgap.tls.pin.peer", response.Peer),
					logging.Str("airgap.tls.pin.rotation.id", response.ID),
					logging.Str("airgap.tls.pin.rotation.reason", response.Reason),
				), "Pinned rotation result=%s role=client peer=%s id=%s old=%s new=%s reason=%s",
					response.Kind, response.Peer, response.ID, response.Old, response.New, response.Reason)
				continue
			}
			if ackSession != nil {
				if err := ackSession.Handle(msg); err != nil {
					logACKFailure(conn, err)
					return
				}
			} else {
				legacyDataSeen = true
				callback(msg)
			}
		}
	}
}

// readMessage reads a single message from the TCP connection
// The protocol message format is self-describing:
// - 1 byte: MessageType
// - 2 bytes: MessageNumber (big-endian)
// - 2 bytes: NrMessages (big-endian)
// - 2 bytes: Length of ID (big-endian)
// - N bytes: ID
// - 4 bytes: Checksum
// - 2 bytes: Length of payload (big-endian)
// - M bytes: Payload
func (t *TCPAdapter) readMessage(reader *bufio.Reader) ([]byte, error) {
	// Read the fixed header (1 + 2 + 2 + 2 = 7 bytes)
	headerBytes, err := reader.Peek(7)
	if err != nil {
		return nil, err
	}

	// Header structure:
	// Byte 0: MessageType
	// Bytes 1-2: MessageNumber (big-endian)
	// Bytes 3-4: NrMessages (big-endian)
	// Bytes 5-6: Length of ID (big-endian)

	// Parse the ID length from bytes 5-6
	idLen := int(headerBytes[5])<<8 | int(headerBytes[6])

	if idLen < 0 || idLen > 1024 {
		return nil, fmt.Errorf("invalid ID length: %d", idLen)
	}

	headerLen := 13 + idLen
	header, err := reader.Peek(headerLen)
	if err != nil {
		return nil, err
	}

	payloadLen := int(header[11+idLen])<<8 | int(header[12+idLen])
	if strings.HasPrefix(string(header[7:7+idLen]), "PIN_TLS") && payloadLen > pinnedtls.MaxRotationPayload {
		return nil, fmt.Errorf("pinned rotation payload exceeds %d bytes", pinnedtls.MaxRotationPayload)
	}

	if payloadLen < 0 || payloadLen > 65535 {
		return nil, fmt.Errorf("invalid payload length: %d", payloadLen)
	}

	fullMsg := make([]byte, headerLen+payloadLen)
	_, err = io.ReadFull(reader, fullMsg)
	if err != nil {
		return nil, err
	}

	return fullMsg, nil
}

// Close gracefully shuts down the TCP listener and active connections
func (t *TCPAdapter) Close() error {
	if t.pinManager != nil {
		t.pinManager.StopAging()
	}
	t.closeMutex.Lock()

	t.closed = true
	connections := make([]net.Conn, 0, len(t.connections))
	for conn := range t.connections {
		connections = append(connections, conn)
	}
	t.closeMutex.Unlock()

	if t.listener != nil {
		t.listener.Close()
	}
	for _, conn := range connections {
		if tlsConn, ok := conn.(*tls.Conn); ok {
			tlsConn.NetConn().Close()
		} else {
			conn.Close()
		}
	}

	// Wait for all goroutines to finish (with timeout)
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		Logger.Info(logging.Event(logging.EventTCPClose), "TCP adapter closed gracefully")
	case <-time.After(5 * time.Second):
		Logger.Warn(logging.Event(logging.EventTCPClose,
			logging.Failure(),
			logging.Str("airgap.shutdown.reason", "close.timeout"),
		), "TCP adapter close timeout")
		<-done
	}

	return nil
}

func (t *TCPAdapter) Shutdown(ctx context.Context) error {
	if t.pinManager != nil {
		t.pinManager.StopAging()
	}
	t.closeMutex.Lock()
	t.closed = true
	listener := t.listener
	t.closeMutex.Unlock()
	if listener != nil {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("stop TCP listener: %w", err)
		}
	}
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return ctx.Err()
	case <-ctx.Done():
		t.closeMutex.Lock()
		for conn := range t.connections {
			if tlsConn, ok := conn.(*tls.Conn); ok {
				tlsConn.NetConn().Close()
			} else {
				conn.Close()
			}
		}
		t.closeMutex.Unlock()
		return fmt.Errorf("TCP drain deadline reached with %d active connections: %w", t.activeConns.Load(), ctx.Err())
	}
}

func (t *TCPAdapter) isClosed() bool {
	t.closeMutex.Lock()
	defer t.closeMutex.Unlock()
	return t.closed
}

//
// ────────────────────────────── Kafka Adapter ───────────────────────────────
//

type KafkaAdapter struct {
	provisioner *sourceTopicProvisioner
}

func NewKafkaAdapter() *KafkaAdapter { return &KafkaAdapter{} }

func (a *KafkaAdapter) Write(key string, topic string, partition int32, message []byte) error {
	return a.WriteConfirmed(key, topic, partition, message, nil)
}

func (a *KafkaAdapter) WriteConfirmed(key string, topic string, partition int32, message []byte, complete func(error)) error {
	if config.sourceIDEnabled && len(strings.Split(key, "_")) == 4 {
		expected, expectedPartition, err := sourceRoute(strings.Split(key, "_"), config.rawTopicPrefix)
		if err != nil || topic != expected || partition != expectedPartition {
			return fmt.Errorf("source routing mismatch for %q", key)
		}
		if a.provisioner == nil {
			return fmt.Errorf("source topic provisioner is not initialized")
		}
		if err := a.provisioner.ensure(topic, partition); err != nil {
			return err
		}
	}
	return kafka.WriteToKafkaConfirmed(key, topic, partition, message, complete)
}

func (a *KafkaAdapter) Flush() {
	kafka.StopBackgroundThread()
}

func (a *KafkaAdapter) Close() error {
	kafka.StopBackgroundThread()
	kafka.CloseProducer()
	return nil
}

//
// ────────────────────────────── Cmd Adapter ───────────────────────────────
//

// CmdAdapter writes to stdout for debugging or CLI testing.
type CmdAdapter struct{}

func NewCmdAdapter() *CmdAdapter { return &CmdAdapter{} }

func (a *CmdAdapter) Write(_ string, _ string, _ int32, message []byte) error {
	println(string(message))
	return nil
}

func (a *CmdAdapter) Flush()       {}
func (a *CmdAdapter) Close() error { return nil }

//
// ────────────────────────────── Null Adapter ───────────────────────────────
//

// NullAdapter is used for performance benchmarking and profiling.
type NullAdapter struct {
	numMessages int64
	startTime   time.Time
}

func NewNullAdapter() *NullAdapter { return &NullAdapter{} }

func (a *NullAdapter) Write(_ string, _ string, _ int32, _ []byte) error {
	atomic.AddInt64(&a.numMessages, 1)
	if a.startTime.IsZero() {
		a.startTime = time.Now()
	}
	return nil
}

func (a *NullAdapter) Flush() {
	total := atomic.LoadInt64(&a.numMessages)
	Logger.Infof(logging.Event(logging.EventStatsReport,
		logging.Int("airgap.message.count", total),
		logging.Str("airgap.target", "null"),
	), "NullAdapter flush: %d messages total", total)

	if !a.startTime.IsZero() {
		elapsed := time.Since(a.startTime)
		if elapsed > 0 {
			eps := float64(total) / elapsed.Seconds()
			Logger.Infof(logging.Event(logging.EventStatsReport,
				logging.Int("airgap.message.count", total),
				logging.Int("airgap.stats.elapsed.ms", elapsed.Milliseconds()),
				logging.Int("airgap.stats.eps", int64(eps)),
			), "Processed %d messages in %s (%.2f EPS)",
				total, elapsed.Truncate(time.Millisecond), eps)
		}
	}
}

func (a *NullAdapter) Close() error { return nil }
