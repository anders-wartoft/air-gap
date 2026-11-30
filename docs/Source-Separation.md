# Source Separation of Multiple Upstreams — Design Proposal

Status: **Reviewed — direction agreed, decisions recorded below** (2026-11-25)
Origin: tester feedback on partition multiplication and dedup instance count.

## Background — how separation works today

Every event is tagged upstream with its origin `topic`, `partition` and
`offset`, and that triple is the identity used end to end:

* Downstream writes each event to the raw topic **at the tagged partition
  number** (manual partitioner).
* The deduplicator keys its gap state on the embedded
  `topic_partition_offset` id — *not* on the raw topic it read the record
  from.
* `create`/`resend` use the same triple to identify missing events.

When several source systems have the **same topic name and the same
partition numbers** (ten LIA clusters that each have `export` with
partitions 0–29), their ids would collide. The current answer is
`partitionStartValue`: each upstream shifts its partition numbers into a
disjoint range (0–29, 30–59, …), and the raw topic downstream must have
enough physical partitions to cover the highest shifted number.

Alternatively, sources can be separated by topic name today:
`topicTranslations` in each downstream maps the incoming topic to a
per-source raw topic, and the deduplicator merges them via a
comma-separated `RAW_TOPICS` list. To settle how this behaves: the
deduplicator's gap detectors are keyed by the **embedded id's** topic and
partition — the code comment reads "always use topic from event key, not
RAW_TOPICS". Several raw topics are merged into one stream, but they
deduplicate *as if they were one* only when their embedded ids collide,
i.e. when the source topic names (and partitions) are identical. Sources
whose embedded topic names differ keep independent gap state even inside
one raw topic. Both observations are therefore true: the raw topic name
plays no part in the identity, and identically named source topics do
collide — which is exactly the case this proposal fixes.

## Problems

Reported from staging, with a 30-partition `export` and planned support
for up to 10 source systems:

1. **Partition multiplication.** 10 × 30 = 300 physical partitions in the
   raw topic, mirrored by the Kafka Streams state changelog
   (`dedup-gap-app-gap-tracker-store-changelog`) and the gaps topic —
   roughly **900 partitions** in a standard installation, repeated again
   for every additional downstream.
2. **Dedup instance count and memory.** The documentation recommends "at
   least as many deduplication instances as partitions", which at 300
   partitions reads as an absurd fleet. Memory sizing guidance
   (~300 MB per partition) multiplies the same way. This is inefficient,
   hard to resource-cap, and against convention; administratively a single
   instance would be simpler.
3. **Operator-coordinated configuration.** `upstream_id` /
   `partitionStartValue` are values the user must set correctly by hand.
   A forgotten or duplicated value causes silent overlap: events from two
   sources deduplicate against each other and are dropped as "duplicates"
   with no obvious error. Changing the partition count of a source topic
   after deployment breaks the ranges in ways users are unlikely to
   notice or understand.

## Goals

* One (or few) deduplicator instances per site, sized by throughput, not
  by partition count.
* Per-source raw topics sized independently — a small source can have 3
  partitions while a large one has 30.
* No operator-coordinated numeric ranges; adding a source must not be
  able to silently collide with an existing one.
* New sources attach without reconfiguring or restarting the
  deduplicator, and **downstream needs no knowledge of the upstream
  side** — sources are handled dynamically from the arriving ids.
* Deduplication stays clusterable: all instances share one Kafka Streams
  application id (default `dedup-gap-app`, deployed e.g. as
  `stream_dedup`), so standby instances join the same group, share
  partitions and take over on failure. Pattern subscription preserves
  these group semantics.
* A simple, loud failure on protocol mismatch. Mixed-version operation
  across the diode is explicitly *not* a goal: upgrades stop both sides
  before starting the new binaries, so the protocol can be optimized in
  one step.

## Non-goals

* Changing the exactly-once model (at-least-once transport + dedup to the
  clean topic) or the gap/resend workflow.
* Changing the wire protocol, clean-topic, gap-topic, state-store or
  resend-bundle formats in any scheduled phase.

## Proposed plan

### Phase 0 — documentation and defaults (no code)

1. Soften the instance guidance in
   [Deduplication.md](Deduplication.md): fewer instances than partitions
   is fully functional; size by throughput and state memory. One instance
   per site is a reasonable starting point at the measured rates
   (~22,000 events/s over a paced diode).
2. Document that partition counts are per-deployment choices. The
   10 × 30 example is a worst case, not a default: a site with one source
   and 10 partitions has 10-partition raw/changelog/gaps topics and no
   multiplication at all.
