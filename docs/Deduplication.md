# Deduplication and gap detection

## Quick Start

1. **Build everything:**

  ```sh
  make
  ```

This builds both the Go and Java deduplication applications. The Java fat JAR will be in `java-streams/target/air-gap-deduplication-fat-<version>.jar`.

2\. **Set up your environment variables:**

Create a `.env` file or export variables in your shell. Example:

```sh
export WINDOW_SIZE=5000000
export MAX_WINDOWS=5200
export RAW_TOPICS=transfer
export CLEAN_TOPIC=output
export GAP_TOPIC=gaps
export BOOTSTRAP_SERVERS=localhost:9092
export STATE_DIR_CONFIG=/tmp/dedup_state_a/
export GAP_EMIT_INTERVAL_SEC=60
export COMMIT_INTERVAL_MS=5000
export FAIL_FAST=false
export FAIL_FAST_STARTUP_TIMEOUT_MS=30000
export FAIL_FAST_CHECK_INTERVAL_MS=10000
export FAIL_FAST_CHECK_TIMEOUT_MS=5000
export RETRY_BACKOFF_MS=5000
export RETRY_BACKOFF_MAX_MS=60000
export RETRY_BACKOFF_JITTER_PCT=20

# For TLS connections, also add
export KAFKA_SECURITY_PROTOCOL=SSL
export KAFKA_SSL_TRUSTSTORE_LOCATION=/opt/airgap/certs/client.truststore.jks
export KAFKA_SSL_TRUSTSTORE_PASSWORD=changeit
export KAFKA_SSL_KEYSTORE_LOCATION=/opt/airgap/certs/client.keystore.jks
export KAFKA_SSL_KEYSTORE_PASSWORD=changeit

# or
export KAFKA_SASL_MECHANISM=PLAIN
export KAFKA_SASL_JAAS_CONFIG='org.apache.kafka.common.security.plain.PlainLoginModule required username="user" password="pass";'
```

3\. **Start the deduplication service:**

```sh
java -jar java-streams/target/air-gap-deduplication-fat-<version>.jar
```

4\. **Monitor and manage:**

- Use JMX (e.g., `jconsole`) to inspect state, gaps, and configuration at runtime.
- Check logs for progress and troubleshooting.

---

## Environment Variables

The application and configuration wizard default to `WINDOW_SIZE=5000000` and
`MAX_WINDOWS=5200`: 26 billion source offsets per partition. At 10,000 offsets
per second this covers over 30 days, even allowing for a partially filled current
window. This is offset-based retention, not a 30-day timer: higher offset rates
reduce the elapsed time covered. Provision memory, state disk and Kafka
changelog/gap-topic capacity for all source partitions, and retain source Kafka
records for the entire required resend period. Existing explicitly configured
smaller values are not automatically increased.

| Variable                       | Description                                                                                     | Default Value                       |
| ------------------------------ | ----------------------------------------------------------------------------------------------- | ----------------------------------- |
| `WINDOW_SIZE`                  | Number of source offsets each window covers                                                      | `5000000`                           |
| `MAX_WINDOWS`                  | Maximum number of windows retained per source partition                                          | `5200`                              |
| `RAW_TOPICS`                   | Explicit comma-separated input topics, or one literal prefix with a trailing `*` for discovery (for example `raw-*`; requires source-ID mode) | `transfer` |
| `CLEAN_TOPIC`                  | Output topic for deduplicated events                                                            | `dedup`                             |
| `GAP_TOPIC`                    | Topic to write gaps to                                                                          | `gaps`                              |
| `BOOTSTRAP_SERVERS`            | Kafka bootstrap servers                                                                         | `kafka-downstream.sitia.nu:9092`    |
| `STATE_DIR_CONFIG`             | Writable directory for local state                                                              | `/tmp/var/lib/kafka-streams/state`  |
| `GAP_EMIT_INTERVAL_SEC`        | How often to emit gaps to `GAP_TOPIC` (seconds)                                                 | `60`                                |
| `COMMIT_INTERVAL_MS`           | Kafka Streams transaction commit interval (milliseconds); commits input offsets, output and dedup state together | `5000`                 |
| `PERSIST_INTERVAL_MS`          | Deprecated compatibility setting, still exposed in JMX; no longer schedules state snapshots     | `5000`                              |
| `FAIL_FAST`                    | If `true`, terminate on terminal Kafka Streams errors                                           | `false`                             |
| `FAIL_FAST_STARTUP_TIMEOUT_MS` | Diagnostic interval while waiting for `RUNNING`; recovery continues after it (milliseconds)     | `30000`                             |
| `FAIL_FAST_CHECK_INTERVAL_MS`  | Interval between runtime Kafka connectivity diagnostics (milliseconds)                          | `10000`                             |
| `FAIL_FAST_CHECK_TIMEOUT_MS`   | Timeout for each runtime connectivity diagnostic (milliseconds)                                 | `5000`                              |
| `RETRY_BACKOFF_MS`             | Base startup/restart retry delay in milliseconds; `0` removes the base wait and may cause rapid retry loops | `5000`                    |
| `RETRY_BACKOFF_MAX_MS`         | Exponential retry delay cap before jitter; must be at least `RETRY_BACKOFF_MS`                    | `60000`                             |
| `RETRY_BACKOFF_JITTER_PCT`     | Random variation above/below each retry delay to avoid synchronized retries (`0`-`100`; `0` disables it) | `20`                         |
| `MISSING_REPORT_INTERVAL_SEC` | Seconds between per-input-partition missing-record/processing statistics logs; not gap publication or resend scheduling | `60`                    |
| `NUM_STANDBY_REPLICAS`        | Extra warm state copies on other dedup instances sharing `APPLICATION_ID`; use `0` for one instance | `1`                            |

