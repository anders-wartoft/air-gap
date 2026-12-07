# air-gap Kafka to Kafka Topic Transfer over UDP/TCP with Guaranteed Delivery

This project aims to solve the problem of transferring events from a Kafka topic in near real time over an unsecure UDP or TCP connection with guaranteed once-only delivery of the events. This can be useful, e.g., for transmitting log events over a hardware diode. The information leaving the sending side may be encrypted with symmetric keys and the key exchange is automatic with use of public key encryption.

## Overview

In Kafka, events may have a key and a value. The key part of events upstreams will be lost in the transmission, since the key part downstream is used for message identification and thus detection of lost messages (gap-detection).

For resend of lost events that gap-detection identifies, a back channel must be present but can be a manual routine with input from keyboard or from a file transfer. The information is mainly what topic, partition and id to start reading from. The easiest way to do that is to use the create-resend-bundle application that reads the Kafka Gap topic and creates a file with the missing events. The file needs to be copied to upstream and then used with the resend-missing application that reads the missing events and transmits them again to the UDP receiver.

## Quick Start

1. **Clone and build:**

```bash
git clone https://github.com/anders-wartoft/air-gap.git
cd air-gap
make all
```

This will build the upstream and downstream binaries as well as the Kafka Streams Java application for deduplication.

2\. **Run a local test (no Kafka required):**

- Edit `config/upstream.properties` and `config/downstream.properties` as needed (set `targetIP` to your local IP).
- In one terminal:

```bash
go run src/cmd/downstream/main.go config/downstream.properties
```

- In another terminal:

```bash
go run src/cmd/upstream/main.go config/upstream.properties
```

- You should see messages received in the first terminal.

3\. **Next steps:**

- Connect to real Kafka by editing the config files.
- Enable encryption by setting `publicKeyFile` and related fields.
- See the rest of this README and [Deduplication.md](docs/Deduplication.md) for advanced usage, gap detection, and production deployment.
- A short [Installation and Configuration.md](docs/Installation%20and%20Configuration.md) guide is available.
- More help for setting up encryption to Kafka can be found here: [Kafka-encryption.md](docs/Kafka-encryption.md)
- See [Monitoring.md](docs/Monitoring.md) on how to monitor the applications for resource usage etc.
- For OpenTelemetry log output and tamper-evident log hashing, see [Logging.md](docs/Logging.md)
- To set up reduncancy and/or load balancing, see [Redundancy and Load Balancing.md](docs/Redundancy%20and%20Load%20Balancing.md)
- There is a [Resend.md](docs/Resend.md) guide that covers how to resend missing information.
- Finally, frequently asked questions can be found here: [FAQ.md](docs/FAQ.md)

## Notation

There are five executable files that together constitutes the transfer software.

- Upstream - on the sending side of the diode, also used as the name of the program that consumes Kafka events and produces UDP packets
- Downstream - on the receiving side of the diode, also used as the name of the program that receives UDP packets and produces Kafka events for the receiving Kafka
- gap-detector - The program that consumes the freshly written Kafka events from Downstream and looks for missing events. This will also deduplicate the events, so if an event is received more than once downstream, only the first of these will be delivered
- create - This progam consumes information from the gap-detector and creates a json-file with information of what to resend. The json-file, or a start date, is transferred to upstream by other means than IP, since there is a diode in between. On the upstream side, the `resend` application is used to actually resend the events, in parallell with the current log event stream from upstream.
- resend - To resend events, the json file from create can be used, or a start timestamp and optionally a stop timestamp, is used to query the upstream Kafka for those events and `resend` sends those events once more over the diode.

To use guaranteed delivery, you must be able to copy information from the `create` application to the `resend` application but if file transfer is not allowed, a start timestamp entered on the command line will suffice, but will probably result in more events being delivered over the diode.

![air-gap flow](docs/img/air-gap%20flow.png)

N.B., neither the configuration files nor the key files are shown in the above image.

upstream reads from a Kafka topic specified in the upstream configuration file. It then enrypts the data and sends it over the UDP connection, that might include a hardware diode. Packets that are more than MTU in size (with header) will get fragmented and sent as several UDP packets. Downstream listens to UDP packets, performs defragmentation and decryption of the content and writes to a Kafka instance and topic specified in the downstream configuration file.

Downstream Kafka contains three topics: one that downstream writes to, that is read by the deduplicator and saved as a deduplicated stream of events. Any missing events are identified by the key they should have by the gap-detector and those gaps are reported to the third Kafka topic downstream.
The first topic may contain duplicates but the one from the deduplicator should very rarely contain duplicates. Consume the gap-detector output topic, and send to your SIEM of choice. The data sent from Kafka upstream to Kafka downstream is treated as bytes and not strings, so any string encoding in upstream should be present in the final Kafka topic. Binary data, like files and images are also acceptable payloads to the downstream Kafka.

## Getting started

