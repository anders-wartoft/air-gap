# Air-gap: TL;DR

## How it works

```mermaid
flowchart LR
    Source["Source Kafka"] --> Upstream["upstream"]
    Upstream -->|"UDP or TCP"| Downstream["downstream"]
    Downstream --> Raw["Raw Kafka topic"]
    Raw --> Dedup["dedup"]
    Dedup --> Clean["Clean topic"]
    Clean --> Apps["Consuming applications"]
    Dedup --> Gaps["Gap reports"]
```

Applications consume the **clean topic**, not the raw topic. Dedup suppresses
repeated source event identities within its retained history and reports missing
offsets. Recovery uses `create` downstream and `resend` upstream; a diode cannot
automatically return those requests. See [Resend](Resend.md).

The basic workflow below uses one upstream, one downstream, and one dedup
instance. Examples assume the Go binaries are on `PATH`; use `/airgap/bin/`
or your build directory instead if needed. Run commands on the indicated host,
from a working directory containing `tmp`. Substitute your actual file
generations, broker addresses, topics, and JAR path.

### Workflow at a glance

```mermaid
flowchart TD
    Generate["1. Generate starting configuration"] --> Calibrate["2. Run calibration on both hosts"]
    Calibrate --> Import["3. Import upstream's result and deploy new files"]
    Import --> Close["4. Close TCP 1236 and restore network isolation"]
    Close --> Start["5. Start downstream and dedup, then upstream"]
    Start --> Verify["6. Verify delivery and duplicate suppression"]
```

## 1. Generate starting configuration

On upstream:

```sh
mkdir -p tmp
airgap-configure tmp
```

- Initially leave `calibration.file` empty. Enter accepts defaults; `-` clears
  optional values.
- Choose `source=kafka`, downstream `target=kafka`, and the intended transport.
  UDP is the option for a one-way diode.
- Accept the component-named ID defaults for a simple setup; create uses
  `groupID=create-1`. Keep existing Kafka group IDs when replacing a deployment
  so reader offsets are not unintentionally changed. Statistics default to
  every 60 seconds; `logStatistics=0` disables them.
- Use the real interface names on **each host**: for example `eth0` on Linux
  or `en0` on macOS. Set upstream's destination to downstream's reachable IP,
  and downstream's bind address to a local IP or `0.0.0.0`.
- Supply each side's reachable Kafka addresses. `kafka:9092` inside Docker
  normally does not work from the host.
- For a simple flow, use source/raw topic `transfer`, clean topic `dedup`, and
  gap topic `gaps`. Set dedup's `NUM_STANDBY_REPLICAS=0` for one instance and
  choose a writable, persistent state directory.

The wizard writes grouped `upstream-1.properties`, `downstream-1.properties`,
`create-1.properties`, `resend-1.properties`, their environment equivalents,
and `dedup-1.env`. Existing generations are retained.

Copy downstream's properties and dedup's environment file to downstream.
Provision certificates/files on their respective hosts if configured. Review
validation errors: the wizard checks parameters, **not network connectivity**.
See [Installation and Configuration](Installation%20and%20Configuration.md).

## 2. Calibrate before closing the temporary network

Use the intended machines and brokers, preferably over wired networking. Stop
normal upstream/downstream services and traffic generators. Calibration writes
synthetic records to the configured topics and can advance the configured
consumer group's offsets; use an approved test/staging environment.

Temporarily allow upstream to reach downstream on **TCP 1236** for control and
**TCP and UDP on the configured transport port** (for example 1234) for trials.
Control is unauthenticated: allow only the peer on a trusted network. This
requires a bidirectional path and cannot run through a strict one-way diode.

Successful calibration, simplified:

```mermaid
sequenceDiagram
    participant U as Upstream calibration
    participant D as Downstream helper
    Note over U,D: Temporary trusted bidirectional network
    U->>D: Start trials (control TCP 1236)
    U->>D: Trial traffic (TCP/UDP data port, e.g. 1234)
    D-->>U: Trial measurements (control TCP 1236)
    U->>D: Finish and stop helper
    Note over U: Write calibration.json
```

Start downstream first, leaving its terminal open:

```sh
downstream --calibrate tmp/downstream-1.properties
```

Then, on upstream:

```sh
upstream --calibrate tmp/upstream-1.properties --output=tmp/calibration.json
```

