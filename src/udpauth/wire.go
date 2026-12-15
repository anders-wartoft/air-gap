package udpauth

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/cloudflare/circl/hpke"
)

// CIRCLVersion is the CIRCL module version verified against RFC 9180 vectors.
const CIRCLVersion = "v1.6.5"

// Suite is DHKEM(P-256, HKDF-SHA256), HKDF-SHA256, AES-256-GCM.
var Suite = hpke.NewSuite(hpke.KEM_P256_HKDF_SHA256, hpke.KDF_HKDF_SHA256, hpke.AEAD_AES256GCM)

var hpkeInfo = []byte("AGAU-v1-HPKE-auth")
var hpkeBaseInfo = []byte("AGAU-v1-HPKE-encryption-only")

const (
	Version = 1

	PacketData         = 1
	PacketExchange     = 2
	PacketStatus       = 3
	PacketBaseExchange = 4

	ExchangeVersion            = 3
	HybridExchangeVersion      = 4
	HeaderSize                 = 6
	ExchangeFragmentHeaderSize = HeaderSize + 16 + sha256.Size + 2 + 2 + 2
	DataHeaderSize             = HeaderSize + 16 + 4 + 2 + 2 + 2
	StatusHeaderSize           = HeaderSize + 1 + 1 + 1 + 2
	TagSize                    = 16
	// DataOverhead is the per-datagram overhead excluding the message ID.
	DataOverhead = DataHeaderSize + TagSize + 3

	MaxStatusPayload = 1024
	maxTimestamp     = 253402300799
	encSize          = 65
	exchangeCTSize   = 48
	maxExchangeCerts = 16

	suiteKEM  = 0x0010
	suiteKDF  = 0x0001
	suiteAEAD = 0x0002

	innerMessage    = 0x06
	innerCompressed = 0x20
)

var magic = [4]byte{'A', 'G', 'A', 'U'}

var (
	ErrNotAGAU        = errors.New("not an authenticated-mode (AGAU) datagram")
	ErrVersion        = errors.New("unsupported AGAU version")
	ErrMalformed      = errors.New("malformed AGAU datagram")
	ErrUnknownPacket  = errors.New("unknown AGAU packet type")
	ErrStatusTooShort = errors.New("payload size too small for STATUS")
)

func header(packetType byte) []byte {
	return []byte{magic[0], magic[1], magic[2], magic[3], Version, packetType}
}

// checkHeader validates the common header and returns the packet type.
func checkHeader(d []byte) (byte, error) {
	return checkHeaderVersion(d, Version)
}

func checkHeaderVersion(d []byte, version byte) (byte, error) {
	if len(d) < HeaderSize || [4]byte(d[:4]) != magic {
		return 0, ErrNotAGAU
	}
	if d[4] != version {
		return 0, ErrVersion
	}
	return d[5], nil
}

// Category is the untrusted STATUS category.
type Category uint8

const (
	CategoryGeneral Category = iota
	CategorySecurity
	CategoryCertificate
	CategoryTransport
	CategoryKafka
	CategoryResource
	CategoryStartup
	CategoryShutdown
)

var categoryNames = []string{"general", "security", "certificate", "transport", "kafka", "resource", "startup", "shutdown"}

func (c Category) String() string {
	if int(c) < len(categoryNames) {
		return categoryNames[c]
	}
	return fmt.Sprintf("unknown(%d)", uint8(c))
}

// Severity is the untrusted STATUS severity.
type Severity uint8

const (
	SeverityUnknown Severity = iota
	SeverityInfo
	SeverityWarning
	SeverityError
)

var severityNames = []string{"unknown", "info", "warning", "error"}

func (s Severity) String() string {
	if int(s) < len(severityNames) {
		return severityNames[s]
	}
	return fmt.Sprintf("unknown(%d)", uint8(s))
}

// Status is a decoded unauthenticated STATUS datagram.
type Status struct {
	Category  Category
	Severity  Severity
	Truncated bool
	Payload   []byte
}

// Label describes the STATUS metadata for downstream output.
func (s Status) Label() string {
	l := "unauthenticated category=" + s.Category.String() + " severity=" + s.Severity.String()
	if s.Truncated {
		l += " truncated"
	}
	return l
}

// EncodeStatus builds a STATUS datagram, truncating text at a UTF-8 boundary
// to fit both MaxStatusPayload and maxPacket.
func EncodeStatus(cat Category, sev Severity, text string, maxPacket int) []byte {
	limit := MaxStatusPayload
	if room := maxPacket - StatusHeaderSize; room < limit {
		limit = room
	}
	if limit < 0 {
		limit = 0
	}
	payload := []byte(text)
	truncated := false
	if len(payload) > limit {
		truncated = true
		payload = payload[:limit]
		for len(payload) > 0 && !utf8.Valid(payload) {
			payload = payload[:len(payload)-1]
		}
	}
	d := header(PacketStatus)
	flags := byte(0)
	if truncated {
		flags = 1
	}
	d = append(d, byte(cat), byte(sev), flags)
	d = binary.BigEndian.AppendUint16(d, uint16(len(payload)))
	return append(d, payload...)
}