With `FAIL_FAST=false`, repeated startup exceptions use exponential waits of
5, 10, 20, 40, then 60 seconds at the defaults, before jitter. Other retry paths,
including waiting for missing source topics, use the base delay instead.
With 20 percent jitter, a 5-second wait becomes approximately 4 to 6 seconds;
the 60-second cap becomes 48 to 72 seconds because jitter is applied afterwards.

`MISSING_REPORT_INTERVAL_SEC=60` logs approximately once per input partition per
minute, including missing counts, received/emitted counts, duplicates, gap fills
and EPS. Increase it to `300` for less logging. It does not report absent Kafka
topics or change `GAP_EMIT_INTERVAL_SEC`.

`NUM_STANDBY_REPLICAS=1` requests one warm standby for each active task and needs
at least two running dedup instances with the same `APPLICATION_ID` to place
both copies. It consumes additional disk, memory and Kafka traffic. With a
single instance, use `0`; recovery restores state from Kafka changelogs rather
than taking over a warm copy. This setting neither starts more instances nor
changes Kafka topic replication factors.

When `FAIL_FAST=true`, the process exits with a non-zero status code on terminal Kafka Streams errors. Temporary Kafka outages and long state restoration remain in-process so Kafka Streams can recover without repeatedly discarding startup progress. The startup timeout controls periodic warnings rather than terminating the process.

When `FAIL_FAST=false`, the process stays alive and retries with exponential backoff and jitter. On startup, if source topics are temporarily unavailable, startup is delayed and retried using the same backoff settings.

When `INSTANCE_ID` is set, dedup uses it as Kafka's static `group.instance.id`, reducing rebalance delays when the same service instance restarts. An explicit `KAFKA_GROUP_INSTANCE_ID` takes precedence. The identity must be unique among simultaneously running members of the same application.

### Durable state and upgrades from earlier versions

Starting with 0.1.18-SNAPSHOT, each processed standard event updates the state
store before forwarding output. State, output and consumed input offsets are
committed together by Kafka Streams (`exactly_once_v2`). This also registers
empty-payload filtered events without forwarding their payloads. A hard crash
before commit replays the input; after commit, a delayed copy is suppressed.
Consumers of transactional output must use `isolation.level=read_committed`.

The `gap-tracker-store` now stores fixed detector metadata, individual window
descriptors and 8,192-byte bitmap blocks (65,536 offset positions each).
No individual bitmap value grows with `MAX_WINDOWS` or `WINDOW_SIZE`.
Completed windows remain available for deduplication until normal window
eviction; missing offsets do not change the retention policy. The total state
size and restore time still depend on the configured history and partition count.

Existing Java-serialized detectors are read in place. On the first standard
event for a restored detector, its history is migrated and its old key is
tombstoned in the same transaction. Keep `APPLICATION_ID`, input partitioning
and local state directories unchanged. Stop **all** old dedup instances before
starting the new version: mixed-version operation and in-place downgrade after
migration are not supported. Back up state and Kafka data before upgrading;
rollback requires a coordinated restore of state, input offsets and output,
not just replacing the JAR.

Unreadable or inconsistent state now stops processing with an explicit error
instead of silently creating an empty detector. State already lost through
retention or earlier resets cannot be reconstructed by this migration.

### Kafka topic configuration specification

`GAP_TOPIC` and the internal state changelog serve different purposes. Configure
both explicitly; do not rely on broker-wide defaults.

| Property | Gap topic (`GAP_TOPIC`, normally `gaps`) | State changelog (`<APPLICATION_ID>-gap-tracker-store-changelog`) |
| --- | --- | --- |
| `cleanup.policy` | **`compact` only** | **`compact` only** |
| `retention.ms`, `retention.bytes` | `-1` recommended; never enable time/size deletion via `compact,delete` | `-1` recommended; never use `delete` or `compact,delete` |
| `delete.retention.ms` | At least the longest full gap-topic scan; start with `86400000` (24 h) | At least the longest full state restoration; start with `86400000` |
| `min.compaction.lag.ms` | `0` recommended | `0` recommended |
| `max.compaction.lag.ms` | `3600000` suggested operational target, not a hard size bound | Size for write rate and restoration requirements |
| `segment.ms` | `3600000` suggested to make low-volume segments eligible for cleaning | Size for changelog write rate and recovery requirements |
| `max.message.bytes` | Allow the largest **serialized** gap bitmap, key and record/batch overhead; `1048588` is adequate for `WINDOW_SIZE=5000000` | New bitmap values are 8 KiB; allow existing legacy values during migration/restoration |
| Partitions | Pre-create with the receive-topic partition count; keep key partitioning stable | Managed by Streams to match topology tasks; do not manually resize |
| Replication | Production: replication factor `3`, `min.insync.replicas=2` (requires three brokers) | Same production recommendation; Streams uses `KAFKA_REPLICATION_FACTOR` for newly created internal topics |

`retention.ms=-1` alone does **not** make a delete-only topic a valid changelog.
Compaction preserves the latest value of each key, whereas time-based deletion
can remove even the only durable copy of a detector/block. An idle detector may
not produce an update for days. Enable broker log cleaning, monitor its progress
and disk usage, and allow tombstones to survive a complete consumer scan/restore.

For example, create a production gap topic (substitute partition count and Kafka
security options as appropriate):

```sh
kafka-topics.sh --bootstrap-server localhost:9092 --create \
  --topic gaps --partitions 300 --replication-factor 3 \
  --config cleanup.policy=compact --config retention.ms=-1 \
  --config retention.bytes=-1 --config delete.retention.ms=86400000 \
  --config min.compaction.lag.ms=0 --config max.compaction.lag.ms=3600000 \
  --config segment.ms=3600000 --config max.message.bytes=1048588 \
  --config min.insync.replicas=2
```

