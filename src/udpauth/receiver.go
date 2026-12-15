package udpauth

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	stdhpke "crypto/hpke"
	"crypto/mldsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"

	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudflare/circl/hpke"
)

// ReceiverConfig configures downstream authenticated UDP.
type ReceiverConfig struct {
	EncryptionOnly          bool
	HybridExperimental      bool
	RecipientPrivateKeyFile string
	RecipientDN             DN
	IdentityDir             string
	IdentityKeyPasswordFile string
	TrustMode               TrustMode
	SenderTrustDir          string
	AllowlistFile           string
	CRLDir                  string
	CRLFailurePolicy        CRLPolicy
	SenderMaxExpired        int64
	RecipientMaxExpired     int64

	MaxKeyAge       time.Duration
	ExpiryGrace     time.Duration
	FutureTolerance time.Duration

	MaxExchangeBytes           int
	MaxExchangeFragments       int
	MaxIncompleteExchanges     int
	ExchangeReassemblyTimeout  time.Duration
	ExchangeReassemblyMaxBytes int
	MaxKeysPerSender           int
	MaxKeysTotal               int
	StatusDatagramsPerSecond   float64
	StatusBurstDatagrams       float64
	MaxMessageFragments        int
	MaxReassemblyEntries       int

	Now    func() time.Time
	Report ReportFunc
}