The default sweeps can take hours. To change candidates, rates, or durations,
supply `--options=tmp/options.json` on both hosts; see
[Calibration options](UDP-Sender-Authentication.md#calibration-options).
UDP calibration does **not** measure authentication, encryption, or compression
overhead.

- **Success:** upstream writes `tmp/calibration.json`; both commands terminate.
- Results include `meta.UTC` and separate `upstream`/`downstream` machine
  details: processor, logical cores, RAM, ID, hostname, interface/IP,
  version/build, and OS/architecture. Resume retains the original metadata;
  older files without it remain usable. RAM is OS-visible capacity, not a
  container quota.
- **Incomplete:** upstream exits nonzero and writes
  `tmp/calibration.partial.json`. Read each profile's status and reason.
  Failed profiles can retain best-run values and `events` diagnostics, but
  these are **not validated recommendations**.
- To retry, start the helper again and repeat the upstream command. Successful
  partial profiles are reused. Move the partial file aside to start fresh after
  changing the installation.

**Only upstream writes results.** No downstream result file is required.
Calibration is tuning evidence, not a delivery or production-capacity guarantee.

## 3. Import the result and regenerate properties

On upstream, rerun:

```sh
airgap-configure tmp
```

At `calibration.file`, enter `tmp/calibration.json`. Keep the intended transport
selected: the wizard applies its matching successful profiles as tuning
defaults. Review and accept the suggested settings.

The next generation might be `upstream-2.properties`,
`downstream-2.properties`, and `dedup-2.env`; use the generation actually printed.
Deploy the new downstream files to downstream and use the new upstream file
upstream. Alternatively, copy the result and run the wizard on the other host.
Partial results are accepted, but failed/skipped profiles retain current values
with warnings; importing them does not make them successful.

## 4. Remove the TCP 1236 calibration channel

1. Confirm the calibration helper has stopped. If it is still running, stop
   that foreground helper with Ctrl-C.
2. Remove the temporary TCP 1236 firewall/security-group allowance and any
   Docker port publication or temporary network bypass used for calibration.
3. Keep only the selected operational transport port. For UDP operation, remove
   any temporary TCP data-port allowance added solely for calibration.
4. Confirm nothing listens on TCP 1236: on Linux use
   `ss -ltn 'sport = :1236'`; on macOS use
   `lsof -nP -iTCP:1236 -sTCP:LISTEN`. No listener is expected.

Normal upstream/downstream commands, **without `--calibrate`**, do not open the
calibration control channel. There is no production property to remove to
disable it. Reinstate the intended diode/network isolation before production.

## 5. Start normal transfer and dedup

On downstream, in one terminal:

```sh
downstream tmp/downstream-2.properties
```

In another downstream terminal, export the generated dedup settings and start
the installed/built fat JAR (replace the example JAR path):

```sh
(
  set -a
  . ./tmp/dedup-2.env
  set +a
  exec java -jar /path/to/air-gap-deduplication-fat.jar
)
```

Then, on upstream:

```sh
upstream tmp/upstream-2.properties
```

If logging goes to a file, inspect that file for startup and statistics.
Go applications also echo FATAL errors to stderr. Avoid loading an old component
`.env` file into the shell: its values can override the new properties.

## 6. Check that dedup actually works

```mermaid
flowchart TD
    Event["Raw event with source topic, partition, and offset"] --> Seen{"Identity already seen within retained history?"}
    Seen -->|"No: first delivery"| Emit["Record identity and emit to clean topic"]
    Seen -->|"Yes: replay of the same offsets"| Drop["Suppress duplicate; clean topic unchanged"]
```

1. Look for **`Kafka Streams reached RUNNING`** in dedup's logs and verify its
   broker, `RAW_TOPICS`, and `CLEAN_TOPIC` match the flow.
2. Send a small set of uniquely numbered test records into source Kafka.
   Verify every test record reaches downstream's raw topic and the clean
   topic, with unchanged payloads. Consume the clean topic with
   `isolation.level=read_committed`; allow time for transaction commits.
3. Replay the **same source offsets** using the
   [resend procedure](Resend.md). Raw records may repeat, but those identities
   must not appear a second time in the clean topic while retained in dedup's
   history. Producing the same payload again creates a new Kafka offset and
   is **not** a duplicate-identity test.
4. Check `[MISSING-REPORT]` logs: `total_received`/`total_emitted` should advance
   for new events; `total_duplicates` should increase on replay. Investigate
   `total_missing` and any `total_non_standard_key_passthrough` rather than
   treating a running process or an empty gap topic as proof of correctness.

Keep dedup's application identity and state intact during this check. Use
fresh test markers after calibration so synthetic/older records do not confuse
the result. Details: [Deduplication](Deduplication.md) and
[Monitoring](Monitoring.md).

## Other setups: overview only

- **Two-way TCP:** suitable without a diode; application ACKs can confirm
  downstream Kafka delivery. See [Transport Configuration](Transport%20Configuration.md).
- **Authenticated/encrypted UDP:** protects traffic over a one-way link and
  requires provisioned identities and trust. See [UDP sender authentication](UDP-Sender-Authentication.md).
- **Redundant or load-balanced upstreams:** duplicate paths improve resilience;
  partitioned work spreads load. See [Redundancy and Load Balancing](Redundancy%20and%20Load%20Balancing.md).
- **Independent sources sharing downstream infrastructure:** source identities
  keep their event namespaces separate. See [Source separation](Source-Separation.md).
- **Disposable two-machine Docker testing:** provides separate test brokers and
  tools containers. See [Two-machine calibration environment](../tests/env/README.md#two-machine-calibration-environment).
