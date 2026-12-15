# UDP sender authentication: draft specification

## Experimental hybrid profile

**Not security-reviewed; do not use in production.** Set
`udpAuthCryptoProfile=hybrid-experimental` on every sender and receiver.
This opts into a separate hybrid profile: HPKE Base with
MLKEM768-X25519, HKDF-SHA-256 and AES-256-GCM. Authenticated mode signs the
complete key exchange with ML-DSA-65; encryption-only mode does not sign it.
Classical profiles remain the default. Data and exchange packets use separate
profile-specific versions; a classical/hybrid mismatch is rejected, and
exchange mismatches produce an explicit profile warning. X-Wing follows an
evolving IETF draft, so this experimental format may change.

This profile does not prevent UDP replay or protect STATUS packets.
Deduplication only mitigates duplicate events within its configured history;
replays can still consume resources. A classical CA chain is a classical trust
dependency, and compromise of a static recipient private key can expose
recorded exchanges and traffic. A receiver possessing a traffic key can also
create valid data packets. Independent security review and interoperability
testing are still required.

The hybrid exchange includes a 16-byte random traffic-key ID and the
recipient-key fingerprint; it does not carry a separately assigned
recipient-key ID. The current implementation configures one raw recipient key
at a time. Overlapping recipient-key rotation is a blocking production gate,
not an operator-managed procedure. See the [design's exchange sizing
section](UDP-Authentication-and-Encryption-Design.md#exchange-sizing) for
message sizes, fragment overhead, and profile-specific
`udpAuthMaxExchangeBytes` defaults. Both endpoints must permit the complete
exchange and the downstream aggregate `udpAuthExchangeReassemblyMaxBytes`
must accommodate concurrent exchanges.

Classical exchange fragments use version 3 and hybrid exchange fragments use
version 4; the fragment carries a Merkle root and a proof path so each fragment
is checked before reassembly. A forged fragment that copies the visible root
but changes data is rejected without disturbing the legitimate exchange.
Untrusted roots can still create junk assemblies, so the receiver bounds
reassembly and evicts the oldest incomplete entry when its entry limit is
reached. Continuous flooding can still cause denial of service.
This changes the exchange wire format for classical and hybrid profiles, so
upgrade all participating components together. Classical data remains
version 1 and hybrid data remains version 2. A profile mismatch is reported
explicitly. Traffic keys are preannounced: by default, the sender retransmits
the same exchange every 5 seconds for a 10-second period before using the new
key. This provides no acknowledgement that downstream received it. The sender
prepares keys early based on estimated remaining usage, and pauses with
`ErrNotReady` rather than switching early if the current key reaches its hard
usage limit before preannouncement finishes.
Exchange timestamps use Unix seconds. Downstream accepts a creation time up
to `udpAuthFutureToleranceSeconds` (default 300 seconds) ahead of its clock
and rejects farther-future exchanges without installing the key. It allows
`udpAuthExpiryGraceSeconds` (default 300 seconds) after expiry. Keep both
systems' clocks synchronized; certificate validity checks apply separately.
Hybrid CA trust mode emits a startup warning: post-quantum authentication
requires the complete chain and trust anchor to use ML-DSA-65. Prefer pin mode
unless the full chain is verified as post-quantum.

Generate a recipient key on downstream using the packaged
`airgap-udp-hybrid-keygen`:

```sh
airgap-udp-hybrid-keygen -private /etc/airgap/recipient.key -public /etc/airgap/recipient.pub
```

The command refuses to overwrite existing files; it creates the private key
with mode 0600. These are unencrypted, project-specific PEM encodings, not
PKCS#8 or SubjectPublicKeyInfo. Restrict access to the private key, retain it
only on downstream, and securely provision and independently verify the
public-key file on upstream and resend. For an identical PEM copy, compare
`shasum -a 256 /etc/airgap/recipient.pub` over an independently trusted
channel. Key formats and fingerprints may change before approval.

### Creating an ML-DSA-65 sender certificate

Use OpenSSL 3.5 or later with ML-DSA enabled. macOS's system LibreSSL does not
provide ML-DSA; verify the selected OpenSSL before generating keys:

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

This self-signed example is for pin-mode testing: install `upstream.crt` in
downstream's sender trust directory and add its exact subject DN to the
allowlist. For CA mode, use a CA and certificate profile that support
ML-DSA-65, and verify interoperability with the deployed Go version. Keep CA
trust separate from sender identity; a classical CA remains a classical trust
dependency.

Common settings for upstream, resend and downstream:

```properties
udpAuthEnabled=true
udpAuthCryptoProfile=hybrid-experimental
udpAuthImportEnabled=false
```

Upstream and resend set `udpAuthRecipientPublicKeyFile` to their local copy;
downstream sets `udpAuthRecipientPrivateKeyFile` to its private key. Do not
set recipient certificate or recipient DN options. Choose the same
`udpAuthMode` on all participants. In `authenticated` mode, additionally:

- Give each sender an ML-DSA-65 certificate with `digitalSignature` key usage
  and its matching PKCS#8 private key, as `*.crt` and `*.key` in
  `udpAuthIdentityDir`; configure its exact `udpAuthSenderDN`. The private key
  may be encrypted with the existing password-file option.
- Configure downstream `udpAuthSenderTrustMode` as `pin` or `ca`, provide
  `udpAuthSenderTrustDir`, and configure `udpAuthSenderAllowlistFile` with
  each permitted sender DN, including in CA mode. Pin mode trusts exact
  sender leaves; CA mode verifies chains and optionally configured CRLs.
  Sender certificates must be currently valid; expiry exceptions are rejected.
- Automatic staged imports are not supported. Provision files directly,
  then use SIGHUP or the periodic reload. Raw recipient keys do not provide
  overlapping rotation: coordinate sender and receiver updates and expect
  possible loss while they differ.

In `encryption-only` mode omit sender identity and trust settings. Anyone
with the recipient public key can inject encrypted events. Use the existing
exchange and reassembly limits to bound pre-authentication work; large
signatures and certificates require multiple datagrams.

## Encryption-only mode

The following certificate and key instructions describe the default
`udpAuthCryptoProfile=classical`, not the experimental hybrid profile.

Set `udpAuthEnabled=true` and `udpAuthMode=encryption-only` on upstream,
resend and downstream. This mode encrypts event datagrams using HPKE Base
mode and AES-256-GCM. It **does not authenticate senders or prevent replay**:
anyone with the public key can inject encrypted events. Deduplication has
bounded history and is not UDP-level replay protection. STATUS packets remain
unencrypted and unauthenticated. Use this mode only where those risks are
acceptable. A listener accepts either authenticated or encryption-only
exchanges, never both. Encrypted modes do not fall back to plaintext.

Choose one recipient provisioning method:

1. **Certificate:** provision a P-256 non-CA certificate with keyAgreement
   usage and matching private key to downstream's `udpAuthIdentityDir`, named
   for example `recipient.crt` and `recipient.key`. Copy only the certificate
   to `udpAuthRecipientCertDir` on upstream and resend. Set
   `udpAuthRecipientDN` on all three to the output of
   `airgap-cert-subject recipient.crt`. Pre-issued overlapping recipient
   certificates with the same DN may be installed in advance; the newest
   currently valid certificate is selected. Encryption-only mode rejects
   expired recipient certificates regardless of the default `-1` expiry
   setting; a positive expiry allowance is not accepted. Independently compare
   the certificate fingerprints before trusting copies:

   ```sh
   openssl x509 -in recipient.crt -noout -fingerprint -sha256
   ```

   Upstream and resend:

   ```properties
   udpAuthEnabled=true
   udpAuthMode=encryption-only
   udpAuthRecipientDN=CN=downstream,O=Example
   udpAuthRecipientCertDir=/etc/airgap/recipient-certs
   ```

   Downstream:

   ```properties
   udpAuthEnabled=true
   udpAuthMode=encryption-only
   udpAuthRecipientDN=CN=downstream,O=Example
   udpAuthIdentityDir=/etc/airgap/recipient-identity
   ```
2. **Raw key:** generate a P-256 key pair on downstream, for example:

   ```sh
   openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out recipient.key
   chmod 600 recipient.key
   openssl pkey -in recipient.key -pubout -out recipient.pub
   ```

   Set `udpAuthRecipientPrivateKeyFile` to the private key on downstream and
   `udpAuthRecipientPublicKeyFile` to the copied public key on upstream and
   resend. Do not configure recipient DN or certificate directories in this
   case. Verify the SHA-256 fingerprint of the public key's DER-encoded
   SubjectPublicKeyInfo independently on both sides before enabling traffic:

   Upstream and resend:

   ```properties
   udpAuthEnabled=true
   udpAuthMode=encryption-only
   udpAuthRecipientPublicKeyFile=/etc/airgap/recipient.pub
   ```

   Downstream:

   ```properties
   udpAuthEnabled=true
   udpAuthMode=encryption-only
   udpAuthRecipientPrivateKeyFile=/etc/airgap/recipient.key
   ```

   Check the public-key fingerprints:

   ```sh
   openssl pkey -pubin -in recipient.pub -outform DER | openssl dgst -sha256
   openssl pkey -in recipient.key -pubout -outform DER | openssl dgst -sha256
   ```

   Protect the private key and transfer only the public key. If the private key
   is encrypted, set `udpAuthKeyPasswordFile` on downstream. Raw keys have no
   certificate validity dates; one key is active at a time. Coordinate
   rotation manually: pause senders, install the new downstream private key,
   install and verify its corresponding public key on each sender, reload or
   restart the processes, and resume. In-flight data may be lost during
   rotation. A one-way link cannot tell a sender that the receiver has a
   mismatched key; inspect downstream errors and verify delivery.

New certificate files and key replacements are checked at
`udpAuthDirectoryCheckSeconds` intervals or on SIGHUP. Configure the same mode
on all participants. Encryption-only senders share the receiver's
`udpAuthMaxKeysPerSender` limit because they have no authenticated identities.
The experimental hybrid UDP profile and its Docker testcase TC-65 exist, but
production approval remains pending under the
[REQ-65](../tests/docs/REQUIREMENTS.md#req-65--post-quantum-cryptographic-support)
umbrella and UDP requirements REQ-57.05, REQ-57.08 and REQ-57.09.

Status: authenticated UDP (`udpAuth*` settings, `airgap-cert-subject`) and the
`airgap-configure` utility are implemented and covered by unit tests and
Docker testcases TC-60 and TC-61. The combined Kafka/UDP calibration
(`upstream --calibrate` with the `downstream --calibrate` helper) is
implemented in [src/calibration](../src/calibration) and covered by unit tests
and Docker testcase TC-62; it replaces the earlier UDP-only command. Items
under [Open decisions](#open-decisions) are not implementation requirements
until they have been decided.

## Agreed requirements

- Add an opt-in sender-authenticated UDP mode. Existing legacy modes remain
  available separately. A receiver requiring authentication must not silently
  accept legacy or plaintext data or key exchanges. STATUS messages are an
  explicit exception: in authenticated UDP mode they are always sent without
  encryption or authentication, including when a traffic key is available.
  Run legacy and authenticated traffic on separate listeners or processes;
  an authenticated listener must not accept legacy traffic. Reject
  configurations enabling both authenticated UDP and legacy UDP encryption,
  and reject explicitly configured authenticated-UDP settings with TCP.
- Enable authenticated UDP separately on upstream, downstream, and resend
  with `udpAuthEnabled`; it defaults to `false`.
- Downstream must configure `udpAuthSenderTrustMode` as `ca` or `pin` when
  authenticated UDP is enabled; omission is a configuration error.
- Configure `udpAuthSenderDN` on upstream and resend, and
  `udpAuthRecipientDN` on upstream, downstream, and resend; these settings are
  required when authenticated UDP is enabled.
- Use `udpAuthIdentityDir` on each component, `udpAuthRecipientCertDir` on
  upstream and resend, and `udpAuthSenderTrustDir` on downstream. Require each
  applicable directory path when authenticated UDP is enabled.
- `udpAuthKeyPasswordFile` optionally names a file containing the passphrase
  for encrypted PKCS#8 private keys in `udpAuthIdentityDir`. It applies to
  upstream, resend, and downstream, and the same passphrase must decrypt every
  key in that component's identity directory. Unencrypted keys remain supported.
  Environment names are `AIRGAP_<COMPONENT>_UDP_AUTH_KEY_PASSWORD_FILE`.
- Authenticate the upstream to downstream and encrypt to the intended
  recipient. A one-way link cannot prove to upstream that downstream is
  available or possesses the recipient private key.
- Use the upstream certificate's full subject DN as its sender identity, distinct
  from Kafka `sourceId`. Downstream has an explicitly configured sender-trust
  mode: either verify the certificate chain against a configured CA directory
  or trust explicitly pinned sender certificates. A missing CA must not cause
  silent fallback to pinning. A name alone does not prove identity. Multiple
  certificates with the same subject DN represent the same sender. This feature
  does not map sender DNs to permitted `sourceId` values: an authenticated
  sender can claim any `sourceId`, subject to any other configured controls.
- In pinned-sender mode, trust the exact sender leaf certificate. Install every
  replacement certificate downstream before upstream selects it. No sender CA
  certificate is required for this trust mode. On successful reload, removing
  a pinned sender certificate rejects future exchanges using it and invalidates
  its active traffic keys. Changes are detected at the configured directory
  check interval.
- When a pinned sender certificate expires, keep using it within the configured
  expiry-age limits and emit a WARN log and STATUS warning. Sender expiry-age
  limits are configurable on both upstream and downstream and default to
  unlimited. If a pinned certificate is no longer available because its files
  disappear, cannot be read, or become malformed, invalidate its traffic keys.
  Log and send STATUS at INFO if
  another usable pin exists for the same sender DN, or ERROR if none exists
  and reception from that sender halts. Other senders remain independent. If
  the identical pinned certificate has multiple files, retain its trust while
  any readable, correctly parsed copy remains; remove all copies to revoke it.
  Downstream-generated STATUS is written locally to its configured
  STATUS/internal topic; it is not sent back across the one-way link.
- In CA mode, reject expired CA and intermediate certificates even when
  expired sender leaf certificates are allowed. Trust only CAs explicitly
  configured in the CA directory, not the host's system CA store. An
  explicitly configured intermediate CA may be a trust anchor without its
  parent CA being installed.
  Trusted CA issuance policy must prevent unrelated senders from receiving the
  same subject DN, including across different trusted CAs.
- If a sender certificate has multiple CA trust paths, accept it when at least
  one path satisfies the validity, trust, and configured CRL policies. On
  reload, invalidate its active keys if trust or revocation changes leave no
  acceptable path.
- Match subject DN attribute values case-sensitively and preserve whitespace.
  Preserve the ordered RDN sequence, but treat attributes within a multi-valued
  RDN as unordered. Certificate rotations must reproduce the same identity
  values and structure. Reject non-text attribute values and control
  characters in text values. Require a non-empty subject DN, but do not
  require a Common Name. Compare decoded text regardless of its ASN.1 string
  type, without Unicode normalization. Match attribute types by numeric OID;
  support RFC 4514 names and numeric OIDs without discarding attributes.
- Certificate directories may contain certificates for multiple subject DNs
  and may be shared across installations. Each upstream configures its sender
  DN and intended downstream recipient DN; each downstream configures its
  recipient DN. Select certificates only for the configured DN before applying
  the validity and tie-break rules. Provide and document the standalone utility
  `airgap-cert-subject CERTIFICATE`, which validates and prints the subject DN
  from a certificate for provisioning scripts. For a PEM bundle, extract the
  first certificate's subject. Configure and print DNs as RFC 4514 strings;
  parse them into
  structured attributes for matching instead of comparing their printed forms.
  The command writes only the correctly ordered and escaped DN and a newline
  to standard output, suitable for filling either DN setting in configuration
  files or environment variables, including names with special characters.
  Report errors to standard error and exit nonzero. Extracting a DN does not
  establish trust. Include the utility in upstream and downstream
  installations, including their container images.
- Upstream automatically selects a currently valid certificate with the latest
  `notBefore` from its configured certificate directory. Detect new
  certificates and validity changes without restarting. If no valid sender
  certificate is usable, use an expired sender certificate when permitted by
  the   configured expiry limit and warn; pause when no permitted usable
  certificate remains. Private keys are protected by OS ownership,
  permissions, and filesystem access controls; encrypted PKCS#8 keys can use
  `udpAuthKeyPasswordFile`.
- If the newest otherwise suitable sender certificate has a missing,
  unreadable, malformed, or mismatched private key, warn and use the next
  suitable valid certificate for the same DN. If none is usable, apply the
  expired-certificate fallback; fail closed if no permitted certificate remains.
  Report these and similar errors with an upstream STATUS message as well as a
  WARN. STATUS delivery is not guaranteed. Unauthenticated STATUS can be
  forged and observed on the link; it must not be interpreted as authenticated
  sender identity or authorize data or key exchanges. Downstream labels it
  unauthenticated, writes it only to the configured STATUS/internal topic,
  and prevents it from changing trust, keys, or data routing.
- If no usable sender certificate is currently valid, select an allowed
  expired certificate with the most recent `notAfter`, then the latest
  `notBefore`, then the lexicographically smallest SHA-256 leaf-certificate
  fingerprint. Continue to require a usable matching private key.
- When no usable sender or recipient certificate exists, pause and retry
  data consumption, log the condition and send unauthenticated STATUS. Do not
  mark affected Kafka events handled or commit past them because of the
  security failure. UDP still provides no delivery acknowledgment.
- Send STATUS on failure and recovery, and repeat ongoing failures at a
  `udpAuthStatusIntervalSeconds` interval defaulting to 60 seconds. Log
  expiry warnings on state changes and repeat them at the same interval;
  retain the existing general log-repeat suppression as well.
- Rate-limit unauthenticated STATUS receiver-wide, with configurable defaults
  of 100 datagrams per second and a burst of 200. This bounds load but an
  attacker can exhaust the allowance and suppress legitimate STATUS messages.
- Accept unauthenticated STATUS only as a single datagram with at most 1,024
  payload bytes. Sender messages must be explicitly truncated and marked as
  truncated when needed to satisfy this limit or the configured packet-size
  limit. Reject configurations too small to carry the required marker.
- STATUS includes an untrusted severity: unknown, info, warning, or error.
  Failures use error and recoveries use info; non-failing conditions such as
  permitted expired certificates may use warning. STATUS type identifies a
  subsystem or category rather than failure or recovery. Categories are
  general, security, certificate, transport, Kafka, resource, startup, and
  shutdown; startup and shutdown are separate categories.
- For a tie on the latest `notBefore`, select the certificate with the later
  `notAfter`; break an exact validity tie with the lexicographically smallest
  SHA-256 leaf-certificate fingerprint. Apply the same rule to the trusted
  downstream-certificate directory.
- A new sender certificate must be trusted downstream under its configured
  trust mode before upstream switches to it. The one-way link cannot confirm
  downstream acceptance.
- When upstream selects a different sender or recipient certificate, start a
  new traffic-key exchange and preannouncement immediately. Continue using the
  old key only while its certificates remain permitted; otherwise pause until
  the new key is ready.
- On upstream, keep sender certificates and their matching private keys in one
  directory and explicitly trusted downstream public certificates in another.
  Private keys may be encrypted PKCS#8 keys when
  `udpAuthKeyPasswordFile` points to their passphrase file.
  Upstream selects a currently valid downstream certificate with the latest
  `notBefore`, or an allowed expired one if no valid certificate is available,
  and warns when using an expired certificate. For expired certificates, select
  the most recent `notAfter`, then the latest `notBefore`, then the
  lexicographically smallest SHA-256 leaf-certificate fingerprint, as for
  sender certificates. A downstream CA is not required for this explicit trust.
  Downstream keeps the corresponding certificates and matching private keys
  locally; encrypted PKCS#8 keys use its `udpAuthKeyPasswordFile`. Install a
  replacement there before upstream switches to it. Never
  place downstream private keys on upstream.
- Pair certificate and private-key files by basename, for example
  `sender-2027.crt` and `sender-2027.key`. A certificate file may contain the
  leaf and intermediate chain. The upstream trusted-downstream directory
  contains public `.crt` files only.
- Publish each rotation under a new basename. Write temporary files, atomically
  publish the private key first, then atomically publish the certificate;
  readers must not select temporary or half-written files.
- Support an optional import directory: on SIGHUP, validate staged
  certificates and matching keys before atomically publishing valid material.
  Encrypted PKCS#8 keys are accepted when `udpAuthKeyPasswordFile` is
  configured and are published without removing their encryption. Direct
  atomic provisioning remains supported. Coordinate imports
  into a shared destination with a lock; identity-pair imports select the
  process's configured DN, and all processes reload the shared destination.
  Installations with separate destinations use separate import directories.
  Identify staged certificates and private keys by content, pair them by
  their public keys, and generate matching collision-safe destination
  basenames from the SHA-256 leaf-certificate fingerprint. Leave rejected
  malformed, unsafe, or mismatched material in the import directory and report
  it via WARN/STATUS; do not
  publish or silently delete it. Material for another DN remains available
  to its corresponding installation. `udpAuthImportEnabled` defaults to true;
  imports run only on SIGHUP, while periodic checks reload already published
  material but do not import new files. Publish imported private keys with owner-only `0600`
  permissions; installations requiring group access can provision keys
  directly with appropriate access controls.
- A missing default `import` subdirectory means there is nothing to import;
  do not create it automatically.
- Use only the `import` subdirectory of each identity or public-trust
  destination, so a certificate cannot silently acquire a different trust
  role. Import directories are not separately configurable; staged files
  are not themselves trusted. Upstream and resend import recipient
  certificates only for their configured recipient DN.
- Leave all staged source files in place after success or failure; importing
  must not require permission to modify, rename, or delete them. Log whether
  material was imported, already present, or rejected. Shared imports are
  coordinated by the destination lock. After an interrupted import, the next
  SIGHUP resumes safely: reuse matching published files, never overwrite
  conflicting files, and warn about conflicts. An existing identity pair
  matches when the certificate-file contents are identical and its existing
  private key has the same public key. A different certificate chain or
  mismatched key is a conflict.
- Maintain one durable, human-readable `udp-auth-imports.txt` per destination,
  updated under the destination lock and containing no private-key material.
  Each certificate record contains its SHA-256 fingerprint, subject DN, and
  `pending` or `imported` state, in tab-separated order: lowercase fingerprint,
  state, RFC 4514 DN. Ignore blank lines and lines beginning with `#`; duplicate
  active fingerprints are an error. Write `pending` durably before publication and
  `imported` durably before reporting success; do not use a certificate with a
  pending record. Resume pending imports after interruption. A
  certificate recorded as successfully imported must not be automatically
  re-imported if its published copy is later removed, even while the staged
  source remains present. To deliberately re-import it, an operator may
  comment out its record with `#` using an atomic edit coordinated with the
  destination lock, then send SIGHUP. Document the procedure and the
  security implications of granting write access to the record. When an
  import directory exists, fail closed for imports if the record is missing,
  unreadable, or invalid; initial setup must explicitly create an empty
  record. Apply the destination's reload-failure policy when its import record
  is unreadable or corrupt, rather than loading new files without the record.
  Continue checking the record during reloads even if imports are disabled.
  A missing default import directory still means no import work.
- Importing a pinned sender certificate additionally requires an explicitly
  configured sender-DN allowlist file, `udpAuthSenderAllowlistFile`, containing
  one RFC 4514 DN per line. This setting is required in `pin` mode and unused
  in `ca` mode. Allow blank lines, full-line `#` comments, and duplicate DNs;
  other malformed lines fail the reload. An empty or comments-only file is
  valid and denies all pinned senders.
  Enforce that allowlist both when importing and when accepting traffic using
  directly provisioned pins. Entries follow the DN matching rules above.
  Reload it on the same schedule as sender trust; a successful removal
  invalidates the affected active keys. If the file cannot be read or contains
  an invalid entry, fail closed and invalidate affected active keys. CA-mode
  authorization remains separate.
- In shared identity directories, skip malformed or unreadable certificate
  files with WARN/STATUS and continue when a usable certificate exists for the
  configured DN. This does not change the pinned-sender trust directory's
  fail-closed reload policy.
- Anyone who can read a private key can use it directly, so protect keys,
  password files, and shared directories with appropriate filesystem access
  controls. Accept unencrypted PKCS#8 (`PRIVATE KEY`) and SEC1 (`EC PRIVATE
  KEY`) PEM files, and encrypted PKCS#8 (`ENCRYPTED PRIVATE KEY`) files when
  `udpAuthKeyPasswordFile` is configured. Other encrypted formats are rejected.
  Check key permissions at startup, every reload, and shutdown; log WARN and
  send STATUS WARN when a private-key file is world-readable or world-writable.
  Mode-bit checks do not fully describe access granted by OS ACLs.
- In CA mode, support locally provisioned sender-certificate revocation lists
  (CRLs) when configured with `udpAuthCRLDir`; an unset directory disables CRL
  checking. Configure `udpAuthCRLFailurePolicy` as `warn` or `fail`, defaulting
  to `warn`. Do not require CRLs for every deployment. Accept PEM and DER CRL
  files. Support
  complete, directly issued CRLs only; treat delta and indirect CRLs as
  unsupported and apply the configured CRL-failure policy. Require a valid
  `nextUpdate`; apply the CRL-failure policy at that boundary, without waiting
  for the next directory check. A `thisUpdate` in the future is a CRL failure
  until that time. For overlapping valid CRLs from the same
  issuer, use the one with the latest `thisUpdate`; different CRLs tied at
  that latest time are a CRL failure. Without a CRL, a compromised sender
  certificate remains usable until its issuer is removed or an expiry-age limit
  is reached; by default the expiry limit is unlimited. Check every certificate
  below the selected trust anchor against its issuer's CRL; missing coverage
  follows the configured CRL-failure policy.
- In pinned-sender mode, do not use CRLs. Revoke a sender by removing all copies
  of its pinned certificate and sending SIGHUP or waiting for the next directory
  check. Reject explicitly configured CRL settings in pin mode.
- Make the response to an invalid, missing, or expired configured CRL
  configurable: either fail closed for affected certificates or continue
  with an explicit warning. Default to continuing with a warning; in that
  state a revoked certificate may be accepted. A valid CRL that lists the
  certificate causes rejection. Under the fail-closed policy, a CRL failure
  also invalidates affected active traffic keys until validation succeeds.
- Kafka deduplication is the chosen mitigation for replays. It is not UDP
  replay prevention, and its protection depends on deploying and configuring
  deduplication. Replayed packets and key exchanges may consume resources.
- Generate a fresh random 128-bit traffic-key ID for each new traffic key,
  including after a process restart. Do not persist a monotonic key epoch.
  Use a 32-bit per-key packet counter starting at zero and rotate before it is
  exhausted.
  Encrypt each data packet using AES-256-GCM with a 96-bit nonce consisting
  of eight zero bytes followed by the counter in big-endian order. Allocate
  counters uniquely across concurrent sends. Rotate before encrypting more
  than 16,777,216 datagrams under one traffic key; this count includes every
  fragment. Also rotate before authenticating more than 68,719,476,736 bytes
  of packet plaintext and associated data in total under one traffic key.
  Whichever limit is reached first triggers rotation; lower operational limits
  may be configured. These limits require cryptographic review before
  production. Also rotate before encrypting a datagram once the configurable
  `udpAuthMaxKeyAgeSeconds` is reached; its default is 3,600 seconds.
- Fragment data before encryption and authenticate each data datagram before
  admitting it to the reassembly cache. Bind the complete routing and framing
  metadata, including the traffic key's authenticated sender DN, traffic-key
  ID, counter, message type, Kafka identity, fragment number, and fragment
  count.
  Encrypt the Kafka identity inside every authenticated fragment. Look up
  the traffic key using its visible 128-bit traffic-key ID; the sender DN is
  bound to the traffic key established by the key exchange and need not be
  repeated in every data packet. Unauthenticated STATUS is an explicit
  exception.
- Reserve a consecutive packet-counter range for each complete transmission
  and derive its reassembly ID from the first counter. Never mix fragments
  from different transmissions. If the range would exceed a key limit, rotate
  before starting. Counters reserved or used by an abandoned transmission
  must not be reused.
- Accept identical duplicate fragments. If a fragment index is repeated with
  different contents or conflicting framing, discard the incomplete assembly.
  Authenticate data fragments before applying this rule; forged exchange
  fragments can still disrupt pre-authentication reassembly.
- Drop and count data packets whose traffic key is not available. Recover
  missing Kafka events using the existing gap-detection and resend workflow;
  do not buffer unauthenticated data awaiting a key exchange.
- Support the authenticated mode in resend as well. Resend has a configured
  sender DN and may use an authorized upstream identity or its own
  certificate; Kafka source identity remains unchanged.
- Use RFC 9180 HPKE Auth mode with DHKEM(P-256, HKDF-SHA-256),
  HKDF-SHA-256, and AES-256-GCM for traffic-key exchange. Sender and
  recipient need P-256 HPKE key-agreement keys; do not reuse RSA keys or
  signing keys for HPKE. Both identity certificates must be non-CA leaf
  certificates and explicitly permit `keyAgreement`. Accept their extended
  key usage only when unrestricted or when it includes
  `anyExtendedKeyUsage`; reject certificates restricted to unrelated purposes.
  Apply the same extended-key-usage policy to CA and intermediate certificates
  in a validated sender chain.
  Use
  [Cloudflare CIRCL](https://github.com/cloudflare/circl)
  and verify the selected version against final RFC 9180 test vectors for
  this suite and Auth mode. CIRCL v1.6.5 includes such a vector, although its
  package description refers to an older draft.
- Include the sender leaf certificate and needed intermediates in each key
  exchange. They are visible on the UDP link, including the sender DN; the
  exchanged traffic key remains encrypted.
- Cryptographically bind the exchange's version, suite, sender certificate
  chain, recipient certificate fingerprint, traffic-key ID, creation time, and
  expiry time to the HPKE exchange. Reject an exchange if any bound field has
  been changed.
- Identify the recipient in the key exchange by the SHA-256 fingerprint of
  its DER leaf certificate. This requires no manually assigned recipient-key
  ID and does not add the recipient fingerprint to each data packet.
- Require both sender and recipient leaf certificates to have reached
  `notBefore` at the authenticated exchange creation time and at downstream
  receipt. Key-exchange clock tolerance does not override these checks.
- Use a versioned, strictly parsed binary wire encoding. Reject unknown
  versions, malformed lengths, and unsupported suites without falling back
  to legacy data. Define the exact wire format before writing tests so that
  independent implementations and upgrades can interoperate. Use a distinct
  authenticated-mode envelope, including for unauthenticated STATUS; legacy
  listeners retain their existing wire format.
- Preserve `payloadSize` as the maximum UDP payload including application
  framing. Retain the existing `auto` MTU calculation, and fit authenticated
  headers and tags within the configured budget. If a message ID cannot fit
  within one packet, report the error and leave the Kafka event unacknowledged
  rather than truncating the ID or committing past it.
- Accept and document the Auth-mode key-compromise impersonation limitation:
  compromise of a recipient private key can allow sender impersonation to a
  receiver using that key. A recipient that knows a traffic key can also forge
  packets using it. Isolate recipient private keys; this design does not
  provide non-repudiation or protection against a compromised recipient.
  See [RFC 9180 section 9.1.1](https://www.rfc-editor.org/rfc/rfc9180#section-9.1.1).
- Send a key exchange when preannouncement begins and periodically retransmit
  the same message during preannouncement and while the traffic key is active.
  `udpAuthExchangeIntervalSeconds` controls the retransmission interval and
  defaults to 5 seconds.
  Packets received before their key exchange may be lost and require the
  existing gap/resend process.
- Reject a different exchange claiming an already active traffic-key ID,
  including a collision across different sender DNs; retain the existing key.
  Repetition of the exact exchange is allowed and must not extend its expiry.
- Preannounce a new key exchange for `udpAuthPreannounceSeconds`, defaulting
  to 10 seconds, before sending data under the new key. While preannouncing, the
  sender may continue using an old key only while it remains permitted and
  within its usage limits; otherwise pause data. This reduces but cannot
  eliminate loss because delivery is not acknowledged. Reject a configuration
  whose preannouncement interval is at least the traffic-key lifetime. Zero
  disables preannouncement; still send the initial exchange before sending data
  with the new key. The sender prepares keys early based on estimated remaining
  usage and never switches before the preannouncement period ends. If a hard
  usage limit is reached first, data pauses with `ErrNotReady`. The exchange
  repeat interval must be positive.
- Allow key exchanges to be fragmented. Reassemble them in a bounded,
  short-lived pre-authentication cache, then validate the certificate and
  HPKE exchange. The configurable maximum assembled exchange size uses the
  [profile-specific default](UDP-Authentication-and-Encryption-Design.md#exchange-sizing),
  including the certificate chain. At most 128 incomplete
  exchanges are held by default; this limit is configurable. When full, the
  oldest incomplete exchange is evicted to admit a new one, subject to the
  aggregate memory limit. Incomplete exchanges
  expire 30 seconds after the first fragment by default; the lifetime is
  configurable, and duplicates do not extend it. The configurable total
  pre-authentication reassembly budget defaults to 4 MiB, including fragment
  bookkeeping. The configurable fragment limit defaults to 256 per exchange.
  New fragments are dropped when the budget is exhausted. Upstream also
  enforces a configurable assembled-exchange limit using the same
  profile-specific default; operators must configure compatible limits. The sender reports an error if
  the exchange exceeds that limit or cannot fit within the MTU and fragment
  limit. An attacker can still exhaust these limits and cause denial of service.
- Include authenticated traffic-key creation and expiry times in the key
  exchange. Downstream independently configures `udpAuthMaxKeyAgeSeconds` as
  a maximum lifetime from creation to expiry, defaulting to 3,600 seconds, and
  rejects exchanges that exceed it. Sender and receiver limits must be
  compatible: downstream may use a higher limit, but must not use a lower
  limit than upstream if it is to accept all exchanges upstream can create.
  The configuration utility checks this relationship. Both hosts
  require reasonably synchronized clocks. `udpAuthExpiryGraceSeconds` defaults
  to 300 seconds: downstream can accept
  the exchange and data until that much time after the authenticated expiry.
  Repeated exchanges must not extend this deadline. Expiry bounds acceptance
  of old exchanges but does not prevent packet replay within the validity
  window. The separate `udpAuthFutureToleranceSeconds` defaults to 300 seconds;
  reject an exchange whose creation time is further in the future.
- Downstream accepts an expired sender leaf certificate when its chain and
  other checks pass and its expiry age at the authenticated exchange creation
  time is within the configured limit, and warns. The expiry limit is
  configurable and defaults to unlimited. The creation time is sender-supplied,
  so the same backdating tradeoff as for recipient certificates applies.
  Sender and recipient expiry-age limits are separate settings,
  `udpAuthSenderMaxExpiredSeconds` and `udpAuthRecipientMaxExpiredSeconds`,
  independently configurable on upstream, resend, and downstream. A limit is
  expressed in seconds: `-1` means unlimited, `0` disallows expired
  certificates, and a positive value sets the maximum permitted age after
  expiry. Reject values below `-1`. Downstream may use a higher limit than
  upstream, but its sender and recipient limits must each be at least as
  permissive as the corresponding upstream limit to accept all exchanges
  permitted by upstream; treat `-1` as unlimited for this comparison. The
  configuration utility checks these relationships. A certificate
  that is not yet valid is not covered by this exception. Already accepted traffic
  keys remain usable until their authenticated expiry plus grace, subject to
  the trust and revocation rules below. Expiry of a CA or intermediate alone
  does not invalidate already accepted keys, including during later reloads;
  new exchanges still require a currently valid CA chain.
- Retain at most 64 accepted traffic keys per sender DN and 4,096 across the
  receiver by default; both limits are configurable. At either limit reject
  new keys, retain existing ones, and report the condition. Periodic exchange
  repeats can be accepted after space is freed; dropped data may require
  resend.
- A delayed exchange using an expired recipient certificate may be accepted
  while the traffic key remains within its authenticated expiry plus grace and
  the matching recipient private key is still installed. This includes an
  exchange created after the recipient certificate expired. Its expiry-age
  limit is configurable and defaults to unlimited; downstream measures it at
  the authenticated exchange creation time. Upstream and downstream need
  compatible settings. The creation time is sender-supplied, not an
  independent timestamp: a sender can backdate an exchange and extend
  practical use beyond the limit by up to the allowed key lifetime plus grace.
- On a successful recipient-directory reload, removing a recipient certificate
  or its matching private key invalidates traffic keys established for that
  certificate, even if another certificate uses the same private key. For
  normal rotation, retain the old pair until delayed traffic and grace periods
  pass.
- On a trust/CRL reload, invalidate affected active traffic keys if trust
  removal or revocation leaves their sender without an acceptable trust path
  or pin. Issuer expiry alone follows the active-key exception above.
- Check upstream certificate directories and downstream trust, CRL, and
  recipient-key directories at the `udpAuthDirectoryCheckSeconds` interval,
  defaulting to 60 seconds. Check validity boundaries before using a
  certificate or traffic key; an installation or revocation is otherwise
  detected on the next directory check.
- If a downstream CA trust-directory reload cannot be read or validated,
  keep the last successfully loaded trust set and warn. This can delay CA
  removal until a successful reload. Without an initial valid trust set,
  authenticated mode cannot accept senders. CRL failures follow the separate
  configured CRL policy.
- If a pinned-sender trust-directory reload cannot be read or validated, fail
  closed rather than continuing to trust the last valid pin set, and
  invalidate active keys that depend on that set. Keys can be re-established
  after a successful reload. An individual unreadable or malformed pin follows
  the certificate-specific rule above.
- If an upstream identity-directory reload cannot be read, keep the last
  loaded identity while it remains permitted and warn. An intended removal
  cannot take effect until a reload succeeds.
- If an upstream pinned recipient-certificate directory reload cannot be read
  or validated, pause authenticated data until a reload succeeds; do not
  continue using the last trust set.
- If a downstream recipient-key directory reload cannot be read or validated,
  keep the last successfully loaded keys and warn when the directory cannot
  be read. An invalid individual recipient pair is
  skipped with a warning while other valid changes are applied. If that pair
  was previously loaded and becomes unreadable or invalid, retain its last
  loaded key and warn. Actual removal of its certificate or private key
  invalidates its traffic keys as specified above. Without an initial valid
  load, authenticated mode cannot accept exchanges.
- SIGHUP triggers an immediate reload of applicable local certificate, key,
  trust, and CRL directories, in addition to the periodic checks. Report
  success or failure explicitly; SIGHUP cannot make an unreadable directory
  reflect a removal.
- Preserve Kafka topic, partition, and offset semantics and support loss,
  duplication, and reordering. Preserve the existing
  `compressWhenLengthExceeds` setting: gzip the complete payload when its
  length is greater than the configured positive threshold, set the
  compression flag, and decompress after reassembly.

## UDP resource-limit settings

These settings use the limits described above. Sender settings apply to both
upstream and resend; receiver settings apply to downstream.

| Setting | Scope | Default |
| --- | --- | --- |
| `udpAuthMaxDatagramsPerKey` | Sender | 16,777,216 |
| `udpAuthMaxBytesPerKey` | Sender, plaintext plus associated data | 68,719,476,736 |
| `udpAuthMaxExchangeBytes` | Sender and receiver, per assembled exchange | See [profile-specific default](UDP-Authentication-and-Encryption-Design.md#exchange-sizing) |
| `udpAuthMaxExchangeFragments` | Sender and receiver, per exchange | 256 |
| `udpAuthMaxIncompleteExchanges` | Receiver | 128 |
| `udpAuthExchangeReassemblyTimeoutSeconds` | Receiver | 30 |
| `udpAuthExchangeReassemblyMaxBytes` | Receiver, including bookkeeping | 4,194,304 |
| `udpAuthMaxKeysPerSender` | Receiver, per sender DN | 64 |
| `udpAuthMaxKeysTotal` | Receiver | 4,096 |
| `udpAuthStatusDatagramsPerSecond` | Receiver | 100 |
| `udpAuthStatusBurstDatagrams` | Receiver | 200 |

The per-key datagram and byte settings can lower, but not raise, the proposed
cryptographic limits above. All settings in this table require positive
integers; reject zero and negative values. Sender and receiver exchange-size
and fragment limits must be compatible.

## Agreed wire-format fields

Every authenticated-mode UDP datagram begins with the following six bytes.
All multibyte integers in this format use network byte order.

| Bytes | Field | Value |
| --- | --- | --- |
| 4 | Magic | ASCII `AGAU` |
| 1 | Version | `1` classical data/STATUS, `2` hybrid data, `3` classical exchange, `4` hybrid exchange |
| 1 | Packet type | `1` data, `2` signed exchange fragment, `3` STATUS, `4` unsigned exchange fragment |

For a key-exchange fragment (type `2` or `4`), the version-3 classical or
version-4 hybrid common header is followed by:

| Bytes | Field |
| --- | --- |
| 16 | Traffic-key ID |
| 32 | Merkle root |
| 2 | Zero-based fragment index |
| 2 | Fragment count |
| 2 | Fragment data length |
| `ceil(log2(count)) * 32` | Merkle sibling hashes, leaf to root |
| Variable | Fragment data (the length field excludes the proof) |

All fragments in one exchange must agree on version, type, traffic-key ID,
root, and fragment count. Verify each proof before retaining its fragment.
Leaves and internal nodes use the domain-separated SHA-256 formulas in the
[design proposal](UDP-Authentication-and-Encryption-Design.md#candidate-wire-format-for-review).
Reassemble in index order and verify the resulting root before parsing the
exchange. A mismatched classical/hybrid exchange version is rejected with a
profile-mismatch warning. The version-3/4 envelopes are incompatible with
earlier receivers; update all participants together. The assembled exchange
has these fields:

| Bytes | Field |
| --- | --- |
| 2 each | RFC 9180 KEM `0x0010`, KDF `0x0001`, AEAD `0x0002` |
| 16 | Traffic-key ID, matching the fragment headers |
| 32 | Recipient DER leaf-certificate SHA-256 fingerprint |
| 8 each | Creation and expiry, unsigned Unix seconds |
| Variable | Certificate sequence: 2-byte count, then 4-byte length and DER per certificate |
| 65 | P-256 HPKE encapsulated key |
| 48 | HPKE ciphertext: 32-byte traffic key and authentication tag |

Reject unsupported suites, expiry at or before creation, and timestamps outside
`0` through `253402300799` Unix seconds (the end of year 9999 UTC). The
certificate sequence has the leaf first, followed by candidate intermediates.
Require at least one certificate and nonzero certificate lengths.
HPKE `info` is the ASCII byte string
`AGAU-v1-HPKE-auth`. Its associated data is the six-byte type-`2` common header
followed by every assembled-exchange field through and including the
encapsulated key.

For a data packet (type `1`), the common header is followed by:

| Bytes | Field |
| --- | --- |
| 16 | Traffic-key ID |
| 4 | Packet counter |
| 2 | Zero-based fragment index |
| 2 | Fragment count |
| 2 | Ciphertext length, including the 16-byte GCM tag |
| Variable | AES-256-GCM ciphertext and tag |

Authenticate the complete common and data headers as associated data. The
decrypted plaintext of every fragment contains:

| Bytes | Field |
| --- | --- |
| 1 | Existing message type `6` and applicable compression flags |
| 2 | Message-ID length |
| Variable | Unchanged message-ID bytes |
| Variable | Fragment payload |

The reassembly identity is the traffic-key ID and `counter - fragment index`;
reject underflow or inconsistent fragment ranges. Type `6` represents an
already-decrypted application payload internally; it is encrypted on the UDP
link and must not undergo legacy decryption again. Version 1 accepts only
`0x06` (uncompressed) and `0x26` (gzip); reject other inner types or flags.
Reject the entire message when authenticated fragments disagree on message ID,
inner type, compression flag, or fragment count. Emit a warning event, subject
to normal repeated-message suppression. Empty application payloads remain
valid and are sent in one authenticated fragment.

For a STATUS packet (type `3`), the common header is followed by:

| Bytes | Field |
| --- | --- |
| 1 | Category: `0` general, `1` security, `2` certificate, `3` transport, `4` Kafka, `5` resource, `6` startup, `7` shutdown |
| 1 | Severity: `0` unknown, `1` info, `2` warning, `3` error |
| 1 | Flags: bit 0 means truncated; all other bits must be zero |
| 2 | Payload length |
| Variable | Payload, at most 1,024 bytes |

STATUS payloads must be valid UTF-8. Truncate only at character boundaries and
reject invalid UTF-8.
Downstream carries the unauthenticated and truncation labels through to the
configured STATUS topic. Keep the existing text output convention and add
visible unauthenticated, category, severity, and truncation labels. Retain
unrecognized category and severity codes as unknown and include their numeric
values.

Reject zero fragment counts, out-of-range fragment indices, inconsistent
lengths, truncated fields, and trailing bytes.

## Existing implementation

The current upstream encrypts a complete event using AES-GCM with a random
12-byte nonce and a 16-byte tag, then fragments the ciphertext. The current
receiver reassembles fragments before decrypting. The existing UDP wire
format does not contain `ephemeral_id` or `key_counter` fields. The overhead
of a new format must therefore be calculated against the actual existing
format, including fragmentation and its headers.

See [upstream encoding](../src/upstream/upstream.go),
[AES-GCM encryption](../src/protocol/encrypt.go), and
[message parsing](../src/protocol/parser.go).

## Example: generating private keys

The following creates unencrypted P-256 private keys with restrictive file
permissions:

```sh
umask 077
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 \
  -out upstream.key
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 \
  -out downstream.key
```

These are example paths; protect the private keys with restrictive permissions
and provision each only on its own host. Obtain corresponding certificates
under the applicable issuance policy. This example does not provision trust.

To encrypt a PKCS#8 key, add `-aes-256-cbc` and provide the passphrase through
OpenSSL's password-file option, for example:

```sh
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 \
  -aes-256-cbc -pass file:udp-auth-key.pwd -out upstream-encrypted.key
```

Configure the matching passphrase file with `udpAuthKeyPasswordFile`; use a
file readable only by the service account. All encrypted identity keys in that
component's directory must use this passphrase.

## Draft: staged rotation without an intentional interruption

This overlap procedure applies to the classical certificate-based recipient
profile only. It is not supported by the experimental hybrid profile's single
raw recipient-key files; see [Experimental hybrid profile](#experimental-hybrid-profile)
for its manual, non-overlapping rotation procedure.

The same trust-overlap approach used for pinned TLS can be used for UDP, but
without a return channel it cannot guarantee uninterrupted delivery. UDP can
lose or reorder key exchanges and data; gap detection and resend remain
necessary.

1. Prepare new recipient certificates and private keys with the same
   configured recipient DN. Install the private keys downstream before
   distributing the new public certificates to every upstream. Keep the old
   recipient certificates and keys available during the overlap.
2. In pinned-sender mode, install each new sender public certificate in
   downstream's trusted directory before making its matching private key
   available to upstream. In CA mode, ensure the issuing CA is trusted.
3. Allow every installation to reload its directories and verify readiness
   operationally. Schedule certificate `notBefore` and installation order so
   a new certificate cannot be selected before the receiving side is ready.
   Upstream switches automatically according to the selection rules above.
4. Monitor local warnings and the STATUS topic, noting that unauthenticated
   STATUS may be forged and is not proof of readiness. Keep old certificates
   and private keys until all installations have switched and delayed traffic,
   key expiry, grace periods, and recovery needs have been accounted for.
5. Remove old pins and private keys only after the overlap. Removal on a
   successful reload invalidates the affected active keys as specified above.

## Interactive configuration utility

The command-line configuration utility `airgap-configure` is implemented in
[src/configure](../src/configure) and
[src/cmd/airgap-configure](../src/cmd/airgap-configure); build it with
`make airgap-configure`. It accepts the version-2 output of the combined
calibration command as well as version-1 files. It is a
separate factory tool, not bundled in the upstream or downstream installations
or container images.

- Run as `airgap-configure [--minimal] [directory]`, with the directory
  defaulting to `./tmp`. The directory must already exist and be readable
  and writable. Report access errors explicitly. With `--minimal`, omit every
  setting, active or preserved, whose value equals its default, and note this
  in the file header. Always keep the empty-override opt-in line and dedup's
  `KAFKA_` pass-through lines.
- Interactively cover every setting for upstream, create, resend, downstream,
  and dedup, including the authenticated UDP settings. Explain each setting
  briefly, show its default, and accept that default on Enter. Use the actual
  component defaults, rather than assuming example configuration files define
  the defaults.
- At startup, load values from the latest available generated files for each
  component as defaults for the entire session, even when component version
  numbers differ. For each component, load only files belonging to its highest
  available generation; ignore older files in other formats. Stop with an error
  if a selected file is unreadable or malformed; do not silently fall back.
  Check the resulting upstream and downstream settings for compatibility
  when they are configured together; report mismatches for correction. When a
  setting must have the same value and loaded values disagree, warn and offer
  the upstream value as the prompt default. Check compatibility again before
  writing the completed configuration. Ask once for settings that must have exactly the same value
  upstream and downstream, and apply the answer to both. Preserve differences
  that are valid for their respective roles. For paired capacity limits, such
  as maximum key-exchange size, check that the receiving limit permits what
  the sender can produce rather than requiring identical values.
- Ask once for the gap topic and apply it to dedup's `GAP_TOPIC` and create's
  `topic`, so create reads the topic dedup writes. If loaded values disagree,
  require the user to choose explicitly.
- Check that dedup subscribes to downstream's output topics, including
  source-ID and raw-prefix routing. Report confirmed mismatches for correction
  and warn when compatibility cannot be verified.
- For a paired upstream and resend, use the same Kafka `sourceIdEnabled` and
  `sourceId`, while allowing their UDP certificate DNs to differ. If loaded
  values disagree, warn and offer the upstream value as the prompt default.
- When a loaded environment entry overrides a different properties value, use
  the environment value and warn. Follow each component's actual override
  semantics, including how it treats empty values; do not expose secrets in
  the warning.
- After the last question, write newly numbered files using one shared number
  for the run: one more than the highest matching number across the
  directory, or 1 when no generated files exist. Do not overwrite existing
  files. If writing the set fails, remove only the incomplete files created by
  that run and report the error; report any cleanup failure as well.
- Produce separate upstream, resend, downstream, create, and dedup
  configurations, so settings with the same name can differ when their roles
  require it. Use the same generation number for all files created in a run.
  For generation `N`, produce `upstream-N`, `resend-N`, `downstream-N`, and
  `create-N` in both `.properties` and `.env` formats, plus `dedup-N.env`.
  For each Go component, generate both `.properties` and `.env` files, each
  containing all of that component's settings: an installation may use either
  file on its own. Add any missing component configuration support needed to
  make both formats effective; for example, create currently reads
  `keyPasswordFile` from properties but has no corresponding environment
  override. If both files are used, environment overrides properties as usual.
  For TCP configurations, preserve UDP-auth values in recognizable comments
  in both formats so the components do not treat them as explicitly
  configured, but a later utility run can recover those defaults. Likewise,
  preserve inactive TCP-only values in recognizable comments for UDP
  configurations. Apply the same rule to other inactive transport-specific
  and conditional settings, such as UDP pacing in TCP configurations and CRL
  settings in pin mode. Prefix preserved assignments with
  `# airgap-configure: ` so the utility can distinguish them from ordinary
  comments; component parsers must ignore them.
  Generated Go-component environment files opt into treating explicitly
  empty environment values as overrides using
  `AIRGAP_<COMPONENT>_EMPTY_ENV_OVERRIDES=true`, for example
  `AIRGAP_UPSTREAM_EMPTY_ENV_OVERRIDES=true`. Preserve existing behavior for
  installations that do not opt in, and validate empty values normally.
  Dedup remains environment-only; generate its `.env` file, not a dedup
  `.properties` file.
- For Kafka and UDP tuning, ask the user to perform calibration and supply
  the path to its JSON results, or use values loaded from earlier configuration
  files. A first run can proceed before calibration, using application
  defaults with a warning; the user can supply a calibration file on a later
  run. Use supplied calibration results as the tuning prompt defaults, while
  allowing the user to change them. If calibration input is invalid, report
  the error and let the user provide another path or continue without it.
  Validate calibration input and explain how measured values map to each
  component and selected transport. Calibration is a starting point for the
  measured workload, not a production-capacity guarantee.
- The existing test-batch calibration JSON contains separate legacy
  TCP, confirmed TCP, and UDP profiles. Extend `upstream --calibrate` to
  coordinate Kafka as well as UDP calibration and produce a single JSON file
  for the utility; measure both legacy and confirmed TCP Kafka profiles.
  Combined calibration replaces the current UDP-only command behavior.
  Run all stages; do not offer a single-stage calibration mode. Adapt the
  existing Docker tests that currently invoke UDP-only calibration.
  Run the stages per topic in this order: legacy TCP, confirmed TCP, then UDP.
  The UDP stage's downstream trials use the legacy TCP stage's selected
  `batchSize`, so a slow downstream Kafka producer setting does not limit the
  UDP measurement; confirmed-TCP ACK settings do not apply to UDP. If the
  legacy TCP profile did not succeed, skip UDP with a reason. The UDP rate and
  worker sweeps use a calibration sender; afterwards, an end-to-end check runs
  a real upstream trial with `transport=udp`, the legacy
  `kafkaChannelBufferSize`, and the recommended pacing against a downstream
  trial with the selected batch size and worker count, reading synthetic
  records from the source topic. Any missing record fails the UDP profile with
  an end-to-end reason. Measure only the installation's configured
  transports: Kafka broker connections use their configured TLS, and TCP
  trials use configured TCP TLS when available, otherwise plaintext TCP.
  Do not compare TLS against plaintext. Do not silently fall back if
  configured TLS fails; fail the affected profile with a reason. Remove
  UDP-auth settings from temporary TCP trial configurations, without changing
  the saved installation files. When using UDP properties generated by the
  utility, recover preserved TCP TLS settings from their comments. Document
  how to supply TCP TLS settings explicitly for environment-only calibration.
  Run it as `upstream --calibrate [upstream.properties] [--options=FILE] [--output=FILE]`.
  Run the helper as `downstream --calibrate [downstream.properties] [--options=FILE]`.
  Properties files are optional when configured through the environment.
  Use the existing Kafka calibration's candidates and selection rules by
  default, but allow users to change all Kafka and UDP calibration test values
  at calibration time via JSON options files supplied separately on both
  machines. The two sides may use different local options, but conflicting
  values for an option shared by both sides stop calibration with an error.
  Kafka selection priorities are configurable as well as candidate values.
  Omitted options retain their defaults. Reject unknown options and invalid
  values with a clear error. Document the options, provide an example with
  defaults, and test their application. Calibration results contain
  recommendations and stage status, not the effective test options.
- Default the JSON output to `./tmp/calibration.json`, with an option to choose
  another path; replace an existing output atomically on success. If a stage
  fails, try remaining stages when safe, save successful stages as partial
  results separately as a `.partial.json` file alongside the requested output,
  replacing an existing partial file atomically, and explicitly report the
  failure with a nonzero exit status. Use JSON schema version 2, storing
  separate profiles per topic and recording a status for each legacy TCP,
  confirmed TCP, and UDP profile and a reason for each failed or skipped
  profile. Do not treat an incomplete calibration as complete or include
  secrets in failure reasons. Successful profiles retain the version-1
  recommendation field names inside a status wrapper.
- Upstream is the sole writer of calibration results and checkpoints. The
  downstream helper does not create, replace, or remove either JSON file.
  Use the upstream result when generating both upstream and downstream
  configuration; copy it to the other machine if needed. A partial result
  left on downstream is not the outcome of the current helper run.
- On startup, automatically read the `.partial.json` file alongside the
  requested output and reuse successful profiles for the selected topics.
  Retry failed and skipped profiles, and checkpoint each newly successful
  stage atomically before proceeding. This allows a failed UDP stage to be
  retried without repeating the legacy and confirmed TCP sweeps; the final
  end-to-end UDP check still runs. Invalid partial files must stop startup
  without being overwritten. A helper connection failure must not discard
  previous successes. Reuse assumes the same installation because version-2
  results do not store configuration or test options. Move the partial file
  aside to measure everything again, especially after changing the machines,
  topic routing, or Kafka calibration options. UDP options may be adjusted
  while retaining successful TCP profiles.
- The configuration utility also accepts existing version-1 files, applies
  successful profiles from partial results, and warns when it must retain
  previous or default values for missing profiles. When configuring an
  instance that consumes multiple topics, ask which topic's recommendations
  to use for its shared settings. The Docker testcase batch runner also
  accepts version-2 calibration files, including partial results
  when every profile required by the selected tests succeeded. It chooses the
  alphabetically first topic with all required profiles, using case-sensitive
  byte ordering, and reports that choice. If none qualifies, reject the file
  before changing test infrastructure.
- Standalone calibration must work on the installation's hardware and real
  upstream and downstream Kafka brokers before the diode is installed, when
  both brokers can be reached. Use the production topics in this pre-production
  hardware setup; the machines used for calibration are scrapped before
  production. In staging, stop log-generating applications and the normal
  upstream and downstream services, then start `upstream --calibrate` and
  `downstream --calibrate` as command-line applications. Both use the generated
  properties files and normal environment overrides. Use topic names and the
  application consumer group from configuration, not assumptions about their
  names. Follow configured topic translations and downstream routing when
  locating synthetic records. When multiple topics are configured, let the
  operator select which configured topics to test in the calibration options;
  require an explicit selection rather than testing all by default. Calibrate
  each selected topic separately. Synthetic calibration records may be
  written to those topics without a confirmation prompt.
- Trial processes may commit the configured group's offsets as normal, and
  other consumers in that group may remain active. Measure only the
  calibration process, not the throughput of the whole consumer group. Start
  from the group's normal committed position rather than seeking past existing
  backlog. If Kafka assigns the trial consumer no partitions, stop calibration
  with a clear error and preserve any successful stages as partial results.
  Attribute and verify the trial's own synthetic records even if other group
  members are active; unrelated records must not count as successful trial
  deliveries. Retry a measurement if a rebalance changes its assigned
  partitions, up to three retries per measurement; then stop calibration with
  a clear error and preserve any successful stages as partial results.
- Warn operators that records can be visible to consumers and that group
  offsets can change; do not delete topics or records automatically. Results
  can be distributed to environments with the same hardware combination.
- Calibration uses `downstream --calibrate` as a cooperating helper on the
  downstream machine to start and stop its own downstream trial processes
  before the diode is installed; it does not change an already-running
  downstream service. The helper uses a configurable timeout (default 300
  seconds) while waiting for its first client. If upstream starts first, wait
  for the helper up to a configurable timeout (default 300 seconds), then
  report an error. Upstream logs `Connected to calibration helper at ...`
  after a successful handshake and again after reconnecting.
  Before waiting, the helper checks its control listener and both TCP and UDP
  data ports, failing with the address and bind error if unavailable. The
  data-port checks do not reserve the port for later trials.
  The helper stops automatically when calibration finishes,
  but keeps listening
  for reconnection and lets the current trial continue if the control
  connection is lost; it stops after a configurable reconnection timeout
  (default 300 seconds) and cleans up its own trial process. Upstream retries
  reconnection for a configurable period, also defaulting to 300 seconds. The
  helper retains a completed trial's result until reconnection or timeout. Any
  calibration client may reconnect, but only one client may be active at a
  time; reject concurrent clients. Discard and repeat a trial if its
  parameters or results cannot be verified after reconnection.
- The control connection is unauthenticated and must be used only on a trusted
  factory network. It uses a configurable TCP port, defaulting to `1236`, separate
  from the UDP data port, and binds by default to downstream's configured
  listen address, which may expose the helper on all interfaces. Upstream
  connects to its configured UDP target address by default, with an override
  for a separate helper address. Limit the connection to calibration
  operations, not arbitrary commands, and stop it after use. Do not send
  credentials or secret values over the connection.
- UDP calibration uses unencrypted, uncompressed traffic,
  even when the installation will use authentication or compression. Use a
  compatible temporary downstream trial process without changing the saved
  installation configuration, and warn that authentication, encryption, and
  compression overhead are not measured. Compare downstream UDP worker counts
  using the existing default comparison of 2, 10, and 20 workers: select the
  highest measured loss-free rate, favoring fewer workers on ties by default;
  make the tie-breaker configurable. Include the selected count in the JSON.
  The automated test suite uses isolated Docker
  infrastructure. Document temporary access, test-data effects, and cleanup
  requirements.
- If a supplied JSON has `udp: null`, apply the available Kafka
  results and retain the previous or default UDP values, with a warning.
  Select the Kafka profile according to the chosen transport and TCP ACK mode;
  do not change either setting automatically. If the confirmed TCP profile was
  measured with a different positive ACK mode, offer its tuning values with a
  warning.
- Environment files use `NAME=value`, without `export`, with quoting and
  escaping compatible with their intended consumers. The Go components use
  their own prefixes, such as `AIRGAP_UPSTREAM_` and `AIRGAP_RESEND_`.
  Dedup uses its existing names, such as `RAW_TOPICS`, `BOOTSTRAP_SERVERS`,
  and `KAFKA_` settings, not a blanket `AIRGAP_DEDUP_` prefix. Do not prompt
  for arbitrary `KAFKA_` passthrough options; document how operators set them
  separately for dedup. Preserve existing `KAFKA_` entries automatically
  without printing their values. Do not claim that the Go calibration command
  supports dedup's arbitrary `KAFKA_` passthrough.
- Both formats must round-trip supported values, including escaped DNs.
  Where needed, extend existing parsers without breaking their current file
  syntax; report values that cannot be represented rather than changing them.
- Paths in the generated component configurations may refer to other machines.
  Do not require those paths to exist on the factory machine. Require all
  applicable settings to be valid before writing; warn, rather than inventing
  a result, when a cross-host relationship cannot be verified locally.
- The existing systemd units refer to `EnvironmentFile=` paths; the generated
  filenames are not automatically loaded by those units. Document how to
  install or reference the generated files and the existing precedence of
  environment overrides over properties. Dedup currently consumes environment
  variables rather than a component properties file.
- Handle sensitive settings safely, create generated files owner-only (`0600`,
  subject to a more restrictive umask), and document installation ownership
  for service access. Never print private keys or secret values in logs. Mask
  secret input and show only whether a secret default is set, not its value.
  Report invalid input and unresolved incompatibilities explicitly. Test reload
  and versioning, non-overwrite behavior, escaping, component compatibility,
  and cross-component settings with the real configuration parsers. Test both
  calibration stages, helper lifecycle, JSON handling, and trial failures
  using unit and Docker tests.

### Calibration options

The JSON options file uses the following names and defaults. Missing fields use
their defaults; a topic selection may be omitted only when exactly one topic
is configured. Candidate lists must be nonempty and strictly increasing.

| Option | Default |
| --- | --- |
| `topics` | Sole configured topic, otherwise selection required |
| `kafka.pollSizes` | `[4, 32, 128, 512]` |
| `kafka.batchSizes` | `[32, 128, 512]` |
| `kafka.ackModes` | `[32, 128]` |
| `kafka.ackWindows` | `[256, 512, 1024, 4096]` |
| `kafka.repetitions` | `2` |
| `kafka.warmupSeconds` | `3` |
| `kafka.durationSeconds` | `10` |
| `kafka.nearBestPercent` | `5` |
| `kafka.legacyPriority` | `["kafkaChannelBufferSize", "batchSize"]` |
| `kafka.confirmedPriority` | `["kafkaChannelBufferSize", "batchSize", "tcpAckMaxInFlight", "tcpAckMode"]` |
| `udp.rates` | `[12000, 24000, 40000, 60000, 85000]` datagrams/second |
| `udp.durationSeconds` | `10` |
| `udp.drainSeconds` | `3` |
| `udp.burstDatagrams` | `32` |
| `udp.workerCounts` | `[2, 10, 20]` |
| `udp.initialWorkers` | `10` |
| `udp.safetyMarginPercent` | `20` |
| `udp.workerTiePreference` | `fewer` |
| `control.port` | `1236` |
| `control.firstClientTimeoutSeconds` | `300`, downstream-local |
| `control.connectTimeoutSeconds` | `300`, upstream-local |
| `control.reconnectTimeoutSeconds` | `300`, local to each side |
| `control.listenAddress` | Downstream's configured listen address |
| `control.helperAddress` | Upstream's configured UDP target address |
| `rebalanceRetries` | `3` |
| `trialStartupTimeoutSeconds` | `60` |
| `kafka.drainSeconds` | `30` |
| `kafka.maxBacklogRecords` | `50000` |
| `kafka.payloadMinBytes` / `kafka.payloadMaxBytes` | `400` / `1600` |
| `udp.payloadMinBytes` / `udp.payloadMaxBytes` | `400` / `1600` |
| `udp.frameBytes` | `1400` |

A Kafka trial waits for its backlog of up to `kafka.maxBacklogRecords` to
reach the downstream helper. It reports records as missing only after
`kafka.drainSeconds` pass without any new record arriving, so slow but
working candidates, such as a small `kafkaChannelBufferSize` with Kafka
confirmed ACKs, are measured rather than failed.

Warnings and errors from trial processes are forwarded in both text and
OTLP/JSON log formats; startup failures include the latest reported problem.

Priorities list the measured parameters to minimize, in order, among candidates
within `kafka.nearBestPercent` of the fastest median. Each priority list must
be a permutation of the fields in its default. UDP worker tie preference
accepts `fewer` or `more`. All remaining test-control values, including
synthetic payload sizes and workload bounds, must likewise be configurable and
documented; their existing calibration values are the defaults.

Implementation choices not fixed above:

- UDP worker counts whose loss-free achieved rates are within 1% of the best
  are treated as tied, so measurement noise does not override
  `udp.workerTiePreference`.
- Synthetic Kafka records are written only to source partitions `p` for which
  `p + partitionStartValue` is below the destination topic's partition count,
  so every record maps to an existing destination partition.
- Each trial runs upstream with one undelayed sending thread (the first
  configured thread name), `eps=-1`, and `logLevel=INFO`; UDP trials also use
  `compressWhenLengthExceeds=0`. Trial processes run
  without the side's `AIRGAP_UPSTREAM_*` or `AIRGAP_DOWNSTREAM_*` environment
  overrides, so only the generated trial properties apply. Legacy UDP
  encryption settings are omitted.

### Calibration result schema

Version 2 has `schemaVersion: 2` and a `topics` object keyed by configured
source topic name. New upstream results also have an informational `meta`
object, for example:

```json
"meta": {
  "UTC": "2026-12-11T10:33:43Z",
  "upstream": {
    "ip": "192.0.2.10",
    "hostname": "upstream-1",
    "id": "upstream-1",
    "interface": "eth1",
    "version": "0.2.4-SNAPSHOT",
    "build": "400",
    "os": "linux",
    "arch": "amd64",
    "processor": "Example sender CPU",
    "RAM": "64.00 GiB",
    "ramBytes": 68719476736,
    "cores": 20
  },
  "downstream": {
    "hostname": "downstream-1",
    "processor": "Example receiver CPU",
    "RAM": "32.00 GiB",
    "ramBytes": 34359738368,
    "cores": 8
  }
}
```

`UTC` is the first run's UTC timestamp, including the `Z` timezone.
Each endpoint collects its own hardware, ID, hostname, version/build, OS, and
configured interface/IP. Downstream reports its information in the helper
handshake; older helpers without it cause a warning, not a failed calibration.
IPs prefer IPv4 and otherwise use IPv6. In containers these are container IPs,
not necessarily the host's public address. Unavailable hostname/IP information
or hardware fields are omitted with a warning rather than fabricated or
allowed to stop calibration. Linux and macOS hardware queries are supported.
If Linux ARM exposes no model name, processor type uses its reported
implementer/part identifiers rather than guessing a marketing name.
`cores` counts logical CPUs visible to the process, not physical cores.
`RAM` uses GiB; `ramBytes` is the exact OS-visible total. VM/container values
may describe the guest/shared kernel rather than physical host capacity and
do not represent cgroup memory limits or CPU quotas.
Metadata is retained through checkpoints and resume, is not an installation
fingerprint, and never changes imported tuning values. Readers accept files
without `meta` and the older flat string metadata (`created`, `hostname`, etc.).
New machine objects use strings except for positive integer `cores` and
`ramBytes`; unknown string fields remain accepted.

New upstream calibration results also put `legacyTcpMedianEPS.<topic>` and
`confirmedTcpMedianEPS.<topic>` in `meta` for successful TCP profiles.
These strings report the selected settings' median destination-Kafka verified
records/second, rounded to two decimal places. They are informational and do
not affect selection or import. Older checkpoints have no measurement for
reused profiles unless it was recorded at the time. UDP's recommended
`datagramsPerSecond` is a pacing limit and is not an event rate.

The batch runner's version-1 `--save-calibration` files also include `meta`,
with `UTC`, separately captured `upstream`/`downstream` container information,
and `generator`. A separate `runner` object describes the machine launching
the batch; its IP comes from hostname resolution, not an application interface.
Endpoint snapshots come from the Kafka preflight's running containers.
Unavailable endpoint information is warned about and omitted, never replaced
with runner hardware. Both schema versions are accepted by configure.

Each topic has the three profile keys `legacyTcp`,
`confirmedTcp`, and `udp`. Each profile is one of:

- `{"status":"success","values":{...}}`, with the same recommendation
  field names and value constraints as the corresponding version-1 profile.
- `{"status":"failed","reason":"..."}` or
  `{"status":"skipped","reason":"..."}`, with a nonempty reason.
- Measured failures may also retain `values` plus
  `"events":{"sent":100000,"failed":1,"percent":0.001}` for the best observed
  run. These values have the same field names and constraints as the profile's
  successful values, but are diagnostic, not validated recommendations.
  `sent` counts logical records actually produced/sent in that run, not the
  intended target or UDP datagrams; `failed` counts those not verified
  downstream by the deadline. `percent` is `100 * failed / sent`.
  Best means lowest failure percentage, then highest verified records per
  second, among usable measurements made before the profile stopped.
  UDP phases are compared separately; an end-to-end failure reports that
  check, not an earlier loss-free synthetic sweep. Probe records, incomplete
  measurements, and rebalanced Kafka attempts are not included. No record counts
  are fabricated when failure prevents a usable measurement.

At least one topic and all three profiles for each topic must be present.
Reject unknown or duplicate keys, unsupported statuses, invalid values, and
missing required fields. Only successful profiles provide recommendations; a
result is complete only when all profiles for all selected topics succeed.
Continue accepting valid version-1 files, including its `udp: null` form.

## Remaining pre-production gates

- Independent cryptographic and security review of the protocol and proposed
  per-key traffic limits. The hybrid profile remains experimental and must not
  be used in production before this review.
- Deployment validation with representative Kafka groups and hardware,
  including calibration while other consumers are active and behavior during
  production-scale rebalances. The implementation and isolated Docker tests
  define and exercise calibration attribution and helper control behavior, but
  do not replace site validation.

## Required validation

Write focused unit tests and Docker-backed end-to-end cases before
implementation, demonstrate the intended failures, then rerun after the
implementation. Cover valid and untrusted senders, tampered headers and
fragments, legacy rejection, multiple upstreams, certificate rotation and
expiry, encrypted or malformed key rejection, loss and reordering, duplicate and replayed traffic,
restarts, recipient-key rotation, and resend. Verify Kafka output and document
which replay behavior is and is not prevented. Test DN extraction and matching
with differing OUs, multi-valued RDNs, ASN.1 string types, Unicode, escaped
characters, and direct use of utility output in configuration files.

For the configuration utility and combined calibration, include failing-first
unit and Docker tests for:

- Generated properties and environment files independently producing
  equivalent component configurations, including empty values, inactive
  conditional settings, escaped DNs, and preservation of old empty-value
  behavior without the opt-in marker.
- Latest-generation loading, conflicting shared values, topic and source-ID
  compatibility, invalid files, non-overwrite and cleanup, and secret masking.
- Version-1 and per-topic version-2 calibration results, partial failures,
  explicit and automatic topic selection, options validation, and test-runner
  rejection of missing profiles before changing test infrastructure.
- Real Kafka traffic in Docker through all three calibration profiles,
  configured routing and group commits, unrelated records, rebalances, UDP
  worker selection, TCP TLS, helper reconnection and timeout, and trial failure
  reporting. Use short calibration options in tests and verify cleanup without
  stopping unrelated processes.

## Draft FAQ: downstream is dropping traffic

These are troubleshooting requirements for the operational documentation of
authenticated UDP.

1. Check downstream rejection logs and counters for the specific reason. Do
   not log private keys or traffic-key material.
   Monitor the downstream STATUS topic for upstream warnings when configured;
   STATUS messages can themselves be lost or unavailable, and unauthenticated
   STATUS messages can be forged.
2. Verify both sides use authenticated mode, and that downstream trusts the
   upstream certificate through its configured CA or pinning mode. In CA mode,
   check configured CRLs and their warning or fail-closed policy.
3. Check certificate validity, private-key file access, and the system clocks
   on both hosts. Install new recipient keys
   downstream before upstream starts using their public certificates.
4. Check for missing key exchanges, UDP loss, reordering, packet-size or
   fragment limits, and expired traffic keys. Confirm the configured grace
   and retransmission intervals.
5. Check Kafka delivery and the gap/resend workflow. Authentication does not
   guarantee delivery, and deduplication is needed to mitigate replayed events.
6. Use the documented subject-extraction command to compare the certificate
   DN with the configured DN. OpenSSL subject output can escape characters;
   do not assume a formatted subject can be parsed by stripping prefixes.
7. To revoke a pinned sender, remove its public certificate from every
   affected downstream pin directory, then send SIGHUP to each downstream
   process with `kill -HUP <pid>`. A successful reload invalidates keys
   established with the removed certificate. Similarly, remove a recipient
   private key and reload downstream to invalidate its traffic keys, or remove
   an upstream identity and reload that upstream. Check each local reload
   result: an unreadable directory may retain the prior identity or trust set
   according to the policies above. SIGHUP does not communicate across the
   one-way link.