// DecodeStatus strictly parses a STATUS datagram.
func DecodeStatus(d []byte) (Status, error) {
	t, err := checkHeader(d)
	if err != nil {
		return Status{}, err
	}
	if t != PacketStatus || len(d) < StatusHeaderSize {
		return Status{}, ErrMalformed
	}
	if d[8]&^1 != 0 {
		return Status{}, fmt.Errorf("%w: reserved STATUS flags set", ErrMalformed)
	}
	n := int(binary.BigEndian.Uint16(d[9:11]))
	if n > MaxStatusPayload || len(d) != StatusHeaderSize+n {
		return Status{}, fmt.Errorf("%w: STATUS length", ErrMalformed)
	}
	payload := d[StatusHeaderSize:]
	if !utf8.Valid(payload) {
		return Status{}, fmt.Errorf("%w: STATUS is not UTF-8", ErrMalformed)
	}
	return Status{Category: Category(d[6]), Severity: Severity(d[7]), Truncated: d[8]&1 == 1, Payload: append([]byte(nil), payload...)}, nil
}

// ExchangeFragment is one fragment of an assembled key exchange.
type ExchangeFragment struct {
	KeyID [16]byte
	Root  [32]byte
	Index uint16
	Count uint16
	Proof [][32]byte
	Data  []byte
}

func EncodeExchangeFragment(id [16]byte, root [32]byte, index, count uint16, proof [][32]byte, data []byte) []byte {
	return encodeExchangeFragment(PacketExchange, ExchangeVersion, id, root, index, count, proof, data)
}

func encodeExchangeFragment(packetType, version byte, id [16]byte, root [32]byte, index, count uint16, proof [][32]byte, data []byte) []byte {
	d := header(packetType)
	d[4] = version
	d = append(d, id[:]...)
	d = append(d, root[:]...)
	d = binary.BigEndian.AppendUint16(d, index)
	d = binary.BigEndian.AppendUint16(d, count)
	d = binary.BigEndian.AppendUint16(d, uint16(len(data)))
	for _, sibling := range proof {
		d = append(d, sibling[:]...)
	}
	return append(d, data...)
}

func DecodeExchangeFragment(d []byte) (ExchangeFragment, error) {
	return decodeExchangeFragment(d, PacketExchange)
}

func decodeExchangeFragment(d []byte, packetType byte) (ExchangeFragment, error) {
	return decodeExchangeFragmentVersion(d, packetType, ExchangeVersion)
}

func decodeExchangeFragmentVersion(d []byte, packetType, version byte) (ExchangeFragment, error) {
	t, err := checkHeaderVersion(d, version)
	if err != nil {
		return ExchangeFragment{}, err
	}
	if t != packetType || len(d) < ExchangeFragmentHeaderSize {
		return ExchangeFragment{}, ErrMalformed
	}
	var f ExchangeFragment
	copy(f.KeyID[:], d[6:22])
	copy(f.Root[:], d[22:54])
	f.Index = binary.BigEndian.Uint16(d[54:56])
	f.Count = binary.BigEndian.Uint16(d[56:58])
	n := int(binary.BigEndian.Uint16(d[58:60]))
	if f.Count == 0 || f.Index >= f.Count || n == 0 {
		return ExchangeFragment{}, fmt.Errorf("%w: exchange fragment framing", ErrMalformed)
	}
	proofCount := exchangeMerkleDepth(f.Count)
	dataOffset := ExchangeFragmentHeaderSize + proofCount*sha256.Size
	if len(d) != dataOffset+n {
		return ExchangeFragment{}, fmt.Errorf("%w: exchange fragment framing", ErrMalformed)
	}
	f.Proof = make([][32]byte, proofCount)
	for i := range f.Proof {
		copy(f.Proof[i][:], d[ExchangeFragmentHeaderSize+i*sha256.Size:ExchangeFragmentHeaderSize+(i+1)*sha256.Size])
	}
	f.Data = d[dataOffset:]
	return f, nil
}

func exchangeMerkleDepth(count uint16) int {
	depth, width := 0, 1
	for width < int(count) {
		width <<= 1
		depth++
	}
	return depth
}

func exchangeMerkleLeaf(index, count uint16, data []byte) [32]byte {
	h := sha256.New()
	var prefix [7]byte
	prefix[0] = 0
	binary.BigEndian.PutUint16(prefix[1:3], index)
	binary.BigEndian.PutUint16(prefix[3:5], count)
	binary.BigEndian.PutUint16(prefix[5:7], uint16(len(data)))
	_, _ = h.Write(prefix[:])
	_, _ = h.Write(data)
	var digest [32]byte
	copy(digest[:], h.Sum(nil))
	return digest
}