3. Document the per-source-topic pattern (`topicTranslations` +
   `RAW_TOPICS` list) as the preferred separation when source topic names
   differ, with `partitionStartValue` only for identically named sources.

### Phase 1 — `sourceId` as a topic prefix (one small release)

The entire separation problem reduces to one mechanism: **upstream
prefixes the embedded id with a configured source id**, keeping `_` as
the one delimiter. An upstream with `sourceId=lia01` tags events as
`lia01_export_0_42` instead of `export_0_42`. The split count of the id
identifies the format: **4 parts = source-prefixed, 3 parts = legacy** —
unambiguous because `_` is effectively reserved already (the dedup
processor treats any key whose split count is not exactly 3 as a
non-standard passthrough). Everything else follows from existing
behavior:

1. **Upstream**: new `sourceId` configuration (default empty = today's
   behavior, byte-for-byte). When set, every embedded id — event tags,
   lost-event guards, filtered empty events — becomes
   `<sourceId>_<topic>_<partition>_<offset>`, and the topic written over
   the diode becomes `<sourceId>_<topic>` so each source lands in its own
   raw topic. Identity collisions between sources become impossible
   without coordinating any numeric ranges. Startup validation rejects
   `_` in `sourceId` **and in topic names** (Kafka permits `_`, but such
   topics already bypass deduplication silently today — making this an
   explicit startup error fixes a latent silent-loss trap). The id must
   be unique per site — a duplicated id merges two sources' identities,
   the same failure mode as a duplicated `partitionStartValue` today, so
   choose recognizable names (`lia01`) rather than random numbers.
2. **Downstream**: no per-source configuration — sources are handled
   **dynamically** from the arriving ids, so downstream knows nothing
   about the upstream side. The existing translation fallback already
   writes unknown topics under their embedded name, so each source lands
   in its own raw topic (`lia01_export`), sized to that source's real
   partition count. `topicTranslations` optionally renames
   (`lia01_export` → `transfer-lia01`). A raw topic that does not yet
   exist is created on first contact with a configured default partition
   count, and expanded (`CreatePartitions`) if a higher tagged partition
   later arrives. **Create/alter permissions are verified at startup**:
   on rejection downstream logs Kafka's error verbatim and terminates
   (decision 4) — a mid-run creation failure (only possible if ACLs
   changed after startup) is logged as an error and that source's events
   are dropped, without taking the process down.
3. **Deduplicator**: accept ids with a split count of 3 (legacy) **or 4**
   (source-prefixed); for 4 parts the detector key's topic component is
   `sourceId_topic`. State-store keys and gap-record formats are
   unchanged — the source id simply becomes part of the topic string.
   Components that parse ids from the right (`gaps`, `create`, the
   lost-event store) need no change at all. The other addition is
   optional **pattern subscription** (`RAW_TOPIC_PATTERN=lia.*_export` or
   a prefix convention), so new sources are picked up without
   reconfiguration or restart. The static `RAW_TOPICS` list remains
   supported.
4. **`create`**: unchanged. Gap records already carry whatever topic
   string the deduplicator saw.
5. **`resend`**: detects the format by split count and strips the
   `sourceId` prefix from bundle topics to find the real upstream topic —
   the only component that needs the mapping, because it is the only one
   that talks to the source cluster again.
6. `partitionStartValue` remains supported but documented as deprecated
   for new installations.

What this *avoids* compared with earlier drafts: no wire-protocol change,
no state-store key migration, no new gap-record or resend-bundle format,
no source announcements, no topic auto-creation machinery. Old and new
records coexist trivially — the split count distinguishes the two id
forms, and a 3-part id is simply a different identity, handled by the
same code paths.

Cost: the frame carries a slightly **longer** topic string
(`lia01_` ≈ 6 bytes per event, about 1 % of a 600-byte event). The
tester's frame-shrinking idea is deferred to Phase 2 and only needed if
measurements show this matters.

Effect on the reported numbers: 10 sources sized 30+10×9 partitions give
raw topics totalling 120 partitions instead of 300, changelog/gaps mirror
the actual total, and one dedup instance subscribes to all of them by
pattern. A typical 1–2 source site runs tens of partitions, not hundreds.

### Phase 2 — optional frame optimization (deferred)

