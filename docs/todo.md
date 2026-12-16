# Future work

Unchecked items are proposals or outstanding validation, not a committed
release plan. Checked items have focused implementation/tests; source separation
still requires the full Linux suite before production enablement.

## Source separation

- [x] Add a stable `sourceId` to event identities so separate Kafka sources
  with identical topic, partition and offset values do not collide.
- [x] Update upstream, downstream, deduplication, gap handling and resend
  together. Preserve compatibility with existing event identities.
  The migration assumes upstream source topic names do not contain
  underscores; existing underscore-containing topics must be migrated first.
- [x] Define source-ID provisioning, uniqueness and migration. Upgrade the
  deduplicator and related tools before enabling the new format; older
  deduplicators may pass new-format IDs through without deduplicating.
  Default to `sourceId=default`, with unique manually configured IDs for
  independent sources. Upstreams reading the same Kafka source need the same
  stable ID. Do not generate or persist identities or require confirmation.
  Existing generated IDs must be explicitly configured before upgrading;
  manual changes require a coordinated namespace/recovery migration.
- [x] Enable automatic discovery of new upstream topics and apply the
  upstream's stable `sourceId` to their events. Define the topic-selection
  pattern and permissions. `topicPattern` is an alternative to an explicit
  topic list; discovery refreshes Kafka metadata every 10 seconds.
- [x] Reject explicitly configured upstream Kafka topic names containing
  underscores at startup; reject changed topic settings during TLS reload.
- [x] Reject newly discovered upstream topic names containing underscores
  before delivery or offset commit.
- [x] Add a downstream raw-topic prefix configuration, defaulting to `raw`.
  Name created raw topics `<prefix>-<sourceId>-<topic>`, for example
  `raw-1337-transfer`. Try creating them with a configured default partition
  count and expanding them as needed for tagged source partition numbers.
  Partition-count announcements may help anticipate expansion, but broker
  auto-creation or a lost or late announcement must not silently leave a topic
  undersized. Opt-in routing, default creation and expansion are tested.
  Provisioning failures drop events with periodic ERROR diagnostics, without a spool.
- [x] Add deduplicator subscription to a configurable raw-topic prefix plus
  `-`, using `RAW_TOPICS=raw-*` (internally regex `raw-.*`), so new raw topics
  are discovered without reconfiguration or restart. Keep explicit topic lists supported,
  exclude clean, gap and internal topics, and consume retained records
  produced before discovery. Start with two instances in the same application
  on separate hosts, then scale based on capacity; test discovery and failover.
  Opt-in subscription, empty startup/missing gap topic, raw partition growth,
  changelog expansion and cold restore are tested. Clean/gap sinks do not need
  to mirror input partition counts. Basic two-instance active-owner crash and
  cold failover has been tested; warm standby still needs deployment testing.
- [x] Retain the existing single common clean topic; no separate clean-topic
  routing in 0.2.3. Document Logstash subscriptions, including optional
  `topics_pattern`, permissions, offset reset and `read_committed` isolation.
- [x] Decide against topic/partition metadata announcements for 0.2.3.
  Continue creating and expanding raw topics from observed source partition
  IDs, independently of any control message. Unused source partitions are
  not pre-provisioned; Kafka partition counts cannot decrease in place.
- [x] Add an end-to-end Docker-backed test that creates a source topic after
  startup, sends SIGHUP to the existing upstreams, verifies downstream raw-topic
  creation, and verifies duplicate input is emitted once to the common clean
  topic without restarting dedup. Covered by TC-55 and TC-46.
- [x] Test new topics, partition increases, initially missing topics and
  records retained before discovery. TC-55 covers source-to-raw routing,
  automatic creation/expansion and common-clean deduplication; TC-46 covers
  discovery, growth followed by cold restore, active-owner failover and legacy
  state migration.
- [x] Test Kafka-confirmed TCP delivery through Kafka unavailability and
  downstream crashes/restarts without committing unconfirmed source events.
  TC-57 verifies replay with duplicates allowed and no missing events.
- [x] Test source-tagged TCP recovery through real Kafka CREATE/WRITE/ALTER
  ACL denials, partition expansion and an independent target-broker outage
  followed by downstream restart. TC-58 recovered all 27 unique tagged events
  with the original upstream still running; duplicates allowed, no missing events.
- [ ] Validate accidental source-ID collisions and deployment migration
  (including offset/state continuity and rollback) before production enablement.