For an existing deployment, these commands can repair the policies immediately
(dedup also repairs them automatically at startup):

```sh
kafka-configs.sh --bootstrap-server localhost:9092 --alter \
  --entity-type topics --entity-name gaps \
  --add-config cleanup.policy=compact,retention.ms=-1,retention.bytes=-1,delete.retention.ms=86400000,min.compaction.lag.ms=0,max.compaction.lag.ms=3600000,segment.ms=3600000

kafka-configs.sh --bootstrap-server localhost:9092 --alter \
  --entity-type topics --entity-name dedup-gap-app-gap-tracker-store-changelog \
  --add-config cleanup.policy=compact,retention.ms=-1,retention.bytes=-1,delete.retention.ms=86400000

kafka-configs.sh --bootstrap-server localhost:9092 --describe --all \
  --entity-type topics --entity-name dedup-gap-app-gap-tracker-store-changelog
```

The application explicitly requests `compact` for new changelogs. At startup it
also checks `GAP_TOPIC` and the changelog and repairs `delete` or `compact,delete`
to `compact` before processing. If `GAP_TOPIC` is missing, dedup creates it with
`compact`, the largest receive-topic partition count and the broker's default
replication factor. Pre-create production topics to set replication, ISR and
cleaner settings explicitly.

The Kafka principal needs `DescribeConfigs` and, when repair is necessary,
`AlterConfigs` on both topics, in addition to normal Streams permissions.
Creating a missing gap topic also requires `Create` permission and source-topic
metadata access. Existing topic partitioning and other settings are preserved.
Permission failures stop startup; transient connectivity failures delay startup
and retry. Records that Kafka has already deleted cannot be recovered.

Changing the policy does not synchronously compact an existing backlog. Ensure
broker log cleaning is enabled and monitor segment rolling and cleaner progress
using the settings above. After upgrading, check `cleanup.policy=compact` with
`kafka-configs`, then monitor `journalctl -u create` and the bundle's modification
time over at least 24 hours. A small Docker regression is not a production
memory or soak-test guarantee for an existing multi-gigabyte backlog.

When increasing gap-record limits, coordinate the topic/broker limit,
`KAFKA_PRODUCER_MAX_REQUEST_SIZE`, broker replication fetch limits and consumer
fetch limits. Raising only the broker limit does not fix a producer-side
`RecordTooLargeException`.

One of the benefits of this software is that, ideally, it should be able to support exactly-once-delivery. Since upstream can be configured to send the same events several times, we need a mechanism to de-duplicate the received data stream.

The data stream works like this:

![air-gap overview](img/air-gap%20overview.png)

Events from Kafka upstream are read by upstream and sent via UDP do downstream. Downstream will write the events to Kafka downstream with the same topic name and partition as Kafka upstream has. The order of events and keys are changed. The keys downstream will be a triple: [topic]_[partition]_[offset] where the values are taken from Kafka upstream.

## Deduplication

