# Encryption

UDP deployments that require encryption and sender authentication must use
[authenticated UDP](UDP-Sender-Authentication.md). It authenticates senders
with certificates and encrypts UDP data with AES-256-GCM. Configure
`udpAuthEnabled=true` on each participating component and provision the
identity, recipient, and trust directories described in that guide.

The former unauthenticated UDP payload-encryption mechanism has been removed.
Do not configure its `encryption`, `publicKeyFile`, `privateKeyFiles` or
`privateKeyGlob` settings, their environment-variable equivalents, or its key
rotation and exchange interval settings. Enabled encryption or nonempty legacy
key paths are rejected. For compatibility, `encryption=false`, empty
`publicKeyFile`/`privateKeyFiles`/`privateKeyGlob` values, and
`generateNewSymmetricKeyEvery=0` are inert and accepted; remove these settings
from deployment configuration as you migrate. They do not enable encryption.

To migrate, remove the legacy settings and configure authenticated UDP using
`udpAuthEnabled` plus its certificate and trust settings. Legacy UDP packets
are not accepted by an authenticated listener. Deploy a matching authenticated
sender and receiver together.

---

## TCP Transport TLS

When `transport=tcp` and TLS is configured, the TCP connection is protected by TLS 1.3 by default (TLS 1.2 is also supported with explicit cipher suite selection). Mutual TLS (mTLS) is supported: downstream can require upstream to present a client certificate, and upstream validates the server certificate CN against a configurable regex (useful for load-balanced deployments).

At DEBUG level, both endpoints report the negotiated TLS key-exchange group
after a successful TCP handshake (also as `airgap.tls.key_exchange` in OTLP
logs). With the current Go runtime, `X25519MLKEM768` denotes hybrid X25519 and
ML-KEM-768 key exchange; by default a classical group such as `X25519` can
still be negotiated. The group is not the cipher suite or the
certificate-signature algorithm.

To require hybrid key exchange on the TCP link, set
`tcpTLSRequireHybridKeyExchange=true` on upstream and downstream. The
corresponding environment variables are
`AIRGAP_UPSTREAM_TCP_TLS_REQUIRE_HYBRID_KEY_EXCHANGE` and
`AIRGAP_DOWNSTREAM_TCP_TLS_REQUIRE_HYBRID_KEY_EXCHANGE`. The default is
`false`. When enabled, TCP must use TLS 1.3 and a peer that supports
`X25519MLKEM768`; no classical-only or plaintext fallback is permitted. This
works with both CA and pinned TCP TLS. Existing RSA/EC certificates and pins
still provide classical authentication, not post-quantum authentication.
This setting does not affect Kafka TLS or UDP; verify each deployment and peer
independently.

### ML-DSA peer authentication

Go 1.27 supports ML-DSA TLS 1.3 certificates in CA mode. Provision ML-DSA
leaf certificates and PKCS#8 keys using compatible CA tooling. To require the
downstream leaf to use ML-DSA, set `tcpTLSRequireMLDSAPeer=true` on upstream.
To require the upstream leaf to use ML-DSA, set the same option on downstream,
configure `tcpTLSClientAuth=require` and `tcpTLSCAFile`, and provide an upstream
client certificate and key. The equivalent environment variables are
`AIRGAP_UPSTREAM_TCP_TLS_REQUIRE_MLDSA_PEER` and
`AIRGAP_DOWNSTREAM_TCP_TLS_REQUIRE_MLDSA_PEER`. The default is `false`.

The policy rejects missing or classical peer certificates and preserves normal
CA verification. It requires TLS 1.3 and CA mode; pinned TLS cannot use this
setting, but can use explicitly provisioned ML-DSA-65 pins as described below. Enable
`tcpTLSRequireHybridKeyExchange=true` separately to require hybrid key
exchange. A classical CA can issue the ML-DSA leaf, but the CA chain remains
classically authenticated; this is not fully post-quantum authentication.
Test actual CA and peer interoperability before deployment.