- [x] Reconcile the detailed proposal with these goals and the two-instance
  redundancy baseline.
- [ ] Run the full Linux suite, deployment-scale multi-source soak, warm standby,
  and site Kafka outage/ACL tests before production enablement.

See [Source separation](./Source-Separation.md) for the detailed proposal.

## Graceful TCP shutdown

- [x] On upstream SIGTERM, stop fetching new Kafka events, drain already
  accepted work, and close the connection in an orderly way. Decide how long
  to wait and leave unsent events uncommitted on timeout or failure.
- [x] On downstream SIGTERM, stop accepting new connections and coordinate
  draining active connections before closing them. Wait for in-flight Kafka
  produce results and report failures explicitly.
- [x] Test shutdown during writes, Kafka failures, timeouts and concurrent
  upstream/downstream shutdown. Document that a TCP close alone does not prove
  downstream Kafka persistence.

## Optional TCP application acknowledgements

- [x] Add compatible upstream and downstream TCP acknowledgement settings:
  `0` retains the current socket-write behavior; `1` acknowledges each
  event; a positive value `N` batches up to `N` events. Use `0` by default
  for compatibility, and require a return channel for application ACKs.
- [x] Acknowledge only after downstream Kafka confirms successful production.
  Start with `N=32` and a 10 ms maximum wait for a partial batch; measure
  both throughput and acknowledgement latency before choosing a default.
- [x] Keep the maximum number of in-flight events independently configurable
  and bounded. Negotiate or validate compatible settings between endpoints,
  including behavior when connecting to an older version.
- [x] Design batched ACKs identifying the successfully produced events or
  contiguous offsets per source partition after downstream Kafka acknowledges
  their production. Upstream must wait for the corresponding ACK before
  marking an event as handled, and must not commit an offset past an event that
  has not been acknowledged.
- [x] Define Kafka acknowledgement and replication requirements, timeouts,
  reconnects, retries, backpressure and shutdown behavior. A Kafka transaction
  is not automatically required; use one only if atomic writes are needed.
- [x] Test lost ACKs, duplicate delivery, crashes on either side, Kafka errors
  and restart recovery. Document that retries can produce duplicates and that
  guarantees depend on Kafka durability and retained source data. In an
  ACK-every-20 outage case, never acknowledge queued/dropped events or commit
  past an unacknowledged source offset; distinguish delayed ACKs for earlier
  Kafka-confirmed events from false delivery confirmations.
- [x] Evaluate ACK batch sizes 1, 16, 32, 64 and 128 during calibration,
  including partial-batch timeouts, in-flight limits and latency measurements.

SIGSTOP pauses a process rather than shutting it down; it cannot be handled as
a graceful-shutdown signal.

## Kafka calibration

- [x] Add `calibrate-test-kafka.sh` to measure upstream Kafka poll limits and
  downstream batch/buffer sizes against a verified Kafka-to-TCP-to-Kafka
  workload. Compare repeated throughput and latency, emit role-specific
  recommendations, and leave production defaults unchanged.
- [x] Run Kafka calibration once before batch testcase execution and UDP
  calibration. Report start and selected/effective parameters in the terminal
  and `overview.log`; propagate the defaults to all Kafka-backed application
  paths while preserving deliberate testcase environment/CLI overrides.

## UDP receive performance

- [ ] Prepare repeatable development-environment benchmarks using realistic
  rates, payload sizes, fragmentation, duplicate rates and one or multiple
  sender flows. Measure throughput, missing IDs, CPU, socket drops, queue
  pressure and Kafka producer results. TC-60 and TC-65 include UDP throughput
  tests, but do not establish this complete benchmark coverage.
- [ ] Compare worker counts on representative Linux hardware before choosing
  a default or claiming that Kafka or the socket layer is the bottleneck.

## Post-quantum cryptography

