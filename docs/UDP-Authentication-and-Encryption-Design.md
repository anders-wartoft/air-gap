# Authentication and encryption over a UDP diode

> **Status:** Design proposal for post-quantum UDP with an experimental
> implementation. The design has not been approved or security-reviewed, and
> the implementation must not be used in production. REQ-65 is the
> post-quantum umbrella requirement; UDP-specific requirements are in REQ-57.
> In particular, replay handling in REQ-57.05 and design/interoperability
> gates in REQ-57.08 and REQ-57.09 remain outstanding.
>
> Link security is unidirectional across the diode. The solution provides
> authenticated encryption from upstream to downstream, but not mutual
> authentication in the same sense as TLS with client and server
> authentication.

## Requirements and scope

- Upstream must encrypt data to the intended downstream recipient's public
  key.
- Downstream must accept only data authenticated as sent by a trusted
  upstream.
- One downstream must be able to handle multiple upstreams with separate
  identities and keys.
- UDP packets may be lost, duplicated, and reordered.
- The solution must not change the Kafka identity
  (`topic`, `partition`, `offset`) used for gap detection, resend, and
  deduplication.

Without a return channel, upstream cannot obtain cryptographic proof that
downstream possesses the private key or is available. Upstream can, however,
encrypt only to the recipient key installed and trusted locally. Therefore,
describe this as **sender-authenticated encryption with recipient-key binding**,
not full mTLS-like mutual authentication.

## Current state

The existing AGAU profile uses P-256 HPKE Auth for authenticated UDP and
P-256 HPKE Base for encryption-only. Traffic keys are reannounced and data
packets use AES-256-GCM. See the [UDP profile](UDP-Sender-Authentication.md)
and [wire format](../src/udpauth/wire.go). The older RSA format is a separate
transport path. The opt-in experimental profile also uses ML-KEM and ML-DSA
as described below; it is not approved for production. The implemented
experimental profile uses one configured raw recipient key at a time; it does
not implement overlapping recipient-key rotation. Exchange fragments now use
AGAU version 3 for the classical profile and version 4 for the hybrid profile.
All participants must be upgraded together. Classical data packets remain
version 1 and hybrid data packets remain version 2; profile mismatches are
rejected before reassembly and reported explicitly.

## Recommended cryptographic solution

Use [HPKE as specified in RFC 9180](https://www.rfc-editor.org/rfc/rfc9180)
for key exchange, not a custom RSA encryption and signature construction.

### Proposed post-quantum profile

- Use Go 1.27's HPKE Base with the hybrid KEM MLKEM768-X25519 (X-Wing,
  KEM ID `0x647a`), HKDF-SHA-256 (KDF ID `0x0001`), and AES-256-GCM
  (AEAD ID `0x0002`). X-Wing follows an IETF draft that may change.
- In authenticated mode, sign the complete canonical key exchange separately
  with ML-DSA-65 and a domain-separated context. Go's HPKE API does not offer
  Auth mode. The signing key is separate from the HPKE key and TLS keys.
- Encryption-only mode uses the same KEM without a signature. Anyone with
  the recipient's public key can therefore create valid traffic; this is not
  sender authentication.
- Use HPKE only for a new random 32-byte traffic key. Data packets use
  separate AES-256-GCM encryption so packet loss or reordering does not
  desynchronize HPKE's internal counter.
- The profile, mode, and key material must be explicitly configured.
  An unknown or invalid suite, signature, key, or version must be rejected
  without fallback. Classical profiles must continue to work separately.

This is a proposed composition, not a reviewed standard for AGAU. A classical
CA chain remains a classical trust dependency. A static recipient key does not
provide forward secrecy if the key is compromised later. The signature
authenticates the key exchange; it is not an asymmetric signature on each
individual data packet. A recipient possessing the traffic key can also
create valid AEAD packets. The signature therefore does not prove the origin
of each individual event to a third party.

### Candidate wire format for review

This is a concrete proposal, not a registered or approved format. All integers
are unsigned big-endian; lengths are in bytes. Version and mode are selected
in local configuration, not negotiated from an incoming packet. The hybrid
data packets and canonical signed-exchange header use AGAU version `2`.
Classical exchange fragments use outer envelope version `3`; hybrid exchange
fragments use outer envelope version `4`. Packet type `2` denotes signed
exchanges and `4` unsigned exchanges. Classical data and STATUS remain version
1. A receiver reports a profile mismatch when it sees the other profile's
exchange-envelope version.