### Pinned Public-Key TLS (initial implementation)

Set `tcpTLSAuthMode=pinned` to authorize exact peer public keys without a CA.
The default remains `ca`; the certificate instructions below describe that
existing mode. Pinned mode requires mutual authentication, ECDSA P-256 or
ML-DSA-65 identity keys, and TLS 1.3. Public pins are SHA-256 fingerprints of DER SPKI,
not hashes of certificate files. TLS proves possession of the private key;
copying a public key or certificate alone cannot authenticate a peer.

Generate local identities without starting the services:

```bash
upstream --generate-tls-key --tls-key-output-dir=./client-identity --tls-key-name=sender --tls-key-role=client --json-file-dir=./provision-to-downstream
downstream --generate-tls-key --tls-key-output-dir=./server-identity --tls-key-name=receiver --tls-key-role=server --json-file-dir=./provision-to-upstream
downstream --generate-tls-key --tls-key-output-dir=./server-identity --tls-key-name=receiver --tls-key-role=server --json-file-dir=./provision-to-upstream
```

`--generate-tls-key` generates exactly one independent keyset. One keyset is
the normal choice for one identity. Run the command again to create another
identity; for example, the two downstream commands above create `receiver-1`
and `receiver-2`. Each set produces `.key` (unencrypted PKCS#8 PEM, mode
0600), `.crt`, `.pub` (PUBLIC KEY PEM), and `.fingerprint` files, for example
`sender-1.key` through `sender-1.fingerprint`. Command output includes public
fingerprints and, when requested, trust-entry paths; it never prints private
key material. Names contain 1-64 ASCII letters/digits, dots, underscores, or
hyphens, and cannot start with a dot.

To generate an ML-DSA-65 identity, add `--tls-key-algorithm=mldsa65` to the
generation command. The default is `p256`. Both peers need a compatible
implementation; older Airgap versions reject ML-DSA pins. Provision only
ML-DSA pins when classical peer authentication must not be accepted, and
enable `tcpTLSRequireHybridKeyExchange` separately on both peers. A mixed
trust directory also authorizes its classical pins. This profile and the
extended rotation protocol have not had an independent security review.

Numbering automatically continues after the highest existing matching
keyset file in either output directory. Run the command again with the same
name and directories to create `sender-2` and `sender-2.json` after
`sender-1`; existing files are never overwritten.

Key generation is a standalone command: it generates the files and exits
before starting the service. Run it as a separate process; it does not change
or interrupt an already-running upstream or downstream.

Keep private keys local. Copy the peer's generated JSON trust entries through
trusted provisioning; optionally verify fingerprints independently over a
known voice channel. The generated JSON is the normal file to exchange: it
contains the peer's public key and fingerprint, but no private key or TLS
certificate.

The optional `--json-file-dir` also writes one public trust entry per keyset,
named `<tls-key-name>-<index>.json`, with `peer` set to the same
`<tls-key-name>-<index>` value. These entries describe the generated identity:
provision the upstream-generated client entries into downstream's
`trusted-clients` directory, and downstream-generated server entries into
upstream's `trusted-servers` directory. The output directory is created if
needed; existing files are never overwritten. JSON files contain public keys
only and are written with mode 0600.

For initial setup, run key generation separately on each machine. Securely
transfer only the generated JSON entries to the opposite machine; do not
transfer `.key` files. For example, after generating the keys above, stage the
JSON files through your approved provisioning channel, then install them on
their destination hosts:

```bash
# On upstream, after receiver-1.json (and optionally receiver-2.json)
# has been securely transferred to /secure-transfer:
mkdir -p trusted-servers
chmod 700 trusted-servers
install -m 600 /secure-transfer/receiver-1.json trusted-servers/receiver-1.json
# Optional, only if receiver-2 is an identity you intend to trust:
# install -m 600 /secure-transfer/receiver-2.json trusted-servers/receiver-2.json

# On downstream, after sender-1.json has been securely transferred
# to /secure-transfer:
mkdir -p trusted-clients
chmod 700 trusted-clients
install -m 600 /secure-transfer/sender-1.json trusted-clients/sender-1.json
```

