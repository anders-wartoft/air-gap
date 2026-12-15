# Air-gap requirements

Source of truth for air-gap functional requirements. (Originated as
`tests/docs/Krav.xlsx`; this document now supersedes the spreadsheet.)

Each entry carries:

* **Status** — e.g. withdrawn, pending.
* **Implemented in** — SNAPSHOT version where the requirement was fulfilled.
* **Covered by** — testcase numbers from [TESTCASES.md](./TESTCASES.md).
* **Notes** — comments from the original Kommentar / Implementationskommentar
  columns, where useful.

If a cell is blank it means the spreadsheet left that cell blank.

Current-feature reconciliation: **2026-12-11**, against the 0.2.4-SNAPSHOT
implementation, release notes, and test definitions. Coverage references
identify existing tests, not a claim that those tests were rerun for this
documentation update. REQ-61 through REQ-63 cover configuration generation,
combined calibration, and startup/error visibility. REQ-57 distinguishes the
shipped authenticated-UDP profile from its still-unfulfilled security targets;
REQ-58's unattended provisioning lifecycle remains pending.

---

## REQ-1 — Deliver to the existing receiver API

> Be able to send logs to the existing receiver API, so LIA can keep acting as
> a diode-side supplier into systems that still use the current receiver.

* Status: **Withdrawn** (JL, 2025-08-15).

## REQ-2 — Opt-in retransmission

> It must be configurable whether air-gap performs retransmissions, regardless
> of which receiver is in use.

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: TC-1

## REQ-3 — Configurable retransmission strategy

> It must be configurable **how** air-gap performs retransmissions. See
> REQ-3a..REQ-3d.

* Covered by: TC-1, TC-14

### REQ-3a — Automatic time intervals

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: TC-1
* Notes: via `sendingThreads`.

### REQ-3b — Manual (file-driven) lists

* Implemented in: 0.1.5-SNAPSHOT
* Covered by: TC-14
* Notes: via the `create` / `resend` tools.

### REQ-3c — Number of retransmissions

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: TC-1
* Notes: via `sendingThreads`.

### REQ-3d — Configurable time interval (one-shot job)

* Implemented in: 0.1.5-SNAPSHOT
* Covered by: TC-14
* Notes: via the `create` / `resend` tools.

## REQ-4 — Deduplicate on the receiving side

> On retransmission / restart, duplicates must be removed on the receiving
> side.

* Implemented in: 0.1.3-SNAPSHOT
* Covered by: TC-9, TC-10, TC-46 (transaction-safe dedup crash recovery)

## REQ-5 — Resume from last known log entry

> On restart, air-gap must resume from the last known log entry, not restart
> from the beginning.

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: TC-2
* Notes: Kafka stores client offsets; naming the client and the group
  deterministically is enough.

## REQ-6 — Plain-text traffic

> Air-gap must support plain-text traffic.

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: TC-3
* Notes: Testcase 3 covers Kafka→upstream and upstream→downstream (downstream
  is emulated with LogGenerator).

## REQ-7 — Encrypted traffic

> Air-gap must support encrypted traffic.

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-4, TC-60

### REQ-7a — Encrypted upstream↔downstream

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-60
* Notes: TC-6's legacy unauthenticated UDP encryption test is retired; TC-60
  covers current authenticated, encrypted UDP.

### REQ-7b — Encrypted Kafka ↔ upstream/downstream

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-4
* Notes: Testcase 4 covers Kafka→upstream→downstream→Kafka with encryption
  to Kafka only (not across the diode).

## REQ-8 — Memory bounds

> Air-gap must be configurable for how much memory it is allowed to consume
> (max and min).

* Implemented in: 0.1.3-SNAPSHOT
* Covered by: TC-10
* Notes: Supported in the systemd templates (`MemoryMax`, `MemoryHigh`).

### REQ-8a — Upstream large-message memory safety

> Upstream must bound Kafka prefetch memory and pause record admission before
> the effective process memory limit is exhausted.

* Implemented in: 0.1.14-SNAPSHOT
* Covered by: TC-30, TC-31, TC-47

For a Kafka-backed upstream:

1. `kafkaMaxMessageBytes` sets the largest Kafka record upstream accepts and
   is applied to franz-go's maximum fetch size. A larger record is rejected
   explicitly instead of being admitted with unbounded memory use.
2. `kafkaChannelBufferSize` bounds the number of records franz-go may return
   per poll batch. `kafkaFetchDefaultBytes` bounds the normal
   fetch target.
3. Upstream determines the effective memory ceiling from cgroup v2, then
   cgroup v1, and finally process RSS plus system memory. A nonzero
   `memoryLimitBytes` may lower, but never raise, the detected ceiling.
4. At `memoryHighWatermarkPercent`, upstream pauses before admitting another
   record from the bounded poll batch. It resumes only after usage reaches
   `memoryLowWatermarkPercent`, preventing rapid pause/resume oscillation.
5. The wait is context-aware so SIGTERM is not blocked by memory pressure.
6. `goMemoryLimitPercent` applies a Go runtime soft heap limit relative to the
   same effective ceiling. It supplements rather than replaces the cgroup and
   fetch bounds because the Go heap is not the complete process working set.
7. Throttle and resume transitions are logged with current bytes, limit
   bytes, source, both watermarks, and `airgap.memory.throttled`. The severity
   and text of both transitions are configurable through
   `memoryHighWatermarkLog` and `memoryLowWatermarkLog` as described in
   REQ-8c. The attributes do not depend on the configured text.

The deterministic envelope is the fixed process working set plus, for every
configured sending thread, at most `kafkaChannelBufferSize` records of up to
`kafkaMaxMessageBytes`, franz-go fetch/decode overhead, and one record being
transformed and fragmented. Operators must choose a systemd/cgroup limit with
headroom for those copies. Throttling controls sustained pressure; it cannot
make a single over-limit record safe, which is why the hard record-size limit
is mandatory.

### REQ-8b — Airgap Lost Event guard

> An event that upstream cannot deliver must neither disappear silently nor
> block the partition.

* Implemented in: 0.1.14-SNAPSHOT
* Covered by: TC-32, TC-33

1. `maxEventBytes` sets the largest Kafka record upstream forwards. A record
   above the ceiling is not transmitted as-is. `0` disables the ceiling.
2. When `lostEventGuard` is true (the default), upstream transmits a guard
   payload in place of the record. The guard carries the *same* message id, so
   downstream observes a continuous offset sequence and the gap detector does
   not request a resend of an event that can never be delivered.
3. The guard payload is rendered from `airgapLostEventMessage` using the rules
   of REQ-8c. On top of every configuration property it may use
   `{topic_name}`, `{partition}`, `{row}`, `{reason}`, `{eventBytes}` and
   `{lostEventFile}`. The default is
   `AIRGAP LOST EVENT: Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}. Original event file on upstream machine {upstream_id}: {lostEventFile}. Max message length is {kafkaMaxMessageBytes}.`
   The `AIRGAP LOST EVENT` marker is what downstream and operators search for
   to find every event that was lost in transfer.
4. `airgapLostEventMessageFormat` selects `text` (the default) or `json`. In
   JSON mode the configured template must be one JSON object and placeholders
   must occur inside JSON string values. Upstream validates the object before
   startup and re-serializes it after substitution, so quotes, backslashes and
   control characters in values cannot produce invalid JSON.
5. A record whose encryption fails also produces a guard. Upstream must never
   fall back to transmitting an unencrypted payload when encryption is enabled,
   and must never transmit an empty ciphertext.
6. When `lostEventDirectory` is set (default `/airgap/lost_events/`), the
   original payload is written there as one file per lost event before the
   guard is sent. A failed write is logged but never prevents delivery of the
   guard. The default guard reports the actual path or that saving failed; when
   the directory is empty it states that no directory is configured.
7. Every lost event produces the configurable `lostEvent` record, which always
   carries `eventName=message.lost`, the message id, topic, partition, offset,
   original size, reason, whether a guard was prepared, and the stored file path
   when one was written.
8. Lost events are counted and reported as `lost_events` and
   `total_lost_events` in the periodic statistics record.
9. `lostEventGuard=false` restores the previous behaviour: the record is
   discarded and only the log record remains.
10. Before writing a new retained payload, upstream removes regular files older
    than `lostEventDirectoryDeleteAfterDays` (default 60), then compresses
    non-zip regular files older than `lostEventDirectoryCompressAfterDays`
    (default 7). `0` disables the corresponding stage.
11. Compression is streamed rather than loading the retained payload into
    memory. The resulting archive and its entry preserve the source mtime.
    Deletion runs before compression, so an already-expired source cannot gain
    a fresh retention period by first becoming an archive.
12. If the filesystem still lacks room for the new payload and write margin,
    upstream removes remaining regular files oldest first until the write fits
    or no candidate remains. A free-space measurement failure must not trigger
    emergency deletion.
13. Every successful Go removal of a retained content file emits the
    configurable `lostMessageTruncatedMessage` locally and as a protocol
    `TYPE_STATUS` message with id `STATUS`. Downstream therefore routes it to
    `internalTopic`, not to the original event topic. The record carries
    `eventName=message.lost.truncated`, file name, original mtime, size, current
    free bytes, and action (`compressed`, `deleted`, `evicted`, or
    `write_failed`). Its default body is
    `AIRGAP LOST MESSAGE TRUNCATED: The message file {fileName} created on {fileDate} was truncated by upstream due to lack of disc space. Current disc free space is {diskFreeBytes} bytes and the truncated file was {fileSize} bytes.`
14. `lostMessageTruncatedMessageFormat` selects `text` (default) or `json`.
    JSON uses the same validated and escaping-safe object rendering as the ALE
    guard. `lostMessageTruncatedMessage=NONE` disables the configurable local
    record and status message.
15. Upstream `maxNrMessages` defaults to 4096 and limits the encoded event's
    fragments; exceeding it triggers lost-event handling. It must not exceed
    the downstream `maxNrMessages` setting.
16. Directory locking serializes lost-event writes and retention, including
    across cooperating processes. A completed file is published by rename;
    interrupted temporary writes are removed on the next lost-event write.

Records larger than `kafkaMaxMessageBytes` are skipped by the Kafka client
before upstream sees them and therefore cannot be replaced by a guard.
`maxEventBytes` must be configured at or below `kafkaMaxMessageBytes`;
upstream warns at startup when it is not.

### REQ-8c — Configurable Airgap events

> An operator must be able to decide the severity and the wording of the events
> that report what upstream is doing, without a code change.

* Implemented in: 0.1.14-SNAPSHOT
* Covered by: TC-30, TC-32

1. A configurable event is a single property holding both severity and text.
   The value is either `NONE`, which means no record is written, or
   `LEVEL:message`, where the level is the text before the first colon and the
   message is everything after it.
2. Legal levels are `TRACE`, `DEBUG`, `INFO`, `WARN`, `ERROR` and `FATAL`,
   matched case-insensitively.
3. A value whose prefix is not a legal level is used as the message in its
   entirety, at the event's default level, so a message may contain colons
   without being quoted. Upstream warns at startup when such a prefix looks
   like a misspelled level.
4. Every configuration property is available as a `{placeholder}` in every
   message. Placeholder names are matched ignoring case and underscores, so
   `{lostEventDirectory}` and `{lost_event_directory}` resolve to the same
   value regardless of the notation used in the configuration file.
5. Each event may add context placeholders, which take precedence over the
   configuration for the duration of that event.
6. An unknown placeholder is left exactly as written, so a typo is visible in
   the output instead of rendering an empty field.
7. Every field of the configuration resolves to a placeholder value, so a
   placeholder is never silently unavailable. The fields that do not hold a
   configured value resolve to a description of their state: the symmetric keys
   render as `(redacted)` or `(none)`, the public key as its SHA-256
   fingerprint or `(none)`, and the compiled filters as `(set)` or `(none)`.
   Symmetric key material must never be rendered, because a message is written
   to the log and, for a lost event, delivered downstream.
8. The OTel attributes of an event do not depend on the configured text, so
   machine-readable processing is unaffected by wording and severity changes.
9. The configurable events are `memoryHighWatermarkLog` (default `WARN`),
   `memoryLowWatermarkLog` (default `NONE`) and `lostEvent` (default `INFO`).
   All of them can be overridden with environment variables and command-line
   arguments like any other property.

### REQ-8d — Stable Kafka delivery during slow processing

> Expected upstream processing delays must not interrupt delivery from an
> otherwise healthy Kafka partition.

* Implemented in: 0.1.14-SNAPSHOT
* Covered by: TC-34

1. Upstream uses bounded franz-go poll batches; `kafkaChannelBufferSize`
   controls the maximum records requested per poll.
2. Upstream waits for each polled batch to finish downstream delivery before
   polling again, and marks records for commit only after successful delivery.
3. Slow synchronous processing may increase Kafka lag, but must not interrupt
   delivery or advance offsets beyond successfully delivered records.
4. `kafkaMaxProcessingTimeMs` and `kafkaDelayedReadBuffer` remain accepted for
   configuration compatibility but do not control franz-go polling or
   delivery behavior.
5. Sustained overload remains observable as Kafka consumer lag.

### REQ-8e — Log rotation releases replaced file descriptors

> Reopening the log after logrotate must release the descriptor of the rotated
> file, so that removing or compressing it frees the disk space immediately.

* Implemented in: 0.1.15-SNAPSHOT
* Covered by: TC-35

1. On SIGHUP, upstream, downstream and resend reopen `logFileName` and close
   the descriptor the reopen replaced. The same applies when a start-up path
   configures the log file more than once.
2. After a reload, the process must hold exactly one descriptor for the active
   log file and none for any rotated file, including removed files that the
   kernel reports as `(deleted)`.
3. The replacement must not drop records. The new file receives every record
   written after the reload, and the rotated file receives none.
4. Kafka client records written through the standard logger must follow the
   reopened file rather than the descriptor that was active when the Kafka
   connection was established.
5. A failure to close the replaced descriptor must be reported as an error
   from the reopen, not silently ignored.

## REQ-9 — No log loss on restart

> Air-gap must not lose logs on restart.

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: TC-2

## REQ-10 — Clusterable

> Air-gap must be clusterable.

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-1, TC-2, TC-3, TC-4, TC-6, TC-7, TC-8

## REQ-11 — Throughput target

> Air-gap must handle a traffic rate of **?** EPS.

* Covered by: TC-16
* Notes: Rate depends heavily on the environment. Aim for a stable version
  that works even virtualised. Measure with LogGenerator and watch the
  `logStatistics` output on both sides.

## REQ-12 — Linux support

> Air-gap must run on Linux-based operating systems.

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: all
* Notes: All development is on macOS and Fedora 42.

## REQ-13 — Dedicated log path

> Air-gap must do its own internal logging to a dedicated path for
> troubleshooting and general operations info. Logs must not go to
> `/var/log/messages`.

* Implemented in: 0.1.1-SNAPSHOT
* Covered by: TC-8

## REQ-14 — Deliver to a Kafka cluster

> Air-gap must support delivering to a Kafka cluster.

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-4, TC-6, TC-7, TC-9