A reassembled exchange consists of the following fields in exact order:

| Field | Size |
|---|---:|
| KEM, KDF, and AEAD IDs | 2 bytes each |
| Random traffic-key ID | 16 |
| Recipient hybrid public-key fingerprint | 32 |
| Creation and expiry times, Unix seconds | 8 each |
| Signer's DER certificate fingerprint | 32 |
| Certificate count | 2 |
| For each certificate: DER length and DER | 4 + length |
| HPKE `enc` | 1,120 |
| HPKE ciphertext including tag | 48 |
| ML-DSA-65 signature, authenticated mode only | 3,309 |

The wire format has no separate recipient-key ID. The recipient-key
fingerprint is SHA-256 over ASCII
`AGAU-v2-recipient-key`, followed by a zero byte and the KEM's serialized
public key; downstream uses it to select the matching configured private key.
The signer certificate fingerprint is SHA-256 over its complete
DER encoding. In encryption-only mode, the signer fingerprint is 32 zero
bytes, the certificate count is zero, and the signature is absent. In
authenticated mode, at least one certificate must be present, the first must
be the signer, and its fingerprint must match the field. At most 16
certificates are allowed. Reject extra bytes, invalid lengths, invalid counts,
or an incorrect suite.

The common AGAU header is `AGAU` followed by the version byte and packet
type. The proposed HPKE `info` is ASCII `AGAU-v2-HPKE-authenticated` or
`AGAU-v2-HPKE-encryption-only`, respectively. AAD is the common header
followed by all exchange fields through `enc`. The pure ML-DSA-65 signature
uses the context `AGAU-v2-key-exchange` and signs the common header followed
by all exchange fields through the HPKE ciphertext. The signature is not
included in its own input. The same header and bytes must be reconstructed
during verification; re-encoding certificates or alternative length encodings
are not permitted.

Each exchange fragment contains the common header, traffic-key ID (16 bytes),
Merkle root (32 bytes), index, count, data length (2 bytes each), the Merkle
proof, and fragment bytes. The proof has `ceil(log2(count))` 32-byte sibling
hashes, ordered from the leaf toward the root; its length is derived from the
fragment count. For a one-fragment exchange, the proof is empty.

The tree is padded to the next power of two. A data leaf is
`SHA-256(0x00 || index_be16 || count_be16 || data_length_be16 || fragment)`;
a padding leaf is `SHA-256(0x02 || count_be16 || padded_index_be16)`, and an
internal node is `SHA-256(0x01 || left || right)`. Indices and lengths are
unsigned big-endian. The receiver verifies each fragment's proof before
retaining its bytes, then checks the assembled root before parsing the
exchange. Thus a conflicting fragment that copies a visible root but changes
the data cannot evict or corrupt the valid fragment.

The root is not an authenticator: an attacker can create a separate valid tree
over junk fragments. Reassembly size, count, memory, and lifetime must remain
bounded. When the incomplete-entry limit is reached, evict the oldest
incomplete exchange to admit the new one; aggregate memory limits still apply.
An attacker who floods continuously can cause eviction, so this is not a
complete defense against denial of service.

### Exchange sizing

With these fields, an authenticated exchange is 4,581 bytes plus four length
bytes per certificate and the certificates' DER; encryption-only is 1,272
bytes. These totals include the suite, IDs, fingerprints, times, and other
fixed metadata. An ML-DSA-65 certificate whose signature is also ML-DSA-65 is
typically about 5.3 KB: roughly 1,952 bytes for its public key and 3,309 bytes
for its signature, plus X.509 encoding overhead. If both the leaf and its
intermediate have ML-DSA-65 keys and signatures, the authenticated exchange
can reach about 15.2 KB before fragment headers. Actual size depends on issuer
signature algorithms and certificate extensions.
The `udpAuthMaxExchangeBytes` default is 16,384 bytes except in hybrid
authenticated mode, where it is 32,768 bytes. Measure the actual DER chain
and configure the same per-exchange limit on senders and receiver. For
variable chain sizes, 65,536 bytes is a safer starting point. Also ensure the receiver's aggregate
`udpAuthExchangeReassemblyMaxBytes` limit can accommodate concurrently
reassembled exchanges.