If generating only one server identity, install only `receiver-1.json`.
`receiver-2.json` is a separate server identity, not a second key/version
for `receiver-1`. The configuration below uses `receiver-1` as downstream's
active local identity.

Each generated JSON entry has its own peer name. Thus multiple keysets
represent distinct peer identities, not multiple keys for the same identity
during rotation. For a rotation, set the replacement entry's `peer` to the
existing peer name before provisioning it, so the old and new keys temporarily
authorize the same identity. Remove the old entry after the rotation is
complete.

If you need to create a trust entry manually instead of generating it with
`--json-file-dir`, its format is:

```json
{
  "version": 1,
  "peer": "sender-1",
  "role": "client",
  "publicKey": "-----BEGIN PUBLIC KEY-----\n<contents of sender-1.pub>\n-----END PUBLIC KEY-----\n",
  "fingerprint": "SHA256:<contents of sender-1.fingerprint after SHA256:>"
}
```

Use the complete exported PEM as the JSON string (escape its newlines),
and the complete exported fingerprint as the fingerprint string; the
placeholders above are not valid keys. On upstream, a server entry uses
`"role": "server"` and the local peer name for that identity. Multiple entries
for the same peer authorize old/new keys simultaneously. Conflicting peer
assignments for one fingerprint are rejected.

**Upstream:**

```properties
transport=tcp
tcpTLSEnabled=true
tcpTLSAuthMode=pinned
tcpTLSCertFile=client-identity/sender-1.crt
tcpTLSKeyFile=client-identity/sender-1.key
tcpTLSTrustedKeysDir=trusted-servers
```

**Downstream:**

```properties
transport=tcp
tcpTLSAuthMode=pinned
tcpTLSClientAuth=require
tcpTLSCertFile=server-identity/receiver-1.crt
tcpTLSKeyFile=server-identity/receiver-1.key
tcpTLSTrustedKeysDir=trusted-clients
```

**Example using exchanged JSON trust entries:**

The settings are the same whether the trust entries were generated or
written manually. `tcpTLSTrustedKeysDir` names a directory, not an individual
JSON file: the application loads every valid, non-hidden `*.json` entry in
that directory. The JSON authorizes the remote peer's public key; each
application still needs its own local `.crt` and `.key` to authenticate itself.
Each side loads only the entries matching its expected peer role (`"server"`
on upstream, `"client"` on downstream) and silently ignores well-formed
entries for the other role, so both sides may point `tcpTLSTrustedKeysDir`
at one shared directory holding both client and server entries.

On upstream, keep the local client identity and install the JSON generated
by downstream:

```text
client-identity/sender-1.crt
client-identity/sender-1.key
trusted-servers/receiver-1.json
```

**Upstream with the server JSON entry:**

```properties
transport=tcp
tcpTLSEnabled=true
tcpTLSAuthMode=pinned
tcpTLSCertFile=client-identity/sender-1.crt
tcpTLSKeyFile=client-identity/sender-1.key
# Loads trusted-servers/receiver-1.json, with role=server.
tcpTLSTrustedKeysDir=trusted-servers
```

On downstream, keep the local server identity and install the JSON generated
by upstream:

```text
server-identity/receiver-1.crt
server-identity/receiver-1.key
trusted-clients/sender-1.json
```

**Downstream with the client JSON entry:**

```properties
transport=tcp
tcpTLSAuthMode=pinned
tcpTLSClientAuth=require
tcpTLSCertFile=server-identity/receiver-1.crt
tcpTLSKeyFile=server-identity/receiver-1.key
# Loads trusted-clients/sender-1.json, with role=client.
tcpTLSTrustedKeysDir=trusted-clients
```