Replacing the embedded topic string with a compact binary `source_id` —
for example a configured `u32`, 4 bytes and trivially parseable — plus a
source-announcement control message (so downstream can recover topic
names) remains possible later, behind an explicit protocol version
marker. The id must still be configured rather than random: a collision
merges two sources' identities silently, which is the failure mode this
design exists to eliminate. Upgrades take down both sides of the diode
before starting new binaries, so dual-version acceptance is not required
*on the wire*; Kafka data at rest still spans the upgrade (see
[Compatibility and migration](#compatibility-and-migration)). This phase
is **not scheduled**: it saves a few bytes per event at the price of
reintroducing announcements and id-to-topic mapping, and should only be
revisited if frame-size measurements justify it.

## Compatibility and migration

* Phase 1 is config-opt-in and changes no formats. Existing deployments
  (single source, or `partitionStartValue` ranges) run unchanged.
* **Upgrade the deduplicator (and `create`/`resend`) before enabling
  `sourceId` on any upstream.** Current dedup versions forward ids with a
  split count other than 3 to the clean topic as a "non-standard key
  passthrough" — *without* deduplication or gap detection. A 4-part id
  reaching an old dedup would silently skip exactly-once processing.
* A site migrates by: upgrading dedup/`create`/`resend` → setting
  `sourceId` per upstream (both sides of a link restarted together so the
  raw topic switches cleanly) → pointing dedup at the new topics (list or
  pattern) → removing `partitionStartValue` once the old raw topic has
  drained past retention. Pre-upgrade records keep their 3-part
  identities: the split count tells every reader which form it holds, and
  both forms flow through the same code paths. Gap state for the old
  identities ages out through the normal window purge/tombstone
  mechanism.
* If Phase 2 (frame optimization) is ever scheduled, it changes the wire
  format in a single step: stop upstream and downstream, deploy both new
  binaries, start downstream, then upstream. No dual-frame operation on
  the wire; a version mismatch is logged explicitly. Kafka data at rest
  still spans that upgrade, so the deduplicator must consume pre-upgrade
  raw records and `create`/`resend` must read pre-upgrade gap records
  until the backlog drains past retention — the same precedent as
  `create` accepting legacy dedup 0.1.10 JSON gap records today.

## Required Kafka permissions

For deployment automation (ACLs per process principal; verify against the
deployed release — the dedup entries reflect exactly-once v2 and the
gap-topic repair feature):

| Process | Resource | Operations |
|---|---|---|
| upstream | source topics (literal or prefix) | `Read`, `Describe` |
| upstream | groups `<groupID>-<sendingThread>` (prefix `<groupID>-`) | `Read` |
| downstream | raw topics (prefix, e.g. `lia` or the translation prefix) | `Write`, `Describe` |
| downstream (dynamic creation) | raw-topic prefix | `Create`, `Alter` (partition expansion) |
| downstream (if `internalTopic` set) | internal topic | `Write`, `Describe` |
| dedup | raw topics (prefix) | `Read`, `Describe` |
| dedup | `CLEAN_TOPIC`, `GAP_TOPIC` | `Write`, `Describe` |
| dedup (gap-topic verify/repair) | `GAP_TOPIC`, state changelog | `DescribeConfigs`, `AlterConfigs`; `Create` for a missing gap topic (plus source-topic `Describe` for the partition count) |
| dedup (Kafka Streams internals) | topics `<APPLICATION_ID>-*` (changelog/repartition) | `Create`, `Read`, `Write`, `Describe` |
| dedup | group `<APPLICATION_ID>` (default `dedup-gap-app`) | `Read`, `Describe` |
| dedup (exactly-once v2) | transactional ids `<APPLICATION_ID>-*` | `Write`, `Describe` |
| create | `GAP_TOPIC` | `Read`, `Describe` |
| resend | source topics | `Read`, `Describe` |

## Decisions (2026-11-25)

1. **Single clean topic.** `export` stays one topic, as in the tester
   proposal; current consumer contracts are preserved and the source
   remains recoverable from the record.
2. **One Kafka Streams application id** across all sources. Simpler
   configuration is preferred over rebalance isolation; per-prefix ids
   are not pursued.
3. **Sizing test confirmed.** Phase 1 includes a sizing test with
   10 × small topics to validate state-store memory under many
   low-volume sources (windows are per-(raw topic, partition); the
   compressed-bitmap work reduces the footprint).
4. **Auto-creation is attempted, with fail-fast at startup.** In hardened
   environments Kafka rejects creation on permissions; downstream writes
   Kafka's error to the log and terminates. Verification happens during
   startup so a permission problem can only ever stop the process at
   startup, never mid-run. Sites that forbid creation entirely pre-create
   the topics instead. (In the simplified Phase 1 this applies to the
   per-source raw topics named by the embedded prefix; the
   announcement-driven creation machinery only exists in the deferred
   Phase 2.)
