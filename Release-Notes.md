# Release Notes

## 0.2.5-SNAPSHOT

- Docker TC-68 exercises hybrid Kafka and TCP TLS with ML-DSA peer
  authentication through upstream, downstream and Java dedup. It uses a
  classical CA and is not a production or independent security validation.
- `airgap-configure` warns without forcing PQ key-exchange profiles to match
  across configured connections, preserving intentionally different settings.
  Exceptions: a differing `udpAuthCryptoProfile` is an error, because
  classical and hybrid UDP participants cannot communicate, and loaded
  configurations that disagree must choose one profile explicitly. A dedup
  `AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY=true` combined with an explicitly
  disabled individual PQ policy is also an error, since dedup refuses to start.
- An opt-in `udpAuthCryptoProfile=hybrid-experimental` UDP profile uses
  hybrid MLKEM768-X25519 and optionally ML-DSA-65 sender signatures.
  **It is not security-reviewed or approved for production.** Replay is not
  prevented, STATUS remains unauthenticated, and classical CAs remain a
  classical dependency. See [UDP sender authentication](docs/UDP-Sender-Authentication.md#experimental-hybrid-profile).
- Authenticated UDP exchange fragments now carry Merkle proofs and use
  profile-specific versions: classical exchanges use version 3 and hybrid
  exchanges use version 4. This wire format is incompatible with earlier
  authenticated UDP binaries; upgrade all participating components together.
  Legacy unauthenticated UDP and data-packet versions are unchanged.
- Go log checkpoints can use ML-DSA-65 signing certificates as well as
  Ed25519. Upgrade verification tools before switching; a classical CA or
  classical rotation signature remains classically authenticated. See
  [Logging](docs/Logging.md).
- CA-mode TCP TLS can require ML-DSA peer leaf certificates using
  `tcpTLSRequireMLDSAPeer=true`. Go Kafka clients can require ML-DSA broker
  leaves with the `kafkaTLSRequireMLDSAPeer=true` property, with
  `AIRGAP_<COMPONENT>_KAFKA_TLS_REQUIRE_MLDSA_PEER` and the process-wide
  `AIRGAP_GO_KAFKA_REQUIRE_MLDSA_PEER` as environment overrides. Classical CA chains
  are still allowed and remain classically authenticated; hybrid key exchange
  is configured separately. See [TCP TLS](docs/Encryption.md#ml-dsa-peer-authentication)
  and [Kafka TLS](docs/Kafka-encryption.md#ml-dsa-broker-authentication).
- Java dedup can require ML-DSA broker authentication with
  `AIRGAP_JAVA_KAFKA_REQUIRE_MLDSA_PEER=true`. For configured Kafka TLS,
  `AIRGAP_DEDUP_POST_QUANTUM_FRIENDLY=true` also requires hybrid key exchange.
  These policies use BCJSSE; ML-DSA client keys require PKCS#12 rather than
  Kafka PEM. A classical CA remains a classical trust dependency. Deployed
  Kafka and external CA interoperability have not been verified.
- Pinned TCP TLS can use ML-DSA-65 identities and rotation proofs via
  `--tls-key-algorithm=mldsa65`. Use only ML-DSA trust entries to exclude
  classical peers. This extension has not been independently security-reviewed.
- The Go toolchain minimum is now Go 1.27.0, with Go 1.27.3 suggested. Local tests verify a
  downstream CA-mode TLS server and a Go Kafka client's mutual TLS handshake
  using ML-DSA certificates issued by a classical CA. Live Kafka and external
  TLS peer interoperability remain unverified. See
  [Go's ML-DSA chain interoperability issue](https://github.com/golang/go/issues/84037).
- Upstream and downstream print their version and build number first in
  calibration mode as well as normal startup. Fresh calibration metadata now
  records each binary's build number correctly.
- Upstream calibration results include the selected TCP profiles' median measured
  records/second as informational metadata, compatible with readers that
  support the existing metadata format.
- Added opt-in encryption-only UDP using a pinned P-256 recipient public key
  or a recipient certificate and matching private key. Set
  `udpAuthEnabled=true` and `udpAuthMode=encryption-only` on every peer; see
  [UDP sender authentication](docs/UDP-Sender-Authentication.md) for
  provisioning and rotation. This mode does **not** authenticate senders or
  prevent replay, and STATUS packets remain unencrypted and unauthenticated.
  Authenticated UDP remains available separately.
- TCP TLS can require TLS 1.3 hybrid X25519MLKEM768 key exchange with
  `tcpTLSRequireHybridKeyExchange=true`. An incompatible peer is rejected.
  Existing defaults are unchanged; RSA/EC certificate or pinned-key
  authentication remains classical, not post-quantum.
- Go Kafka clients can require the same hybrid TLS key exchange with
  `kafkaTLSRequireHybridKeyExchange=true` in their properties or
  `AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE=true` in their environment.
  Compatible Kafka brokers are required.
- Java dedup can require hybrid Kafka TLS with
  `AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE=true`. It requires a compatible
  SunJSSE JVM and broker; unsupported JVMs fail closed.
- TCP TLS DEBUG handshake logs now report the negotiated key-exchange group on
  upstream and downstream. This helps identify hybrid `X25519MLKEM768`
  connections; it does not enforce hybrid exchange or add post-quantum
  certificate authentication.

## 0.2.4-SNAPSHOT

### Calibration metadata and configuration defaults

- Batch-runner `--save-calibration` output now also includes UTC creation
  time, runner hostname/IP, OS/architecture, and generator metadata. Version-1
  files with metadata work with both the batch loader and configure import.
- Upstream calibration results and partial checkpoints now include `meta`:
  `UTC` creation time and separate `upstream`/`downstream` machine details:
  ID, hostname, configured interface/IP, version/build, OS/architecture,
  processor, logical `cores`, readable `RAM`, and exact numeric `ramBytes`.
  Downstream reports its own details over the helper connection. Batch files
  collect both endpoint containers and keep runner details under `runner`,
  never substituting runner hardware for unavailable endpoint information.
  RAM describes OS-visible total memory, not container quotas.
  Resume preserves the original metadata.
  Configure and the batch loader still accept older files without metadata.
- Default instance IDs are now `upstream-1`, `downstream-1`, and `resend-1`.
  The wizard also offers component-named Kafka group IDs, including `create-1`,
  and `downstream-1` for the Kafka client ID, including when a saved ID is empty.
  Nonempty saved IDs are preserved.
- Upstream, downstream, and resend default to statistics every 60 seconds;
  explicit `logStatistics=0` still disables them. Existing minimal files
  that omitted the previous default inherit the new defaults.

### Startup configuration logging

- TC-39 checks the effective instance ID in each configured application log,
  rather than Docker console output, matching grouped startup logging.
- Upstream, downstream, create, resend, and gaps now group their effective
  startup settings by purpose, with logging and log-integrity settings together.
  Upstream and downstream calibration use the same grouped summaries.
- Per-setting parsing and override traces now use DEBUG rather than INFO;
  configuration precedence and warning/error reporting are unchanged.
- The downstream calibration shutdown message clarifies that result files
  are written by upstream only; no separate downstream result is needed.
- Across all Go applications, FATAL messages are also printed to stderr when
  logging to a file, so a fatal exit cannot disappear into the log file.
- `airgap-configure` now writes upstream, downstream, resend, and create
  properties and environment files in the same logical groups and order as
  their startup summaries. Prompt order, saved values, and `--minimal`
  omission rules are unchanged.

### Breaking change: legacy UDP encryption removed

- Removed the legacy unauthenticated UDP encryption and automatic
  public-key-based key exchange. Migrate to authenticated UDP by configuring
  `udpAuthEnabled` and provisioning the identity, recipient, and trust
  directories. Authenticated UDP continues to encrypt data with AES-256-GCM
  and also authenticates senders; see
  [UDP sender authentication](docs/UDP-Sender-Authentication.md).
- Legacy encryption enabled or nonempty legacy public/private key paths are
  rejected. For compatibility, `encryption=false`, empty legacy key paths, and
  a zero key-rotation interval are inert and accepted; remove them from
  configuration. TCP/TLS and Kafka TLS key, certificate, and password
  settings are unchanged.

### Authenticated UDP (udpAuth)

- Added opt-in sender-authenticated, recipient-encrypted UDP, enabled
  separately on upstream, resend, and downstream with `udpAuthEnabled`
  (default `false`). An authenticated listener does not accept legacy UDP,
  and authenticated UDP cannot be combined with legacy UDP encryption or TCP.
  STATUS messages remain unauthenticated and unencrypted.
- Upstream and resend identify themselves by their certificate's full subject
  DN (`udpAuthSenderDN`) and encrypt to the downstream recipient
  (`udpAuthRecipientDN`). Downstream trusts senders either through a CA
  directory (with optional CRLs in `udpAuthCRLDir`) or through pinned sender
  certificates; `udpAuthSenderTrustMode` (`ca` or `pin`) must be set
  explicitly. A sender's DN is not mapped to permitted `sourceId` values.
- Automatic certificate rotation: installations can place several
  certificates with different `notBefore`/`notAfter` in the identity and
  recipient certificate directories. Upstream selects a currently valid
  certificate with the latest `notBefore`, falls back to an allowed expired
  certificate with a WARN, and detects new or changed files without a restart
  (`udpAuthDirectoryCheckSeconds`, or SIGHUP for imports). See
  [UDP sender authentication](docs/UDP-Sender-Authentication.md) for the
  staged-rotation procedure.
- Private keys for udpAuth are unencrypted PKCS#8 or SEC1 PEM files protected
  by filesystem permissions; encrypted keys are rejected, and world-readable
  or world-writable key files produce a WARN and STATUS warning.
- Added `airgap-cert-subject CERTIFICATE`, which prints a certificate's
  subject DN in RFC 4514 form for provisioning scripts.
- Docker testcase TC-60 covers authenticated delivery, rejection of
  untrusted senders, and resend over authenticated UDP.
- TC-60 also compares fixed and batch-calibrated authenticated/encrypted UDP,
  with a 20-second warmup and 60-second measurement per profile. Both profiles
  verify complete delivery and zero socket drops and report separate throughput
  and p99 latency rows.

### airgap-configure

- Added the interactive factory tool `airgap-configure [directory]` (default
  `./tmp`, built with `make airgap-configure`). It explains every upstream,
  resend, downstream, create, and dedup setting, offers defaults, asks shared
  settings once, and checks cross-component compatibility before writing.
- Each run writes a new generation of `NAME-N.properties` and `NAME-N.env`
  files (mode 0600) and loads the highest existing generation as defaults.
  Env files use `NAME=value` lines readable by both `bash` and systemd
  `EnvironmentFile=`. Version-1 and version-2 calibration results can be
  supplied as tuning defaults.
- `airgap-configure --minimal` writes only the settings whose value differs
  from the default.
- RFC 4514 DN prompts and generated properties/env comments show how to use
  `airgap-cert-subject` to extract the sender or recipient DN from a certificate,
  including the sender DNs to place in the allowlist file.
- Corrected the `deliverFilter` example to `1,3,5` and explained the required
  three repetitions. Leave it empty to deliver the whole stream.
- Go components accept `AIRGAP_<COMPONENT>_EMPTY_ENV_OVERRIDES=true`, which
  lets an empty environment variable override a properties value.
- Docker testcase TC-61 runs upstream and downstream from generated
  `--minimal` files.

### Combined Kafka/UDP calibration

- Failed calibration profiles retain the best measured settings in `values`
  and per-run logical-record counts in
  `events: {"sent":100000,"failed":1,"percent":0.001}`. `percent` is
  `100 * failed / sent`, where failed means not verified downstream by the
  measurement deadline. Best runs minimize missing-record percentage, then
  maximize verified throughput. UDP diagnostics describe the failed phase
  (rate sweep, worker comparison, or final end-to-end check); probe records
  are excluded. Failures before a usable measurement have no diagnostic
  values or counts. Profiles remain failed, exit nonzero, and are not
  automatically applied by `airgap-configure` or reused as successful.
- Calibration now forwards upstream trial warnings/errors and downstream trial
  warnings to the console, including the warning/error severity. ACK, Kafka,
  and resource-pressure diagnostics are no longer hidden behind only a final
  missing-record summary.
- Added `tests/env/start-upstream.sh` and `start-downstream.sh` for calibration
  on two machines. Each starts a private test Kafka broker and a tools
  container with freshly built binaries, persistent host configuration/results,
  published TCP/UDP transport and calibration-control ports, and bounded Kafka
  retention. The broker data directory can be placed on a larger filesystem;
  stopping the stack preserves all data.
- `upstream --calibrate [upstream.properties] [--options=FILE] [--output=FILE]`
  now calibrates legacy TCP, confirmed TCP, and UDP in that order for each
  selected topic, using the installation's own properties. It works with the
  new helper `downstream --calibrate [downstream.properties] [--options=FILE]`,
  which starts downstream trial processes and verifies delivery in Kafka. The
  helper's control connection (default TCP port 1236) is unauthenticated and
  must only be used on a trusted, isolated network.
- The UDP stage uses the selected legacy TCP batch size so slow downstream
  Kafka settings do not limit UDP results, then compares downstream worker
  counts (rates within 1% count as tied, preferring fewer) and finishes with
  an end-to-end check. Authentication, encryption, and compression overhead
  are not measured.
- A Kafka trial fails for missing records only after `kafka.drainSeconds`
  without progress, so slow candidates are measured instead of failing the
  run. `calibrate-test-udp.sh` offers both the batch's plain TCP and
  confirmed TCP poll and batch sizes as candidates.
- All candidates and timings can be changed with JSON options files; options
  shared by both sides must match. The result is a version-2 JSON file with a
  per-topic, per-profile status; incomplete runs write
  `calibration.partial.json` and exit nonzero.
- **Breaking:** the UDP-only flags (`--address`, `--nic`, `--brokers`, `--topic`,
  `--rates`, `--duration`, `--drain`, `--burst`, `--measure-pacing`, and the
  Kafka TLS flags) were removed. `tests/env/calibrate-test-udp.sh` now runs
  the combined calibration and keeps its output files, and the batch runner's
  `--load-calibration` accepts version-2 files.
- Docker testcase TC-62 covers the combined run, TCP TLS without plaintext
  fallback, conflicting options, a missing helper, and invalid arguments.
- Upstream and downstream calibration log messages include an estimated
  progress percentage (`~N% done`), computed as started trials over the
  number of trials the options imply; retried trials can make the estimate
  run slightly ahead.
- Calibration progress messages also show run-wide elapsed time and, after
  three completed trials, approximate time remaining based on elapsed time
  per completed trial. Retries do not count as extra completed steps, and
  skipped steps are excluded from the remaining-work estimate. Downstream
  displays the timing snapshot supplied by upstream when each trial starts;
  startup, draining, and the UDP sweep can make the estimate vary.
- `upstream --calibrate` automatically resumes successful profiles for the
  selected topics from the `.partial.json` file beside its requested output.
  Failed or skipped profiles are retried; successful profiles are checkpointed
  atomically after each stage, so a UDP failure no longer requires repeating
  the Kafka sweeps. Invalid checkpoints stop startup without overwriting them,
  and helper connection failures preserve previously successful profiles.
  Reuse assumes the same installation; move the partial file aside to force
  fresh measurements after changing the installation or Kafka test settings.

## 0.2.3-SNAPSHOT

### Kafka calibration

- Added `tests/env/calibrate-test-kafka.sh` to compare upstream Kafka poll
  limits (`kafkaChannelBufferSize`) and downstream buffering (`batchSize`)
  using the existing real Kafka-to-TCP-to-Kafka stress workload.
- Trials verify delivery, payloads and process survival. Recommendations use
  repeated median delivered throughput, preferring smaller settings within
  5% of the fastest tested combination. Results include p99 latency and
  separate upstream/downstream properties; production defaults are unchanged.
- The batch runner now calibrates Kafka once before UDP pacing and testcase
  execution. It reports startup, selected parameters and effective batch
  defaults to both the terminal and live `overview.log`, retaining full
  calibration evidence. All Kafka-backed testcase application paths inherit
  the settings; deliberate test-specific environment/CLI overrides remain
  supported. Calibration failure aborts setup before testcases start.
- TC-52 accepts `TC52_TCP_ACK_MODE` for sustained TCP/TLS comparisons and
  checks that both endpoints activate the requested mode. Kafka buffering
  calibration retains legacy mode in its first stage and adds a separate
  positive ACK-mode/poll-size/buffer/in-flight-window sweep (default windows:
  256/512/1024/4096). Confirmed buffers are selected independently of the legacy winner
  to avoid timer-flush bottlenecks when the buffer exceeds the ACK window.
  Existing testcase delivery modes are unchanged.
- ACK window selection prefers smaller windows within 5% of fastest median
  throughput. `KAFKA_CALIBRATION_ACK_WINDOWS` configures the sweep; the existing
  singular setting retains fixed-window comparisons. The selected window is
  included in saved calibration JSON and the TC-59 table.
- Added editable, versioned calibration JSON and batch
  `--save-calibration [PATH]` / `--load-calibration [PATH]` flags (default
  `calibration.json`). Loading validates before container cleanup and skips
  both Kafka and UDP calibration. Saving always runs full Kafka and UDP
  calibration regardless of testcase selection, and atomically replaces the
  file only after both succeed.
- Added TC-59: sequential legacy/confirmed TCP profiles with a detailed
  throughput/latency/settings table and CSV, requiring complete delivery.
- Successful batches repeat the TC-59 TCP table and TC-54 unpaced/fixed/calibrated
  UDP table after `chain OK`, and append them to `overview.log`. Only comparisons
  run in the current batch are included.
- Fixed an ACK-credit admission race: peers could receive an ACK before its
  write returned and be incorrectly rejected for exceeding their negotiated
  window. ACK writing and credit release now serialize with admission while
  event deadlines remain independent.

### Source separation

- Extended TC-55 and TC-46 with end-to-end topic discovery: redundant upstreams
  discover a newly created source topic, survive SIGHUP, and populate a new
  downstream raw topic. The running deduplicator discovers it and emits each
  event once to the existing common clean topic.
- Retain one common clean topic and observed-partition topic provisioning.
  No topic/partition announcements are required or planned for this release.
- Documented metadata-refresh-based discovery and Logstash subscription
  settings. Full Linux, deployment-scale, warm-standby and site ACL/outage
  validation remain outstanding.
- Added TC-58 with separate source/target brokers and real Kafka
  CREATE/WRITE/ALTER denials. Permission restoration, raw partition growth
  from 1 to 4, and target outage followed by downstream restart recover every
  tagged event without restarting upstream or committing unconfirmed events.
  This isolated test does not replace site ACL/outage or deployment validation.

Development builds now use the Maven project version by default for both
Go and Java artifacts. `GIT_VERSION` remains explicitly overridable.

## 0.2.2-SNAPSHOT

### Source separation and topic discovery

- Added opt-in source-tagged event identities across upstream, downstream,
  deduplication, gaps and resend. Independent Kafka sources can use identical
  topic, partition and offset values without colliding. Source-ID mode defaults
  to disabled, retaining legacy identities and routing.
- `sourceId` defaults to `default`; configure a distinct stable ID for each
  independent logical Kafka source when combining multiple sources.
  Redundant upstreams reading the same source must share its ID. Centrally
  managed deployments can use short IDs such as `A` and `B` to reduce
  per-fragment wire overhead.
- For independently configured flows, recommend an eight-character random
  ASCII `sourceId` (eight bytes): use letters and digits, optionally `-` and
  `.`. Other special characters, including `_`, are not supported because the
  ID becomes part of a Kafka topic name. Eight alphanumeric characters provide
  about 218 trillion combinations; collisions are unlikely, not impossible,
  so verify uniqueness within the deployment. Keep existing deployed IDs stable.
- Removed automatic source-ID generation, identity files and confirmation.
  Existing installations using a generated ID must explicitly configure that
  same value as `sourceId` before upgrading, then remove `sourceIdFile` and
  `sourceIdConfirmed` settings. Old identity files are no longer read.
  Changing an ID is a namespace migration, not a routine configuration change:
  deduplication sees a different source and recovery must use the original ID
  for old data.
- Upstream `topicPattern` discovers new Kafka topics without reconfiguration.
  It requires source-ID mode and is an alternative to the explicit topic list.
- Downstream creates source-specific raw topics named
  `<rawTopicPrefix>-<sourceId>-<topic>`, for example `raw-133742-transfer`.
  `rawTopicPrefix` defaults to `raw`; `rawDefaultPartitions` defaults to `1`.
  Topics expand as higher source partition numbers are observed, without
  requiring metadata announcements over the diode.

### Deduplication and recovery

- Added opt-in raw-topic prefix discovery using `RAW_TOPICS='raw-*'` with
  `SOURCE_ID_ENABLED=true`, including retained records and startup before any raw
  topics exist. No separate discovery switch is needed. Exact topic names and
  comma-separated lists retain their existing behavior; mixed wildcard/list
  selections are rejected.
- Recommended deployment starts with **two deduplicators** sharing one
  `APPLICATION_ID` on separate hosts, covering all selected topics rather than
  one instance per topic. Scale further based on measured capacity and lag.
- Deduplication supports raw-topic partition growth and expands its state
  changelog, recovering stream processing after a partition-count mismatch.
  The existing single clean-topic output is retained.
- Resend can be scoped to one source ID, skips other sources in a shared bundle,
  and preserves source identities, including configured topic translations.
  JMX gap-detector partition parsing also supports source-qualified names.

### Kafka outages and logging

- Downstream discards queued events on broker-unavailability failures instead of
  retaining an outage backlog. Missing-topic metadata failures drop only the
  failed event rather than purging unrelated queued traffic. Healthy traffic
  retains bounded producer backpressure, with
  a five-second admission/delivery deadline and delivery timeout subject to
  request/backoff timing. There is no durable spool; use create/resend for
  detected interior gaps. Missing trailing events are not specially recovered.
- Kafka delivery and status errors now group changing event IDs, topics and
  error causes into bounded ERROR summaries. Set the existing
  `AIRGAP_LOG_REPEAT_INTERVAL=60000` for one-minute summaries; the default remains
  `10000` milliseconds, and `0` disables suppression. Topic-provisioning failures
  report at ERROR level at most once per minute.

### Optional TCP application acknowledgements

- Added opt-in Kafka-confirmed TCP ACKs: `tcpAckMode=0` is the upstream
  and downstream default, retaining legacy socket-write delivery; `1` confirms
  each event and larger positive values batch confirmations. Negative values
  are invalid. Start opt-in installations at `32`, with a 10 ms partial flush,
  256 in-flight events and a five-second deadline.
- ACK-requesting upstreams never fall back to socket-write delivery. Disabled
  or unsupported downstreams, Kafka failures and lost ACKs leave unconfirmed
  source offsets uncommitted. ACK-enabled downstreams still accept legacy
  connections with their existing guarantees.
- ACK-enabled producers use `acks=all`. Recommend replication factor >=3 and
  `min.insync.replicas` >=2; retries and restart replay can produce duplicates.
- Added TC-57 with real Kafka and upstream/downstream binaries, covering ACK
  batch sizes 1/16/32/64/128, Kafka rejection and unavailability, legacy peers,
  lost return-channel ACKs and restart replay. Mid-transfer downstream crashes
  also verify automatic recovery without restarting upstream: duplicates are
  allowed, but every source event must arrive.

### Graceful TCP shutdown

- SIGTERM stops source polling/listening and drains accepted TCP/Kafka work,
  including application ACK waits. `tcpShutdownTimeoutMs` defaults to one
  30-second overall budget on each endpoint, configurable through properties,
  command line and role-specific environment overrides.
- Expiry interrupts blocked operations and reports incomplete shutdown.
  Unconfirmed source offsets are not committed. Legacy TCP retains socket-write
  semantics; closing a connection alone does not prove Kafka persistence.
- TC-56 verifies concurrent shutdown with and without application ACKs,
  unavailable-peer deadlines and shutdown during Kafka unavailability.

### Upgrade and validation

- Upstream rejects configured topic names containing underscores; discovered
  unsupported topics are rejected before delivery or offset commit. Migrate
  existing underscore-containing source topic names before upgrading.
- Upgrade downstream, deduplication and recovery tools before enabling source
  IDs upstream. Older deduplicators may pass the new identities through without
  deduplicating. Source-ID uniqueness remains an operator responsibility.
- Added TC-55 for source separation, discovery, topic provisioning and scoped
  resend; updated TC-50 for aggregated outage-drop reporting and exact recovery.
  Focused tests also cover high-volume error grouping, partition growth and
  active-owner failover.
- The complete 55-case Docker suite passed with zero failures or skipped cases,
  including the TC-20 missing-topic queue-purge regression and TC-40 startup
  logging assertions.
- Run the full Linux suite and deployment-scale soak, warm-standby and site
  ACL/outage tests before production enablement. See
  [Source separation](docs/Source-Separation.md) for configuration, migration
  and remaining limitations.

## 0.2.1-SNAPSHOT

### Kafka client

- Replaced Sarama with franz-go for Kafka consumers, producers, replay and
  offset tools, and test utilities. The Kafka protocol version default and
  existing configuration keys are retained.
- New downstream `producerCompression` setting (`none`, `gzip`, `snappy`,
  `lz4`, `zstd`; env `AIRGAP_DOWNSTREAM_PRODUCER_COMPRESSION`, also
  `--producerCompression=CODEC`) controls the compression of records written
  to downstream Kafka. The default is `none`, matching the Sarama-based
  releases — franz-go would otherwise default to snappy, forcing Java
  consumers such as the deduplicator to extract the snappy-java native
  library into an executable temp directory (a problem on hosts with
  `noexec /tmp` or other W^X hardening). An unsupported broker codec falls
  back to uncompressed.
- `kafkaMaxProcessingTimeMs` and `kafkaDelayedReadBuffer` remain accepted for
  configuration compatibility; they no longer control Sarama-specific
  behavior in the franz-go consumer.

### Deduplication on hardened hosts

- Documented how to run the deduplicator on hosts with `noexec /tmp` or other
  W^X hardening, where its native libraries (RocksDB, zstd, Snappy, LZ4)
  cannot be extracted to and loaded from the default temp directory. If the
  consumed or produced records are snappy-compressed, point snappy-java's
  extraction at a dedicated directory that the service user can execute from,
  for example in the service's `JAVA_OPTS`:

  ```sh
  -Dorg.xerial.snappy.tempdir=/var/lib/stream/dedup/snappy
  ```

  RocksDB is always required for the Kafka Streams state store and honors
  `-Djava.io.tmpdir` or the `ROCKSDB_SHAREDLIB_DIR` environment variable.
  Alternatively, install the libraries read-only on `java.library.path`.
  Keeping downstream `producerCompression` at its `none` default (or `gzip`)
  avoids the Snappy requirement entirely. See
  [Deduplication.md](docs/Deduplication.md#hardened-hosts-wx--noexec-temp-directories).

### Documentation

- Documentation folders are unified under `docs`: `doc/` is now `docs/` and
  `tests/documents/` is now `tests/docs/`. All cross-references are updated.
- Test documentation for TC-49 and the memory-safety requirements now
  describes the franz-go consumer; the removed Sarama-era bounded
  pause/resume mechanism and its optional Go tests are no longer referenced.
- The UDP packet-loss guidance in the FAQ and Transport Configuration now
  covers UDP pacing and calibration.

### Test reliability

- TC-16 retries timed-out Kafka consumer-group offset checks during dedup
  and verification within the existing phase deadline. Exact delivery
  checks are unchanged.
- TC-16 confirms the downstream UDP socket bind before starting the workload
  and avoids false readiness timeouts when Compose emits verbose logs.

### Configuration

- Downstream now writes its startup banner and applied-configuration block to
  the configured log file, matching upstream: `pid`, `Downstream version:
  <version>, build number: <build>`, and the full `Configuration for build
  number …` listing follow `Configuring log to:` in the file. Previously the
  configuration block only reached the console/journal because it was logged
  before the log file was attached. The version lines in both binaries now
  include the Git version and build number (the upstream line was also
  mislabeled "Downstream version").
- Downstream now honors `AIRGAP_DOWNSTREAM_CLIENT_ID` as an override for the
  Kafka producer's `clientId`. An empty value leaves the properties setting unchanged.
- Corrected the documented environment variable names for downstream
  `privateKeyFiles` (`AIRGAP_DOWNSTREAM_PRIVATE_KEY_GLOB`) and upstream
  `compressWhenLengthExceeds` (`AIRGAP_UPSTREAM_COMPRESS_WHEN_LENGTH_EXCEEDS`).
  Their runtime behavior is unchanged.

### UDP receive throughput

- Downstream monitors assigned memory and warns above 80%, logs ERROR and
  attempts an internal STATUS above 90%, and above 95% sheds queued and
  incoming UDP data until usage falls below 90%. Key-exchange, STATUS and
  ERROR packets remain eligible for processing. Kafka STATUS delivery is
  best-effort and never blocks the monitor. Set downstream `memoryLimitBytes`
  if there is no finite cgroup limit; otherwise a warning indicates protection
  is unavailable. This is not a guarantee against OS memory kills.
- Downstream now receives UDP on one ordinary socket feeding a shared bounded
  queue and configurable processing workers; `SO_REUSEPORT` and multiple
  receive sockets have been removed. Set `numWorkers` (environment
  `AIRGAP_DOWNSTREAM_NUM_WORKERS` or `--numWorkers=N`), default 10.
  The deprecated `numReceivers` setting remains a worker-count fallback when
  `numWorkers` is absent, with zero meaning one worker. Explicit use warns in
  the startup and orderly shutdown configuration checks, even if overridden.
  `channelBufferSize` remains independently configured to bound queued
  datagrams rather than growing with the worker count.
- The Docker batch preflight calibrates UDP pacing with 10 workers, then
  tests 2 and 20 workers at the same calibrated pacing and reuses the initial
  confirmation trial for the 10-worker comparison.
  Candidates that lose records are excluded; operational errors or no
  loss-free candidate abort the preflight. The highest measured loss-free
  rate is selected, with fewer workers winning ties.
  It prints and records the selected count in `overview.log` when requested,
  applies it to the test run and retains the original pacing recommendation.
  `CALIBRATION_WORKERS` overrides the candidate list. Results are specific to
  the host and synthetic workload; equal caps can mask capacity differences
  and minor rate differences may be noise. Validate production sizing separately.
- UDP reception reads up to 64 datagrams per batch on Linux, without waiting
  for a full batch or updating a deadline per datagram. Bounded, reusable batch
  storage preserves the configured datagram queue capacity even for short
  batches and reduces allocation and channel overhead; handler workers no longer
  pin OS threads. Closing the receiver wakes idle reads, drains read batches,
  and joins workers. Socket setup errors are now reported, and startup logs
  show requested and effective receive-buffer sizes. UDP statistics expose read
  batch/datagram totals and sampled queue high-water occupancy.
- Added TC-53, a Docker UDP-to-Kafka regression test for sparse traffic and
  repeated bursts after idle periods, checking payload integrity, identities,
  and socket drops. Workload settings support longer deployment qualification.
- Added opt-in UDP sender pacing: a shared datagram and byte budget smooths
  bursts after fragmentation without replacing `eps` or requiring feedback
  across the diode. TC-54 calibrates on the Docker host, then compares unpaced,
  fixed-rate and calibrated delivery through a brief downstream stall. It
  reports delivered EPS, p99 latency, losses and the calibrated settings.

  Set both upstream pacing rates to positive values to enable pacing, or set
  both to `0` (the default) to disable it. The byte limit counts encoded UDP
  payload bytes, not UDP/IP headers. The burst limit is in datagrams and
  defaults to `32` (allowed range: `1` to `256`). Keep the burst at least
  one millisecond of the datagram rate (`udpPacingDatagramsPerSecond / 1000`):
  each pacer timer wake-up releases at most one burst, so smaller values cap
  effective throughput below the configured rate.

  Example upstream environment settings (use rates
  [calibrated for your link](./README.md#calibrating-kafka-and-udp-before-installing-a-data-diode)):

  ```sh
  export AIRGAP_UPSTREAM_UDP_PACING_DATAGRAMS_PER_SECOND=28939
  export AIRGAP_UPSTREAM_UDP_PACING_BYTES_PER_SECOND=40514600
  export AIRGAP_UPSTREAM_UDP_PACING_BURST_DATAGRAMS=32
  ```

### Delayed Kafka subscriptions

- The franz-go consumer removes the earlier bounded pause/resume mechanism:
  long delivery waits simply hold the current bounded poll batch (at most
  `kafkaChannelBufferSize` records per group) and wait per record until its
  timestamp plus the configured delay. Subscriptions are no longer closed and
  reopened, so "closed dead subscription" and "abandoned subscription"
  messages are gone. Rebalances remain possible during waits; revoked
  partitions cancel their in-flight deliveries and commit delivered offsets.
  Ordering, delivery deadlines and one-way diode transport behavior are
  unchanged.
- The upstream `kafkaDelayedReadBuffer` setting remains accepted for
  configuration compatibility but no longer selects a delivery mechanism.

## 0.1.22-SNAPSHOT

### Gap-topic compaction and create memory usage

- Dedup verifies `GAP_TOPIC` at startup and changes `cleanup.policy` from
  `delete` or `compact,delete` to `compact` before processing. A missing gap
  topic is created with `compact`, the largest receive-topic partition count
  and the broker's default replication factor. Existing partitioning and
  other topic settings are unchanged. Pre-create production topics to specify
  replication and cleaner settings.
- The dedup Kafka principal needs `DescribeConfigs` and, when repair is
  required, `AlterConfigs` on the gap topic and state changelog; creating a
  missing gap topic also requires `Create` permission and source-topic
  metadata access. Permission failures stop startup. Compaction is
  asynchronous and requires Kafka log cleaning; changing the policy does not
  immediately shrink an existing backlog or restore deleted records.
- `create` retains binary gap bitmaps in compressed form and streams gap
  ranges to JSON instead of expanding the entire bundle in memory. File
  output is replaced after a complete write, and write errors cause a nonzero
  exit. Existing file permissions are preserved.
- TC-42 reproduces the previous OOM with three fragmented 5,000,000-offset
  windows under a 1 GiB limit and verifies two complete 7,500,000-gap bundle
  writes after the fix. It also checks repair of a delete-only gap topic and
  removal of purged keys by compaction. TC-46 checks existing and new topic
  policies. These tests do not replace a 24-hour production soak.

## 0.1.21-SNAPSHOT

### Protocol safety

- Bounded protocol frame allocation arithmetic and reject invalid frames,
  messages larger than 2,147,483,647 bytes, and more than 65,535 fragments.
  Upstream saves affected originals and sends lost-event guards when configured;
  if a guard cannot be encoded, the record remains unacknowledged.
  The lost-event log now reports `guard_prepared` rather than claiming that a
  guard was sent before transport delivery. Resend logs unencodable events
  without sending an empty message; it has no lost-event storage or guard.
- Upstream now defaults to at most 4,096 fragments per event, matching the
  downstream default; set upstream `maxNrMessages` no higher than downstream's
  value. Events exceeding it use lost-event handling, rather than producing
  frames that the default receiver rejects.
- Lost-event writes and retention are serialized with a directory lock.
  Payloads are published after complete writes; interrupted temporary files
  are removed on the next lost-event write. Default guard and log messages
  report the actual file or a save failure.

### End-to-end Kafka TCP/TLS throughput

- Fixed UDP `SO_RXQ_OVFL` accounting to include the first reported socket
  drops and handle the kernel's 32-bit counter wrapping.
- Healthy upstream memory samples are shared across partition claims for at
  most 1 ms, instead of reading cgroup files before every record. Watermarks,
  paused polling and reclamation remain in force.
- Kafka consumers wait on their message channel rather than sleeping for
  10 ms when a small buffer runs dry. Disabled DEBUG logging no longer formats
  every consumed record.
- Downstream dispatches full Kafka batches immediately and keeps at most one
  pending batch plus one being dispatched. Payload ownership requires only
  one copy. Shutdown stops the receiver before flushing the dispatcher.
- Concurrent TCP/TLS sends coalesce bounded batches while remaining
  synchronous: callers succeed only after socket writes, not enqueueing.
  Partially written batches retry only incomplete frames. The background
  connection monitor and existing reconnect policy remain unchanged.
- TCP/TLS decoding uses one owned frame allocation. `readBufferMultiplier`
  now also sizes the TCP reader, bounded between 4 KiB and 64 KiB per connection.
  Frame allocation and checksum formatting are reduced without changing the
  wire checksum.
- Fixed a fragmentation boundary defect: exact multiples of the payload
  capacity advertised an additional fragment that was never sent, preventing
  downstream reassembly even over TCP/TLS.
- TC-52 measures actual downstream Kafka delivery for five minutes each over
  UDP, TCP and TLS, with one sending thread, ten partitions and 400–1,600-byte
  payloads. Frozen binaries allow matched baseline/candidate comparisons.
  Missing, duplicate or corrupt records fail the case; transport-only TC-51
  is retained. An 8–10× performance target must be established by measurement,
  not inferred from socket benchmarks.

## 0.1.20-SNAPSHOT

### TCP and TLS throughput

- Removed a blocking 1 ms connection-health read before every TCP frame.
  Healthy one-way connections never reply, so this imposed a timeout per
  frame on both plain TCP and TLS. A background reader per connection now
  detects idle peer closure and TLS alerts without waiting for another
  message to be sent. Write failures still trigger the existing reconnect/resend
  path and configured retry cooldown. Stale disconnects or write failures
  cannot invalidate a replacement connection, and shutdown waits for the
  connection monitors to exit.
- TC-51 checks delivered throughput, order and payloads over real loopback
  TCP, TLS 1.2 and TLS 1.3 connections. This isolates the transport hot path;
  it does not replace TC-16's Kafka/deduplication performance measurements.
  Go regression tests also cover idle peer closure and reconnection for all
  three transports. Successful writes remain local socket acceptance, not
  downstream delivery acknowledgments; gap recovery is still required.
- TC-30's artificial memory pressure now exceeds its configured high
  watermark independently of TCP throughput. The helper retains its
  allocation for the full pressure interval; production memory limits and
  watermarks are unchanged.

### Delayed Kafka consumption

- A delayed record's wait now ends when its consumer-group session is
  canceled, without delivering or marking that record. This allows shutdown
  and rebalances to proceed instead of waiting for the configured delay.
- Long waits pause the group partition and reread prefetched records from
  Kafka after delivery becomes eligible, avoiding delay-induced subscription
  churn without buffering the delayed backlog. Delayed groups use an
  additional Kafka client and may reread records. Kafka retention must cover
  the delay and recovery window.
- TC-49 covers three-minute and 24-hour delays, ordering, offsets,
  cancellation, rebalancing and a 30,000-record burst. It also runs three
  sending threads through upstream, UDP and downstream Kafka, retaining
  service logs in a unique directory under `--log-dir` (or `tests/env/tmp`).
  It is not a production-scale throughput benchmark or 24-hour soak.
- Sarama logging is initialized once to avoid races between Kafka clients
  starting or stopping concurrently.

### TCP retry visibility and recovery coverage

- Upstream reports a TCP transport error on the first failed send, including
  when `tcpRetryTimes=0` retries indefinitely, and restores the status after a
  successful write.
- TC-44 now checks that finite TCP retry exhaustion with a Kafka source
  replays two source records after the receiver restarts. A successful TCP
  write is not a downstream Kafka acknowledgment; missing records still
  require gap detection and the create/resend workflow.
- TC-50 verifies that records lost during an actual downstream Kafka outage
  are detected and recovered through deduplication, create and resend.

### Deterministic TC-16 dedup artifact

- TC-16, TC-41 and TC-42 require exactly one Linux dedup JAR per requested
  architecture rather than selecting by tag-derived version. `make build-java`
  cleans old builds first; other platform variants and TC-41's separate legacy
  cache remain supported. TC-16 checks missing or ambiguous artifacts before
  Kafka setup. Explicit per-test `CURRENT_DEDUP_JAR` overrides remain available.

### TC-46 on hardened staging hosts

- Child dedup JVMs now extract RocksDB JNI into private directories under
  `java-streams/target/dedup-it-logs/` instead of system `/tmp`. This avoids
  native-library loading failures when `/tmp` is mounted `noexec`; the build
  filesystem and SELinux policy must still allow loading native libraries.

### Live batch-test overview

- `run-testcases.sh --log-dir DIR` now writes `DIR/overview.log` as tests run.
  Follow it with `tail -f` for testcase starts, PASS/FAIL/SKIP results,
  runtimes, skip reasons, failed-case log names and final batch totals.
  Each new batch overwrites the overview alongside the per-case logs.


## 0.1.19-SNAPSHOT

### Testcase-scoped Docker projects and image overrides

- Numbered Docker tests use `airgap-tcNN-<unique-run-id>` projects, including
  the shared runner and nested fixtures. Container names, networks, helper
  labels, inspection instructions and batch cleanup follow the selected
  project rather than a fixed `airgap-testenv` stack.
- Shared image defaults and `.env`/environment overrides cover OS, Kafka,
  JVMs, systemd, Python verifier, Elasticsearch/Kibana and helper tools.
  `AIRGAP_BASE_IMAGE` sets a common OS baseline; role-specific overrides
  remain available. Upstream/downstream builds no longer share mutable tags
  when their bases differ.
- TC-16 retains per-side project names for later inspection/reset commands.
  Unique names do not remove its fixed host-port constraints. Package,
  chaos and RPM-demo Compose images are also overridable.

### Upstream recovers from memory-watermark pauses

- Paused Kafka admission now forces GC and returns idle Go heap pages to the
  OS. Reclamation is shared across partition claims, never concurrent, and
  limited to once per second while pressure persists. Total cgroup memory
  still must reach the low watermark before admission resumes.
- The default Go memory target is now 60% of the effective limit, leaving
  headroom below the default 70% resume threshold. Enabled Go targets at or
  above the low watermark are rejected with an explicit configuration error.
  **Upgrade action:** change any explicit `goMemoryLimitPercent=70` paired
  with `memoryLowWatermarkPercent=70`, for example to 60/70.
- Startup and shutdown production checks warn when Kafka input has fewer
  than ten percentage points between its Go target and low watermark, or
  when the Go limit override is disabled (`0`). The README documents property,
  environment and CLI names, override precedence and rejected/warned examples.
- Kafka startup/shutdown checks also warn when the high and low watermarks
  are fewer than five percentage points apart, since small memory
  fluctuations can cause frequent pause/resume cycles and reclamation.
- Prolonged memory pauses emit a local WARN and downstream `STATUS` after
  60 seconds and every 60 seconds thereafter, independent of statistics.
  `memoryStallStatusIntervalSeconds` configures this interval; `0` disables
  periodic alerts. Alerts include duration, usage, limit and resume threshold,
  reset on recovery, and route to downstream's internal topic. Slow or failed
  delivery cannot block reclamation or local warnings. TC-48 covers real
  upstream/downstream routing, recovery and disabled alerts.
- TC-47 exercises recovery of a process's own idle heap in a real 1 GiB
  cgroup with 60 waiters, plus a million-record Kafka backlog across 30
  partitions and two sending groups. The pre-fix cgroup regression stalled
  above the low watermark. This does not reclaim live or non-Go allocations;
  capacity planning and bounded Kafka fetches remain necessary.

### Accurate lost-event test counts

- TC-32 counts marker occurrences in the binary TCP capture rather than
  matching lines. Multiple delivered records on one line previously appeared
  as one guard and one small event, producing false failures.

### Reliable unsafe-memory negative control

- TC-31 acknowledges its full Kafka backlog before releasing upstream, with
  cgroup pressure and sampling already active. Its unsafe fetch size leaves
  room below Sarama's response ceiling for Kafka framing, avoiding decoding
  errors that bypass the intended memory test.
- Survival still fails the control. Watermark diagnostics distinguish actual
  WARN transitions from configuration templates and no longer report a kill
  when the container remains running.

## 0.1.18-SNAPSHOT

### Deterministic dedup artifacts in upgrade tests

- TC-41 and TC-42 now select the Linux AMD64 JAR matching the current Maven
  project version instead of the alphabetically first leftover build.
  Stale 0.1.14 artifacts could otherwise run without newer gap-tombstone
  behavior and produce misleading failures. Explicit JAR overrides remain
  supported; selected paths and batch verdict blocks are printed.

### Bounded, transaction-safe deduplication state

- Dedup no longer writes a partition's entire received-offset history as one
  changelog value. State uses fixed metadata, per-window descriptors and 8 KiB
  bitmap blocks, preventing the 1 MiB producer-limit crash loop even with
  fragmented, uncompressible histories.
- State updates now participate in every processed record's Kafka transaction,
  including filtered empty-payload events. Output and input offsets cannot
  commit ahead of dedup state merely because a periodic snapshot has not run.
  `COMMIT_INTERVAL_MS` controls commits; `PERSIST_INTERVAL_MS` is deprecated
  and retained only for configuration/JMX compatibility.
- Existing Java-serialized detectors migrate in place on their next standard
  event; the old key is tombstoned atomically with the new state. Unreadable or
  incomplete state now fails explicitly instead of resetting duplicate history.
  Stop all old instances before upgrading; mixed-version operation and
  in-place downgrade after migration are not supported.
- Changelogs explicitly use `cleanup.policy=compact`. Startup repairs existing
  delete-only or `compact,delete` changelogs before processing; the Kafka
  principal needs DescribeConfigs and, for repair, AlterConfigs permissions.
  Already deleted history cannot be recovered by this fix.
- [Topic configuration specifications](docs/Deduplication.md#kafka-topic-configuration-specification)
  cover the external gap topic and internal changelog, tombstone retention,
  replication, record sizing and safe upgrade operations. Transactional output
  consumers must use `read_committed`.
- Unit and Docker Kafka regressions cover oversized legacy migration, hard
  crashes before/after commit, cold restoration, delayed duplicates, filtered
  offsets, state corruption and changelog cleanup policies. The Docker suite
  is registered as TC-46 for REQ-4 and REQ-59 (`./run-testcase.sh 46`).

### TCP connections survive idle traffic

- Downstream no longer closes a healthy TCP connection after five seconds
  without traffic. This caused repeated reconnects and transient upstream
  send warnings with bursty traffic, including mutually pinned TLS.
  The five-second timeout still closes incomplete messages once their first
  byte arrives. Applies to plain TCP, CA-based TLS, and pinned TLS.
- Regression coverage includes receiver tests for all three modes and
  two seven-second traffic pauses in the TC-27 Docker pinned-TLS test.

## 0.1.17.2-SNAPSHOT

### Mixed-version upgrade testcase

- TC-45 builds the exact `0.1.10-SNAPSHOT` and `0.1.17.1-SNAPSHOT`
  release tags and verifies Kafka event delivery over UDP and plain TCP in
  both version directions, including empty and fragmented binary payloads.
  Transport TLS is outside this testcase's scope.

## 0.1.17.1-SNAPSHOT

### Kafka statistics recovery

- Downstream clears its Kafka error status after startup connects or a
  message is successfully acknowledged. Producer results now have a single
  owner per channel, so status updates and failure logs cannot steal results
  from each other.
- Upstream health uses consumer errors, session establishment, and message
  receipt, rather than matching words in Sarama diagnostic logs. A quiet
  period alone no longer clears an error. Sarama diagnostics remain logged.

## 0.1.17-SNAPSHOT

### Upstream Kafka startup recovery

- Upstream with `source=kafka` no longer exits with `[FATAL] [PANIC] Error
  creating consumer group client after retry` when its local Kafka is not
  reachable at startup (for example during a host reboot). It now retries
  indefinitely, logging a WARN `Kafka consumer group client unavailable: ...
  Retrying in ...` per attempt, and starts consuming in the same process once
  Kafka answers, so systemd no longer restarts it. Only configuration, TLS
  certificate and authentication/authorization errors are fatal. This matches
  the downstream producer behaviour from 0.1.16.
- New upstream setting `kafkaRetryInterval` (milliseconds, default 5000;
  `AIRGAP_UPSTREAM_KAFKA_RETRY_INTERVAL`, `--kafkaRetryInterval`).
- SIGINT/SIGTERM while waiting for Kafka now stops upstream cleanly.
- Kafka status changes are still logged at ERROR while Kafka is down, and as
  INFO `restored` afterwards.
- New requirement REQ-55 with Go unit tests and TC-43.

### Grouped error logging during Kafka outages

- The Go logger has optional message templates (`ErrorT`, `WarnT`, `InfoT`,
  `DebugT`) whose placeholders are OpenTelemetry attribute keys, for example
  `Failed to send message: topic={messaging.destination.name}
  key={airgap.message.id} error={error.message}`. Repeats with the same
  template, severity and identity attributes are summarized every
  `AIRGAP_LOG_REPEAT_INTERVAL` (default 10 s) even when values such as the
  message key or retry count differ; the summary shows the latest values.
  Each distinct error text keeps its own count. OTLP output adds the
  parameters as attributes and `airgap.message.template`. See
  [Logging](docs/Logging.md#message-templates).
- Downstream no longer logs one ERROR per event that cannot be written while
  Kafka is down: a 60-second outage at 20 events/s gives 17 lines instead of
  about 700. Upstream consumer errors, Kafka startup retries and Kafka status
  changes are grouped the same way, and status texts from Sarama no longer
  include Sarama's timestamp.
- Upstream now reports its Kafka status as running again (INFO `Kafka status
  restored to running` and `kafka_status` in STATISTICS) as soon as a consumer
  session starts after an outage. Previously the error status could remain
  until the next rebalance.
- New requirement REQ-56 with Go unit tests and TC-44.

### Graceful reading of legacy gap records

- `create` and `gaps` now read gap-topic records in the JSON format written by
  dedup 0.1.10 and earlier (key `topic_partition:windowMin`). Previously every
  such record logged `Failed to parse gap message` at ERROR on every run and its
  gaps were dropped from the resend bundle. Topic, partition and window are
  taken from the JSON value and the gaps are now included.
- When a legacy and a binary record describe the same window, the binary record
  wins regardless of gap-topic partition or read order.
- Per-record parse failures are logged at DEBUG; each run logs at most one INFO
  summary of legacy records and one ERROR summary of unparseable records.
- New requirement REQ-53 with Go unit tests and TC-41, which builds the real
  dedup 0.1.10-SNAPSHOT, upgrades it in place to the current dedup and requires
  `create` to export both the legacy and the new gaps. Running TC-41 with
  `TC41_CREATE_REF=0.1.16-SNAPSHOT` reproduces the original failure.

### Bounded gap topic: tombstones for purged windows

- Dedup now writes a tombstone for a window's gap record when the window is
  purged from the detection range, with or without gaps. Previously every
  window left a record in the compacted gap topic forever, so the number of
  keys grew with the number of windows ever seen instead of staying at
  `partitions × MAX_WINDOWS`.
- **Behaviour change:** gaps in a purged window are no longer resendable,
  since late arrivals for it are not deduplicated anyway. Dedup logs a WARN
  with the number of missing offsets when it purges a window with gaps. Size
  `MAX_WINDOWS × WINDOW_SIZE` to cover the events per partition between a gap
  and the next resend bundle.
- After an in-place upgrade from dedup 0.1.10, purging a restored window also
  tombstones its legacy key. Legacy records of windows purged before the
  upgrade remain and can be removed with manual tombstones.
- `create` and `gaps` treat tombstones as deletions instead of parse errors; a
  binary tombstone also hides a legacy record for the same window.
- New requirement REQ-54 with Java and Go unit tests and TC-42; TC-41 now
  also checks the tombstones written after the upgrade.

## 0.1.16.1-SNAPSHOT

### Security dependency update

- Updated the transitive Go dependency `github.com/klauspost/compress` from
  v1.18.0 to v1.18.7 to address GHSA-259r-337f-4rfw (integer overflow and
  out-of-bounds memory access in S2 dictionary handling). The application does
  not use the affected S2 dictionary APIs.

## 0.1.16-SNAPSHOT

### Staged UDP performance benchmark (TC-16)

- `run-testcase.sh 16` now isolates generation, UDP transfer, deduplication and
  sequence verification. `TC-16-DS` and `TC-16-US` run the respective halves on
  two native Linux Docker hosts; DS starts only its Kafka cluster and receiver
  initially, while US pre-fills Kafka before starting the sender.
- The dedicated host-network stack uses the Linux host's static ARP/routes,
  retains timing/progress/log evidence, and fails on missing or duplicate
  events without imposing a machine-dependent throughput threshold.
- Verification requires LogGenerator 1.1-9+ and uses `from-beginning=true`
  after dedup has stopped. Fresh verifier groups prevent stale committed
  offsets from producing a false PASS on repeated verification.
- Added separate machine instructions in [the TC-16 guide](tests/env/TC-16.md)
  and deterministic orchestration/loss/duplicate regression tests. Batch
  testcase selections continue reporting TC-16 as manual/skipped.

### Downstream Kafka startup recovery

- Downstream now retries transient Kafka producer startup failures indefinitely
  at WARN level instead of exiting with FATAL when the local broker is not
  ready. `kafkaRetryInterval` / `AIRGAP_DOWNSTREAM_KAFKA_RETRY_INTERVAL` /
  `--kafkaRetryInterval` controls the delay after a failed attempt (positive
  milliseconds, default 5000). Identifiable configuration, TLS verification,
  and authentication/authorization failures still fail explicitly.
- SIGINT/SIGTERM cancels Kafka startup and exits cleanly, including while an
  attempt or retry delay is pending. The transport receiver starts only after
  Kafka connects; early UDP traffic is not buffered.
- Added retry/classification/configuration/cancellation unit tests and TC-40:
  start downstream before Kafka, require WARN retries and no FATAL, start Kafka
  and verify actual payload delivery with the same downstream process and no
  restart, then verify clean shutdown during a long retry wait.

### CI testcase reports

- The batch Docker testcase runner supports optional `--json PATH` and
  `--junit PATH` reports (individually or together), plus `--log-dir DIR` for
  retained logs. JSON records each selected case's status, process exit code,
  duration, and skip reason; JUnit exposes failures and manual skips in CI.
- TC-16 is explicitly manual in batch runs (`-1` / skipped). Batch exit codes are `0` with no failures
  (skips allowed), `1` for testcase failures, and `2` for usage/setup/report
  errors. Explicit nonexistent case selections are now rejected.
- Documented CI usage and report formats; the split-host TC-16 benchmark
  workflow is documented separately above.

### Bounded TCP reconnects and repeated-log summaries

- TCP connection attempts now respect `tcpRetryInterval` (default 1000 ms)
  across messages and concurrent sending threads, including TLS 1.3 connections
  rejected after the client initially completes its handshake. Misconfigured
  peers can no longer bypass the send retry delay through rapid reconnects.
- The shared Go application logger now combines repeated records, including
  interleaved repeats, into `Message repeated N times: <original text>`
  summaries. The package reads `AIRGAP_LOG_REPEAT_INTERVAL` at startup
  (milliseconds; default 10000; `0` disables suppression), without application
  configuration or call-site changes. The cache holds at most 1024 entries and
  expires idle entries. Counts flush on timer expiry, eviction, and log-file,
  format, or service-identity changes. Summaries preserve severity and
  participate in log integrity; fatal records and mandatory production warnings
  remain unsuppressed. Records with changing bodies/attributes and direct
  third-party text output are not combined. Counts still pending at process exit
  are not guaranteed a final summary.
- JSON repeat records retain the original event body, name, severity, and
  semantic attributes instead of replacing them with a summary event. The
  integer `airgap.repeat.count` attribute is present only when the represented
  occurrence count differs from one; timestamps and integrity stamps remain
  fresh. Text logs keep the human-readable repeat summary.
- Removed tracked Python bytecode under `tests/env/__pycache__/` and ignored
  that cache directory.
- Added TC-38, an isolated Docker end-to-end test with real upstream/downstream
  services: missing-client-certificate mTLS failures must respect the configured
  reconnect interval, repeated JSON events retain original semantics and carry
  integer repeat counts, interval `0` disables suppression, and supplying the
  client certificate restores authentication and payload delivery.
- Moved the standalone TC-29 and TC-37 helper programs into separate packages
  (`tests/env/lib/tc29integrity` and `tests/env/lib/tc37fixture`) so
  `go vet ./...` and `go test ./...` no longer fail on duplicate `main` and
  `fatalf` declarations.
- Fixed an intermittent `UDP_callback` failure in the pinned-TLS tests: probes
  are now sent from an unconnected UDP socket, so datagrams sent before the
  downstream binds are retried instead of failing with `connection refused`.
- Disabled repeated-log suppression in the pinned-TLS application test harness,
  which uses individual log records to synchronize reloads. Repeated SIGHUP
  completion messages can no longer be delayed beyond the test timeout.
- Fixed downstream pinned-TLS SIGHUP reloads rejecting commented properties
  such as `# privateKeyFiles=` as unknown configuration keys. Startup and reload
  now explicitly skip blank lines and full-line `#` comments, including indented
  comments; uncommented unknown keys remain rejected during reload.
- All application properties readers now share whitespace-delimited inline
  comment handling, including TLS validation and log-signing reloads. A `#`
  starts a comment at the beginning of a line or after a space/tab; embedded
  hashes such as `id=tcp#1` remain literal. Values containing a literal space/tab
  followed by `#` now require an environment or CLI override; quoting and
  backslash escaping are not introduced. Input-filter files are unchanged.
- Added TC-39, an isolated Docker regression for properties comments and
  pinned-TLS SIGHUP reloads in both roles, including literal embedded hashes,
  unknown-key rejection, and payload delivery on existing and new connections.

## 0.1.15-SNAPSHOT

### Stable Kafka subscriptions during slow UDP processing

- Every stamped log record now publishes `airgap.log.integrity.version=v1`, so
  a verifier reads the hash, chain and checkpoint rules from the record instead
  of knowing the format out of band. The value is the same one framed into the
  signed checkpoint statement, and is outside every hash input, so existing
  hashes and signatures stay valid and logs written before the attribute are
  still verified as Version 1.
- Fixed two bugs that made `tests/env/verify_signed_anchor.py` unusable on a
  real exported window: it probed the anchor-only `airgap.log.anchor` attribute
  on every record and aborted on the first ordinary record, and it wrote two
  zero bytes after the checkpoint domain where the signer writes one, so the
  checkpoint hash never matched. Both verifiers now reject a record declaring
  an unimplemented format version instead of reinterpreting it.
- Added `tests/env/verify_integrity_report.py`, an operator-facing verifier that
  retrieves tagged case events through Kibana with API-key or basic
  authentication, reports each event's declared format version, and checks
  every available body hash and chain. It groups continuity checks by
  run/segment, accepts declared chain restarts, accumulates malformed and
  unsupported events instead of stopping at the first one, and writes a compact
  terminal result plus an attachable full report when the query exceeds the
  detail limit. Kibana requests now require an exact `hits.total` and fail
  closed when `--size` truncates the matching case instead of issuing a green
  report over a partial result. Report endings say `Overall result: ✅` or
  `Overall result: ❌` instead of printing an unexplained bare icon. TC-36
  covers the Kibana request, result truncation, independent chains, restart
  handling, and tampering negative controls. Signed reports now verify
  Ed25519 checkpoints through an independently trusted registry or CA bundle,
  automatically fetch complete run/window evidence, and recursively verify
  old-key-signed certificate transitions. Each positive case has a
  matching negative control built by editing a message body: one edit leaves
  the recorded hash untouched so the body-hash layer catches it, and one
  recomputes the hash so only the chain value can still expose the edit.
- Added authenticated log-signing certificate rotation for the Go services.
  `SIGHUP` rereads changed signing paths atomically; a valid replacement is
  announced in a locally hashed STATUS document, force-anchored with the old
  key, then activated and sent downstream. Invalid candidates leave the old
  signer active. `scripts/configure-log-signing.py` installs either self-signed
  or CA-issued leaf/key paths atomically and can signal a live service. TC-37
  covers CA trust, automatic evidence acquisition, rotation delegation, and
  body/timestamp/severity/hash/signature negative controls. TC-37 now uses a real upstream process
  to produce and rotate the signed OTLP chain, indexes the preserved records
  into Elasticsearch 8.15.3, proves the tagged time-bounded selection directly
  with the verifier's JSON query wrapper, and performs automatic evidence and
  signature verification through Kibana 8.15.3. Separate real indices retain
  the body, timestamp, severity, hash, and signature negative controls; no mock Kibana responses or
  synthetic logger events remain in TC-37.
- Version 1 chain values now bind each record's original `timeUnixNano`,
  `severityNumber`, and `severityText` in addition to its sequence number and
  body hash. Timestamp or severity edits therefore invalidate the chain and
  any signed checkpoint covering it. The operator verifier now performs
  certificate parsing, PKIX CA-path validation, public-key extraction, and
  Ed25519 verification in-process through pinned `cryptography` and
  `pyOpenSSL` dependencies instead of forking OpenSSL. Certificate validity is
  evaluated at the protected event
  time: a certificate that was valid then but has since expired remains a
  successful historical verification and is reported with a non-failing 🧣
  warning and summary warning count.
- Published the normative Air-gap Log Integrity Profile for OpenTelemetry
  Version 1, including exact integer, UTF-8, framing, chain, and checkpoint
  encodings plus an explicit protected/unprotected field table. A deterministic
  public test vector exposes every chain and checkpoint input byte,
  intermediate digest, SPKI-derived key ID, and Ed25519 signature; both the Go
  producer and Python verifier must reproduce it byte-for-byte. The format now
  documents RFC 5848 as evaluated syslog-specific prior art, RFC 8785 as an
  intentionally rejected whole-envelope canonicalization, COSE Sign1 as a
  possible future versioned checkpoint container, and RFC 3161 as the external
  trusted-time layer for deployments that require it.
- `verify_integrity_report.py` now accepts `--eql` as an alternative to
  `--query`, so an operator can paste a saved Event Query Language search
  instead of rewriting it as a query-string expression. EQL queries go to
  `<index>/_eql/search` with `@timestamp` and `event.category` configured, and
  sequence results are rejected because every matching event must be verified
  individually. New `--date-from` and `--date-to` bounds work with both
  selection forms, so the date range no longer has to be embedded in the query
  text. Date bounds apply only to the case query: automatic evidence
  acquisition stays unbounded, so a signed window or certificate-rotation
  record outside the operator's range is still fetched and verified. TC-37
  proves the same case event, evidence, and signature through both a
  query-string selection and a real EQL query.
- Registered TC-36 in `tests/env/testcases/36.env`, so it runs through the
  standard `run-testcase.sh` and `run-testcases.sh` dispatchers instead of
  only working when its shell script is invoked directly.
- New `tests/env/verify_log_chain.py` verifies Version 1 body hashes and
  hash-chain links for an exported log without needing key material, and
  `docs/Logging.md` now walks through investigating a single Kibana event:
  identifying it, exporting its chain segment, saving it as JSON Lines, and
  running the verifier. The verifier reports its hard-coded Version 1 format
  and rejects records declaring a future schema instead of interpreting them
  with Version 1 rules. The documented anchor body was corrected to the
  constant `airgap log chain anchor`; the covered range lives in attributes,
  so hashing the previously documented body with a range appended produced a
  spurious mismatch.
- `verify_integrity_report.py` no longer aborts when signing-key trust cannot
  be resolved — for example when a certificate-rotation event has aged out to
  cold storage or been deleted before an investigation runs. The affected key
  stays untrusted, the affected windows fail their signature checks with the
  reason and the remediation (supply the key via `--trust-registry`, or trust
  the issuing CA via `--ca-file`), and every other event is still verified
  and reported. Ambiguous rotations and trust cycles degrade the same way.
  Evidence that cannot be authenticated is never reported as passed.
- Pinned TLS trust directories now ignore well-formed entries for the other
  endpoint role instead of rejecting the whole directory: upstream skips
  `"client"` entries and downstream skips `"server"` entries, so both sides
  can point `tcpTLSTrustedKeysDir` at one shared directory holding both
  roles. Role-less entries, malformed entries, fingerprint mismatches, and
  conflicting peer bindings still fail closed, and an ignored entry grants
  nothing: a peer whose only entry carries the other role is denied exactly
  as with an empty store. TC-27 now mounts one shared directory on both
  containers and adds negative phases proving that upstream with only client
  entries and downstream with only server entries reject the peer by its
  exact fingerprint while both services remain running.

- Fixed the stale gzip compression test after `protocol.DecompressGzip` gained
  its decompressed-size limit parameter. The test now uses downstream's
  production default of 256 MiB and verifies that payloads exceeding an
  explicit limit are rejected, so `go test ./...` compiles and runs
  `src/test` again.
- **New `kafkaMaxProcessingTimeMs`** configures Sarama's
  `Consumer.MaxProcessingTime` and defaults to 30 seconds. Upstream processes a
  Kafka record synchronously through rate limiting, memory admission,
  transformation and transport delivery; the former 100 ms Sarama default
  could therefore log `abandoned subscription ... because consuming was taking
  too long` and recreate a healthy partition subscription. This was local
  consumer backpressure, not a lost Kafka connection.
- TC-34 deliberately limits a UDP upstream to one event per second with a
  one-record Sarama channel. It verifies eight records arrive exactly once,
  consumer lag reaches zero, no subscription is abandoned, and neither
  upstream nor downstream restarts.
- Log rotation now closes the previously opened log descriptor when handling a
  reload, preventing deleted rotated logs from retaining disk space. Standard
  logger output, including Sarama client records, is switched to the new file
  before the old descriptor is released.
- TC-35 verifies repeated rotation and reload cycles leave no descriptor
  pointing to a rotated log and that post-reload application and Kafka client
  records use the new log file. Its negative control runs a build with the
  non-default `airgap_logrotate_leak` tag, which must still be detected as
  leaking.
- TC-34 and TC-35 now compose their common Kafka transfer topology from
  `docker-compose.kafka-transfer.yml` plus a testcase-specific override,
  reducing duplicated infrastructure while preserving isolated test behavior.
- The dedup build now produces one universal fat JAR with all dependency
  natives and 13 platform-specific JARs covering every RocksDB native
  platform. Each platform JAR contains only its matching RocksDB, zstd, Snappy
  and LZ4 libraries; unmapped RocksDB platforms or missing codec libraries
  fail the build. The AMD64 package uses the roughly 22.5 MB `linux-amd64`
  variant instead of the roughly 84 MB universal JAR and is now correctly
  marked AMD64 instead of `noarch`. The README describes how to choose between
  the universal and platform JARs, including the startup failure seen when the
  JAR does not match the host.

## 0.1.14-SNAPSHOT

### Upstream Large-Message Memory Safety

- Upstream now applies explicit Sarama bounds through `kafkaFetchDefaultBytes`,
  `kafkaMaxMessageBytes`, and `kafkaChannelBufferSize`. The defaults preserve
  Sarama's 1 MiB fetch target and 100 MiB response ceiling while reducing the
  buffered-record count from 256 to 4.
- Memory-pressure backpressure resolves the process's cgroup v2 or v1 path,
  including systemd service subgroups, and pauses before admitting another
  Kafka record at `memoryHighWatermarkPercent`. Consumption resumes only at
  `memoryLowWatermarkPercent`, providing hysteresis.
- `memoryLimitBytes` can lower the detected ceiling, and
  `goMemoryLimitPercent` applies a corresponding Go soft heap limit. The
  systemd/cgroup limit remains the hard process boundary.
- TC-30 runs upstream with a 192 MiB Docker cgroup, queues twelve 4 MiB Kafka
  records under deterministic memory pressure, and verifies throttle/resume,
  zero consumer lag, complete TCP transfer, zero restarts, and no OOM kill.

### Airgap Lost Event (ALE) Guard

- **New `maxEventBytes`** sets the largest Kafka record upstream forwards.
  Records above it are replaced by an `AIRGAP LOST EVENT: Event <topic>
  <partition>:<offset> couldn't be delivered due to <reason>` payload carrying
  the original message id, so downstream keeps a continuous offset sequence and
  the gap detector does not pull the event into resend bundles. `0` (default)
  disables the ceiling.
- **New `lostEventGuard`** (default `true`) controls whether the guard is sent.
  Setting it to `false` restores the previous discard behaviour.
- **New `airgapLostEventMessage`** renders the guard payload. Keep the
  `AIRGAP LOST EVENT` marker: it is what downstream and operators search for.
- **New `airgapLostEventMessageFormat`** selects `text` (default) or `json`.
  JSON templates are validated at startup and re-serialized after placeholder
  substitution, so quotes, backslashes and control characters in configuration
  values or error text cannot corrupt the delivered JSON. The README includes
  an OTLP-shaped JSON LogRecord example.
- **Lost-event retention** now deletes files older than
  `lostEventDirectoryDeleteAfterDays` (default 60), compresses non-zip files
  older than `lostEventDirectoryCompressAfterDays` (default 7), and evicts the
  oldest remaining files only when the next payload does not fit. Deletion
  runs first and archives preserve the source mtime, so compression cannot
  restart the deletion clock.
- **New `lostMessageTruncatedMessage`** and
  `lostMessageTruncatedMessageFormat` configure the alarm emitted whenever Go
  removes a retained content file. It is logged with
  `eventName=message.lost.truncated` and sent as `TYPE_STATUS`/`STATUS`, causing
  downstream to store it in `internalTopic`. Text and escaping-safe JSON
  examples are documented. TC-33 covers deletion, compression, age
  preservation, a fresh-file negative case, JSON escaping, internal-topic
  routing, and transfer-topic isolation.
- **New `lostEventDirectory`** (default `/airgap/lost_events/`) writes the
  original payload of each lost event to disk for later inspection. A failed
  write never prevents the guard from being delivered, and an empty value makes
  the guard say so instead of pointing at a directory.
- Encryption failures now also produce a guard instead of formatting a nil
  ciphertext, so an unencryptable record can neither leave as cleartext nor
  disappear silently.
- Every lost event is reported through the configurable `lostEvent` event,
  always carries `eventName=message.lost`, and is counted as `lost_events` /
  `total_lost_events` in the statistics record.
- TC-31 is the negative control for TC-30: it runs the same stack with
  deliberately permissive memory settings and asserts that upstream is actually
  OOM-killed, proving the TC-30 bounds are what prevent the crash.

### Configurable Airgap Events

- Events an operator may need to act on are now configured with a single
  property carrying both the severity and the text, for example
  `memoryHighWatermarkLog=WARN:Upstream {upstreamId} entering high memory
  watermark.` The value is either `NONE`, which turns the event off completely,
  or `LEVEL:message`, where the level is the text before the first colon. A
  value whose prefix is not a level is used as the message in its entirety at
  the event's default level, so a message may contain colons without being
  quoted, and upstream warns at startup when a prefix looks like a misspelled
  level.
- **New `memoryHighWatermarkLog`** and **`memoryLowWatermarkLog`** replace the
  previously fixed memory-throttle messages. The resume event defaults to
  `NONE`: the pause is the event worth alerting on. Both may use
  `{memoryCurrentBytes}`, `{memoryUsedLimitBytes}`, `{memoryUsedPercent}` and
  `{memorySource}`.
- **New `lostEvent`** (default `INFO:...`) is the log record written when an
  event is lost, separate from the `airgapLostEventMessage` payload delivered
  downstream.
- Every configuration property is available as a `{placeholder}` in every
  message. Placeholder names are matched ignoring case and underscores, so
  `{lostEventDirectory}` and `{lost_event_directory}` are the same placeholder
  whichever notation the configuration file uses. Unknown placeholders are left
  exactly as written, so a typo is visible instead of rendering an empty field.
- The four settings that hold something other than a configured value resolve
  to a description of their state: `{key}` and `{newkey}` render as
  `(redacted)` or `(none)`, `{publicKey}` as its SHA-256 fingerprint,
  `{filter}` and `{inputFilter}` as `(set)` or `(none)`, and `{translations}`
  as the `from=to` pairs in force. Symmetric key material is never rendered,
  because a message is written to the log and, for a lost event, delivered
  downstream.
- A unit test fails if a configuration property is added without being made
  available to templates. There is no exclusion list, so the placeholder set
  cannot fall behind the configuration.
- The OTel attributes of every event are unchanged regardless of the configured
  text, so machine-readable processing does not depend on the wording.
- All of the new properties can be overridden with environment variables and
  command-line arguments in the usual way, for instance
  `AIRGAP_UPSTREAM_MEMORY_HIGH_WATERMARK_LOG` or `--lostEvent=NONE`.

### OpenTelemetry Log Output and Log Integrity

- **New `logFormat` option** for all Go binaries. `logFormat=otel` writes OpenTelemetry Logs as OTLP/JSON, one record per line, in the same shape as the OpenTelemetry Collector file exporter, so a Collector `filelog` receiver can read it without a custom parser. `logFormat=text` remains the default and is unchanged. `service.name` is derived from the binary name and `service.instance.id` from the `id` option, falling back to the hostname.
- Dedup packages include an optional `/etc/airgap/log4j2-otel.xml` layout producing the same OTLP/JSON envelope. The existing `/etc/airgap/log4j2.xml` PatternLayout remains the default.
- **New `hash` option** hashes the payload of every log record and records the digest as the `airgap.log.hash` attribute. Supported algorithms are `SHA256`, `SHA384`, `SHA512`, `SHA3-256`, `SHA3-384` and `SHA3-512`, with `none` as the default. Only the record body is hashed, not the timestamp or severity, so that a Collector rewriting metadata does not invalidate the digest.
- **New `hash-chain` option** binds each record to its predecessor and writes an anchor record every N records. Because an anchor is itself hashed and chained, it transitively commits to every record in its window, which means the forthcoming signing support only has to sign anchors rather than every record. Attribute names for signatures are reserved but not yet emitted.
- Sequence numbers are unique and monotonic for the lifetime of a process. When the chain is configured after startup, the first chained record carries `airgap.log.chain.restart`, so a verifier can distinguish a declared restart from records having been removed.
- All three options can also be set through the usual environment variables, for example `AIRGAP_UPSTREAM_LOG_FORMAT`, `AIRGAP_UPSTREAM_LOG_HASH` and `AIRGAP_UPSTREAM_LOG_HASH_CHAIN`.
- Known limitations: records written before the configuration file is read are not stamped, and direct writes to the exposed `StdLogger` writer bypass the chain. Sarama is routed through the application logger in OTel mode. These details are documented in [Logging.md](docs/Logging.md), together with the chain formula and a standalone verification script.
- Routing every log method through a single formatting path made them recognisable printf wrappers to `go vet`, which surfaced twelve pre-existing format-string defects in `upstream`, `downstream`, `resend`, `protocol` and `kafka`, such as `%i` verbs, missing verbs and arguments passed to a format string with no placeholder. All twelve are fixed; they previously produced mangled log output.

### Dedup Restart Safety

- Dedup no longer exits while Kafka Streams is legitimately rebalancing or restoring local state. `FAIL_FAST_STARTUP_TIMEOUT_MS` now controls periodic startup diagnostics instead of imposing a fatal startup deadline.
- Temporary Kafka and DNS outages are reported as degraded connectivity while Kafka Streams reconnects in-process. Terminal Streams errors and fatal uncaught exceptions still exit non-zero for supervisor recovery.
- `INSTANCE_ID` now supplies Kafka's static `group.instance.id` unless `KAFKA_GROUP_INSTANCE_ID` is explicitly configured, reducing session-timeout delays when a service instance restarts.
- The packaged dedup unit orders itself after `confluent-kafka.service` and limits repeated failed starts to five attempts in five minutes, preventing unbounded restart loops without imposing a maximum state-restore duration.
- The connectivity probe no longer blocks its monitor thread on a stalled admin client, so an outage is reported within the configured `FAIL_FAST_CHECK_TIMEOUT_MS` rather than after the Kafka admin client defaults expire.
- TC-9 now includes an isolated Docker restart-safety check that stops and restarts Kafka under a running dedup instance, then restarts dedup itself, and verifies that it reports degraded connectivity, recovers in-process without restarting, reaches `RUNNING` again, and never logs a fail-fast termination.

### Systemd Reload Support

- Added `ExecReload=/bin/kill -HUP $MAINPID` to the upstream and downstream service templates. `systemctl reload airgap-upstream@<instance>.service` and `systemctl reload airgap-downstream@<instance>.service` now send SIGHUP to reopen log files and run the existing TLS reload handling without restarting.
- Run `systemctl daemon-reload` after installing updated units. Custom-named service templates need the same `ExecReload` directive or a drop-in. Reload completion confirms signal delivery, not completion of the application's asynchronous reload; check application logs for its outcome.
- TC-8 now includes an isolated systemd Docker check that runs `systemctl reload` for both packaged service templates, verifies unchanged process IDs and reload-completion logs, and checks that new logs grow while rotated logs stop growing.

## 0.1.13-SNAPSHOT

### Pinned Public-Key TLS

- **New `tcpTLSAuthMode=pinned`** for upstream/downstream TCP transport: mutual authentication by exact SHA-256 public-key fingerprints, without a certificate authority. Pinned mode requires ECDSA P-256 identities and TLS 1.3; existing CA-based TLS remains the default.
- **JSON trust directories**: `tcpTLSTrustedKeysDir` loads public-key entries for trusted servers on upstream and trusted clients on downstream. Entries contain a peer name, role, public key, and matching fingerprint. Multiple entries for the same peer support overlapping old/new keys.
- **Strict trust-store validation**: Rejects malformed entries, unknown JSON fields, incorrect roles, fingerprint mismatches, conflicting peer assignments, symlinks, and unsafe permissions. Hidden and `*.tmp` files are ignored for staging. An empty valid store denies every peer.
- **Standalone identity generation**: `--generate-tls-key` creates one local `.key`, `.crt`, `.pub`, and `.fingerprint` set and exits without starting the service or interrupting an already-running instance. Repeated commands automatically continue numbering without overwriting existing files.
- **Generated JSON provisioning**: Optional `--json-file-dir` exports a ready-to-install public trust entry for the opposite endpoint. Exchange only the JSON through trusted provisioning; keep the private key and local certificate on the originating machine. The earlier `--generate-tls-keysets=N` option is replaced by one-keyset-per-invocation generation.
- **Safe SIGHUP reloads**: Reload local identity and trust-store paths without restarting. Invalid candidates retain the last valid configuration. Removing a pin and successfully reloading revokes it and disconnects sessions using that key.
- **Optional acknowledged client rotation**: Upstream `tcpTLSRotationEnabled` requests confirmation before switching identities. Downstream `tcpTLSAutomaticRotation` explicitly permits installation of new client pins under an authenticated peer identity. Both default to false; acknowledgments follow durable public-key/replay-state persistence, with old-identity recovery for retryable interruptions.
- **Optional idle-pin aging**: `tcpTLSPinIdleSeconds` temporarily deactivates unused overlapping pins in memory while preserving connected keys and the last-used key per peer. Disabled by default; it does not delete trust files or replace explicit revocation.

**Operational notes:** Generated JSON entries have distinct peer names; for manual rotation, set the replacement entry's `peer` to the existing identity before provisioning. Trust the new key on the opposite endpoint before switching the local identity, and retire the old pin after verifying the replacement connection. Certificate names, issuers, and validity dates do not authorize pinned keys or expire their trust. Automatic rotation is not independent recovery from an old-key compromise. Expiry, measured performance acceptance, and the exhaustive fault/concurrency matrix remain pending.

See [Encryption](docs/Encryption.md) for setup, JSON exchange, and manual rotation, and [Pinned rotation](docs/PinnedRotation.md) for protocol and recovery details.

### Production Configuration Warnings

- **Startup and shutdown warnings** in upstream, downstream, create, resend, and the Java deduplication application highlight production-risk settings, including verbose logging, unencrypted connections, disabled statistics, synthetic/discard targets, and constrained buffers where applicable.
- Warnings use the `[PRODUCTION-CONFIG]` marker and remain visible independently of the configured logging threshold. They report risks without changing the selected configuration.
- Added warning and shutdown-order coverage, including TCP shutdown tests.

### Test Environment and Coverage

- **Freestanding Docker test environment** with configurable base images, mounted application builds, Kafka TLS fixtures, and automated testcase/chain runners.
- **TC-27 pinned TLS Docker smoke test** generates JSON entries with the real `--json-file-dir` option and installs them unchanged into the opposite endpoint's trust directory. It checks exact peer/fingerprint authentication, TLS 1.3, application delivery, rejection of untrusted client/server identities, and recovery.
- Added Go unit, TLS integration, and subprocess tests for generation, trust validation, reload/revocation, acknowledged rotation/recovery, idle-pin aging, and functional authentication with 2,000 distinct pins. Functional capacity coverage is not a measured performance guarantee.
- Expanded [testcase documentation](tests/docs/TESTCASES.md) and [test environment instructions](tests/env/README.md).

### Dependency and Build Updates

- Updated the Go toolchain requirement to `go1.25.12` and refreshed Go dependencies.
- Updated Java logging dependencies to Log4j `2.25.5`, with aligned Jackson dependencies.
- Added a tracked fallback Go version file so dependency tooling can resolve the module before running `make`; builds still regenerate the application version.
- Updated the Java application version to `0.1.13-SNAPSHOT`.

## 0.1.12-SNAPSHOT

### Packet Loss Monitoring and VMware Optimization

#### SO_RXQ_OVFL Socket Queue Overflow Monitoring (Downstream)

- **New `enableRxqOvfl` configuration parameter** (Linux only): Enables tracking of kernel socket buffer drops via the `SO_RXQ_OVFL` socket option. When enabled, downstream statistics include `SO_RXQ_OVFL` (interval drops) and `SO_RXQ_OVFL_TOTAL` (cumulative) counters.
- Requires `ReadMsgUDP` with ancillary data parsing (40-byte out-of-band buffer) to extract drop counts from the kernel.
- Configurable via property file (`enableRxqOvfl=true`), environment variable (`AIRGAP_DOWNSTREAM_ENABLE_RXQ_OVFL=true`), or CLI flag (`--enableRxqOvfl=true`).
- **Important limitation**: `SO_RXQ_OVFL` only measures drops between kernel UDP stack and socket buffer. It does **not** capture NIC drops, kernel backlog drops, or hypervisor-level packet loss in virtual environments. See `docs/Monitoring.md` for multi-layer monitoring strategy.

#### Message-Level Tracking (Upstream)

- **New atomic counters**: `messages_sent`, `messages_dropped`, `total_messages_sent`, `total_messages_dropped` now distinguish Kafka messages from UDP fragments (one large message may produce multiple fragments).
- **Fixed critical mutex bug**: Added missing `Lock()` before `Unlock()` in transport success path that caused "sync: unlock of unlocked mutex" panic, preventing statistics logging.
- Enables accurate end-to-end message loss calculation: compare upstream `total_messages_sent` with downstream `total_received` to measure air-gap delivery rate.
- Statistics output format unchanged; new fields added to JSON logs when `logStatistics` is enabled.

#### UDP Broadcast Optimization for Virtual Environments

- **Documented existing broadcast support**: Confirmed `targetIP=255.255.255.255` (global broadcast) works with automatic `SO_BROADCAST` socket option setting (implemented in 0.1.11). Broadcast support was already present but undocumented.
- **New optimized configuration files**:
  - `config/upstream-broadcast-vm.properties`: Conservative settings for VM environments (EPS=3000, compression enabled at 1KB threshold, statistics logging)
  - `config/downstream-broadcast-vm.properties`: Tuned buffers for high-throughput broadcast reception:
    - `rcvBufSize=16777216` (16MB, up from 4MB default)
    - `numReceivers=20` (up from 10 default)
    - `channelBufferSize=32768` (up from 16384)
    - `readBufferMultiplier=32` (up from 16)
    - Includes system tuning commands (`sysctl` for 32MB max buffer)
    - Includes firewall DNAT configuration to avoid duplication with multiple receivers
- **Realistic expectations documented**: In constrained VM environments with UDP broadcast, expect 5-10% packet loss even with optimizations. The deduplication and gap-based resend architecture is designed to handle this.

#### Comprehensive VMware and Virtualization Documentation

- **New `docs/Monitoring.md` section** (lines 307-541): "Special Case: VMware and Hypervisor Packet Loss"
  - Explains why `SO_RXQ_OVFL=0` doesn't mean "no drops" in virtual environments
  - Step-by-step diagnostic process for identifying hypervisor vs application drops
  - VMware detection checklist (`hostnamectl`, `lspci`, `/mnt/hgfs/` mount points)
  - Visual diagram showing invisible hypervisor packet drop layer
  - Six ranked solutions: reduce EPS, VMXNET3 driver, tune vNIC, pin CPU resources, bare metal, accept and monitor
  - VMware-specific monitoring strategy (what NOT to trust vs what to monitor)
- **Multi-layer monitoring strategy** documented in `docs/Monitoring.md`:
  1. End-to-End: Compare upstream sent vs downstream received (ultimate truth)
  2. Application: Message/fragment counters, SO_RXQ_OVFL
  3. NIC: `ip -s link`, `ethtool -S` counters
  4. Kernel: `netstat -s`, `/proc/net/snmp`
  5. VM-Specific: Hypervisor metrics (invisible to guest OS)
- **New FAQ entry**: "UDP broadcast is dropping packets in VMware/virtual environments - what can I do?" (`docs/FAQ.md`)
  - 10 optimization strategies beyond lowering EPS:
    1. Enable compression (50-80% bandwidth reduction)
    2. Increase downstream receive buffers (OS and application-level)
    3. Increase receiver threads (better CPU utilization)
    4. Enable SO_RXQ_OVFL monitoring (diagnostic)
    5. Use better virtual NIC drivers (VMXNET3 vs E1000)
    6. Pin VMs to dedicated CPU cores (avoid contention)
    7. Increase VM NIC queue depth (ESXi advanced)
    8. DSCP/TOS QoS marking (not yet implemented)
    9. Switch to TCP (alternative if broadcast drops unacceptable)
    10. Deploy redundant upstreams (high availability)
  - Recommended configuration for broadcast in VMs
  - Expected results and success criteria
  - Monitoring commands and verification steps
  - Links to `docs/Monitoring.md` for detailed drop analysis

#### VMware Drop Detection Tooling

- **New script**: `tools/dev/vmware-drop-detector.sh`
  - Automated diagnosis of hypervisor vs application packet drops
  - Parses upstream and downstream JSON logs for total message comparison
  - Calculates loss rate and compares with `SO_RXQ_OVFL_TOTAL`
  - If `SO_RXQ_OVFL=0` but packets missing → diagnoses as hypervisor drops
  - Provides actionable solutions based on diagnosis type
  - Requires `jq` for JSON parsing

### Documentation Enhancements

- **README.md**:
  - Added `enableRxqOvfl` parameter documentation with VMware warning (line 501)
  - Expanded UDP Broadcast section (lines 588-633) with configuration instructions, macOS loopback behavior note, and broadcast duplication solution with firewall DNAT examples
  - Added `nic` parameter requirement when using `targetIP=255.255.255.255`
- **docs/Monitoring.md**:
  - New "Understanding Packet Drops and Loss Detection" section with packet path diagram
  - "Where Packets Can Be Dropped" taxonomy (5 layers)
  - Interpreting combined metrics with diagnostic scenarios
  - Complete VMware troubleshooting guide (307+ lines)
- **docs/FAQ.md**:
  - New comprehensive FAQ on UDP broadcast packet loss in VMs (240+ lines)
  - Link to Monitoring.md from SO_RXQ_OVFL monitoring section

### TLS Enhancements

- **PKCS#8 encrypted private key support**: Full implementation of PKCS#8 EncryptedPrivateKeyInfo decryption (previously commented out/unsupported). Supports modern OpenSSL 3.x key formats generated with `openssl genrsa -aes256` or `openssl genpkey -algorithm RSA -aes256`.
- **PBES2 with PBKDF2**: Supports PBES2 (Password-Based Encryption Scheme 2) with PBKDF2 key derivation using multiple hash algorithms:
  - HMAC-SHA1 (legacy compatibility)
  - HMAC-SHA-256 (recommended)
  - HMAC-SHA-384
  - HMAC-SHA-512
- **AES encryption support**: AES-128-CBC, AES-192-CBC, and AES-256-CBC cipher modes
- **Exported TLS certificate loader**: New `LoadTLSCertificate()` function in `src/kafka/getkafka.go` allows non-Kafka components (e.g., TCP transport) to reuse the same key-decryption logic without duplicating PKCS#8 parsing code
- **Better error messages**: Clear diagnostics for wrong password ("invalid PKCS#7 padding") and unsupported key formats
- Both legacy PEM (`Proc-Type: 4,ENCRYPTED`) and modern PKCS#8 (`ENCRYPTED PRIVATE KEY`) formats are now supported

### Test Fixes

- **Fixed `src/create/create_test.go`** for binary format migration:
  - Replaced `buildGapMessage()` helper (JSON-based) with `buildGapWindow()` (struct-based)
  - Changed test data types from `map[string]json.RawMessage` to `map[string]parsedWindow`
  - Fixed gap array types from `[][]float64` to `[][]int64`
  - All 5 test cases now passing

### Code Quality

- **CodeQL alert for `InsecureSkipVerify`**: Alert #34/35 persists despite suppression attempts. `InsecureSkipVerify: true` is required for connecting by IP address and through load balancers (Go's default hostname verification would fail). The `VerifyConnection` callback performs manual certificate chain validation and CN regex matching. **Recommendation**: Dismiss alert in GitHub UI with justification, as inline CodeQL suppressions are not reliably recognized.
- **CodeQL alerts for integer conversions**: Removed suppression comments in favor of inline safety comments (alerts #29-#33). All conversions have explicit bounds checks immediately before conversion. The checks use fatal errors on overflow, ensuring safe conversion to smaller types (uint16, int32). CodeQL's pattern matching may not recognize these checks; if alerts persist, dismiss in GitHub UI with reference to the bounds validation code.

### Internal Changes

- Added atomic operation imports (`sync/atomic`) to `src/udp/receiver.go` and `src/upstream/upstream.go`
- Extended `TransportReceiver` interface in `src/downstream/interfaces.go` to accept `enableRxqOvfl` parameter
- Socket option constant: `SO_RXQ_OVFL = 40` defined in `src/udp/receiver.go`
- Configuration parsing extended across 20+ locations in `src/downstream/configuration.go` for `enableRxqOvfl`
- Statistics logger updates in `src/downstream/downstream.go` for conditional SO_RXQ_OVFL output

## 0.1.11-SNAPSHOT

### Upstream / Resend — NIC binding for broadcast sends

- **Fix: `nic` setting not honoured when `targetIP=255.255.255.255`**: Previously, the UDP sender socket was created with a plain `net.Dial` call, ignoring the configured `nic`. The OS would pick the outgoing interface freely, and the socket lacked `SO_BROADCAST`, causing sends to the limited-broadcast address to fail silently or go out the wrong interface.
- The new `NewUDPConnWithNIC` helper in `src/udp/sender.go` sets `SO_BROADCAST` when the target is `255.255.255.255`, and binds the socket to the IPv4 address of the named NIC when `nic` is set. Both upstream and resend pass `config.nic` through their `NewUDPAdapter` constructors.
- **No downstream change required**: downstream `targetIP=0.0.0.0` is correct for receiving broadcast; the `nic` field on downstream continues to serve only MTU auto-detection.

### Security Hardening — Downstream Listening Port

Four denial-of-service vulnerabilities on the downstream listening port have been fixed. All mitigations are on by default with safe values and can be tuned via configuration.

- **Fragment cache memory exhaustion (OOM)**: An attacker could flood the port with UDP/TCP packets bearing unique message IDs and `nrMessages=65535`, filling the fragment-reassembly cache indefinitely. The cache now enforces a configurable entry cap (`maxCacheEntries`, default 100 000). Fragments arriving when the cache is full are dropped with a warning rather than accepted. The limit is exposed as exported constants `DefaultMaxCacheEntries` / `DefaultMaxNrMessages` in the `protocol` package so the value is accessible without magic numbers.
- **Oversized nrMessages field**: Packets claiming an implausibly large fragment count (`nrMessages` > `maxNrMessages`, default 4 096) are now rejected at parse time before any cache memory is allocated. Legitimate fragmentation at MTU 1500 tops out at ~730 parts for a 1 MiB payload.
- **TCP goroutine exhaustion**: Without a connection cap, an attacker opening thousands of idle TCP connections could exhaust goroutine stacks and memory. A new `maxTCPConnections` limit (default 256) closes connections that exceed the cap immediately, with a warning log.
- **KEY_EXCHANGE CPU exhaustion via RSA flooding**: Any sender could submit `TYPE_KEY_EXCHANGE` packets to trigger `rsa.DecryptOAEP` against every loaded private key. A configurable rate limit (`keyExchangeMinIntervalSecs`, default 1 s) silently drops duplicate key-exchange requests that arrive before the interval expires. Legitimate key rotation runs every hundreds of seconds and is unaffected.

All four limits are configurable via `.properties` file and environment variable overrides — see README.md for the full parameter table and guidance on when to change the defaults.

### Security Hardening — Dependency and Toolchain Upgrades

- **Go toolchain upgraded** from `go1.24.7` to `go1.24.13`, resolving 14 actively reachable stdlib CVEs (including TLS DoS, ASN.1 memory exhaustion, PEM quadratic blowup, and x509 panic).
- **`jackson-databind` upgraded** from `2.15.1` (May 2023) to `2.18.3` in the Java deduplication module.

### Security Hardening — Sensitive Value Masking in Logs

- `keyPasswordFile` was logged as a literal file path in the startup configuration dump for the `resend`, `create`, and `downstream` applications. It is now masked as `[set]`, consistent with how `upstream` already handled it.

### Documentation and README

- Added a "DEBUG Logging Caveat" section to `docs/InputFilter.md`: when `logLevel=DEBUG` is active, up to 80 bytes of raw Kafka payload and the full message key are logged **before** the input filter runs, bypassing content suppression.
- Added four new rows to the downstream parameter table in `README.md` documenting `maxCacheEntries`, `maxNrMessages`, `maxTCPConnections`, and `keyExchangeMinIntervalSecs`.
- Added a "Listening Port Security" section to `README.md` explaining the threat model and guidance on when to raise each limit above its default.

## 0.1.10-SNAPSHOT

### Input Filtering — Empty-Payload Behaviour

- **No more false gaps from filtered events**: Previously, events matched by `inputFilterRules` were dropped entirely before transmission. This caused the downstream gap-detector to report them as missing and trigger unnecessary resend cycles. Filtered events are now sent across the diode with an **empty payload** instead of being dropped, so every sequence ID reaches the downstream and no gap is recorded.
- **Deduplication discards zero-length events**: `PartitionDedupApp` now checks the payload length before forwarding to the clean topic. Events with an empty payload are silently discarded, so they never appear in downstream Kafka — the effect is identical to the old drop behaviour from a consumer perspective, but without the side-effect of generating gaps.
- **Resend honours `inputFilterRules`**: The `resend` application now supports the same `inputFilterRules`, `inputFilterDefaultAction`, and `inputFilterTimeout` configuration options as upstream. Matched events are sent with empty payload using the same logic, keeping resend consistent with normal upstream operation. Environment variable overrides: `AIRGAP_RESEND_INPUT_FILTER_RULES`, `AIRGAP_RESEND_INPUT_FILTER_DEFAULT_ACTION`, `AIRGAP_RESEND_INPUT_FILTER_TIMEOUT`.

### Documentation Updates

- Updated `docs/InputFilter.md` to describe the empty-payload behaviour, corrected statistics field descriptions and troubleshooting log message references, and added `resend` environment variable examples.
- Updated `README.md` upstream configuration table to reflect the empty-payload + dedup-discard design.
- Updated `docs/Resend.md` parameter list to include the three new `inputFilter*` options.

## 0.1.9-SNAPSHOT

### TCP Transport Reliability

- **Configurable TCP retry behaviour**: When `transport=tcp`, upstream now retries failed sends with three new config parameters:
  - `tcpRetryInterval` (`AIRGAP_UPSTREAM_TCP_RETRY_INTERVAL`, default `1000` ms) — pause between retry attempts
  - `tcpRetryTimes` (`AIRGAP_UPSTREAM_TCP_RETRY_TIMES`, default `0`) — maximum retries; `0` means infinite (never give up)
  - `tcpRetryErrorLevel` (`AIRGAP_UPSTREAM_TCP_RETRY_ERROR_LEVEL`, default `WARN`) — log level for per-attempt retry messages (`DEBUG`/`INFO`/`WARN`/`ERROR`)
  - With the default infinite-retry setting, upstream retries detected send failures until the downstream comes back, fixing a bug where restarting the downstream caused the upstream to stop sending permanently. A successful TCP write does not itself guarantee downstream delivery.
  - UDP retry behaviour is unchanged (30 × 100 ms, then Kafka reprocessing)

### Deduplication (Java Streams)

- **Fail-fast startup with retry backoff**: Deduplication app now validates Kafka connectivity at startup and fails fast with clear error messages; retries with exponential backoff and jitter instead of entering a broken state
- **Fixed restart loop**: Resolved a bug where the deduplication app could get stuck in an infinite restart loop under certain error conditions
- **Password leak fix**: Fixed a bug where the Kafka password was exposed in log output (#11, contributed by Tobias Wennberg)
- **Improved logging**: More detailed event-level logging in `PartitionDedupApp` and `GapDetector`; tuned log levels for individual events to reduce noise at INFO level

### Upstream / Downstream

- **Decompression size limit**: New `maxDecompressedSize` config option for downstream to cap the maximum size of a decompressed message, protecting against decompression bombs. Defaults to no limit
- **Fix downstream assembly panic** (#10): Resolved a panic that could occur during message reassembly when fragments arrived in unexpected order or were corrupted; replaced with graceful error handling
- **UDP broadcast duplication remedy**: Documented and added configuration guidance for handling duplicate messages that arise from UDP broadcast environments

### Resend

- **Fixed TLS for resend app**: Resolved a bug that prevented the resend application from using TLS when connecting to Kafka; added `certFile`, `keyFile`, `caFile`, and `keyPasswordFile` support matching upstream/downstream configuration
- **TLS integration tests**: Added `resend_tls_test.go` with test coverage for TLS-authenticated Kafka connections in resend

### Partition Merging

- **Merge multiple topics into one**: New `partitionStartValue` feature (upstream) allows merging events from several source clusters/topics into a single downstream topic by offsetting partition numbers. Full test case (testcase 21) with two upstream sources, one downstream, one deduplicator and full resend support
- **Load balancing filter utility**: New `utils/loadbalance.py` script to calculate the correct `deliverFilter` values for a given number of upstream instances and partitions

### Internal / Testing

- **Compression integration tests**: Added `src/test/compression_test.go`
- **Test configs for testcase 21**: Complete set of properties/env files covering all components in the partition-merge scenario
- **Kafka TLS helper**: Extracted reusable TLS config setup in `src/kafka/getkafka.go` for use by resend and other clients
- **Documentation**: Updated README, Deduplication.md, FAQ.md, Redundancy and Load Balancing.md, Resend.md, and Transport Configuration.md with new features and troubleshooting guidance

## 0.1.8-SNAPSHOT

### Transport Layer Improvements

- **New TCP Transport Support**: Added TCP as an alternative to UDP for more reliable delivery over unstable networks
  - Configure with `transport=tcp` in upstream and downstream config files
  - Environment variable overrides: `AIRGAP_UPSTREAM_TRANSPORT`, `AIRGAP_DOWNSTREAM_TRANSPORT`
  - Automatic connection health checking with 1ms read deadline test
  - Automatic reconnection on connection loss
  - Lazy connection initialization - upstream doesn't fail on startup if downstream is unavailable
  - See [Transport Configuration.md](docs/Transport%20Configuration.md) for detailed TCP vs UDP comparison

- **Enhanced Message Delivery Reliability**:
  - Automatic retry logic: 30 attempts with fixed 100ms intervals (3+ seconds total) for transient failures
  - Messages not marked as consumed in Kafka if send fails - automatic reprocessing when receiver comes back up
  - Prevents message loss due to temporary network issues
  - Only marks Kafka message consumed on successful delivery
  - UDP: Transient failures log at WARN level to indicate delivery uncertainty
  - TCP: Automatic reconnection handling with detailed error reporting

- **Transport Status Monitoring**:
  - New `transport_status` field in periodic statistics showing transport health ("running" or error message)
  - Status change logging: ERROR level when status changes to error, INFO level when restored
  - Transport errors tracked and reported in structured statistics instead of separate log spam
  - Useful for monitoring and alerting on transport issues
  - UDP and TCP use same monitoring interface

### Kafka Connection Monitoring

- **Kafka Status Tracking**: New `kafka_status` field in statistics for both upstream and downstream
  - Monitors Kafka cluster availability and broker connectivity
  - Upstream: Custom Sarama logger captures metadata errors (leaderless partitions, connection refused, etc.)
  - Downstream: Kafka producer error monitoring via callback mechanism
  - Status changes logged at appropriate levels (ERROR for failures, INFO for recovery)
  - Both consumer and producer errors reported via unified callback system
  - Helps identify cluster issues early before message loss occurs

- **Error Handling Improvements**:
  - Kafka consumer no longer panics on connection errors - retries with 5-second backoff instead
  - Producer errors monitored and reported to status system
  - Error messages include context (attempt number, error details) for debugging
  - Health check goroutines with 10-second periodic validation

### Content-Based Filtering

- **New Input Filtering feature**: Content-based filtering of events at upstream before transmission
  - Filter events using regex patterns with allow/deny rules
  - Configure with `inputFilterRules`, `inputFilterDefaultAction`, `inputFilterTimeout` parameters
  - Environment variable overrides: `AIRGAP_UPSTREAM_INPUT_FILTER_*`
  - Useful for security (high-severity events only), privacy (block PII), compliance, and performance
  - First-match-wins rule evaluation with configurable default action (allow/deny)
  - Protection against ReDoS attacks with configurable regex timeout (default 100ms)
  - Dangerous pattern detection at startup (nested quantifiers)
  - New statistics counters: `filtered`, `unfiltered`, `filter_timeouts` per interval
  - Cumulative counters: `total_filtered`, `total_unfiltered`, `total_filter_timeouts`
  - See [InputFilter.md](docs/InputFilter.md) for detailed documentation and use cases

### Documentation

- Release Notes have been extracted to a separate document
- A FAQ (Frequently Asked Questions) document has been created
- Transport Configuration documentation added with TCP vs UDP comparison, tuning, and troubleshooting
- Input Filtering documentation with examples for security, privacy, and compliance use cases
- Configuration and Monitoring documentation updated with new transport and Kafka status fields

### Internal Improvements

- Protocol parser: Removed panic statements, now returns errors gracefully
- Code formatting: Fixed spacing in message parsing logic
- Kafka adapter: Updated to pass error callbacks for status monitoring
- Configuration: Support for all environment variable overrides (AIRGAP_UPSTREAM_*, AIRGAP_DOWNSTREAM_*)
- Test configurations: Added test cases 19 and 20 for input filtering and TCP testing

## 0.1.7-SNAPSHOT

- Fixed the following issues:
  - Support encrypted key files for communication with Kafka #5

## 0.1.6-SNAPSHOT

- Removed `topic` configuration from downstream. Downstream uses upstream's topic name, or a translation of that name.
- Fixed the following issues:
  - resend will not accept payloadSize=auto #1
  - Separate internal logging from event stream from Upstream Kafka #2
  - Dedup can't use TLS to connect to Kafka #3

## 0.1.5-SNAPSHOT

- Multiple sockets with SO_REUSEPORT for faster and more reliable UDP receive in Linux and Mac for downstream. Fallback to single thread in Windows.
- `create` application to create resend bundle files downstream
- `resend` application to resend missing events from the resend bundle created by `create`
- `compressWhenLengthExceeds` setting for upstream and resend to compress messages when length exceeds this value. As of now gzip is the only supported algorithm.
- More configuration for upstream and downstream for buffer size optimizations
- Upstream and downstream can translate topic names to other names. Useful in multi source and/or target setups.
- Statistics logging in upstream, downstream and dedup

## 0.1.4-SNAPSHOT

- Changed the logging for the go applications to include log levels. Monitoring and log updates.
- Changed the logging for the go applications to include log levels. Monitoring and log updates.
- Documented redundancy and load balancing (see doc folder)
- Documented resend (future updates will implement the new resend algorithm)

## 0.1.3-SNAPSHOT

- Added a Kafka Streams Java Application for deduplication and gap detection. Gap detection not finished.
- Added upstreams filter to filter on the offset number for each partition (used in redundancy an load balancing setups)
- Added a topic name mapping in downstream so a topic with a specified name upstream can be written to another topic downstream (used in redundancy an load balancing setups)
- Added documentation for the new features.
- Added JMX monitoring of the deduplication application. Added system monitoring documentation

## 0.1.2-SNAPSHOT

- All configuration from files can be overridden by environment variables. See Configuration Upstream
- UDP sending have been made more robust
- Transfer of binary data from upstream to downstream is now supported
- Sending a sighup to upstream or downstream will now force a re-write of the log file, so you can rotate the log file and then sighup the application to make it log to a new file with the name specified in the upstream or downstream configuration.
- air-gap now supports TLS and mTLS to Kafka upstream and downstream.
- air-gap now supports TLS and mTLS to Kafka upstream and downstream.

## 0.1.1-SNAPSHOT

air-gap now supports several sending threads that all have a specified time offset, so you can start one thread that consumes everything from Kafka as soon as it's available, one that inspects Kafka content that was added for an hour ago and so on. See Automatic resend above.