func exchangeMerklePadding(index, count uint16) [32]byte {
	var input [5]byte
	input[0] = 2
	binary.BigEndian.PutUint16(input[1:3], count)
	binary.BigEndian.PutUint16(input[3:5], index)
	return sha256.Sum256(input[:])
}

func exchangeMerkleParent(left, right [32]byte) [32]byte {
	var input [1 + 2*sha256.Size]byte
	input[0] = 1
	copy(input[1:1+sha256.Size], left[:])
	copy(input[1+sha256.Size:], right[:])
	return sha256.Sum256(input[:])
}

func buildExchangeMerkle(chunks [][]byte) ([32]byte, [][][32]byte, error) {
	if len(chunks) == 0 || len(chunks) > 0xffff {
		return [32]byte{}, nil, errors.New("exchange fragment count is out of range")
	}
	count := uint16(len(chunks))
	width := 1
	for width < len(chunks) {
		width <<= 1
	}
	levels := make([][][32]byte, 1, exchangeMerkleDepth(count)+1)
	levels[0] = make([][32]byte, width)
	for i, chunk := range chunks {
		if len(chunk) == 0 || len(chunk) > 0xffff {
			return [32]byte{}, nil, errors.New("exchange fragment length is out of range")
		}
		levels[0][i] = exchangeMerkleLeaf(uint16(i), count, chunk)
	}
	for i := len(chunks); i < width; i++ {
		levels[0][i] = exchangeMerklePadding(uint16(i), count)
	}
	for len(levels[len(levels)-1]) > 1 {
		current := levels[len(levels)-1]
		parent := make([][32]byte, len(current)/2)
		for i := range parent {
			parent[i] = exchangeMerkleParent(current[i*2], current[i*2+1])
		}
		levels = append(levels, parent)
	}
	proofs := make([][][32]byte, len(chunks))
	for i := range chunks {
		proofs[i] = make([][32]byte, len(levels)-1)
		index := i
		for level := 0; level < len(levels)-1; level++ {
			proofs[i][level] = levels[level][index^1]
			index >>= 1
		}
	}
	return levels[len(levels)-1][0], proofs, nil
}

func verifyExchangeFragment(f ExchangeFragment) bool {
	if f.Count == 0 || f.Index >= f.Count || len(f.Proof) != exchangeMerkleDepth(f.Count) {
		return false
	}
	digest := exchangeMerkleLeaf(f.Index, f.Count, f.Data)
	index := f.Index
	for _, sibling := range f.Proof {
		if index&1 == 0 {
			digest = exchangeMerkleParent(digest, sibling)
		} else {
			digest = exchangeMerkleParent(sibling, digest)
		}
		index >>= 1
	}
	return digest == f.Root
}

// Exchange is an assembled traffic-key exchange.
type Exchange struct {
	KeyID       [16]byte
	RecipientFP [32]byte
	Created     uint64
	Expires     uint64
	Certs       [][]byte
	Enc         []byte
	Ciphertext  []byte
}

// Marshal encodes the exchange. The HPKE associated data is the type-2
// header followed by everything except the ciphertext.
func (e Exchange) Marshal() []byte {
	b := binary.BigEndian.AppendUint16(nil, suiteKEM)
	b = binary.BigEndian.AppendUint16(b, suiteKDF)
	b = binary.BigEndian.AppendUint16(b, suiteAEAD)
	b = append(b, e.KeyID[:]...)
	b = append(b, e.RecipientFP[:]...)
	b = binary.BigEndian.AppendUint64(b, e.Created)
	b = binary.BigEndian.AppendUint64(b, e.Expires)
	b = binary.BigEndian.AppendUint16(b, uint16(len(e.Certs)))
	for _, c := range e.Certs {
		b = binary.BigEndian.AppendUint32(b, uint32(len(c)))
		b = append(b, c...)
	}
	b = append(b, e.Enc...)
	return append(b, e.Ciphertext...)
}

func exchangeAAD(marshalled []byte) []byte {
	return exchangeAADFor(PacketExchange, marshalled)
}

func exchangeAADFor(packetType byte, marshalled []byte) []byte {
	return append(header(packetType), marshalled[:len(marshalled)-exchangeCTSize]...)
}

func ParseExchange(b []byte) (Exchange, error) {
	return parseExchange(b, false)
}

