# Source separation

Source separation is implemented behind opt-in settings. Keep it disabled in
production until the full Linux test suite and site migration checks pass.
This document supersedes the earlier design proposal.

## Flow and identity

An upstream configured with `sourceId=133742` tags a record from `transfer`,
partition 0, offset 42 as `133742_transfer_0_42`. Downstream creates
`raw-133742-transfer` and writes it to partition 0. Another upstream with
`sourceId=987654` uses `raw-987654-transfer`, even when its topic, partition
and offset are identical.

The deduplicator discovers raw topics by prefix, keeps separate state for each
source/topic/partition, and writes unique events to the existing single clean
topic. The source ID remains in the Kafka record key. Normal records, encrypted
records, filtered empty events, lost-event guards and resends use the same
identity. Empty events fill the sequence without being forwarded to the clean
topic.

Source IDs and source topic names must not contain underscores. This migration
assumes existing underscore-containing source topics have been renamed first.
The frame, gap payload and resend bundle formats do not change: a gap's topic
component becomes `133742_transfer`, rather than `transfer`.

## Upstream configuration

```properties
source=kafka
sourceIdEnabled=true
sourceId=133742
topicPattern=^transfer.*$
```

Use either `topicPattern` (a Go regular expression) or the existing explicit
`topic` list, not both. Pattern discovery requires source-ID mode. Metadata
refreshes every 10 seconds; discovery/rebalancing can take longer. Newly
discovered partitions without committed offsets start at the earliest retained
record. An unsupported discovered topic containing `_` stops that consumer
without delivering or committing that record; other independent consumers may
continue. Fix topic selection before restarting.

Settings also support `--name=value` overrides and:

| Property | Environment variable | Default |
|---|---|---|
| `sourceIdEnabled` | `AIRGAP_UPSTREAM_SOURCE_ID_ENABLED` | `false` |
| `sourceId` | `AIRGAP_UPSTREAM_SOURCE_ID` | `default` |
| `topicPattern` | `AIRGAP_UPSTREAM_TOPIC_PATTERN` | empty |

Explicit source IDs are 1..64 ASCII letters, digits, dots or hyphens, excluding
`.` and `..`. They identify a **logical Kafka source**, not an upstream process.
Redundant upstream processes reading the same logical source must share one ID.
Independent Kafka sources must use different IDs.

### Default and managed identities

When `sourceId` is omitted, upstream uses `default`. Source-ID mode itself
remains opt-in (`sourceIdEnabled=false` by default). No identity is generated
or persisted, and no confirmation is required. An explicitly empty ID is invalid.

Single-source installations can retain `default`. Assign different IDs through
deployment configuration, for example Ansible, before combining independent
sources. Centrally coordinated short names such as `A` and `B` reduce per-frame
overhead. Alternatively configure eight random ASCII letters/digits, optionally
including `-` and `.`, and check uniqueness.

#### Existing installations and manual changes

If an earlier version generated an identity, copy its exact value into
`sourceId` before upgrading. Remove the obsolete `sourceIdFile` and
`sourceIdConfirmed` properties and their environment overrides. Old identity
files are no longer read or updated; retain them only as migration records.
Removing an explicit ID now selects `default`, not the previous persisted ID.

Keep the configured ID stable across restarts and replacements. Changing it
manually changes the event namespace and downstream raw-topic names; the new
source has separate deduplication/gap state, so replayed records may appear as
new events. Old gaps and resend bundles still refer to the old ID. Plan an ID
change as a migration: stop redundant senders together, resolve or retain the
old recovery path, coordinate routing and deduplication, and then restart all
senders for that logical source with the new ID. Upstream does not retain
historical IDs or automatically migrate data/state.

Uniqueness is an operator responsibility; there is no collision registry.
If two independent sources share an ID and topic name, their records can
deduplicate against each other. Stop the new source, assign it a unique ID,
and assess recovery from retained upstream data before continuing.

## Downstream configuration

```properties
sourceIdEnabled=true
rawTopicPrefix=raw
rawDefaultPartitions=1
```

Equivalent environment variables are `AIRGAP_DOWNSTREAM_SOURCE_ID_ENABLED`,
`AIRGAP_DOWNSTREAM_RAW_TOPIC_PREFIX` and
`AIRGAP_DOWNSTREAM_RAW_DEFAULT_PARTITIONS`. CLI overrides are also supported.
Source-ID mode defaults to `false`; the prefix defaults to `raw` and the
positive default partition count to `1`.

Downstream validates four-part IDs and creates
`<rawTopicPrefix>-<sourceId>-<topic>` using the configured initial partition
count and the broker's default replication factor. An observed partition that
does not fit expands the topic to at least that partition number plus one.
Creation/expansion races are verified against metadata, and the producer's
cached metadata is refreshed before enqueueing into a newly observed partition.
Broker auto-creation and control messages are not required.