A fixed fragment header adds 60 bytes per datagram, plus 32 bytes for each
Merkle proof level. With a maximum UDP payload of 1,400 bytes, a four-fragment
exchange has 1,276 data bytes per fragment; signed exchanges require at least
four fragments, while a 1,272-byte unsigned exchange fits in one. The result
must be verified with real certificates and MTU settings. If the same data-packet
format as AGAU v1 is used, it costs a 32-byte visible header, a 16-byte tag,
and at least a 3-byte encrypted inner header, plus the message ID; IP/UDP
headers are not included.

### Proposed provisioning

Downstream generates the hybrid key pair locally and exports only the public
key to upstream over an authenticated administrative channel. One candidate
is separate PEM blocks with the project-specific labels
`AGAU MLKEM768-X25519 PUBLIC KEY` and
`AGAU MLKEM768-X25519 PRIVATE KEY`, respectively, containing Go HPKE's
serialized key bytes. The labels are not standardized, and the key-byte
format, version binding, independent readers, backup, and private-key
protection must be approved before use. Never send the private key across the
diode or place it in upstream's certificate directory.

Upstream also has a separate ML-DSA-65 key and a non-CA certificate with
`digitalSignature`. Downstream verifies the pin or CA chain, identity, and
key usage against locally configured trust. Only locally verified material
may confer authorization; the certificate in the exchange is not a trust
root. Keys and trust sets need secure installation, rotation, and revocation
processes. The certificate profiles and CA products that can be used must be
verified. For local pin-mode test identities, use OpenSSL 3.5 or later with
ML-DSA enabled; macOS's system LibreSSL does not provide this algorithm. For
example:

```sh
openssl version
openssl list -public-key-algorithms | grep -i ML-DSA-65
openssl genpkey -algorithm ML-DSA-65 -out upstream.key
openssl req -new -x509 -key upstream.key -out upstream.crt -days 30 \
  -subj '/CN=upstream' \
  -addext 'basicConstraints=critical,CA:FALSE' \
  -addext 'keyUsage=critical,digitalSignature'
chmod 0600 upstream.key
```

Install the certificate in downstream's pin directory and allowlist the
matching subject DN. This self-signed example is for pin-mode testing only.
For CA mode, use a CA/toolchain that supports the chosen ML-DSA certificate
profile and verify the resulting chain with the deployed Go version.

## Keys and identities

- Each upstream in authenticated mode has an ML-DSA-65 signing key and a
  certificate-based identity. The existing pinned TLS identity is P-256 and
  therefore cannot be used as an ML-DSA key.
- The exchange's single 16-byte random traffic-key ID identifies the installed
  traffic key and is also carried by data packets and exchange fragments. It
  is not a recipient-key identifier.
- Each downstream currently has one configured raw HPKE recipient key for
  this profile. The exchange carries its 32-byte recipient-key fingerprint;
  downstream matches that fingerprint to the configured private key. Unknown
  fingerprints are rejected. A future multi-key profile could add an explicit
  recipient-key ID, but the current wire format does not have one.
- All key exchanges and data packets must contain a protocol version. Unknown
  versions and suites are rejected without silent fallback to the older
  format without sender authentication.

## Key exchange

For each new traffic key:

1. Upstream creates a new 32-byte traffic key using a CSPRNG.
2. Upstream creates a new HPKE Base context with downstream's hybrid public
   key and encrypts the traffic key.
3. The key-exchange message contains:
   - protocol version and suite ID
   - sender certificate and recipient-key fingerprint
   - the traffic key's random traffic-key ID and validity times
   - HPKE encapsulation (`enc`) and ciphertext
4. The protocol context (`info`) and AAD bind the application, mode, version,
   suite, and metadata. In authenticated mode, the entire canonical encoding
   is signed, including identities, traffic-key ID, recipient-key fingerprint,
   certificate chain, validity bounds, `enc`, and ciphertext. The sender
   fingerprint and certificate chain are also part of HPKE AAD, so another
   trusted upstream cannot re-sign the exchange under its own identity and
   have the recipient decrypt it successfully.
5. In authenticated mode, downstream checks size, certificate chain or pin,
   identity, key usage, and signature before accepting the traffic key. In
   encryption-only mode, there is no sender to verify. The ciphertext is then
   decapsulated with the correct private recipient key and its validity
   period is checked. Rejected data must not install or replace a key.