func (c *ReceiverConfig) validate() error {
	var errs []error
	if c.HybridExperimental && c.RecipientPrivateKeyFile == "" {
		errs = append(errs, errors.New("hybrid-experimental requires a recipient private key file"))
	}
	if c.RecipientPrivateKeyFile == "" && c.RecipientDN.IsZero() {
		errs = append(errs, errors.New("udpAuthRecipientDN is required"))
	}
	if c.RecipientPrivateKeyFile == "" && c.IdentityDir == "" {
		errs = append(errs, errors.New("udpAuthRecipientIdentityDir is required"))
	}
	if !c.EncryptionOnly && c.SenderTrustDir == "" {
		errs = append(errs, errors.New("udpAuthSenderTrustDir is required"))
	}
	if c.HybridExperimental && !c.EncryptionOnly && c.AllowlistFile == "" {
		errs = append(errs, errors.New("udpAuthSenderAllowlistFile is required for hybrid-experimental"))
	}
	if c.HybridExperimental && !c.EncryptionOnly && c.SenderMaxExpired != 0 {
		errs = append(errs, errors.New("hybrid-experimental does not allow expired sender certificates"))
	}
	switch {
	case c.EncryptionOnly:
	case c.TrustMode == TrustPin:
		if c.AllowlistFile == "" {
			errs = append(errs, errors.New("udpAuthSenderAllowlistFile is required in pin mode"))
		}
		if c.CRLDir != "" {
			errs = append(errs, errors.New("udpAuthCRLDir is not supported in pin mode"))
		}
	case c.TrustMode == TrustCA:
	default:
		errs = append(errs, errors.New("udpAuthSenderTrustMode must be \"ca\" or \"pin\""))
	}
	if c.MaxKeyAge <= 0 {
		errs = append(errs, errors.New("udpAuthMaxKeyAgeSeconds must be positive"))
	}
	if c.ExpiryGrace < 0 || c.FutureTolerance < 0 {
		errs = append(errs, errors.New("grace and future tolerance must not be negative"))
	}
	if c.MaxExchangeBytes <= 0 || c.MaxExchangeFragments <= 0 || c.MaxIncompleteExchanges <= 0 ||
		c.ExchangeReassemblyTimeout <= 0 || c.ExchangeReassemblyMaxBytes <= 0 || c.MaxKeysPerSender <= 0 ||
		c.MaxKeysTotal <= 0 || c.StatusDatagramsPerSecond <= 0 || c.StatusBurstDatagrams < 1 ||
		c.MaxMessageFragments <= 0 || c.MaxReassemblyEntries <= 0 {
		errs = append(errs, errors.New("udpAuth resource limits must be positive"))
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	return errors.Join(errs...)
}

// ResultKind classifies a handled datagram.
type ResultKind int

const (
	ResultNone ResultKind = iota
	ResultMessage
	ResultStatus
)

// Result is the outcome of Receiver.Handle.
type Result struct {
	Kind        ResultKind
	MessageType uint8
	ID          string
	Payload     []byte
	Status      Status
	SenderDN    string
}

// Stats is a snapshot of receiver counters.
type Stats struct {
	DroppedNoKey      uint64
	ExchangesRejected uint64
	ExchangesAccepted uint64
	StatusDropped     uint64
	DataRejected      uint64
}

type recipientPair struct {
	fp            [32]byte
	cert          *x509.Certificate
	key           *ecdsa.PrivateKey
	sk            []byte
	hybridPrivate stdhpke.PrivateKey
	path          string
}

type rkey struct {
	id            [16]byte
	aead          cipher.AEAD
	created       time.Time
	expires       time.Time
	accepted      time.Time
	senderDN      string
	chain         []*x509.Certificate
	recipFP       [32]byte
	recipNotAfter time.Time
	hash          [32]byte
}

type pendingExchange struct {
	count    uint16
	frags    map[uint16][]byte
	size     int
	started  time.Time
	poisoned bool
}

const exchangeFragmentMemoryOverhead = 96

type exchangeAssemblyKey struct {
	id    [16]byte
	root  [32]byte
	count uint16
}

type msgKey struct {
	id   [16]byte
	base uint32
}

type pendingMessage struct {
	count    uint16
	inner    byte
	msgID    string
	frags    map[uint16][]byte
	senderDN string
	seq      uint64
}

// Receiver verifies and decrypts authenticated UDP datagrams.
type Receiver struct {
	cfg ReceiverConfig

	mu         sync.Mutex
	recipients map[[32]byte]*recipientPair
	trustOK    bool
	pins       map[[32]byte]*x509.Certificate
	allowlist  []DN
	cas        []*x509.Certificate
	crls       []*x509.RevocationList
	exchanges  map[exchangeAssemblyKey]*pendingExchange
	exBytes    int
	messages   map[msgKey]*pendingMessage
	msgSeq     uint64
	tokens     float64
	tokenTime  time.Time

	keysMu sync.RWMutex
	keys   map[[16]byte]*rkey

	droppedNoKey, exRejected, exAccepted, statusDropped, dataRejected atomic.Uint64
}

// NewReceiver validates cfg and loads key material. Directory problems are
// reported but not fatal; configuration errors are.
func NewReceiver(cfg ReceiverConfig) (*Receiver, error) {
	if cfg.EncryptionOnly {
		if cfg.RecipientMaxExpired > 0 {
			return nil, errors.New("expired recipient certificates are not permitted in encryption-only mode")
		}
		cfg.RecipientMaxExpired = 0
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	r := &Receiver{
		cfg:        cfg,
		recipients: map[[32]byte]*recipientPair{},
		exchanges:  map[exchangeAssemblyKey]*pendingExchange{},
		messages:   map[msgKey]*pendingMessage{},
		keys:       map[[16]byte]*rkey{},
		tokens:     cfg.StatusBurstDatagrams,
		tokenTime:  cfg.Now(),
	}
	if cfg.HybridExperimental {
		r.report(SeverityWarning, CategorySecurity, "hybrid UDP is experimental and has not been security-reviewed; do not use for production")
		if !cfg.EncryptionOnly && cfg.TrustMode == TrustCA {
			r.report(SeverityWarning, CategorySecurity, "hybrid UDP with CA sender trust is post-quantum authenticated only when the complete certificate chain and trust anchor use ML-DSA-65; classical CA chains remain vulnerable to quantum certificate forgery; prefer pin mode unless the full chain is verified as post-quantum")
		}
	}
	if err := r.Reload(); err != nil {
		r.report(SeverityError, CategoryCertificate, err.Error())
	}
	return r, nil
}

func (r *Receiver) report(sev Severity, cat Category, msg string) {
	if r.cfg.Report != nil {
		r.cfg.Report(sev, cat, msg)
	}
}

// Stats returns counter values.
func (r *Receiver) Stats() Stats {
	return Stats{
		DroppedNoKey:      r.droppedNoKey.Load(),
		ExchangesRejected: r.exRejected.Load(),
		ExchangesAccepted: r.exAccepted.Load(),
		StatusDropped:     r.statusDropped.Load(),
		DataRejected:      r.dataRejected.Load(),
	}
}

// Reload rereads recipient pairs and sender trust, then re-evaluates
// active traffic keys.
func (r *Receiver) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.cfg.Now()
	var errs []error
	warn := func(ws []string) {
		for _, w := range ws {
			r.report(SeverityWarning, CategoryCertificate, w)
		}
	}

	if err := r.reloadRecipientsLocked(warn); err != nil {
		errs = append(errs, err)
	}

	switch {
	case r.cfg.EncryptionOnly:
	case r.cfg.TrustMode == TrustPin:
		pins, ws, err := loadPins(r.cfg.SenderTrustDir)
		warn(ws)
		var allow []DN
		if err == nil {
			allow, err = LoadAllowlist(r.cfg.AllowlistFile)
		}
		if err != nil {
			r.trustOK = false
			r.pins, r.allowlist = nil, nil
			errs = append(errs, fmt.Errorf("sender trust: %w", err))
		} else {
			r.trustOK = true
			r.pins, r.allowlist = pins, allow
		}
	case r.cfg.TrustMode == TrustCA:
		cas, ws, err := loadCAs(r.cfg.SenderTrustDir)
		warn(ws)
		var allow []DN
		if err == nil && r.cfg.HybridExperimental {
			allow, err = LoadAllowlist(r.cfg.AllowlistFile)
		}
		if err != nil {
			if r.cfg.HybridExperimental {
				r.trustOK, r.cas, r.allowlist = false, nil, nil
			}
			errs = append(errs, fmt.Errorf("sender trust: %w", err))
		} else {
			r.cas = cas
			r.trustOK = true
			if r.cfg.HybridExperimental {
				r.allowlist = allow
			}
		}
		if r.cfg.CRLDir != "" {
			crls, ws, err := loadCRLs(r.cfg.CRLDir)
			warn(ws)
			if err != nil {
				r.crls = nil
				errs = append(errs, fmt.Errorf("CRL directory: %w", err))
			} else {
				r.crls = crls
			}
		}
	}

	r.keysMu.Lock()
	for id, k := range r.keys {
		if _, ok := r.recipients[k.recipFP]; !ok {
			delete(r.keys, id)
			continue
		}
		if !r.cfg.EncryptionOnly {
			if _, err := r.trustLocked(k.chain, k.accepted, now, false); err != nil {
				r.report(SeverityWarning, CategorySecurity, fmt.Sprintf("discarding traffic key from %q: %v", k.senderDN, err))
				delete(r.keys, id)
			}
		}
	}
	r.keysMu.Unlock()
	return errors.Join(errs...)
}

func (r *Receiver) reloadRecipientsLocked(warn func([]string)) error {
	if r.cfg.HybridExperimental {
		key, err := loadPQPrivate(r.cfg.RecipientPrivateKeyFile)
		if err != nil {
			r.recipients = map[[32]byte]*recipientPair{}
			return fmt.Errorf("hybrid recipient private key: %w", err)
		}
		if w := permissionWarning(r.cfg.RecipientPrivateKeyFile); w != "" {
			warn([]string{w})
		}
		fp := pqFingerprint(key.PublicKey())
		r.recipients = map[[32]byte]*recipientPair{fp: {fp: fp, hybridPrivate: key, path: r.cfg.RecipientPrivateKeyFile}}
		return nil
	}
	if r.cfg.RecipientPrivateKeyFile != "" {
		key, err := loadIdentityPrivateKey(r.cfg.RecipientPrivateKeyFile, r.cfg.IdentityKeyPasswordFile)
		if err != nil {
			r.recipients = map[[32]byte]*recipientPair{}
			return fmt.Errorf("recipient private key: %w", err)
		}
		fp, err := rawPublicFingerprint(&key.PublicKey)
		if err != nil {
			return err
		}
		sk, err := ecdhPrivate(key)
		if err != nil {
			return err
		}
		if w := permissionWarning(r.cfg.RecipientPrivateKeyFile); w != "" {
			warn([]string{w})
		}
		r.recipients = map[[32]byte]*recipientPair{fp: {fp: fp, key: key, sk: sk, path: r.cfg.RecipientPrivateKeyFile}}
		return nil
	}
	cands, ws, err := loadCandidates(r.cfg.IdentityDir, r.cfg.RecipientDN)
	warn(ws)
	if err != nil {
		return fmt.Errorf("recipient identity directory: %w", err)
	}
	next := map[[32]byte]*recipientPair{}
	for _, c := range cands {
		keyPath := strings.TrimSuffix(c.path, ".crt") + ".key"
		key, err := loadIdentityPrivateKey(keyPath, r.cfg.IdentityKeyPasswordFile)
		if err == nil && !keyMatches(key, c.chain[0]) {
			err = errors.New("private key does not match certificate")
		}
		var sk []byte
		if err == nil {
			sk, err = ecdhPrivate(key)
		}
		if err != nil {
			if old, ok := r.recipients[c.fp]; ok {
				next[c.fp] = old
			}
			warn([]string{fmt.Sprintf("recipient key %s: %v", keyPath, err)})
			continue
		}
		if w := permissionWarning(keyPath); w != "" {
			warn([]string{w})
		}
		next[c.fp] = &recipientPair{fp: c.fp, cert: c.chain[0], key: key, sk: sk, path: c.path}
	}
	r.recipients = next
	if len(next) == 0 {
		return fmt.Errorf("no usable recipient certificate for %q in %s", r.cfg.RecipientDN.String(), r.cfg.IdentityDir)
	}
	return nil
}

// trustLocked checks the sender chain against current trust. caTime is the
// time at which CA certificates must be valid.
func (r *Receiver) trustLocked(chain []*x509.Certificate, caTime, now time.Time, report bool) (DN, error) {
	if !r.trustOK {
		return DN{}, errors.New("sender trust is not available")
	}
	leaf := chain[0]
	if r.cfg.HybridExperimental && (now.Before(leaf.NotBefore) || now.After(leaf.NotAfter)) {
		return DN{}, errors.New("sender certificate is not currently valid")
	}
	dn, err := DNFromCertificate(leaf)
	if err != nil {
		return DN{}, fmt.Errorf("sender subject: %w", err)
	}
	if r.cfg.HybridExperimental && !containsDN(r.allowlist, dn) {
		return DN{}, fmt.Errorf("sender %q is not in the allowlist", dn.String())
	}
	switch r.cfg.TrustMode {
	case TrustPin:
		if _, ok := r.pins[Fingerprint(leaf)]; !ok {
			return DN{}, fmt.Errorf("sender certificate %s is not pinned", fpString(Fingerprint(leaf)))
		}
		if !containsDN(r.allowlist, dn) {
			return DN{}, fmt.Errorf("sender %q is not in the allowlist", dn.String())
		}
	case TrustCA:
		ws, err := verifyCA(chain, r.cas, r.crls, r.cfg.CRLDir != "", r.cfg.CRLFailurePolicy, caTime, now)
		if err != nil {
			return DN{}, err
		}
		if report {
			for _, w := range ws {
				r.report(SeverityWarning, CategoryCertificate, w)
			}
		}
	}
	return dn, nil
}

// Handle processes one datagram. d may be borrowed; it is not retained.
func (r *Receiver) Handle(d []byte) (Result, error) {
	version := byte(Version)
	if r.cfg.HybridExperimental {
		version = pqVersion
	}
	if len(d) < HeaderSize || [4]byte(d[:4]) != magic {
		return Result{}, ErrNotAGAU
	}
	packetType := d[5]
	switch packetType {
	case PacketExchange, PacketBaseExchange:
		expectedExchangeVersion := byte(ExchangeVersion)
		expectedProfile, receivedProfile := "classical", "hybrid-experimental"
		if r.cfg.HybridExperimental {
			expectedExchangeVersion = HybridExchangeVersion
			expectedProfile, receivedProfile = receivedProfile, expectedProfile
		}
		if d[4] != expectedExchangeVersion {
			if (r.cfg.HybridExperimental && d[4] == ExchangeVersion) ||
				(!r.cfg.HybridExperimental && d[4] == HybridExchangeVersion) {
				return Result{}, r.rejectExchangeProfileMismatch(expectedProfile, receivedProfile)
			}
			return Result{}, ErrVersion
		}
		version = expectedExchangeVersion
	case PacketStatus:
		version = Version
	}
	if _, err := checkHeaderVersion(d, version); err != nil {
		return Result{}, err
	}
	switch packetType {
	case PacketStatus:
		if !r.takeStatusToken() {
			r.statusDropped.Add(1)
			return Result{}, errors.New("STATUS rate limit exceeded")
		}
		st, err := DecodeStatus(d)
		if err != nil {
			return Result{}, err
		}
		return Result{Kind: ResultStatus, Status: st}, nil
	case PacketExchange:
		if r.cfg.EncryptionOnly {
			return Result{}, errors.New("authenticated UDP exchange rejected on encryption-only listener")
		}
		return Result{}, r.handleExchange(d)
	case PacketBaseExchange:
		if !r.cfg.EncryptionOnly {
			return Result{}, errors.New("encryption-only exchange rejected on authenticated listener")
		}
		return Result{}, r.handleExchange(d)
	case PacketData:
		return r.handleData(d)
	}
	return Result{}, ErrUnknownPacket
}

func (r *Receiver) rejectExchangeProfileMismatch(expected, received string) error {
	err := fmt.Errorf("profile mismatch: expected %s, received %s", expected, received)
	r.exRejected.Add(1)
	r.report(SeverityWarning, CategorySecurity, "rejected key exchange: "+err.Error())
	return err
}

func (r *Receiver) takeStatusToken() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.cfg.Now()
	if el := now.Sub(r.tokenTime).Seconds(); el > 0 {
		r.tokens += el * r.cfg.StatusDatagramsPerSecond
		if r.tokens > r.cfg.StatusBurstDatagrams {
			r.tokens = r.cfg.StatusBurstDatagrams
		}
	}
	r.tokenTime = now
	if r.tokens < 1 {
		return false
	}
	r.tokens--
	return true
}