## REQ-15 — Install / upgrade / uninstall docs

> Air-gap must have documentation for installation / upgrade /
> uninstallation.

* Notes: Covered by the top-level `README.md` and
  `docs/Installation and Configuration.md`.

## REQ-16 — Send / receive / dedup logic docs

> Air-gap must have documentation for the send / receive / dedup logic.

* Notes: Covered by `README.md`, `Kafka-encryption.md`, `Monitoring.md`,
  `Resend.md`, `Deduplication.md`.

## REQ-17 — Run as systemd service

> Air-gap must be runnable as a service (via systemd).

* Implemented in: 0.1.3-SNAPSHOT
* Covered by: TC-10
* Notes: Service templates ship under `packaging/systemd/`.

## REQ-18 — Run as command-line binary

> Air-gap must be runnable as a binary (command line).

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-8

## REQ-19 — Large log entries

> Air-gap must handle large log entries so the full log entry is stored in
> Kafka.

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-7
* Notes: Implemented by fragmentation/defragmentation in `src/protocol/`.

## REQ-20 — RPM install

> Air-gap must be installable from an RPM package.

## REQ-21 — RPM upgrade logic

> Air-gap must support upgrade via RPM.

* Notes: Package build uses NFPM (see `packaging/nfpm-*.yaml`).

## REQ-22 — Config file and environment variables

> Air-gap must be configurable both via config file and via environment
> variables.

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-5
* Notes: 0.1.2-SNAPSHOT ships env-var overrides for upstream and downstream.
  Resend overrides tested later. REQ-61 adds interactive generation for
  upstream, downstream, resend, create, and dedup, including explicit empty
  environment overrides for the Go components.

## REQ-23 — logrotate / SIGHUP

> Air-gap must support log-file rotation via `logrotate` and must resume
> writing to the configured file name again when it receives SIGHUP.

* Implemented in: 0.1.2-SNAPSHOT
* Covered by: TC-8
* Notes: The deduplicator uses log4j2 via `log4j2.xml`.

## REQ-24 — Redundancy and load sharing

> Air-gap must be able to send with redundancy and/or load sharing over
> several physical channels.

* Implemented in: 0.1.4-SNAPSHOT
* Covered by: TC-11, TC-12

## REQ-25 — Upstream event-count logging

> Number of received and sent events must be logged at a configurable
> interval in upstream.

* Implemented in: 0.1.4-SNAPSHOT
* Covered by: TC-4

## REQ-26 — Downstream event-count logging

> Number of received and sent events must be logged at a configurable
> interval in downstream.

* Implemented in: 0.1.4-SNAPSHOT
* Covered by: TC-4

## REQ-27 — Dedup event-count logging

> Number of received and sent events must be logged at a configurable
> interval in dedup.

* Implemented in: 0.1.5-SNAPSHOT
* Covered by: TC-13

## REQ-28 — Dedup missing-entry logging

> Number of missing log entries must be logged from dedup at a configurable
> interval.

* Implemented in: 0.1.5-SNAPSHOT
* Covered by: TC-13
* Notes: Logged as `INFO [MISSING-REPORT] {json...}`.

## REQ-29 — Log levels

> Upstream and downstream must support log levels of at least debug, info,
> and error.

* Implemented in: 0.1.4-SNAPSHOT
* Covered by: TC-4

REQ-63 additionally requires grouped effective startup settings and console
visibility for fatal exits when Go applications log to a file.

## REQ-30 — Compression

> Upstream and downstream must be able to compress / decompress log data
> independently of whether encryption is used across the diode. Compression
> must be selectable for all payloads over a configurable length (for
> example 1200, 0, 10000).

* Implemented in: 0.1.5-SNAPSHOT
* Covered by: TC-15

## REQ-31 — Dedup TLS to Kafka

> The deduplicator must be able to connect to Kafka with TLS and
> certificate-based authentication.

* Implemented in: 0.1.6-SNAPSHOT
* Covered by: TC-17

## REQ-32 — Encrypted key files

> Upstream, downstream, `create`, and `resend` must be able to use encrypted
> (password-protected) key files.

* Implemented in: 0.1.7-SNAPSHOT
* Covered by: TC-18

## REQ-33 — Regex input filter

> Upstream must be able to filter out logs using regular expressions.

* Implemented in: 0.1.8-SNAPSHOT
* Covered by: TC-19

## REQ-34 — Filter counters

> Upstream must log the number of filtered and unfiltered logs.

* Implemented in: 0.1.8-SNAPSHOT
* Covered by: TC-19

## REQ-35 — TCP transport

> Upstream and downstream must be configurable to use TCP instead of UDP.

Healthy connections must survive idle intervals between messages, including
CA-based and pinned TLS. Idle polling must not trigger reconnects. Once a
message starts, an incomplete header or payload must still time out within
five seconds; shutdown must continue to close idle connections promptly.

* Implemented in: 0.1.8-SNAPSHOT
* Idle-connection correction: 0.1.17.2-SNAPSHOT.
* Covered by: TC-20; TC-27 Docker idle regression;
  `src/downstream/tcp_idle_test.go` (plain TCP, CA-mTLS, pinned TLS).

## REQ-36 — Multi-cluster, same-topic fan-in

> It must be possible to send logs from several different clusters that share
> the same topic name through several upstreams to a single downstream and
> single dedup.

* Implemented in: 0.1.9-SNAPSHOT
* Covered by: TC-21

## REQ-37 — Downstream restart over TCP without loss

> It must be possible to restart downstream without losing logs when
> `transport=tcp`. Once downstream is up again, normal log transfer must
> resume.

* Implemented in: 0.1.9-SNAPSHOT
* Covered by: TC-22

## REQ-38 — Filtered events do not create gaps

> When events are filtered out by `inputFilterRules`, those lines must not be
> reported as missing by dedup.

* Implemented in: 0.1.10-SNAPSHOT
* Covered by: TC-23

## REQ-39 — Resend respects input filter rules

> When logs are retransmitted with `resend`, `inputFilterRules` must be
> applied, just as in upstream.

* Implemented in: 0.1.10-SNAPSHOT
* Covered by: TC-23

## REQ-40 — Fixed-size gap storage

> Gaps must be stored in Kafka with a fixed size so the events do not grow
> during runtime until they can no longer be stored and the application
> stops.

* Implemented in: 0.1.11-SNAPSHOT
* Covered by: TC-14

## REQ-41 — Plain-text status messages during encryption

> For encrypted upstream→downstream transfer, only status messages must be
> sent **without** encryption. Status messages may contain important
> information about the upstream (and possibly about why encryption is not
> working), so they may be sent in plain text.

* Implemented in: 0.1.12-SNAPSHOT
* Covered by: TC-24
* Notes: For TLS, status messages are also encrypted.

## REQ-42 — Enforce encryption on downstream

> Downstream must be configurable to only accept encrypted messages (apart
> from status) to prevent event injection. Downstream must also be
> configurable to accept both encrypted and unencrypted messages — but not
> both at the same time.

* Implemented in: 0.1.12-SNAPSHOT
* Covered by: TC-24

## REQ-43 — One-way and mutual authentication

> For encryption, both one-way (server) and mutual authentication must be
> supported.

* Implemented in: 0.1.12-SNAPSHOT
* Covered by: TC-24

## REQ-44 — SIGHUP certificate rotation

> Certificates and keys must be rotatable with SIGHUP without packet loss.

* Implemented in: 0.1.12-SNAPSHOT
* Covered by: TC-24

## REQ-45 — X.509 / crt-key format

> Certificates must follow the X.509 standard and be in `.crt` / `.key`
> format.

* Implemented in: 0.1.12-SNAPSHOT
* Covered by: TC-24
* Notes: See `README.md` and `Encryption.md`.

## REQ-46 — Shared certificate for TCP and UDP

> A TCP and a UDP sender/receiver must be able to use the same certificate.

## REQ-47 — TCP crypto profile

> For TCP:
>
> * encryption protocol must be TLS 1.3 (mTLS for mutual authentication);
> * encryption algorithms must be NIST-approved;
> * encryption must work independently of the number of senders.

* Implemented in: 0.1.12-SNAPSHOT
* Covered by: TC-24

## REQ-48 — UDP crypto profile

> For UDP:
>
> * encryption must work over a diode;
> * encryption must work independently of the number of senders (together
>   with `deliveryFilter`, `partitionOffset`, and similar);
> * the encryption algorithm must be well documented, with its properties
>   and non-properties clearly stated.
>
> Mutual authentication, session-key exchange, replay protection, and key
> lifecycle requirements are specified in REQ-57.

* Notes: The legacy unauthenticated UDP encryption/key-exchange path has been
  removed. Current encrypted UDP uses explicit `udpAuthEnabled` configuration.
  Active legacy encryption settings or nonempty legacy key paths are rejected;
  `encryption=false`, empty legacy key paths, and a zero legacy key-rotation
  interval remain accepted as inert compatibility settings. TC-60 covers the
  current encrypted path; it does not establish full REQ-57 compliance.

## REQ-49 — SO_RXQ_OVFL kernel drop counter

> `SO_RXQ_OVFL` is a socket flag (see `man socket(7)`) that counts how many
> packets Linux dropped (because downstream could not keep up). Include
> that counter in the statistics so we can tell air-gap-induced loss from
> network-induced loss.

* Implemented in: 0.1.12-SNAPSHOT
* Covered by: TC-25
* Notes: `SO_RXQ_OVFL` has some overhead; it is configurable and should not
  be enabled in production when the system is near its throughput ceiling.
  See `docs/FAQ.md` and `docs/Monitoring.md`.

## REQ-50 — Production configuration warnings

> Upstream, downstream, create, resend, and the Java deduplicator must warn
> at startup and again as their final application log events on orderly
> shutdown when effective configuration values indicate test settings or
> production risks.

* Status: **Implemented**, with unit and subprocess lifecycle acceptance tests.
* Covered by: TC-26
* Scope: The four named Go applications and Java dedup; `gaps` is excluded.
* Notes:
  * Evaluate the effective configuration after defaults, file settings,
    environment variables, and command-line overrides have been applied.
  * A dedicated, reusable `WarnProductionConfiguration(phase)` method in each
    Go configuration type, and an equivalent Java method, must be called as
    the last step of successful configuration validation and after shutdown
    cleanup. Use the same warning rules at both points.
  * Emit one WARN per affected setting, including its name, effective value,
    risk, and lifecycle phase. Multiple risks must not hide each other.
    Warnings must remain visible at ERROR/FATAL log levels, without changing
    the configured log level or exposing keys, passwords, or message payloads.
  * Warnings are advisory: do not reject valid configuration, change settings,
    interrupt startup, alter delivery, or change exit codes.
  * Shutdown includes SIGINT/SIGTERM and normal batch completion for
    create/resend, and normal/error-driven termination of Java dedup.
    Emit the final warning block once per process, after workers, clients,
    statistics, and application shutdown logs have finished. SIGKILL, power
    loss, and invalid configuration rejected before startup are excluded.
  * Thresholds in TC-26 are provisional heuristics, not production guarantees.
    Operators must size dedup history for per-partition throughput multiplied
    by maximum resend/out-of-order delay, with headroom and memory monitoring.
    A below-range offset can be delivered without deduplication; this does
    not imply that every packet bypasses deduplication.

## REQ-51 — Pinned public-key TLS and key lifecycle

> Upstream and downstream must support explicit CA/certificate-based or
> pinned-public-key authentication for TCP TLS. Pinned mode must support
> manual provisioning, multiple authorized keys per peer, restart-free
> rotation, and optional authenticated automatic client-key rotation,
> without weakening peer authentication.

* Status: **Partially implemented / first acceptance batch passing**.
  Generation, startup trust loading, mutual pinned TLS, and explicit mode
  validation, atomic pinned SIGHUP identity/trust reload, manual rotation,
  and immediate revocation are implemented. The first and second executable
  batches pass. An opt-in acknowledged client-rotation protocol, durable
  replay records, restart recovery, and functional 2,000-pin baseline are
  implemented; exhaustive fault/concurrency/logging acceptance, optional
  expiry, and performance budgets remain pending.
* Covered by: TC-27, subcases TC-27.01 through TC-27.16.
* Scope: Upstream and downstream TCP transport. Kafka TLS, UDP encryption,
  create/resend, Noise, and diode key exchange are outside this requirement.
* Terminology:
  * A **key-set** contains a private key, an exported public key, and a
    fingerprint. A local X.509 certificate wraps the key for Go TLS; it is
    not a CA-issued authorization in pinned mode.
  * A **pin** authorizes the exact public key, not the whole certificate.
    Its fingerprint is SHA-256 of DER-encoded SubjectPublicKeyInfo (SPKI),
    displayed as `SHA256:` followed by padded standard Base64.
  * A **peer identity** is a locally authorized identity with one or more
    pins. The certificate CN, filename, and remotely claimed identity do
    not independently grant authorization.
  * **Client** means upstream; **server** means downstream. Client and server
    trust stores have separate roles.

### REQ-51.01 — Explicit authentication mode and compatibility

Upstream and downstream must explicitly select CA-based or pinned mode.
Existing CA-based configuration remains compatible and its default is
unchanged. Pinned mode uses TLS 1.3 with mutual public-key authentication:
downstream authorizes upstream's key and upstream authorizes downstream's
key. It requires no CA or CN regex. An unknown mode, conflicting trust
settings, missing required trust store, or incompatible endpoint mode must
fail explicitly; no fallback to plaintext, unauthenticated TLS, or the
other trust mode is allowed. Pinned mode must not permit optional client
authentication.

### REQ-51.02 — Key-set generation command

A documented command must generate one or several independent key-sets for
upstream or downstream without starting the transfer service or contacting
a CA. Each set has a distinct key generated with cryptographically secure
randomness, its public export, fingerprint, and TLS certificate wrapper.
The command must verify consistency before reporting success, never
overwrite existing files silently, and exit nonzero on failure. Private
files must be owner-only on supported Unix platforms; private keys and
passwords must never appear in command output or logs. Supported algorithms
must follow the approved crypto profile; a FIPS-compliance claim requires
verification of the deployed module and mode, not just an algorithm name.

### REQ-51.03 — Manual provisioning and independent verification

Administrators must be able to copy the upstream public key and fingerprint
to downstream, and downstream's public key and fingerprint to upstream,
using ordinary OS file operations. Private keys stay on their owning
endpoint. Each endpoint must recompute the fingerprint and reject any
supplied fingerprint mismatch before accepting an entry. Both endpoints
must expose the same canonical fingerprint for optional verification over
an independent authenticated voice channel. Local fingerprint consistency
does not authenticate the initial copy: replacing both public key and
fingerprint must still be addressed by trusted provisioning or independent
verification. Trust-on-first-use is not part of this requirement.

### REQ-51.04 — Multiple peers, keys, and roles

Downstream must authorize multiple upstream identities, each with multiple
public-key/fingerprint pairs. Upstream must likewise support multiple
authorized downstream keys, including old/new keys for server rotation,
and multiple locally configured client key-sets with one explicitly active
identity key. Keys for the same peer inherit the same authorization.
Entries must not authorize the opposite role or unrelated identities.
Duplicate identical entries must not create duplicate authorization;
conflicting identity/role assignments for a key must be rejected.