Leave `tcpTLSCAFile`, CN regex, and `tcpTLSKeyPasswordFile` unset in pinned
mode. TLS 1.2 cipher selections are rejected. Both new properties also
support `--property=value` overrides and environment variables:

| Property | Upstream environment | Downstream environment |
| --- | --- | --- |
| `tcpTLSAuthMode` | `AIRGAP_UPSTREAM_TCP_TLS_AUTH_MODE` | `AIRGAP_DOWNSTREAM_TCP_TLS_AUTH_MODE` |
| `tcpTLSTrustedKeysDir` | `AIRGAP_UPSTREAM_TCP_TLS_TRUSTED_KEYS_DIR` | `AIRGAP_DOWNSTREAM_TCP_TLS_TRUSTED_KEYS_DIR` |

Public entries and directories must not be group/other-writable; use mode
0600 entries and mode 0700 directories. Private key files must have no
group/other permissions. Symlink entries, malformed JSON/keys, mismatched
fingerprints, entries without a role, unknown JSON fields, and unrecognized
directory entries are rejected. Entries carrying the other endpoint's role
are ignored rather than rejected. Hidden and `*.tmp` files are ignored for
staging.
Maximums: 16 KiB per identity/trust file, 2,000 JSON entries per trust store,
and 4,096 total directory entries including staged files. An existing empty
trust directory loads successfully but denies every peer. Missing or
unreadable directories fail startup.

### Pinned identity/trust reload and manual rotation

Stage public entries as hidden or `*.tmp` files, then atomically rename them
to `*.json` in the trusted directory. On SIGHUP, both applications reread the
original configuration file and reapply their startup environment/CLI
overrides. Only `tcpTLSCertFile`, `tcpTLSKeyFile`, and
`tcpTLSTrustedKeysDir` may change in pinned mode; changes to authentication
mode or any other resolved setting require restart and reject the entire
candidate. Configuration files must be regular files without group/other
write permission. Invalid syntax/settings, mismatched identities, and
missing/malformed trust stores retain the last valid identity and trust.

```bash
kill -HUP <downstream-pid>
kill -HUP <upstream-pid>
```

Successful reload logs peer/key counts, added/removed public fingerprints,
and revocation disconnect counts. Removing a pin and successfully reloading
immediately closes sessions using it and rejects full/resumed handshakes.
Other authorized sessions remain open. An empty valid store revokes all
peer trust. Removing a file **without** SIGHUP does not activate revocation.
File replacement under an unchanged identity path is also reread.

For manual client rotation:

1. Install the new client public entry alongside the old entry on downstream,
   under the same peer identity, and SIGHUP downstream.
2. Select the new client certificate/key paths in upstream configuration
   (or replace their contents atomically), then SIGHUP upstream.
3. Confirm a fresh connection authenticated by the replacement fingerprint.
4. Remove the old client entry and SIGHUP downstream.

For manual server rotation, first install both server pins on upstream and
SIGHUP upstream, then change downstream's identity and SIGHUP downstream.
Confirm the replacement on a fresh connection before removing the old server
pin and reloading upstream. Existing sessions can still identify the old
server key during overlap; they are closed when that pin is revoked.
Environment/CLI identity-path overrides take precedence over file edits.

### Optional in-memory idle-pin aging

Both endpoints support `tcpTLSPinIdleSeconds` (default `0`, disabled).
For example, `tcpTLSPinIdleSeconds=3600` removes unused overlapping peer pins
from active memory after an idle hour. It requires pinned mode; valid values
are integer seconds in `0..2147483647`. The policy requires restart to change.
It also supports `--tcpTLSPinIdleSeconds=3600` and environment variables
`AIRGAP_UPSTREAM_TCP_TLS_PIN_IDLE_SECONDS` /
`AIRGAP_DOWNSTREAM_TCP_TLS_PIN_IDLE_SECONDS`.