6. Upstream must transmit the complete key exchange before sending data under
   that traffic key. Repeat the identical exchange (same traffic-key ID, `enc`,
   ciphertext, and signature) throughout a preannouncement period, then start
   using the key. The current implementation defaults to retransmitting every
   5 seconds for a 10-second preannouncement; these are configurable with
   `udpAuthExchangeIntervalSeconds` and `udpAuthPreannounceSeconds`. This is a
   time-based delivery opportunity, not an acknowledgement: the sender cannot
   know whether downstream received the exchange. A new HPKE message with the
   same traffic-key ID must never contain a different traffic key. The sender
   prepares the next key when estimated remaining usage approaches twice the
   preannouncement interval (or at 75% of a configured usage limit). If the
   current key reaches its hard usage limit before preannouncement completes,
   sending pauses with `ErrNotReady`; the sender must not switch early.

The receiver permits a creation timestamp up to
`udpAuthFutureToleranceSeconds` ahead of its clock (default 300 seconds);
farther-future exchanges are rejected without installing a key. The receiver
also rejects an exchange after its expiry plus `udpAuthExpiryGraceSeconds`
(default 300 seconds). Both hosts need reasonably synchronized clocks:
configure a tolerance appropriate to measured clock skew, while recognizing
that increasing it also widens the acceptance window. Certificate validity
checks still apply independently. On a one-way link there is no remote clock
negotiation or acknowledgement.

### Key epoch and packet size

AGAU uses one random 128-bit traffic-key ID and a 32-bit packet counter.
Replay handling and the relationship between packet counters and process
restarts remain to be reviewed.

