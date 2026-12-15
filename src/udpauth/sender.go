package udpauth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cloudflare/circl/hpke"
)

const (
	// DefaultMaxDatagramsPerKey and DefaultMaxBytesPerKey are the proposed
	// cryptographic limits; configuration may only lower them.
	DefaultMaxDatagramsPerKey = 16777216
	DefaultMaxBytesPerKey     = 68719476736
)

// ErrNotReady means no usable traffic key is currently available; retry later
// without committing the Kafka event.
var ErrNotReady = errors.New("authenticated UDP is not ready: no usable traffic key")

// ReportFunc receives warnings and state changes for logging and STATUS.
type ReportFunc func(Severity, Category, string)

// SenderConfig configures an authenticated sender (upstream or resend).
type SenderConfig struct {
	EncryptionOnly          bool
	HybridExperimental      bool
	RecipientPublicKeyFile  string
	SenderDN                DN
	RecipientDN             DN
	IdentityDir             string
	IdentityKeyPasswordFile string
	RecipientCertDir        string
	SenderMaxExpired        int64
	RecipientMaxExpired     int64
	MaxKeyAge               time.Duration
	Preannounce             time.Duration
	ExchangeInterval        time.Duration
	MaxDatagramsPerKey      uint64
	MaxBytesPerKey          uint64
	MaxExchangeBytes        int
	MaxExchangeFragments    int
	PayloadSize             int
	Now                     func() time.Time
	Report                  ReportFunc
}

func (c *SenderConfig) validate() error {
	switch {
	case c.HybridExperimental && c.RecipientPublicKeyFile == "":
		return errors.New("hybrid-experimental requires a recipient public key file")
	case c.HybridExperimental && !c.EncryptionOnly && c.SenderMaxExpired != 0:
		return errors.New("hybrid-experimental does not allow expired sender certificates")
	case !c.EncryptionOnly && c.SenderDN.IsZero():
		return errors.New("sender DN is required")
	case c.RecipientPublicKeyFile == "" && c.RecipientDN.IsZero():
		return errors.New("recipient DN is required")
	case !c.EncryptionOnly && c.IdentityDir == "":
		return errors.New("identity directory is required")
	case c.RecipientPublicKeyFile == "" && c.RecipientCertDir == "":
		return errors.New("recipient certificate directory is required")
	case c.SenderMaxExpired < -1 || c.RecipientMaxExpired < -1:
		return errors.New("expiry-age limits must be -1 or greater")
	case c.MaxKeyAge < time.Second:
		return errors.New("maximum key age must be positive")
	case c.Preannounce < 0 || c.Preannounce >= c.MaxKeyAge:
		return errors.New("preannouncement must be non-negative and shorter than the key lifetime")
	case c.ExchangeInterval <= 0:
		return errors.New("exchange interval must be positive")
	case c.MaxDatagramsPerKey == 0 || c.MaxDatagramsPerKey > DefaultMaxDatagramsPerKey:
		return fmt.Errorf("datagrams per key must be between 1 and %d", DefaultMaxDatagramsPerKey)
	case c.MaxBytesPerKey == 0 || c.MaxBytesPerKey > DefaultMaxBytesPerKey:
		return fmt.Errorf("bytes per key must be between 1 and %d", uint64(DefaultMaxBytesPerKey))
	case c.MaxExchangeBytes <= 0 || c.MaxExchangeFragments <= 0 || c.MaxExchangeFragments > 65535:
		return errors.New("exchange limits must be positive")
	case c.PayloadSize < DataOverhead+1 || c.PayloadSize < ExchangeFragmentHeaderSize+sha256.Size+1 || c.PayloadSize < StatusHeaderSize+1:
		return fmt.Errorf("payload size %d is too small for authenticated UDP", c.PayloadSize)
	}
	return nil
}

type sendKey struct {
	id        [16]byte
	aead      cipher.AEAD
	created   time.Time
	expires   time.Time
	senderFP  [32]byte
	recipFP   [32]byte
	exchange  [][]byte
	counter   uint64
	bytes     uint64
	firstSent time.Time
	lastSent  time.Time
	maxDgrams uint64
	maxBytes  uint64
}

func (k *sendKey) fits(now time.Time, datagrams, bytes uint64) bool {
	return now.Before(k.expires) && k.counter+datagrams <= k.maxDgrams && k.bytes+bytes <= k.maxBytes
}

// Sender produces key exchanges and encrypted data datagrams.
type Sender struct {
	cfg SenderConfig

	mu          sync.Mutex
	identities  []*Identity
	recipients  []candidate
	recipientOK bool
	current     *sendKey
	next        *sendKey
	lastReport  string
	lastSev     Severity
}