### REQ-51.05 — OS file operations and explicit activation

Adding, replacing, or removing trust entries must be possible without a
management API. Administrators stage complete files under ignored temporary
names and atomically rename them into the trusted directory. File changes
alone do not activate new trust; startup or successful SIGHUP does.
Document the recognized files, staging convention, fingerprint format,
identity binding, permissions, and local private-key configuration.

### REQ-51.06 — Atomic configuration reload on SIGHUP

Both applications must re-read their configuration file on SIGHUP, then
reapply the existing environment/CLI precedence. A reload must prepare and
validate the complete TLS identity and trust-store snapshot before
atomically activating it. Concurrent handshakes must not see partial
updates. On invalid or unreadable configuration, keys, or trust entries,
retain the last valid snapshot and emit an explicit reload failure.
At startup, the same failures prevent startup. An intentionally empty
peer trust directory is valid and denies all peers; it differs from a
missing, unreadable, or malformed directory.

Authentication-mode changes require a restart and must be rejected on
SIGHUP without changing active state. Other settings outside the supported
reload set must likewise be reported rather than silently ignored or
partially applied. The implementation specification must enumerate that set.

The approved lifecycle test contract permits pinned-mode reload of only
`tcpTLSCertFile`, `tcpTLSKeyFile`, and `tcpTLSTrustedKeysDir`. Any other
resolved-setting change requires restart and must be rejected atomically.
Startup environment/CLI overrides are reapplied after reading the original
file. Manual preprovisioned rotation is tested in this batch; replacement
announcements remain a separate protocol batch.

### REQ-51.07 — TLS proof of possession and exact pin matching

Authentication must require TLS proof of possession of the private key
corresponding to an authorized public key. A public key or fingerprint
alone cannot authenticate a connection. Pin matching uses the leaf
certificate's SPKI, not its CN, issuer, filename, or whole-certificate hash.
In pinned mode, certificate chain, hostname, and certificate validity dates
do not establish authorization; replacing a certificate wrapper with one
containing the same authorized key must preserve trust. TLS protocol and
key-strength checks still apply. Optional trust-entry expiry, if configured,
must be enforced independently of the wrapper certificate.

Optional in-memory aging is separate from expiry: `tcpTLSPinIdleSeconds=0`
disables it; positive values remove idle overlapping peer pins after that
many seconds. Active sessions protect their pins; after the last session
closes, a new idle period starts. Always retain each peer's last successfully
used key (deterministic fingerprint ordering if no use/tie). Startup and
successful SIGHUP restore disk-backed pins and reset idle periods. Purging
must not alter disk, local private identities, or replay/recovery records;
automatic rotation must not implicitly restore other aged pins. Aged keys
fail full/resumed authorization until explicit restoration. Policy changes
require restart. This does not provide permanent revocation or time-based
trust-entry expiry.

### REQ-51.08 — Manual overlapping rotation without restart

An administrator must be able to add a replacement peer key, reload the
verifier, switch the owner's active key through configuration and SIGHUP,
confirm successful authentication with the new key, and finally remove the
old key and reload. Both authorized keys must work during overlap. Switching
an active identity must establish a connection with the replacement key;
existing sessions alone are not evidence of successful rotation.

This requirement does not introduce an exactly-once delivery guarantee:
TCP writes are not application delivery acknowledgments. Rotation must not
intentionally discard queued work, and delivery tests must measure loss
and duplicates rather than assume them from a successful handshake.

### REQ-51.09 — Client replacement announcement and authorization

When configuration reload selects a new upstream key, upstream must retain
access to the current identity long enough to send a structured key-exchange
request over TLS authenticated with the currently trusted old identity.
The request includes the new public key and fingerprint, protocol version,
rotation identifier, identity binding, freshness information, and proof of
possession of the new private key bound to the rotation request.
It must not contain a private key. Logs are audit output, never a source
of automatic authorization.

The approved protocol direction reuses the existing application message
framing and `TYPE_KEY_EXCHANGE`. Authenticated UDP uses an independent wire
protocol. Pinned rotation uses a distinctly identified, versioned payload
subtype, with request, acceptance, and rejection messages on the same
mutually authenticated pinned-TLS TCP connection. Requests identify old and
new fingerprints; the new-key signature binds the complete request.
The authenticated old key determines the local peer identity, not a
remotely claimed identity field. The existing short frame checksum is not
an authentication mechanism.

Pinned-rotation messages must be rejected on UDP, plaintext TCP, and CA-mode
connections, without invoking authenticated-UDP exchange processing or
changing trust. Server-key automatic rotation is not supported. The concrete
approved implementation contract is documented in
[PinnedRotation.md](../../docs/PinnedRotation.md): versioned bounded JSON,
connection-bound challenges, deterministic signed requests, durable records,
and fail-closed reconciliation of ambiguous incomplete intents. Upstream
exchange is opt-in (`tcpTLSRotationEnabled`, default false) to preserve the
existing manual workflow; downstream automatic authorization is separately
opt-in (`tcpTLSAutomaticRotation`, default false). Changing either policy
requires restart. Exhaustive acceptance is not implied by this implementation.

If the new key was manually preauthorized, downstream must confirm it.
Otherwise automatic authorization is permitted only under REQ-51.10.
If the old identity is unavailable/untrusted, or the request is rejected,
do not silently switch to the untrusted key: report the failure and retain
the active configuration. Initial pairing and recovery from compromise
require independent provisioning. Server-key rotation remains manual in
this requirement.

### REQ-51.10 — Optional automatic rotation policy

Automatic client-key authorization must be disabled by default and explicitly
enabled by downstream policy. It may authorize replacement keys only for
the already authenticated client's identity and existing permissions.
An untrusted peer, arbitrary identity claim, audit log, or new key alone
must never bootstrap trust. With the policy disabled, an unprovisioned
replacement must receive an explicit rejection and must not change trust.
The documentation must explain that compromise of an authorized old key
can also authorize a replacement under this policy; it is not independent
compromise recovery.

### REQ-51.11 — Durable exchange acknowledgment and crash recovery

Before reporting acceptance, downstream must durably and atomically install
the new public trust entry in the administrator-visible trusted directory,
then activate the validated snapshot. The directory remains the source of
truth; there must be no hidden permanent authorization bypassing it.
Upstream must persist its replacement private identity before requesting
rotation and switch only after an authenticated acceptance acknowledgment.
Both sides must retain the old key during overlap. Persistence failure
must not result in a success response or premature switch.

After interruption or restart, retrying the same request must be idempotent
and produce no duplicate entries or permissions. A lost acknowledgment must
not strand the client. Replays or concurrent requests must not restore
revoked keys, overwrite a different pending rotation, or change identities.
Replay/rotation state needed to enforce this must survive restart.
Automatic retirement of old keys is not required; administrator removal
and SIGHUP provide retirement.

### REQ-51.12 — Purge, immediate revocation, and TLS resumption

On successful downstream SIGHUP, pins absent from the trusted directory must
be removed from active authorization, including automatically installed
entries removed by an administrator. Immediately close connections
authenticated with removed keys. New, in-progress, and resumed handshakes
must not retain removed authorization. Apply equivalent server-pin removal
behavior on upstream. A connection authenticated with a retained overlapping
key must remain authorized.

A revoked old key must not authorize another rotation or reintroduce
itself. Legitimate reauthorization requires explicit administrator
provisioning. Reload must report revocation-related disconnects clearly.

### REQ-51.13 — Local trust protection and bounded input

Trusted directories, configuration, and private identities must not be
writable by unauthorized users. Reject insecure permissions on supported
Unix platforms, private-key material in public trust entries, unsupported
key algorithms, malformed entries, and path/symlink escapes outside the
configured trust directory. File discovery and network key-exchange parsing
must enforce documented size, entry-count, and per-peer rotation limits.
At every limit, reject excess input explicitly without partial activation.
Temporary files are ignored, not interpreted as trust entries.

### REQ-51.14 — Observability without disclosure

Generation, startup, reload, authentication rejection, rotation acceptance/
rejection, and revocation must provide actionable logs or command output.
Include peer identity where known, role, public fingerprints, rotation
identifier where applicable, and the reason/result. Successful reloads
report active peer/key counts and added/removed fingerprints. Never log
private keys, passphrases, session secrets, or transfer payloads as part
of key lifecycle events. Unknown presented fingerprints must not be
misrepresented as authenticated identities.

### REQ-51.15 — Scale and concurrency acceptance

Use a provisional acceptance baseline of 1,000 client identities with two
authorized keys each (2,000 pins). Pin lookup must use indexed key identity,
not reparsing/scanning every trust file per handshake. Reload and rotation
must remain safe during concurrent authentication, key exchange, and
transfer. Test the complete baseline and configured bounds without treating
it as a universal production capacity guarantee. A latency/memory budget
must be agreed before implementation performance acceptance.

### REQ-51.16 — Scope, compatibility, and design gate

Existing CA-based TCP tests and UDP/Kafka behavior must remain unchanged.
Certificate wrappers keep REQ-45 applicable; trust does not require an
issuer in pinned mode. REQ-46's TCP/UDP certificate reuse is not extended
to raw pinned-key or automatic-rotation support by this requirement.

REQ-58 defines a separate CA-issued credential lifecycle. It must not change
pin matching, automatically authorize newly issued keys in pinned mode, or
activate the pinned automatic-rotation protocol in CA mode.

Before executable tests or implementation, approve exact configuration
names, command/file formats, supported algorithm profile, reloadable
settings, network message framing/versioning, freshness/replay rules,
resource limits, and scale budgets. These are design decisions, not
already implemented interfaces. No production FIPS or post-quantum claim
may be inferred solely from choosing TLS or a Go default.

## REQ-52 — Optional OpenTelemetry log format

> Upstream, downstream, dedup, create, and resend must optionally write their
> internal application logs as OpenTelemetry Protocol JSON (OTLP/JSON), while
> retaining the current plain-text logging as the default.

* Status: **Implemented**.
* Implemented in: 0.1.14-SNAPSHOT
* Covered by: Go unit tests and TC-28
* Scope: Upstream, downstream, dedup, create, and resend. Kafka message
  payloads transferred through air-gap are not application logs and are
  outside this requirement. The `gaps` utility is outside this acceptance
  batch.

### REQ-52.01 — Opt-in format and backwards-compatible default

The current plain-text format must remain the default when no log-format option
is configured. Operators must be able to opt in to OTLP/JSON without changing
the application's delivery behavior, log level, or log destination. Existing
plain-text configurations must continue to work without modification.

The Go applications select the format with `logFormat=text|otel` or their
application-specific `AIRGAP_<APPLICATION>_LOG_FORMAT` environment variable.
The environment variable overrides the configuration file. Dedup selects an
OTLP-capable Log4j configuration; its existing PatternLayout configuration
remains the default.

An empty value is equivalent to the default `text` value. The aliases `otlp`
and `otlp/json` may be accepted for operator convenience, but emitted records
must still meet the same OTLP/JSON contract. Any other value must fail
explicitly; it must not silently fall back to text or emit a success-shaped
record.

### REQ-52.02 — One complete OTLP/JSON envelope per line

In OTel mode, every application log event emitted after the format has been
activated must be one complete UTF-8 JSON object on one physical output line.
Embedded quotes, backslashes, control characters, Unicode, and newlines in a
message must be JSON-escaped and must not split or corrupt the record.

Each line must use the OTLP JSON representation and contain exactly one
`resourceLogs` entry, one `scopeLogs` entry, and one `logRecords` entry. The
record must be independently parseable; consumers must not need records before
or after it to decode the envelope.

Bootstrap diagnostics emitted before an application has read and activated its
logging configuration may retain the default text format. Container-entrypoint,
JVM launcher, and Log4j status diagnostics are not application log events.

### REQ-52.03 — Resource and instrumentation identity

Every OTLP/JSON envelope must include these non-empty resource attributes:

* `service.name` — the emitting application (`upstream`, `downstream`, `dedup`,
  `create`, or `resend`);
* `service.instance.id` — the configured application instance ID when one is
  available, otherwise a stable hostname-based fallback for the process.

Every envelope must include a non-empty instrumentation scope name. Identity
values must be JSON-escaped and must not be inferred from the log message body.

### REQ-52.04 — Timestamp, severity, and body mapping

Each log record must include:

* `timeUnixNano` and `observedTimeUnixNano` as decimal-string Unix timestamps
  in nanoseconds;
* `severityText` preserving the application's effective level;
* the corresponding OpenTelemetry base `severityNumber`: TRACE=1, DEBUG=5,
  INFO=9, WARN=13, ERROR=17, FATAL=21;
* `body.stringValue` containing the complete formatted application message.

The two timestamps may be equal when the event is observed locally. They must
be positive and must not move an event into a different process run. Formatting
arguments must be resolved before the body is encoded.

### REQ-52.05 — Attributes and OTLP type fidelity

Application metadata must be represented as OTLP key/value attributes, not by
adding non-standard siblings to the OTLP envelope. String, integer, and boolean
attributes must use `stringValue`, decimal-string `intValue`, and `boolValue`
respectively, following protobuf JSON mapping for 64-bit integers.

Attribute keys within one record must be unique. Enabling OTel format alone
must not invent integrity or signature attributes. Optional hashing or chaining
may add documented `airgap.log.*` attributes, but signing and signature
verification are explicitly deferred to a later requirement.

### REQ-52.06 — Destination and transport boundary

OTel mode changes only the record encoding. Console output must remain console
output and a configured log file must remain the destination. Air-gap must not
open an OTLP network connection, require an OpenTelemetry Collector, buffer
logs for export, or change application exit behavior merely because OTel mode
is enabled. Once a record has been written to the selected stream or file,
shipping and retention are outside air-gap's responsibility.

The format-independent FATAL stderr echo required by REQ-63 is an explicit
exception to file-only output. It does not change the primary file's encoding
or create a second integrity-chain event.

Write or encoding failures must be reported explicitly through the existing
logging/error path. They must not be represented as successful OTLP events and
must not recursively loop forever.

### REQ-52.07 — Filtering, ordering, and concurrency

Existing log-level filtering must apply before encoding: filtered events must
not produce empty envelopes. Concurrent writers must produce complete,
non-interleaved JSON lines, with no lost or duplicated application event caused
by the formatter in the primary destination. The output order must be the
order in which the logging framework accepts records for writing.

Third-party library messages routed through the application's configured logger
must use the selected format. Direct output written outside the application
logging framework is outside this requirement and must not be mistaken for an
OTLP application record.

### REQ-52.08 — End-to-end acceptance

TC-28 must run the real packaged binaries and:

1. send exactly 100 Kafka events through upstream, downstream, and dedup;
2. deliberately filter part of the first transfer so the downstream result is
   incomplete;
3. use `create` to export the detected gaps, copy the resend file across the
   simulated boundary to the upstream side, and run `resend`;