For Go 1.27's selected KEM, the encapsulation is 1,120 bytes and the
ML-DSA-65 signature is 3,309 bytes. An encrypted 32-byte traffic key with a
GCM tag is 48 bytes. See [Exchange sizing](#exchange-sizing) for total message
sizes, certificate overhead, fragment headers, and configured size limits.

A packet counter increases for each encrypted UDP fragment, not each Kafka
event. A new independent traffic key is required before the counter limit
and before any approved limits on message count, data volume, and lifetime.
A random traffic-key ID does not itself establish an ordering between process
restarts.

## Data packet encryption

Fragment the message first, then encrypt each UDP packet separately with
AES-GCM and the current traffic key.

Each data packet contains at least:

- traffic-key ID
- `packet_counter`
- ciphertext and AEAD tag
- encrypted Kafka identity: `topic`, `partition`, `offset`

Authenticate the visible header as AAD. Sender identity is bound through the
signed key exchange; the Kafka identity is authenticated as part of the
encrypted content.

AES-GCM requires that a nonce not be reused with the same traffic key. Use a
96-bit nonce guaranteed unique per key. Current AGAU uses eight zero bytes
followed by a 32-bit `packet_counter` in big-endian order. A new independent
traffic key may restart the counter from zero. Retransmission of an already
encrypted UDP packet must reuse exactly the same ciphertext, not re-encrypt
it with the same nonce.

## Downstream handling

- Extract and validate the fixed header before performing expensive
  cryptography.
- Select private recipient keys and trusted sender keys only from
  configuration; do not accept keys from the packet.
- Verify the ML-DSA signature in authenticated mode and the AEAD tag before
  using data-packet contents.
- Look up the traffic key by traffic-key ID and use the verified sender
  identity bound to the key during exchange.
- Reject packets whose key is missing or expired, or whose authentication
  fails. Log the reason and statistics without logging key material.
- Retain the active key and, during rotation, previous keys for a limited
  transition period so reordered UDP packets can be decrypted.
- Do not extend a key's validity because of packet activity. The receiver
  checks expiry on the data path. Expired key entries can remain in memory
  until a later exchange is accepted, but they are not usable after expiry.
  Replayed traffic must not extend the key's lifetime.

## Replay and packet ordering

Signatures and AES-GCM authenticate sender/content but do not prevent replay.
A replayed copy of a data packet retains its Kafka identity and can be
deduplicated later, but can still consume resources. A replayed key exchange
is also cryptographically valid.

The intended scope is to rely on the separate deduplication process for
duplicate events, not to add a replay window to the UDP profile. This assumes
deduplication is correctly installed and configured. Replays can still load
UDP and other resources, and valid old key exchanges can be replayed within
their validity limits. This does not satisfy REQ-57.05's replay-window
requirement and must not be described as replay prevention in the UDP
protocol.

UDP packets need not arrive in order. `packet_counter` is used to create
unique nonces; the receiver must not require strictly increasing arrival
order. If a packet cannot be decrypted because a key is missing or expired,
the lost Kafka event is handled by existing gap detection and resend.

## Traffic-key rotation and recipient-key rotation

The implementation periodically creates and preannounces a new traffic key
under the configured recipient key. It sends the exchange repeatedly during
the preannouncement period, then switches data to the new traffic-key ID.
Downstream may retain old traffic keys until their expiry and configured
grace, subject to key-count limits.

Recipient-key rotation is different. The current experimental profile accepts
one raw recipient private-key file, has no recipient-key ID, and provides no
overlapping recipient-key rotation. Coordinate sender and receiver updates
manually; traffic may be lost while their keys differ. The following is
future design work, not implemented behavior:

1. Define an authenticated recipient-key identifier and versioned mapping to
   multiple configured recipient keys.
2. Install the new private key downstream before distributing its public key
   to senders; define an explicit overlap and retirement policy.
3. Rotate the sender's ML-DSA identity separately. Downstream trusts it through
   its configured pin or CA policy; the signed exchange certificate is not a
   trust root.
4. Test reload, packet loss, replay, restart, rollback and old-key retirement.

## Summary

HPKE Base plus a separate ML-DSA signature can provide unidirectional
sender-authenticated key distribution. AES-GCM protects data packets. The
protocol, provisioning, replay rules, fixed test vectors, and measured
overhead must be completed under REQ-57.08 and REQ-57.09 and reviewed as part
of [REQ-65](../tests/docs/REQUIREMENTS.md#req-65--post-quantum-cryptographic-support);
the experimental implementation is not production-approved.

## Planned test cases

- Round trips for encryption and authenticated encryption, including
  multiple independent senders, fragmentation, loss, and reordering.
- Tamper with each of version, mode, suite, identities, recipient fingerprint,
  validity times, encapsulation, ciphertext, and signature; none may install a
  traffic key. Try the wrong recipient and untrusted and revoked certificates.
- Reject classical exchanges on the post-quantum profile and vice versa, and
  reject unsigned exchanges on an authenticated receiver.
- Verify key rotation, reload, invalid key material, packet limits, resource
  limits, and concurrent senders.
- Test and document the chosen replay behavior, restart, and recovery. Compare
  against independent test vectors and run end-to-end and performance
  measurements once the design has been approved.

## Initial design review

**Not approved for production.** The following must be resolved and
reviewed:

1. Verify and document how the partial addition interacts with the
   deduplication process during reordering, restart, recovery, and beyond its
   deduplication horizon. The UDP replay window in REQ-57.05 remains unmet.
2. Review the proposed canonical byte encoding, signature context, HPKE `info`
   and AAD, including length encoding, certificates, identifiers, and checks
   of fragment headers against reassembled content.
3. Specify an interoperable format and secure provisioning for the hybrid
   recipient key, including generation, out-of-band verification, storage,
   rotation, and revocation. The current single-key raw format cannot be
   assumed to be X.509 SubjectPublicKeyInfo or PKCS#8 merely because Go
   supports the HPKE key. Overlapping recipient-key rotation, with explicit
   key identification and a bounded period accepting both keys, is a blocking
   production gate, not optional future work.
4. Review the ML-DSA certificate profile and establish permitted identity,
   CA/pin policy, revocation lists, and key rotation. A classical CA chain
   does not provide post-quantum authentication of the entire chain.
5. Measure actual byte overhead with certificates and fragment headers at
   relevant MTUs; also define reassembly size and time limits before signature
   verification and assess resource-exhaustion risk.
6. Establish compatibility with the specific X-Wing revision, independent
   test vectors, a clock-skew policy, reload and rollback rules, and
   traffic-key and nonce limits
   and tests. Trust and recipient keys must still be valid when a key is
   installed, even if a reload occurs simultaneously. Also review the
   existing limitation that STATUS is unencrypted and unauthenticated.

This is an initial review, not an independent cryptographic review or
approval.