Hybrid TLS key exchange and an ML-DSA leaf requirement for CA-mode TCP and
Go Kafka clients are available. Pinned TCP also supports ML-DSA-65 identities
and rotation proofs, without independent security review. Classical CA
chains remain classical. Completing
[REQ-65](../tests/docs/REQUIREMENTS.md#req-65--post-quantum-cryptographic-support)
requires more than a post-quantum key exchange:

- [ ] Complete and independently verify post-quantum TLS authentication for
  TCP and Kafka, including Java, certificate chains and pinned-key rotation.
- [x] Implement hybrid TLS key exchange and ML-DSA peer authentication for
  Go TCP and Kafka clients, Java Kafka clients, and pinned TCP identities.
  These do not establish fully post-quantum authentication: classical CA
  chains remain classical, and external interoperability and independent
  security review are outstanding.
- [ ] Design and implement reviewed post-quantum UDP key establishment and
  sender authentication, including one-way provisioning, rotation,
  revocation, replay handling and larger messages. Use hybrid X25519 and
  ML-KEM-768 for recipient key exchange; retain classical UDP profiles.
- [x] Implement the opt-in `hybrid-experimental` UDP profile with hybrid
  MLKEM768-X25519 key exchange and, in authenticated mode, ML-DSA-65 sender
  signatures. It is experimental and not approved for production: replay prevention,
  overlapping recipient-key rotation, interoperability and independent
  security review remain outstanding.
- [x] Add ML-DSA-65 log checkpoint signing and independent verification,
  while retaining verification of existing Ed25519 signatures.
- [ ] Review symmetric cryptography, hashes, key derivation and key storage
  against the chosen security level; address unprotected STATUS and
  calibration traffic separately.
- [ ] Preserve selectable classical compatibility for older CAs and peers,
  but make post-quantum profiles fail closed. Classical authentication or
  a classical CA chain must not be presented as fully post-quantum.
- [ ] Validate actual Kafka brokers, providers, runtimes and CAs with
  interoperability, downgrade and lifecycle tests, and obtain security review
  before claiming full post-quantum protection.

## UDP sender authentication

- [x] Implement the interactive configuration utility described in the
  [UDP sender authentication specification](./UDP-Sender-Authentication.md),
  covering upstream, create, resend, downstream, and dedup.
- [x] Implement the combined Kafka/UDP calibration and downstream helper
  described in the same specification, with unit tests and Docker testcase
  TC-62. Production-scale deployment validation remains outstanding.
- [ ] Resolve remaining UDP design and operational choices with the project,
  including the experimental hybrid profile's replay handling and
  recipient-key rotation.
- [x] Use Go 1.27 HPKE Base with MLKEM768-X25519 in the experimental hybrid
  profile and define its versioning, provisioning, rotation, replay and nonce
  behavior. The hybrid KEM follows an evolving draft; the design and its
  restart, replay and rotation behavior still need independent review.
- [x] Use the upstream certificate's full subject DN as the sender identity.
  Downstream uses an explicitly configured CA or pinned-certificate trust
  mode; a DN alone is not proof of identity. Multiple certificates with the
  same subject DN represent the same sender during rotation, so CA issuance
  policy must prevent unrelated senders from receiving the same DN.
  Keep sender identity distinct from `sourceId`.
- [x] Automatically select the currently valid upstream certificate with
  the latest `notBefore` from a configured directory. Detect newly installed
  certificates and validity changes without restarting. When allowed, use an
  expired certificate with a warning if no valid certificate is available;
  pause if no permitted usable certificate remains. Protect unencrypted
  private-key files using OS permissions and filesystem access controls.
  The experimental hybrid profile does not allow expired sender certificates.
- [x] Document that downstream must trust the issuing CA before upstream
  rotates: a one-way link cannot confirm that downstream accepted the new key.
  Define how certificate validity and traffic-key overlap interact with
  delayed and reordered datagrams.
- [x] Document that Kafka deduplication is the chosen mitigation for replays;
  it does not prevent UDP packet or key-exchange replays.
- [x] Test loss and reordering of key exchanges and data, key rotation, replay
  and restarts with fresh keys. Unit tests and Docker testcases TC-60, TC-62
  and TC-65 cover parts of this behavior; deployment validation and independent
  review remain outstanding. A one-way link cannot provide live mutual
  authentication to the sender.
- [ ] Decide whether state restoration is needed and test it if required.
  Traffic keys are not restored across restarts; a fresh key is used instead.

## User manual

- [ ] Create `User Manual.md` covering:
  - Setup with `airgap-configure`, pre-production calibration, and a second
    configuration run using the calibration results to generate environment files.
  - Daily use and operation.
  - Certificate upgrades and rotation.
  - Troubleshooting.
  - An FAQ and other relevant operational topics.

## Upstream stability

- [ ] Continue monitoring for the previously reported upstream crash. The
  absence of observed crashes in the current release is encouraging but does
  not by itself establish the cause or confirm a fix.