func (r *Receiver) handleExchange(d []byte) error {
	packetType := byte(PacketExchange)
	if r.cfg.EncryptionOnly {
		packetType = PacketBaseExchange
	}
	version := byte(ExchangeVersion)
	if r.cfg.HybridExperimental {
		version = HybridExchangeVersion
	}
	f, err := decodeExchangeFragmentVersion(d, packetType, version)
	if err != nil {
		return err
	}
	if int(f.Count) > r.cfg.MaxExchangeFragments {
		return r.rejectExchangeFragment(fmt.Errorf("key exchange has %d fragments, above limit %d", f.Count, r.cfg.MaxExchangeFragments))
	}
	if !verifyExchangeFragment(f) {
		return r.rejectExchangeFragment(fmt.Errorf("%w: exchange fragment Merkle proof mismatch", ErrMalformed))
	}
	if f.Count == 1 {
		return r.processExchange(f.KeyID, append([]byte(nil), f.Data...))
	}
	r.mu.Lock()
	now := r.cfg.Now()
	for key, p := range r.exchanges {
		if now.Sub(p.started) > r.cfg.ExchangeReassemblyTimeout {
			r.dropExchangeLocked(key)
		}
	}
	key := exchangeAssemblyKey{id: f.KeyID, root: f.Root, count: f.Count}
	p := r.exchanges[key]
	if p == nil {
		cost := len(f.Data) + exchangeFragmentMemoryOverhead
		if cost > r.cfg.ExchangeReassemblyMaxBytes {
			r.mu.Unlock()
			return errors.New("key-exchange fragment exceeds udpAuthExchangeReassemblyMaxBytes")
		}
		if len(r.exchanges) >= r.cfg.MaxIncompleteExchanges {
			oldestKey, oldest := r.oldestExchangeLocked()
			if oldest != nil && r.exBytes-oldest.size-exchangeFragmentMemoryOverhead*len(oldest.frags)+cost <= r.cfg.ExchangeReassemblyMaxBytes {
				r.dropExchangeLocked(oldestKey)
			} else {
				r.mu.Unlock()
				return errors.New("key-exchange reassembly memory limit reached")
			}
		} else if r.exBytes+cost > r.cfg.ExchangeReassemblyMaxBytes {
			r.mu.Unlock()
			return errors.New("key-exchange reassembly memory limit reached")
		}
		p = &pendingExchange{count: f.Count, frags: map[uint16][]byte{}, started: now}
		r.exchanges[key] = p
	}
	if old, ok := p.frags[f.Index]; ok {
		same := bytes.Equal(old, f.Data)
		r.mu.Unlock()
		if !same {
			return r.rejectExchangeFragment(fmt.Errorf("%w: conflicting exchange fragment", ErrMalformed))
		}
		return nil
	}
	cost := len(f.Data) + exchangeFragmentMemoryOverhead
	if p.size+len(f.Data) > r.cfg.MaxExchangeBytes {
		r.dropExchangeLocked(key)
		r.mu.Unlock()
		return r.rejectExchangeFragment(errors.New("key exchange exceeds udpAuthMaxExchangeBytes"))
	}
	if r.exBytes+cost > r.cfg.ExchangeReassemblyMaxBytes {
		r.mu.Unlock()
		return errors.New("key-exchange reassembly memory limit reached")
	}
	p.frags[f.Index] = append([]byte(nil), f.Data...)
	p.size += len(f.Data)
	r.exBytes += cost
	if len(p.frags) < int(p.count) {
		r.mu.Unlock()
		return nil
	}
	m := make([]byte, 0, p.size)
	for i := uint16(0); i < p.count; i++ {
		m = append(m, p.frags[i]...)
	}
	chunks := make([][]byte, p.count)
	for i := range chunks {
		chunks[i] = p.frags[uint16(i)]
	}
	root, _, err := buildExchangeMerkle(chunks)
	r.dropExchangeLocked(key)
	r.mu.Unlock()
	if err != nil || root != f.Root {
		return r.rejectExchangeFragment(fmt.Errorf("%w: assembled exchange Merkle root mismatch", ErrMalformed))
	}
	return r.processExchange(f.KeyID, m)
}