* Aging is per trusted peer public key, not per local private identity.
* Startup and every successful SIGHUP give all loaded pins a fresh idle period.
  Failed reloads do not restore aged pins or reset timers.
* Successful authenticated session admission resets a pin's idle timer and
  records it as used. Any active session protects its pin, even if traffic
  is quiet. When the last session closes, its idle period starts again.
* Each peer always retains its last successfully used key. If none was used
  (or use times tie), lexical fingerprint order selects one deterministically.
  Multiple connected keys can remain. Therefore this is not a hard key-count
  cap and cannot eliminate the last route for a peer to reconnect.
* A background sweep runs once per second. Expired unused overlap pins are
  removed at the next sweep; full/resumed authentication then rejects them.
  Their files, replay records, and recovery state are never removed.
* SIGHUP or restart restores the disk-backed pins. Automatic rotation does
  not implicitly restore other aged pins; selecting an aged replacement
  requires SIGHUP on its verifier first.

This is **temporary overlap cleanup, not expiry or compromise revocation**.
It is useful for reducing unused active authorizations, but dormant backup
keys may need a reload before use. Allow enough overlap time for operators
and rotation to complete. Permanently revoke a key by removing its trust
entry and successfully reloading, as described above.

### Optional acknowledged client rotation

Set upstream `tcpTLSRotationEnabled=true` to request confirmation before
switching its configured identity. Downstream can confirm preauthorized
replacements by default. To permit new client pins under the already
authenticated client's local identity, explicitly set downstream
`tcpTLSAutomaticRotation=true`. Both flags default to false and changes
require restart. They apply only to pinned TCP, not CA TLS or UDP.

The exchange reuses the existing key-exchange framing with a separate pinned
subtype. It uses a connection-bound challenge and new-key possession proof,
and acknowledges only after the public entry/replay record are durable and
trust is active. Rejected or lost acknowledgment retains the old identity.
An owner-only local recovery file retains that identity across upstream
restart; SIGHUP retries the configured replacement. Copy only public export
files, never the whole upstream trust directory, which may contain private
recovery material.

For exact wire fields, file formats, limits, recovery/reconciliation rules,
and environment/CLI names see [PinnedRotation.md](./PinnedRotation.md).
Old-key compromise can authorize its replacement under automatic policy;
this is not independent compromise recovery. Retire old pins explicitly.
An ML-DSA identity cannot automatically authorize a classical replacement.
Classical-to-ML-DSA rotation is still authenticated by the old classical key.

**Current limitations:** Trust-entry expiry, measured performance acceptance,
and the exhaustive crash/fault/logging/concurrency matrix remain pending.
Ambiguous incomplete intents require explicit administrator reconciliation;
retries never reconstruct a removed replacement. One downstream process
writes each trusted directory. CA-mode certificate reload is unchanged.
Rotation retains retryable work but does not add delivery acknowledgments
or an exactly-once/no-loss guarantee.

The certificate wrapper's name, issuer, and validity dates do not authorize
a pin. The generated wrapper has a one-year validity period, but pinned
verification intentionally ignores those dates. Permanent trust lasts until
the pin is removed and a successful reload (or restart) activates that
removal; optional idle aging can temporarily deactivate overlapping pins.
Key review and compromise recovery
remain operational responsibilities. This mode does not by itself establish
FIPS compliance, post-quantum assurance, or a no-loss delivery guarantee.

### Certificate Generation

Certificates follow the X.509 standard and use `.crt` / `.key` / `.key.pw` file extensions. Private keys are AES-256 encrypted; the passphrase is stored in a separate password file (one line, no trailing whitespace, not in shell history).

#### Certificate Authority

Create a CA once per environment. In production this is typically done on an air-gapped machine.

```bash
openssl genrsa -out ca.key 4096
openssl req -new -x509 -key ca.key -out ca.crt -days 3650 -subj "/C=SE/O=MyOrg/CN=AirGap-CA"
```

#### Upstream Certificate

The Common Name (CN) is matched by downstream via `tcpTLSClientCNRegex`.

