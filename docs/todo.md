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
  Allow a configured ID or generate a six-digit random ID when none is
  configured. Generated IDs must remain stable across restarts; upstreams
  reading the same Kafka source need the same ID. Six-digit IDs can collide,
  so operators must verify uniqueness before enabling a new source. Require
  explicit confirmation after generation; never silently replace a lost ID
  and start transmitting with a new one.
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
- [ ] Preserve the existing single clean-topic option. If separate clean
  topics are needed, define their naming and routing and document Logstash
  Kafka input `topics_pattern` subscription, permissions, offset reset and
  `read_committed` isolation for transactional output.
- [ ] Investigate upstream topic metadata announcements containing source
  identity, topic and partition count. Design for a one-way link: announcements
  can be lost, duplicated, reordered or arrive after data, and the sender
  cannot know they were received. Consider periodic idempotent announcements
  and a safe fallback based on observed partition IDs; retries do not prove
  delivery. Define expansion, authentication, stale metadata, recreation,
  permissions, and bounded buffering or gap/resend behavior when provisioning
  fails. Kafka partition counts cannot be decreased in place.
- [ ] Test new topics and partition increases, missing or delayed
  announcements, Kafka outages and permission failures, restarts, retained
  records, source-ID collisions, migration, and recovery without silent loss.
- [x] Reconcile the detailed proposal with these goals and the two-instance
  redundancy baseline.
- [ ] Run the full Linux suite, deployment-scale multi-source soak, warm standby,
  and site Kafka outage/ACL tests before production enablement.

See [Source separation](./Source-Separation.md) for the detailed proposal.

## Graceful TCP shutdown

- [ ] On upstream SIGTERM, stop fetching new Kafka events, drain already
  accepted work, and close the connection in an orderly way. Decide how long
  to wait and leave unsent events uncommitted on timeout or failure.
- [ ] On downstream SIGTERM, stop accepting new connections and coordinate
  draining active connections before closing them. Wait for in-flight Kafka
  produce results and report failures explicitly.
- [ ] Test shutdown during writes, Kafka failures, timeouts and concurrent
  upstream/downstream shutdown. Document that a TCP close alone does not prove
  downstream Kafka persistence.

## Optional TCP application acknowledgements

- [ ] Add compatible upstream and downstream TCP acknowledgement settings:
  `-1` retains the current socket-write behavior; `0` acknowledges each
  event; a positive value `N` batches up to `N` events. Use `-1` by default
  for compatibility, and require a return channel for application ACKs.
- [ ] Acknowledge only after downstream Kafka confirms successful production.
  Start with `N=32` and a 10 ms maximum wait for a partial batch; measure
  both throughput and acknowledgement latency before choosing a default.
- [ ] Keep the maximum number of in-flight events independently configurable
  and bounded. Negotiate or validate compatible settings between endpoints,
  including behavior when connecting to an older version.
- [ ] Design batched ACKs identifying the successfully produced events or
  contiguous offsets per source partition after downstream Kafka acknowledges
  their production. Upstream must wait for the corresponding ACK before
  marking an event as handled, and must not commit an offset past an event that
  has not been acknowledged.
- [ ] Define Kafka acknowledgement and replication requirements, timeouts,
  reconnects, retries, backpressure and shutdown behavior. A Kafka transaction
  is not automatically required; use one only if atomic writes are needed.
- [ ] Test lost ACKs, duplicate delivery, crashes on either side, Kafka errors
  and restart recovery. Document that retries can produce duplicates and that
  guarantees depend on Kafka durability and retained source data. In an
  ACK-every-20 outage case, never acknowledge queued/dropped events or commit
  past an unacknowledged source offset; distinguish delayed ACKs for earlier
  Kafka-confirmed events from false delivery confirmations.
- [ ] Evaluate ACK batch sizes 1, 16, 32, 64 and 128 during calibration,
  including partial-batch timeouts, in-flight limits and latency measurements.

SIGSTOP pauses a process rather than shutting it down; it cannot be handled as
a graceful-shutdown signal.

## Kafka calibration

- [ ] Extend the calibrate script to measure optimal batch sizes for upstream
  and downstream Kafka communication.

## UDP receive performance

- [ ] Prepare repeatable development-environment benchmarks using realistic
  rates, payload sizes, fragmentation, duplicate rates and one or multiple
  sender flows. Measure throughput, missing IDs, CPU, socket drops, queue
  pressure and Kafka producer results.
- [ ] Compare worker counts on representative Linux hardware before choosing
  a default or claiming that Kafka or the socket layer is the bottleneck.

## UDP sender authentication

- [ ] Review the [authentication proposal](../tmp/%C3%96msesidig%20autentisering.md)
  with the project before implementation.
- [ ] Verify a library supports the final RFC 9180 and the chosen HPKE mode and
  suite. Define versioning, key provisioning and rotation, replay handling,
  nonce uniqueness and persistence across restarts.
- [ ] Decide how to identify trusted upstream senders without unnecessary
  manual configuration. Compare a public-key-derived ID with a generated,
  persisted ID; define collision detection and key-rotation behavior.
  Keep sender identity distinct from `sourceId`.
- [ ] Test loss and reordering of key exchanges and data, key rotation, replay,
  restarts and state restoration. A one-way link cannot provide live mutual
  authentication to the sender.

## Upstream stability

- [ ] Continue monitoring for the previously reported upstream crash. The
  absence of observed crashes in the current release is encouraging but does
  not by itself establish the cause or confirm a fix.
