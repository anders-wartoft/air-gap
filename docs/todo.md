# Future work

These are proposals and investigation items, not implemented features or a
committed release plan.

## Source separation

- [ ] Add a stable `sourceId` to event identities so separate Kafka sources
  with identical topic, partition and offset values do not collide.
- [ ] Update upstream, downstream, deduplication, gap handling and resend
  together. Preserve compatibility with existing event identities.
- [ ] Define source-ID provisioning, uniqueness and migration. Upgrade the
  deduplicator and related tools before enabling the new format; older
  deduplicators may pass new-format IDs through without deduplicating.
- [ ] Enable automatic discovery of new upstream topics and apply the
  upstream's stable `sourceId` to their events. Define the topic-selection
  pattern and permissions; the current upstream consumer uses an explicit
  topic list.
- [ ] Add a downstream raw-topic prefix configuration, defaulting to `raw`.
  Name created raw topics `<prefix>-<sourceId>-<topic>`, for example
  `raw-1337-transfer`. Try creating them with a configured default partition
  count and expanding them as needed for tagged source partition numbers.
  Partition-count announcements may help anticipate expansion, but broker
  auto-creation or a lost or late announcement must not silently leave a topic
  undersized.
- [ ] Add deduplicator subscription to a configurable raw-topic prefix plus
  `-`, defaulting to `raw-` (regex `raw-.*`), so new raw topics are discovered
  without reconfiguration or restart. Keep explicit `RAW_TOPICS` supported,
  exclude clean, gap and internal topics, and consume retained records
  produced before discovery. Start with two instances in the same application
  on separate hosts, then scale based on capacity; test discovery and failover.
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
- [ ] Reconcile the detailed proposal with these goals and the two-instance
  redundancy baseline.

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
  guarantees depend on Kafka durability and retained source data.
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