If deduplication appears to forward records that look like duplicates, see [FAQ.md](FAQ.md#the-deduplication-only-moves-messages-from-the-input-topic-to-the-output-topic-but-doesnt-remove-duplicates).

Deduplication is performed by inspecting each event in the downstream receive topic. Details of how the Gap detector functions are given below. The topic name, partition and offset are used in the GapDetector code to get one of the following results:

- 0 - the offset is the expected offset for this partition and the event is safe to forward
- positive - the offset is larger than the expected offset for this partition but hasn't been seen before so it's safe to forward
- 0 - the offset is less than the expected offset for this partition but hasn't yet been delivered so it's safe to forward
- negative - the offset has already been delivered for this partition. Do not forward this event. It's a duplicate

Deduplication is performed by a Java Kafka Streams application, and is reading the Kafka topic that Kakfa downstreams wrote, performing deduplication and it finally writes the output to another topic in the same Kafka instance.

![air-gap deduplication](img/air-gap%20deduplication.png)

Each deduplication instance handles one or more partitions of the received topic. Instances in the same Kafka Streams application share the topic's partitions, so the instance count does not need to match the partition count. Each instance is assigned partitions when it joins the group. When an event is delivered to the deduplication it checks its internal state. The state consists of `nextExpectedId` and zero or more gaps (first missing id, last missing id).

> **Sizing note:** start with **two instances per site** for process-level
> redundancy and operational headroom. This is a starting point, not a
> partition-count formula: the instances share the partitions, and either can
> take over work if the other stops. Add instances when sustained consumer lag
> on the raw topic shows the current set cannot keep up, and size each instance
> for its assigned state and workload. For deployments with many source
> systems, see the
> [source separation design proposal](Source-Separation.md), which also
> addresses partition multiplication from `partitionStartValue`.

Source-ID support is opt-in and still requires the full Linux migration and
deployment-scale validation before production enablement. Upstream identity,
discovery, downstream provisioning and source-scoped resend are implemented;
see [Source separation](Source-Separation.md) for settings and migration.
The deduplicator defaults `SOURCE_ID_ENABLED` to `false` to
preserve legacy passthrough behavior. When enabled for testing, it recognizes
`<sourceId>_<topic>_<partition>_<offset>` only in the reserved raw topic
`<RAW_TOPIC_PREFIX>-<sourceId>-<topic>` (`RAW_TOPIC_PREFIX` defaults to `raw`).
Existing topics must remain outside that namespace during migration.
Experimental prefix discovery is selected directly with `RAW_TOPICS='raw-*'`
and requires `SOURCE_ID_ENABLED=true`; there is no separate discovery switch.
`*` is a trailing wildcard, not a regular expression. Explicit topic lists
remain supported; mixing a list with wildcards or using multiple/mid-name
wildcards is rejected. The selection must stay within the
`<RAW_TOPIC_PREFIX>-` source namespace; set `RAW_TOPIC_PREFIX` to match downstream
when using a custom namespace. A narrower selection such as `raw-1337-*` is
also supported. Discovery excludes the clean, gap and application-internal
topics and reads new partitions from the earliest retained offset when no
committed offset exists. With no raw topics, a missing compacted gap topic is
created with one partition. The state changelog is created/expanded to match
the maximum raw partition count; a growth-related Streams error triggers
verified expansion and thread replacement. Clean/gap sinks use key partitioning
and need not mirror raw partition counts. Discovery and source-ID mode remain
experimental pending the full Linux suite.

Downstream has experimental `sourceIdEnabled=true` and `rawTopicPrefix=raw`
settings (also `AIRGAP_DOWNSTREAM_SOURCE_ID_ENABLED` and
`AIRGAP_DOWNSTREAM_RAW_TOPIC_PREFIX`). They route four-part event IDs to
`<rawTopicPrefix>-<sourceId>-<topic>` and preserve legacy three-part routing.
`rawDefaultPartitions` (default `1`, environment
`AIRGAP_DOWNSTREAM_RAW_DEFAULT_PARTITIONS`) controls initial creation; observed
higher source partitions trigger expansion. Provisioning failures drop events
with periodic ERROR diagnostics, not durable buffering. Broker-outage failures also
discard the dispatcher's pending queue; use create/resend for detected interior
gaps. Set `AIRGAP_LOG_REPEAT_INTERVAL=60000` for one-minute producer error
summaries. Source topic and source ID components must
not contain underscores; legacy source topics with underscores must be migrated
before enabling this mode. Downstream topic translations do not rename these
source-specific raw topics.

- If the next id equals nextExpectedId, this is the expected event. Increase nextExpectedId and return 'Ok to deliver''
- If the next id is less than nextExpectedId, it may be a duplicate or a previously missing event. Check the gap list. If the next id is within any gap, update the gap list and return 'Ok to deliver'. If the next id is not in the gap list, it's already delivered. Return 'Do not deliver'.
- If the next id is greater than nextExpectedId, then we haven't seen this before. Create a new gap (nextExpectedId, (next id -1)), update nextExpectedId to next id + 1 and return 'Ok to deliver'

The deduplication instances will read events from (one or more) its assigned partition(s). For each partition we have a Gap state with the nextExpectedId and a data structure that contain received events. The state is saved in Kafka every now and then (configurable) so in case of node crash, another thread can pick up approximate where the previous node were and continue. The state is also stored locally on each node for faster access and just synchronized with Kafka for high availability.

If the worst happens, we will lose some work for a partition. This means that a lot of events can be delivered (or marked as missing) before the new node takes over. The new node will mark the entire block as missing, resulting in a large gap. This may cause resending of data and duplicates in the deduplicated Kafka topic."

To be able to know what events are delivered, we use a Sliding Window set of Roaring64NavigableMap. Think of a RoaringMap as a bitmap, where each bit represents an event. If an event has been delivered, we set the corresponding bit. Checking or setting a bit is a very fast operation. We then use a sliding window setup, so if an item is received that is outside of the current window, we do the following:

- Create a new window where we can put newer events than the ones from the current window
- Check if we have more windows than max configured. If so:
  - Run a method on the oldest window, sending all gaps to a gap topic
  - Remove the oldest window
- Mark the received event in the new window.

Each deduplicator instance uses RAM to hold its state. If we have:

- x number of events per second (eps)
- d number of days we would like to keep in memory at the same time
- m MB RAM required

Then the RAM required for this state is:
$$
m = x * 3,600 * 24 * d * 0.125 / (1024 * 1024)
$$

Example: we have 30 days of 10.000 eps
$$
m = 10,000 * 3,600 * 24 * 30 * 0.125 / (1024 * 1024) = 3,089MB
$$

If there are 10 partitions and 12 deduplicator instances, each instance should be configured for approximately 300MB of RAM (plus additional memory for the rest of the application).

This is a worst-case scenario (e.g., every other event is missing). Normally, RAM usage is much lower due to bitmap compression.

### Number of Windows and Window size

It might be tempting to configure 30 windows, each covering a full day. However, it's better to use thousands or tens of thousands of smaller windows for better bitmap efficiency. The bitmap algorithm will work better on average size maps.

### Kafka Offset Number Rollover

In the unlikely case the Kafka partition offset should roll over, all gaps and states must be reset. This is, however, very unlikey. Kafka stores offsets as a 64 bit signed integer. This means that offsets can be 0 to $2^{63} - 1$, or 0 to +9,223,372,036,854,775,807. Negative offsets don't exists.

If Kafka receives 100.000 events each second, then a potential roll-over will occur after:
$$
Years = \frac{2^{63}-1}{100000 \cdot 3600 \cdot 24 \cdot 365.2425} ≈ 2 922 770
$$

This calculation takes into account leap years but not leap seconds, since they have a tiny impact on the result.

So, given that number of events, we have almost 3 million years before we get a number rollover. When that happens, we can change the topic names for the transport and dedup topics and restart the services. 

The dedup Java application uses the Java long primitive type, which is also a 64 bit signed integer, just like the Kafka offset data type.

## Gap detection

Gap detection is the ability to detect missing events. We use gap as a notation for one or more consecutive missing events. One missing event is denoted [n-n], example: [42-42] meaning that one event with id 42 is missing. Several consecutive missing events can be bundled together as: [n-m], example: [42-75] meaning that all events from 42 to 75 are missing.

Gap detection can be performed on the Roaring bitmaps effectively. Periodically (`GAP_EMIT_INTERVAL_SEC`), the gaps of every active window are written to the gap topic. A window with gaps is written on every interval; a window without gaps is written once, so that a previously reported gap is cleared.

When a window is purged (a new window is needed and `MAX_WINDOWS` are already in use), it leaves the detection range. The deduplicator will accept any event older than the oldest event in the oldest window without deduplication, so the window is no longer tracked. The deduplicator then writes a **tombstone** (null value) for the window's gap-topic key, whether or not the window had gaps, so that compaction removes it from the gap topic. If the window still had missing offsets, a WARN is logged with the count (`airgap.gap.missing.count`):

```text
Window 0-99 for source:0 left the detection range with 1 missing offsets; its gap record was removed and these offsets will not be included in resend bundles. Increase MAX_WINDOWS or WINDOW_SIZE if gaps must stay resendable longer
```

Gaps are therefore only resendable while their window is in the detection range. `MAX_WINDOWS × WINDOW_SIZE` must cover at least the number of events per partition that arrive between a gap occurring and the resend bundle being created (by `create`) and delivered.

Resend bundles can be created from the gap topic to get the missing events delivered once more (more on that in the Resend documentation).

### Gap topic wire format

Each message written to the gap topic uses a compact binary format:

**Key:** `topic:partition:windowMin`  (colon-separated; colons cannot appear in Kafka topic names)

**Value:**

| Offset | Size | Description |
| --- | --- | --- |
| 0 | 1 byte | Version (currently `1`) |
| 1 | 8 bytes | `windowMin` — first Kafka offset in the window (big-endian int64) |
| 9 | 8 bytes | `windowMax` — last Kafka offset in the window (big-endian int64) |
| 17 | N bytes | 32-bit [RoaringBitmap](https://roaringbitmap.org/) (portable serialization format) of **missing** event positions relative to `windowMin` |

Bit position `P` is set when the event at absolute offset `windowMin + P` has **not** been received. The tail of the window (events not yet received at emit time) is excluded from the bitmap so consumers see only genuine gaps, not merely undelivered future events.

The bitmap data for a window of size `W` can approach `ceil(W / 8)` bytes,
plus Roaring container headers, the 17-byte application header, the Kafka key
and record/batch overhead. For `WINDOW_SIZE=5000000`, reserve approximately
0.63 MB plus protocol overhead for a fragmented bitmap.

> **Warning — large WINDOW_SIZE and Kafka message size limit**
>
> Kafka's default maximum message size is **1 MB** (`max.message.bytes = 1048576`). If your `WINDOW_SIZE` is very large the gap bitmap can exceed this limit and the deduplicator will fail to emit gap messages (you will see producer errors in the logs).
>
> There is no exact safe threshold based only on `W / 8`: Roaring and Kafka
> headers also consume space. Test fragmented gap patterns with your largest
> window and leave margin below both producer and broker/topic limits.
>
> If you need a larger window, coordinate the producer and broker/topic limits.
> To change the gap topic limit:
>
> ```sh
> kafka-configs.sh --bootstrap-server localhost:9092 \
>   --entity-type topics --entity-name gaps \
>   --alter --add-config max.message.bytes=<larger_value>
> ```

### Legacy JSON gap records (dedup 0.1.10 and earlier)

Dedup 0.1.10 and earlier wrote JSON values keyed by `topic_partition:windowMin`, for example key `export_48:0` with value `{"partition":48,"topic":"export","window_min":0,"window_max":4999999,"gaps":[[3],[7,9]]}` (gaps relative to `window_min`). Because the key format changed, compaction never replaces these records, so they remain in the gap topic after an upgrade.

`create` and `gaps` still read these records: topic, partition and window are taken from the JSON value, and their gaps are included in the output. If both a legacy and a binary record exist for the same window, the binary record is used regardless of read order. Each run logs one INFO summary with the number of legacy records (and how many were superseded) instead of one line per record. Records that cannot be parsed at all are counted and reported in a single ERROR summary per run; details per record are logged at DEBUG.

After an in-place upgrade, the windows restored from the dedup state may also have legacy records. When such a window is purged, the deduplicator writes tombstones for both its binary key and its legacy key. A binary tombstone also hides a legacy record for the same window in `create` and `gaps`. Legacy records for windows that were purged before the upgrade are not touched; once they have been resent or are no longer needed, remove them by producing tombstones (null value) for their keys.

### Gap topic size

Because purged windows are tombstoned, the number of live keys in the gap topic is at most:

$$\text{live keys} = \text{source partitions} \times \text{MAX\_WINDOWS}$$

After compaction the topic contains current values and retained tombstones.
Set `delete.retention.ms` (default 24 hours) longer than the slowest full
gap-topic scan, even though `create` starts from the beginning each time.
Do not shorten it without measuring that scan time. Example: 6 partitions
times 5 windows times approximately 300 bytes is about **9 KB** of live values.

Before compaction the topic grows at roughly one message per active window per
`GAP_EMIT_INTERVAL_SEC`. Compaction is asynchronous, only cleans eligible
segments, and depends on segment rolling and cleaner capacity. The live-key
bound is not a hard on-disk size bound.

**The main risk is `min.compaction.lag.ms`.** If this is set on the gap topic, messages cannot be compacted until they are older than that value:

| Lag | Messages accumulated (6 partitions × 5 windows, 5 s interval) | Size (typical ~300 B/msg) |
| --- | --- | --- |
| 0 (default) | ~30 | < 10 KB |
| 1 hour | ~21 600 | ~6.5 MB |
| 24 hours | ~518 000 | ~155 MB |

Keep `min.compaction.lag.ms` at its default (0) on the gap topic, or set it to at most a few minutes. Also ensure `cleanup.policy=compact` (not `delete`) is configured for the gap topic so old window versions are eventually removed.

### Inspecting the gap topic with the `gaps` tool

The `gaps` binary reads the gap topic and displays its contents in a human-readable form. It is built alongside the other Go binaries (`make build-go`).

**Usage:**

```sh
gaps [config.properties] [--full] [--bootstrapServers=...] [--topic=...]
```

**Short mode** (default): one summary line per window, sorted by topic / partition / window offset.

```text
transfer/0 [0..999]: 3 missing  first: 5, 10-12, 50
transfer/0 [1000..1999]: 0 missing
transfer/1 [0..999]: 12 missing  first: 0-4, 8, 200-205, ...
```

**Full mode** (`--full`): one block per window listing every missing absolute offset.

```text
Topic: transfer  Partition: 0  Window: [0..999]
  Missing offsets: 5, 10-12, 50
Topic: transfer  Partition: 1  Window: [0..999]
  Missing offsets: 0-4, 8, 200-205, 300
```

**Configuration** (same property file format as the other tools, prefix `AIRGAP_GAPS_` for environment variable overrides):

| Property           | Description                              | Default       |
| ------------------ | ---------------------------------------- | ------------- |
| `bootstrapServers` | Kafka bootstrap servers                  | _required_    |
| `topic`            | Gap topic name                           | _required_    |
| `groupID`          | Consumer group ID                        | `gaps-group`  |
| `mode`             | `short` (default) or `full`              | `short`       |
| `logLevel`         | Log level                                | `INFO`        |

### A little more depth in Gap Detection

The application contains two important configurations: WINDOW_SIZE and MAX_WINDOWS. When the very first event is processed, now window is created. The software calculates a window so the received event is within that window. The window beginning and end is aligned with the WINDOW_SIZE, so for example if the size is 1000, then a start window for an event with offset: 5499 will be 5000-5999. With that window, a "beginning of all events" is set to the received event, and also a "last received number" is set to the same value. The roaming bitmap is also updated to reflect that the received event has been seen.

When subsequent events are received, we use the windows we have to search for the event. If we have seen the event earlier, we discard the event. If not, we deliver the event to the output topic and updates the bitmap. If the event has an offset smaller than the very first window, we just deliver the event without setting any bit (the bitmaps can only grow upwards). If the offset is larger than the end of the last window, we create a new window.

Before we create the new window, we check if we already have MAX_WINDOWS windows loaded. In that case we write all the gaps from the oldest window and then we discard that window, freeing up space for the new window.

## Build

Run `mvn clean package` from the `java-streams` directory (output in
`java-streams/target/`), or run `make build-java` in the repository root. Each
build produces:

* one universal fat JAR containing every native library supplied by RocksDB,
  zstd, Snappy and LZ4; and
* one smaller fat JAR for each RocksDB native platform, containing only the
  matching native libraries.

The generated platform suffixes are:

```text
linux-amd64
linux-amd64-musl
linux-x86
linux-x86-musl
linux-arm64
linux-arm64-musl
linux-ppc64le
linux-ppc64le-musl
linux-s390x
linux-s390x-musl
macos-amd64
macos-arm64
windows-amd64
```

The build fails if RocksDB adds or removes a platform without a corresponding
mapping, or if any mapped platform lacks its RocksDB, zstd, Snappy or LZ4
library. The universal JAR remains unchanged while each platform JAR contains
exactly four native libraries.

`make build-java` packages the `linux-amd64` variant as
`air-gap-deduplication-fat.jar`. It verifies that the four required libraries
are present, that no other native libraries are included, and that the
platform JAR is no larger than 40 MiB. A generated JAR is runnable with:

```sh
java -jar java-streams/target/air-gap-deduplication-fat-<version>-<platform>.jar
```

## Hardened hosts (W^X / `noexec` temp directories)

The JAR's native libraries (RocksDB, zstd, Snappy, LZ4) are extracted to a
temporary directory at startup and loaded from there, so that directory must be
both writable and executable. On hosts where `/tmp` is mounted `noexec` (or
W^X policy forbids writable+executable directories), either point the
extraction at a dedicated directory that the service user can execute from:

```sh
JAVA_OPTS="... -Djava.io.tmpdir=/var/lib/stream/dedup/tmp -Dorg.xerial.snappy.tempdir=/var/lib/stream/dedup/tmp"
```

(RocksDB also honors the `ROCKSDB_SHAREDLIB_DIR` environment variable), or
install the libraries read-only on `java.library.path`: RocksDB tries
`System.loadLibrary` before extracting, and snappy-java uses a preinstalled
library when `-Dorg.xerial.snappy.use.systemlib=true` is set.

The Snappy library is only loaded when the consumed or produced records are
snappy-compressed. The downstream writes the RAW_TOPICS records uncompressed by
default (`producerCompression=none`); keep it at `none` or `gzip` (both
native-free on the Java side) to avoid the Snappy requirement entirely.
RocksDB is always required for the Kafka Streams state store.

## Configuration

Configuration of the dedup application can only be done with environment variables. The following variables are configurable:
Data storage:

- WINDOW_SIZE - How many events each window should be able to hold.
- MAX_WINDOWS - How many windows the application can keep in memory.

Topics:

- RAW_TOPICS - The input topic(s) to read from.
- CLEAN_TOPIC - The topic to write the deduplicated events to. Note that this must have at least the same number of partitions as the number of active deduplication processes. Best practice is to set the Upstream Transfer topic, the Downstram Transfer topic (RAW_TOPICS) and the deduplicated topic (CLEAN_TOPIC) to have the same number of partitions.
- GAP_TOPIC - Topic to write gaps to. This will be used when creating resend bundles.

Kafka:

- BOOTSTRAP_SERVERS - The Kafka connection url.
- FAIL_FAST - If true, terminate on terminal Kafka Streams errors.
- FAIL_FAST_STARTUP_TIMEOUT_MS - Diagnostic interval while waiting for startup to reach RUNNING.
- FAIL_FAST_CHECK_INTERVAL_MS - How often runtime connectivity diagnostics are executed in fail-fast mode.
- FAIL_FAST_CHECK_TIMEOUT_MS - Timeout for each runtime connectivity diagnostic.
- RETRY_BACKOFF_MS - Base retry delay in milliseconds when FAIL_FAST is false.
- RETRY_BACKOFF_MAX_MS - Maximum retry delay in milliseconds when FAIL_FAST is false.
- RETRY_BACKOFF_JITTER_PCT - Retry jitter percentage (0-100) applied to retry delays when FAIL_FAST is false.

State:

- STATE_DIR_CONFIG - Path to a writable directory to store cached data. Each instance you start must have its own STATE_DIR_CONFIG.

Timers:

- GAP_EMIT_INTERVAL_SEC - How often to check and output gaps to GAP_TOPIC. In production, set this to hours. In test environments, more frequent intervals are acceptable.
- PERSIST_INTERVAL_MS - How often should we synchronize the local state with Kafka so another instance can continue if this instance goes down? If the interval is short and a lot of gaps has been seen, then this can affect performance and ultimately may crash the application. If the interval is too long, we will get a lot of duplicates if this instance crashes and another instance is taking over the workload.

## Running from the command line

The Java application is built with the make command in the root of air-gap. That will build both the Java application and all golang applications. The Java application is written to `java-streams/target`

Before you start the deduplicator you will probably want to add a configuration (test values, not for production):

```bash
WINDOW_SIZE=1000
MAX_WINDOWS=10
RAW_TOPICS=transfer
CLEAN_TOPIC=output
GAP_TOPIC=gaps
BOOTSTRAP_SERVERS=192.168.153.148:9092
STATE_DIR_CONFIG=/tmp/dedup_state_a/
GAP_EMIT_INTERVAL_SEC=60
PERSIST_INTERVAL_MS=10000
FAIL_FAST=false
FAIL_FAST_STARTUP_TIMEOUT_MS=30000
FAIL_FAST_CHECK_INTERVAL_MS=10000
FAIL_FAST_CHECK_TIMEOUT_MS=5000
RETRY_BACKOFF_MS=5000
RETRY_BACKOFF_MAX_MS=60000
RETRY_BACKOFF_JITTER_PCT=20
```

The command to start the deduplicator is:

```bash
java -jar java-streams/target/air-gap-deduplication-fat-0.1.0-SNAPSHOT.jar
```

## Configuring Logging

The Java deduplication service uses SLF4J with log4j2 for logging. You can configure logging by adding a `log4j2.xml` file and change the startup parameters to use that file instead of the default one (in the resources directory in the jar file).

## Logging to Daily Log Files with Log4j2

To configure the deduplication application to use Log4j2 and create a new log file for each day, follow these steps:

### 1. Add Log4j2 Dependencies

The project is built with log4j2 support.

### 2. Create a Log4j2 Configuration File

There is a `log4j2.xml` file provided in the application's classpath (in `src/main/resources/`). For custom logging, use this example and save as a xml file in the file system. When starting the application (in the .service-file), add `-Dlog4j.configurationFile=` to the startup line.

```sh
java -Dlog4j.configurationFile=/etc/airgap/dedup/log4j2.xml -jar java-streams/target/air-gap-deduplication-fat-0.1.3-SNAPSHOT.jar
```

```xml
<?xml version="1.0" encoding="UTF-8"?>
<Configuration status="WARN">
  <Appenders>
    <RollingFile name="FileAppender"
                 fileName="/var/log/airgap/dedup/dedup.log"
                 filePattern="/var/log/airgap/dedup/dedup-%d{yyyy-MM-dd}.log.gz">
      <PatternLayout pattern="%d{yyyy-MM-dd HH:mm:ss} %-5p %c{1}:%L - %m%n"/>
      <Policies>
        <TimeBasedTriggeringPolicy interval="1" modulate="true"/>
      </Policies>
    </RollingFile>
    <Console name="Console" target="SYSTEM_OUT">
      <PatternLayout pattern="%d{yyyy-MM-dd HH:mm:ss} %-5p %c{1}:%L - %m%n"/>
    </Console>
  </Appenders>
  <Loggers>
    <Root level="info">
      <AppenderRef ref="FileAppender"/>
      <AppenderRef ref="Console"/>
    </Root>
  </Loggers>
</Configuration>
```

- This configuration writes logs to `/var/log/airgap/dedup/dedup.log` and rolls over to a new file each day, compressing old logs as `.gz` files.
- Adjust the `fileName` and `filePattern` as needed for your environment.

### 3. Run the Application

No code changes are needed if you use SLF4J for logging. Log4j2 will be picked up automatically if it is on the classpath and `log4j2.xml` is present.

### 4. Log Directory

Ensure the `/var/log/airgap/dedup/` directory exists or is writable by the user running the application.

### 5. Multiple Instances

If you run multiple instances on the same host, set a unique log file name per instance (e.g., using an environment variable or JVM property):

```sh
fileName="logs/dedup-${env:INSTANCE_ID}.log"
filePattern="logs/dedup-${env:INSTANCE_ID}-%d{yyyy-MM-dd}.log.gz"
```

And set `INSTANCE_ID` in each service's environment.

---

## Running deduplication as a Service

To run the deduplication app as a background service on Linux, you can use `systemd`.

### Example: Create a systemd service

1. **Create a service file:**

```sh
sudo nano /etc/systemd/system/air-gap-dedup.service
```

2\. **Paste the following (edit paths and environment as needed):**

```ini
[Unit]
Description=Air Gap Deduplication Service
After=network.target

[Service]
Type=simple
WorkingDirectory=/path/to/air-gap
ExecStart=/usr/bin/java -jar /path/to/air-gap/air-gap-deduplication-fat-<version>.jar
EnvironmentFile=/path/to/air-gap/dedup.env
Restart=on-failure
User=airgap

[Install]
WantedBy=multi-user.target
```

- Replace `/path/to/air-gap` with your actual project directory.
- Set the correct JAR version.
- Create a `dedup.env` file with your environment variables (see above).
- Set `User=airgap` to a non-root user that owns the files.

3\. **Reload systemd and start the service:**

```sh
sudo systemctl daemon-reload
sudo systemctl start air-gap-dedup
sudo systemctl enable air-gap-dedup
```

4\. **Check status and logs:**

```sh
sudo systemctl status air-gap-dedup
journalctl -u air-gap-dedup -f
```

This will keep the deduplication app running in the background and restart it on failure.

## Running Multiple Deduplication Service Instances

For process-level redundancy, run two instances in the same Kafka Streams application (`APPLICATION_ID`). They share the topic partitions; this does not mean running one instance per partition. Use a systemd template service and a separate environment file for each instance. Add more instances if sustained raw-topic consumer lag shows that the current set cannot keep up.

### 1. Create a systemd template service file

Save as `/etc/systemd/system/dedup@.service`:

```ini
[Unit]
Description=Air Gap Deduplication Service Instance %i
After=network.target

[Service]
Type=simple
WorkingDirectory=/path/to/air-gap
ExecStart=/usr/bin/java -jar /path/to/air-gap/java-streams/target/air-gap-deduplication-fat-<version>.jar
# If using several instances
#ExecStart=/usr/bin/java $JAVA_OPTS -jar /opt/airgap/dedup/air-gap-deduplication-fat-<version>.jar
# If using several instances and different log files for the instances
#ExecStart=/usr/bin/java $JAVA_OPTS -Dlog4j.configurationFile=/etc/airgap/dedup/log4j2.xml -jar /opt/airgap/dedup/air-gap-deduplication-fat-<version>.jar
EnvironmentFile=/path/to/air-gap/dedup-%i.env
Restart=on-failure
User=airgap

[Install]
WantedBy=multi-user.target
```

- Replace `/path/to/air-gap` and `<version>` as needed.
- Each instance will use its own environment file: `dedup-1.env`, `dedup-2.env`, etc.

### 2. Create environment files for each instance

Create `/path/to/air-gap/dedup-1.env` and `/path/to/air-gap/dedup-2.env` for the initial pair. Both files should use the same `APPLICATION_ID`; each should set a unique `STATE_DIR_CONFIG` and, if configured, a unique `INSTANCE_ID`. Use a new unique instance number and state directory for each additional instance.

### 3. Start and enable multiple instances

```sh
sudo systemctl daemon-reload
sudo systemctl start air-gap-dedup@1
sudo systemctl start air-gap-dedup@2
sudo systemctl enable air-gap-dedup@1
sudo systemctl enable air-gap-dedup@2
```

Check status/logs for each instance with:

```sh
sudo systemctl status air-gap-dedup@1
journalctl -u air-gap-dedup@2 -f
```

To add capacity, create another environment file (for example,
`dedup-3.env`) with a unique state directory, then start and enable that
instance:

```sh
sudo systemctl start air-gap-dedup@3
sudo systemctl enable air-gap-dedup@3
```

Continue the same way for further instances. Monitor raw-topic consumer lag
after each change and add instances only while more capacity is needed.

### Setting Java Heap Size

To control the Java heap size for each deduplication service, set the minimum and maximum heap values using the `JAVA_OPTS` environment variable in your per-instance environment file, or directly in the systemd service file.

#### **Option 1: In your environment file (recommended)**

Add to each `dedup-<n>.env`:

```bash
JAVA_OPTS="-Xms512m -Xmx2g"
```

Then, in your systemd service file, update `ExecStart` to:

```bash
ExecStart=/usr/bin/java $JAVA_OPTS -jar /path/to/air-gap/java-streams/target/air-gap-deduplication-fat-<version>.jar
```

#### **Option 2: Directly in the service file**

Set the heap size in the `ExecStart` line:

```bash
ExecStart=/usr/bin/java -Xms512m -Xmx2g -jar /path/to/air-gap/java-streams/target/air-gap-deduplication-fat-<version>.jar
```

Adjust the values (`-Xms` for minimum, `-Xmx` for maximum) as needed for your workload and available memory.

## Checking internal state of a detector

The dedup application exposes a few attributes to JMX. To start the JMX console, make sure Java is installed and execute this in a new termnial:

```bash
jconsole
```

Here, choose the PartitionDedupApp and click on connect.
![JMX Console choose application](img/new_connection.png)

Choose `Insecure connection`, then click on MBeans. Expand the folder: `nu.sitia.airgap`

There's a Props Attributes setting that shows the current configuration of the application:
![JMX Attributes](img/jmx_attributes.png)

You can also check what gaps each partition currently have:
![JMX gaps](img/jmx_gaps.png)

And if you need to, you can also purge a GapDetector (remove gaps and state)
![JMX Purge](img/jmx_purge.png)

Here, the transfer_2 is purged. Previosly it also contained every 5:th event offset, like the other partitions.
![JMX After purge](img/jmx_purged.png)

Don't purge data in a production environment. This will remove the state that tracks what has been delivered and thus what we are missing. This is a development and test feature.

---

## Error messages

### OutOfMemoryError

If the deduplicator tries to allocate memory for a window and fails, it will try to remove the oldest window and then retry the operation. Regardless of the outcome, the following message will be logged, both to the log file and to the deduplication topic.

```Java
OutOfMemoryError while emitting gaps for purged window. Consider increasing MAX_WINDOWS or reducing WINDOW_SIZE.
```

The message will also include some more details regarding the error.