func parseExchange(b []byte, encryptionOnly bool) (Exchange, error) {
	var e Exchange
	bad := func(what string) (Exchange, error) {
		return Exchange{}, fmt.Errorf("%w: exchange %s", ErrMalformed, what)
	}
	if len(b) < 6+16+32+16+2 {
		return bad("truncated")
	}
	if binary.BigEndian.Uint16(b[0:]) != suiteKEM || binary.BigEndian.Uint16(b[2:]) != suiteKDF || binary.BigEndian.Uint16(b[4:]) != suiteAEAD {
		return bad("unsupported suite")
	}
	copy(e.KeyID[:], b[6:22])
	copy(e.RecipientFP[:], b[22:54])
	e.Created = binary.BigEndian.Uint64(b[54:])
	e.Expires = binary.BigEndian.Uint64(b[62:])
	if e.Created > maxTimestamp || e.Expires > maxTimestamp || e.Expires <= e.Created {
		return bad("timestamps")
	}
	n := int(binary.BigEndian.Uint16(b[70:]))
	if (n == 0) != encryptionOnly || n > maxExchangeCerts {
		return bad("certificate count")
	}
	pos := 72
	for i := 0; i < n; i++ {
		if len(b)-pos < 4 {
			return bad("truncated")
		}
		l := int(binary.BigEndian.Uint32(b[pos:]))
		pos += 4
		if l == 0 || l > len(b)-pos {
			return bad("certificate length")
		}
		e.Certs = append(e.Certs, b[pos:pos+l])
		pos += l
	}
	if len(b)-pos != encSize+exchangeCTSize {
		return bad("length")
	}
	e.Enc = b[pos : pos+encSize]
	e.Ciphertext = b[pos+encSize:]
	return e, nil
}

// DataHeader is the authenticated header of a data datagram.
type DataHeader struct {
	KeyID   [16]byte
	Counter uint32
	Index   uint16
	Count   uint16
}

func EncodeDataHeader(id [16]byte, counter uint32, index, count, ctLen uint16) []byte {
	d := make([]byte, 0, DataHeaderSize+int(ctLen))
	d = append(d, header(PacketData)...)
	d = append(d, id[:]...)
	d = binary.BigEndian.AppendUint32(d, counter)
	d = binary.BigEndian.AppendUint16(d, index)
	d = binary.BigEndian.AppendUint16(d, count)
	return binary.BigEndian.AppendUint16(d, ctLen)
}

// DecodeData parses a data datagram and returns its header and ciphertext.
func DecodeData(d []byte) (DataHeader, []byte, error) {
	return decodeDataVersion(d, Version)
}

func decodeDataVersion(d []byte, version byte) (DataHeader, []byte, error) {
	t, err := checkHeaderVersion(d, version)
	if err != nil {
		return DataHeader{}, nil, err
	}
	if t != PacketData || len(d) < DataHeaderSize {
		return DataHeader{}, nil, ErrMalformed
	}
	var h DataHeader
	copy(h.KeyID[:], d[6:22])
	h.Counter = binary.BigEndian.Uint32(d[22:26])
	h.Index = binary.BigEndian.Uint16(d[26:28])
	h.Count = binary.BigEndian.Uint16(d[28:30])
	n := int(binary.BigEndian.Uint16(d[30:32]))
	if h.Count == 0 || h.Index >= h.Count || h.Counter < uint32(h.Index) {
		return DataHeader{}, nil, fmt.Errorf("%w: data fragment range", ErrMalformed)
	}
	if uint64(h.Counter-uint32(h.Index))+uint64(h.Count)-1 > 0xffffffff {
		return DataHeader{}, nil, fmt.Errorf("%w: data fragment range", ErrMalformed)
	}
	if n < TagSize+3 || len(d) != DataHeaderSize+n {
		return DataHeader{}, nil, fmt.Errorf("%w: data length", ErrMalformed)
	}
	return h, d[DataHeaderSize:], nil
}

func dataNonce(counter uint32) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint32(n[8:], counter)
	return n
}

// openAuth sets up an HPKE Auth-mode receiver context.
func openAuth(skR, pkS, enc, info []byte) (hpke.Opener, error) {
	kem, _, _ := Suite.Params()
	scheme := kem.Scheme()
	sk, err := scheme.UnmarshalBinaryPrivateKey(skR)
	if err != nil {
		return nil, err
	}
	pk, err := scheme.UnmarshalBinaryPublicKey(pkS)
	if err != nil {
		return nil, err
	}
	r, err := Suite.NewReceiver(sk, info)
	if err != nil {
		return nil, err
	}
	return r.SetupAuth(enc, pk)
}

func openBase(skR, enc []byte) (hpke.Opener, error) {
	kem, _, _ := Suite.Params()
	sk, err := kem.Scheme().UnmarshalBinaryPrivateKey(skR)
	if err != nil {
		return nil, err
	}
	r, err := Suite.NewReceiver(sk, hpkeBaseInfo)
	if err != nil {
		return nil, err
	}
	return r.Setup(enc)
}