For automated Docker testcase selections, JSON/JUnit CI reports, and GitLab
examples, see the [test runner CI guide](tests/env/README.md#ci-batch-runs-and-machine-readable-results).

### Properties file comments

Application properties files use `key=value`. A `#` starts a comment at the
beginning of a line (after optional indentation) or immediately after a space
or tab. Everything after that comment marker is ignored. Other `#` characters
are literal:

```properties
# Full-line comment
id=tcp#1
targetPort=1234  # Destination port
```

These rules apply to upstream, downstream, resend, create, and gaps properties
files, including SIGHUP TLS and log-signing reloads. Command-line arguments,
environment values, and input-filter rule files are not affected.

Quotes and backslashes do not escape comment markers. Existing properties
values containing a literal space/tab followed by `#` will now be truncated
there; supply such values through a supported environment or command-line
override instead.

Upstream Kafka topic names must not contain underscores (`_`). Upstream rejects
such configured names at startup because underscores delimit event identities;
otherwise deduplication can pass those events through without deduplicating
them. Renaming or replacing an existing source topic requires a migration plan.
Topic settings cannot be changed through TLS certificate reload.

### Very simple use case

To enable users to get started without Kafka and without hardware diode, use the following properties files:

- upstream.properties
- downstream.properties

These properties files are configured for getting a few random strings instead of reading from Kafka and to send with UDP without encyption. Change the targetIP in upstream.properties to the one you would like to send to. The targetIP in downstream.properties is set to 0.0.0.0 so it will bind to all addresses.

In one terminal, start the server with:

```bash
go run src/cmd/downstream/main.go config/downstream.properties
```

In a new terminal, start the client (sender) with:

```bash
go run src/cmd/upstream/main.go config/upstream.properties
```

A few messages should now be sent from upstream and received by downstream. From here, add encryption and connections to Kafka to enable all features.

## Principle of Transmission

### Upstream

Upstream has two main purposes, to read events from the upstream Kafka, and to send the events to the UDP receiver. Since the UDP transmission may be insecure, we may encrypt the events using symmetric AES256 in GCM mode. The key is generated on startup, and at configurable intervals. The key is also sent over the UDP transmission to the receiver, encrypted with the receiver's public key, that we store in a file upstream. To change the public key, it should suffice to add a new key and change the configuration file to point to the new key. When the next key generation is set, the new key will be used instead of the old.

The encryption is only enabled if the `encrypted` property is set to true and the `publicKeyFile` is set to the downstream public certificate pem file.

### Downstream

Downstrem should receive UDP data (encrypted and unencrypted) and write events to the downstream Kafka on a configured topic. When upstream starts, cleartext events will be generated, as well as an encrypted key (if encryption is enabled). The cleartext messages should be forwarded to the downstream Kafka, key exchange messages should be handled internally and encrypted messages should be decrypted and then forwarded to the downstream Kafka.

On downstream startup, a file glob is read from the configuration file. When a key exchange message is received, the file glob is used to load all private key files that matches the glob. The encrypted message is decrypted with all the private keys until one succeeds. To know if an encryption was successful or not, the symmetric key that upstream sends is prepended with a known string before encryption, a so called guard. When the decrypted message starts with the guard, the rest is used as the new symmetric key. Downstream writes the events to the downstream Kafka with the upstream Kafka topic name, partition id and position as the downstream key. The name of the downstream Kafka topic downstream writes to is configurable. That topic is then consumed by gap-detection.

#### Performance

UDP receive is normally faster than Kafka writes. Downstream receives and decrypts events, then copies them into a bounded dispatcher queue. Full batches dispatch immediately; partial batches flush on a 10 ms timer. The franz-go asynchronous producer forms Kafka requests and reports their results independently. When the pending batch is full, receiver workers wait for space: TCP backpressures its sender, while UDP can lose packets when its receive buffers fill. Socket acceptance and enqueue statistics are not Kafka delivery acknowledgments. If the performance is not enough, first try to add nodes to the Kafka cluster and add the nodes to the bootstrapServers configuration in the downstream process. You can also try to add several events together before writing them to the upstream Kafka, since there is some overhead for each Kafka event, especially for writing. As a last resort, the upstream sender can be set to throttle (eps property), e.g., by adding a small time.Sleep after each sent event. You should be able to securely transmit tens of thousand events every second using one transmission chain, but for large installations you might have to add more sender/receiver chains, as well as upgrade the Kafka instances.

#### Upstream memory bounds for large Kafka records

`eps` limits event rate but does not bound memory when Kafka records are
large. Upstream therefore also bounds franz-go fetches and buffered records and
uses the process cgroup limit for adaptive backpressure:

```properties
kafkaFetchDefaultBytes=1048576
kafkaMaxMessageBytes=10485760
kafkaChannelBufferSize=4
kafkaMaxProcessingTimeMs=30000
memoryLimitBytes=0
memoryHighWatermarkPercent=80
memoryLowWatermarkPercent=70
memoryCheckIntervalMs=100
memoryStallStatusIntervalSeconds=60
goMemoryLimitPercent=60
```

`memoryLimitBytes=0` detects the effective cgroup v2/v1 limit, falling back to
process RSS and system memory outside a cgroup. A positive value can lower the
detected limit, which is useful for a stricter application budget. At the high
watermark upstream stops admitting records from franz-go; it resumes at the low
watermark. The gap between them prevents rapid oscillation. Both transitions
are reported through [configurable Airgap events](#configurable-airgap-events):

```properties
memoryHighWatermarkLog=WARN:Upstream {upstreamId} entering high memory watermark. Pausing Kafka record admission at {memoryCurrentBytes} of {memoryUsedLimitBytes} bytes ({memoryUsedPercent} percent, from {memorySource}).
memoryLowWatermarkLog=NONE
```

Healthy memory samples are shared for at most 1 ms across partition claims
to avoid reading cgroup files for every record. Paused claims still sample
at `memoryCheckIntervalMs` and immediately after reclamation.

The resume event is `NONE` by default: the pause is the event worth alerting
on, and a pause that resolves itself does not need a record. Set it to a
`LEVEL:message` value to measure how long throttling lasted.

While paused, upstream forces garbage collection and returns idle Go heap
pages to the OS, at most once per second across all partition claims. This
allows recovery even when stopped admission no longer allocates enough to
trigger GC. Admission still waits for **total measured memory** to reach the
low watermark; it never bypasses the limit or drops records to make progress.
Live buffers, other processes in the cgroup, and non-Go memory cannot be
reclaimed this way and still require an adequate memory budget.

If admission stays continuously paused for `memoryStallStatusIntervalSeconds`
(default **60 seconds**), upstream writes a local WARN and sends a downstream
`STATUS`, repeating at that interval until recovery. Each alert identifies
the upstream, pause duration, measured bytes, effective limit, resume threshold
and memory source. Downstream routes these records to `internalTopic`, not the
event topic. Separate short pauses do not accumulate; the timer resets on
resume. Set the interval to **0** to disable both periodic alerts (watermark
transition logs remain independently configurable).

This interval is independent of `logStatistics`; alerts still run when
statistics are disabled. Delivery is best effort, not an acknowledgment that
the downstream received the alert. Transport errors are logged; only one
STATUS delivery may be in flight, with no pending-message queue. A blocked
delivery does not stop local warnings, memory reclamation or shutdown.
Normal log-level filtering applies to local WARNs. These alerts describe
memory backpressure and do not change Kafka cluster health status.

#### Admin response to a sustained memory stall

When the stall warning repeats, use the upstream ID and the reported
`current`, `limit`, `resume_at`, and `source` values to identify the affected
instance and its memory budget. Check the upstream service and recent logs
(`systemctl status upstream` and `journalctl -u upstream` on the example
systemd installation), then check its cgroup memory usage and Kafka consumer
lag. A short pause that resumes is expected backpressure; the stall timer
resets on resume.

If usage remains above `resume_at`, determine what is holding memory. Review
large-record and fetch settings (`kafkaMaxMessageBytes`,
`kafkaFetchDefaultBytes`, `kafkaChannelBufferSize`) and the number of active
sending threads, as well as downstream send speed. Reduce fetch sizes,
buffering, record size, or concurrency when they exceed the available budget;
otherwise, increase the service memory budget only if the host has capacity.
Keep the high/low watermark gap valid and the enabled Go target below the low
watermark. Forced garbage collection cannot release live buffers or memory
used by other processes, so restarting or repeatedly collecting garbage is
not a durable fix for a working set that does not fit.

Use the local WARN as the source of truth if a downstream STATUS is missing:
STATUS delivery is best effort. A memory-stall alert is not by itself evidence
of a Kafka outage; investigate Kafka connectivity separately if its own logs
or metrics indicate a problem.

The Go soft memory target defaults to 60%, below the 70% resume threshold,
leaving headroom for memory outside the Go runtime. An enabled
`goMemoryLimitPercent` must be strictly below `memoryLowWatermarkPercent`;
existing explicit 70/70 configurations must be changed before upgrading.
Ten percentage points of headroom is a starting point, not a guarantee for
every partition count or payload size. A value of `0` leaves the runtime
limit unchanged, including any `GOMEMLIMIT` supplied in the environment.

#### Setting the memory values

All percentages use the same effective byte limit, not a percentage of one
another. With `MemoryMax=1G` (1 GiB), the defaults give a Go soft target of
about 614 MiB, resume at 717 MiB, and pause at 819 MiB. Go's target covers
runtime-managed memory, not all memory charged to the cgroup, and is soft:
the runtime may exceed it when the live working set cannot be collected.

| Properties key | Environment override | CLI override |
|---|---|---|
| `goMemoryLimitPercent` | `AIRGAP_UPSTREAM_GO_MEMORY_LIMIT_PERCENT` | `--goMemoryLimitPercent=60` |
| `memoryLowWatermarkPercent` | `AIRGAP_UPSTREAM_MEMORY_LOW_WATERMARK_PERCENT` | `--memoryLowWatermarkPercent=70` |
| `memoryHighWatermarkPercent` | `AIRGAP_UPSTREAM_MEMORY_HIGH_WATERMARK_PERCENT` | `--memoryHighWatermarkPercent=80` |
| `memoryLimitBytes` | `AIRGAP_UPSTREAM_MEMORY_LIMIT_BYTES` | `--memoryLimitBytes=1073741824` |
| `memoryCheckIntervalMs` | `AIRGAP_UPSTREAM_MEMORY_CHECK_INTERVAL_MS` | `--memoryCheckIntervalMs=100` |
| `memoryStallStatusIntervalSeconds` | `AIRGAP_UPSTREAM_MEMORY_STALL_STATUS_INTERVAL_SECONDS` | `--memoryStallStatusIntervalSeconds=60` |

Precedence is **defaults < properties file < environment < command line**;
startup validation and production warnings evaluate the resulting values.
For example:

```bash
AIRGAP_UPSTREAM_GO_MEMORY_LIMIT_PERCENT=60 \
  ./upstream upstream.properties --memoryLowWatermarkPercent=70
```

Changing only the properties file has no effect if an environment or CLI
override still supplies the old value. A positive `goMemoryLimitPercent`
sets the runtime target at startup and overrides an inherited `GOMEMLIMIT`.
With `0`, upstream does not set that target; the inherited runtime setting
may therefore be too high or unlimited.

| Go target / low watermark | Startup behavior |
|---|---|
| `60 / 70` | Accepted; default headroom. |
| `61 / 70` or `69 / 70` | Accepted, but WARN at startup and shutdown: less than 10 percentage points of headroom. |
| `70 / 70` or `80 / 70` | Rejected before Kafka consumption; enabled target must be strictly below the resume watermark. |
| `0 / 70` | Accepted, but WARN at startup and shutdown: automatic runtime-limit override is disabled. Check inherited `GOMEMLIMIT`. |

Also required: `0 < low < high <= 100`. Kafka input emits
an additional startup/shutdown warning when `high - low < 5` percentage
points. For example, high/low `74/70` warns, while `75/70` and the default
`80/70` do not. This checks hysteresis separately from Go memory headroom:
a narrow gap can cause frequent pause/resume cycles and repeated reclamation,
not necessarily a permanent stall. Keep adequate gaps for both relationships.

Warning output uses
`[PRODUCTION-CONFIG]` at WARN severity even when the configured log level is
ERROR or FATAL. Rejected configurations exit during startup, so they cannot
produce an orderly shutdown warning block. No percentage combination alone
guarantees progress: size live Kafka fetches and per-partition buffers, and
leave room for cgroup-charged non-Go memory. Increase the service's memory
budget or reduce fetch sizes/buffers if live usage cannot reach the low
watermark; forced collection cannot free live data.

Upstream consumes bounded poll batches and handles each Kafka record
synchronously until its transport send has finished. `kafkaMaxProcessingTimeMs`
remains accepted for configuration-file compatibility but does not configure a
franz-go timeout. Slow processing is instead bounded by the current poll batch;
persistent overload remains visible as consumer lag.

Delayed sending threads wait until each record's Kafka timestamp plus the
configured delay. Kafka consumer groups remain independent per sending
thread, and offsets are marked only after delivery. A delayed partition can
hold up the next bounded poll batch for its group but does not hold up the
immediate group. `kafkaDelayedReadBuffer` remains accepted for configuration
compatibility; franz-go does not use the former Sarama delayed-reader buffer.

For a staging burst, copy [downstream.sh](tests/env/downstream.sh) and
[upstream.sh](tests/env/upstream.sh) to their respective Linux hosts.
Run the downstream collector first and wait for `Baseline saved`, then
start the upstream producer:

```sh
# Downstream host (add the incoming topic as another argument if needed)
bash downstream.sh DEST_BROKER:9093 /path/to/client.properties export
# Upstream host
bash upstream.sh SOURCE_BROKER:9093 /path/to/client.properties export
```

Use the exact Kafka client properties path on each host. The scripts need
read access to the relevant logs and client properties; use `sudo -A bash`
if that requires elevation. Set `UPSTREAM_LOG` or `DOWNSTREAM_LOG` if the
service uses a different path. The default load is 1.8 million records of
600 bytes at 60,000 records/s; override `NUM_RECORDS`, `RECORD_SIZE`, or
`THROUGHPUT` for a smaller trial.

Once the delayed copy has drained and the next statistics lines have been
logged, press Enter on both hosts. Each script prints the name of its report.
The downstream report contains before/after UDP counters and Kafka end
offsets, plus the Airgap statistics and a capped excerpt of producer errors.
If the broker fails, finish the collectors anyway; failed offset queries
are recorded without losing the UDP and log evidence.

Keep Kafka retention longer than the sending delay plus expected outage and
lag, and monitor consumer lag and subscription churn. Do not set the
processing timeout to the full delay (for example 24 hours): a blocked
partition can delay other partitions on the same broker. TC-49 exercises
short waits, rebalancing and a 30-partition burst; it is not a production
throughput benchmark or a 24-hour soak test.

`kafkaMaxMessageBytes` must be at least as large as the largest permitted
Kafka record and no larger than the memory envelope can safely transform.
Records above it fail explicitly instead of growing the process without a
bound. Each sending thread has its own Kafka consumer, so capacity planning
must include approximately:

```text
fixed working set
+ sending threads × assigned partitions × partition buffers and fetch batches
+ waiting records and compression/encryption/fragmentation copies per active partition
+ additional delayed-fetch clients, Kafka, TLS, sockets, stacks, and GC headroom
```

Keep the systemd `MemoryHigh`/`MemoryMax` limits as the final operating-system
boundary. The Go soft heap limit and adaptive throttle reduce pressure before
that boundary; they do not replace it.

#### Configurable Airgap events

Events that report something an operator may need to act on are configured with
a single property that carries both the severity and the text:

```properties
memoryHighWatermarkLog=WARN:Upstream {upstreamId} entering high memory watermark.
memoryLowWatermarkLog=NONE
lostEvent=INFO:Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}.
```

The value is either `NONE`, which turns the event off completely, or
`LEVEL:message`. The level is the text before the first colon and may be
`TRACE`, `DEBUG`, `INFO`, `WARN`, `ERROR` or `FATAL`; everything after it is the
message. A value whose prefix is not a level is used as the message in its
entirety at the event's default level, so a message may contain colons without
being quoted. Upstream warns at startup when a prefix looks like a misspelled
level.

Every configuration property is available as a `{placeholder}` in every
message, and placeholder names are matched ignoring case and underscores. So
`{lostEventDirectory}`, `{lost_event_directory}` and `{LostEventDirectory}` are
the same placeholder, whichever notation the configuration file uses. An
unknown placeholder is left exactly as written, so a typo is visible in the
output instead of silently rendering an empty field.

Four settings hold something other than a configured value, so they resolve to
a description of their state rather than to their contents:

| Placeholder | Resolves to |
| --- | --- |
| `{key}`, `{newkey}` | `(redacted)` when a symmetric key is in use, `(none)` when it is not. A message is written to the log and, for a lost event, delivered downstream, and the symmetric key is exactly what protects that delivery, so the material itself is never rendered. |
| `{publicKey}` | The SHA-256 fingerprint of the key read from `publicKeyFile`, for example `SHA256:k7p...=`, or `(none)`. A public key is not secret, but its PEM body is far too long for a log line. |
| `{filter}`, `{inputFilter}` | `(set)` or `(none)`. These are compiled from `deliverFilter` and `inputFilterRules`, which are available verbatim under their own names. |
| `{translations}` | The topic translations in force as `from=to` pairs, or `(none)`. |

Each event adds its own context placeholders on top of the configuration:

| Event | Context placeholders |
| --- | --- |
| `memoryHighWatermarkLog`, `memoryLowWatermarkLog` | `{memoryCurrentBytes}`, `{memoryUsedLimitBytes}`, `{memoryUsedPercent}`, `{memorySource}` |
| `lostEvent`, `airgapLostEventMessage` | `{topic_name}`, `{partition}`, `{row}`, `{reason}`, `{eventBytes}`, `{lostEventFile}` |
| `lostMessageTruncatedMessage` | `{fileName}`, `{fileDate}`, `{diskFreeBytes}`, `{fileSize}`, `{action}` |

`{memoryUsedLimitBytes}` is the limit actually in force, which may be the
detected cgroup limit; `{memoryLimitBytes}` keeps its meaning as the configured
property.

Every event also carries its OTel attributes regardless of the configured text,
so machine-readable processing does not depend on the wording. All of these
properties can be overridden with environment variables and command-line
arguments in the usual way, for instance
`AIRGAP_UPSTREAM_MEMORY_HIGH_WATERMARK_LOG` or `--lostEvent=NONE`.

#### Airgap Lost Event (ALE) guard

Backpressure delays a record; it cannot make an oversized record deliverable.
When upstream cannot deliver a record it would otherwise have to choose between
two bad options: discard it, which makes the gap detector pull the offset into
resend bundles forever, or refuse to commit it, which stalls the partition.

Instead upstream forwards a short guard payload under the *same* message id:

```text
AIRGAP LOST EVENT: Event transfer 3:91824 couldn't be delivered due to message size 12582912 bytes exceeds maxEventBytes 6291456 bytes. Original event file on upstream machine Upstream_1: /airgap/lost_events/transfer_3_91824-123.bin. Max message length is 6291456.
```

Downstream sees a continuous offset sequence, so the event is not resent, and
the loss is explicit and searchable in the delivered data. Each lost event is
also reported through the configurable `lostEvent` event, always carries
`eventName=message.lost`, and is counted as `lost_events` /
`total_lost_events` in the statistics record.

Framing failures, including encoded messages over 2,147,483,647 bytes or the
upstream `maxNrMessages` limit, use the same lost-event handling. Set upstream
`maxNrMessages` to no more than the downstream value; both default to 4096.
The limit applies after compression and encryption. The saved payload is the
original before compression or encryption. Saving is disabled when
`lostEventDirectory` is empty; write failures are logged and do not prevent
guard delivery. `{lostEventFile}` reports the actual file or says it was not
saved, so use it in custom templates instead of asserting that a file exists.
If an enabled guard cannot itself be encoded, upstream leaves the record
unacknowledged instead of sending an empty message.

```properties
maxEventBytes=6291456
lostEventGuard=true
lostEvent=INFO:Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}. Original event file on upstream machine {upstream_id}: {lostEventFile}.
airgapLostEventMessageFormat=text
airgapLostEventMessage=AIRGAP LOST EVENT: Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}. Original event file on upstream machine {upstream_id}: {lostEventFile}. Max message length is {kafkaMaxMessageBytes}.
lostEventDirectory=/airgap/lost_events/
lostEventDirectoryCompressAfterDays=7
lostEventDirectoryDeleteAfterDays=60
lostMessageTruncatedMessageFormat=text
lostMessageTruncatedMessage=AIRGAP LOST MESSAGE TRUNCATED: The message file {fileName} created on {fileDate} was truncated by upstream due to lack of disc space. Current disc free space is {diskFreeBytes} bytes and the truncated file was {fileSize} bytes.
```

| Setting | Default | Meaning |
| --- | --- | --- |
| `maxEventBytes` | `0` (disabled) | Largest record upstream forwards. Larger records are replaced by a guard. |
| `maxNrMessages` | `4096` | Maximum fragments upstream sends for an event; set no higher than downstream's `maxNrMessages`. |
| `lostEventGuard` | `true` | When `false`, an undeliverable record is discarded instead of being replaced by a guard. |
| `lostEvent` | `INFO:...` | Log record written when an event is lost. `NONE` turns it off. |
| `airgapLostEventMessageFormat` | `text` | Rendering mode for the guard payload: `text` or `json`. |
| `airgapLostEventMessage` | the text above | Payload delivered in place of the record. |
| `lostEventDirectory` | `/airgap/lost_events/` | Directory where the original payload of a lost event is written, one file per event, for later inspection. Empty disables it, and the guard then says so instead of pointing at a directory. |
| `lostEventDirectoryCompressAfterDays` | `7` | Old files in the lost-event directory are zipped after this many days to make room. |
| `lostEventDirectoryDeleteAfterDays` | `60` | Old files are removed after this many days, even if they were not already archived. |
| `lostMessageTruncatedMessage` | `AIRGAP LOST MESSAGE TRUNCATED: ...` | Status message emitted when a lost-event file is pruned or truncated to reclaim disk space. `NONE` disables it. |
| `lostMessageTruncatedMessageFormat` | `text` | Rendering format for the status message: `text` or `json`. |

#### Lost-event disk retention

Retaining the original payload makes an ALE auditable, but an unbounded
`lostEventDirectory` can fill the filesystem and affect Kafka, logging, and the
rest of the host. For production, put `lostEventDirectory` on a separate
filesystem or partition, with sufficient capacity and space monitoring, so
lost-event files cannot fill the filesystem used by the operating system,
Kafka, or logs. Ensure the underlying storage is also capacity-isolated.
If the lost-event filesystem fills, saving originals can still fail.
Lost-event writes and retention use an advisory directory lock; all Airgap
instances sharing the directory must support it. Other programs must not
modify files there. Interrupted temporary writes are removed on the next
lost-event write.

The recommended retention policy is layered:

1. Alert on filesystem utilization before upstream needs to reclaim space.
2. Compress older payloads to reduce their footprint.
3. Delete payloads after a documented retention period.
4. If a new lost-event payload still does not fit, remove the oldest remaining
   files first rather than letting the write fail silently.

Upstream applies that policy before every lost-event write. It first deletes
files older than `lostEventDirectoryDeleteAfterDays`, including existing
archives. It then compresses non-zip files older than
`lostEventDirectoryCompressAfterDays`. Deletion deliberately runs first, and a
new archive keeps both the filesystem mtime and the ZIP-entry mtime of its
source, so compression cannot reset a 60-day retention clock. Finally,
upstream checks whether the filesystem has room for the new payload plus a
small write margin. If not, it removes the oldest remaining regular files
until the payload fits or no candidates remain. Set either age to `0` to
disable that stage.

Every successful Go removal of a content file—including removal of a source
after compression, scheduled deletion, emergency eviction, and cleanup of a
partial failed write—produces:

- a local record with `eventName=message.lost.truncated`; and
- a wire message with protocol type `STATUS` and id `STATUS`.

Because `STATUS` is not a `topic_partition_row` id, downstream writes it to its
configured `internalTopic`, where an operator can alarm on
`eventName=message.lost.truncated`. The status context contains `{fileName}`,
`{fileDate}`, `{diskFreeBytes}`, `{fileSize}` and `{action}`. The action is
`compressed`, `deleted`, `evicted`, or `write_failed`. `NONE` disables the
configurable status record, although the ordinary operational log still says
which file was removed. A transport failure is logged locally; it does not
undo a removal that already succeeded.

A JSON/OTLP-shaped status configuration is:

```properties
lostMessageTruncatedMessageFormat=json
lostMessageTruncatedMessage=WARN:{"eventName":"message.lost.truncated","severityText":"WARN","body":{"stringValue":"AIRGAP LOST MESSAGE TRUNCATED: The message file {fileName} created on {fileDate} was truncated by upstream due to lack of disc space. Current disc free space is {diskFreeBytes} bytes and the truncated file was {fileSize} bytes."},"attributes":[{"key":"file.name","value":{"stringValue":"{fileName}"}},{"key":"file.mtime","value":{"stringValue":"{fileDate}"}},{"key":"file.size","value":{"intValue":"{fileSize}"}},{"key":"airgap.disk.free_bytes","value":{"intValue":"{diskFreeBytes}"}},{"key":"service.instance.id","value":{"stringValue":"{upstreamId}"}},{"key":"airgap.event.lost.action","value":{"stringValue":"{action}"}}]}
```

For example, a compressed source produces:

```json
{
  "eventName": "message.lost.truncated",
  "severityText": "WARN",
  "body": {
    "stringValue": "AIRGAP LOST MESSAGE TRUNCATED: The message file transfer_3_91824.bin created on 2026-10-04T09:47:42Z was truncated by upstream due to lack of disc space. Current disc free space is 1048576000 bytes and the truncated file was 12582912 bytes."
  },
  "attributes": [
    {"key": "file.name", "value": {"stringValue": "transfer_3_91824.bin"}},
    {"key": "file.mtime", "value": {"stringValue": "2026-10-04T09:47:42Z"}},
    {"key": "file.size", "value": {"intValue": "12582912"}},
    {"key": "airgap.disk.free_bytes", "value": {"intValue": "1048576000"}},
    {"key": "service.instance.id", "value": {"stringValue": "Upstream_1"}},
    {"key": "airgap.event.lost.action", "value": {"stringValue": "compressed"}}
  ]
}
```

If retention must be managed externally instead, the following Bash example
uses configurable ages, deletes expired files before compression, preserves
the source mtime on each archive, and safely handles spaces in file names.
Run it as the same account that owns `lostEventDirectory`; the `zip` command
must be installed:

```bash
#!/usr/bin/env bash
set -euo pipefail

directory="${LOST_EVENT_DIRECTORY:-/airgap/lost_events}"
compress_after_days="${COMPRESS_AFTER_DAYS:-7}"
delete_after_days="${DELETE_AFTER_DAYS:-60}"

# Delete first, otherwise compressing an already-expired source would create a
# fresh archive and accidentally restart its retention clock.
if (( delete_after_days > 0 )); then
    find "$directory" -type f -mtime "+$delete_after_days" -print -delete
fi

if (( compress_after_days > 0 )); then
    while IFS= read -r -d '' source; do
        archive="${source}.zip"
        temporary="${source}.tmp.zip"
        [[ -e "$archive" ]] && continue
        rm -f -- "$temporary"
        zip -jq "$temporary" "$source"
        touch -r "$source" "$temporary"
        mv -- "$temporary" "$archive"
        rm -- "$source"
    done < <(find "$directory" -type f ! -name '*.zip' -mtime "+$compress_after_days" -print0)
fi
```

External scripts cannot emit upstream's status protocol message. If this
procedure is used instead of the built-in policy, route its output to the
host's monitoring system and alert on every deletion or failed archive.

Keep the exact `AIRGAP LOST EVENT` marker in `airgapLostEventMessage`. In text
mode it should start the payload; a JSON template normally puts it in `body`.
It is what downstream and operators search for to find every event that was
lost in transfer.

To deliver the guard as an OTLP-shaped JSON LogRecord, set the format to
`json`. The property value must be one JSON object on one line:

```properties
airgapLostEventMessageFormat=json
airgapLostEventMessage={"eventName":"message.lost","severityText":"ERROR","body":{"stringValue":"AIRGAP LOST EVENT: Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}"},"attributes":[{"key":"messaging.destination.name","value":{"stringValue":"{topic_name}"}},{"key":"messaging.destination.partition.id","value":{"stringValue":"{partition}"}},{"key":"messaging.kafka.offset","value":{"intValue":"{row}"}},{"key":"error.type","value":{"stringValue":"airgap.event.lost"}},{"key":"airgap.event.lost.reason","value":{"stringValue":"{reason}"}},{"key":"service.instance.id","value":{"stringValue":"{upstreamId}"}},{"key":"airgap.event.lost.file","value":{"stringValue":"{lostEventFile}"}},{"key":"airgap.message.size","value":{"intValue":"{eventBytes}"}}]}
```

That produces a compact record shaped like:

```json
{
  "eventName": "message.lost",
  "severityText": "ERROR",
  "body": {
    "stringValue": "AIRGAP LOST EVENT: Event transfer 3:91824 couldn't be delivered due to message size 12582912 bytes exceeds maxEventBytes 6291456 bytes"
  },
  "attributes": [
    {
      "key": "messaging.destination.name",
      "value": {
        "stringValue": "transfer"
      }
    },
    {
      "key": "messaging.destination.partition.id",
      "value": {
        "stringValue": "3"
      }
    },
    {
      "key": "messaging.kafka.offset",
      "value": {
        "intValue": "91824"
      }
    },
    {
      "key": "error.type",
      "value": {
        "stringValue": "airgap.event.lost"
      }
    },
    {
      "key": "airgap.event.lost.reason",
      "value": {
        "stringValue": "message size 12582912 bytes exceeds maxEventBytes 6291456 bytes"
      }
    },
    {
      "key": "service.instance.id",
      "value": {
        "stringValue": "Upstream_1"
      }
    },
    {
      "key": "airgap.event.lost.file",
      "value": {
        "stringValue": "/airgap/lost_events/transfer_3_91824-1791965041406.bin"
      }
    },
    {
      "key": "airgap.message.size",
      "value": {
        "intValue": "12582912"
      }
    }
  ]
}
```

This is a single OTLP JSON `LogRecord`, not a complete
`ExportLogsServiceRequest` envelope. Placeholders in JSON mode must occur
inside JSON string values, not property names, including OTLP `intValue` fields
because the OTLP JSON mapping represents 64-bit integers as strings. Upstream
parses the configured object before startup and rejects malformed JSON. For
each guard it substitutes the placeholders and serializes the object again
with Go's JSON encoder, so `"`, `\`, tabs, newlines and other control
characters in values cannot break the JSON payload. The format can also be set
with `AIRGAP_UPSTREAM_AIRGAP_LOST_EVENT_MESSAGE_FORMAT=json` or
`--airgapLostEventMessageFormat=json`.

Guards are also emitted when encryption of a record fails, so an unencryptable
payload never leaves as cleartext and never silently disappears.

Keep `maxEventBytes` at or below `kafkaMaxMessageBytes`. Records larger than
`kafkaMaxMessageBytes` are skipped by the Kafka client before upstream sees
them, so no guard can be produced for them; upstream warns at startup if the
two are configured the other way around.

### Automatic resend

Since UDP is an unreliable protocol, you can set up air-gap to automatically resend logs at specific time intervals. In the upstream property file, add the following property:
`sendingThreads=[{"Name": seconds-delay}, ... ]`

Example:

```bash
groupID=testGroup
sendingThreads=[{"now": 0}, {"3minutes-ago": -180}]
```

For each name-delay, a thread will be created in upstream. Each thread connects to Kafka with a group name that consists of the groupID from the property file, a "-" character, and the name from the sendingThreads property. In the example above, two threads will be created. One named "now" with 0 seconds delay and one named "3minutes-ago" with 180 seconds delay.

The thread with name "now" will connect to Kafka with a group id of "testGroup-now" and the other thread "testGroup-3minutes-ago".

When a thread reads a message in Kafka, it will check if the Kafka timestamp - the delay (delay is a negative number) is at least equal to, or greater than, the current time. If not, it will sleep until the time is right to send.

If a message is read but not delivered (because the thread is sleeping) and the application terminates, then the event will be resent when the application is restarted, since the thread will read the same message again and check if the time is right to send. This means that if you have a thread with a delay of 3 minutes, and you terminate the application, the in-flight message (the one the thread was sleeping on) will be resent when you restart. Delivered offsets are committed about once per second (and when partitions are rebalanced), so a crash can also replay the last few already-delivered records since the previous commit; the downstream deduplicator removes such duplicates. If the application was down longer than the delay (e.g., 5 minutes with a 3-minute delay), the message will be delivered immediately without any additional wait.

### Deduplication and Gap Detection

This is covered in the [Deduplication.md](docs/Deduplication.md) documentation

For production operation of the Java deduplicator, these environment variables control startup/recovery behavior:

- `FAIL_FAST` (`true`/`false`) - If `true`, the process exits with non-zero status on terminal Kafka Streams errors. Temporary Kafka outages remain in-process so Kafka Streams can reconnect.
- `FAIL_FAST_STARTUP_TIMEOUT_MS` - Diagnostic interval while waiting to reach `RUNNING`; state restoration continues after the interval.
- `FAIL_FAST_CHECK_INTERVAL_MS` - Interval for runtime Kafka connectivity diagnostics in fail-fast mode.
- `FAIL_FAST_CHECK_TIMEOUT_MS` - Timeout per diagnostic connectivity probe.
- `RETRY_BACKOFF_MS` - Base retry delay when `FAIL_FAST=false`.
- `RETRY_BACKOFF_MAX_MS` - Maximum exponential retry delay when `FAIL_FAST=false`.
- `RETRY_BACKOFF_JITTER_PCT` - Retry jitter percentage (`0-100`) applied to avoid synchronized restarts.

When `INSTANCE_ID` is set, dedup also uses it as Kafka's static `group.instance.id`. Set
`KAFKA_GROUP_INSTANCE_ID` to override that identity explicitly.

See [Deduplication.md](docs/Deduplication.md) for defaults and full tuning guidance.

### Using Gap Detection Events to Resend from Upstream

See [Resend.md](docs/Resend.md) for details regarding the create and resend applications.

## Keys

Generate keystore with certificate or obtain otherwise.

```bash
keytool -genkey -alias keyalias -keyalg RSA -validity 365 -keystore keystore.jks -storetype JKS
```

Export the java keystore to a PKCS12 keystore:

```bash
keytool -importkeystore  -srckeystore keystore.jks  -destkeystore keystore.p12  -deststoretype PKCS12 -srcalias keyalias
```

Export certificate using openssl:

```bash
openssl pkcs12 -in keystore.p12  -nokeys -out cert.pem
```

Export unencrypted private key:

```bash
openssl pkcs12 -in keystore.p12  -nodes -nocerts -out key.pem
```

Now, add the cert.pem to upstream (public key) and the
key.pem to downstream. Downstream can have several private keys,
if all of the filenames are covered by the same file glob

### Upstream certificate (for TCP mTLS and future UDP signing)

Certificates follow the X.509 standard and use `.crt` / `.key` file extensions.
Private keys are AES-256 encrypted; the passphrase is stored in a separate password file
(one line, no trailing whitespace). The same certificate and key are used for TCP mTLS
(authenticating upstream to downstream) and will also be used for UDP payload signing
in a future update.

```bash
# Generate a CA key and self-signed CA certificate (do this once per environment)
openssl genrsa -out ca.key 4096
openssl req -new -x509 -key ca.key -out ca.crt -days 3650 \
  -subj "/C=SE/O=MyOrg/CN=AirGap-CA"

# ── Upstream certificate ──────────────────────────────────────────────────────

# Choose a passphrase and save it to a file (no trailing newline, not stored in shell history)
# Linux:
read -s -p "Enter passphrase for upstream key: " UPSTREAM_PW
# MacOS
printf "Enter passphrase for upstream key: "
read -s UPSTREAM_PW
# Windows
$UPSTREAM_PW = Read-Host "Enter passphrase for upstream key"
# Save passphrase to file with restricted permissions and unset variable
printf '%s' "$UPSTREAM_PW" > upstream.key.pw && unset UPSTREAM_PW
chmod 600 upstream.key.pw

# Generate an AES-256 encrypted private key
openssl genrsa -aes256 -passout file:upstream.key.pw -out upstream.key 2048

# Create a CSR — adjust -subj to match your organisation.
# The Common Name (CN) is matched by downstream via tcpTLSClientCNRegex.
openssl req -new -key upstream.key -passin file:upstream.key.pw -out upstream.csr -subj "/C=SE/O=MyOrg/CN=upstream-1"

# Sign the CSR with the CA
openssl x509 -req -in upstream.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out upstream.crt -days 825

# ── Downstream certificate ────────────────────────────────────────────────────

# Linux
read -s -p "Enter passphrase for downstream key: " DOWNSTREAM_PW
# MacOS
printf "Enter passphrase for downstream key: "
read -s DOWNSTREAM_PW
# Windows
$DOWNSTREAM_PW = Read-Host "Enter passphrase for downstream key"

printf '%s' "$DOWNSTREAM_PW" > downstream.key.pw && unset DOWNSTREAM_PW
chmod 600 downstream.key.pw

openssl genrsa -aes256 -passout file:downstream.key.pw -out downstream.key 2048

openssl req -new -key downstream.key -passin file:downstream.key.pw -out downstream.csr -subj "/C=SE/O=MyOrg/CN=downstream-1"

openssl x509 -req -in downstream.csr -CA ca.crt -CAkey ca.key -CAcreateserial -out downstream.crt -days 825
```

Deploy the files:

| File | Upstream config property | Downstream config property |
| ---- | ------------------------ | -------------------------- |
| `ca.crt` | `tcpTLSCAFile` (verify server cert) | `tcpTLSCAFile` (verify client cert) |
| `upstream.crt` | `tcpTLSCertFile` (mTLS client cert) | — |
| `upstream.key` | `tcpTLSKeyFile` | — |
| `upstream.key.pw` | `tcpTLSKeyPasswordFile` | — |
| `downstream.crt` | — | `tcpTLSCertFile` (server cert) |
| `downstream.key` | — | `tcpTLSKeyFile` |
| `downstream.key.pw` | — | `tcpTLSKeyPasswordFile` |

Example upstream properties for TCP mTLS:

```properties
transport=tcp
tcpTLSEnabled=true
tcpTLSCertFile=certs/upstream.crt
tcpTLSKeyFile=certs/upstream.key
tcpTLSKeyPasswordFile=certs/upstream.key.pw
tcpTLSCAFile=certs/ca.crt
# Regex matched against the server certificate CN (required when connecting by IP)
tcpTLSServerCNRegex=^nu\.sitia\.airgap\.downstream-[0-9]+$
```

Example downstream properties for TCP mTLS:

```properties
transport=tcp
tcpTLSCertFile=certs/downstream.crt
tcpTLSKeyFile=certs/downstream.key
tcpTLSKeyPasswordFile=certs/downstream.key.pw
tcpTLSCAFile=certs/ca.crt
tcpTLSClientAuth=require
tcpTLSClientCNRegex=^upstream-[0-9]+$
```

## Encryption

The provided solution encrypts data in transit over the UDP connection. If needed, add TLS and authentication to all the Kafka connections. If the event generation is also secured with Kafka TLS, then no part of the event chain needs to be in clear text.

For information about franz-go, see <https://github.com/twmb/franz-go>.

## Input Filtering

Upstream supports content-based filtering of events before transmission. This allows you to control which events are sent across the diode based on regex patterns matching the payload content.

Common use cases include:

Input filtering uses an ordered allow/deny rule system where the first matching rule determines the action. If no rules match, a configurable default action applies. The filter includes built-in protection against ReDoS (Regular Expression Denial of Service) attacks with configurable timeout limits.

For detailed information, configuration options, rule format, and examples, see [InputFilter.md](docs/InputFilter.md).

## Configuration

### Generating configuration with airgap-configure

`airgap-configure` is an interactive factory tool that writes matching
configuration files for upstream, resend, downstream, create and dedup. It is
not included in the installation packages; build it with
`make airgap-configure` and run it on a workstation:

```bash
mkdir -p tmp
./airgap-configure ./tmp   # the directory defaults to ./tmp and must already exist
```

The tool explains every setting and shows its default in brackets. Press Enter
to accept the default, or enter `-` for an empty value. Settings that must be
equal on both sides, such as `transport`, `targetPort`, `sourceIdEnabled`,
`udpAuthEnabled`, `rawTopicPrefix` and the gap topic, are asked once and
written to every component that uses them. Before writing, the tool checks
compatibility, for example that downstream accepts the fragment count and
key-exchange size upstream can produce, and that dedup's `RAW_TOPICS` cover
the topics downstream writes. It asks again for any setting that fails a
check.

Each run writes one generation `N` of files with mode 0600 and never
overwrites existing files:

| Component | Files |
| --- | --- |
| upstream | `upstream-N.properties`, `upstream-N.env` |
| resend | `resend-N.properties`, `resend-N.env` |
| downstream | `downstream-N.properties`, `downstream-N.env` |
| create | `create-N.properties`, `create-N.env` |
| dedup | `dedup-N.env` |

When the directory already contains generated files, the tool loads each
component's highest generation as the defaults for the whole session and
writes the next generation. For example, with `tmp/upstream-5.env` present
the new files are `upstream-6.*` and so on. If a component has both files
and an environment value differs from the properties value, the environment
value wins, as it does in the component, and the tool warns without printing
the value.

The `.properties` and `.env` files of a component each contain all of its
settings, so an installation can use either one on its own.

With `--minimal`, for example `./airgap-configure --minimal ./tmp`, the tool
asks the same questions but writes only the settings whose value differs from
the default. The component then uses its built-in default for every omitted
setting. A later run loads a minimal generation like any other, so omitted
settings are offered at their defaults. Use minimal files on their own: they
cannot reset a value that another configuration source, such as a second
properties or env file, sets to something other than the default. Environment files
use `NAME=value` lines without `export`, quoted where needed so that both
`bash` and systemd `EnvironmentFile=` read the same value, for example
`/etc/default/airgap-downstream`. The Go components use the prefixes
`AIRGAP_UPSTREAM_`, `AIRGAP_RESEND_`, `AIRGAP_DOWNSTREAM_` and
`AIRGAP_CREATE_`; dedup uses its own names such as `RAW_TOPICS`.

* Generated Go-component env files contain `AIRGAP_<COMPONENT>_EMPTY_ENV_OVERRIDES=true`.
  With this line an empty variable such as `AIRGAP_UPSTREAM_NIC=` overrides the
  properties value with an empty value. Without it, empty variables are
  ignored as before.
* Settings that do not apply to the chosen configuration, such as UDP
  authentication with `transport=tcp`, are kept as
  `# airgap-configure: name=value` comments. The components ignore them, and a
  later run offers them as defaults.
* The tool does not prompt for dedup's `KAFKA_` client settings. Add those to
  `dedup-N.env` by hand. Later runs copy existing `KAFKA_` lines into the next
  generation without printing their values.
* create reads `AIRGAP_CREATE_KEY_PASSWORD_FILE` as well as `keyPasswordFile`.

For Kafka and UDP tuning, the tool asks for a calibration result file (JSON
schema version 1 or 2). If you leave this empty, it keeps the loaded or
default tuning values and prints a warning. Calibration measures one workload
on one hardware setup and is a starting point, not a capacity guarantee.

### Upstream Settings

The upstream OS must be configured for static route and arp for the ip address used to send UDP. Upstream will need both a public key and a configuration file with the following properties:

```bash
id=Upstream_1
nic=en0
targetIP=127.0.0.1
targetPort=1234
source=kafka
bootstrapServers=192.168.153.138:9092
topic=transfer
groupID=test
# The from parameter will issue a new kafka client id
# and search from the beginning of the topic until the
# insert time for the event is at least this time, then
# start to emit the events. Handy for resending of events
# format for from=2024-01-28T10:24:55+01:00
from=
publicKeyFile=certs/server2.pem
# Every n seconds, generate a new symmetric key
generateNewSymmetricKeyEvery=500
# Read the MTU from the nic (and subtract space for IPv6 and UDP headers), or set manually
payloadSize=auto
```

Configuration is applied in the following order, with each step overriding the previous:

1. Built-in defaults
2. Property file (optional)
3. Environment variables
4. Command-line flags (`--key=value`)

Command-line flags use the same property names as the property file:

```bash
./upstream upstream.properties --transport=tcp --targetIP=10.0.0.1
./downstream downstream.properties --transport=tcp --logLevel=DEBUG
./resend resend.properties --bootstrapServers=localhost:9092
./create create.properties --topic=my-gap-topic
./gaps gaps.properties --bootstrapServers=localhost:9092 --topic=gaps
```

The property file argument is optional. Flags can be used without a property file:

```bash
./downstream --transport=tcp --bootstrapServers=localhost:9092
```

Environment variables override the property file and are overridden by flags. They are named as:

```bash
AIRGAP_UPSTREAM_{variable name in upper case}
```

Example:

```bash
export AIRGAP_UPSTREAM_ID=NEW-ID
export AIRGAP_UPSTREAM_NIC=ens0
export AIRGAP_UPSTREAM_TARGET_IP=255.255.255.255
...
```

### All settings for upstream

| Config file property name | Environment variable name | Default value | Description |
| ------------------------- | ------------------------- | ------------- | ----------- |
| id | AIRGAP_UPSTREAM_ID | | Name of the instance. Will be used in logging and when sending status messages |
| logLevel | AIRGAP_UPSTREAM_LOG_LEVEL | info | debug, info, error, warn, fatal |
| source | AIRGAP_UPSTREAM_SOURCE | random | Where to get the information to send. kafka or random. Random is just a string with a counter at the end, not really random data. |
| nic | AIRGAP_UPSTREAM_NIC | | Network interface to bind the UDP sender socket to. Required when `targetIP=255.255.255.255` to ensure the broadcast is sent only on the specified interface and `SO_BROADCAST` is set automatically. |
| targetIP | AIRGAP_UPSTREAM_TARGET_IP | | Downstream air-gap ip address, if IPv6, enclose the address with brackets, like [::1] |
| targetPort | AIRGAP_UPSTREAM_TARGET_PORT | | Downstream air-gap ip port |
| transport | AIRGAP_UPSTREAM_TRANSPORT | udp | Transport protocol to use: udp or tcp. Use tcp when no diode is needed |
| bootstrapServers | AIRGAP_UPSTREAM_BOOTSTRAP_SERVERS | | Bootstrap url for Kafka, with port |
| topic | AIRGAP_UPSTREAM_TOPIC | | Topic name in Kafka to read from |
| groupID | AIRGAP_UPSTREAM_GROUP_ID | | The prefix for the group to use when reading from Kafka. The complete group id will be this value, concatenated with the name from the sendingThreads. This will give each sending thread a unique group id |
| kafkaRetryInterval | AIRGAP_UPSTREAM_KAFKA_RETRY_INTERVAL | 5000 | Positive milliseconds to wait between failed Kafka consumer startup attempts (`source=kafka`). Temporary network/broker/not-ready errors retry indefinitely at WARN level; identifiable configuration, TLS certificate, and authentication/authorization errors remain fatal. Also accepts `--kafkaRetryInterval=N`. |
| payloadSize | AIRGAP_UPSTREAM_PAYLOAD_SIZE | 0 | 0 - ask the NIC for the MTU and subtract 68 bytes from that (IPv6 + UDP header) or set manually to the payload size (available size of UDP packets, i.e., MTU - headers) |
| maxNrMessages | AIRGAP_UPSTREAM_MAX_NR_MESSAGES | 4096 | Maximum fragments per upstream event; configure no higher than downstream's `maxNrMessages`. |
| udpPacingDatagramsPerSecond | AIRGAP_UPSTREAM_UDP_PACING_DATAGRAMS_PER_SECOND | 0 | Maximum UDP datagrams per second, including fragments and control datagrams. Set both pacing rates to positive values to enable pacing, or both to `0` to disable it. |
| udpPacingBytesPerSecond | AIRGAP_UPSTREAM_UDP_PACING_BYTES_PER_SECOND | 0 | Maximum encoded UDP payload bytes per second, including Airgap framing but not UDP/IP headers. |
| udpPacingBurstDatagrams | AIRGAP_UPSTREAM_UDP_PACING_BURST_DATAGRAMS | 32 | Maximum burst size in datagrams, from `1` to `256`. Keep this at least `udpPacingDatagramsPerSecond / 1000`: each pacer timer wake-up releases at most one burst, so smaller values limit effective throughput below the configured rate (at a 24,000/s cap, burst 8 sustained ~11,000 datagrams/s while burst 32 reached ~22,000). |
| from | AIRGAP_UPSTREAM_FROM | | Don't read anything from Kafka that was delivered to Kafka before this timestamp |
| enryption | AIRGAP_UPSTREAM_ENCRYPTION | false | true - encrypt all payload when sending to downstream air-gap. Status messages are still in clear text to help configuration and set-up |
| publicKeyFile | AIRGAP_UPSTREAM_PUBLIC_KEY_FILE | | If encryption is on, this is the public key of the receiver |
| source | AIRGAP_UPSTREAM_SOURCE | random | source of the messages, kafka or random. Use random for testing only |
| generateNewSymmetricKeyEvery | AIRGAP_UPSTREAM_GENERATE_NEW_SYMMETRIC_KEY_EVERY | | How often should we change the encryption key (symmetric key)? |
| logFileName | AIRGAP_UPSTREAM_LOG_FILE_NAME | | If configured, all logs will be written to this file instead of the console. This will take effekt after the configuration is read and no errors occurs |
| logFormat | AIRGAP_UPSTREAM_LOG_FORMAT | text | `text` for the usual one line per record, or `otel` for OpenTelemetry Logs as OTLP/JSON. See [Logging.md](docs/Logging.md) |
| (environment only) | AIRGAP_LOG_REPEAT_INTERVAL | 10000 | Milliseconds between summaries of repeated application log records; `0` disables suppression. Shared by all Go services. See [Logging.md](docs/Logging.md#repeated-messages) |
| hash | AIRGAP_UPSTREAM_LOG_HASH | none | Hash the payload of every log record and record the digest as an attribute. `none`, `SHA256`, `SHA384`, `SHA512`, `SHA3-256`, `SHA3-384` or `SHA3-512`. See [Logging.md](docs/Logging.md) |
| hash-chain | AIRGAP_UPSTREAM_LOG_HASH_CHAIN | 0 | Chain each log record to the one before it and write an anchor record every N records, so that edits and deletions become detectable. `0` disables chaining. See [Logging.md](docs/Logging.md) |
| sendingThreads | AIRGAP_UPSTREAM_SENDING_THREADS | {"now": 0} | How many times, and when, whould we send each event? |
| certFile | AIRGAP_UPSTREAM_CERT_FILE | | For TLS to Kafka, add a certificate pem encoded file here |
| keyFile | AIRGAP_UPSTREAM_KEY_FILE | | The private key for the certFile certificate |
| keyPasswordFile | AIRGAP_UPSTREAM_KEY_PASSWORD_FILE | | Path to a file containing the password to decrypt an encrypted keyFile |
| caFile | AIRGAP_UPSTREAM_CA_FILE | | The CA that issued the Kafka server's certificate |
| deliverFilter | AIRGAP_UPSTREAM_DELIVER_FILTER | | Filter so not all events from Kafka is sent. Can be used to enable load balancing (see Load Balancing chapter below) |
| topicTranslations | AIRGAP_UPSTREAM_TOPIC_TRANSLATIONS | | If you need to rename a topic before sending the messages you can use this: `{"inputTopic1":"outputTopic1","inputTopic2":"outputTopic2"}`. Here, if the name of a topic upstreams is `inputTopic1` it will be sent as `outputTopic1` from upstream |
| partitionStartValue | AIRGAP_UPSTREAM_PARTITION_START_VALUE | 0 | Adds a fixed value to each source partition before sending. Example: source partitions `0..99` with `partitionStartValue=100` become downstream partitions `100..199`. |
| logStatistics | AIRGAP_UPSTREAM_LOG_STATISTICS | 0 | How often should a statistics event be written to the console or log file. Valus is in seconds. 0 - no logging |
| compressWhenLengthExceeds | AIRGAP_UPSTREAM_COMPRESS_WHEN_LENGTH_EXCEEDS | 0 | Using compression (gzip) on short events can make them longer. The break-even length is around 100 bytes for the gzip compression. Set this to a value (ideally above 1200) to gzip longer events |
| inputFilterRules | AIRGAP_UPSTREAM_INPUT_FILTER_RULES | | Path to file containing ordered allow/deny regex rules, or inline comma-separated rules. Format: `action:regex_pattern` where action is `allow` or `deny`. Rules evaluated in order, first match wins. Matched events are sent with **empty payload** (not dropped) so the gap-detector sees every sequence ID. The deduplicator discards zero-length events before writing to the clean topic. See [InputFilter.md](docs/InputFilter.md) for details |
| inputFilterDefaultAction | AIRGAP_UPSTREAM_INPUT_FILTER_DEFAULT_ACTION | allow | Default action when no filter rules match: `allow` or `deny`. Use `deny` for allowlist approach, `allow` for blocklist approach |
| inputFilterTimeout | AIRGAP_UPSTREAM_INPUT_FILTER_TIMEOUT | 100 | Regex match timeout in milliseconds for input filter rules. Protects against ReDoS attacks. Increase for complex patterns or large payloads |
| tcpRetryInterval | AIRGAP_UPSTREAM_TCP_RETRY_INTERVAL | 1000 | (TCP only) Milliseconds between send retries and minimum interval between connection attempts per adapter |
| tcpRetryTimes | AIRGAP_UPSTREAM_TCP_RETRY_TIMES | 0 | (TCP only) Maximum number of send attempts per retry cycle. `0` means retry detected write failures indefinitely; it does not acknowledge downstream delivery. A positive integer ends the cycle after that many attempts |
| tcpRetryErrorLevel | AIRGAP_UPSTREAM_TCP_RETRY_ERROR_LEVEL | WARN | (TCP only) Log level used for each retry attempt message. Valid values: `DEBUG`, `INFO`, `WARN`, `ERROR` |
| tcpTLSEnabled | AIRGAP_UPSTREAM_TCP_TLS_ENABLED | false | (TCP only) Enable TLS 1.2+ on the TCP connection. Requires `tcpTLSCAFile`. Set to `true` to encrypt the TCP transport |
| tcpTLSCertFile | AIRGAP_UPSTREAM_TCP_TLS_CERT_FILE | | (TCP+TLS) Client certificate PEM file. Required for mTLS when downstream has `tcpTLSClientAuth=require` |
| tcpTLSKeyFile | AIRGAP_UPSTREAM_TCP_TLS_KEY_FILE | | (TCP+TLS) Client private key PEM file. Required together with `tcpTLSCertFile` |
| tcpTLSKeyPasswordFile | AIRGAP_UPSTREAM_TCP_TLS_KEY_PASSWORD_FILE | | (TCP+TLS) Path to a file containing the password to decrypt an encrypted `tcpTLSKeyFile` |
| tcpTLSCAFile | AIRGAP_UPSTREAM_TCP_TLS_CA_FILE | | (TCP+TLS) CA certificate PEM file used to verify the downstream server certificate. Required when `tcpTLSEnabled=true` |
| tcpTLSServerCNRegex | AIRGAP_UPSTREAM_TCP_TLS_SERVER_CN_REGEX | | (TCP+TLS) Go regular expression matched against the server certificate Common Name. Enables connecting by IP address or through a load balancer where different backends may present different CNs. The CA chain is always verified. Example: `^nu\.sitia\.airgap\.downstream-[0-9]+$`. Also accepted as `tcpTLSServerName` (legacy) |
| tcpTLSCipherSuites | AIRGAP_UPSTREAM_TCP_TLS_CIPHER_SUITES | | (TCP+TLS) TLS protocol policy. Two formats are accepted: (1) `TLS1.3` or empty — enforce TLS 1.3 only (default and recommended; cipher suites are fixed by the TLS 1.3 standard and are all NIST-approved); (2) a comma-separated list of TLS 1.2 cipher suite names — use TLS 1.2 with those specific NIST-approved suites (e.g. `TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384`). Only names from Go's `tls.CipherSuites()` are accepted; insecure legacy suites are rejected at startup |

### Example use case: Two clusters, same topic name, no topic rename possible

For the same scenario in the redundancy/load-balancing guide, see [Redundancy and Load Balancing.md](docs/Redundancy%20and%20Load%20Balancing.md#single-downstream-with-same-topic-name-from-two-clusters).

If two upstream Kafka clusters both have a topic with the same name (for example `transfer`), and you cannot rename one or both topics in upstream, you can still use two upstream instances into one downstream + one deduplicator by configuring one upstream with `partitionStartValue`.

Example setup:

- Upstream A: `topic=transfer`, `partitionStartValue=0`
- Upstream B: `topic=transfer`, `partitionStartValue=100`

Result:

- Stream A keeps partition IDs `0..99`
- Stream B is remapped to partition IDs `100..199`
- Both streams can be written to the same downstream topic name and still be deduplicated independently (dedup key space stays unique by topic+partition+offset)
- This allows one downstream and one deduplicator to handle both clusters even when upstream topic names must remain unchanged

Operator checklist:

- Keep the original topic name unchanged in both upstream instances (for example `topic=transfer`).
- Configure unique partition ranges per upstream using `partitionStartValue` (for example `0` and `100`).
- Ensure the downstream target topic has enough partitions for the highest mapped partition ID.
- Run one deduplicator that reads the shared downstream topic (normal single-topic setup).
- If resend is used, configure the same `partitionStartValue` in resend as in the corresponding upstream stream.

Important sizing rule:

- The downstream topic must have enough partitions for the highest mapped partition ID.
- Example above requires at least `200` partitions.
- If a source has `10` partitions and uses `partitionStartValue=100`, the downstream topic must have at least `110` partitions.

Three-cluster example (same topic name in all clusters):

| Cluster | Source partitions | `partitionStartValue` | Downstream partitions |
| ------- | ----------------- | --------------------- | --------------------- |
| A       | `0..4`            | `0`                   | `0..4`                |
| B       | `0..4`            | `10`                  | `10..14`              |
| C       | `0..4`            | `20`                  | `20..24`              |

Matching resend setup per cluster:

- Cluster A resend: `partitionStartValue=0`, `partitionStopValue=5`
- Cluster B resend: `partitionStartValue=10`, `partitionStopValue=5`
- Cluster C resend: `partitionStartValue=20`, `partitionStopValue=5`

This pattern scales to any number of clusters as long as downstream partition windows are disjoint.

Empty partitions are not a deduplication problem, but they still count toward topic partition capacity.

### Downstream Settings

Downstream has a similar configuration file as upstream. Note that downstream has mtu as a property and not payloadSize

```bash
id=Downstream_1
nic=en0
targetIP=127.0.0.1
targetPort=1234
bootstrapServers=192.168.153.138:9092
privateKeyFiles=certs/private*.pem
target=kafka
verbose=true
mtu=auto
clientId=downstream
```

The property privateKeyFiles should point to one or more private key files that will be tried in decrypting key exchange events from upstream.

### All settings for downstream

| Config file property name | Environment variable name | Default value | Description |
| ------------------------- | ------------------------- | ------------- | ----------- |
| id | AIRGAP_DOWNSTREAM_ID | | Name of the instance. Will be used in logging and when sending status messages |
| logLevel | AIRGAP_DOWNSTREAM_LOG_LEVEL | | debug, info, error, warn, fatal |
| nic | AIRGAP_DOWNSTREAM_NIC | | Network interface name used for MTU auto-detection (`mtu=auto`). The downstream listening address is controlled by `targetIP`; use `0.0.0.0` to receive on all interfaces. |
| targetIP | AIRGAP_DOWNSTREAM_TARGET_IP | | Ip address to bind to |
| targetPort | AIRGAP_DOWNSTREAM_TARGET_PORT | | Port to bind to |
| bootstrapServers | AIRGAP_DOWNSTREAM_BOOTSTRAP_SERVERS | | Bootstrap url for Kafka, with port |
| clientId | AIRGAP_DOWNSTREAM_CLIENT_ID | | Kafka producer client ID. A nonempty environment value overrides the properties file. |
| mtu | AIRGAP_DOWNSTREAM_MTU | 0 | 0 - ask the NIC for the MTU, else enter a positive integer |
| target | AIRGAP_DOWNSTREAM_TARGET | kafka | kafka, cmd and null are valid values. cmd will print the output to the console, null will just forget the received message but collect statistics of received events to calculate EPS when terminated. |
| transport | AIRGAP_DOWNSTREAM_TRANSPORT | udp | Transport protocol to use: udp or tcp. Use tcp when no diode is needed |
| privateKeyFiles | AIRGAP_DOWNSTREAM_PRIVATE_KEY_GLOB | | Glob covering all private key files to load |
| logFileName | AIRGAP_DOWNSTREAM_LOG_FILE_NAME | | If configured, all logs will be written to this file instead of the console. This will take effekt after the configuration is read and no errors occurs |
| logFormat | AIRGAP_DOWNSTREAM_LOG_FORMAT | text | `text` for the usual one line per record, or `otel` for OpenTelemetry Logs as OTLP/JSON. See [Logging.md](docs/Logging.md) |
| (environment only) | AIRGAP_LOG_REPEAT_INTERVAL | 10000 | Milliseconds between summaries of repeated application log records; `0` disables suppression. Shared by all Go services. See [Logging.md](docs/Logging.md#repeated-messages) |
| hash | AIRGAP_DOWNSTREAM_LOG_HASH | none | Hash the payload of every log record and record the digest as an attribute. `none`, `SHA256`, `SHA384`, `SHA512`, `SHA3-256`, `SHA3-384` or `SHA3-512`. See [Logging.md](docs/Logging.md) |
| hash-chain | AIRGAP_DOWNSTREAM_LOG_HASH_CHAIN | 0 | Chain each log record to the one before it and write an anchor record every N records, so that edits and deletions become detectable. `0` disables chaining. See [Logging.md](docs/Logging.md) |
| certFile | AIRGAP_DOWNSTREAM_CERT_FILE | | For TLS to Kafka, add a certificate pem encoded file here |
| keyFile | AIRGAP_DOWNSTREAM_KEY_FILE | | The private key for the certFile certificate |
| keyPasswordFile | AIRGAP_UPSTREAM_KEY_PASSWORD_FILE | | Path to a file containing the password to decrypt an encrypted keyFile |
| caFile | AIRGAP_DOWNSTREAM_CA_FILE | | The CA that issued the Kafka server's certificate |
| internalTopic | AIRGAP_DOWNSTREAM_INTERNAL_TOPIC | | Topic name in Kafka to write to (internal logging). Defaults to empty (disabled) — set to a topic name (e.g. `airgap-internal`) to enable writing internal status and error messages to Kafka. Topic name for events from the upstream topics will have the same name as the upstream topic, if not translated by the setting AIRGAP_DOWNSTREAM_TOPIC_TRANSLATIONS |
| topicTranslations | AIRGAP_DOWNSTREAM_TOPIC_TRANSLATIONS | | Rename topics with a specified name to another name. Used in multi downstreams setup (see Redundancy and Load Balancing.md) |
| logStatistics | AIRGAP_DOWNSTREAM_LOG_STATISTICS | 0 | How often should a statistics event be written to the console or log file. Valus is in seconds. 0 - no logging |
| enableRxqOvfl | AIRGAP_DOWNSTREAM_ENABLE_RXQ_OVFL | false | (Linux only) Enable SO_RXQ_OVFL socket monitoring to track kernel-level packet drops in the socket receive queue. When enabled, statistics include `SO_RXQ_OVFL` (drops since last interval) and `SO_RXQ_OVFL_TOTAL` (total drops since start). Note: This only detects drops at the socket buffer level; drops at NIC, kernel, or hypervisor layers are NOT visible. In VM environments, compare `upstream.total_messages_sent` vs `downstream.total_received` for true packet loss. See [Monitoring.md](docs/Monitoring.md) for details on VMware/hypervisor packet loss detection. |
| numWorkers | AIRGAP_DOWNSTREAM_NUM_WORKERS | 10 | Positive number of UDP processing workers sharing one socket. Also accepts `--numWorkers=N`. For compatibility, deprecated `numReceivers` is used as the worker count only when `numWorkers` is omitted; zero means one worker. Explicit use of the deprecated setting is warned at startup and orderly shutdown, even if overridden. |
| channelBufferSize | AIRGAP_DOWNSTREAM_CHANNEL_BUFFER_SIZE | 16384 | Maximum queued datagrams between the UDP reader and workers, counted across batches. It does not scale with worker count. On Linux, batches hold up to `min(64, channelBufferSize)` datagrams; elsewhere each holds one. In-flight reader/worker batches are additional and bounded. See [Monitoring.md](docs/Monitoring.md#udp-receive-capacity-and-cpu-contention). |
| memoryLimitBytes | AIRGAP_DOWNSTREAM_MEMORY_LIMIT_BYTES | 0 | Downstream memory budget in bytes. Zero detects a finite cgroup limit; a positive value sets an explicit budget and cannot raise a detected limit. Also accepts `--memoryLimitBytes=N`. See [downstream memory pressure](#downstream-memory-pressure). |
| batchSize | AIRGAP_DOWNSTREAM_BATCH_SIZE | 32 | Maximum dispatcher batch size (1–512). Full batches dispatch immediately; partial batches dispatch on a 10 ms timer. At most one batch is pending and one is being sent to franz-go, which forms the Kafka requests. A full pending batch backpressures receiver workers rather than growing an unbounded cache. TCP slows accordingly; UDP can still drop packets when its buffers fill. |
| kafkaRetryInterval | AIRGAP_DOWNSTREAM_KAFKA_RETRY_INTERVAL | 5000 | Positive milliseconds to wait between failed Kafka producer startup attempts. Temporary network/broker/not-ready errors retry indefinitely at WARN level; identifiable configuration, TLS certificate, and authentication/authorization errors remain fatal. Also accepts `--kafkaRetryInterval=N`. |
| producerCompression | AIRGAP_DOWNSTREAM_PRODUCER_COMPRESSION | none | Kafka producer compression for records written downstream: `none`, `gzip`, `snappy`, `lz4` or `zstd`. If the broker lacks the chosen codec, records fall back to uncompressed. `none` (and `gzip`) let Java consumers such as the deduplicator run without native codec libraries, which need an executable temp directory — relevant on W^X-hardened hosts (e.g. `noexec /tmp`). Also accepts `--producerCompression=CODEC`. |
| readBufferMultiplier | AIRGAP_DOWNSTREAM_READ_BUFFER_MULTIPLIER | 16 | User-space read buffer size: `mtu * readBufferMultiplier`. UDP allocates that size per datagram slot in each socket's read batch, capped at 65,535 bytes per slot; TCP/TLS uses it for each connection's buffered reader, bounded between 4 KiB and 64 KiB. |
| rcvBufSize | AIRGAP_DOWNSTREAM_RCV_BUF_SIZE | 4194304 (4MiB) | Requested OS receive-buffer size per UDP socket, subject to host limits. Startup logs show requested and effective `SO_RCVBUF` (Linux normally reports twice the request for bookkeeping). Socket-option failures are reported. This absorbs bursts, not a sustained CPU deficit or blocked processing. |
| maximumDecompressSize | AIRGAP_MAXIMUM_DECOMPRESS_SIZE | 268435456 (256MiB) | The maximum size, in bytes, downstream will try do decompress until it errors and drops the packet. Takes sufixes B, KiB, MiB, GiB or none (defaults to B). Can be set to "-1" for no limit |
| maxCacheEntries | AIRGAP_DOWNSTREAM_MAX_CACHE_ENTRIES | 100000 | Maximum number of in-flight fragment-reassembly entries held simultaneously in the fragment cache. Each unique message ID that arrives with `nrMessages > 1` occupies one entry until all fragments have been received or the 30 s TTL expires. Without a cap, flooding the listening port with packets bearing unique IDs exhausts memory. Raise this value if you see "Fragment cache full" warnings at your expected peak throughput. |
| maxNrMessages | AIRGAP_DOWNSTREAM_MAX_NR_MESSAGES | 4096 | Maximum value of the `nrMessages` field accepted in a single packet. A packet claiming more fragments than this is rejected before any memory is allocated for it. At MTU 1500 a 1 MiB payload fragments into at most ~730 parts; the default of 4096 gives ample headroom while blocking implausibly large values that would create cache entries that can never complete. |
| maxTCPConnections | AIRGAP_DOWNSTREAM_MAX_TCP_CONNECTIONS | 256 | Maximum number of simultaneously active TCP connections (TCP transport only). Each accepted connection owns a goroutine; an attacker who opens many connections and sends nothing can exhaust memory and goroutine stacks. Connections beyond this limit are closed immediately with a warning. Raise if you have many legitimate concurrent senders. |
| keyExchangeMinIntervalSecs | AIRGAP_DOWNSTREAM_KEY_EXCHANGE_MIN_INTERVAL_SECS | 1 | Minimum number of seconds that must elapse between two accepted `KEY_EXCHANGE` messages. Each key-exchange packet triggers RSA-OAEP decryption for every loaded private key; without a floor a packet flood pins a CPU core. Legitimate key rotation happens every hundreds of seconds so a value of 1 has no effect in normal operation. Set to `0` to disable rate-limiting entirely. |
| tcpTLSCertFile | AIRGAP_DOWNSTREAM_TCP_TLS_CERT_FILE | | (TCP only) Server certificate file (X.509, `.crt`). When set, TLS is enabled on the TCP listener. See the **Keys** section for how to generate this |
| tcpTLSKeyFile | AIRGAP_DOWNSTREAM_TCP_TLS_KEY_FILE | | (TCP+TLS) Server private key PEM file |
| tcpTLSKeyPasswordFile | AIRGAP_DOWNSTREAM_TCP_TLS_KEY_PASSWORD_FILE | | (TCP+TLS) Path to a file containing the password to decrypt an encrypted `tcpTLSKeyFile` |
| tcpTLSCAFile | AIRGAP_DOWNSTREAM_TCP_TLS_CA_FILE | | (TCP+TLS) CA certificate PEM file used to verify client certificates. Required when `tcpTLSClientAuth` is `allow` or `require` |
| tcpTLSClientAuth | AIRGAP_DOWNSTREAM_TCP_TLS_CLIENT_AUTH | none | (TCP+TLS) Client certificate policy: `none` — no client cert required (one-way TLS); `allow` — request and verify client cert if presented; `require` — client cert is mandatory (mTLS). For `allow` and `require`, `tcpTLSCAFile` must also be set |
| tcpTLSClientCNRegex | AIRGAP_DOWNSTREAM_TCP_TLS_CLIENT_CN_REGEX | | (TCP+TLS) Go regular expression matched against the client certificate Common Name. Connections whose CN does not match are rejected. Only evaluated when a client cert is presented (`allow` or `require` mode). Example: `^upstream-[0-9]+$` |
| tcpTLSCipherSuites | AIRGAP_DOWNSTREAM_TCP_TLS_CIPHER_SUITES | | (TCP+TLS) TLS protocol policy. Two formats are accepted: (1) `TLS1.3` or empty — enforce TLS 1.3 only (default and recommended; cipher suites are fixed by the TLS 1.3 standard and are all NIST-approved); (2) a comma-separated list of TLS 1.2 cipher suite names — use TLS 1.2 with those specific NIST-approved suites (e.g. `TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384`). Only names from Go's `tls.CipherSuites()` are accepted; insecure legacy suites are rejected at startup |

### Listening Port Security

The four settings above protect the downstream listening port against denial-of-service attacks. Downstream is typically placed behind a hardware diode or firewall that already restricts which hosts can send to it, but the limits provide a defence-in-depth layer for when that is not the case, or when the upstream side is compromised.

**When to change the defaults:**

- **`maxCacheEntries`** — increase only if you see `"Fragment cache full"` warnings during normal high-throughput operation. Estimate the required value as: `peak concurrent in-flight multi-part messages × average fragments per message`. On a heavily loaded deployment receiving 1 MiB payloads at MTU 1500, ~730 cache entries are active per message; 100 000 covers roughly 136 concurrent such messages.
- **`maxNrMessages`** — keep this at least as large as upstream's `maxNrMessages`. Raise both settings together when larger fragmented events are required.
- **`maxTCPConnections`** — relevant only when `transport=tcp`. Match to the number of legitimate concurrent upstream senders plus a small safety margin (e.g., `numUpstreamInstances + 10`).
- **`keyExchangeMinIntervalSecs`** — keep at `1` or higher in all production deployments. The only reason to set it to `0` is during testing when you want to cycle keys very rapidly.

### Configuration Examples

#### Downstream memory pressure

Downstream samples memory every 100 ms against its assigned cgroup limit or
an explicit `memoryLimitBytes`. If neither is available, it warns and continues
without memory-pressure protection; it does not use total host memory as a
limit. With an explicit limit and no cgroup usage, it uses process RSS where
available, otherwise Go runtime memory (`runtime.sys`), which excludes some
non-Go memory.

Above 80% it logs WARN; above 90% it logs ERROR and attempts an internal-topic
STATUS. Above 95% it logs ERROR, attempts another STATUS and, for UDP, discards
queued data and sheds newly arriving data until usage falls below 90%. It also
unblocks event writers waiting for Kafka admission; those events are dropped.
Queued and incoming key-exchange, STATUS and ERROR packets remain eligible for
processing, but cannot be guaranteed delivery under overload. In-flight Kafka
records are not discarded. STATUS delivery is best-effort and never waits for
Kafka; failures are logged locally.

Statistics include `memory_pressure_active`,
`memory_pressure_dropped_datagrams_total`, and
`memory_pressure_dropped_events_total` (the latter counts events rejected
while waiting for Kafka admission). These counts measure different stages and
must not be added as an exact event-loss total. Purging and shedding are
best-effort: other allocations, in-flight work, or fast memory growth can still
cause an OS kill. TCP receives the warnings but does not shed its receive
queue. Gap detection and resend remain subject to retention and gap-window
limits.

UDP downstream uses one socket and a shared queue. Set `numWorkers` to the number
of processing workers; measure on the target system rather than assuming that
one worker per CPU core is optimal. A second process cannot bind the same
address and port as a hot standby.

Downstream waits for its Kafka producer to connect before starting the transport
receiver. If local Kafka is still starting, temporary failures produce WARN
records and retry after `kafkaRetryInterval` milliseconds (default 5000), without
exiting for a systemd restart. Each franz-go connection attempt has its own retry
and network timeouts, so the interval is a delay **after** an unsuccessful
attempt, not a total startup timeout. SIGINT/SIGTERM cancels startup, including
the wait for an in-flight attempt, and exits cleanly. UDP traffic sent before
the receiver is ready is not buffered by the application. This option affects
producer startup only, not Kafka's established-connection retry behavior.
Upstream has its own `kafkaRetryInterval` for consumer startup (see below).

Upstream with `source=kafka` behaves the same way when its local Kafka is not
reachable at startup, for example while the host is booting: each failed
attempt to create the consumer group client logs a WARN
`Kafka consumer group client unavailable: ... Retrying in ...` and retries after
upstream's `kafkaRetryInterval` (default 5000 ms), indefinitely, without exiting
for a systemd restart. Only configuration, TLS certificate and
authentication/authorization errors are fatal. SIGINT/SIGTERM cancels the wait
and exits cleanly. While Kafka is down the Kafka status changes are still logged
at ERROR (and INFO `restored` when it comes back), but there is no FATAL record.

For high throughput on high-end servers, tune numWorkers, channelBufferSize, batchSize, readBufferMultiplier and rcvBufSize:

#### High-volume UDP-Kafka receiver configuration example

```bash
id=Downstream_HighPerf
nic=enp1s0                # Use a high-performance NIC if available
targetIP=0.0.0.0          # Bind to all interfaces
targetPort=1234           # Use your desired UDP port
bootstrapServers=192.168.153.138:9092
privateKeyFiles=certs/private*.pem
target=kafka
mtu=auto
clientId=downstream
logLevel=INFO
logFileName=downstream.log
```

#### High-performance tuning parameters

```bash
numWorkers=10                 # UDP processing workers; tune by measurement
channelBufferSize=65536       # Size of Go channel buffer between UDP and Kafka. Large buffer to absorb UDP bursts.
batchSize=128                 # Number of messages to batch per Kafka write. Larger batches improve Kafka throughput.
readBufferMultiplier=32       # User-space UDP read buffer (mtu * multiplier). Larger user-space buffer for big UDP packets.
rcvBufSize=16777216           # OS UDP socket buffer (16 MiB). Large OS buffer to minimize packet loss under load.
logStatistics=5               # Log stats every 5 seconds
```

To test the UDP sender/receiver, use the normal binaries with the following configuration:

```bash
downstream config/downstreap-perf.properties

upstream config/upstream-perf.properties
```

This will generate events automatically in upstream, with a sequence number, send those to downstream that will discard the events but count how many was received and time from first receive to Ctrl-C. Terminate downstream when you don't want to measure any longer and the eps and total number of received events will be displayed. Terminate upstream after downstream.

### Deduplicator and Gap Detector

Deduplicator and Gap Detector is covered in the [Deduplication.md](docs/Deduplication.md) documentation

### Logging

All code uses the log logging packets. To be able to write the most important logs to a file, a new variable, Logger, is introduced, that can accept a file name from the configuration. Important events that can be delivered in the output of the code (event stream) are also sent into the event stream.

## Possible Problems

Some problems that may arise are:

- The UDP sending fails. Check that you have static arp (arp -s) and route (ip route add) enabled.
- If the UDP connection is very unstable, then condider using two instances of upstream/downstream sending the same information over two different hardware diodes to the same Kafka and the same topic. Duplicates should be removed by the gap-detection so the result should be a more stable connection.

### Calibrating Kafka and UDP before installing a data diode

Run calibration once per hardware and network setup, in an isolated
maintenance window before installing the diode, with the generated
installation files. Stop the upstream and downstream services and run both
sides as command-line applications instead:

```sh
# On the downstream host:
downstream --calibrate /etc/airgap/downstream.properties --options=down.json
# On the upstream host:
upstream --calibrate /etc/airgap/upstream.properties --options=up.json \
  --output=./tmp/calibration.json
```

`downstream --calibrate` is a cooperating helper. It listens on TCP port 1236
(`control.port`) at downstream's listen address, starts the downstream trial
processes that upstream asks for, verifies delivery in downstream Kafka, and
exits when calibration finishes. **The control connection is not
authenticated or encrypted; use it only on a trusted, isolated network.**
Upstream connects to the helper at its configured UDP target address unless
`control.helperAddress` is set. Kafka connections use each side's configured
Kafka settings, including TLS. TCP trials use the configured TCP TLS settings,
including ones `airgap-configure` preserved in comments for a UDP
installation; a certificate failure fails the profile instead of falling back
to plaintext.

For each selected source topic, calibration runs three stages in order and
records one profile per stage:

1. `legacyTcp`: sweeps `kafkaChannelBufferSize` and downstream `batchSize`
   over TCP without application ACKs.
2. `confirmedTcp`: adds the `tcpAckMode` and `tcpAckMaxInFlight` sweep.
3. `udp`: with the legacy batch size, increases UDP pacing rates until records
   are lost, keeps the best loss-free rate less a 20% safety margin, compares
   downstream `numWorkers` candidates at that rate, and finally checks the
   recommendation end to end through Kafka. UDP is skipped if `legacyTcp`
   failed.

Kafka recommendations are the smallest settings within 5% of the fastest
median throughput. Worker counts whose loss-free rates are within 1% count as
tied, and ties prefer fewer workers. UDP trials use unencrypted, uncompressed
synthetic traffic, so authentication, encryption, and compression overhead
are not measured; calibration logs a warning about this. Each trial runs
upstream with one undelayed sending thread and `eps=-1`, ignoring
`AIRGAP_UPSTREAM_*`/`AIRGAP_DOWNSTREAM_*` environment overrides.

Calibration writes synthetic records to the selected source topics and, after
translation, to the destination topics, so use a dedicated test installation
or topics whose consumers tolerate test data. Records go only to source
partitions that map to an existing destination partition. If Kafka assigns
the trial consumer no partitions, calibration stops with an error.

Both sides accept a JSON `--options` file; missing fields use the defaults
listed in [Calibration options](docs/UDP-Sender-Authentication.md#calibration-options).
Options shared by both sides must match or calibration stops with an error.
For example, a shorter run with fewer candidates:

```json
{
  "topics": ["transfer"],
  "kafka": {"pollSizes": [32, 512], "batchSizes": [128, 512], "repetitions": 1},
  "udp": {"rates": [20000, 40000], "workerCounts": [2, 10]}
}
```

The result is a version-2 JSON file (default `./tmp/calibration.json`, mode
0600) with a `success`, `failed`, or `skipped` status and reason per topic and
profile. If any profile does not succeed, or calibration is interrupted, the
result is written to `calibration.partial.json` instead and the command exits
nonzero. [`airgap-configure`](#generating-configuration-with-airgap-configure) reads either file and
offers the successful recommendations as defaults. Upstream's
`udpPacingDatagramsPerSecond`, `udpPacingBytesPerSecond`, and
`udpPacingBurstDatagrams` come from the `udp` profile.

The Docker test runner calibrates once before UDP batches with:

```sh
bash tests/env/calibrate-test-udp.sh /tmp/airgap-calibration
```

It runs the combined calibration against the TC-52 stress topology, using the
batch's current Kafka settings, and writes `calibration.json`,
`pacing.properties`, `worker-recommendation.properties`, and
`worker-comparison.csv` (one row per worker trial). Set `CALIBRATION_WORKERS`
to a comma-separated increasing list to test other worker counts. These are
Docker-host results; validate again on dedicated staging hardware.

Calibration results are a starting point, not a guarantee: synthetic traffic
does not exercise production compression/encryption, concurrent senders, or
the installed diode. Remove the calibration network path before installing the
diode; production upstream uses the static settings and needs no return path.
Operators can raise `udpPacingDatagramsPerSecond` in small increments and
recheck loss and latency under representative load after installation.
The byte-rate cap can still limit throughput independently of the datagram cap.
The burst size also matters: each pacer timer wake-up releases at most one
burst of datagrams, so keep `udpPacingBurstDatagrams` at least
`udpPacingDatagramsPerSecond / 1000` or the achievable rate falls below the
configured cap (observed at a 24,000 datagrams/s cap: burst 8 sustained only
~11,000 datagrams/s, while burst 32 reached ~22,000).

Instead of editing the properties file, you can set the calibrated values in
the upstream process environment, for example:

```sh
export AIRGAP_UPSTREAM_UDP_PACING_DATAGRAMS_PER_SECOND=28939
export AIRGAP_UPSTREAM_UDP_PACING_BYTES_PER_SECOND=40514600
export AIRGAP_UPSTREAM_UDP_PACING_BURST_DATAGRAMS=32
```

Command-line overrides take precedence over environment variables, which take
precedence over the properties file. The older `AIRGAP_UPSTREAM_UDPPACING...`
names remain supported when the corresponding underscore-separated name is unset.

### Calibrating Kafka buffering in Docker

Before tuning UDP pacing, compare upstream Kafka poll limits and downstream
producer buffering with a separate, isolated Kafka-to-TCP-to-Kafka workload:

```sh
bash tests/env/calibrate-test-kafka.sh /tmp/airgap-kafka-calibration
```

Use a fresh results directory. This requires Go, Docker, OpenSSL and Python 3.
It builds private Linux binaries, uses separate source/target brokers with ten
partitions, and verifies every delivered sequence and payload using TC-52.
No existing test containers are removed, and no production defaults are changed.
Do not run competing benchmarks or the global batch runner at the same time.

Defaults compare `kafkaChannelBufferSize=4,32,128,512` upstream and
`batchSize=32,128,512` downstream, with two repetitions, three warmup seconds
and ten measured seconds per combination. The first is a record-count limit
per consumer poll, not Kafka fetch-response bytes. The second bounds the
downstream dispatcher and producer record buffers, not a guaranteed on-wire
Kafka batch size. TCP avoids UDP loss/pacing masking these comparisons.
This first stage uses legacy `tcpAckMode=0`.

A second, separate Kafka-confirmed stage compares positive ACK modes (default
`32,128`), upstream poll limits and downstream buffers independently of the
legacy winner. Both stages use the same poll/buffer candidate lists. The
confirmed stage uses `acks=all` and sweeps ACK windows of `256,512,1024,4096`.
It selects the smallest poll limit, then smallest buffer, then smallest
in-flight window, then smallest ACK mode within 5% of the fastest median
confirmed-delivery EPS. Mode `0` never competes with positive modes: weaker
delivery guarantees cannot win just by being faster.

This matters when a dispatcher batch exceeds a connection's ACK window:
the connection cannot fill that batch before receiving confirmations, so it
waits for partial-batch timer flushes. A buffer good for legacy delivery can
therefore be substantially slower with confirmed delivery.

Every trial must deliver all source-acknowledged records, preserve payloads,
and keep both applications healthy. Any failed trial aborts without a
recommendation. Selection compares median delivered EPS and prefers smaller
upstream, then downstream settings within 5% of the fastest combination to
avoid spending extra memory for small differences.
`batch-comparison.csv` also reports each combination's worst trial p99 latency.
`ack-comparison.csv` and `confirmed.properties` retain the positive profile.
Both stages must succeed before complete recommendations and `calibration.json`
are published in the results directory.
Full properties, workload summaries, build metadata, statistics and service
logs remain under each trial directory.

Apply the generated `upstream.properties` and `downstream.properties` to their
respective production application configurations manually. Recheck latency and memory
under representative load, then calibrate UDP pacing against the selected
downstream settings. This is the best tested combination on that Docker host
for this workload, not a universal optimum or a production-capacity guarantee.

Override `KAFKA_CALIBRATION_UPSTREAM`, `KAFKA_CALIBRATION_DOWNSTREAM`,
`KAFKA_CALIBRATION_REPEATS`, `KAFKA_CALIBRATION_DURATION` and
`KAFKA_CALIBRATION_WARMUP` for longer or narrower comparisons. Candidate lists
must be increasing, contain at most six values, and stay within 1..65536
upstream and 1..512 downstream. Repetitions are 1..5, duration 1..99 seconds,
warmup 0..9 seconds. An optional second argument supplies existing Linux
upstream/downstream binaries, as with the UDP calibration script.
`KAFKA_CALIBRATION_ACK_MODES` supplies up to six increasing positive modes
(1..65535); `KAFKA_CALIBRATION_ACK_WINDOWS` supplies up to six increasing
windows (1..65535). For example:

```sh
KAFKA_CALIBRATION_ACK_WINDOWS=256,512,1024,4096 \
  bash tests/env/calibrate-test-kafka.sh /tmp/airgap-kafka-window-calibration
```

The older `KAFKA_CALIBRATION_ACK_WINDOW=256` still runs one fixed window.
The singular and plural settings are mutually exclusive. The selected
window is saved as `confirmedTcp.tcpAckMaxInFlight` and used by TC-59.
The full default sweep now has 216 trials including legacy calibration;
narrow the candidate lists or save/reuse calibration when appropriate.
The workload's active window is 10,000 events (`TC52_WINDOW`); candidates above
that can be limited by the load generator rather than the applications.

`run-testcases.sh` performs this calibration once at batch startup, before
UDP pacing calibration or any runnable testcase. The terminal and live
`overview.log` report when Kafka calibration starts, its selected parameters,
and the effective batch defaults. Completed Kafka and UDP calibrations also
report their elapsed durations. Trial progress includes the percentage of
successfully completed trials across both Kafka calibration stages, and is
streamed to the terminal;
`kafka-calibration/preflight.log` and a fresh `kafka-calibration/run.*/results/`
directory retain the evidence. Reusing the batch log directory does not reuse
old recommendations. Allow several minutes for the default sweep.

The selected values reach all Kafka-backed test application paths, including
Compose services, Docker helper subprocesses and native source-discovery
endpoints, through `AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE` and
`AIRGAP_DOWNSTREAM_BATCH_SIZE`. UDP calibration therefore measures the selected
Kafka buffering too. Deliberate testcase environment/CLI overrides still win,
including explicit `TC52_KAFKA_POLL_SIZE`, `TC52_BATCH_SIZE` and
`TC53_BATCH_SIZE` comparisons. Existing explicit role environment overrides
are preserved and reported as the effective batch defaults.
TC-30/31/32/33/34/49 explicitly retain their fixture-defined upstream poll
limits in their manifests: those limits are part of the memory/OOM,
lost-event, retention or slow/delayed-subscription assertions. Their downstream
settings still inherit calibration.
Failed or malformed Kafka recommendations abort setup before any testcase
starts. Help, invalid selections and skip-only batches do not calibrate.
Running an individual testcase directly does not trigger batch calibration.

#### Saving and reusing testcase calibration

From `tests/env`, save the effective profiles once and reuse them later:

```sh
./run-testcases.sh --save-calibration ./tmp/calibration.json 1-59
./run-testcases.sh --load-calibration ./tmp/calibration.json 1-59
```

Both flags accept an optional path (also `--save-calibration=PATH` or
`--load-calibration=PATH`); the default is `calibration.json` relative to the
calling directory. They are mutually exclusive. Loading skips **both Kafka
and UDP calibration**, but normal testcase execution and container cleanup
still occur. Invalid files are rejected before any containers are removed.
Saving always runs full legacy TCP, confirmed TCP and UDP pacing/worker
calibration, regardless of the selected testcases (including TC-59 alone or
a manual-only selection). It atomically replaces the file only after all
calibrations succeed, before testcases run. Testcase-specific UDP pacing
exceptions remain unchanged.

The JSON is manually editable. For example (illustrative values, not a
capacity recommendation):

```json
{
  "schemaVersion": 1,
  "legacyTcp": {"kafkaChannelBufferSize": 32, "batchSize": 128},
  "confirmedTcp": {
    "kafkaChannelBufferSize": 512,
    "batchSize": 128,
    "tcpAckMode": 32,
    "tcpAckMaxInFlight": 256
  },
  "udp": {
    "datagramsPerSecond": 10000,
    "bytesPerSecond": 14000000,
    "burstDatagrams": 32,
    "numWorkers": 2
  }
}
```

All keys are required; unknown/duplicate keys and non-integer values are
rejected. Poll limits are 1..65536, buffers 1..512, positive ACK modes/windows
1..65535, UDP bursts 1..256 and workers 1..128. UDP rates must be positive
integers fitting the runtime's signed integer range. Older files and standalone
Kafka calibration profiles can have `udp: null`; such a file cannot load for
testcases requiring calibrated UDP pacing. Batch `--save-calibration` always
writes a complete UDP profile.

Existing testcases retain their delivery modes. The positive profile is used
by TC-59 only; it does not silently enable ACKs elsewhere. Explicit role
environment and testcase overrides still win. Saved legacy values reflect
effective role defaults, not testcase-specific overrides.

### Kafka-confirmed TCP acknowledgements

`tcpAckMode` controls application acknowledgements over bidirectional TCP
(including TLS). It cannot be used across a strictly one-way diode.

| `tcpAckMode` | Upstream source-offset handling | Downstream Kafka acknowledgements |
|---|---|---|
| `0` (default) | Successful TCP write; does not prove downstream persistence | Leader only (`acks=1`) |
| `1` | Confirm each event after downstream Kafka reports success | All current in-sync replicas (`acks=all`) |
| Positive `N` | Batch up to `N` Kafka-confirmed events; commit only contiguous confirmed source offsets | `acks=all` |

Configure both endpoints, for example:

```properties
transport=tcp
tcpAckMode=32
tcpAckMaxInFlight=256
tcpAckTimeoutMs=5000
tcpAckFlushIntervalMs=10
```

Positive mode requires upstream `source=kafka` with `lostEventGuard=true`
(the default) and downstream `target=kafka`. An ACK-requesting upstream never
falls back to socket-write delivery if its peer cannot acknowledge. Kafka
failures and lost ACKs leave unconfirmed source offsets available for replay.
Duplicates are possible after recovery, so retain source data and use dedup.

`acks=all` is selected automatically by positive ACK mode, not independently
configured. It waits for current in-sync replicas, not every configured
replica or a physical disk flush. Use replication factor at least 3 and
`min.insync.replicas` at least 2 for production durability; a one-broker test
does not certify replicated durability.

Batch calibration now produces a separate positive ACK profile, without
changing existing testcase delivery guarantees. TC-57's 1/16/32/64/128 sweep
remains a functional/latency check, not capacity calibration. Recheck ACK mode
and the separate in-flight window under representative load: larger batches can reduce ACK
overhead, while small windows and confirmation latency can limit throughput.
Partial confirmed batches flush on the configured timer.

For a sustained, verified TCP workload with ACKs enabled:

```sh
TC52_PROTOCOLS=tcp TC52_TCP_ACK_MODE=128 \
  bash tests/env/tc52-kafka-transport-stress-test.sh
```

`TC52_TCP_ACK_MODE` defaults to `0` and applies to TCP/TLS only. Compare mode
`0` and a positive mode using identical duration, payloads, Kafka poll/buffer
settings and otherwise idle hardware. Legacy TCP throughput is not an
`acks=all` capacity measurement.

TC-59 runs both profiles sequentially and prints a comparison table with
ACK mode, Kafka acknowledgements, poll/buffer sizes, ACK window, EPS, MiB/s,
mean/p99 latency, delivered records and missing records:

```sh
bash tests/env/run-testcase.sh 59
# Reuse calibration and run only the comparison:
cd tests/env
./run-testcases.sh --load-calibration ./tmp/calibration.json 59
```

It defaults to 300 measured seconds and 20 warmup seconds per profile.
`TC52_DURATION` and `TC52_WARMUP` shorten a smoke run. Table data is also saved
as `ack-comparison.csv` in the retained TC-59 results directory. Both profiles
must deliver every source-acknowledged record with zero missing events.
After a successful batch, the runner repeats this table after `chain OK`,
followed by TC-54's UDP pacing comparison (off, fixed and calibrated, with an
injected downstream stall). Only comparisons that ran and passed in the current
batch are included. These tables are also appended to the live `overview.log`.
Outside a calibrated batch, the confirmed profile defaults to mode 128,
window 256 and the same poll/buffer as legacy.

Calibrated profiles can use different poll/buffer sizes; the table exposes
those differences. To isolate ACK mode alone, set `TC59_ACK_KAFKA_POLL_SIZE`
and `TC59_ACK_BATCH_SIZE` equal to the legacy settings (`TC52_KAFKA_POLL_SIZE`
and `TC52_BATCH_SIZE`). `TC59_ACK_MODE` and `TC59_ACK_MAX_IN_FLIGHT` explicitly
override the positive mode/window.

See [transport configuration](./docs/Transport%20Configuration.md#tcp-application-acknowledgements)
for environment/CLI overrides and the complete delivery contract, and
[Kafka permissions](./docs/Source-Separation.md#kafka-permissions) for component ACLs.

### UDP Broadcast

#### Sending on a Specific Interface

When `targetIP=255.255.255.255`, set `nic` to the outgoing network interface (e.g. `nic=en0`). Upstream and resend will:

1. Resolve the IPv4 address of the named interface and bind the socket to it — ensuring the broadcast leaves only via that interface.
2. Set `SO_BROADCAST` on the socket automatically — required by the OS to allow sending to `255.255.255.255`.

Downstream should use `targetIP=0.0.0.0` to receive broadcast packets. The `nic` setting on downstream is used only for MTU auto-detection.

> **macOS note:** On macOS the kernel always delivers a local copy of a broadcast packet back to the sending machine via the loopback path. This is visible in `tcpdump -i lo0` but is not present on other machines on the network and does not affect production deployments.

One socket receives each broadcast datagram and passes it to one worker. Other
sources of duplicate delivery are still possible and require deduplication.

## Service

The applications responds to os signals and can be installed as a service in, e.g., Linux.
The applications responds to os signals and can be installed as a service in, e.g., Linux.
See <https://fabianlee.org/2022/10/29/golang-running-a-go-binary-as-a-systemd-service-on-ubuntu-22-04/>

## Compile

The Makefile reads the development version from `java-streams/pom.xml` and
saves it in `src/version/version.go` before building the Go binaries.

## Build System

The project uses a modular Makefile-based build system that supports building Go binaries, Java applications, and system packages (RPM, DEB, APK).

### Prerequisites

The Maven project version is the default for all artifacts (Go binaries, Java
JARs and system packages). Override it explicitly for a release build, for
example `make all GIT_VERSION=0.2.3`.

### Quick Build Commands

```bash
# Build everything (Go + Java)
make all

# Build only Go components
make build-go

# Build only Java deduplication application
make build-java

# Build all packages (RPM, DEB, APK for all components)
make package-all

# Build specific component packages
make package-upstream       # All formats (rpm, deb, apk)
make package-downstream
make package-dedup

# Build specific package format
make package-upstream-rpm
make package-upstream-deb
make package-downstream-rpm
# ... etc

# Run tests
make test                   # Run Go and Java tests
make test-go               # Go tests only
make test-java             # Java tests only

# Clean build artifacts
make clean                 # Remove all build artifacts
make clean-packages        # Remove only package artifacts

# Show all available targets
make help
```

### Build System Architecture

The build system is organized into modular components in the `build/` directory:

- **`build/variables.mk`** - Common variables and paths
- **`build/go.mk`** - Go binary compilation (upstream, downstream, create, resend)
- **`build/java.mk`** - Java deduplication application build
- **`build/package.mk`** - Package creation with nfpm (RPM, DEB, APK)
- **`build/test.mk`** - Test execution and validation

All binaries are built to `target/linux-amd64/` by default, and packages are created in `target/dist/`.

### Manual Build

To build manually without Make:

```bash
make            # builds both upstream and downstream as well as building the deduplication Java project
make upstream   # builds only upstream
make downstream # builds only downstream
make clean      # removes binaries and version.go, then performs a make
```

To build manually, change directory to the application you would like to build (./src/upstream, ...).
To build manually, change directory to the application you would like to build (./src/upstream, ...).
Compile the applications with `go build {filename}`.

Example:

```bash
# Go applications
# Go applications
cd src/cmd/upstream
go build -o upstream main.go

# Java application
cd java-streams
mvn clean package
```

## Packaging

The project includes production-ready system packages for major Linux distributions using [nfpm](https://nfpm.goreleaser.com/):

### Package Formats

- **RPM** - For RHEL, CentOS, Fedora, Rocky Linux, AlmaLinux
- **DEB** - For Debian, Ubuntu
- **APK** - For Alpine Linux

### Package Contents

Each package includes:

- Compiled binaries installed to `/usr/local/bin/`
- Systemd service files for easy daemon management
- User/group creation (`airgap` user)
- Configuration templates
- Automatic dependency installation

### Package Testing

Docker-based package testing is available in the `tests/` directory:

```bash
# Start test containers
cd tests
docker-compose up -d

# Test RPM packages on Rocky Linux
docker-compose exec rocky bash /scripts/test-rpm.sh

# Test DEB packages on Ubuntu
docker-compose exec ubuntu bash /scripts/test-deb.sh

# Test APK packages on Alpine
docker-compose exec alpine sh /scripts/test-apk.sh

# Cleanup
docker-compose down
```

### Installation

After building packages with `make package-all`, install them on your target system:

**RPM-based systems:**

```bash
sudo dnf install target/dist/airgap-upstream-*.rpm
sudo dnf install target/dist/airgap-downstream-*.rpm
sudo dnf install target/dist/airgap-dedup-*.rpm
```

**DEB-based systems:**

```bash
sudo apt install ./target/dist/airgap-upstream_*_amd64.deb
sudo apt install ./target/dist/airgap-downstream_*_amd64.deb
sudo apt install ./target/dist/airgap-dedup_*_amd64.deb
```

**Alpine:**

```bash
sudo apk add --allow-untrusted target/dist/airgap-upstream-*.apk
sudo apk add --allow-untrusted target/dist/airgap-downstream-*.apk
sudo apk add --allow-untrusted target/dist/airgap-dedup-*.apk
```

## Java Application

```bash
cd java-streams
mvn clean package
```

### Choosing the right air-gap-deduplication-fat JAR

The deduplication application stores its state in RocksDB and reads compressed
Kafka records through zstd, Snappy and LZ4. All four libraries ship compiled
native code, one build per operating system and CPU architecture. A single JAR
holding every native library is about 80 MiB, so the build also produces one
JAR per platform, each about 20-23 MiB:

- `air-gap-deduplication-fat-<version>.jar` - the universal JAR, contains the
  native libraries for every supported platform.
- `air-gap-deduplication-fat-<version>-<platform>.jar` - contains only the four
  native libraries for that platform.

Available platform suffixes:

| Suffix | Operating system | Architecture | C library |
| --- | --- | --- | --- |
| `linux-amd64` | Linux | x86_64 | glibc |
| `linux-amd64-musl` | Linux | x86_64 | musl |
| `linux-x86` | Linux | x86 (32-bit) | glibc |
| `linux-x86-musl` | Linux | x86 (32-bit) | musl |
| `linux-arm64` | Linux | aarch64 | glibc |
| `linux-arm64-musl` | Linux | aarch64 | musl |
| `linux-ppc64le` | Linux | ppc64le | glibc |
| `linux-ppc64le-musl` | Linux | ppc64le | musl |
| `linux-s390x` | Linux | s390x | glibc |
| `linux-s390x-musl` | Linux | s390x | musl |
| `macos-amd64` | macOS | x86_64 | - |
| `macos-arm64` | macOS | aarch64 (Apple Silicon) | - |
| `windows-amd64` | Windows | x86_64 | - |

Pick the JAR that matches the host that runs the deduplicator, not the host that
built it:

- RHEL, Rocky Linux, AlmaLinux, Debian or Ubuntu on a normal server:
  `linux-amd64`. This is the variant the RPM, DEB and APK packages install as
  `/opt/airgap/dedup/air-gap-deduplication-fat.jar`.
- Alpine Linux, or any container built `FROM alpine`: the matching `-musl`
  variant.
- A developer machine with Apple Silicon: `macos-arm64`.
- Use the universal JAR only when one artifact has to run on several different
  platforms, or when the target platform is not known in advance. It works
  everywhere, at the cost of roughly 60 MiB of unused native libraries.

To determine what a host needs, run:

```bash
uname -s -m                      # operating system and architecture
ldd --version 2>&1 | head -n 1   # prints "musl libc" on musl systems
```

If the wrong JAR is used, RocksDB fails during class initialization and the
application exits at startup:

```text
java.lang.RuntimeException: librocksdbjni-linux-aarch64.so was not found inside JAR
...
java.lang.NoClassDefFoundError: Could not initialize class org.rocksdb.DBOptions
```

The remedy is to switch to the JAR matching `uname -m`, or to the universal
JAR. See [docs/Deduplication.md](docs/Deduplication.md) for the build details and
[TESTING.md](TESTING.md) for the verification performed on the packaged
variant.

## Java Application Packaging

The project includes production-ready system packages for major Linux distributions using [nfpm](https://nfpm.goreleaser.com/):

### Java Application Package Formats

- **RPM** - For RHEL, CentOS, Fedora, Rocky Linux, AlmaLinux
- **DEB** - For Debian, Ubuntu
- **APK** - For Alpine Linux

### Java Application Package Contents

Each package includes:

```bash
- Compiled binaries installed to `/usr/local/bin/`
- Systemd service files for easy daemon management
- User/group creation (`airgap` user)
- Configuration templates
- Automatic dependency installation

### Package Testing

Docker-based package testing is available in the `tests/` directory:

```bash
# Start test containers
cd tests
docker-compose up -d

# Test RPM packages on Rocky Linux
docker-compose exec rocky bash /scripts/test-rpm.sh

# Test DEB packages on Ubuntu
docker-compose exec ubuntu bash /scripts/test-deb.sh

# Test APK packages on Alpine
docker-compose exec alpine sh /scripts/test-apk.sh

# Cleanup
docker-compose down
```

### Java Application  Installation

After building packages with `make package-all`, install them on your target system:

**RPM-based systems:**

```bash
sudo dnf install target/dist/airgap-upstream-*.rpm
sudo dnf install target/dist/airgap-downstream-*.rpm
sudo dnf install target/dist/airgap-dedup-*.rpm
```

**DEB-based systems:**

```bash
sudo apt install ./target/dist/airgap-upstream_*_amd64.deb
sudo apt install ./target/dist/airgap-downstream_*_amd64.deb
sudo apt install ./target/dist/airgap-dedup_*_amd64.deb
```

**Alpine:**

```bash
sudo apk add --allow-untrusted target/dist/airgap-upstream-*.apk
sudo apk add --allow-untrusted target/dist/airgap-downstream-*.apk
sudo apk add --allow-untrusted target/dist/airgap-dedup-*.apk
```

## Run the upstream and downstream applications as Linux services (systemd)

### Upstream Service

To turn the application into a service we need to create a service file: `/etc/systemd/system/upstream.service`
Change the paths to where you will install the service binary and comfiguration file

```ini
[Unit]
Description=Upstream AirGap service
ConditionPathExists=/opt/airgap/upstream/bin
After=network.target
StartLimitIntervalSec=60

[Service]
Type=simple
User=root
Group=root
LimitNOFILE=1024
StandardOutput=append:/var/log/airgap/upstream/stdout.log
StandardError=append:/var/log/airgap/upstream/stderr.log

# Set min and max memory (in bytes, e.g., 256M min, 1G max)
MemoryMin=256M
MemoryMax=1G

Restart=on-failure
RestartSec=10

WorkingDirectory=/opt/airgap/upstream
ExecStart=/opt/airgap/upstream/bin/fedora-upstream /opt/airgap/upstream/upstream.properties

# make sure log directory exists and owned by syslog
PermissionsStartOnly=true
ExecStartPre=/bin/mkdir -p /var/log/airgap/upstream
ExecStartPre=/bin/chown root:root /var/log/airgap/upstream
ExecStartPre=/bin/chmod 755 /var/log/airgap/upstream
SyslogIdentifier=root

[Install]
WantedBy=multi-user.target
```

You can also use the environment variables for configuration.
Example systemd service file (`/etc/systemd/system/upstream.service`):

```ini
[Unit]
Description=Upstream AirGap service (env config)
ConditionPathExists=/opt/airgap/upstream/bin
After=network.target
StartLimitIntervalSec=60

[Service]
Type=simple
User=root
Group=root
LimitNOFILE=1024
StandardOutput=append:/var/log/airgap/upstream/stdout.log
StandardError=append:/var/log/airgap/upstream/stderr.log


# Set environment variables for configuration
Environment="AIRGAP_UPSTREAM_ID=Upstream_10"
Environment="AIRGAP_UPSTREAM_NIC=ens160"
Environment="AIRGAP_UPSTREAM_TARGET_IP=192.168.153.14"
Environment="AIRGAP_UPSTREAM_TARGET_PORT=1234"
Environment="AIRGAP_UPSTREAM_BOOTSTRAP_SERVERS=192.168.153.145:9092"
Environment="AIRGAP_UPSTREAM_TOPIC=transfer"
Environment="AIRGAP_UPSTREAM_GROUP_ID=test"
Environment="AIRGAP_UPSTREAM_PAYLOAD_SIZE=auto"
Environment="AIRGAP_UPSTREAM_LOG_FILE_NAME=/var/log/airgap/upstream/upstream.log"
Environment="AIRGAP_UPSTREAM_VERBOSE=true"
#Environment='AIRGAP_UPSTREAM_SENDING_THREADS={"now": 0}'
#Environment="AIRGAP_UPSTREAM_GENERATE_NEW_SYMMETRIC_KEY_EVERY=3600"
#Environment="AIRGAP_UPSTREAM_PUBLIC_KEY_FILE=/opt/kafka/certs/server2.pem"
#Environment="AIRGAP_UPSTREAM_CERT_FILE="
#Environment="AIRGAP_UPSTREAM_KEY_FILE="
#Environment="AIRGAP_UPSTREAM_CA_FILE="
#Environment="AIRGAP_UPSTREAM_DELIVER_FILTER="
#Environment="AIRGAP_UPSTREAM_DELIVER_FILTER="

# Set min and max memory (in bytes, e.g., 256M min, 1G max)
MemoryMin=256M
MemoryMax=1G

Restart=on-failure
RestartSec=10

WorkingDirectory=/opt/airgap/upstream
ExecStart=/opt/airgap/upstream/bin/fedora-upstream

# make sure log directory exists and owned by syslog
PermissionsStartOnly=true
ExecStartPre=/bin/mkdir -p /var/log/airgap/upstream
ExecStartPre=/bin/chown root:root /var/log/airgap/upstream
ExecStartPre=/bin/chmod 755 /var/log/airgap/upstream
SyslogIdentifier=root

[Install]
WantedBy=multi-user.target
```

**Notes:**

- You can set any configuration parameter using the `AIRGAP_UPSTREAM_*` environment variables.
- `MemoryMin` and `MemoryMax` are systemd ResourceControl options (see `man systemd.resource-control`). For Go binaries, these set cgroup memory limits (like Java's `-Xms`/`-Xmx`).
- Remove the `configfile.properties` argument from `ExecStart` when using only environment variables.

### Enable serice and start

```bash
sudo systemctl enable upstream.service
sudo systemctl start upstream
```

### Downstream Service

Downstream can be run as a service in the same manner as upstream.

### Create

The `create` application is used to create resend bundle files that contain information of missing events. The bundle should be transferred to the upstream network and consumed by the `resend` application. This application can not be run as a service. The application will terminate when the gaps are exported to the file.

The deduplication app tracks missing offsets per *window* (a fixed-size range of consecutive offsets). A single partition can have several active windows. `create` merges all windows for the same partition into one bundle entry and converts every gap offset to an **absolute** Kafka offset, so the bundle can be used directly by `resend` without any extra offset arithmetic.

### Resend

The `resend` application is used to either consume resend bundles created by the `create` application, or resend everything from a specified timestamp. The application can not be run as a service. The application will terminate when the information has been resent for all partitions.

If `partitionStartValue` was used in upstream, set the same `partitionStartValue` in resend. Gap bundles contain downstream partition IDs, and resend must map those back to upstream partitions when reading from Kafka while preserving downstream partition IDs in sent message IDs.

See [Resend.md](docs/Resend.md) for resend parameter details and examples.

## Dependencies

air-gap uses franz-go for Kafka reads and writes. For other dependencies, check the go.mod file.

## License

See LICENSE file

## Release Notes

Release notes have been moved to a separate document: [Release-Notes.md](Release-Notes.md)