Provisioning uses a five-second request deadline, a five-second per-topic
failure cooldown, and a bounded metadata cache. On provisioning failure, the
event is **dropped**, with accumulated drop diagnostics at most once per minute.
There is no durable spool or delivery acknowledgement over the diode.
Broker-unavailability failures after enqueueing discard the dispatcher's pending
queue as well. Missing-topic metadata errors drop only the failed event, not
unrelated queued traffic.
The producer preserves healthy backpressure with a five-second admission/delivery
deadline and a five-second delivery timeout (subject to request/backoff timing).
Recovery uses create/resend; missing trailing events are not specially detected.
Successful provisioning is not proof of persistence.

Producer failures are ERROR summaries using `AIRGAP_LOG_REPEAT_INTERVAL`
(milliseconds, default `10000`; set `60000` for one minute). Topic, event ID and
changing error text do not create separate log groups. Provisioning failures
also report at ERROR level, at most once per minute.

Source-specific raw topics bypass downstream `topicTranslations`, preserving
the namespace the deduplicator validates. Legacy three-part IDs retain their
existing downstream routing.

## Deduplication and redundancy

```properties
SOURCE_ID_ENABLED=true
RAW_TOPIC_PREFIX=raw
RAW_TOPICS=raw-*
APPLICATION_ID=dedup-gap-app
CLEAN_TOPIC=export
GAP_TOPIC=gaps
```

These are environment settings, not Go property-file settings. `RAW_TOPICS`
accepts either an explicit comma-separated topic list or one literal prefix
followed by `*`, such as `raw-*`. A trailing wildcard automatically enables
discovery; no separate discovery switch is needed. It is not a regular
expression: `raw-*` becomes a safely escaped prefix plus `.*` internally.
Mixed lists/wildcards and multiple or mid-name wildcards fail explicitly.
Wildcard discovery requires `SOURCE_ID_ENABLED=true` and a selection within
`<RAW_TOPIC_PREFIX>-`; set `RAW_TOPIC_PREFIX` to match a custom downstream
namespace. A narrower wildcard such as `raw-1337-*` selects one source without
changing the namespace. Without a wildcard, explicit topic-list behavior is
unchanged and `RAW_TOPICS` still defaults to `transfer`.

Kafka Streams reevaluates the pattern when consumer metadata is refreshed,
not on every record fetch. Matching new topics trigger subscription updates
and rebalancing without restarting dedup. Kafka's default
`metadata.max.age.ms` is five minutes; set
`KAFKA_CONSUMER_METADATA_MAX_AGE_MS=10000` for a ten-second metadata refresh
interval when quicker discovery is needed. Discovery and rebalancing can
take longer than one interval.
Upstream's `topicPattern` also discovers matching source topics automatically,
with a ten-second metadata refresh. SIGHUP is not required for discovery and
does not reload topic selection: it reopens logs and reloads configured TLS
credentials. Keep new topic names within the already configured pattern.

Clean, gap and application-internal topics are excluded from discovery.
Reserve this namespace exclusively for source-tagged records.
Three-part IDs in it, or IDs inconsistent with the raw topic, fail explicitly.
Legacy raw topics must stay outside the namespace.

Run **two instances** with the same application ID on separate hosts. They
share the work across all matching topics; there is no one-instance-per-topic
or one-instance-per-partition requirement. Each must have enough capacity to
take over the other's work. Configure standby replicas for warm recovery and
scale beyond two when measured lag or resource pressure requires it.

Discovery works with no raw topics at startup. A missing compacted gap topic
starts with one partition. The state changelog is created or expanded to the
largest matching raw-topic partition count. Kafka Streams rejects a stale
changelog count during a rebalance; the application verifies expansion and
replaces the stream thread to recover, including in fail-fast mode.

Clean and gap sinks use key partitioning, not the tagged input partition.
They do not need to mirror raw-topic partition counts; the Docker growth test
uses five raw partitions with single-partition sinks. Do not delete/recreate
raw topics or change application scope to a lower maximum partition count under
an existing application ID. Changelogs cannot be shrunk in place, and resetting
state can reintroduce duplicates.

## Gaps, create and resend

`gaps` and `create` preserve the gap topic component, for example
`133742_transfer`. A resend process must be scoped to its upstream:

```properties
sourceIdEnabled=true
sourceId=133742
resendFileName=resend.json
```

Resend requires the exact configured or confirmed upstream ID; it never
generates a new one. `AIRGAP_RESEND_SOURCE_ID_ENABLED`,
`AIRGAP_RESEND_SOURCE_ID` and CLI overrides are supported. It skips bundle
entries for other source IDs, maps `133742_transfer` back to Kafka topic
`transfer`, and retransmits with the original four-part identity. Manual resend
configuration uses the original upstream topic name.