// Condition returns the current certificate problem, or "" when the sender
// has usable certificates. Runtimes use it to repeat ongoing problems.
func (s *Sender) Condition() (Severity, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSev, s.lastReport
}

// NewSender validates cfg and loads the identity and recipient directories.
// Missing material is reported, not fatal: the sender pauses until usable.
func NewSender(cfg SenderConfig) (*Sender, error) {
	if cfg.EncryptionOnly {
		if cfg.RecipientMaxExpired > 0 {
			return nil, errors.New("expired recipient certificates are not permitted in encryption-only mode")
		}
		cfg.RecipientMaxExpired = 0
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Report == nil {
		cfg.Report = func(Severity, Category, string) {}
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	s := &Sender{cfg: cfg}
	if cfg.HybridExperimental {
		cfg.Report(SeverityWarning, CategorySecurity, "hybrid UDP is experimental and has not been security-reviewed; do not use for production")
	}
	s.Reload()
	return s, nil
}

// Reload rereads the identity and recipient directories.
func (s *Sender) Reload() error {
	var ids []*Identity
	var idWarn, rWarn []string
	var idErr, rErr error
	if !s.cfg.EncryptionOnly {
		if s.cfg.HybridExperimental {
			ids, idWarn, idErr = loadPQIdentities(s.cfg.IdentityDir, s.cfg.SenderDN, s.cfg.IdentityKeyPasswordFile)
		} else {
			ids, idWarn, idErr = loadIdentities(s.cfg.IdentityDir, s.cfg.SenderDN, s.cfg.IdentityKeyPasswordFile)
		}
	}
	var recips []candidate
	if s.cfg.HybridExperimental {
		pub, err := loadPQPublic(s.cfg.RecipientPublicKeyFile)
		rErr = err
		if err == nil {
			recips = []candidate{{fp: pqFingerprint(pub), hybridPublic: pub, path: s.cfg.RecipientPublicKeyFile}}
		}
	} else if s.cfg.RecipientPublicKeyFile != "" {
		var pub *ecdsa.PublicKey
		var fp [32]byte
		pub, fp, rErr = loadRawPublicKey(s.cfg.RecipientPublicKeyFile)
		if rErr == nil {
			recips = []candidate{{fp: fp, rawPublic: pub, path: s.cfg.RecipientPublicKeyFile}}
		}
	} else {
		recips, rWarn, rErr = loadCandidates(s.cfg.RecipientCertDir, s.cfg.RecipientDN)
	}
	for _, w := range append(idWarn, rWarn...) {
		s.cfg.Report(SeverityWarning, CategoryCertificate, w)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	if idErr != nil {
		// Keep the last loaded identity while it remains permitted.
		errs = append(errs, fmt.Errorf("identity directory %s: %w", s.cfg.IdentityDir, idErr))
		s.cfg.Report(SeverityWarning, CategoryCertificate, errs[len(errs)-1].Error()+"; keeping previously loaded identities")
	} else {
		s.identities = ids
	}
	if rErr != nil {
		// Pause rather than continuing with the last recipient trust set.
		if s.cfg.RecipientPublicKeyFile != "" {
			errs = append(errs, fmt.Errorf("recipient public key %s: %w", s.cfg.RecipientPublicKeyFile, rErr))
		} else {
			errs = append(errs, fmt.Errorf("recipient certificate directory %s: %w", s.cfg.RecipientCertDir, rErr))
		}
		s.recipients, s.recipientOK = nil, false
	} else {
		s.recipients, s.recipientOK = recips, true
	}
	now := s.cfg.Now()
	s.selectLocked(now)
	s.retireLocked(now)
	return errors.Join(errs...)
}

type selection struct {
	identity *Identity
	recip    *candidate
}

func (s *Sender) selectLocked(now time.Time) selection {
	id, idExpired := chooseIdentity(s.identities, now, s.cfg.SenderMaxExpired)
	rc, rExpired := chooseCandidate(s.recipients, now, s.cfg.RecipientMaxExpired)
	var problem string
	sev := SeverityError
	switch {
	case !s.cfg.EncryptionOnly && id == nil:
		problem = fmt.Sprintf("no usable sender certificate for %s in %s; data paused", s.cfg.SenderDN, s.cfg.IdentityDir)
	case rc == nil:
		problem = fmt.Sprintf("no usable recipient certificate for %s in %s; data paused", s.cfg.RecipientDN, s.cfg.RecipientCertDir)
	case idExpired:
		problem, sev = fmt.Sprintf("using expired sender certificate %s (notAfter %s)", id.CertPath, id.Cert.NotAfter.UTC().Format(time.RFC3339)), SeverityWarning
	case rExpired:
		problem, sev = fmt.Sprintf("using expired recipient certificate %s (notAfter %s)", rc.path, rc.chain[0].NotAfter.UTC().Format(time.RFC3339)), SeverityWarning
	}
	if problem != s.lastReport {
		if problem != "" {
			s.cfg.Report(sev, CategoryCertificate, problem)
		} else if s.lastReport != "" {
			s.cfg.Report(SeverityInfo, CategoryCertificate, "authenticated UDP certificates usable again")
		}
		s.lastReport, s.lastSev = problem, sev
	}
	return selection{identity: id, recip: rc}
}

// permittedLocked reports whether a key's certificates are still selectable.
func (s *Sender) permittedLocked(k *sendKey, now time.Time) bool {
	idOK, rOK := s.cfg.EncryptionOnly, false
	for _, id := range s.identities {
		if id.Fingerprint == k.senderFP && !now.Before(id.Cert.NotBefore) && expiryAllowed(id.Cert.NotAfter, now, s.cfg.SenderMaxExpired) {
			idOK = true
		}
	}
	for _, c := range s.recipients {
		if c.fp == k.recipFP && (c.rawPublic != nil || c.hybridPublic != nil || (!now.Before(c.chain[0].NotBefore) && expiryAllowed(c.chain[0].NotAfter, now, s.cfg.RecipientMaxExpired))) {
			rOK = true
		}
	}
	return idOK && rOK
}

// updateLocked retires unusable keys, starts and promotes the next key and
// returns key-exchange datagrams that are due.
func (s *Sender) updateLocked(now time.Time) [][]byte {
	sel := s.selectLocked(now)
	s.retireLocked(now)
	if (!s.cfg.EncryptionOnly && sel.identity == nil) || sel.recip == nil {
		s.next = nil
		return nil
	}
	var desiredS [32]byte
	if sel.identity != nil {
		desiredS = sel.identity.Fingerprint
	}
	desiredR := sel.recip.fp
	if s.next != nil && (s.next.senderFP != desiredS || s.next.recipFP != desiredR || !now.Before(s.next.expires)) {
		s.next = nil
	}
	if s.next == nil && s.needNextLocked(now, desiredS, desiredR) {
		k, err := s.buildKeyLocked(randomID(), sel, now)
		if err != nil {
			s.cfg.Report(SeverityError, CategorySecurity, "cannot create traffic-key exchange: "+err.Error())
			return nil
		}
		s.next = k
	}
	var out [][]byte
	for _, k := range []*sendKey{s.current, s.next} {
		if k == nil {
			continue
		}
		if k.firstSent.IsZero() {
			k.firstSent = now
		}
		if k.lastSent.IsZero() || now.Sub(k.lastSent) >= s.cfg.ExchangeInterval {
			k.lastSent = now
			out = append(out, k.exchange...)
		}
	}
	if s.next != nil && now.Sub(s.next.firstSent) >= s.cfg.Preannounce {
		s.current, s.next = s.next, nil
	}
	return out
}

func (s *Sender) retireLocked(now time.Time) {
	if s.current != nil && (!now.Before(s.current.expires) || !s.permittedLocked(s.current, now)) {
		s.current = nil
	}
	if s.next != nil && !s.permittedLocked(s.next, now) {
		s.next = nil
	}
}

func (s *Sender) needNextLocked(now time.Time, desiredS, desiredR [32]byte) bool {
	k := s.current
	if k == nil || k.senderFP != desiredS || k.recipFP != desiredR {
		return true
	}
	window := 2 * s.cfg.Preannounce
	if !now.Before(k.expires.Add(-window)) {
		return true
	}
	if k.counter*4 >= k.maxDgrams*3 || k.bytes >= k.maxBytes/4*3 {
		return true
	}
	elapsed := now.Sub(k.created)
	datagramsLeft := estimatedUsageTime(k.counter, k.maxDgrams, elapsed)
	bytesLeft := estimatedUsageTime(k.bytes, k.maxBytes, elapsed)
	return min(datagramsLeft, bytesLeft) <= window
}

func estimatedUsageTime(used, limit uint64, elapsed time.Duration) time.Duration {
	const maxDuration = time.Duration(1<<63 - 1)
	if used == 0 || elapsed <= 0 {
		return maxDuration
	}
	if used >= limit {
		return 0
	}
	estimate := float64(elapsed) * float64(limit-used) / float64(used)
	if estimate >= float64(maxDuration) {
		return maxDuration
	}
	return time.Duration(estimate)
}

func randomID() [16]byte {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic(err)
	}
	return id
}

func (s *Sender) newKeyLocked(id [16]byte) (*sendKey, error) {
	now := s.cfg.Now()
	sel := s.selectLocked(now)
	if (!s.cfg.EncryptionOnly && sel.identity == nil) || sel.recip == nil {
		return nil, ErrNotReady
	}
	return s.buildKeyLocked(id, sel, now)
}

func (s *Sender) buildKeyLocked(id [16]byte, sel selection, now time.Time) (*sendKey, error) {
	created := now.Truncate(time.Second)
	expires := created.Add(s.cfg.MaxKeyAge.Truncate(time.Second))
	traffic := make([]byte, 32)
	if _, err := rand.Read(traffic); err != nil {
		return nil, err
	}
	var m []byte
	packetType := byte(PacketExchange)
	if s.cfg.EncryptionOnly {
		packetType = PacketBaseExchange
	}
	if s.cfg.HybridExperimental {
		var err error
		m, err = s.buildPQExchange(id, sel, created, expires, traffic, packetType)
		if err != nil {
			return nil, err
		}
	} else {
		var pkR []byte
		var err error
		if sel.recip.rawPublic != nil {
			key, keyErr := sel.recip.rawPublic.ECDH()
			err = keyErr
			if err == nil {
				pkR = key.Bytes()
			}
		} else {
			pkR, err = ecdhPublic(sel.recip.chain[0])
		}
		if err != nil {
			return nil, err
		}
		kem, _, _ := Suite.Params()
		pk, err := kem.Scheme().UnmarshalBinaryPublicKey(pkR)
		if err != nil {
			return nil, err
		}
		info := hpkeInfo
		if s.cfg.EncryptionOnly {
			info = hpkeBaseInfo
		}
		hs, err := Suite.NewSender(pk, info)
		if err != nil {
			return nil, err
		}
		var enc []byte
		var sealer hpke.Sealer
		if s.cfg.EncryptionOnly {
			enc, sealer, err = hs.Setup(rand.Reader)
		} else {
			skS, keyErr := ecdhPrivate(sel.identity.Key)
			if keyErr != nil {
				return nil, keyErr
			}
			sk, keyErr := kem.Scheme().UnmarshalBinaryPrivateKey(skS)
			if keyErr != nil {
				return nil, keyErr
			}
			enc, sealer, err = hs.SetupAuth(rand.Reader, sk)
		}
		if err != nil {
			return nil, err
		}
		ex := Exchange{KeyID: id, RecipientFP: sel.recip.fp, Created: uint64(created.Unix()), Expires: uint64(expires.Unix()), Enc: enc, Ciphertext: make([]byte, exchangeCTSize)}
		if sel.identity != nil {
			for _, c := range sel.identity.Chain {
				ex.Certs = append(ex.Certs, c.Raw)
			}
		}
		m = ex.Marshal()
		ct, err := sealer.Seal(traffic, exchangeAADFor(packetType, m))
		if err != nil {
			return nil, err
		}
		copy(m[len(m)-exchangeCTSize:], ct)
	}
	if len(m) > s.cfg.MaxExchangeBytes {
		return nil, fmt.Errorf("key exchange of %d bytes exceeds udpAuthMaxExchangeBytes %d", len(m), s.cfg.MaxExchangeBytes)
	}
	count := 1
	var per int
	for {
		if count > s.cfg.MaxExchangeFragments || count > 0xffff {
			return nil, fmt.Errorf("key exchange needs %d fragments, above udpAuthMaxExchangeFragments %d", count, s.cfg.MaxExchangeFragments)
		}
		per = s.cfg.PayloadSize - ExchangeFragmentHeaderSize - exchangeMerkleDepth(uint16(count))*sha256.Size
		if per < 1 {
			return nil, fmt.Errorf("payload size %d cannot fit a key-exchange fragment and its Merkle proof", s.cfg.PayloadSize)
		}
		needed := (len(m) + per - 1) / per
		if needed == count {
			break
		}
		count = needed
	}
	chunks := make([][]byte, count)
	for i := 0; i < count; i++ {
		end := (i + 1) * per
		if end > len(m) {
			end = len(m)
		}
		chunks[i] = m[i*per : end]
	}
	root, proofs, err := buildExchangeMerkle(chunks)
	if err != nil {
		return nil, err
	}
	version := byte(ExchangeVersion)
	if s.cfg.HybridExperimental {
		version = HybridExchangeVersion
	}
	var frags [][]byte
	for i := range chunks {
		frag := encodeExchangeFragment(packetType, version, id, root, uint16(i), uint16(count), proofs[i], chunks[i])
		frags = append(frags, frag)
	}
	block, err := aes.NewCipher(traffic)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	var senderFP [32]byte
	if sel.identity != nil {
		senderFP = sel.identity.Fingerprint
	}
	return &sendKey{
		id: id, aead: aead, created: created, expires: expires,
		senderFP: senderFP, recipFP: sel.recip.fp, exchange: frags,
		maxDgrams: s.cfg.MaxDatagramsPerKey, maxBytes: s.cfg.MaxBytesPerKey,
	}, nil
}

// Tick performs time-based work and returns key-exchange datagrams to send.
// Call it at least once per second and before the first Encode.
func (s *Sender) Tick() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updateLocked(s.cfg.Now())
}

// SelectedSender returns the fingerprint of the currently selected sender
// certificate (zero if none).
func (s *Sender) SelectedSender() [32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, _ := chooseIdentity(s.identities, s.cfg.Now(), s.cfg.SenderMaxExpired)
	if id == nil {
		return [32]byte{}
	}
	return id.Fingerprint
}

// Ready reports whether Encode can currently use a traffic key.
func (s *Sender) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current != nil && s.cfg.Now().Before(s.current.expires)
}