4. verify that the downstream clean Kafka topic receives every recoverable
   event with no duplicates and that dedup reports the detected gaps closed;
5. inspect internal application logs from upstream, downstream, dedup, create,
   and resend and validate every REQ-52.02 through REQ-52.05 field and type,
   and the semantic attributes required by REQ-52.09;
6. prove the default separately in Go unit tests: without opt-in, the existing
   text format is retained and no OTLP envelope is emitted.

The resend-file copy must be an explicit host-side or Docker copy step; create
and resend must not share the same file path in a way that bypasses the
operational transfer the tools are intended to support.

### REQ-52.09 — Semantic attributes

A log record has two audiences. The body is written for a human. EventName and
attributes are written for a machine, and a consumer must be able to classify,
filter, and alert on a record without parsing the body.

Every application log record emitted in OTel format must carry:

* EventName — a non-empty first-class OpenTelemetry LogRecord field, serialized
  as `eventName` in OTLP/JSON. It identifies what kind of event the record
  describes and must not be duplicated in the attributes array. Names are
  hierarchical and come from a closed source catalogue.

A record must additionally carry, where applicable:

* `service.version` — the build version of the emitting binary, as a Resource
  attribute on every record. It must not be duplicated as a LogRecord
  attribute.
* `error.type` — required for a failed operation and absent on success. It must
  be predictable and low-cardinality; an arbitrary error message is not a type.
  The deprecated `error.message` and project-specific `event.result` attributes
  must not be emitted.
* Actual exceptions use an EventName ending in `.exception` and carry
  `exception.type` or `exception.message` plus `exception.stacktrace` when
  available. Ordinary Go errors are not automatically exception events.
  Recovery is represented by a distinct EventName such as
  `kafka.connection.restored`, not a success boolean.
* Domain attributes that make the event self-describing, such as the broker,
  topic, partition, offset, file path, configured setting, or failure type the
  message refers to. A value that is interesting enough to interpolate into the
  body is interesting enough to expose as an attribute. Where the OpenTelemetry
  semantic conventions define a name for such a value, that name must be used;
  otherwise the `airgap.` namespace applies.

Semantic attributes must not be emitted in text format. Text output is the
backwards-compatible default required by REQ-52.01, and it must remain
byte-identical whether or not call sites supply attributes. The integrity
attributes of REQ-52.05 are unaffected and keep their existing text rendering.

A call site must not be able to set an attribute in the reserved `airgap.log.*`
namespace. Those keys are produced by the integrity machinery, and an
application record must not be able to assert a hash, sequence number, or chain
value that the framework did not compute. Such attributes must be discarded
before the record is encoded, as must attributes with an empty key, and
duplicate keys must be reduced to their first occurrence so that the uniqueness
rule of REQ-52.05 always holds.

Kafka attributes must follow the targeted OpenTelemetry messaging conventions,
including `messaging.consumer.group.name`,
`messaging.destination.partition.id`, `messaging.destination.name`, and
`messaging.kafka.offset`. This requirement targets OpenTelemetry semantic
conventions 1.38.0; conventions marked Development may be migrated explicitly
when the project updates that target.

### REQ-52.10 — Optional signed log checkpoints

When `log-signing-cert`, `log-signing-key`, and a signer identity are
configured together with a hash chain, completed anchor records must carry an
Ed25519 signature over a canonical checkpoint statement. The statement must
bind the hash algorithm, anchor range, preceding and final chain values,
service identity, process start, run/segment/window identities, signer ID, and
public-key ID.

Every Version 1 chain step must bind the record's `timeUnixNano`,
`severityNumber`, and `severityText` in addition to its sequence number and
body hash. Changing the displayed event time or either severity representation
must therefore invalidate that record's chain value and every signed
checkpoint covering it. The body hash remains a digest of the UTF-8 body alone.
The byte encoding must be specified normatively as fixed-width big-endian
integers and length-framed UTF-8 strings, with an explicit table of protected
and unprotected OpenTelemetry fields.

The signing certificate must be dedicated to log signing, use an Ed25519 key,
and allow `digitalSignature`. The public-key ID must be the SHA-256 fingerprint
of the DER SubjectPublicKeyInfo. A verifier must resolve that ID through an
independently trusted key registry; a public key supplied only by the log
record is not trusted.

Signing is optional and must not change the text default or unsigned OTLP
output. A signing failure must be surfaced in the log output and must never be
represented as a valid signature.

A deterministic, public Version 1 test vector must publish every chain and
checkpoint input byte, intermediate digest, SubjectPublicKeyInfo key ID, and
Ed25519 signature. Independent Go producer and Python verifier tests must
reproduce it byte-for-byte. Test-only private material must be conspicuously
identified and must never be usable as a production default.

The format documentation must identify RFC 5848 as evaluated syslog-specific
prior art and must not claim compatibility with it. It must identify COSE Sign1
as a possible future versioned checkpoint container and RFC 3161 as the
external mechanism needed when independently trusted time is required. Neither
future mechanism may be inferred or silently applied to Version 1 records.

### REQ-52.11 — Signing-certificate lifecycle and authenticated rotation

The dedicated log-signing certificate may be self-signed and registered
explicitly, or issued by an organization CA. Provisioning must accept an
existing Ed25519 PKCS#8 private key and certificate without requiring the
service to generate or control the CA. The leaf certificate must meet
REQ-52.10, and an optional configured signing EKU and URI SAN signer identity
must be validated before activation.

The signing certificate and key paths, signer identity, and required EKU must
be reloadable from the service configuration on `SIGHUP`. Reload is atomic:
the complete candidate configuration must be read and validated before the
active signer changes. A missing, malformed, expired, mismatched, wrongly
identified, or otherwise invalid candidate must leave the old signer active
and must be logged as a failed reload. Re-reading an unchanged key is a no-op.

Before replacing one valid signer with another, the service must:

1. locally log a `log.integrity.signing_certificate.rotate` STATUS event that
   identifies the old and new key IDs, signer ID, certificate serial, and the
   new leaf certificate;
2. close a checkpoint window containing that local event and sign its anchor
   with the old key; and
3. only then activate the new key for subsequent checkpoints and send the
   byte-identical STATUS document downstream through the role's existing
   STATUS channel.

The certificate announcement must be in the hashed event body, not only in
uncommitted semantic attributes, so the old signature authenticates the exact
new certificate. A process crash at any point must not produce an announcement
signed by the new key that falsely claims authorization by the old key.
Services without an active old signer may install their initial signer during
startup, but cannot claim an authenticated key transition.

### REQ-52.12 — Automatic acquisition of signature evidence

For an operator report, the supplied Kibana query selects the case events; it
must not require the operator to discover or manually export checkpoint
records. For every selected chained event, the verifier must automatically
query the exact `airgap.log.run.id` and `airgap.log.window.id`, require an
exact, non-truncated result count, and retrieve the complete window including
its signed anchor. Automatically fetched records are evidence and must be
identified separately from the operator-selected case events in the report.

When an anchor uses a key that is not directly trusted, the verifier may
recursively retrieve the unique certificate-rotation window announcing that
key and verify its old-key-signed checkpoint. Expansion must be bounded by
unique run/window and key IDs, reject cycles and ambiguous announcements, and
fail closed on missing records, missing anchors, incomplete windows, unknown
keys, untrusted certificate chains, or search-result truncation.

Initial trust must come from outside the searched logs: either an independently
trusted `airgap-log-trust-v1` registry or a configured CA bundle. A certificate
or public key found only in an unsigned or unverified log record is not trust.
The credentials/configuration file may name these trust inputs so normal
operator use requires only the case query and report destination.

The case query must be expressible either as an Elasticsearch query-string
expression or as an Event Query Language query, so an operator can reuse a
saved search without rewriting it. Both forms must accept an optional
inclusive start and end timestamp. The EQL form must reject sequence results,
because every matching event must be verifiable individually. Time bounds and
the selection syntax apply only to the case query: automatic evidence
acquisition must remain unbounded in time, so a window or certificate-rotation
record outside the operator's time range is still retrieved and verified.

The completed report must verify, for every selected event and every fetched
evidence record, the body hash, chain value, chain continuity, checkpoint
statement, signing certificate identity and validity, and Ed25519 signature.
Changing a body, event timestamp, severity number, severity text, recorded
hash, chain value, checkpoint hash, signature, certificate announcement, or
required record must make the report fail.

Certificate validity must be evaluated at the signed anchor's protected event
time, not at report-generation time. A certificate that was valid at the
event time but has since expired must remain valid historical evidence and
produce a visible non-failing warning in both the event detail and summary. A
certificate that was not yet valid or had expired at the event time must fail
verification. Certificate parsing, chain validation, public-key extraction,
and Ed25519 verification must run in the verifier process rather than invoke
an external OpenSSL command.

Acceptance coverage must include the complete deployed query path, not only
mock search responses: a real Air-gap role must produce a signed window, the
preserved OTLP records and searchable integrity fields must be indexed into
Elasticsearch, the case query must select one event, and the verifier must
retrieve and validate that event's complete evidence through a real Kibana
console proxy. The same selection must also be proven through a real EQL
query. The test must retain altered-body, altered-hash, and
altered-signature indices as negative controls. Timestamp and severity
mutations must also be retained as negative controls.

### REQ-52.13 — Restricted log-file permissions

* Implemented in: 0.2.4-SNAPSHOT
* Covered by: Go logging test `TestSetLogFileUsesRestrictedPermissions` and Java
  `LogFilePermissionsTest`; supplied packaging and Log4j configuration.

Go applications must create log files with mode 0640 and newly needed parent
directories with permissions no broader than 0750. Opening an existing regular
log file must apply mode 0640, including when reopening after rotation. Failure
to create, open, or set the required file permissions must be reported.

Packaged systemd services must use `UMask=0027`. Supplied Java rolling-file
configuration must request `rw-r-----` permissions. These defaults do not
repair permissions on existing parent directories or replace deployment
ownership and access-control checks.

## REQ-53 — Graceful upgrade of legacy gap records

> After dedup is upgraded from a version that wrote gap records in the legacy
> JSON format (0.1.10-SNAPSHOT and earlier, key `topic_partition:windowMin`)
> to a version that writes the binary format (key `topic:partition:windowMin`,
> REQ-40), `create` and `gaps` must keep working against the same gap topic
> without manual cleanup, and no gap in a window still within the detection
> range may be lost.

* Status: **Implemented**.
* Implemented in: 0.1.17-SNAPSHOT
* Covered by: Go unit tests (`src/create`, `src/gaps`) and TC-41
* Notes: Legacy records are never compacted away by the new records because
  the key format differs. Legacy records of windows restored from dedup state
  are tombstoned when those windows are purged (REQ-54); records of windows
  purged before the upgrade remain until removed manually. Reported as LIA stream issue 8 (one ERROR per legacy record and
  run; gaps missing from `gaps.json`).

Acceptance criteria:

1. Legacy JSON records are read. Topic, partition, `window_min`,
   `window_max` and the relative `gaps` are taken from the JSON value, not the
   ambiguous legacy key, so topics containing `_` are handled.
2. Gaps from legacy records are included in the resend bundle as absolute
   offsets, merged with gaps from binary records for the same partition.
3. When a legacy and a binary record describe the same window, the binary
   record is used regardless of gap-topic partition or read order. A binary
   tombstone for the window also hides the legacy record.
4. Reading legacy records must not produce one log record per record. Each
   run logs at most one summary of legacy records (count and how many were
   superseded) and at most one ERROR summary of records that cannot be parsed
   at all; per-record details are logged at DEBUG only.
5. Acceptance must use a real legacy dedup build writing to Kafka, an
   in-place upgrade to the current dedup (same application ID and state), and
   the current `create`, and must include a window that exists only as a
   legacy record.

## REQ-54 — Bounded gap topic: tombstones for purged windows

> When dedup purges a window from its detection range (`MAX_WINDOWS`
> exceeded), it must delete that window's gap record by writing a tombstone,
> whether or not the window had gaps, so that the compacted gap topic holds at
> most `partitions × MAX_WINDOWS` live keys instead of one key per window ever
> seen.

* Status: **Implemented**.
* Implemented in: 0.1.17-SNAPSHOT
* Covered by: Java unit tests (`PartitionDedupAppTest`, `GapDetectorTest`),
  Go unit tests (`src/create`, `src/gaps`), TC-41 and TC-42
* Notes: Late arrivals for a purged window are not deduplicated, so its gaps
  are no longer resendable. `MAX_WINDOWS × WINDOW_SIZE` must cover the events
  per partition between a gap and the next resend bundle. Previously every
  window left a record behind and the topic grew without bound.

Acceptance criteria:

1. Purging a window writes a tombstone for `topic:partition:windowMin`, both
   for gap-free windows and for windows with missing offsets.
2. Purging a window with missing offsets logs one WARN with the number of
   missing offsets; purging a gap-free window logs at DEBUG only.
3. Purging a window that was restored from dedup state after an upgrade also
   tombstones its legacy key `topic_partition:windowMin` (REQ-53), once.
4. `create` and `gaps` treat tombstones as deletions, not parse errors, for
   both key formats, independently of read order.
5. With a compacted gap topic, the number of keys physically present after
   compaction and tombstone removal is at most `MAX_WINDOWS` per source
   partition, and `create` exports only the gaps of the active windows.

## REQ-55 — Upstream waits for Kafka at startup

> When upstream reads from Kafka (`source=kafka`) and the Kafka cluster is not
> reachable or not ready at startup, for example while the host is booting,
> upstream must wait and retry until Kafka answers instead of exiting, and must
> only exit on configuration, certificate or authorization errors.

* Status: **Implemented**.
* Implemented in: 0.1.17-SNAPSHOT
* Covered by: Go unit tests (`src/kafka` `startup_retry_test.go`,
  `src/upstream` configuration tests) and TC-43
* Notes: Before 0.1.17 upstream retried once after 5 seconds and then logged
  `[FATAL] [PANIC] Error creating consumer group client after retry`, so
  systemd restarted it. Downstream got the same behaviour for its producer in
  0.1.16 (TC-40); both now use the same error classification.

Acceptance criteria:

1. Unreachable brokers, refused connections, DNS failures and not-ready
   brokers/coordinators are retried indefinitely, with one WARN
   `Kafka consumer group client unavailable: ... Retrying in ...` per attempt
   and no FATAL or PANIC record.
2. The delay between attempts is `kafkaRetryInterval` milliseconds (default
   5000), configurable in the properties file,
   `AIRGAP_UPSTREAM_KAFKA_RETRY_INTERVAL` and `--kafkaRetryInterval`; values
   below 1 are rejected.
3. Configuration, TLS certificate, SASL authentication and authorization
   errors are not retried and stop upstream.
4. Once Kafka answers, the same process starts consuming and forwards events
   without a restart.
5. SIGINT/SIGTERM during the wait, including during an in-flight attempt,
   stops upstream cleanly with exit code 0.

## REQ-56 — Kafka outage during a run: recovery and grouped error logging