If upstream uses `topicTranslations`, configure the same one-to-one mapping on
resend (property `topicTranslations`, environment
`AIRGAP_RESEND_TOPIC_TRANSLATIONS`, or CLI). Bundle topics are reverse-mapped
for Kafka reads and forward-mapped for retransmission. Names must not contain
underscores, destinations must be unique, and translated destinations must not
also be independently selected as unrenamed source topics.

## Migration and consumers

1. Inventory source IDs and back up the current configuration/state.
2. Rename unsupported underscore-containing source topics first.
3. Upgrade downstream, deduplication, `gaps`, `create` and resend before enabling
   source IDs on upstream. Older deduplicators may pass four-part IDs through
   without deduplication.
4. Keep legacy raw topics and their application/state available until their
   backlog and recovery requests are drained. Prefix discovery is not a union
   with `RAW_TOPICS`; use an explicit combined list during overlap, or keep the
   legacy application separate.
5. Provision permissions, confirm source identities, start the new downstream
   path and two deduplicators, then enable upstream source-ID mode.
6. Verify new-source discovery, matching raw topics, clean output, restart,
   partition growth and source-scoped gap/resend recovery.
7. Prefer `partitionStartValue=0` for new source-separated installations.
   Existing partition offsets remain supported; do not change them while
   retained identities or outstanding recovery requests depend on them.

The default clean topic remains a single topic, so Logstash can keep consuming
it explicitly:

```ruby
input {
  kafka {
    bootstrap_servers => "kafka.example:9092"
    topics => ["export"]
    group_id => "airgap-logstash"
    auto_offset_reset => "earliest"
    isolation_level => "read_committed"
  }
}
```

Keep the group ID stable. `auto_offset_reset` applies only when there is no
valid committed group offset; `earliest` includes retained history, whereas
`latest` can skip records produced before subscription.
If a deployment separately provisions multiple clean topics,
Logstash Kafka input supports `topics_pattern`, for example `clean-.*`.
Use `topics_pattern => "^clean-.*$"` instead of `topics` in the input above.
Use an exclusive clean namespace, appropriate `auto_offset_reset`, and
`isolation_level => "read_committed"` for transactional dedup output. This
release deliberately retains the common clean topic; it does not create one
clean topic per source. Logstash needs `Read`/`Describe` on the selected clean
topic(s) and `Read` on its consumer group, not access to raw or internal topics.

## Kafka permissions

| Process | Resource | Operations |
|---|---|---|
| upstream | selected source topics | `Read`, `Describe` |
| upstream | consumer groups | `Read` |
| downstream | raw-topic prefix | `Write`, `Describe`, `Create`, `Alter` |
| dedup | raw-topic prefix | `Read`, `Describe` |
| dedup | clean and gap topics | `Write`, `Describe` |
| dedup | gap topic and state changelog | `DescribeConfigs`, `AlterConfigs` |
| dedup | missing gap topic | `Create` |
| dedup | `<APPLICATION_ID>-*` internals | `Create`, `Alter`, `Read`, `Write`, `Describe` |
| dedup | application group | `Read`, `Describe` |
| dedup | application transactional IDs | `Write`, `Describe` |
| gaps/create | gap topic | `Read`, `Describe` |
| resend | original source topics | `Read`, `Describe` |

Verify ACLs with the deployed broker/security policy. Dynamic creation cannot
be fully verified at startup before future topic names are known. Where dynamic
creation is prohibited, precreate topics and permit the partition-growth policy
or provision enough partitions in advance.

## Validation and remaining work

Focused host and isolated Linux/Docker tests cover default/configured identities
across restarts, encrypted/empty/lost-event IDs, source routing, default topic creation,
partition expansion, provisioning failure cooldown and races, discovery of
retained records, two independent identities with identical source offsets,
real upstream Kafka-to-UDP-to-downstream-Kafka forwarding, source-scoped resend,
empty dedup startup, grown-partition cold restore and active-owner failover.
The end-to-end discovery test starts two redundant real upstream processes
with the same source ID and independent consumer groups. After creating a new
source topic and sending SIGHUP, both copies must reach an automatically
created raw topic. The existing deduplicator must commit both copies but
produce each identity and its original payload exactly once to the same clean
topic used before discovery.

Run the full Linux suite and deployment-scale soak/capacity tests before
production enablement. In particular, cold failover has been tested; warm
standby recovery and site ACL/outage scenarios still require deployment testing.
TC-55 runs the source identity/discovery/provisioning/resend Docker cases and
the end-to-end common-clean-topic test; TC-46 also includes that test alongside
dedup discovery, growth and failover. The end-to-end test uses Docker Kafka
with native Go processes and a child dedup JVM.
Source/partition announcements are not planned for this release. Observed
partition IDs already provide the safe provisioning fallback; unused source
partitions are only provisioned when data reaches them.