// ErrMessageTooLarge is returned for messages that can never be sent.
var ErrMessageTooLarge = errors.New("message cannot be sent with authenticated UDP")

// FragmentCapacity returns the payload bytes per datagram for a message ID.
func (s *Sender) FragmentCapacity(id string) int {
	return s.cfg.PayloadSize - DataOverhead - len(id)
}

// Encode encrypts one message into data datagrams using a reserved,
// consecutive counter range.
func (s *Sender) Encode(id string, payload []byte, compressed bool) ([][]byte, error) {
	capacity := s.FragmentCapacity(id)
	if len(id) > 0xffff || capacity < 1 {
		return nil, fmt.Errorf("%w: message ID of %d bytes does not fit in payloadSize %d", ErrMessageTooLarge, len(id), s.cfg.PayloadSize)
	}
	n := (len(payload) + capacity - 1) / capacity
	if n == 0 {
		n = 1
	}
	if n > 0xffff || uint64(n) > s.cfg.MaxDatagramsPerKey {
		return nil, fmt.Errorf("%w: %d fragments", ErrMessageTooLarge, n)
	}
	total := uint64(n)*uint64(DataHeaderSize+3+len(id)) + uint64(len(payload))
	if total > s.cfg.MaxBytesPerKey {
		return nil, fmt.Errorf("%w: exceeds udpAuthMaxBytesPerKey", ErrMessageTooLarge)
	}
	s.mu.Lock()
	now := s.cfg.Now()
	if s.cfg.EncryptionOnly || s.cfg.HybridExperimental {
		s.retireLocked(now)
	}
	k := s.current
	if k == nil {
		s.mu.Unlock()
		return nil, ErrNotReady
	}
	if !k.fits(now, uint64(n), total) {
		if s.next != nil && s.next.fits(now, uint64(n), total) && !s.next.firstSent.IsZero() &&
			now.Sub(s.next.firstSent) >= s.cfg.Preannounce {
			s.current, s.next = s.next, nil
			k = s.current
		} else {
			s.mu.Unlock()
			return nil, ErrNotReady
		}
	}
	base := uint32(k.counter)
	k.counter += uint64(n)
	k.bytes += total
	s.mu.Unlock()

	inner := byte(innerMessage)
	if compressed {
		inner |= innerCompressed
	}
	out := make([][]byte, n)
	for i := 0; i < n; i++ {
		start := i * capacity
		end := start + capacity
		if end > len(payload) {
			end = len(payload)
		}
		frag := payload[start:end]
		pt := make([]byte, 0, 3+len(id)+len(frag))
		pt = append(pt, inner, byte(len(id)>>8), byte(len(id)))
		pt = append(pt, id...)
		pt = append(pt, frag...)
		counter := base + uint32(i)
		hdr := EncodeDataHeader(k.id, counter, uint16(i), uint16(n), uint16(len(pt)+TagSize))
		if s.cfg.HybridExperimental {
			hdr[4] = pqVersion
		}
		out[i] = k.aead.Seal(hdr, dataNonce(counter), pt, append([]byte(nil), hdr...))
	}
	return out, nil
}