> When Kafka becomes unavailable while upstream and downstream are running,
> both must keep running and resume on their own when Kafka is back, upstream
> must report its Kafka status as running again, and errors that repeat for
> every message or retry must be summarized per cause instead of being logged
> once per occurrence.

* Status: **Implemented**.
* Implemented in: 0.1.17-SNAPSHOT
* Covered by: Go unit tests (`src/logging` `template_test.go`, `src/kafka`
  `getkafka_logging_test.go`) and TC-44
* Notes: Downstream cannot buffer events while its Kafka is down; events
  received during the outage are dropped and are recovered by gap detection and
  resend. Before 0.1.17 downstream logged one ERROR per dropped event, and
  upstream logged a status change for every Sarama log line (each carried a
  timestamp) and kept the error status after Kafka recovered.

Acceptance criteria:

1. The Go logger supports optional message templates whose placeholders are
   OpenTelemetry attribute keys. Records with the same severity, template and
   identity attributes are summarized every `AIRGAP_LOG_REPEAT_INTERVAL`
   regardless of their parameter values, and the summary shows the latest
   values. The error text is an identity attribute, so each distinct cause has
   its own count. Existing formatted calls are unchanged.
2. Downstream Kafka send failures, upstream consumer errors and startup
   retries, and upstream Kafka status changes use templates. Upstream status
   texts derived from Kafka client diagnostics do not contain the client's
   log timestamp (originally Sarama; the franz-go client keeps this contract).
3. Upstream sets its Kafka status to running when a consumer session starts,
   so it logs `Kafka status restored to running` and reports
   `kafka_status=running` in STATISTICS once Kafka is back.
4. During and after a 60-second outage, no process exits, restarts or logs
   FATAL/PANIC, and both a `source=kafka` and a `source=random` upstream
   deliver again through the same processes.
5. With the default repeat interval and 20 events/s, downstream writes at most
   60 send-failure lines for the outage. When repeated same-cause callbacks are
   observed, they are summarized; the exact callback and summary counts depend
   on the Kafka client retry behavior.
6. Downstream reports startup retry failures and clears the error after
   producer creation succeeds or a message is acknowledged. Each producer
   result channel has a single reader so status updates and logging observe
   every result rather than competing for it.
7. Upstream clears errors on consumer session establishment or message
   receipt. Kafka client diagnostic text remains logged but does not directly
   set connection health; absence of errors for a fixed time is not evidence of
   recovery. Actual consumer errors and failed operations remain observable.

## REQ-57 — Sender-authenticated UDP encryption

> UDP transfer must provide confidentiality and integrity, and downstream
> must authenticate each upstream to its intended recipient. A downstream
> must support multiple independently authorized upstreams. The protocol must
> work over a one-way diode and must not depend on a return path.

> **Directionality:** This is sender-authenticated encryption with
> recipient-key binding, not mutual authentication. The one-way link provides
> no proof to upstream that downstream possesses the recipient private key.

* Status: **Partially implemented; shipped profile differs from the original
  target below**.
* Implemented subset in: 0.2.4-SNAPSHOT
* Covered by: TC-60 and unit tests in `src/udpauth`, `src/internal/udpauthrt`,
  upstream, downstream, and resend. This is subset coverage, not acceptance
  of every criterion below.
* Scope: Upstream-to-downstream UDP data and protocol messages. TCP and Kafka
  security are unchanged.
* Relationship: This refines the UDP crypto profile in REQ-48. Existing
  unauthenticated or legacy encrypted packets must not be accepted when
  authenticated encryption is required. REQ-58 adds CA-issued identities and
  preprovisioned recipient certificates as an explicit trust option; it does
  not turn CA trust into exact-key pinning or vice versa.

### Shipped profile and remaining acceptance gaps

The following describes the current implementation, not fulfillment of the
stronger target in REQ-57.01 through REQ-57.09:

1. Authenticated UDP is opt-in on upstream, resend, and downstream, defaulting
   to disabled. An authenticated listener rejects legacy data and exchanges.
   The sender's full certificate subject DN is its identity; downstream
   requires an explicit CA or exact-leaf-certificate pin trust mode. Pin mode
   additionally requires a sender-DN allowlist. Sender DNs are not bound to
   permitted Kafka `sourceId` values.
   The sender encrypts to a provisioned recipient certificate; a one-way link
   cannot prove recipient availability or possession of its private key.
2. Traffic-key exchange uses RFC 9180 **HPKE Auth mode**, with
   DHKEM(P-256, HKDF-SHA-256), HKDF-SHA-256, and AES-256-GCM, using non-CA P-256
   leaf certificates permitting key agreement. Event fragments use
   AES-256-GCM. This is not the externally signed HPKE base-mode exchange
   required by REQ-57.02 and REQ-57.09; those criteria must not be marked
   satisfied by the current implementation.
3. STATUS is explicitly unauthenticated and unencrypted, size- and
   rate-limited, labelled unauthenticated downstream, and confined to the
   configured STATUS/internal topic. It must not change trust, keys, or data
   routing. This differs from REQ-57.03's authenticated-control target.
4. There is no UDP packet replay filter. Kafka deduplication can mitigate
   duplicate events but does not fulfill REQ-57.05's protocol replay-window
   criteria. Authentication does not establish exactly-once delivery.
5. Directory-based certificate selection, reload, rotation, CA/CRL and pin
   trust handling are implemented. Configurable expiry-age allowances can
   admit expired leaf certificates with warnings, so strict validity must
   not be assumed. Private keys currently support unencrypted PKCS#8 or SEC1
   PEM; encrypted private keys are rejected. Permission warnings do not
   establish REQ-58's encrypted-storage lifecycle.
6. `airgap-cert-subject CERTIFICATE` supplies a correctly escaped RFC 4514
   subject DN for provisioning; DN extraction is not trust verification.
   TC-60 exercises real authenticated delivery, rejection of legacy and
   untrusted senders, CA and pin modes, resend, and fixed/calibrated throughput.
   Unit tests cover additional certificate, session, and malformed-input cases.
   TC-60 does not itself cover rotation, expiry, imports, CRLs, or packet loss.

The detailed target below remains pending wherever it differs from this
snapshot; this update does not waive its security review or acceptance gates.
See the [UDP profile](../../docs/UDP-Sender-Authentication.md) for wire and
operational details. Draft features described there are not implementation
evidence; in particular, encrypted-key support is not shipped.

### REQ-57.01 — Peer identity and authorization

1. Upstream must encrypt only to the explicitly configured downstream public
   key. Downstream must accept packets only for an explicitly authorized
   upstream identity and signing key. A claimed `upstream_id`, network
   address, or key identifier alone must never grant authorization.
2. Downstream must be able to authorize multiple upstream identities, with
   separate key and session state for each. The same key must not implicitly
   authorize another identity or role.
3. Public-key identifiers are lookup hints, not proof of identity. Before
   accepting a key, each endpoint must verify its full cryptographic
   fingerprint and configured identity-to-key binding, or validate the
   certificate chain and peer authorization under REQ-58 in CA mode.
   A fingerprint collision or conflicting binding must fail closed.
4. UDP sender signatures should use the existing pinned-TLS peer identity key
   and trust binding when that key type supports the approved signature
   profile. The UDP signature must be domain-separated from TLS and every
   other protocol use. Reusing an identity key does not authorize a different
   peer, role, or protocol. If safe reuse cannot be demonstrated for the
   selected profile, the design must explain and minimize any additional
   signing-key provisioning.
5. Session-key protection must use a supported key-establishment or
   public-key-encryption key. The existing pinned-TLS ECDSA P-256 identity
   key is currently provisioned for signing; its certificate and private-key
   configuration do not automatically authorize key agreement. An EC key
   pair can technically be used for ECDH, but that is key agreement
   (`keyAgreement`), not certificate key encipherment (`keyEncipherment`),
   and reusing one private key for ECDSA and ECDH creates cross-protocol key
   reuse. The default design should use a distinct recipient key-agreement
   key pair, bound to the same independently trusted peer identity. Reuse of
   the existing identity key is permitted only if the certificate usage,
   implementation, and approved cryptographic profile explicitly support
   both operations and a security review accepts the cross-protocol and
   compromise risks; it must never be enabled merely by changing a
   certificate flag. The design must document the selected choice and its
   key provisioning and rotation.
6. Private keys must remain on their owning endpoint. Key generation,
   provisioning, supported key types, file formats, permissions, and
   independent verification of provisioned public keys must be documented.
   The protocol must not use trust-on-first-use.

### REQ-57.02 — Authenticated session-key exchange

1. Each session key must be generated from a cryptographically secure random
   source and be independent of all previous session keys. The selected key
   length and algorithms must meet the approved UDP cryptographic profile.
2. The session key must be protected for the intended downstream using
   RFC 9180 HPKE base mode under REQ-57.09 and authenticated by a signature
   from the authorized upstream private key. The protocol must use distinct
   signing and key-establishment roles, or document and validate a
   cryptographic profile that safely supports any shared key use.
3. The signature must cover an unambiguous, versioned, canonical encoding of
   the complete exchange, including the sender and recipient identities and
   key fingerprints, protocol and algorithm identifiers, session identity,
   key generation, and protected session key. It must be domain-separated
   from signatures used by other protocols.
4. Downstream must validate message size and format, authorization, signature,
   intended recipient, and freshness before installing a session key.
   Decryption of the protected key by itself is not evidence that the sender
   is authorized. Invalid, stale, or conflicting exchanges must not replace
   active state.
5. Repeated identical exchanges must be idempotent. Reuse of a session
   identity or generation with different authenticated content must be
   rejected and reported. Out-of-order exchanges must not roll back the
   accepted generation or prevent bounded acceptance of delayed data from a
   still-valid prior session.
6. Exchange messages must be retransmitted without a return channel, at a
   bounded and documented rate, so loss of an individual UDP exchange does
   not permanently prevent decryption. Retransmission must not be triggered
   without a bound by every received data packet.

### REQ-57.03 — Authenticated UDP packet format

1. Every data packet, including every fragment, must be protected by the
   selected authenticated-encryption-with-associated-data (AEAD) algorithm.
   The approved profile must specify the algorithm, key and tag sizes, nonce
   format, and per-key usage limits. Authentication tags must not be
   truncated unless the approved profile explicitly permits it.
2. Associated data must bind the protocol version, message type, authorized
   upstream and downstream identities, session identity and generation,
   Kafka topic, partition and offset, and fragment/message identity and
   position. Encoding must be canonical and unambiguous. Fields already
   present in the packet envelope must be authenticated in place, not copied
   into a second header solely to form associated data.
3. Downstream must authenticate every fragment before using its contents.
   Fragments from different messages, sessions, senders, or Kafka records
   must not be combinable into an accepted message. A message must not be
   forwarded or acted upon until all required fragments have been
   authenticated and reassembled consistently.
4. Status and other control messages that can affect application state must
   be authenticated. Plaintext or unauthenticated messages must not be
   accepted as a fallback when authenticated encryption is enabled.
5. The wire format must use the existing packet framing and Kafka identity
   fields wherever possible. A data packet must not repeat full peer
   identities, public keys, fingerprints, or algorithm descriptions that
   can be bound during provisioning or session exchange. It must carry only
   the compact session reference and nonce/sequence information needed to
   select the key, authenticate the packet, and ensure nonce uniqueness.
6. Before implementation, the approved design must state and measure the
   added bytes per packet and fragment, including the session reference,
   nonce/sequence field, and AEAD tag. It must define an overhead budget and
   test that budget at the supported MTU and fragmentation boundaries.

### REQ-57.04 — Nonce uniqueness and key usage limits

1. A nonce must never be reused with the same session key, including across
   concurrent sender workers, failed sends, SIGHUP reloads, or process
   restarts. Nonce allocation must be safe under concurrency and must not
   depend on packet delivery order.
2. Session-instance identifiers and counters must not collide or roll back
   while a key may still be used, including across concurrent senders,
   process restarts, and restored snapshots. The selected identifier width,
   generation strategy, and collision bound must be justified against the
   expected number of peers, rotations, and process starts. A 32-bit random
   session identifier is not sufficient. The wire representation should use
   a compact reference to the full session identity established by the
   authenticated key exchange.
3. The sender must rotate to a fresh session key before the nonce space or
   approved AEAD per-key packet, byte, or time limit is exhausted. If safe
   rotation is unavailable, encryption must stop and report an error rather
   than reuse a nonce or send plaintext.
4. The receiver must identify the exact session used by each packet and
   reconstruct or validate its nonce from authenticated protocol fields.
   Nonce and key-usage limits, including the action at their boundary, must
   be documented and testable.

### REQ-57.05 — Receive validation and replay handling

1. Downstream must authenticate a packet before delivering its plaintext to
   Kafka, gap detection, resend, status handling, or other application
   processing. Unknown sessions, unauthorized identities, malformed
   packets, and invalid authentication tags must be rejected without
   plaintext fallback.
2. Downstream must detect and reject replayed authenticated datagrams while
   tolerating UDP reordering within a documented, bounded acceptance window.
   Replay state must be isolated by authorized sender and session. Invalid
   unauthenticated packets must not advance or allocate replay state.
3. Rejected replays and authentication failures must not be treated as valid
   application events or refresh a session's retention lifetime. The replay
   horizon and behavior for packets outside the window must be documented.
4. Duplicate handling by Kafka identity or deduplication does not replace
   protocol-level replay handling. The system must not claim exactly-once
   delivery solely because packets are authenticated or replay-filtered.

### REQ-57.06 — Rotation and session retirement

1. Session-key rotation must not cause nonce reuse, downgrade, or an
   unbounded period in which old keys remain accepted. Downstream must allow
   a bounded overlap so delayed and reordered packets from a previous
   session can be handled.
2. Session retention must have a hard maximum lifetime measured from
   authenticated installation. Packet activity, including replayed packets,
   must not extend that maximum. Idle expiration may be used in addition to,
   but not instead of, the hard maximum.
3. The number of retained sessions must be bounded globally and per
   authorized upstream. Eviction and expiry must be deterministic and must
   not evict the only valid current session for an authorized peer without
   reporting the condition.
4. Long-term key or trust changes must be reloadable through the documented
   configuration mechanism. Reload must validate a complete new identity
   and trust snapshot before activation; a failed reload must report an
   error and retain the last valid snapshot. Rotation and revocation behavior,
   including any overlap, must be documented.

### REQ-57.07 — Resource limits and observability

1. Packet parsing, fragment reassembly, key-exchange processing, replay
   tracking, and session storage must have documented size, count, and
   lifetime limits. Unauthenticated input must not cause unbounded memory,
   CPU, file, or log growth.
2. Invalid packets and exchanges must be rate-limited or summarized for
   logging. Logs and statistics must distinguish missing sessions, rejected
   identities, invalid signatures/tags, replayed packets, and expired
   sessions without exposing private keys, session keys, plaintext payloads,
   or passphrases.
3. Counters for rejected packets and missing sessions must remain accurate
   under concurrent receive processing and must not be reset by log
   suppression.

### REQ-57.08 — Cryptographic specification and compatibility