```bash
# Capture passphrase without shell history
# Linux:
read -s -p "Enter passphrase for upstream key: " UPSTREAM_PW
# macOS:
printf "Enter passphrase for upstream key: "; read -s UPSTREAM_PW
# Windows (PowerShell):
$UPSTREAM_PW = Read-Host "Enter passphrase for upstream key"

# Save passphrase and restrict permissions
printf '%s' "$UPSTREAM_PW" > upstream.key.pw && unset UPSTREAM_PW
chmod 600 upstream.key.pw

# Generate AES-256 encrypted private key
openssl genrsa -aes256 -passout file:upstream.key.pw -out upstream.key 2048

# Create CSR — adjust -subj to match your organisation and CN naming scheme
openssl req -new -key upstream.key -passin file:upstream.key.pw -out upstream.csr -subj "/C=SE/O=MyOrg/CN=nu.sitia.airgap.upstream-1"

# Sign with CA
openssl x509 -req -in upstream.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out upstream.crt -days 825
```

#### Downstream Certificate

The Common Name (CN) is matched by upstream via `tcpTLSServerCNRegex`.

```bash
# Linux:
read -s -p "Enter passphrase for downstream key: " DOWNSTREAM_PW
# macOS:
printf "Enter passphrase for downstream key: "; read -s DOWNSTREAM_PW
# Windows (PowerShell):
$DOWNSTREAM_PW = Read-Host "Enter passphrase for downstream key"

printf '%s' "$DOWNSTREAM_PW" > downstream.key.pw && unset DOWNSTREAM_PW
chmod 600 downstream.key.pw

openssl genrsa -aes256 -passout file:downstream.key.pw -out downstream.key 2048

openssl req -new -key downstream.key -passin file:downstream.key.pw -out downstream.csr -subj "/C=SE/O=MyOrg/CN=nu.sitia.airgap.downstream-1"

openssl x509 -req -in downstream.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out downstream.crt -days 825
```

> **Key size**: Use at least 2048-bit RSA keys. Go 1.23+ hard-rejects RSA keys larger than 8192 bits.

#### Deploy Files

| File | Upstream config property | Downstream config property |
| ---- | ------------------------ | -------------------------- |
| `ca.crt` | `tcpTLSCAFile` (verify server cert) | `tcpTLSCAFile` (verify client cert) |
| `upstream.crt` | `tcpTLSCertFile` (mTLS client cert) | — |
| `upstream.key` | `tcpTLSKeyFile` | — |
| `upstream.key.pw` | `tcpTLSKeyPasswordFile` | — |
| `downstream.crt` | — | `tcpTLSCertFile` (server cert) |
| `downstream.key` | — | `tcpTLSKeyFile` |
| `downstream.key.pw` | — | `tcpTLSKeyPasswordFile` |

### Upstream TLS Settings