func (r *Receiver) oldestExchangeLocked() (exchangeAssemblyKey, *pendingExchange) {
	var oldestKey exchangeAssemblyKey
	var oldest *pendingExchange
	for key, pending := range r.exchanges {
		if oldest == nil || pending.started.Before(oldest.started) {
			oldestKey, oldest = key, pending
		}
	}
	return oldestKey, oldest
}

func (r *Receiver) dropExchangeLocked(key exchangeAssemblyKey) {
	if p, ok := r.exchanges[key]; ok {
		r.exBytes -= p.size + exchangeFragmentMemoryOverhead*len(p.frags)
		delete(r.exchanges, key)
	}
}

func (r *Receiver) rejectExchangeFragment(err error) error {
	r.exRejected.Add(1)
	r.report(SeverityWarning, CategorySecurity, "rejected key-exchange fragment: "+err.Error())
	return err
}

func (r *Receiver) processExchange(fragID [16]byte, m []byte) error {
	if err := r.acceptExchange(fragID, m); err != nil {
		if errors.Is(err, errDuplicateExchange) {
			return nil
		}
		r.exRejected.Add(1)
		r.report(SeverityWarning, CategorySecurity, "rejected key exchange: "+err.Error())
		return err
	}
	r.exAccepted.Add(1)
	return nil
}