**Experimental exception:** An explicitly selected, non-production hybrid UDP
prototype and its tests may be developed before design approval. It must warn
operators that it is unreviewed and must not be represented as satisfying
REQ-57 or approved for production. The review, specification, vectors and
other acceptance criteria below remain mandatory before production release.

1. Before implementation, the protocol specification must define the exact
   cryptographic algorithms, key roles and encodings, canonical wire format,
   nonce construction, counter boundaries, key-usage limits, session
   freshness rules, replay-window behavior, key-reuse analysis, per-packet
   overhead budget, and error handling. It must state security properties
   and non-properties, including whether traffic metadata is exposed.
2. The specification must include fixed test vectors for key exchange,
   signature verification, nonce construction, packet encryption and
   decryption, associated-data validation, fragmentation, and rejection of
   malformed or tampered inputs.
3. Enabling authenticated UDP encryption must be explicit. A configuration
   error, unsupported algorithm, missing key, failed key reload, or
   authentication failure must never cause a silent fallback to plaintext
   or a weaker authentication mode. Existing plaintext operation remains
   available only when explicitly configured.
4. UDP encryption must continue to work over a one-way diode and with
   multiple authorized upstreams. The change must not alter TCP TLS or Kafka
   security behavior.
5. The design review must explicitly approve which existing TCP pinned
   identity keys are reused for UDP signatures, what additional
   key-establishment material is required, and the measured wire overhead
   before executable testcases or implementation begin.

### REQ-57.09 — HPKE session establishment