| Property | Env variable | Default | Description |
| -------- | ------------ | ------- | ----------- |
| `tcpTLSEnabled` | `AIRGAP_UPSTREAM_TCP_TLS_ENABLED` | `false` | Enable TLS on the TCP connection. Requires `tcpTLSCAFile` in CA mode |
| `tcpTLSCertFile` | `AIRGAP_UPSTREAM_TCP_TLS_CERT_FILE` | | Client certificate PEM file (`.crt`). Required for mTLS when downstream has `tcpTLSClientAuth=require` |
| `tcpTLSKeyFile` | `AIRGAP_UPSTREAM_TCP_TLS_KEY_FILE` | | Client private key PEM file. Required together with `tcpTLSCertFile` |
| `tcpTLSKeyPasswordFile` | `AIRGAP_UPSTREAM_TCP_TLS_KEY_PASSWORD_FILE` | | Path to a file containing the passphrase for an encrypted `tcpTLSKeyFile` |
| `tcpTLSCAFile` | `AIRGAP_UPSTREAM_TCP_TLS_CA_FILE` | | CA certificate PEM file used to verify the downstream server certificate. Required when `tcpTLSEnabled=true` in CA mode |
| `tcpTLSServerCNRegex` | `AIRGAP_UPSTREAM_TCP_TLS_SERVER_CN_REGEX` | | Go regex matched against the server certificate CN. Enables connecting by IP or through a load balancer where backends may present different CNs. The CA chain is always verified. Example: `^nu\.sitia\.airgap\.downstream-[0-9]+$`. Also accepted as `tcpTLSServerName` (legacy) |
| `tcpTLSCipherSuites` | `AIRGAP_UPSTREAM_TCP_TLS_CIPHER_SUITES` | | TLS version/cipher policy — see [Cipher Suites](#cipher-suites) below |

### Downstream TLS Settings

| Property | Env variable | Default | Description |
| -------- | ------------ | ------- | ----------- |
| `tcpTLSCertFile` | `AIRGAP_DOWNSTREAM_TCP_TLS_CERT_FILE` | | Server certificate PEM file (`.crt`). Setting this enables TLS on the TCP listener |
| `tcpTLSKeyFile` | `AIRGAP_DOWNSTREAM_TCP_TLS_KEY_FILE` | | Server private key PEM file |
| `tcpTLSKeyPasswordFile` | `AIRGAP_DOWNSTREAM_TCP_TLS_KEY_PASSWORD_FILE` | | Path to a file containing the passphrase for an encrypted `tcpTLSKeyFile` |
| `tcpTLSCAFile` | `AIRGAP_DOWNSTREAM_TCP_TLS_CA_FILE` | | CA certificate PEM file used to verify client certificates. Required when `tcpTLSClientAuth` is `allow` or `require` in CA mode |
| `tcpTLSClientAuth` | `AIRGAP_DOWNSTREAM_TCP_TLS_CLIENT_AUTH` | `none` | Client certificate policy: `none` — no client cert required (one-way TLS); `allow` — accept and verify client cert if presented; `require` — client cert is mandatory (mTLS) |
| `tcpTLSClientCNRegex` | `AIRGAP_DOWNSTREAM_TCP_TLS_CLIENT_CN_REGEX` | | Go regex matched against the client certificate CN. Connections whose CN does not match are rejected. Only evaluated when a client cert is presented. Example: `^nu\.sitia\.airgap\.upstream-[0-9]+$` |
| `tcpTLSCipherSuites` | `AIRGAP_DOWNSTREAM_TCP_TLS_CIPHER_SUITES` | | TLS version/cipher policy — see [Cipher Suites](#cipher-suites) below |

### Example Configuration

**`config/upstream-tls.properties`** (mTLS client, connects by IP with CN regex):

```properties
transport=tcp
tcpTLSEnabled=true
tcpTLSCertFile=certs/upstream.crt
tcpTLSKeyFile=certs/upstream.key
tcpTLSKeyPasswordFile=certs/upstream.key.pw
tcpTLSCAFile=certs/ca.crt
# Regex matched against the server certificate CN. Accepts any CN matching the pattern,
# which handles load-balanced setups where different backends may present different certs.
# The CA chain is always verified regardless of this setting.
tcpTLSServerCNRegex=^nu\.sitia\.airgap\.downstream-[0-9]+$
```

**`config/downstream-tls.properties`** (mTLS server, requires client cert):

```properties
transport=tcp
tcpTLSCertFile=certs/downstream.crt
tcpTLSKeyFile=certs/downstream.key
tcpTLSKeyPasswordFile=certs/downstream.key.pw
tcpTLSCAFile=certs/ca.crt
tcpTLSClientAuth=require
tcpTLSClientCNRegex=^nu\.sitia\.airgap\.upstream-[0-9]+$
```

### Cipher Suites

The `tcpTLSCipherSuites` property accepts two formats:

| Value | Behaviour |
| ----- | --------- |
| Empty or `TLS1.3` | **Enforce TLS 1.3 only** (default and recommended). Cipher suites are fixed by the TLS 1.3 standard; all are NIST-approved |
| Comma-separated TLS 1.2 suite names | Use TLS 1.2 with those specific suites. Only NIST-approved suites from Go's `tls.CipherSuites()` are accepted; insecure legacy suites are rejected at startup |

Example TLS 1.2 override (only needed for interoperability with legacy endpoints):

```properties
tcpTLSCipherSuites=TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384
```

### CA-Mode Certificate Rotation with SIGHUP

In CA mode, certificates and keys can be replaced on disk and reloaded without stopping either process. Send `SIGHUP` after the new files are in place. Pinned-mode identity/trust reload follows the separate procedure above.

**Downstream** (server — zero impact on live connections):

The server uses a `GetCertificate` callback that is invoked on every new TLS handshake. On SIGHUP the new certificate is loaded from disk and stored in an atomic pointer. Connections that are already established keep their existing TLS session and are never touched. New connections immediately use the new certificate.

**Upstream** (client — reconnect with retries):

On SIGHUP the TLS configuration is rebuilt from the new cert files and the current TCP connection is closed. The retry loop (`tcpRetryTimes=0`) detects the closed connection, redials with the new configuration, and retries failed sends. A successful TCP write is not an application delivery acknowledgment, so rotation does not guarantee no loss or exactly-once delivery; measure source/sink outcomes when validating delivery.

**Procedure:**

```bash
# 1. Generate new certificates (see Certificate Generation above)
# 2. Copy the new .crt, .key, and .key.pw files to the same paths configured
#    in tcpTLSCertFile / tcpTLSKeyFile / tcpTLSKeyPasswordFile
# 3. Signal both processes — downstream first so the new server cert is live
#    before upstream reconnects with the new client cert:
kill -HUP $(pidof downstream)
kill -HUP $(pidof upstream)
```

Expected log output on downstream:

```text
[INFO] [TLS downstream] Server certificate reloaded from certs/downstream.crt
```

Expected log output on upstream:

```text
[INFO] [TLS upstream] TLS certificates reloaded from certs/upstream.crt; reconnecting with new cert
[INFO] Connected to TCP server at 127.0.0.1:1234
[INFO] [TLS upstream] Authenticated server CN "nu.sitia.airgap.downstream-1" (pattern "…")
```

> Rotating only the downstream cert (without a matching upstream SIGHUP) is safe — upstream will continue to use its existing client cert until its own SIGHUP is sent.

### Encrypted Private Key Format

Private keys encrypted with OpenSSL 3.x are stored in PKCS#8 format (`BEGIN ENCRYPTED PRIVATE KEY`). Older OpenSSL versions produce the legacy PKCS#1 format (`BEGIN RSA PRIVATE KEY` with a `DEK-Info` header). Air-gap supports both formats transparently.

### Diagnostic Logging

Set `logLevel=DEBUG` to see detailed TLS handshake information:

- Server/client certificate subject, issuer, CN, validity dates, and public key size
- Which CN was accepted or rejected and which regex pattern was used
- Chain verification result
- TLS version negotiated

On authentication failure, ERROR/WARN log messages include the specific cause and a remediation hint:

| Cause | Log level | Hint |
| ----- | --------- | ---- |
| RSA key > 8192 bits | ERROR | Regenerate certificate with 2048- or 4096-bit key |
| Certificate expired or not yet valid | ERROR | Check system clock and certificate dates |
| Unknown CA / chain error | ERROR | Check `tcpTLSCAFile` matches the issuing CA |
| Client cert rejected by server | WARN | Check `tcpTLSCertFile`/`tcpTLSKeyFile` and CA match |
| CN does not match regex | ERROR/WARN | Update `tcpTLSServerCNRegex`/`tcpTLSClientCNRegex` or regenerate certificate |
| No client cert presented | WARN | Client must present a cert when `tcpTLSClientAuth=require` |