var errDuplicateExchange = errors.New("duplicate key exchange")

func (r *Receiver) acceptExchange(fragID [16]byte, m []byte) error {
	if len(m) > r.cfg.MaxExchangeBytes {
		return errors.New("key exchange exceeds udpAuthMaxExchangeBytes")
	}
	var ex Exchange
	var pqex pqExchange
	var err error
	if r.cfg.HybridExperimental {
		pqex, err = parsePQExchange(m, r.cfg.EncryptionOnly)
		ex = pqex.Exchange
	} else {
		ex, err = parseExchange(m, r.cfg.EncryptionOnly)
	}
	if err != nil {
		return err
	}
	if ex.KeyID != fragID {
		return fmt.Errorf("%w: exchange key ID does not match fragments", ErrMalformed)
	}
	hash := sha256.Sum256(m)
	r.keysMu.RLock()
	existing := r.keys[ex.KeyID]
	r.keysMu.RUnlock()
	if existing != nil {
		if existing.hash == hash {
			return errDuplicateExchange
		}
		return errors.New("key ID already in use by a different exchange")
	}

	now := r.cfg.Now()
	created := time.Unix(int64(ex.Created), 0)
	expires := time.Unix(int64(ex.Expires), 0)
	if created.After(now.Add(r.cfg.FutureTolerance)) {
		return errors.New("key exchange created in the future")
	}
	if expires.Sub(created) > r.cfg.MaxKeyAge {
		return errors.New("traffic key lifetime exceeds udpAuthMaxKeyAgeSeconds")
	}
	if now.After(expires.Add(r.cfg.ExpiryGrace)) {
		return errors.New("traffic key has expired")
	}

	chain := make([]*x509.Certificate, 0, len(ex.Certs))
	for _, raw := range ex.Certs {
		c, err := x509.ParseCertificate(raw)
		if err != nil {
			return fmt.Errorf("%w: exchange certificate: %v", ErrMalformed, err)
		}
		chain = append(chain, c)
	}
	if !r.cfg.EncryptionOnly {
		leaf := chain[0]
		checkUsage := CheckLeafUsage
		if r.cfg.HybridExperimental {
			checkUsage = checkPQLeafUsage
		}
		if err := checkUsage(leaf); err != nil {
			return fmt.Errorf("sender certificate: %w", err)
		}
		if r.cfg.HybridExperimental && Fingerprint(leaf) != pqex.SenderFP {
			return errors.New("sender certificate fingerprint mismatch")
		}
		if leaf.NotBefore.After(created) || leaf.NotBefore.After(now) {
			return errors.New("sender certificate is not yet valid")
		}
		if expiredBeyond(leaf.NotAfter, created, r.cfg.SenderMaxExpired) {
			return errors.New("sender certificate expired beyond udpAuthSenderMaxExpiredSeconds")
		}
	}

	r.mu.Lock()
	recip := r.recipients[ex.RecipientFP]
	var dn DN
	if recip == nil {
		err = errors.New("key exchange is for an unknown recipient certificate")
	} else if recip.cert != nil && (recip.cert.NotBefore.After(created) || recip.cert.NotBefore.After(now)) {
		err = errors.New("recipient certificate is not yet valid")
	} else if recip.cert != nil && (expiredBeyond(recip.cert.NotAfter, created, r.cfg.RecipientMaxExpired) ||
		(r.cfg.EncryptionOnly && expiredBeyond(recip.cert.NotAfter, now, 0))) {
		err = errors.New("recipient certificate expired beyond udpAuthRecipientMaxExpiredSeconds")
	} else if !r.cfg.EncryptionOnly {
		dn, err = r.trustLocked(chain, now, now, true)
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}

	packetType := byte(PacketExchange)
	if r.cfg.EncryptionOnly {
		packetType = PacketBaseExchange
	}
	var traffic []byte
	if r.cfg.HybridExperimental {
		if !r.cfg.EncryptionOnly {
			pub := chain[0].PublicKey.(*mldsa.PublicKey)
			signed := append(pqHeader(packetType), m[:len(m)-len(pqex.Signature)]...)
			if err := mldsa.Verify(pub, signed, pqex.Signature, &mldsa.Options{Context: pqContext}); err != nil {
				return errors.New("hybrid exchange signature verification failed")
			}
		}
		opener, setupErr := stdhpke.NewRecipient(ex.Enc, recip.hybridPrivate, stdhpke.HKDFSHA256(), stdhpke.AES256GCM(), pqInfo(r.cfg.EncryptionOnly))
		if setupErr != nil {
			return fmt.Errorf("HPKE setup: %w", setupErr)
		}
		prefix := m[:len(m)-len(pqex.Signature)-exchangeCTSize]
		traffic, err = opener.Open(append(pqHeader(packetType), prefix...), ex.Ciphertext)
	} else {
		var opener hpke.Opener
		if r.cfg.EncryptionOnly {
			opener, err = openBase(recip.sk, ex.Enc)
		} else {
			pkS, keyErr := ecdhPublic(chain[0])
			if keyErr != nil {
				return keyErr
			}
			opener, err = openAuth(recip.sk, pkS, ex.Enc, hpkeInfo)
		}
		if err != nil {
			return fmt.Errorf("HPKE setup: %w", err)
		}
		traffic, err = opener.Open(ex.Ciphertext, exchangeAADFor(packetType, m))
	}
	if err != nil {
		return errors.New("key exchange authentication failed")
	}
	if len(traffic) != 32 {
		return fmt.Errorf("%w: traffic key length", ErrMalformed)
	}
	block, err := aes.NewCipher(traffic)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	k := &rkey{id: ex.KeyID, aead: aead, created: created, expires: expires, accepted: now,
		senderDN: dn.String(), chain: chain, recipFP: ex.RecipientFP, hash: hash}
	if r.cfg.EncryptionOnly && recip.cert != nil {
		k.recipNotAfter = recip.cert.NotAfter
	}

	if r.cfg.EncryptionOnly || r.cfg.HybridExperimental {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.recipients[ex.RecipientFP] != recip {
			return errors.New("recipient key changed while processing exchange")
		}
		if r.cfg.HybridExperimental && !r.cfg.EncryptionOnly {
			if _, err := r.trustLocked(chain, now, r.cfg.Now(), false); err != nil {
				return fmt.Errorf("sender trust changed while processing exchange: %w", err)
			}
		}
	}
	r.keysMu.Lock()
	defer r.keysMu.Unlock()
	if old := r.keys[ex.KeyID]; old != nil {
		if old.hash == hash {
			return errDuplicateExchange
		}
		return errors.New("key ID already in use by a different exchange")
	}
	perSender := 0
	for id, o := range r.keys {
		if now.After(o.expires.Add(r.cfg.ExpiryGrace)) {
			delete(r.keys, id)
			continue
		}
		if o.senderDN == k.senderDN {
			perSender++
		}
	}
	if perSender >= r.cfg.MaxKeysPerSender {
		return fmt.Errorf("sender %q has too many active traffic keys", k.senderDN)
	}
	if len(r.keys) >= r.cfg.MaxKeysTotal {
		return errors.New("too many active traffic keys")
	}
	r.keys[k.id] = k
	return nil
}