1. Session-key protection must use
   [Hybrid Public Key Encryption (RFC 9180)](https://www.rfc-editor.org/rfc/rfc9180.html)
   in base mode, with an externally signed exchange as required by
   REQ-57.02. HPKE base mode alone must not be treated as authenticating
   upstream. HPKE authenticated modes must not be substituted by treating
   an ECDSA signing credential as an HPKE sender-authentication key.
2. Before executable testcases or implementation, approve one concrete HPKE
   suite, specifying its KEM, KDF, and AEAD identifiers, recipient public-key
   encoding, and certificate key-usage requirements. Use a maintained
   implementation with RFC test-vector coverage, not a custom reconstruction
   of HPKE primitives. Unsupported suites and incompatible recipient keys
   must be rejected explicitly without algorithm fallback or negotiation
   driven by unauthenticated input.
3. Use a fresh HPKE encapsulation for each new session exchange to protect
   the independently generated session secret. Retransmission must repeat
   the already-created signed exchange rather than reuse an HPKE context
   to encrypt new plaintext with reset sequence state. The outer signature
   must bind the encapsulated key, ciphertext, suite, and exchange metadata.
   HPKE `info` and associated data must bind the application protocol and
   canonical session context with documented domain separation.
4. HPKE protects the session secret, not the stream of UDP event packets.
   The event AEAD layer must use explicit packet sequence information and
   the nonce and replay rules of REQ-57.03 through REQ-57.05, independently
   of HPKE's implicit message sequence. Dropped or reordered datagrams must
   not desynchronize packet decryption.
5. Certificate validation, peer authorization, exchange freshness, session
   expiry, and replay handling remain application responsibilities. HPKE
   to a static recipient key must not be claimed to provide forward secrecy
   against later compromise of that private key: recorded exchanges and
   their event traffic may then be decrypted.
6. Acceptance vectors must cover the selected HPKE suite and the signed
   application envelope, including independent interoperability, wrong
   recipient keys, altered encapsulations/ciphertexts/context, invalid
   signatures, and duplicate exchanges. Wire-overhead accounting must include
   encapsulation, ciphertext tag, signature, and certificate-chain costs
   separately from per-event overhead.

## REQ-58 — CA bundles and unattended certificate lifecycle

> Administrators must be able to provision CA-backed credentials and scheduled
> downstream recipient public keys for at least five years of unattended
> upstream operation, without routine reprovisioning of upstream. This does
> not guarantee uninterrupted operation after compromise, clock failure, or
> a cryptographic vulnerability.

* Status: **Proposed lifecycle; not implemented as a complete requirement**.
* Scope: Certificate provisioning and lifecycle for CA-based TCP TLS and
  authenticated UDP under REQ-57. Existing pinned TCP behavior under REQ-51,
  Kafka security, and explicitly configured plaintext operation are unchanged.
* Notes: CA trust authenticates credentials, not unsigned plaintext events.
  UDP session establishment and packet authentication remain subject to
  REQ-57; no return channel across the diode may be assumed.
* Current boundary: Authenticated UDP already supports provisioned CA/pin
  directories, CRLs, and selection/rotation among installed certificates
  (REQ-57). This does not provide the provisioning command, upstream issuing
  intermediates, automatic local leaf issuance/renewal, or encrypted/hardware
  private-key storage required below. TC-60 and certificate unit tests must
  not be represented as five-year unattended lifecycle acceptance.

### REQ-58.01 — Provisioning command and trust hierarchy

1. A documented `air-gap-certificates.sh` command must support creating an
   offline root CA (`--create-root-ca`) or using an existing root/intermediate
   issuer (`--ca`), and producing role-specific upstream and downstream
   deployment bundles. Issuing requires access to the issuer's private key,
   not merely its certificate. The root private key must never be included
   in deployment bundles.
2. Operators must be able to configure one or more root or intermediate trust
   anchors. The command must validate issuer/key consistency, CA constraints,
   permitted signing usage, and the chain's validity and delegation limits
   before issuance. It must not issue outside the parent chain's validity.
3. Each upstream must receive a dedicated issuing intermediate with
   `pathLenConstraint=0`, permitted to issue leaf credentials but not further
   intermediate CAs. Downstream must bind that verified issuer to an
   authorized upstream identity and allowed roles; a valid chain or claimed
   CN alone must not permit impersonating another upstream.
4. Upstream leaf keys must be generated locally. Where centrally generated
   downstream keys are used, only downstream's private bundle may contain
   them. Public deployment bundles must contain no private keys, passwords,
   or issuer signing secrets.

### REQ-58.02 — Scheduled downstream certificates

1. The command must support an explicit UTC coverage interval (`--from`,
   `--to`), period (`--length`), overlap (`--overlap`), peer identity, and
   approved cryptographic profile. Calendar periods, interval endpoints, and
   overlap semantics must be defined unambiguously.
2. It must calculate the required certificate count and generate independent
   key pairs for every period, with continuous coverage of the entire
   requested interval. It must reject invalid intervals, gaps, impossible
   issuer lifetimes, excessive schedules, or unsupported algorithms.
3. Upstream receives the complete scheduled downstream public certificates
   and needed chain material. Downstream receives corresponding certificates
   and private keys, or uses a documented staged private-key installation
   workflow. Bundles must identify recipient identity, purpose, validity,
   and key fingerprint unambiguously.
4. The sender must select deterministically among valid authorized recipient
   certificates, preferring the latest `NotBefore`, with a documented stable
   tie-breaker. Downstream must support the corresponding overlapping keys.
   A compact recipient-key identifier in the authenticated session exchange
   must select the key directly; downstream must not trial-decrypt with all
   keys. This identifier need not be repeated in every data packet.
5. Certificate, issuer, and session expiry must have documented interaction:
   session validity must not silently extend expired credentials. Overlap
   must accommodate the configured clock tolerance and session transition
   period. If no usable recipient credential remains, fail explicitly
   without plaintext or expired-key fallback.

### REQ-58.03 — Local issuance and runtime renewal

1. On startup, upstream must generate fresh purpose-appropriate leaf keys
   and certificates using its deployed intermediate. It must also renew
   before expiry during continuous operation; renewal must not depend on
   restarting the process or contacting a CA across the diode.
2. Certificates must specify the approved identity, key usage, and extended
   key usage where applicable. TCP client authentication, UDP signing, and
   recipient key establishment are distinct purposes. A common issuing CA
   does not justify unsafe reuse of signing and key-establishment keys.
3. Renewal must activate complete validated credentials atomically, retaining
   the last valid credentials on failure while reporting the failure.
   Expiry must not be bypassed if renewal continues to fail. Key rotation
   must not intentionally discard queued events or reuse session nonces.
4. The unattended deployment horizon must fit within every necessary issuer,
   trust-anchor policy, and recipient schedule lifetime. Local leaf renewal
   must not be represented as renewing an expired issuing intermediate.

### REQ-58.04 — Validation, revocation, and secret protection

1. CA mode must validate chains, certificate signatures, constraints,
   validity, allowed algorithms, purpose, and locally authorized peer
   identity. It must not fetch arbitrary certificate URLs from untrusted
   input. Clock source, permitted skew, rollback handling, and behavior when
   time is unreliable must be documented and tested.
2. A documented local revocation mechanism must reject a compromised issuer
   or leaf and invalidate sessions authorized by it. Its activation and
   recovery procedure must work without online revocation services.
   An inaccessible upstream cannot learn of a compromised downstream key
   over a one-way diode; incident response may require reprovisioning it.
3. Issuer and recipient private keys must be protected by restrictive file
   permissions and encrypted storage or hardware-backed protection.
   Unattended unlocking must document where the unlocking secret is held.
   An encrypted password file stored with its decryption secret must not be
   claimed to protect against complete storage or endpoint compromise.
4. The lifecycle documentation must explain that installing every future
   private key together exposes future periods if those keys are stolen.
   Support staged installation of future downstream private keys, and
   document retirement of old keys, backups, and recoverability tradeoffs.
   Scheduled rotation alone must not be claimed to provide forward secrecy.

### REQ-58.05 — Transport integration and design gate

1. CA-issued TCP credentials must use explicit CA-based TLS authentication,
   with mutual authentication when required. Issuance must not authorize
   a new public key in pinned mode, change existing pins, or enable CA
   validation as a fallback after pin rejection. Existing pinned TCP
   generation, rotation, and authorization remain supported unchanged.
2. UDP must authenticate the signing certificate chain and signed exchange
   before accepting a session. Certificate chains and signatures belong in
   bounded session-establishment messages, not every event packet.
   Certificate trust must not be presented as authenticating unsigned
   plaintext events.
3. The approved cryptographic profile must specify algorithms and parameters,
   not only a generic key length. UDP recipient certificates must contain
   keys compatible with the selected HPKE suite under REQ-57.09; a TLS
   signing certificate or RSA key must not be assumed compatible.
   Evaluate exchange size, certificate-chain size, bounded fragmentation,
   CPU cost, and MTU behavior; RSA-8192 must not be selected merely because
   a larger number appears stronger.
4. Before executable testcases or implementation, approve exact command and
   bundle formats, algorithms, identity constraints, trust modes, validity
   and schedule rules, runtime renewal behavior, secret-unlocking mechanism,
   revocation and failure handling, and overhead limits. No implementation
   or existing acceptance coverage is implied by these requirements.

## REQ-59 — Bounded, transaction-safe dedup state

> Deduplication history must remain persistable as retained windows grow,
> and a committed event must not lose its duplicate history after a crash.
> Existing state must migrate without silently discarding received offsets.

* Status: **Implemented**.
* Implemented in: 0.1.18-SNAPSHOT
* Covered by: TC-46; Java unit tests `DedupPersistenceTest` and
  `GapDetectorStoreTest`.
* Notes: Complements REQ-4 (duplicate suppression) and REQ-54 (bounded external
  gap-topic keys). This requirement concerns the internal state changelog,
  not the size of individual gap-emission payloads.

Acceptance criteria:

1. A fragmented legacy detector larger than 1 MiB migrates to bounded state
   values and continues processing with dedup's default 1 MiB producer limit.
   The current layout uses bitmap blocks of exactly 8,192 bytes; metadata
   remains smaller and does not grow with the number of retained windows.
2. State updates, output and consumed input offsets participate in the same
   Kafka transaction. After a hard crash following commit, a fresh-directory
   changelog restore suppresses a delayed copy of the committed event.
3. If the crash occurs before commit, uncommitted output is aborted and the
   input is replayed. A `read_committed` consumer observes each event once.
4. Migration preserves received history and subsequent gap fills, writes the
   new state and tombstones the legacy detector key atomically. Filtered
   empty-payload events remain registered but are not forwarded.
5. New changelogs explicitly use `cleanup.policy=compact`, independently of
   broker defaults. An existing delete-only changelog is repaired to compact
   before processing; failure to verify or repair must not silently proceed.
6. Corrupt or incomplete state fails explicitly instead of creating an empty
   detector. Eviction removes the old window's state blocks while retaining
   duplicate history for active windows.

TC-46 exercises criteria 1–3 and changelog policies in Docker-backed Kafka.
The Java unit suite covers filtered offsets, corruption/incomplete state,
block boundaries, window ordering, gap fills and eviction. These tests do not
certify a production-scale soak or recover history already deleted by Kafka.

## REQ-60 — Upstream memory-throttle recovery

> Kafka admission paused by memory pressure must be able to resume when
> the excess memory is reclaimable, without restarting upstream or relying
> on another process to exit.

* Implemented in: 0.1.18-SNAPSHOT
* Covered by: TC-47, TC-48; upstream memory recovery and stall-alert unit tests
* Related: REQ-8a (memory bounds) and REQ-8c (watermark messages)

Acceptance criteria:

1. The default Go runtime memory target is below the admission resume
   watermark, leaving headroom for memory not accounted for by Go.
   Enabled targets at or above the resume watermark fail explicitly.
   Zero leaves the existing runtime limit unchanged. For Kafka input,
   startup and shutdown production checks warn when the enabled target is
   fewer than ten percentage points below the low watermark, or when the
   runtime-limit override is disabled. Warnings use the effective settings
   after file/environment/CLI overrides and remain visible at ERROR/FATAL
   log levels.
   The same checks warn independently when the high watermark is fewer than
   five percentage points above the low watermark, indicating insufficient
   hysteresis and potential pause/resume cycling.
2. Paused admission collects garbage and returns idle Go heap pages to the
   OS even without allocation-driven GC. Reclamation is shared across
   partition claims, never concurrent, and limited to once per second.
3. Admission resumes only when measured total memory reaches the low
   watermark. Persistent unreclaimable pressure remains bounded and the
   wait remains cancellable; it must not bypass admission or drop records.
4. In a real 1 GiB cgroup, 60 concurrent claim-like waiters recover after
   the same process accumulates reclaimable heap above the high watermark.
   No external helper releases the pressure to make recovery possible.
5. A preloaded backlog exceeding one million records across 30 partitions
   drains through both the immediate and delayed sending groups under the
   default memory settings. Both groups reach lag zero and TCP output
   contains at least the combined payload bytes, without restart, OOM or
   abandoned partition subscriptions.
6. A continuous memory pause emits a local WARN and a downstream `STATUS`
   after `memoryStallStatusIntervalSeconds` (default 60 seconds), repeating
   at that interval until recovery. The alert includes upstream identity,
   pause duration, measured bytes, limit, resume threshold and memory source.
   The timer resets on resume; independent short pauses do not accumulate.
   Zero disables periodic alerts; negative or overflowing durations fail
   startup validation. File, environment and CLI overrides are supported.
   Alerts are independent of statistics and Kafka health status; downstream
   routes them to its internal topic. Slow or failed delivery must not block
   reclamation, local warnings or cancellation. Delivery failures and skipped
   sends while a previous delivery is blocked are reported explicitly.

These checks do not prove that live Kafka buffers or unrelated processes
fit every memory budget. Reclamation cannot free live or non-Go allocations;
adequate fetch bounds and memory sizing remain necessary.

## REQ-61 — Interactive configuration generation and calibration import

> Operators must be able to generate mutually compatible component
> configurations, retain earlier generations, and use successful calibration
> measurements as editable defaults without applying failed measurements.

* Status: **Implemented**.
* Implemented in: 0.2.4-SNAPSHOT
* Covered by: TC-61; unit tests in `src/configure`, `src/cmd/airgap-configure`,
  and the component configuration-catalog tests.
* Related: REQ-22, REQ-57, REQ-62, and REQ-63.

### REQ-61.01 — Guided settings and compatibility

1. `airgap-configure [--minimal] [DIRECTORY]`, defaulting to `./tmp`, must
   require an existing readable/writable directory and reject an inaccessible
   directory before prompting rather than create it.
2. The utility must explain settings and defaults for upstream, resend,
   downstream, create, and dedup. Enter accepts the offered default; invalid
   values must be reported and offered for correction. Conditional settings
   must follow the selected transport and security mode.
3. Shared settings must be asked once and applied to the relevant components.
   Compatibility checks must cover transport/ACK choices, UDP identities and
   trust settings, receiver capacities, upstream/resend source identity,
   dedup subscriptions to downstream output, and the dedup/create gap topic.
   Role-specific differences must remain possible. Confirmed mismatches must
   be corrected before writing; unverifiable routing must produce a warning.
4. Fresh configurations must offer nonempty component-named identifiers:
   instance IDs `upstream-1`, `downstream-1`, and `resend-1`; Kafka group IDs
   `upstream-1`, `resend-1`, and `create-1`; and Kafka client ID `downstream-1`.
   Empty saved identifiers must receive the same prompt defaults. Nonempty
   saved identifiers and explicitly configured statistics intervals must
   remain unchanged. Upstream/downstream/resend statistics default to 60
   seconds, with explicit zero still disabling them.

### REQ-61.02 — Generations, precedence, and safe persistence

1. Defaults must come from each component's highest existing generated
   generation, even when component generation numbers differ. An unreadable
   or malformed selected file must fail explicitly, not cause fallback to an
   older generation.
2. When selected environment and properties files disagree, environment
   values take precedence according to the component's override semantics.
   Report disagreements without exposing secrets.
3. A completed session must write nine files using one new generation number:
   upstream, resend, downstream, and create each in `.properties` and `.env`
   form, plus `dedup-N.env`. The number is one above the highest existing
   matching generation, or 1 for an empty directory.
4. Generated files must have mode 0600 and must not overwrite existing files.
   Aborting the questionnaire writes no files. A write failure must report
   the error and clean up only files created by that attempt, reporting any
   cleanup failure.

### REQ-61.03 — Formats, inactive settings, and minimal output

1. Each generated Go-component properties or environment file must be usable
   independently. Environment files must use assignments accepted by bash and
   systemd `EnvironmentFile=`, quoting representable values correctly and
   reporting unrepresentable values.
2. Inactive conditional settings must remain recoverable using
   `# airgap-configure: key=value` comments, without activating them in the
   application. Preserve dedup's supported Kafka pass-through entries.
3. Both formats must group and order settings like the corresponding startup
   summary under REQ-63. Prompt order need not match output order.
4. `--minimal` must omit active and preserved settings equal to their defaults
   and omit empty section headings. Retain the empty-override opt-in and
   dedup Kafka pass-through entries; a later run must recover effective values.
5. Generated Go environment files must set
   `AIRGAP_<COMPONENT>_EMPTY_ENV_OVERRIDES=true`, allowing an explicitly empty
   environment value to replace a properties value. Installations without
   that opt-in retain their previous empty-value behavior; ordinary parameter
   validation still applies.

### REQ-61.04 — Calibration defaults

1. The interactive `calibration.file` prompt must accept validated version-1
   and version-2 results, including partial results. Select the applicable
   source topic and legacy TCP, confirmed TCP, or UDP profile according to the
   chosen transport and ACK mode.
2. Only successful profiles may supply tuning defaults. Failed/skipped
   profiles must produce warnings and leave existing/default settings intact,
   even when a failed profile contains diagnostic `values` and `events`.
   Imported defaults remain editable.
3. Invalid files must produce actionable errors and allow another path or
   continuation without import. A first run without calibration may proceed
   with defaults and a warning.

### REQ-61.05 — Native validation and coverage boundary

After saving, the utility must run the Go components' startup parameter checks
against both generated formats in isolated subprocesses, without starting
services. Inherited `AIRGAP_` variables must not contaminate those checks.
Validation failures must identify the file, exit nonzero, and explicitly state
that files were saved rather than claim nothing was written.

The utility must explain that checks run on the current machine, may
open/create configured log or output files, and do not test network
connectivity. Dedup receives wizard validation only, with that limitation
reported explicitly.

TC-61 verifies generations, permissions, minimal output, and real delivery
using generated upstream properties and downstream environment settings.
It does not launch dedup. Unit tests cover import, compatibility, quoting,
inactive-setting round trips, native-check behavior, and startup/output order.

## REQ-62 — Combined Kafka/UDP calibration and diagnostic results

> Operators must be able to measure their installation, observe calibration
> progress, resume successful stages after interruption, and inspect the best
> measured run even when a profile fails.

* Status: **Implemented**.
* Implemented in: 0.2.4-SNAPSHOT
* Covered by: TC-62; unit tests in `src/calibration`, upstream/downstream
  calibration tests, and `src/configure/calibration_test.go`.
* Related: REQ-61; operational guidance in
  [UDP calibration](../../docs/UDP-Sender-Authentication.md#calibration-options)
  and the [test environment](../env/README.md).

### REQ-62.01 — Roles, stage order, and safety boundary

1. `upstream --calibrate [PROPERTIES] [--options=FILE] [--output=FILE]` must
   coordinate trials with `downstream --calibrate [PROPERTIES]
   [--options=FILE]`. For each selected topic, stages run in order:
   `legacyTcp`, `confirmedTcp`, then `udp`. No single-stage mode is provided.
2. Trials must use the installation's Kafka connections, routing, and
   applicable TLS settings without rewriting its configuration files. A
   configured TCP TLS failure must not trigger plaintext fallback.
3. UDP must use the successful legacy TCP profile's Kafka poll and downstream
   batch settings, compare downstream worker counts, and finish with real
   Kafka-to-UDP-to-Kafka verification. If legacy TCP fails, UDP must be skipped
   with a reason; confirmed TCP remains a separately measured profile.
4. UDP calibration must warn that authentication, encryption, and compression
   overhead are not measured. Its recommendations are not a production
   capacity or zero-loss guarantee for authenticated/encrypted workloads.
5. Calibration must warn that it writes synthetic records to configured
   topics and can advance the configured consumer group's offsets. It is not
   a side-effect-free production probe.

### REQ-62.02 — Options and temporary helper control

1. JSON options must configure candidate values, topics, durations, drain
   periods, and helper connection/reconnection limits. Unknown fields,
   unsupported arguments, invalid values, and conflicting shared options
   must fail explicitly. The helper must reject `--output`.
2. Missing helpers and disconnected trials must be subject to the configured
   timeouts, with actionable errors rather than an indefinite wait.
3. The helper's control connection, default TCP 1236, is unauthenticated.
   Documentation must restrict it to a trusted isolated network and explain
   removing temporary firewall/container exposure after calibration.
   Normal non-calibration operation must not open this control listener.
4. The helper must stop on successful completion and identify upstream as the
   result-file owner. No separate downstream calibration result is required.
   The two-machine test launchers must document persistent host results and
   the temporary control and TCP/UDP data-port exposure.
5. Before waiting for upstream, the downstream helper must check that its
   configured data address and port can be bound for both TCP and UDP, and
   that its TCP control listener can be bound. If any bind fails, it must exit
   unsuccessfully with the affected purpose, transport, address, and cause.
   The data-port checks are transient; trial processes still handle bind
   failures if port availability changes later.

### REQ-62.03 — Verified measurements and recommendation selection

1. Trials must verify received logical records downstream, not infer delivery
   from successful send calls alone. A slow Kafka trial must continue while
   delivery progresses; the configured no-progress drain deadline determines
   a missing-record failure.
2. Kafka selection must compare repeated median verified throughput and
   prefer smaller settings within the configured near-best tolerance.
   Confirmed TCP must measure ACK modes and in-flight windows independently
   of the legacy TCP winner.
3. The UDP rate sweep must find loss-free measurements before the first
   lossy step and apply the configured safety margin. Worker selection must
   use loss-free runs, treating throughput within 1% as tied and applying the
   configured worker preference (fewer by default).
4. Missing records in final end-to-end verification must fail the UDP
   profile. Lossy diagnostic settings must never be labelled successful
   recommendations merely because they were the best available run.

### REQ-62.04 — Progress and trial diagnostics

Both upstream and downstream trial-start messages must include an approximate
percentage and run-wide elapsed time. The percentage uses started trials
against the estimated total implied by topics/options, with reused successful
work included; it remains below 100 while trials run. Retries may put the
estimate ahead of actual completed work.

After at least three completed trials, messages must include approximate time
remaining based on elapsed time per completed trial. Retries must not count as
extra completed work, and skipped/reused work must be excluded from remaining
steps. Downstream displays the timing snapshot supplied by upstream.

Trial warnings/errors from upstream and warnings from downstream must be
forwarded to calibration console diagnostics with severity, so ACK, Kafka,
and resource-pressure failures are not hidden by a final missing-record count.
The downstream helper must report the plaintext TCP listener warning and the
missing assigned-memory-limit warning once per helper run, rather than repeat
them for every trial. Other warnings and errors remain visible.

### REQ-62.05 — Complete and partial result ownership

1. Upstream alone must persist the result, as version-2 JSON with a `topics`
   object containing all three profile names for each selected source topic.
   Each profile must have `status` equal to `success`, `failed`, or `skipped`.
   Success requires valid `values`; failed/skipped profiles require a nonempty
   `reason`.
2. A complete result requires every selected profile to succeed. Complete
   output defaults to `./tmp/calibration.json`. Incomplete runs must exit
   nonzero and write the corresponding `.partial.json`, preserving any
   existing complete output.
3. Writes must replace files atomically with mode 0600. A fully successful
   run must remove its obsolete partial checkpoint.
4. New results/checkpoints must include informational `meta.UTC` with the first
   run's UTC timestamp ending in `Z`, and separate `upstream`/`downstream`
   machine objects. Each endpoint must report its own instance ID, hostname,
   configured interface/IP, version/build, OS/architecture, processor model,
   logical CPU count (`cores`), readable RAM in GiB (`RAM`), and exact total
   RAM bytes (`ramBytes`). Hardware collection must support Linux and macOS.
   CPU/RAM values describe the process/OS view, not physical core counts or
   container quotas. Downstream details must travel over the helper handshake;
   older helpers without metadata must produce a warning, not fail calibration.
   Prefer the configured
   interface's IPv4 address, falling back to IPv6; unavailable hostname/IP
   information must be omitted with a warning, not fabricated. Resume must
   preserve metadata, not reset creation time. Metadata must not influence
   tuning or be treated as an installation fingerprint. Readers must still
   accept existing files without metadata and older flat string metadata.
   Machine fields must be strings except positive integer `cores`/`ramBytes`.

The batch runner's version-1 `--save-calibration` output must also include
metadata: `UTC` save time, separate upstream/downstream container machine
snapshots collected during the Kafka preflight, and generator. The launching
machine's details belong in `runner`, never substituted for missing endpoint
data. Failed hardware/endpoint collection must warn and omit unavailable data.
Hostname resolution must prefer a usable non-loopback IPv4 address, then IPv6;
lookup failure must warn and omit unavailable information rather than prevent
saving measurements. Both schema versions must remain importable with or
without metadata, and the batch loader must preserve supplied metadata.

### REQ-62.06 — Checkpoints and resume

Successful profiles must be checkpointed before starting the next stage.
On the next invocation, upstream must validate the partial file beside the
requested output and reuse only successful profiles for the selected topics.
Failed/skipped profiles must be retried; a helper connection failure must
preserve earlier successes. A checkpoint-write failure must stop calibration.

An invalid checkpoint must stop startup without overwriting it. Reuse assumes
the same installation; no installation fingerprint is checked. Operators must
be told to move the partial file aside after installation/test-setting changes
to force fresh measurements. A complete output file alone must not trigger
automatic reuse.

### REQ-62.07 — Failed-profile best-run diagnostics

When a usable measurement exists, a failed TCP or UDP profile must retain the
best observed run's `values` and:

```json
"events": {
  "sent": 100000,
  "failed": 1,
  "percent": 0.001
}
```

`sent` counts logical records actually produced/sent in that run, not intended
records, UDP datagrams, or totals across trials. `failed` counts those not
verified downstream by the measurement deadline; it does not prove permanent
loss. `percent` must equal `100 * failed / sent`.

Best means lowest missing-record percentage, then highest verified throughput.
UDP diagnostics must describe the failed phase (rate sweep, worker comparison,
or final end-to-end check), not substitute an earlier successful phase.
Probe records, incomplete measurements, and rebalanced Kafka attempts must
not contaminate these counts. Failures before a usable measurement must not
fabricate diagnostic values or counts.

These profiles remain failed and cause a nonzero outcome. REQ-61 import and
checkpoint resume must never apply/reuse them as successes. Parsers must reject
unknown/duplicate keys, unsupported statuses, invalid profile values, and
counts inconsistent with the status or percentage calculation.

TC-62 verifies stage order, real delivery, unchanged installation files, TLS
failure without fallback, option conflicts, helper timeouts, and argument
rejection. Unit tests additionally cover progress/ETA, atomic persistence,
resume, malformed checkpoints, failed-run selection/counts, and safe import.
Neither test category certifies a particular Wi-Fi link or production load.

## REQ-63 — Grouped effective startup settings and visible fatal exits

> Operators must be able to find related effective settings together and see
> a fatal termination reason without having to discover the configured log file.

* Status: **Implemented**.
* Implemented in: 0.2.4-SNAPSHOT
* Covered by: upstream/downstream `TestGroupedStartupConfiguration`,
  `src/configure` test `TestGeneratedSettingsMatchStartupSections`, and logging
  tests `TestLogConfigurationOptionsShowsEffectiveValues` and
  `TestFatalConsoleOutput`.
* Related: REQ-22, REQ-29, REQ-52, and REQ-61.

Acceptance criteria:

1. Upstream, downstream, resend, create, and gaps must emit their effective
   startup settings in applicable named groups, placing related transport,
   Kafka/TLS, delivery/filtering, buffer/memory, recovery, UDP-security, and
   logging settings together. Upstream/downstream calibration must use the
   same summaries.
2. Logging settings must include level/file/statistics and applicable format,
   hashing, chaining, signing-certificate/key paths, signer identity, and EKU.
   Paths and public settings may be shown; private keys, passwords, and other
   secret values must not be printed.
3. Per-setting parsing and override traces must be DEBUG, while the final
   effective summary remains INFO. Grouping must not change override
   precedence, validation, warnings/errors, or effective values. When file
   logging is configured, the summary may be written there rather than to
   the terminal.
4. Generated upstream/downstream/resend/create properties and environment
   files must use the same applicable groups and order as their summaries,
   including shared logging settings. This does not impose that layout on
   dedup or change questionnaire order.
5. Across applications using the shared Go logger, a FATAL exit while file
   logging is active must write the fatal record to the configured file and
   echo a readable reason exactly once to stderr. Console-only logging must
   not gain a duplicate. This applies to `Fatal`, `Fatalf`, `Log(FATAL, ...)`,
   and `Panicf`; existing exit behavior must be preserved.
6. The stderr echo must not change structured file encoding or produce a
   second hash-chain/signature event. Nonfatal file records must not be
   mirrored by this mechanism. Supplied Java dedup Log4j configurations
   already provide console appenders; this Go mechanism does not replace them.

## REQ-64 — UDP encryption without sender certificates

> Operators must be able to opt into encrypted UDP without provisioning sender
> certificates, while retaining the existing authenticated UDP mode.

* Status: **Implemented and verified**; see TC-64.
* Related: REQ-7a, REQ-48, REQ-57 and REQ-58.

1. Upstream, resend and downstream must support an explicitly configured
   encryption-only UDP mode. The receiver's P-256 certificate or explicitly
   pinned P-256 public key is provisioned to senders; its matching private key
   remains on downstream. A sender certificate or private key is not required.
2. Use a maintained RFC 9180 HPKE base-mode implementation for traffic-key
   establishment and authenticated encryption for event fragments. Give this
   mode an unambiguous protocol discriminator and domain separation from the
   authenticated UDP mode. Existing authenticated UDP operation and wire
   compatibility must be preserved.
3. Encrypted modes must not silently fall back to plaintext or each other.
   Missing, invalid, wrong-type or mismatched key material must produce a clear
   error or pause and must not send plaintext. Default plaintext operation must
   remain unchanged. A downstream listener must be configured for exactly one
   of authenticated UDP and encryption-only UDP, rejecting the other mode.
4. Configuration and startup warnings must explain that anyone with the
   recipient public key can send messages, encryption alone does not identify
   a sender, and packet replay is not prevented. Deduplication has bounded
   history and is not a substitute for UDP-level replay prevention. Keep
   unauthenticated input subject to bounded resource limits.
5. Certificate provisioning must respect certificate validity and support the
   existing overlapping-certificate rotation behavior. Document how raw keys
   are provisioned and rotated: one raw key is active at a time, and rotation
   is coordinated manually. A raw public key has no certificate validity
   dates. Private keys and passwords must not be logged or sent upstream.
6. Document configuration for upstream, resend and downstream, including
   certificate and raw-key examples, compatible key types, independent public
   key verification and security limitations.

## REQ-65 — Post-quantum cryptographic support

> Before release 1.0, operators must be able to use reviewed post-quantum
> cryptographic protection across the application's cryptographic functions,
> including communications, authentication and signed logs.

* Status: **Draft; partially implemented, not production-approved**.
* Related: REQ-48, REQ-51, REQ-52, REQ-57, REQ-58 and REQ-64.
* Reference: [NCSC national recommendations for the transition to quantum-safe cryptography](https://www.ncsc.se/siteassets/publikationer/nationella-rekommendationer-for-overgangen-till-kvantsaker-kryptografi-2026_tga.pdf).

Partial implementation: TCP DEBUG handshake logs report the negotiated
key-exchange group. The optional `tcpTLSRequireHybridKeyExchange` policy
requires X25519MLKEM768 key exchange on TCP TLS. The separate
`kafkaTLSRequireHybridKeyExchange` property or the
`AIRGAP_KAFKA_REQUIRE_HYBRID_KEY_EXCHANGE` environment setting requires the
same key exchange for Go Kafka clients. Java dedup supports the environment
setting with a compatible SunJSSE JVM. CA-mode TCP and Go Kafka clients can
also require ML-DSA peer leaf certificates. Java dedup can require an ML-DSA
broker leaf with BCJSSE, independently or together with hybrid key exchange.
Classical CA signatures remain classical. Pinned TLS supports
explicitly provisioned ML-DSA-65 identities and rotation proofs; mixed trust
directories still authorize classical pins. Go log checkpoints support ML-DSA-65. These TLS settings do not
configure UDP; an independently selected, non-production experimental hybrid
UDP profile is also implemented. This does not complete REQ-65.

Local Go tests exercise CA and pinned TCP handshakes, classical-only rejection,
TLS configuration reload and Go Kafka client handshakes against a TLS test
peer. Java tests verify hybrid and incompatible handshakes with a supporting
SunJSSE runtime and rejection of unsupported runtimes. BCJSSE tests verify
ML-DSA broker enforcement and local Go mutual-TLS interoperability. TC-67 tests Go
upstream/downstream and Java dedup against a local hybrid-only Kafka listener
using classical certificates. These tests do not establish interoperability
with a deployed Kafka broker or prove a post-quantum CA chain. TC-68 exercises
ML-DSA-authenticated Kafka and hybrid mutually authenticated TCP through Java
dedup using a local BCJSSE broker and a classical CA.

The experimental UDP profile uses HPKE Base with hybrid MLKEM768-X25519
recipient key establishment and a separate ML-DSA-65 signature in
authenticated mode. TC-65 tests process-level delivery and resend. Its wire
protocol and provisioning are not production-approved; the design-review and
independent test-vector gates in REQ-57.08 and REQ-57.09 still apply. It
relies on the separate deduplication process for duplicate events; it does
not add the UDP replay window required by REQ-57.05 or prevent replay-related
resource consumption.

1. Inventory all application cryptographic uses and their dependencies.
   Specify reviewed post-quantum or hybrid profiles for key establishment and
   authentication, including exact algorithms, security levels, formats,
   protocol encodings, provisioning, rotation, revocation and interoperability.
   Assess symmetric encryption, hashes, key derivation and authentication tags
   against the intended quantum security level; replace them if needed rather
   than assuming every existing symmetric primitive is unsuitable.
2. Cover Kafka TLS for all applicable Go and Java components and
   upstream-to-downstream TCP TLS, including CA-verified and pinned modes.
   Address both key establishment and certificate/handshake authentication,
   including certificate chains, mutual TLS where configured, pinned-key
   generation and rotation proofs. Verify actual peer, TLS-provider, runtime,
   broker and certificate-authority support; a post-quantum key exchange alone
   does not establish post-quantum authentication.
3. Cover UDP encryption-only and sender-authenticated modes over a one-way
   link. Specify recipient key establishment and, independently, a reviewed
   post-quantum sender-authentication mechanism for authenticated mode.
   Address larger keys, certificates, signatures and exchanges, MTU and
   fragmentation, bounded reassembly, denial-of-service limits and performance.
   Encryption-only mode must not claim sender authentication or replay
   prevention.
4. Cover optional signed log checkpoints, including post-quantum signing,
   certificate validation, rotation and independently verifiable archived logs.
   Preserve the ability to verify previously generated classical signatures.
5. Keep existing classical and new post-quantum profiles explicitly selectable.
   A selected post-quantum profile must reject unsupported or mismatched
   algorithms and key material and must not silently downgrade to a
   classical-only profile or plaintext. Clearly identify any remaining
   classical authentication or external dependency; do not describe such a
   deployment as fully post-quantum.
6. Define and execute independent interoperability vectors, positive,
   negative and downgrade tests, key lifecycle tests, end-to-end tests and a
   security review before claiming support. Verify negotiated TLS key-exchange
   and authentication algorithms, not just TLS version or cipher-suite name.
   Document threat models, dependencies and limitations; availability of a
   cryptographic primitive alone is not sufficient.

### Current cryptographic inventory

Source inventory as of 2026-12-14, including the current working tree. This
identifies code paths and supported options, not the algorithms negotiated by a
particular deployment. Broker/JVM versions, TLS providers, deployed
certificates, CAs and external integrations have not been inspected or tested
for post-quantum support. The NCSC recommendations linked above have not yet
been assessed against this inventory.

| Area | Current use | REQ-65 assessment |
|---|---|---|
| UDP key establishment | Classical authenticated and encryption-only modes use CIRCL HPKE with DHKEM P-256/HKDF-SHA-256. The experimental hybrid profile uses HPKE Base with MLKEM768-X25519 and, in authenticated mode, a separate ML-DSA-65 signature. See [wire.go](../../src/udpauth/wire.go) and [pq.go](../../src/udpauth/pq.go). | The hybrid profile still needs independent interoperability testing and security review. Preserve encryption-only's stated replay and sender-authentication limitations. |
| UDP traffic protection and wire format | A random 256-bit traffic key protects data with AES-256-GCM and a 16-byte tag. Versioned exchanges carry suite identifiers and use bounded fragmentation/reassembly; the experimental hybrid encapsulation is larger than the classical one. See [sender.go](../../src/udpauth/sender.go), [wire.go](../../src/udpauth/wire.go) and [settings.go](../../src/udpauth/settings.go). | Assess AES, HKDF, tag length and key-use limits against the selected security target. Review the new encoding and limits, and measure MTU, loss, reassembly and resource usage. |
| UDP identities and trust | The classical profile uses P-256 sender and recipient keys. The experimental profile uses project-specific hybrid recipient keys and ML-DSA-65 sender certificates, with pin or CA trust and required DN allowlists. See [certs.go](../../src/udpauth/certs.go), [pq.go](../../src/udpauth/pq.go) and [trust.go](../../src/udpauth/trust.go). | Review provisioning, validation, revocation and rotation; check X.509, CRL, CA and library interoperability. A classical CA remains a classical trust dependency. |
| TCP TLS, CA mode | Upstream-to-downstream TCP uses Go TLS and X.509 CA verification, optionally with client certificates. The default configuration sets a TLS 1.3 minimum; named TLS 1.2 suites can also be configured. Key exchange and certificate/signature algorithms depend on Go, certificates and the peer. See [upstream adapters](../../src/upstream/adapters.go) and [downstream adapters](../../src/downstream/adapters.go). | Independently require and verify PQ-capable key exchange **and** peer authentication, including CA and optional client-certificate chains. A TLS version or cipher-suite name alone does not prove either. |
| TCP TLS, pinned mode and rotation | Pinned TLS requires TLS 1.3 and accepts ECDSA P-256 or ML-DSA-65 identities. The generator and client-key rotation support both, using SHA-256 SPKI fingerprints and a SHA-256 digest of the rotation message. See [pinnedtls.go](../../src/internal/pinnedtls/pinnedtls.go), [generate.go](../../src/internal/pinnedtls/generate.go) and [rotation_wire.go](../../src/internal/pinnedtls/rotation_wire.go). | Independently review and test PQ pin provisioning, rotation authorization, persistence, replay handling and classical migration. Mixed trust directories still authorize classical peers. |
| Go clients to Kafka | Upstream, downstream, resend, create and gaps use franz-go and can use Go TLS with a configured client certificate/key and CA. See [franz_client.go](../../src/kafka/franz_client.go) and [getkafka.go](../../src/kafka/getkafka.go). | Verify actual TLS group, handshake signatures, certificates and broker support in both directions. The configured Go toolchain includes hybrid key exchange support, but defaults may negotiate classical algorithms and do not establish PQ authentication. |
| Java dedup to Kafka | Kafka Streams accepts Kafka SSL/SASL configuration and delegates security to the Kafka client and Java provider. See [PartitionDedupApp.java](../../java-streams/src/main/java/nu/sitia/airgap/streams/PartitionDedupApp.java) and [pom.xml](../../java-streams/pom.xml). | Inventory and test the actual deployed Java runtime/provider and broker, TLS groups, authentication, certificates and configured SASL mechanism. Java primitive availability alone does not establish TLS interoperability. |
| Log integrity and signed checkpoints | Optional Go log hashing/chaining supports SHA-256/384/512 and SHA3-256/384/512. Checkpoint signatures support Ed25519 and ML-DSA-65 keys/certificates with SHA-256 SPKI key identifiers. See [integrity.go](../../src/logging/integrity.go) and [signing.go](../../src/logging/signing.go). | Assess the configured hash's collision/security strength and review the PQ signature and certificate profile. Preserve algorithm identification, rotation and verification of archived classical logs. |
| Independent log verification | Documented Python tools verify log chains, signatures and certificate paths, including Ed25519 and ML-DSA-65 signatures. See [verify_integrity_report.py](../../tests/env/verify_integrity_report.py), [verify_signed_anchor.py](../../tests/env/verify_signed_anchor.py) and [Logging.md](../../docs/Logging.md). | Validate trusted-key metadata, certificate handling and independent interoperability vectors; retain legacy verification. |
| Encrypted private-key files | Shared key-loading code supports PKCS#8 PBES2/PBKDF2 with HMAC-SHA-1/256/384/512 and AES-CBC, plus legacy OpenSSL PEM using MD5-based derivation and AES-CBC or 3DES-CBC. It is reused by Kafka, TCP TLS and UDP certificate loading. See [getkafka.go](../../src/kafka/getkafka.go) and [certs.go](../../src/udpauth/certs.go). | Assess password strength, KDF parameters, encryption and PQ-key file interoperability. Legacy compatibility algorithms are not a PQ protection profile; decide migration and continued read compatibility separately. |
| Framing checksum | The non-UDP-auth framing protocol uses the last two bytes of MD5 encoded as four hex characters as a per-fragment checksum. See [formatter.go](../../src/protocol/formatter.go) and [parser.go](../../src/protocol/parser.go). | This is a 16-bit error-detection checksum, **not** authentication or tamper resistance; its wire compatibility and purpose should be evaluated separately from PQ cryptography. |
| Tooling, examples and tests | Pinned-key generation supports P-256 and ML-DSA-65; documentation and test certificate generators also include RSA, P-256 and Ed25519 examples. See [generate.go](../../src/internal/pinnedtls/generate.go), [Kafka-encryption.md](../../docs/Kafka-encryption.md), [UDP-Sender-Authentication.md](../../docs/UDP-Sender-Authentication.md) and [generate-kafka-certs.sh](../../tests/env/generate-kafka-certs.sh). | Extend PQ-capable provisioning, fixtures and negative tests; supply independent interoperability vectors. Verify external CA and tooling support rather than assuming it. |

**Unprotected paths:** plaintext UDP/TCP configurations remain available;
UDP STATUS packets are unauthenticated and unencrypted even in encrypted UDP
mode. The calibration control connection is unauthenticated, and UDP
calibration trials deliberately disable UDP authentication and encryption.
See [wire.go](../../src/udpauth/wire.go), [downstream calibration](../../src/downstream/calibrate.go)
and [trial.go](../../src/calibration/trial.go). These are not PQ-protected
paths and must not be included in a blanket PQ-security claim.