func (r *Receiver) handleData(d []byte) (Result, error) {
	version := byte(Version)
	if r.cfg.HybridExperimental {
		version = pqVersion
	}
	h, ct, err := decodeDataVersion(d, version)
	if err != nil {
		return Result{}, err
	}
	if int(h.Count) > r.cfg.MaxMessageFragments {
		r.dataRejected.Add(1)
		return Result{}, fmt.Errorf("message has %d fragments, above limit %d", h.Count, r.cfg.MaxMessageFragments)
	}
	r.keysMu.RLock()
	k := r.keys[h.KeyID]
	r.keysMu.RUnlock()
	if k == nil {
		r.droppedNoKey.Add(1)
		return Result{}, errors.New("no traffic key for data datagram")
	}
	if r.cfg.Now().After(k.expires.Add(r.cfg.ExpiryGrace)) {
		r.droppedNoKey.Add(1)
		return Result{}, errors.New("traffic key has expired")
	}
	if r.cfg.HybridExperimental && !r.cfg.EncryptionOnly &&
		(r.cfg.Now().Before(k.chain[0].NotBefore) || r.cfg.Now().After(k.chain[0].NotAfter)) {
		r.dataRejected.Add(1)
		return Result{}, errors.New("sender certificate is not currently valid")
	}
	if !k.recipNotAfter.IsZero() && r.cfg.Now().After(k.recipNotAfter) {
		r.droppedNoKey.Add(1)
		return Result{}, errors.New("recipient certificate has expired")
	}
	pt, err := k.aead.Open(nil, dataNonce(h.Counter), ct, d[:DataHeaderSize])
	if err != nil {
		r.dataRejected.Add(1)
		return Result{}, errors.New("data datagram authentication failed")
	}
	if len(pt) < 3 || pt[0]&^innerCompressed != innerMessage {
		r.dataRejected.Add(1)
		return Result{}, fmt.Errorf("%w: inner message type", ErrMalformed)
	}
	idLen := int(binary.BigEndian.Uint16(pt[1:3]))
	if len(pt) < 3+idLen {
		r.dataRejected.Add(1)
		return Result{}, fmt.Errorf("%w: message ID length", ErrMalformed)
	}
	inner, msgID, frag := pt[0], string(pt[3:3+idLen]), pt[3+idLen:]
	if h.Count == 1 {
		return Result{Kind: ResultMessage, MessageType: inner, ID: msgID, Payload: frag, SenderDN: k.senderDN}, nil
	}

	key := msgKey{id: h.KeyID, base: h.Counter - uint32(h.Index)}
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.messages[key]
	if p == nil {
		if len(r.messages) >= r.cfg.MaxReassemblyEntries {
			r.evictOldestMessageLocked()
		}
		r.msgSeq++
		p = &pendingMessage{count: h.Count, inner: inner, msgID: msgID, frags: map[uint16][]byte{}, senderDN: k.senderDN, seq: r.msgSeq}
		r.messages[key] = p
	}
	if p.count != h.Count || p.inner != inner || p.msgID != msgID {
		delete(r.messages, key)
		r.dataRejected.Add(1)
		return Result{}, fmt.Errorf("%w: inconsistent message fragments", ErrMalformed)
	}
	p.frags[h.Index] = frag
	if len(p.frags) < int(p.count) {
		return Result{}, nil
	}
	delete(r.messages, key)
	size := 0
	for _, f := range p.frags {
		size += len(f)
	}
	payload := make([]byte, 0, size)
	for i := uint16(0); i < p.count; i++ {
		payload = append(payload, p.frags[i]...)
	}
	return Result{Kind: ResultMessage, MessageType: inner, ID: msgID, Payload: payload, SenderDN: k.senderDN}, nil
}

func (r *Receiver) evictOldestMessageLocked() {
	var oldest msgKey
	var seq uint64
	found := false
	for k, p := range r.messages {
		if !found || p.seq < seq {
			oldest, seq, found = k, p.seq, true
		}
	}
	if found {
		delete(r.messages, oldest)
	}
}
