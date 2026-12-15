# Testcases

Source of truth for air-gap functional test cases. (Originated as
`tests/docs/Testfall.xlsx`; this document now supersedes the
spreadsheet.) For shared environment setup, runner usage, and platform
guidance, see the [integration test environment README](../env/README.md).

Each test case:

* **Covers** — requirement IDs from [REQUIREMENTS.md](./REQUIREMENTS.md).
* **Implemented in** — SNAPSHOT version.
* **Runner** — the `./run-testcase.sh` invocation, run from the
  [tests/env/](../env/) directory.
* **Setup** — any pre-condition (Kafka topics, cleared retention, keystores,
  …).
* **Procedure** — numbered steps from the original Testfall spreadsheet,
  translated into English and lightly modernised for the Docker testbed.
* **Expected result** — what to look for in the output.
* **What it proves** — the final "testfallet visar att …" sentence.

> Every path like `./run-testcase.sh`, `./generate-kafka-certs.sh`, and
> `testcases/NN.env` is relative to `tests/env/`. The runner lives there and
> expects to be invoked from there.

Common conventions used throughout:

* **LogGenerator** is an external Java tool (minimum version 1.1-5). The jar
  lives in `tests/env/bin/` on the host; the Docker environment ships two
  `lg-*` services that resolve it via a `LogGenerator-*.jar` glob so the
  version in the filename is irrelevant. The classic command line, used
  outside of Docker, is:

  ```bash
  java -jar LogGenerator-1.1-9.jar -pf <properties-file>
  ```

  LogGenerator reads a `.properties` file whose format is distinct from
  air-gap properties — the ones under `config/testcases/*-lg-*.properties`.

* **Kafka console tools** come from any Kafka distribution. In the Docker
  environment the brokers themselves ship them:

  ```bash
  docker compose exec kafka-upstream kafka-topics --bootstrap-server kafka-upstream:9092 --list
  docker compose exec kafka-upstream kafka-console-producer --bootstrap-server kafka-upstream:9092 --topic transfer
  ```

* **SSL client config** when connecting to the SSL listener (port 9094/8094):

  ```properties
  security.protocol=SSL
  ssl.truststore.location=/etc/kafka/secrets/kafka-trust.jks
  ssl.truststore.password=changeit
  ```

  Mounted inside the broker container at `/etc/kafka/secrets/`.

* **Clearing a topic** between runs (the Testfall text repeats this often):

  ```bash
  bin/kafka-configs.sh --bootstrap-server <bs> --alter --entity-type topics --entity-name <t> \
      --add-config retention.ms=1000,segment.ms=1000
  # wait a few seconds, then restore
  bin/kafka-configs.sh --bootstrap-server <bs> --alter --entity-type topics --entity-name <t> \
      --add-config retention.ms=604800000,segment.ms=604800000
  ```

  In the Docker env, prefer `docker compose down -v` and start the testcase
  again — the stack is cheap to tear down.

* **sitia.nu suffix** on hostnames in the properties files is preserved and
  resolved via Docker network aliases on each cluster's brokers.

---

## Topic bootstrap

Before any testcase runs the Docker environment stands up two one-shot
`topic-init-*` services. They create the following topics with the retention
and partition counts the testers used on bare metal (12 h retention,
`retention.ms=43200000`):

* **Upstream cluster** — `transfer`, `transfer2` (5 partitions each).
* **Downstream cluster** — `transfer`, `transfer2`, `transfer-11a`,
  `transfer-11b`, `transfer-12a`, `transfer-12b`, `dedup`, `dedup2`, `gaps`,
  `gaps2` (15 partitions each).
* **Second upstream cluster** (profile `second-cluster`) — `transfer`,
  `transfer2` (5 partitions each).

The air-gap services and the deduplicator depend on
`service_completed_successfully` of their side's `topic-init-*`, so by the
time they start the topics they expect are already there. This replaces the
manual `kafka-topics.sh --create ...` steps from the original Testfall text.

---

## Automated chain runner

The runner in [tests/env/run-testcases.sh](../env/run-testcases.sh)
executes a comma-separated spec of testcases back-to-back (with full
teardown between each). It understands ranges and wildcards:

```sh
./run-testcases.sh                 # no spec: defaults to 1- (all of them)
./run-testcases.sh 1,4-7,9,11      # specific list
./run-testcases.sh 1-              # all of them (trailing '*' is optional)
./run-testcases.sh --long 9,11     # include every verdict block, not just failures
./run-testcases.sh 9 -- -pause     # keep the stack up after TC-9
./run-testcases.sh --json results.json --junit junit.xml '1-15,17-'
```

To retain a separate log for each testcase:

```sh
./run-testcases.sh --log-dir ./logs 1,4-7,9
```

This writes `tc-1.log`, `tc-4.log`, etc. into `./logs`, relative to your
current working directory. Existing logs with the same names are overwritten.

To save all console output, including the final summary, in one combined log:

```sh
./run-testcases.sh 1,4-7,9 > test-run.log 2>&1
```

To display that output while also saving it, use `tee`. In Bash, enable
`pipefail` so the pipeline preserves the runner's failure status:

```bash
set -o pipefail
./run-testcases.sh 1,4-7,9 2>&1 | tee test-run.log
```

Each testcase prints a short summary line in the chain summary, with its
wall-clock runtime shown inline (e.g. `(1m26s)`) — handy for comparing
throughput across different machines/hosts. The total chain runtime is
printed on its own line at the very end (`total runtime: Xm YYs (Zs)`).

For CI, select JSON (`--json PATH`), JUnit XML (`--junit PATH`), or both.
Use `--log-dir DIR` to retain complete per-case logs. Paths are relative to
the caller's working directory. Batch exit codes are `0` (no failures, skips
allowed), `1` (one or more failed cases), and `2` (argument/setup/report error).
JSON preserves per-case `0`/`-1`/positive exit codes; JUnit exposes manual cases
as skipped. See the [CI guide](../env/README.md#ci-batch-runs-and-machine-readable-results)
for the schema, prerequisites, and GitLab configuration.

* `✅ testcase N PASS` — pass; verdict shown only in `--long` mode.
* `❌ testcase N FAIL` — fail; verdict block always shown so you see why
  without re-running.
* `🤔 testcase N SKIP` — the manifest explicitly declares `TC_MANUAL_REASON`,
  or none of `TC_RUNNER`, `LG_PRODUCER_CONFIG`, and `AUTO_EXIT_SERVICE` is
  nonempty, so there is no automated completion path.

The runner discovers available testcase IDs from `NN.env` manifests in
[tests/env/testcases/](../env/testcases/) rather than hard-coding the current
highest ID. With no spec (or with `1-`), newly added testcases are automatically
included. Each selected case runs if its manifest provides an automated
completion path and does not set `TC_MANUAL_REASON`; otherwise it is reported
as skipped. The manifests, rather than a hard-coded list here, determine
which cases are chain-safe.

Manual cases can be run directly with `./run-testcase.sh N` following their
documented procedure. TC-16 is a staged two-host UDP benchmark and is
intentionally skipped by the batch runner; see [the TC-16 guide](../env/TC-16.md).

The runner's single-testcase variant [run-testcase.sh](../env/run-testcase.sh)
understands these manifest knobs:

| Knob | Effect |
| --- | --- |
| `TC_MANUAL_REASON=text` | Batch runner only: skip this case with numeric code `-1` and the given reason; direct execution is unchanged. |
| `TC_RUNNER=path` | Run an isolated standalone Docker test (TC-26/27) which owns its stack, assertions, exit status, and cleanup. Supports `all` and `-pause`; avoids starting the Kafka/LG stack. |
| `LG_PRODUCER_CONFIG` | Activate the `lg-producer` compose profile, use it as the auto-exit container. |
| `LG_SINK_CONFIG` | Activate the `lg-sink` compose profile; its summary is the verdict source. |
| `AUTO_EXIT_PROFILE` + `AUTO_EXIT_SERVICE` | Override the LG defaults with a bespoke test service (e.g. TC-7's `tc7-binary-test` Go-based tester). |
| `EXPECTED_DUPLICATES=N` | Verdict pass requires observed duplicates to equal N (default 0). |
| `EXPECTED_MISSING=N` or `EXPECTED_MISSING=LO-HI` | Verdict pass requires observed missing events to equal N (default 0) or fall inside the inclusive `LO..HI` range. Used by TC-13 whose `deliverFilter` intentionally drops half the stream so dedup's `[MISSING-REPORT]` counters have something to report; the range form absorbs Kafka's uneven sticky-partitioner distribution. |
| `LG_STARTUP_DELAY=N` | Seconds to sleep inside `lg-entrypoint.sh` after compose dependencies are satisfied but before the first event is produced. Used by TC-9 and TC-10 so dedup's Kafka Streams tasks finish REBALANCING → RUNNING before the first event flows (otherwise the first-event-of-a-fresh-partition race against EOS-v2 task restoration can drop one event). Zero (default) means no wait. |
| `TC_DRAIN_SECONDS=N` | How long to wait after auto-exit for pipeline flush. |
| `UPSTREAM_A_RESTART_AT_SECONDS=N` | TC-2 style: force-recreate `upstream-a` at T+N s (graceful SIGTERM → fresh container). |
| `UPSTREAM_A_PHASE2_CONFIG=path` | TC-9 style: after the LG producer exits, recreate `upstream-a` with this alternative config. |
| `PHASE2_DRAIN_SECONDS=N` | Drain window after the phase-2 swap. |
| `VERIFY_SCRIPT=path` | Run an arbitrary verifier after the verdict (relative paths resolve against `tests/env/`). |
| `POST_DRAIN_SCRIPT=path` | Run an orchestration script AFTER the producer drains but BEFORE the sink's final summary is captured — for mid-test one-shot `docker compose run` steps whose effects the FINAL verdict should reflect (e.g. TC-14's create→resend gap-fill). Non-zero exit fails the testcase. |

Many of the manifest files set extra `UPSTREAM_A_BOOTSTRAP` /
`DOWNSTREAM_BOOTSTRAP` env vars — those override the compose defaults so
TLS testcases actually connect over 9094/8094 instead of the PLAINTEXT
9092/8092 defaults.

### Reporting individual assertions (management-readable output)

Every `verify-tc*.sh` and `tc*-test.sh` script sources
[tests/env/lib/report.sh](../env/lib/report.sh) and uses its
`report_check` function to print ONE line per concrete assertion, in
the form:

```text
<subject>, expected <expected>, <actual>
```

colored green on pass / red on fail. This is deliberately separate
from the narrative progress `echo` lines (e.g. "── producing 8 literal
payloads ──") — `report_check` lines are the ONLY thing a reviewer
needs to scan to see exactly what was tested and why it passed or
failed, without reading the shell logic that produced it (e.g. for a
management-facing summary of what a test run actually verified).
Example from TC-19:

```text
Input "TC19 BLOCK ssn 123-45-6789 end", expected blocked, not found
Input "TC19 BLOCK apikey api_key=abc123xyz end", expected blocked, not found
Upstream total_filtered counter, expected 6, 6
```

`report_summary <label> <rc>` prints one final green/red banner line
(`─── <label>: PASS/FAIL ───`) summarizing the whole script, used once
at the very end after all `report_check` calls. New chain-run scripts
should use both — see any `verify-tc*.sh` for the pattern. Colors are
unconditional (set `NO_COLOR=1` to suppress, per https://no-color.org).


---

## TC-1 — Retransmission with multiple time offsets

Verify that logs can be sent with multiple time offsets simultaneously.

* Covers: REQ-2, REQ-3a, REQ-3c
* Implemented in: 0.1.1-SNAPSHOT
* Runner: `./run-testcase.sh 1`
* External: LogGenerator ≥ 1.1-6 (SIGTERM-aware shutdown hook)

**Setup.**

* Kafka upstream has a topic `transfer` (created by `topic-init-upstream`).
* `tests/env/testcases/01.env` selects
  `config/testcases/upstream-airgap-1.properties` for upstream and
  `config/testcases/downstream-airgap-1.properties` for downstream.
* The bare-metal procedure in the original Testfall replaces the air-gap
  downstream with LogGenerator-UDP. The Docker env keeps the air-gap
  downstream running (it owns UDP/1234 inside the network) and reads events
  from `kafka-downstream[transfer]` using the LG sink config
  `downstream-lg-1-docker.properties` instead.

**Chain run (Docker — automated).**

The runner starts the stack, LogGenerator sends 1000 counter events to
`kafka-upstream[transfer]`, upstream-airgap-1 reads them through two
sendingThreads (consumer-group suffixes `test-No-delay` and
`test-10-seconds-delay`), each thread delivers every event once over UDP, the
downstream decrypts/decodes and writes to `kafka-downstream[transfer]`, and
the LG sink reads them from Kafka. Every counter should therefore appear
exactly twice.

Manifest knobs in `tests/env/testcases/01.env`:

* `LG_PRODUCER_CONFIG=/airgap/config/testcases/upstream-lg-1.properties`
* `LG_SINK_CONFIG=/airgap/config/testcases/downstream-lg-1-docker.properties`
* `EXPECTED_DUPLICATES=1000` — the whole point of TC-1 is 2× delivery, so
  the verdict's "duplicates must be 0" default is replaced with "duplicates
  must equal 1000".
* `TC_DRAIN_SECONDS=20` so the delayed sendingThread has time to catch up
  to the last producer message before teardown.

Expected chain verdict:

```text
✅ testcase 1 PASS
─── testcase 1 verdict ───
  sent      : 1000
  received  : 1000 unique
  duplicates: 1000
  next-exp  : 1001
  missing   : 0
  result    : PASS (1000/1000 received, 0 missing, 1000 duplicate as expected)
```

**Procedure (bare-metal / interactive).**

1. **Start the UDP log sink** (LogGenerator-UDP) with
   `downstream-lg-1.properties`:

   ```properties
   input=udp
   port=1234
   filter=gap
   regex=_(\d+)$
   duplicate-detection=true
   output=cmd
   ```

   Expected: `INFO: Serving UDP server on port 1234`.

1. **Start air-gap upstream.** Properties file
   `config/testcases/upstream-airgap-1.properties` ships
   `sendingThreads=[{"No-delay":0},{"10-seconds-delay":-10}]` — two logical
   sender threads, one at the current timestamp, one back-dated 10 s.

   Expected on startup: the upstream logs to stdout (the committed properties
   file keeps `logFileName=` commented out so the Docker image doesn't
   fatal on a missing `./tmp/` directory), and the LogGenerator-UDP window
   shows `Upstream_1 starting up`.

1. **Start the LogGenerator producer** against the upstream Kafka with
   `upstream-lg-1.properties`:

   ```properties
   input=counter
   string=TEST_
   filter=guard
   filter=gap
   regex=_(\d+)$
   duplicate-detection=true
   output=kafka
   client-id=test
   topic=transfer
   bootstrap-server=kafka-upstream:9092,kafka-upstream-2:8092
   eps=50
   statistics=true
   limit=1000
   ```

1. Watch the LogGenerator-UDP window. Each `TEST_N` must arrive **twice**
   (one from the no-delay thread, one from the delayed thread).

1. Wait until the last log line is `TEST_1000`. Takes ~20 s. The producer
   terminates on its own.

1. Stop the LogGenerator-UDP with `Ctrl-C` (SIGINT) or `kill` (SIGTERM) —
   either triggers the JVM shutdown hook and prints a summary.

**Expected result.**

```text
Duplicate detection found: 1000 duplicate (or more) values.
1 - 2
2 - 2
...
1000 - 2
Number of unique received numbers: 1000
Next expected number: 1001
```

**What it proves.**

Retransmission can be opted in and configured with multiple `sendingThreads`
each delivering the same logs at a different time offset. The dedup downstream
would collapse these duplicates in a full chain (TC-9).

---

## TC-2 — Upstream restart does not lose logs

Verify that even if the upstream air-gap process restarts mid-stream, every
log is delivered at least once.

* Covers: REQ-5, REQ-9
* Implemented in: 0.1.1-SNAPSHOT
* Runner: `./run-testcase.sh 2`

**Setup.**

* Kafka upstream topic `transfer` (created by topic-init).
* `tests/env/testcases/02.env` selects
  `config/testcases/upstream-airgap-2.properties`
  (`sendingThreads=[{"No-delay":0}]`, no delayed thread) for upstream and
  `config/testcases/downstream-airgap-2.properties` for downstream.

**Chain run (Docker — automated graceful-restart).**

The runner starts the stack and the LG producer begins sending 1000 counter
events at `eps=50` (≈ 20 s runtime). At `T+10 s` — mid-send — the runner
force-recreates `upstream-a`:

```bash
docker compose up -d --force-recreate --no-deps upstream-a
```

Compose sends SIGTERM to the Go process first (10 s grace); the upstream's
signal handler runs its graceful shutdown — the Kafka consumer commits
consumer-group offsets, UDP buffers flush — and the container is replaced with
a fresh one holding the same `AIRGAP_CONFIG`. On restart the consumer resumes
from the committed offset, so no event is lost or duplicated.

Manifest knobs in `tests/env/testcases/02.env`:

* `LG_PRODUCER_CONFIG=/airgap/config/testcases/upstream-lg-2.properties`
* `LG_SINK_CONFIG=/airgap/config/testcases/downstream-lg-2-docker.properties`
* `UPSTREAM_A_RESTART_AT_SECONDS=10` — triggers the mid-run restart
  watchdog in [run-testcase.sh](../env/run-testcase.sh).
* `EXPECTED_DUPLICATES=0` — the graceful variant must be lossless *and*
  duplicate-free. (If you flip to a hard-kill test later, swap in a
  tolerance-based knob; a comment in `02.env` points at the exact spot.)
* `TC_DRAIN_SECONDS=25` so the fresh upstream has time to drain the second
  half of the producer window.

Expected chain verdict:

```text
✅ testcase 2 PASS
─── testcase 2 verdict ───
  sent      : 1000
  received  : 1000 unique
  duplicates: 0
  missing   : 0
  result    : PASS (1000/1000 received, 0 missing, 0 duplicate)
```

**Procedure (bare-metal / interactive).**

1. Start LogGenerator-UDP as in TC-1 using `downstream-lg-2.properties`.
1. Start air-gap upstream. The config emits only once.
1. Start the LogGenerator producer `upstream-lg-2.properties`, limit 1000.
1. The producer takes ~20 s.
1. **Graceful restart test:** during the run, send `Ctrl-C` (or SIGTERM) to
   the upstream process. Wait for it to stop. Start it again with the same
   command. The remaining logs should be delivered.
1. Stop the LogGenerator-UDP with `Ctrl-C` or `kill` (SIGTERM also triggers
   the shutdown-hook summary).

   Expected: 0 or very few duplicates, 1000 unique numbers.

1. **Hard-kill restart test:** repeat the procedure, but this time use
   `pkill -f "upstream-airgap-2.properties"` instead of `Ctrl-C` (on macOS
   where `pkill -f` is unavailable, grab the PID from the log line
   `[INFO] pid:11803` and `kill -9 11803`).
1. Restart the upstream and wait for the producer to finish.
1. Stop the LogGenerator-UDP.

   Expected: a handful of duplicates (because Kafka rewinds to the last
   committed offset for the client), the first duplicate is **not** `1`, 1000
   unique numbers, next expected 1001.

**Expected result.** (hard-kill case)

```text
Duplicate detection found: 19 duplicate (or more) values.
170 - 2
...
188 - 2
Number of unique received numbers: 1000
Next expected number: 1001
```

**What it proves.**

Kafka client offsets, driven by the configured `groupID`, allow upstream to
resume from the last known entry across restarts (graceful or hard) without
losing logs. The chain variant proves the graceful (SIGTERM) path is
dupe-free; the manual hard-kill variant proves at-least-once holds even
when the shutdown handler never fires.

---

## TC-3 — Plain-text traffic

Verify that logs can flow unencrypted across the air-gap.

* Covers: REQ-6
* Implemented in: 0.1.1-SNAPSHOT
* Runner: `./run-testcase.sh 3`

**Setup.**

* Kafka upstream topic `transfer`.
* `upstream-airgap-3.properties` sets `source=kafka`, `logLevel=DEBUG` and
  uses the default UDP transport without legacy encryption settings. The
  committed file now has `logFileName=` commented out so the Docker
  container doesn't fatal on a missing `./tmp/` dir on startup.
* `tests/env/testcases/03.env` points the downstream at
  `config/testcases/downstream-airgap-3.properties`, which binds UDP on
  `0.0.0.0` so the upstream-a container can reach it across the Docker
  bridge.

**Chain run (Docker — automated).**

LG producer → `kafka-upstream[transfer]` → upstream-airgap-3 (one
sendingThread, plain-text) → UDP → downstream-airgap-3 → `kafka-downstream[transfer]`
→ LG sink (`downstream-lg-3-docker.properties`, reads Kafka). Every event
is delivered exactly once end-to-end.

Manifest knobs in `tests/env/testcases/03.env`:

* `LG_PRODUCER_CONFIG=/airgap/config/testcases/upstream-lg-3.properties`
* `LG_SINK_CONFIG=/airgap/config/testcases/downstream-lg-3-docker.properties`
* `EXPECTED_DUPLICATES=0`
* `TC_DRAIN_SECONDS=15`

Expected chain verdict:

```text
✅ testcase 3 PASS
─── testcase 3 verdict ───
  sent      : 1000
  received  : 1000 unique
  duplicates: 0
  missing   : 0
  result    : PASS (1000/1000 received, 0 missing, 0 duplicate)
```

**Procedure (bare-metal / interactive).**

1. Start LogGenerator-UDP with `downstream-lg-3.properties`.
1. Start air-gap upstream with `upstream-airgap-3.properties`.
1. Start the LogGenerator producer with `upstream-lg-3.properties`, limit
   1000.
1. Expected: 1000 logs in one thread.
1. When log 1000 is received, stop both LogGenerators with `Ctrl-C` or
   `kill` (SIGTERM also triggers the shutdown-hook summary). The upstream
   producer terminates on its own.

**Expected result.**

The text `TEST_1` through `TEST_1000` is printed in the downstream window.

**What it proves.**

Air-gap handles plain-text traffic end-to-end, Kafka→upstream→UDP.

---

## TC-4 — Encrypted traffic to and from Kafka

Verify TLS to the Kafka brokers at both ends.

* Covers: REQ-7b, REQ-25, REQ-26, REQ-29
* Implemented in: 0.1.2-SNAPSHOT
* Runner: `./run-testcase.sh 4`

**Setup.**

* Both Kafka clusters have SSL on 9094 / 8094 (default in this environment).
* The runner automatically calls `./generate-kafka-certs.sh` (writes
  `certs/kafka/ssl/kafka-*.keystore.jks`, `kafka-trust.jks`, and the client
  certificates, keys, and passwords under `certs/tmp/`). Run it manually
  before starting Compose directly.
* The two broker clusters are signed by **different CAs** — the script's
  idempotent "keep existing" check means the shipped
  `kafka-downstream.keystore.jks` is still signed by `MyKafkaCA`
  (included in the `certs/tmp/kafka-ca.crt` CA bundle) while
  `kafka-upstream.keystore.jks` is a
  freshly regenerated keystore signed by `airgap-testenv-ca`
  (= `certs/kafka/ssl/testenv-ca.crt`). The brokers' combined
  `kafka-trust.jks` trusts both CAs, so client certs from either CA work
  on either side (and mTLS is off anyway via
  `KAFKA_SSL_CLIENT_AUTH=none`).
* The committed `*-airgap-4.properties` files reference
  `certs/tmp/kafka-ca.crt` because that matched both clusters in the
  pre-regen era. For the Docker chain run we instead use the dedicated
  `*-airgap-4-docker.properties` files which point each side at the
  correct CA for its cluster — upstream → `testenv-ca.crt`, downstream →
  `kafka-ca.crt`.

**Chain run (Docker — automated).**

LG producer writes 1000 counter events over **plaintext** to
`kafka-upstream[transfer]`. upstream-airgap-4 reads them over **SSL on
9094** and sends them via plain UDP to downstream-airgap-4, which writes
them to `kafka-downstream[transfer]` over **SSL on 9094**. LG sink reads
`kafka-downstream[transfer]` over plaintext for the counter verdict.
The SSL hops under test are therefore airgap↔Kafka at both ends.

Manifest knobs in `tests/env/testcases/04.env`:

* `UPSTREAM_A_CONFIG=/airgap/config/testcases/upstream-airgap-4-docker.properties`
  (caFile → `certs/kafka/ssl/testenv-ca.crt`).
* `DOWNSTREAM_CONFIG=/airgap/config/testcases/downstream-airgap-4-docker.properties`
  (targetIP → `0.0.0.0`, caFile → `certs/tmp/kafka-ca.crt`).
* `UPSTREAM_A_BOOTSTRAP=kafka-upstream.sitia.nu:9094,kafka-upstream.sitia.nu:8094`
  — critical, because the compose default for this env var is the
  **PLAINTEXT** 9092 ports which would silently bypass the SSL hop under
  test.
* `DOWNSTREAM_BOOTSTRAP=kafka-downstream.sitia.nu:9094,kafka-downstream.sitia.nu:8094`
  — same reason.
* `LG_PRODUCER_CONFIG` / `LG_SINK_CONFIG` reuse the plaintext configs; the
  LG hops are not what's being verified.
* `EXPECTED_DUPLICATES=0`, `TC_DRAIN_SECONDS=20` (extra slack for the TLS
  handshake and first metadata fetch).

Expected chain verdict:

```text
✅ testcase 4 PASS
─── testcase 4 verdict ───
  sent      : 1000
  received  : 1000 unique
  duplicates: 0
  missing   : 0
  result    : PASS (1000/1000 received, 0 missing, 0 duplicate)
```

If TLS misconfiguration slips in, the upstream log will carry a Kafka client
error ending in `x509: certificate signed by
unknown authority` — most commonly from a caFile that doesn't match the
specific cluster's actual CA.

**Procedure (bare-metal / interactive).**

1. **Verify topic listing over SSL** from inside a Kafka container:

   ```bash
   docker compose exec kafka-downstream bash -c '
     cat >/tmp/ssl.props <<EOF
     security.protocol=SSL
     ssl.truststore.location=/etc/kafka/secrets/kafka-trust.jks
     ssl.truststore.password=changeit
     EOF
     kafka-topics --bootstrap-server kafka-downstream:9094,kafka-downstream-2:8094 \
       --command-config /tmp/ssl.props --list
   '
   ```

   `transfer` must appear.

1. **Start a Kafka console consumer** on the downstream, reading `transfer`
   over SSL:

   ```bash
   docker compose exec kafka-downstream kafka-console-consumer \
     --bootstrap-server kafka-downstream:9094 \
     --consumer.config /tmp/ssl.props \
     --topic transfer --from-beginning
   ```

1. **Start a Kafka console producer** on the upstream, writing `transfer`
   over SSL:

   ```bash
   docker compose exec kafka-upstream kafka-console-producer \
     --bootstrap-server kafka-upstream:9094,kafka-upstream-2:8094 \
     --producer.config /tmp/ssl.props \
     --topic transfer
   ```

1. **Start air-gap downstream** via `./run-testcase.sh 4`. Expected: boots
   and listens; its startup message (and all later events) appear in the
   downstream consumer.

1. **Start air-gap upstream** (included in the runner). It should connect to
   Kafka over SSL.

1. In the console-producer window, type a line and press Enter. Expected: a
   new `>` prompt appears, and the text is echoed by the console-consumer.

1. **LogGenerator producer** (`upstream-lg-4.properties`) at eps=50,
   limit=1000. The log entries `TEST_1`, `TEST_2`, … arrive in the
   console-consumer.

1. Stop the console-consumer and restart it with output redirected to a
   file:

   ```bash
   kafka-console-consumer ... --topic transfer > result.txt
   ```

1. Run LogGenerator again (step 7). Wait for completion.

1. Stop the console-consumer. Move `result.txt` next to the LogGenerator
    offline verifier (`upstream-lg-4b.properties`) and run it:

    ```bash
    java -jar LogGenerator-1.1-7.jar -pf upstream-lg-4b.properties
    ```

    Expected: `Number of unique received numbers: 1000`.

1. **Statistics check** — the running downstream prints:

    ```text
    [INFO] STATISTICS: {"id":"Downstream_4","interval":30,"received":0,"sent":0,"time":...,"total_received":1000,"total_sent":1000}
    ```

1. The running upstream prints the matching JSON on its side.

1. Both sides log `DEBUG` entries (logLevel=DEBUG in the testcase config).

1. Stop air-gap downstream with `Ctrl-C`, start the `-4b` variant that
    overrides `logLevel=WARN`. Expected: no DEBUG/INFO lines after
    `Validating the configuration…`.

1. Same for upstream `-4b`.

**What it proves.**

TLS to a Kafka cluster works on both the upstream and downstream air-gap
sides, event counters are logged on both sides at the configured interval,
and `logLevel` is honoured.

---

## TC-5 — Configuration via environment variables

Verify that every property can be overridden by `AIRGAP_UPSTREAM_*` /
`AIRGAP_DOWNSTREAM_*` environment variables with no config file content.

* Covers: REQ-22
* Implemented in: 0.1.2-SNAPSHOT
* Runner: `./run-testcase.sh 5`

**Setup.**

* Kafka cluster(s) already up.
* The bare-metal procedure walks every required field one at a time. The
  chain-run version is a smoke-level check that reuses TC-3's plain-text
  configs and lets the pre-existing `AIRGAP_*` env-var pass-through in
  [docker-compose.yml](../env/docker-compose.yml) do the actual overriding.

**Chain run (Docker — automated smoke).**

The committed TC-3 properties files contain file-level values that would
**not** work in the Docker env (`nic=lo0`, `targetIP=127.0.0.1`,
`bootstrapServers=kafka-upstream.sitia.nu:9092,…`). The pipeline only
functions because the compose file exports a working override through
every `UPSTREAM_A_*` / `DOWNSTREAM_*` knob. If any of the overrides stop
being applied the pipeline immediately breaks (packets never cross the
Docker bridge, hostnames never resolve). A clean `1000/1000` chain
verdict is therefore a live proof that env-var overriding is wired end-
to-end.

Manifest knobs in `tests/env/testcases/05.env`:

* `UPSTREAM_A_CONFIG=/airgap/config/testcases/upstream-airgap-3.properties`
* `DOWNSTREAM_CONFIG=/airgap/config/testcases/downstream-airgap-3.properties`
* `UPSTREAM_A_NIC=eth0`, `UPSTREAM_A_TARGET_IP=downstream`,
  `UPSTREAM_A_BOOTSTRAP=kafka-upstream:9092,kafka-upstream-2:8092`,
  `DOWNSTREAM_NIC=eth0`,
  `DOWNSTREAM_BOOTSTRAP=kafka-downstream:9092,kafka-downstream-2:8092` —
  these are set explicitly even though they shadow the compose defaults,
  so the manifest documents which fields the chain is actively exercising.
* `LG_PRODUCER_CONFIG` / `LG_SINK_CONFIG` reuse TC-3's.

On startup the upstream and downstream logs should emit lines like:

```text
[INFO] Overriding nic with environment variable: AIRGAP_UPSTREAM_NIC with value: eth0
[INFO] Overriding targetIP with environment variable: AIRGAP_UPSTREAM_TARGET_IP with value: downstream
[INFO] Overriding bootstrapServers with environment variable: AIRGAP_UPSTREAM_BOOTSTRAP_SERVERS with value: kafka-upstream:9092,kafka-upstream-2:8092
```

Expected chain verdict:

```text
✅ testcase 5 PASS
─── testcase 5 verdict ───
  sent      : 1000
  received  : 1000 unique
  duplicates: 0
  missing   : 0
  result    : PASS (1000/1000 received, 0 missing, 0 duplicate)
```

For the exhaustive "every required field in turn" walkthrough, use the
bare-metal procedure below — that version is inherently interactive and
is left as-is.

**Procedure (bare-metal / interactive).**

The original testfall walks through the required env vars one at a time,
observing a `[FATAL] Missing required configuration: ...` message for each
missing field until all required values are present. The Docker env already
supplies the complete set via `.env` — this testcase is best done
interactively by overriding each `AIRGAP_UPSTREAM_*` / `AIRGAP_DOWNSTREAM_*`
one at a time:

1. `AIRGAP_UPSTREAM_ID=Testcase_5` → fails with "Missing required
   configuration: nic".
1. Add `AIRGAP_UPSTREAM_NIC=eth0` → fails with "Missing: targetIP".
1. Add `AIRGAP_UPSTREAM_SOURCE=kafka` → fails with "Missing: targetIP"
   (unchanged — SOURCE alone does not satisfy it).
1. Add `AIRGAP_UPSTREAM_TARGET_IP=downstream` → fails with "Missing:
   bootstrapServers".
1. Add `AIRGAP_UPSTREAM_BOOTSTRAP_SERVERS=kafka-upstream:9092,kafka-upstream-2:8092`
   → fails with "Missing: topic".
1. Add `AIRGAP_UPSTREAM_TOPIC=transfer` → fails with "Missing: groupID".
1. Add `AIRGAP_UPSTREAM_GROUP_ID=test` → now the configuration validates and
   upstream boots.
1. Optional: `AIRGAP_UPSTREAM_TARGET_PORT=1234`.
1. To switch Kafka to TLS (reusing the dual listener from this env):

    ```bash
    export AIRGAP_UPSTREAM_CA_FILE=/airgap/certs/kafka/ssl/testenv-ca.crt
    export AIRGAP_UPSTREAM_BOOTSTRAP_SERVERS=kafka-upstream:9094,kafka-upstream-2:8094
    ```

11–17. Repeat the equivalent "Missing required" walk for downstream with
    `AIRGAP_DOWNSTREAM_*` (`ID`, `NIC`, `TARGET_IP`, `TARGET=kafka`,
    `BOOTSTRAP_SERVERS`, `TOPIC`, `TARGET_PORT=1234`). After each addition,
    boot the binary and look at the next complaint until the config is
    complete.

1. Start a Kafka console consumer on the downstream, verify traffic flows.
19–21. Add TLS to downstream the same way (`CA_FILE`, `BOOTSTRAP_SERVERS` on
    port 9094).
1. Override the log destination:
    `AIRGAP_DOWNSTREAM_LOG_FILE_NAME=/tmp/airgap-downstream.log` and confirm
    the file appears with the config dump.
1. `AIRGAP_DOWNSTREAM_LOG_LEVEL=WARN` suppresses DEBUG/INFO after
    "Validating the configuration…".
1. `Ctrl-C` to stop. In the Kafka console consumer, the shutdown message
    `Upstream Testcase_5 terminating by signal…` appears.

**Expected result.**

Every `AIRGAP_*` env var overrides the corresponding property and is logged
on startup:
`[INFO] Overriding <key> with environment variable: AIRGAP_UPSTREAM_<KEY> with value: <value>`.

**What it proves.**

Both upstream and downstream can be fully configured from environment
variables with no properties file.

---

## TC-6 — Legacy UDP encryption (retired)

This testcase is retired because the unauthenticated UDP encryption mechanism
it exercised has been removed. The batch runner skips TC-6 with an explicit
retirement reason; do not use its old configurations as deployment examples.
For current UDP encryption and sender authentication, run
[TC-60](#tc-60--authenticated-udp-sender-authentication) and configure
`udpAuthEnabled` as described in
[UDP sender authentication](../../docs/UDP-Sender-Authentication.md).

The Kafka TLS portions of the old test remain covered by TC-4. TCP/TLS and
Kafka TLS configuration are unchanged.

The chain run can't visually verify "payload is not plaintext on the
wire" — that's what the bare-metal tcpdump step below is for. A `PASS`
verdict in the chain proves end-to-end delivery with encryption + TLS
turned on; the bare-metal confirmation remains the authoritative "and
the bytes really are opaque on UDP:1234" check.

**Procedure (bare-metal / interactive).**

1. **Console consumer on the downstream**, `transfer`, over SSL.

1. **Air-gap downstream.** On boot it emits
   `2026-10-10T14:46:52+02:00 Downstream_6 Downstream Downstream_6 starting UDP server on port 1234`
   which the console-consumer must see.

1. **tcpdump.** `tcpdump -Ai any port 1234`. Prints `listening on any…`.

1. **Air-gap upstream.** Boot log must include `[INFO]   encryption: true`.
   Final subscription lines look like:

   ```text
   consumer/broker/2 added subscription to transfer/0
   consumer/broker/2 added subscription to transfer/3
   ...
   ```

   In the console consumer: `Upstream_6 starting up…`. A short burst of
   encrypted packets for the key exchange follows in tcpdump.

1. **Console producer on the upstream.** Open the producer against `transfer`
   over SSL.

1. Type `AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA` + Enter.

1. Verify in terminal 5 the exact string `AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA`
   appears in the downstream topic.

1. Verify in tcpdump the string does **not** appear in plain text (packets
   on port 1234 look like ciphertext). On loopback both directions show in
   tcpdump — the plaintext version from the Kafka side will still appear
   there; the UDP packet between upstream and downstream is what must be
   encrypted.

**What it proves.**

Payload encryption between upstream and downstream hides the content from a
passive observer on the diode link while the receiver still delivers the
plain text to Kafka.

---

## TC-7 — Large log entries (fragmentation / defragmentation)

Verify that payloads bigger than MTU are fragmented by upstream, reassembled
by downstream, and delivered to Kafka intact.

* Covers: REQ-19
* Implemented in: 0.1.2-SNAPSHOT
* Runner: `./run-testcase.sh 7`

**Setup.**

* `Upload.go` + `Download.go` ship under
  [tests/env/bin/](../env/bin/) along with their own `go.mod` / `go.sum`
  (depends on `github.com/segmentio/kafka-go`). They produce / consume
  arbitrary binary files to / from a single Kafka topic.
* Both Kafka clusters have PLAINTEXT on 9092/8092 (default).
* `upstream-airgap-7.properties` fixes `payloadSize=1400`,
  `downstream-airgap-7-docker.properties` fixes `mtu=1500` and binds UDP
  on `0.0.0.0` (the generic `downstream-airgap-7.properties` keeps the
  `127.0.0.1` listen address for bare-metal use).

**Chain run (Docker — automated byte-exact round-trip).**

A one-shot `tc7-binary-test` service (profile `tc7-binary-test`,
image `golang:1.24-alpine`) runs
[tc7-upload-download-test.sh](../env/bin/tc7-upload-download-test.sh) on
start. The script:

1. `go build Upload.go` and `go build Download.go` from a writable copy of
   `/tc` (the volume is RO).
2. Generates `/work/testfile.bin` of `FILE_BYTES=204800` random bytes
   (`dd if=/dev/urandom`) and records its md5.
3. Loops `upload /work/testfile.bin kafka-upstream:9092 transfer`
   `NUM_MESSAGES=10` times.
4. Spawns `download /work/received kafka-downstream:9092 transfer` in the
   background and polls `/work/received/` until all 10 files are present
   (or `TIMEOUT_SECONDS=120` elapses).
5. `md5sum` compares every downloaded file against the original.
6. Emits LG-compatible summary lines so the runner's existing verdict
   parser sees `received: N unique` / `duplicates: 0` / `next-exp: N+1`.
7. Exits 0 only when every file is byte-exact.

Each 200 KB file fragments into ≈ `200000 / 1400 ≈ 150` UDP packets at
`payloadSize=1400`; **~1500 fragments cross the diode per chain run**.
Losing any single fragment kills one md5 compare.

Manifest knobs in `tests/env/testcases/07.env`:

* `AUTO_EXIT_PROFILE=tc7-binary-test` and `AUTO_EXIT_SERVICE=tc7-binary-test`
  — tell [run-testcase.sh](../env/run-testcase.sh) to orchestrate on this
  one-shot container instead of the LG producer/sink pair.
* `TC7_EXPECTED_COUNT=10`, `TC7_FILE_BYTES=204800`,
  `TC7_TIMEOUT_SECONDS=120`.

Expected chain verdict:

```text
✅ testcase 7 PASS
─── testcase 7 verdict ───
  sent      : 10
  received  : 10 unique
  duplicates: 0
  missing   : 0
  result    : PASS (10/10 received, 0 missing, 0 duplicate)
```

If a byte flips or a fragment drops, the driver prints
`[tc7] byte-mismatch: /work/received/N size=X md5=…` and the verdict
flips to FAIL with `missing>0`.

Note on startup noise: `upstream-a` now declares
`depends_on: downstream (required: false)` so you won't see the
`[FATAL] lookup downstream: no such host` cascade that used to appear
before `downstream`'s DNS entry was registered. If it reappears something
has genuinely gone wrong.

**Procedure (bare-metal / interactive).**

1. Verify PLAINTEXT reachability:

   ```bash
   nc -vz kafka-upstream.sitia.nu 9092
   ```

1. **Baseline — upload a binary to Kafka and read it back without the
   air-gap in the middle:**

   ```bash
   cd tests/env/bin
   go run Upload.go /bin/ls kafka-upstream.sitia.nu:9092 transfer
   ```

   Expected: `Sent file /bin/ls (202760 bytes) to Kafka`.

1. Read back:

   ```bash
   go run Download.go ./tmp/ kafka-upstream.sitia.nu:9092 transfer
   ```

   Interrupt once the first file is saved.

1. Compare:

   ```bash
   diff /bin/ls ./tmp/1
   md5sum /bin/ls ./tmp/1
   ```

   Expected: identical.

1. **Now with the air-gap in the middle.** Start downstream and upstream
   (`./run-testcase.sh 7`).

1. Point `Download.go` at the downstream Kafka:

   ```bash
   go run Download.go ./tmp/ kafka-downstream.sitia.nu:9092 transfer
   ```

   It will save one file per message. Startup messages produce small files;
   ignore those.

1. Upload again to the upstream Kafka:

   ```bash
   go run Upload.go /bin/ls kafka-upstream.sitia.nu:9092 transfer
   ```

   Expected: `Sent file /bin/ls (202760 bytes) to Kafka`. In the Download
   window the largest file is ~200 KB and the numbered output of
   `Download.go` records which message index it was.

1. Verify `./tmp/<idx>` is ~200 KB.

1. Compare with the original:

   ```bash
   diff ./tmp/<idx> /bin/ls
   md5sum ./tmp/<idx> /bin/ls
   ```

1. For the brave:

    ```bash
    chmod +x ./tmp/<idx>
    ./tmp/<idx>
    ```

    must produce the same output as `ls`.

**What it proves.**

Payloads significantly larger than the UDP MTU survive the fragmentation and
reassembly logic — including as byte-exact binaries.

---

## TC-8 — logrotate / SIGHUP

Verify that upstream and downstream can swap log files on SIGHUP without
being stopped.

* Covers: REQ-13, REQ-18, REQ-23
* Implemented in: 0.1.2-SNAPSHOT
* Runner: `./run-testcase.sh 8`

**Setup.**

Because `go run` consumes SIGHUP itself, the binaries must be used. Build
them first (bare-metal only — in Docker the compose stack calls the
pre-built binary directly via [entrypoint.sh](../env/entrypoint.sh)):

```bash
make all
```

The chain-run configs are the dedicated `-docker` variants:

* [config/testcases/upstream-airgap-8-docker.properties](../../config/testcases/upstream-airgap-8-docker.properties)
  — `logFileName=/tmp/upstream.log` (writable inside the container; the
  bare-metal file uses `./tmp/upstream.log` which has no backing directory
  in the airgap image).
* [config/testcases/downstream-airgap-8-docker.properties](../../config/testcases/downstream-airgap-8-docker.properties)
  — `logFileName=/tmp/downstream.log` plus `targetIP=0.0.0.0`.

**Systemd reload / logrotate (Linux host).**

The packaged upstream and downstream templates include
`ExecReload=/bin/kill -HUP $MAINPID`. After installing updated units, refresh
systemd's unit definitions, then reload the running instances:

```bash
sudo systemctl daemon-reload
sudo systemctl reload airgap-upstream@tcp.service
sudo systemctl reload airgap-downstream@tcp.service
sudo systemctl reload airgap-downstream@udp.service
```

Use the actual instance names deployed on the host. For custom templates
such as `stream-downstream@.service`, add a template-wide drop-in using
`sudo systemctl edit stream-downstream@.service`:

```ini
[Service]
ExecReload=
ExecReload=/bin/kill -HUP $MAINPID
```

Run `sudo systemctl daemon-reload` afterward. Apply the same drop-in to a
custom upstream template if needed.

A logrotate rule for downstream-owned logs can use:

```text
/var/log/airgap/*.log {
    create 0640 airgap airgap
    sharedscripts
    postrotate
        /usr/bin/systemctl reload stream-downstream@tcp.service stream-downstream@udp.service
    endscript
}
```

Include only instances expected to be running and use their actual unit
names; use `airgap-downstream@...` for the packaged templates. The command
does not start inactive services and does not suppress reload failures.
Keep the log directory mode at `0750`; set the `create` owner and group to the
identity used by the service.

To verify on a systemd host, record each instance's `MainPID`, rotate its
configured log file, then issue `systemctl reload`. Confirm that the PID
remains unchanged, the application reopens the original log path, and new
log records go to that file rather than the rotated file. Check the
application's reload-completion/error logs as well: systemctl success means
the signal was sent, not that asynchronous log/TLS reload has completed.
SIGHUP also invokes TLS reload where configured; it does not reload arbitrary
application settings.

**Docker systemd reload check.**

After the direct-SIGHUP checks, TC-8 invokes
[verify-tc8-systemd.sh](../env/verify-tc8-systemd.sh) to test actual
`systemctl reload` in a separate Rocky Linux 9 container running systemd as
PID 1. It uses the repository's packaged upstream/downstream unit templates,
an unprivileged `airgap` service account, and local TCP random-to-command
traffic with one-second statistics.

For each service, the test renames its log, runs `systemctl reload`, and
requires within 30 seconds a new log containing `SIGHUP handling completed`.
It checks `SIGHUP received` in the rotated log, an unchanged nonzero
`MainPID`, and an active service. Over a further three-second window, the
new log must grow and the rotated log must not grow.

This test requires privileged Docker containers and a writable cgroup mount;
run only on a trusted test host. It uses a private cgroup namespace and a
separate Compose project, and removes its container, network, and image on
completion. It does not invoke the host's systemd or reload host services.
TLS property-change checks remain in the TLS testcases; this test verifies
systemd signal delivery and log reopening only.

Run the systemd check alone after building the Linux binaries:

```bash
bash tests/env/verify-tc8-systemd.sh
```

As with the main Docker environment, set `AIRGAP_BIN_DIR` to the matching
Linux binary directory for the container architecture when needed.

**Chain run (Docker — automated SIGHUP log rotation).**

1. Compose starts `upstream-a`, `downstream`, and the one-shot
   `tc8-settle-timer` (busybox) alongside the Kafka brokers.
2. `tc8-settle-timer` sleeps `TC8_SETTLE_SECONDS=6` so both airgap
   processes have time to open their `/tmp/*.log` files, then emits the
   LG-compatible completion lines and exits.
3. The runner detects the one-shot's exit via the standard auto-exit
   plumbing, drains for 2 s, then invokes
   `VERIFY_SCRIPT=verify-tc8.sh`.
4. [verify-tc8.sh](../env/verify-tc8.sh) is a host-side bash driver.
   For each service in {`upstream-a`, `downstream`} it:
   1. `docker exec` to confirm the configured log file exists.
   2. `docker exec` to `mv` it out of the way (`.log` → `-1.log`).
   3. `docker kill --signal=HUP <container>` — compose's PID 1 is the
      Go binary itself (the entrypoint uses `exec`), so the SIGHUP
      handler fires directly.
   4. Poll (up to 10 s) for the new file at the original path AND for
      `SIGHUP handling completed` to appear in it — the SIGHUP goroutine
      prints "SIGHUP received…" and "Reopening logs for logrotate…" to
      the *old* (renamed) file, then opens the new file and prints
      "SIGHUP handling completed" to it.
   5. `docker exec grep` confirms both markers are where they should be:
      `SIGHUP received` in the rotated file,
      `SIGHUP handling completed` in the fresh file. Any missing marker
      fails verification and dumps the last 10 lines of the offending
      file for diagnosis.
5. verify-tc8.sh exits non-zero if either rotation failed, which the
   runner surfaces as `❌ testcase 8 FAIL`.

Manifest knobs in [testcases/08.env](../env/testcases/08.env):

* `AUTO_EXIT_PROFILE=tc8-settle-timer`,
  `AUTO_EXIT_SERVICE=tc8-settle-timer`
* `TC8_SETTLE_SECONDS=6`
* `VERIFY_SCRIPT=verify-tc8.sh`
* `EXPECTED_DUPLICATES=0`, `TC_DRAIN_SECONDS=2`

Expected chain verdict:

```text
✅ testcase 8 PASS
─── testcase 8 verdict ───
  sent      : 2
  received  : 2 unique
  duplicates: 0
  missing   : 0
  result    : PASS (2/2 received, 0 missing, 0 duplicate)
─── verify-script: /.../tests/env/verify-tc8.sh ───
verify-tc8: ─── upstream-a:/tmp/upstream.log ───
verify-tc8: upstream-a:/tmp/upstream.log: initial size NNN bytes
verify-tc8: upstream-a:/tmp/upstream.log: sending SIGHUP to airgap-testenv-upstream-a-1
verify-tc8: upstream-a:/tmp/upstream.log: new file appeared after 0s
verify-tc8: upstream-a:/tmp/upstream.log: PASS
verify-tc8: ─── downstream:/tmp/downstream.log ───
verify-tc8: downstream:/tmp/downstream.log: PASS
verify-tc8: ─── summary: 2 ok, 0 failed ───
─── verify-script: PASS ───
```

The "sent/received = 2" verdict comes from the settle-timer's emitted
marker lines; the real test is the verify-script block beneath it. A
settle-timer PASS without a verify-script PASS still gets flipped to
FAIL by the runner.

**Procedure (bare-metal / interactive).**

1. **Start downstream** from the binary:

   ```bash
   target/<arch>/downstream config/testcases/downstream-airgap-8.properties
   ```

   Last line: `[INFO] Configuring log to: ./tmp/downstream.log`.

1. Rename the file:

   ```bash
   mv ./tmp/downstream.log ./tmp/downstream-1.log
   ```

1. Find downstream's PID (logged at the top of the log file as
   `[INFO] pid:40933`) and send SIGHUP:

   ```bash
   kill -HUP <pid>
   ```

   Expected: a fresh `./tmp/downstream.log` is created with
   `[INFO] SIGHUP handling completed`, and the old `./tmp/downstream-1.log`
   ends with `[INFO] SIGHUP received: reopening logs with name
   ./tmp/downstream.log and reloading TLS certificates` followed by
   `[INFO] Reopening logs for logrotate. New name: ./tmp/downstream.log`.

1. Start upstream from the binary:

   ```bash
   target/<arch>/upstream config/testcases/upstream-airgap-8.properties
   ```

   `tmp/upstream.log` opens with
   `[INFO]   logFileName: ./tmp/upstream.log`.

1. Rename:

   ```bash
   mv ./tmp/upstream.log ./tmp/upstream-1.log
   ```

1. Grab upstream's PID (also logged) and `kill -HUP <pid>`.

   Expected: `./tmp/upstream.log` is recreated with `SIGHUP handling
   completed`; old file ends with `SIGHUP received: reopening logs with
   name …` + `Reopening logs for logrotate. New name: …`.

**What it proves.**

Both binaries, run outside a wrapper that would eat SIGHUP, honour SIGHUP
by closing and reopening their configured log file so `logrotate` can rotate
them cleanly.

---

## TC-9 — Deduplication

Verify that logs sent multiple times to downstream are only delivered to the
clean topic once, and that gap detection works dynamically.

* Covers: REQ-4
* Implemented in: 0.1.3-SNAPSHOT
* Runner: `./run-testcase.sh 9`

**Setup.**

* `topic-init-downstream` has created `dedup` and `gaps` on the downstream
  cluster.
* `tests/env/testcases/09.env` enables the `dedup` profile and selects
  `dedup-9.env`.
* `config/testcases/downstream-airgap-9.properties` binds UDP on
  `0.0.0.0` (previously `127.0.0.1`, which silently dropped packets from
  `upstream-a` across the Docker bridge).
* `config/testcases/upstream-airgap-9.properties` carries the gap-creation
  filter `deliverFilter=1,2,3,4,6,7,8,9,11,12,13,14` (deliver 4 of every
  5 — multiples of 5 are the on-purpose gaps);
  `upstream-airgap-9b.properties` is the no-filter variant used by
  phase 2 with a fresh `groupID=test2`.

**Chain run (Docker — two-phase automated).**

Phase 1 (counter mismatch): LG producer sends 100 counter events at
`eps=100` to `kafka-upstream[transfer]`. upstream-a (groupID=test, with
the deliverFilter) sends only ~80 through UDP — multiples of 5 are
dropped on purpose. Downstream writes them to
`kafka-downstream[transfer]`; the Kafka Streams dedup app forwards them
to the clean `dedup` topic and tracks the 20 gaps.

Phase 2 (gap-fill): after the LG producer exits, the runner reads
`UPSTREAM_A_PHASE2_CONFIG=/airgap/config/testcases/upstream-airgap-9b.properties`
and runs:

```bash
docker compose up -d --force-recreate --no-deps upstream-a
```

Compose sends SIGTERM to the running upstream (graceful shutdown
commits the current offsets), then starts a fresh container with
`AIRGAP_CONFIG=…/upstream-airgap-9b.properties`. The new groupID
`test2` is a new consumer group, so the consumer starts from offset 0 and
re-reads **every** event. Dedup discards the ~80 it has already seen
and lets the previously-dropped multiples of 5 through, filling the
gaps. LG sink reads `kafka-downstream[dedup]` and sees all 100 unique
with no duplicates (the dedup app absorbs the second pass).

Manifest knobs in `tests/env/testcases/09.env`:

* `UPSTREAM_A_CONFIG=/airgap/config/testcases/upstream-airgap-9.properties`
  (deliverFilter active).
* `UPSTREAM_A_PHASE2_CONFIG=/airgap/config/testcases/upstream-airgap-9b.properties`
  (triggers the phase-2 force-recreate).
* `PHASE2_DRAIN_SECONDS=45` so the gap-fill events have time to flow all
  the way to the sink.
* `DEDUP_ENV_FILE=../../config/testcases/dedup-9.env`
  (activates the `dedup` profile and gives the dedup app its env vars).
* `LG_PRODUCER_CONFIG=/airgap/config/testcases/upstream-lg-9.properties`
  (bumped to `limit=100 eps=100`, matching this test case's "generate
  100 logs" step).
* `LG_SINK_CONFIG=/airgap/config/testcases/downstream-lg-9.properties`.
* `LG_STARTUP_DELAY=15` — defensive. Dedup needs 10–15 s to finish
  REBALANCING → RUNNING across all 15 partitions before the first
  event lands; TC-9 happens to usually clear this race by chance
  (smaller workload) but the identical pattern caused flakes in
  TC-10, so the same safety is applied here. See
  [lg-entrypoint.sh](../env/lg-entrypoint.sh) for the actual sleep
  implementation.

Expected chain verdict:

```text
✅ testcase 9 PASS
─── testcase 9 verdict ───
  sent      : 100
  received  : 100 unique
  duplicates: 0
  missing   : 0
  result    : PASS (100/100 received, 0 missing, 0 duplicate)
```

**Docker restart-safety check.**

After the chain verdict, TC-9 invokes
[verify-tc9-dedup-restart.sh](../env/verify-tc9-dedup-restart.sh) to prove
that a `FAIL_FAST=true` dedup instance survives the sequence that broke the
product smoketest after an upgrade: Kafka is restarted under a running dedup,
and dedup itself is then restarted. It uses its own Compose project and its
own stack,
[docker-compose.tc9-dedup-restart.yml](../env/docker-compose.tc9-dedup-restart.yml)
(single-node KRaft Kafka, topic-init, one dedup with `restart: "no"` so that
any self-termination is immediately visible), and does not touch the main
TC-9 environment. The dedup service runs as `linux/amd64`, matching the
platform-specific production JAR even when Docker itself runs on ARM64.

The test asserts, in order:

1. Dedup reaches `RUNNING` on a cold start.
1. `group.instance.id` is set from `INSTANCE_ID` (static membership, so a
   restart does not wait out the old group member's session timeout).
1. With Kafka stopped, dedup logs degraded connectivity instead of exiting.
1. Dedup is still running after the full outage window.
1. When Kafka returns, dedup logs restored connectivity.
1. The container's `StartedAt` is unchanged — it recovered in-process and was
   never restarted.
1. After an explicit `compose restart dedup`, dedup reaches `RUNNING` again,
   even though startup takes far longer than `FAIL_FAST_STARTUP_TIMEOUT_MS`.
1. Dedup is still running after a settle window, i.e. no restart loop.
1. No fail-fast termination markers appear anywhere in the logs.

Run the restart check alone after building the fat JAR with `make build-java`
(a stale JAR makes the test observe old behaviour):

```bash
bash tests/env/verify-tc9-dedup-restart.sh
```

Tunables, all optional: `TC9_RESTART_OUTAGE_SECONDS` (20),
`TC9_RESTART_RUNNING_TIMEOUT` (240), `TC9_RESTART_RESTORE_TIMEOUT` (120),
`TC9_RESTART_DEGRADED_TIMEOUT` (120), `TC9_RESTART_SETTLE_SECONDS` (20) and
`TC9_RESTART_INSTANCE_ID` (`dedup-1`). The stack is removed on completion.

Expected output:

```text
TC-9 dedup initial startup, expected reaches RUNNING within 240s, reached RUNNING
TC-9 dedup static membership, expected group.instance.id=dedup-1 from INSTANCE_ID, configured
TC-9 dedup outage reporting, expected logs degraded Kafka connectivity within 120s, reported
TC-9 dedup during 20s Kafka outage, expected process keeps running, still running
TC-9 dedup recovery after outage, expected logs restored Kafka connectivity within 120s, recovered
TC-9 dedup process continuity, expected same process across the outage, never restarted
TC-9 dedup restart, expected reaches RUNNING again within 240s, reached RUNNING
TC-9 dedup restart loop, expected still running 20s after restart, stable
TC-9 dedup fail-fast terminations, expected none logged, none found
─── TC-9 dedup restart safety: PASS ───
```

**Procedure (bare-metal / interactive).**

1. Verify PLAINTEXT reachability.
1. Clear any leftover data on the upstream `transfer` topic (short-retention
   trick above).
1. Confirm the downstream topic `dedup` exists (topic-init did this).
1. Start LogGenerator-cmd against the downstream `dedup`
   (`downstream-lg-9.properties`). Expected: `Subscribed to topic dedup`.
1. **Start dedup**:

   ```bash
   export $(grep -v '^#' config/testcases/dedup-9.env | xargs)
   java -Dlog4j.configurationFile=./config/log4j2.xml \
        -jar ./java-streams/target/air-gap-deduplication-fat-*.jar
   ```

1. Start air-gap downstream (`downstream-airgap-9.properties`). The
   `[INFO] Downstream_9 starting UDP server on port 1234` message should
   reach the LogGenerator-cmd.
1. Start air-gap upstream with `upstream-airgap-9.properties`. This config
   has `deliverFilter=1,2,3,4,6,7,8,9,11,12,13,14` so **every log whose
   counter is a multiple of 5 is dropped** — creating gaps on purpose.
1. **Start JConsole** (`jconsole`), connect to the dedup process
   (choose "Insecure connection" when the TLS prompt appears).
1. Open MBeans → `nu.sitia.airgap`. If there is a `GapDetector` folder from
   an earlier run, click `purge…` on every topic under *Operations* and
   confirm *Attributes* are now empty.
1. Open a gap-topic reader:

    ```bash
    ./target/<arch>/gaps config/testcases/downstream-airgap-9.properties --topic gaps
    ```

1. **Generate 100 logs**:

    ```bash
    java -jar LogGenerator-1.1-7.jar -pf upstream-lg-9.properties -l 100 --eps 100
    ```

1. Verify the LogGenerator-cmd shows ~100 entries like:

    ```text
    [transfer_4_13749: TEST_92]
    [transfer_3_13764: TEST_96]
    ...
    ```

1. In JConsole → GapDetectors → Attributes → *Refresh*: gaps present in
    every partition (indices divisible by 5).

1. Wait ≥ 2× `GAP_EMIT_INTERVAL_SEC`. The gap topic reader shows the same
    gaps that JConsole does.

1. **Fill the gaps.** Stop the upstream (`Ctrl-C` / SIGTERM — either
   triggers the same graceful offset commit). No errors expected.

1. Restart the upstream with the no-filter variant and a fresh `groupID` so
    Kafka replays everything:

    ```bash
    target/<arch>/upstream config/testcases/upstream-airgap-9b.properties
    ```

1. Refresh *GapDetectors / Attributes* in JConsole. Expected: no gaps.

1. Wait 2× `GAP_EMIT_INTERVAL_SEC`. The gap topic reader shows the
    diminishing-missing sequence:

    ```text
    transfer/0 [0..999]: 3 missing  first: 5, 10, 15
    ...
    transfer/* Total: 11 missing
    ...
    transfer/* Total: 0 missing
    ```

1. Stop the LogGenerator-cmd. Expected:

    ```text
    Duplicate detection found: 0 duplicate (or more) values.
    Number of unique received numbers: 100
    Next expected number: 101
    ```

**What it proves.**

Duplicates are filtered out and gaps can be created and removed dynamically
during a run.

---

## TC-10 — systemd service lifecycle

Verify that upstream, downstream and dedup can all run as systemd services,
with memory bounds applied.

* Covers: REQ-8, REQ-13, REQ-17
* Implemented in: 0.1.3-SNAPSHOT
* Runner: `./run-testcase.sh 10` (exercises the config/dedup path end-
  to-end; the actual systemd aspects — unit files, memory bounds,
  service dependencies — need the RPM installed on the host and stay
  manual)

**Setup.**

Build the binaries plus the dedup jar:

```bash
make all
```

The chain-run variant uses dedicated `-docker` configs on the
`transfer2 / dedup2 / gaps2` topic family (same family the systemd
procedure uses):

* [config/testcases/upstream-airgap-10-docker.properties](../../config/testcases/upstream-airgap-10-docker.properties)
  — reads `transfer2`, `groupID=test`, carries the
  `deliverFilter=1,2,3,4,6,7,8,9,11,12,13,14` that drops multiples of 5.
* [config/testcases/upstream-airgap-10b-docker.properties](../../config/testcases/upstream-airgap-10b-docker.properties)
  — phase 2: same topic, fresh `groupID=test2`, no filter.
* [config/testcases/downstream-airgap-10-docker.properties](../../config/testcases/downstream-airgap-10-docker.properties)
  — `targetIP=0.0.0.0`, `internalTopic=airgap-logs` (as the stock file).
* [config/testcases/dedup-10.env](../../config/testcases/dedup-10.env)
  — `RAW_TOPICS=transfer2`, `CLEAN_TOPIC=dedup2`, `GAP_TOPIC=gaps2`,
  dedicated `STATE_DIR_CONFIG=/tmp/dedup_state_10/`.
* [config/testcases/upstream-lg-10-docker.properties](../../config/testcases/upstream-lg-10-docker.properties)
  — same shape as the bare-metal `upstream-lg-10.properties` but with
  `limit=100 eps=100` instead of `limit=1000 eps=200`. The 10× smaller
  burst keeps TC-10 inside the UDP buffer envelope that TC-9 is already
  proven to clear.
* The upstream `-docker` configs both carry `eps=50` which engages the
  Go upstream's `TokenBucket` on the sending thread. This is the
  critical throttle: upstream has no built-in rate limit, so during
  **phase 2** (where all 100 events are already staged in
  `kafka-upstream[transfer2]` and a fresh-group upstream drains them
  from offset 0 as fast as the fetch loop yields) it would otherwise
  dump 100 UDP packets into the socket at line rate and occasionally
  lose one. `eps=50` spaces them 20 ms apart, well inside the kernel
  UDP receive buffer's headroom. Without it, chain runs on busy
  Docker Desktop hosts intermittently reported `missing: 1` with a
  different missing event ID each time (surfaced by the runner's
  `missing-ids:` line, see "Automated chain runner" above).

**Chain run (Docker — two-phase, dedup end-to-end; systemd not exercised).**

Same two-phase shape as TC-9 but on the `transfer2 / dedup2 / gaps2`
family:

1. LG producer writes 100 counter events to `kafka-upstream[transfer2]`
   at `eps=100` (same scale as the TC-9 chain run — see the note on
   `upstream-lg-10-docker.properties` above for why).
2. upstream-10 (`groupID=test`, with the deliverFilter) sends ~80
   events through UDP → downstream → `kafka-downstream[transfer2]`.
3. The dedup app consumes `transfer2`, forwards to `dedup2` and
   records the ~20 gaps on `gaps2`.
4. When the LG producer exits, the runner reads
   `UPSTREAM_A_PHASE2_CONFIG=…/upstream-airgap-10b-docker.properties`
   and runs `docker compose up -d --force-recreate --no-deps upstream-a`
   (SIGTERM → fresh container with `groupID=test2`). The new group starts
   phase 2 at offset 0, replays all 100 events; dedup discards the
   ~80 duplicates and emits only the previously-missing ~20.
5. LG sink reads `kafka-downstream[dedup2]` and sees 100 unique with
   0 duplicates.

Manifest knobs in [testcases/10.env](../env/testcases/10.env):

* `TC_PROFILES="dedup"`.
* `UPSTREAM_A_CONFIG`, `UPSTREAM_A_PHASE2_CONFIG`,
  `PHASE2_SETTLE_SECONDS=10`, `PHASE2_DRAIN_SECONDS=45`.
* `DEDUP_ENV_FILE=../../config/testcases/dedup-10.env`.
* `LG_PRODUCER_CONFIG=/airgap/config/testcases/upstream-lg-10-docker.properties`
  (`topic=transfer2`, `eps=100`, `limit=100`).
* `LG_SINK_CONFIG=/airgap/config/testcases/downstream-lg-10.properties`
  (`topic=dedup2`).
* `LG_STARTUP_DELAY=15` — critical. The two upstream `-docker.properties`
  configs apply an `eps=50` TokenBucket throttle on UDP output, but
  that alone isn't enough: a fresh dedup consumer group needs
  10–15 s to finish REBALANCING → RUNNING across all 15 downstream
  partitions, and without this delay LG can finish all 100 writes to
  `kafka-upstream[transfer2]` in ~1 s and race dedup's EOS-v2 state-
  store initialisation. The symptom was an intermittent 1-event loss
  with a different counter missing each run (TEST_18, 31, 34, 57,
  …). The delay lives in [lg-entrypoint.sh](../env/lg-entrypoint.sh);
  the lg-producer compose service also now has a
  `depends_on: dedup (required: false)` so the LG container doesn't
  even start until dedup's container is `Started`.

Expected chain verdict:

```text
✅ testcase 10 PASS
─── testcase 10 verdict ───
  sent      : 100
  received  : 100 unique
  duplicates: 0
  missing   : 0
  result    : PASS (100/100 received, 0 missing, 0 duplicate)
```

The systemd verification remains in the bare-metal procedure below —
nothing about `systemctl status`, memory bounds, or
`/var/log/airgap/*/stdout.log` is observable from the chain.

**Procedure (bare-metal / interactive).**

Steps 1–20 cover **downstream and upstream**, 21–34 cover **dedup**. See
`packaging/systemd/airgap-{upstream,downstream,dedup}@.service` for the
templates referenced below.

**Downstream half:**

1. Both Kafka clusters started.
1. Create upstream topic `transfer2` (5 partitions, replication 1).
1. Create downstream topic `gaps2` (5 partitions, replication 1).
1. On the downstream host, write
   `/etc/systemd/system/downstream.service` from the shipped template.
   Change the user from root; the service requires a dedicated `airgap`
   user.
1. `sudo mkdir /var/log/airgap/downstream` and set the right owner.
1. Copy the `downstream` binary into `/opt/airgap/downstream/bin/`.
1. Make sure `downstream.service` has
   `Environment="AIRGAP_DOWNSTREAM_INTERNAL_TOPIC=airgap-internal"` so status
   messages hit the right topic.
1. `sudo systemctl start downstream`.
1. `systemctl status downstream -l` — must show `Active: active (running)`.
   Troubleshoot via `/var/log/airgap/downstream/stdout.log`.
1. Verify with a Kafka console consumer against `airgap-internal` on the
    downstream Kafka that `Downstream_10 starting UDP …` appears.

**Upstream half:**

1. Write `/etc/systemd/system/upstream.service` from the template.
1. Create `/var/log/airgap/upstream`.
1. Copy the `upstream` binary into `/opt/airgap/upstream/bin/`.
1. Edit `upstream.service`:

    ```text
    Environment="AIRGAP_UPSTREAM_ID=Upstream_10"
    ...
    Environment="AIRGAP_UPSTREAM_DELIVER_FILTER=1,2,3,4,6,7,8,9,11,12,13,14"
    ```

1. `systemctl daemon-reload && sudo systemctl start upstream`.
1. `systemctl status upstream -l`.
1. Verify `Upstream_10 starting UDP …` on `airgap-internal`.

**Dedup instances:**

1. Write `/etc/systemd/system/dedup@.service` from the template.
1. Write two env files: `/opt/airgap/dedup/dedup-1.env` and `dedup-2.env`,
    with **distinct `STATE_DIR_CONFIG` paths and distinct `APPLICATION_ID`
    values** — otherwise Kafka reassigns previously-handled topics.
1. `sudo systemctl daemon-reload && sudo systemctl start dedup@1 dedup@2`.
1. `systemctl status dedup@1 dedup@2` and tail
    `/var/log/airgap/dedup/stdout-1.log` for exceptions.
1. `sudo systemctl enable dedup@1 dedup@2`.

**End-to-end:**

1. Start LogGenerator-cmd on `dedup2` (`downstream-lg-10.properties`).
1. Start a console consumer on `transfer2`.
1. Generate 100 logs with `upstream-lg-10.properties` (eps=100).
1. The downstream LogGenerator receives ~100 logs. If dedup state is
    stale, delete `dedup-gap-app-gap-tracker-store-changelog` and restart
    `dedup@2 dedup@1`.
1. Verify the `gaps2` topic contains gaps for all partitions:

    ```bash
    ./target/<arch>/gaps config/testcases/downstream-airgap-10.properties --topic gaps2
    ```

1. **Fill the gaps** by rotating the upstream `groupID` (edit
    `upstream.service` to `AIRGAP_UPSTREAM_GROUP_ID=test2`, comment out the
    `DELIVER_FILTER`, optionally rename
    `AIRGAP_UPSTREAM_ID=Upstream_10b`).
1. `systemctl daemon-reload && sudo systemctl restart upstream`.
1. Wait ≥ 2× `GAP_EMIT_INTERVAL_SEC`; use Jolokia for live-updating gap
    counts:

    ```bash
    curl http://localhost:8778/jolokia/read/nu.sitia.airgap:partition=3,type=GapDetectors/transfer2_3_gaps
    ```

    (second instance exposes port 8779).

1. Expected: `transfer2/* Total: 0 missing`.

1. Stop the LogGenerator-cmd.

**Expected result.**

```text
Duplicate detection found: 0 duplicate (or more) values.
Number of unique received numbers: 100
Next expected number: 101
```

**What it proves.**

All three services run under systemd, memory bounds apply, duplicates are
filtered and gaps are repaired dynamically during live operation.

---

## TC-11 — Redundancy (two chains, one dedup)

Verify that two upstream/downstream chains against the same upstream topic
produce a single combined topic downstream containing every event exactly
once.

* Covers: REQ-24
* Implemented in: 0.1.4-SNAPSHOT
* Runner: `./run-testcase.sh 11` (auto-adds profiles `dual` + `dedup`)

**Setup.**

* Both Kafka clusters up (one upstream, one downstream; TC-11 uses one
  cluster per side).
* `topic-init-downstream` creates `transfer-11a` and `transfer-11b` (15
  partitions, 12 h retention).
* `tests/env/testcases/11.env` activates `TC_PROFILES="dual dedup"`,
  selects both `upstream-airgap-11a.properties` and
  `upstream-airgap-11b.properties`, the
  `downstream-airgap-11a.properties` config (with `topicTranslations`
  mapping `transfer` → `transfer-11a`), and `dedup-11a.env`.

**Chain run (Docker — automated).**

LG producer sends 1000 counter events at `eps=200` to
`kafka-upstream[transfer]`. Both `upstream-a` and `upstream-b` run as
redundant chains (different `groupID` so each consumes every event),
and each sends UDP to the same `downstream` which writes to
`kafka-downstream[transfer-11a]`. The Kafka Streams dedup app
(`RAW_TOPICS=transfer-11a`) collapses the duplicates into the clean
`dedup` topic, and the LG sink
(`downstream-lg-11.properties`, reads `kafka-downstream[dedup]`) counts
exactly 1000 unique events with 0 duplicates.

Manifest knobs in `tests/env/testcases/11.env`:

* `TC_PROFILES="dual dedup"`.
* `UPSTREAM_A_CONFIG`, `UPSTREAM_B_CONFIG` → the two 11-side configs.
* `DOWNSTREAM_CONFIG=/airgap/config/testcases/downstream-airgap-11a.properties`.
* `DEDUP_ENV_FILE=../../config/testcases/dedup-11a.env`.
* `LG_PRODUCER_CONFIG=/airgap/config/testcases/upstream-lg-11.properties`
  (`limit=1000`, `eps=200`).
* `LG_SINK_CONFIG=/airgap/config/testcases/downstream-lg-11.properties`.

Expected chain verdict:

```text
✅ testcase 11 PASS
─── testcase 11 verdict ───
  sent      : 1000
  received  : 1000 unique
  duplicates: 0
  missing   : 0
  result    : PASS (1000/1000 received, 0 missing, 0 duplicate)
```

The chain variant doesn't exercise the "stop one chain mid-run" step
from the bare-metal procedure below — that step requires an interactive
stop/restart (worth keeping on-paper to validate the redundancy claim).
What the chain *does* prove is that two independent upstream consumers
feeding the same downstream+dedup don't produce any clean-topic
duplicates in steady state.

**Procedure (bare-metal / interactive).**

1. Both Kafka clusters started.
1. Clear the upstream `transfer` topic (or `docker compose down -v`).
1. (Already done by topic-init.) Create `transfer-11a` and `transfer-11b` on
   the downstream, 5 partitions each on bare metal — the Docker env creates
   them with 15.
1. Stop any downstream systemd service that would clash. In Docker,
   `./run-testcase.sh 11` only runs the compose stack.
1. **Start two downstream instances** manually (bare metal) — in Docker you
   get one `downstream` service; the two topic-translations are handled by
   the dedup via `RAW_TOPICS=transfer-11a,transfer-11b`.
1. Open a console-consumer on `airgap-internal` to see startup messages.
1. **Start the two upstreams** (`upstream-a` and `upstream-b`). Expected:
   `Upstream_11a starting up` and `Upstream_11b starting up` appear in the
   `airgap-internal` consumer.
1. **Start the dedup** with `dedup-11a.env` (and optionally `dedup-11b.env`
   on bare metal; in Docker a single dedup consumes
   `RAW_TOPICS=transfer-11a,transfer-11b`).
1. Start a LogGenerator-cmd on the downstream `dedup`
   (`downstream-lg-11.properties`).
1. **Generate 1000 logs**:

    ```bash
    java -jar LogGenerator-1.1-7.jar -pf upstream-lg-11.properties -l 1000 --eps 1000
    ```

1. Stop the LogGenerator-cmd (SIGINT or SIGTERM — the newer jar's shutdown
   hook catches both). Expected:

    ```text
    Duplicate detection found: 0 duplicate (or more) values.
    Number of unique received numbers: 1000
    Next expected number: 1001
    ```

1. Restart the LogGenerator-cmd for the next round.
1. **Stop one downstream chain** (one of the two in the original testfall;
    in Docker this means stopping `upstream-a` or `upstream-b`).
1. Generate another 1000 logs.
1. Stop the LogGenerator-cmd. Expected: same clean 1000, 0 duplicates.
1. Restart the LogGenerator-cmd.
1. **Stop the other chain** (restart the one you stopped before).
1. Generate another 1000 logs.
1. Stop the LogGenerator-cmd. Same clean result.

**What it proves.**

Logs can be sent over multiple redundant channels and still be delivered
exactly once, even when one of the redundant chains is temporarily down.

---

## TC-12 — Load sharing

Verify that two upstream/downstream chains that split a single topic
produce a single downstream topic containing every event.

* Covers: REQ-24
* Implemented in: 0.1.4-SNAPSHOT
* Runner: `./run-testcase.sh 12`

**Setup.**

Same as TC-11 but with `upstream-airgap-12a/b.properties` which split the
load so each chain handles ~half the events, and
`downstream-airgap-12a/b.properties` + `dedup-12a/b.env` which translate
and dedup both halves.

The chain run uses the dedicated `-docker.properties` variants with
the same filter split as the bare-metal procedure. The 50/50 split
delivers 100% only because of the `posMod` fix in
[src/filter/filter.go](../../src/filter/filter.go) — see "Chain run"
below for the backstory.

**Chain run (Docker — 50/50 load split, dedup confirms zero overlap).**

The committed `upstream-airgap-12a.properties` carries
`deliverFilter=1,3,5` and 12b has `=2,4,6`, intended to split Kafka
offsets so each chain delivers only half. Pre-posMod-fix, the Go
filter implementation computed `pos = ((0-1) % 2) + 1 = 0` for
offset 0 of every partition (Go's signed modulo returns `-1`), and
`0` isn't in either filter's group — so neither chain delivered
offset 0, costing one event per upstream Kafka partition (5/100 for
5 partitions). The fix is in
[`posMod`](../../src/filter/filter.go) which always returns a
non-negative result; see [filter_test.go](../../src/filter/filter_test.go)
for regression coverage. After the fix, offset 0 maps to `pos=2` and
is delivered by the even chain.

The chain variant uses the filter split:

* [upstream-airgap-12a-docker.properties](../../config/testcases/upstream-airgap-12a-docker.properties)
  carries `deliverFilter=1,3,5` → forwards offsets where `pos=1`
  (odd offsets 1,3,5,…; offset 0 goes to the other chain).
* [upstream-airgap-12b-docker.properties](../../config/testcases/upstream-airgap-12b-docker.properties)
  carries `deliverFilter=2,4,6` → forwards offsets where `pos=2`
  (even offsets 0,2,4,… including 0).
* Both carry the `eps=50` UDP TokenBucket throttle AND
  `logStatistics=5` so each app periodically emits a `STATISTICS: {…}`
  JSON line at INFO (consumed by `verify-tc12.sh` to confirm the
  per-chain forwarded count).
* Both target the same downstream (port 1234). The committed
  `upstream-airgap-12b.properties` aims at `targetPort=1235` for a
  *second* downstream instance — the Docker rig has only one.
* [downstream-airgap-12-docker.properties](../../config/testcases/downstream-airgap-12-docker.properties)
  binds UDP on `0.0.0.0`, translates `transfer` → `transfer-12a`.
* [dedup-12-docker.env](../../config/testcases/dedup-12-docker.env)
  consumes `RAW_TOPICS=transfer-12a` (just the one topic — the
  bare-metal procedure uses `transfer-12a,transfer-12b` because it
  runs two downstreams), has its own `STATE_DIR_CONFIG=/tmp/dedup_state_12/`.
* [upstream-lg-12-docker.properties](../../config/testcases/upstream-lg-12-docker.properties)
  writes 100 counter events to `kafka-upstream[transfer]` at
  `eps=100` (same scale as TC-9/TC-10 chain runs).

Expected flow: each chain reads all 100 Kafka records but forwards
only half (disjoint by `deliverFilter`) → 50 UDP packets from
chain-a + 50 UDP packets from chain-b → 100 records on
`transfer-12a` → dedup emits 100 unique records to the `dedup`
topic (zero duplicates because the two halves don't overlap) →
lg-sink reads 100 unique.

Manifest knobs in [testcases/12.env](../env/testcases/12.env):

* `TC_PROFILES="dual dedup"`.
* `UPSTREAM_A_CONFIG`, `UPSTREAM_B_CONFIG`, `DOWNSTREAM_CONFIG`,
  `DEDUP_ENV_FILE` → the `-docker` variants.
* `LG_PRODUCER_CONFIG`, `LG_SINK_CONFIG`, `EXPECTED_DUPLICATES=0`.
* `LG_STARTUP_DELAY=15` — same dedup REBALANCING grace period as
  TC-9/TC-10.
* `VERIFY_SCRIPT=verify-tc12.sh`, `TC12_LG_LIMIT=100`,
  `TC12_DOWNSTREAM_TOPIC=transfer-12a` — triggers the load-share
  verifier after the counter verdict.

Expected chain verdict:

```text
✅ testcase 12 PASS
─── testcase 12 verdict ───
  sent      : 100
  received  : 100 unique
  duplicates: 0
  missing   : 0
  result    : PASS (100/100 received, 0 missing, 0 duplicate)

─── verify-script: /.../tests/env/verify-tc12.sh ───
─── verify-tc12: 50/50 load share across both chains? ───
verify-tc12: ── per-chain forwarded count (STATISTICS JSON) ──
verify-tc12: upstream-a: total_sent=50, total_unfiltered=50 (ideal ≈50)
verify-tc12: upstream-b: total_sent=50, total_unfiltered=50 (ideal ≈50)
verify-tc12: ── kafka-downstream[transfer-12a] record count ──
verify-tc12: transfer-12a has 100 record(s) total
verify-tc12: transfer-12a: 100/100 (100% of LG_LIMIT) → within 50/50-split tolerance
verify-tc12: ─── PASS: both chains delivered a disjoint ~half of the 100 events to transfer-12a, dedup merged to 100 unique ───
─── verify-script: PASS ───
```

The counter verdict alone proves the dedup pipeline produced 100
unique records. The `verify-tc12.sh` block proves the load was
*actually split 50/50* and the two halves were disjoint:

* **Per-chain forwarded count** — each upstream emits a
  `STATISTICS: {…"total_sent":NN…}` JSON line at INFO every 5 s
  (enabled by `logStatistics=5` in the `-docker` upstream configs).
  The verifier reads the last such line from `/tmp/upstream.log`
  inside each container, extracts `total_sent`, and requires each
  chain to be inside `[0.4, 0.6] × LG_LIMIT` (40–60 for LG_LIMIT=100).
  This is the direct, app-reported measurement — no broker state
  guessing.
* **Downstream record count** — `kafka-downstream[transfer-12a]`
  must hold ≈ `LG_LIMIT` records (NOT 2×). Any value near 200 would
  mean a chain forwarded the full stream (filter misconfigured); any
  value near 50 would mean only one chain delivered. The verifier
  requires the count inside `[0.8, 1.2] × LG_LIMIT`.

What the chain-run demonstrates is "two upstreams, one dedup → each
event forwarded by exactly one chain, zero duplicates in the clean
topic". It does *not* reproduce the manual procedure's **chain-down**
step (stop one upstream, verify the remaining chain fills the gap
through dedup replay) — that still lives in the bare-metal procedure
below.

**Procedure (bare-metal / interactive).**

Steps 1–11 mirror TC-11 (set up clusters, verify topics, start the two
chains, dedup, LogGenerator-cmd on `dedup`, generate 100 logs at eps=1000).

Expected after step 12: 0 duplicates, 100 unique logs, next expected 101.

**Chain-down test (steps 13–19):**

1. Restart LogGenerator-cmd.
1. Stop one upstream (`Upstream_12a terminating by signal`).
1. Generate another 100 logs.
1. Stop the LogGenerator-cmd. Expected: a bunch of gaps (~50 missing),
    **0 duplicates**. Example:

    ```text
    Gaps found: 23.
    4-5
    8-9
    ...
    Duplicate detection found: 0 duplicate (or more) values.
    Number of unique received numbers: 50
    Next expected number: 99
    ```

1. Restart LogGenerator-cmd.
1. Restart the stopped upstream; logs start flowing to the downstream
    again.
1. Stop LogGenerator-cmd. Expected: fills the gaps from step 16 so the
    combined received count across step 16 + step 19 is 100.

20–26. Mirror of 13–19 with the **other** upstream stopped and restarted.

**What it proves.**

Load can be split between multiple diodes, deduped on arrival, and delivered
exactly once — and dropping any single chain only loses the events that
chain was handling.

---

## TC-13 — Dedup monitoring

Verify that dedup logs received, sent, and missing-event counters at a
configurable interval.

* Covers: REQ-27, REQ-28
* Implemented in: 0.1.5-SNAPSHOT
* Runner: `./run-testcase.sh 13`

**Setup.**

* Dedup running against `transfer` (via downstream translation to `dedup`).
* `dedup-13.env` sets a short `GAP_EMIT_INTERVAL_SEC`.

**Chain run (Docker).**

The chain variant produces exactly the pipeline the manual procedure
observes, and then asserts dedup's monitoring output machine-readably
instead of eyeballing the console.

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-13-docker.properties](../../config/testcases/upstream-airgap-13-docker.properties)
  — targets `kafka-downstream.sitia.nu:1234`, reads `transfer` from
  `kafka-upstream`, `groupID=13`, carries `deliverFilter=2,4,6` so only
  Kafka offsets where `pos=2` get forwarded (even offsets 0,2,4,… — the
  posMod-fix from TC-12 is what makes offset 0 land on this chain
  rather than disappearing). `eps=50` TokenBucket throttle on UDP out.
* [downstream-airgap-13-docker.properties](../../config/testcases/downstream-airgap-13-docker.properties)
  — binds UDP on `0.0.0.0`, no topic translation (`transfer` stays
  `transfer` on the downstream cluster).
* [dedup-13-docker.env](../../config/testcases/dedup-13-docker.env)
  — `RAW_TOPICS=transfer`, `CLEAN_TOPIC=dedup`, `GAP_TOPIC=gaps`,
  dedicated `STATE_DIR_CONFIG=/tmp/dedup_state_13/`, and critically
  **`GAP_EMIT_INTERVAL_SEC=5`** (vs. the committed 60 — a 60 s
  interval would never fire inside the ~30 s chain run).
* [upstream-lg-13-docker.properties](../../config/testcases/upstream-lg-13-docker.properties)
  — writes 100 counter events at `eps=100` to `kafka-upstream[transfer]`.
* [downstream-lg-13.properties](../../config/testcases/downstream-lg-13.properties)
  — reused as-is from the bare-metal procedure; already consumes
  `kafka-downstream.sitia.nu:9092[dedup]`.

Flow: LG writes 100 → upstream filter forwards 50 → downstream writes
50 to `kafka-downstream[transfer]` → dedup emits 50 to `dedup` and
`[MISSING-REPORT]` lines to the dedup container's stdout every 5 s →
LG sink reads `dedup`, sees 50 unique with 50 missing.

Manifest knobs in [testcases/13.env](../env/testcases/13.env):

* `TC_PROFILES="dedup"`.
* `UPSTREAM_A_CONFIG`, `DOWNSTREAM_CONFIG`, `DEDUP_ENV_FILE` → the
  `-docker` variants.
* `LG_PRODUCER_CONFIG`, `LG_SINK_CONFIG`, `LG_STARTUP_DELAY=15`
  (same dedup REBALANCING grace period as TC-9/10/12).
* `EXPECTED_MISSING=40-60` — the chain intentionally drops half the
  stream so dedup has gaps to report. Without this knob the runner
  would FAIL the verdict on the ~50 missing counters. The range form
  absorbs Kafka's uneven sticky-partitioner distribution — the exact
  observed missing count lands anywhere in a narrow window around 50.
  **This is the whole point of TC-13**: observing REQ-28 ("number of
  missing log entries must be logged") requires missing entries to
  exist.
* `EXPECTED_DUPLICATES=0`.
* `TC_DRAIN_SECONDS=20` — give the final 5 s MISSING-REPORT cycle a
  chance to be emitted before teardown.
* `VERIFY_SCRIPT=verify-tc13.sh`, `TC13_EXPECTED_INTERVAL=5`,
  `TC13_MIN_REPORTS=2`.

The [verify-tc13.sh](../env/verify-tc13.sh) hook greps the dedup
container's `docker logs` for `[MISSING-REPORT]` JSON lines and
asserts:

1. At least `TC13_MIN_REPORTS` lines appeared (periodic emit works,
   not just a one-shot).
2. Each line carries the REQ-27 counters (`total_received`,
   `delta_received`, `total_emitted`, `delta_emitted`) and the REQ-28
   counters (`total_missing`, `delta_missing`).
3. The last emit cycle shows all three totals (received / emitted /
   missing) are > 0 across the 15 partition lines — proves the
   counters tracked the real stream, not that they stayed at zero
   because nothing flowed through.
4. The `MISSING_REPORT_INTERVAL_SEC=N` the dedup app logged at
   startup matches `TC13_EXPECTED_INTERVAL` (REQ-27 / REQ-28
   "configurable interval" — the env var really does reach the app).

Expected chain verdict:

```text
✅ testcase 13 PASS
─── testcase 13 verdict ───
  sent      : 100
  received  : 50 unique
  duplicates: 0
  missing   : 50
  result    : PASS (50/100 received, 50 missing as expected, 0 duplicate)

─── verify-script: /.../tests/env/verify-tc13.sh ───
─── verify-tc13: dedup periodic MISSING-REPORT counters ───
verify-tc13: dedup emitted 42 [MISSING-REPORT] line(s) (min required: 2)
verify-tc13: all required counter fields present (total_received delta_received total_emitted delta_emitted total_missing delta_missing)
verify-tc13: last-cycle totals: received=50, emitted=50, missing=50
verify-tc13: dedup startup reported MISSING_REPORT_INTERVAL_SEC=5 (expected: 5)
verify-tc13: ─── PASS: dedup emitted 42 MISSING-REPORT lines at 5 s interval with non-zero received/emitted/missing counters ───
─── verify-script: PASS ───
```

**Procedure (bare-metal / interactive).**

1–7. Standard TC-9-style ramp-up: clear upstream topic, create downstream
`dedup`, start LogGenerator-cmd on `dedup`, start dedup
(`dedup-13.env`), start downstream (`downstream-airgap-13.properties`),
start upstream (`upstream-airgap-13.properties` with filter that drops
counters ending in 5 or 0).

1. Open JConsole against the dedup, verify no gaps initially.

1. Open the gap-topic reader:

   ```bash
   ./target/<arch>/gaps config/testcases/downstream-airgap-9.properties --topic gaps
   ```

1. **Check the dedup console** — a `MISSING-REPORT` line per partition at
    the configured interval:

    ```text
    [MISSING-REPORT] [{"report_time":1759323144995,"partition":2,"total_missing":0,
      "delta_missing":0,"total_received":0,"delta_received":0,
      "total_emitted":0,"delta_emitted":0}]
    ```

1. Generate 100 logs:

    ```bash
    java -jar LogGenerator-1.1-7.jar -pf upstream-lg-13.properties -l 100 --eps 100
    ```

1. The LogGenerator-cmd receives ~50 logs.

1. Wait ≤ `GAP_EMIT_INTERVAL_SEC`. Dedup emits new MISSING-REPORT lines:

    ```text
    [MISSING-REPORT] [{"report_time":...,"partition":3,"total_missing":13,
      "delta_missing":13,"total_received":14,"delta_received":14,
      "total_emitted":14,"delta_emitted":14}]
    ```

    Across partitions `total_received ~ 50`, `total_emitted ≥ total_received`
    (startup / key-exchange messages count on emitted, not received).

**What it proves.**

Received, sent and missing counters are logged by dedup at a configurable
interval, both as absolute totals and as deltas between intervals.

---

## TC-14 — Resend from exported gap file

Verify that gaps can be exported with the `create` tool and that `resend`
replays them through upstream to fill those gaps.

* Covers: REQ-3b, REQ-3d, REQ-40
* Implemented in: 0.1.5-SNAPSHOT
* Runner: `./run-testcase.sh 14` (adds `dedup`)

**Setup.**

Same as TC-13 but with `-14` property variants, including
`create-14.properties` and `resend-14.properties`.

**Chain run (Docker).**

The chain variant automates the manual procedure's create→resend steps
using a new runner hook — `POST_DRAIN_SCRIPT` — that runs AFTER the LG
producer finishes and the pipeline drains, but BEFORE the sink's final
summary is captured. That ordering matters: it means the sink's FINAL
verdict reflects the POST-resend (gap-filled) state, not the mid-run
gappy state.

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-14-docker.properties](../../config/testcases/upstream-airgap-14-docker.properties)
  — `deliverFilter=2,4,6` (same technique as TC-13) intentionally
  forwards only half the stream so dedup accumulates real gaps for
  `create` to export. `eps=50` UDP throttle, same as TC-9/10/12/13.
* [downstream-airgap-14-docker.properties](../../config/testcases/downstream-airgap-14-docker.properties)
  — no topic translation (mirrors TC-13's docker downstream).
* [dedup-14-docker.env](../../config/testcases/dedup-14-docker.env)
  — fixes two bugs in the committed `dedup-14.env` that only matter in
  Docker: `STATE_DIR_CONFIG` was a copy-paste leftover pointing at
  TC-13's state dir (fixed to `/tmp/dedup_state_14/`), and
  `GAP_EMIT_INTERVAL_SEC`/`MISSING_REPORT_INTERVAL_SEC` are dropped to
  5 s (from the committed 60 s) so `gaps` gets populated and
  `verify-tc14.sh` can observe multiple report cycles inside the
  chain's ~45 s runtime.
* [upstream-lg-14-docker.properties](../../config/testcases/upstream-lg-14-docker.properties)
  — `limit=100 eps=100` (TC-9/10/12/13 Docker scale) instead of the
  bare-metal procedure's `1000@1000`.
* `create-14.properties` / `resend-14.properties` / `downstream-lg-14.properties`
  are reused as-is — their `nic`/`targetIP`/`bootstrapServers` values
  are placeholders overridden by the `create`/`resend` compose
  services' `environment:` block regardless of what's in the file (see
  [docker-compose.yml](../env/docker-compose.yml)'s `create`/`resend`
  service definitions).

[tests/env/tc14-resend.sh](../env/tc14-resend.sh) is the
`POST_DRAIN_SCRIPT` body. It:

1. Runs `docker compose --profile create run --rm create create
   --resendFileName=/airgap/tmp/resend-14-all.json --limit=all` to
   export every current gap from `kafka-downstream[gaps]`.
   **Note the repeated `create`** after `--rm create` — `docker
   compose run SERVICE [COMMAND...]` replaces the compose-file
   `command:` entirely once any token follows SERVICE, and
   [entrypoint.sh](../env/entrypoint.sh)'s first argument must stay
   `create` (its role selector, used to pick the binary). A bare
   `-- --resendFileName=...` (as earlier drafts of this doc showed)
   makes `--` itself the override command, and the entrypoint fails
   looking for a `/airgap/bin/--` binary.
2. Confirms the bundle file is non-empty and has at least one
   partition's gap data (fails loudly if the deliverFilter didn't
   actually drop anything).
3. Runs `docker compose --profile resend run --rm resend resend
   --resendFileName=/airgap/tmp/resend-14-all.json --eps=50` to replay
   every gapped offset — reading the original payload from
   `kafka-upstream[transfer]` and re-sending it via UDP to the
   `downstream` container with the ORIGINAL `topic_partition_offset`
   id intact, so dedup recognizes it as a GAP_FILL, not a new event.
4. Sleeps `TC14_PROPAGATION_WAIT` (20 s) for the resent events to flow
   through downstream → kafka-downstream[transfer] → dedup → `dedup`
   topic → the (still-running) lg-sink.

This also required a real bug fix: [entrypoint.sh](../env/entrypoint.sh)
previously only forwarded `$1` (the role) to the binary and silently
dropped any further CLI args — `exec "${BIN}" "${CFG}"` with no `"$@"`.
That meant `--resendFileName=...`/`--limit=all` overrides could never
reach `create`/`resend` through Docker at all, even via the manual
procedure's documented commands. Fixed to `shift` past the role and
`exec "${BIN}" "${CFG}" "$@"`.

Manifest knobs in [testcases/14.env](../env/testcases/14.env):

* `TC_PROFILES="dedup"`.
* `UPSTREAM_A_CONFIG`, `DOWNSTREAM_CONFIG`, `DEDUP_ENV_FILE` → the
  `-docker` variants; `CREATE_CONFIG`, `RESEND_CONFIG` → reused
  bare-metal files.
* `LG_PRODUCER_CONFIG`, `LG_SINK_CONFIG`, `LG_STARTUP_DELAY=15`
  (dedup REBALANCING grace period, same as TC-9/10/12/13).
* `TC_DRAIN_SECONDS=15` — gives dedup 2-3 `GAP_EMIT_INTERVAL_SEC`
  cycles to populate `gaps` with the COMPLETE picture before `create`
  runs (not a partial mid-stream snapshot).
* `POST_DRAIN_SCRIPT=tc14-resend.sh`, `TC14_BUNDLE_FILE`,
  `TC14_PROPAGATION_WAIT=20`, `TC14_RESEND_EPS=50`.
* `EXPECTED_DUPLICATES=0`, `EXPECTED_MISSING=0-5` — see below for why
  a strict 0 isn't achievable.
* `VERIFY_SCRIPT=verify-tc14.sh`, `TC14_PARTITION_COUNT=15`.

**Why `EXPECTED_MISSING=0-5` and not `0`.** Windowed gap detection
needs a LATER same-parity offset to "close" a window and confirm a gap
exists. If `deliverFilter=2,4,6` drops the very LAST offset(s) of a
partition's finite stream — and nothing newer ever arrives, because
the LG burst has ended — there's no way for dedup (or `create`'s
export) to know that offset was ever "missing" vs. "not sent yet".
Those tail events are invisible to the create/resend mechanism itself,
not merely slow to resend. With 100 events round-robined across 5
partitions this costs at most a handful at the very end of the run;
observed 0-3 in practice across repeated runs. A real resend failure
looks nothing like this (missing stays ~45-50, matching the undelivered
half), so the narrow range doesn't mask an actual regression.

[verify-tc14.sh](../env/verify-tc14.sh) proves the gap-fill actually
happened — not just that the final numbers happen to look right:

1. At least one `[MISSING-REPORT]` line shows a **negative**
   `delta_missing` — direct evidence a gap closed during this run
   (the manual procedure's step 17 describes the same signal).
2. The LAST emit cycle (one line per partition) sums to
   `total_missing == 0` across every partition — dedup's own gap
   tracker agrees nothing it ever confirmed as missing is still open.

Expected chain verdict:

```text
✅ testcase 14 PASS
─── testcase 14 verdict ───
  sent      : 100
  received  : 97 unique
  duplicates: 0
  missing   : 3
  missing-ids: 87
  result    : PASS (97/100 received, 3 missing (0..5 as expected), 0 duplicate)

─── verify-script: verify-tc14.sh ───
─── verify-tc14: did create+resend actually close dedup's gaps? ───
verify-tc14: dedup emitted 210 [MISSING-REPORT] line(s) total
verify-tc14: observed 6 report(s) with negative delta_missing (gap closing)
verify-tc14: last-cycle totals: received=97, missing=0
verify-tc14: ─── PASS: dedup observed 6 gap-closing report(s); final total_missing=0 across all partitions ───
─── verify-script: PASS ───
```

**Procedure (bare-metal / interactive).**

Steps 1–7: standard ramp-up (see TC-9/TC-13).

1. Dedup is emitting `MISSING-REPORT` with zeros.
1. Generate 1000 logs:

   ```bash
   java -jar LogGenerator-1.1-7.jar -pf upstream-lg-14.properties -l 1000 --eps 1000
   ```

1. LogGenerator-cmd receives ~500 logs.
1. Wait and verify MISSING-REPORT shows totals around 500 received, ~500
    missing.
1. The gap-topic reader output looks like:

    ```text
    transfer/0 [0..99]: 48 missing  first: 3, 5, 7, 9, 11, ...
    transfer/0 [100..199]: 42 missing  first: 101, 103, 105, 107, 109, ...
    ...
    ```

1. **Create a resend bundle from the oldest gaps:**

    ```bash
    docker compose --profile create run --rm create create \
      --resendFileName=/airgap/tmp/resend-first.json
    ```

    (The trailing `create` after `--rm create` repeats the service name
    as the container's override command — `docker compose run SERVICE
    [COMMAND...]` replaces the compose-file `command:` entirely once any
    token follows SERVICE, and the entrypoint's first argument must stay
    `create`, its role selector. A bare `-- --resendFileName=...` makes
    `--` itself the override command and the entrypoint fails looking
    for a `/airgap/bin/--` binary.)

    File contents:

    ```json
    {
      "type": "first",
      "results": [
        {"gaps":[[3]],"partition":1,"topic":"transfer","window_max":999,"window_min":0},
        ...
      ]
    }
    ```

1. **Create a resend bundle covering every gap** (`--limit=all`):

    ```bash
    docker compose --profile create run --rm create create \
      --resendFileName=/airgap/tmp/resend-all.json --limit=all
    ```

1. **Replay** on the upstream side:

    ```bash
    docker compose --profile resend run --rm resend resend \
      --resendFileName=/airgap/tmp/resend-all.json
    ```

    ~500 events are resent:

    ```text
    [INFO] STATISTICS: {"id":"Resend","interval":0,"received":510,"sent":45,...}
    [INFO] Resend process finished. Exiting...
    ```

1. In the dedup console, MISSING-REPORT now shows **negative**
    `delta_missing` as the gaps close:

    ```text
    [MISSING-REPORT] [{"partition":0,"total_missing":0,"delta_missing":-8,
      "total_received":17,"delta_received":8,...}]
    ```

1. Gap reader: `transfer/* Total: 0 missing`.

18–23. **Repeat with time windows.** Generate another 1000 logs, run
`create` again, then test the `--from`/`--to` filters:

* `--from=2030-10-01T10:10:10.000Z` → no events sent (future).
* `--from=2020-10-01T10:10:10.000Z` → every gap fills.
* `--to=2020-10-01T10:10:10.000Z` → nothing (before everything).
* `--to=2030-10-01T10:10:10.000Z` → fills everything.

If gaps linger, retry with `--eps=500`.

**What it proves.**

Gaps can be exported from downstream, imported in upstream for retransmission,
and filled using either a flat bundle or time-windowed selection via `--from`
and `--to`.

---

## TC-15 — Payload compression

Verify that payloads are compressed when they exceed a configurable threshold.
This testcase checks compression only; it does not test encryption.

* Covers: REQ-30
* Implemented in: 0.1.5-SNAPSHOT
* Runner: `./run-testcase.sh 15`

**Setup.**

Dedup is not needed; the test focuses on wire format. The upstream fixture sets
`compressWhenLengthExceeds=100`.

**Chain run (Docker — real tcpdump capture, automated).**

The chain variant captures UDP traffic on the downstream container and checks
both what is visible on the wire and the decompressed content in Kafka. It runs
two phases:

| Phase | Message length | Expected wire content | Expected Kafka content |
| --- | --- | --- | --- |
| A | short (<100 B) | plaintext visible (below threshold, not compressed) | plaintext |
| B | long (>100 B) | plaintext absent (gzip-compressed) | plaintext (decompressed) |

The former encrypted Phase C was retired with legacy UDP encryption. This is
not a plaintext substitute for an encryption test. Authenticated UDP encryption
is covered by [TC-60](#tc-60--authenticated-udp-sender-authentication).

`tc15-compression-test.sh` is the `POST_DRAIN_SCRIPT` body. The manifest's
`LG_PRODUCER_CONFIG` is only a quick auto-exit anchor; the hook runs fresh
short- and long-message producers and checks each capture plus the contents of
`kafka-downstream[transfer]`. The wire test requires `tcpdump` in the downstream
container. The matching `-docker` fixtures are under
[config/testcases/](../../config/testcases); no encryption keys or settings are
used by TC-15.

A quirk worth knowing: because no `LG_SINK_CONFIG` is set (Kafka content is
checked directly with `kafka-console-consumer` instead), `run-testcase.sh`'s
generic sink-log parser falls back to treating the LG producer's own
"Number of unique received numbers" line as the sink summary. The real pass/fail
signal is the post-drain hook's output and exit code, not that generic verdict.

**Procedure (bare-metal / interactive).**

1. Start a consumer on downstream `transfer` and start the UDP downstream.
2. Start the upstream with `compressWhenLengthExceeds=100` and capture UDP
   traffic with `tcpdump -Ai any port 1234`.
3. Send short messages and verify they remain visible on the wire.
4. Send long messages and verify their plaintext is absent from the capture,
   while the downstream Kafka consumer receives the original message.
5. For encrypted UDP behavior, run TC-60 instead; the retired legacy-encryption
   phase is not performed.

**What it proves.**

Compression is applied to payloads above the configured length. The receiver
decompresses before writing to Kafka. TC-15 does not claim that compression
provides encryption or sender authentication.

---

## TC-16 — Performance / throughput

Measure sustained EPS and loss on the chosen host.

* Covers: REQ-11
* Runner: `./run-testcase.sh 16` (one Linux machine), or `TC-16-DS` /
  `TC-16-US` (two Linux machines).
* Current staged procedure: [TC-16 guide](../env/TC-16.md), including separate
  instructions for each machine, static ARP/routes and timing interpretation.

**Chain-enabled staged benchmark.** Both `./run-testcases.sh 16` and ranges
such as `./run-testcases.sh 1-` execute the dedicated single-machine flow.
Pass/fail checks delivery; throughput is measured without an arbitrary EPS
threshold. Docker Desktop measurements are not representative of native Linux
physical-network performance. Batch mode resets only TC-16 containers and Kafka
volumes before starting and removes them after success or failure, preserving
diagnostic files. Direct runs retain their stacks and require explicit resets.

Running it directly uses the same dedicated one-machine staged setup. `TC-16-DS`
starts only downstream Kafka and the UDP receiver initially. `TC-16-US`
pre-fills upstream Kafka using LogGenerator and starts the sender only after
generation finishes. DS measures raw backlog completion, stops the receiver,
starts and measures dedup, stops dedup, then verifies every sequence ID using
LogGenerator 1.1-9+ with `--from-beginning true`. Missing/duplicate events fail
the delivery check; throughput has no fixed pass threshold. Timing is sampled,
not an exact first-packet timestamp. See the guide above.
Timed-out Kafka group-offset polls are logged and retried within the existing
`TC16_TIMEOUT` phase budget. A timed-out poll does not count as a progress
sample, and an expired phase still fails without verified completion.

**Legacy standalone baseline / manual tuning reference.**

The historical commands below are for individual native binaries, not the
staged Compose runner. For current reproducible performance tests use the
[TC-16 guide](../env/TC-16.md).

**Setup.**

* Dedicated performance configs: `config/upstream-perf.properties` and
  `config/downstream-perf.properties`.
* Ideally run with sufficient hardware for upstream, downstream, dedup and
  Kafka.

**Procedure.**

**Baseline (loopback only, no Kafka):**

1. Start downstream `target/downstream config/downstream-perf.properties`.

   ```text
   [INFO] UDP listener starting on 0.0.0.0:1234 with 10 workers (MTU=1500)
   ```

1. Start upstream `target/upstream config/upstream-perf.properties`.

1. After ~10 s, stop downstream then upstream with `Ctrl-C`. Expected
   output:

   ```text
   [INFO] NullAdapter flush: 65311 messages total
   [INFO] Processed 65311 messages in 1m9.003s (946.49 EPS)
   ```

   On an OSX desktop ~900 EPS; Fedora i7 consumer ~375 000; server
   hardware higher.

**Full chain:**

1. Make sure dedup, upstream, downstream are stopped. Reset Kafka from a
   known-good snapshot or `docker compose down -v`.
1. Pre-fill the upstream Kafka with ~1 M logs:

   ```bash
   java -jar LogGenerator-1.1-7.jar -pf upstream-lg-16.properties -l 1000000
   ```

1. Start a LogGenerator-cmd on the downstream `transfer`
   (`downstream-lg-16.properties`).
1. Start air-gap downstream (`downstream-airgap-16.properties`).
1. Start air-gap upstream (`upstream-airgap-16.properties`, EPS limited to
   50 000). Adjust EPS to taste.
1. Stop the LogGenerator-cmd. Expected:

   ```text
   Number of unique received numbers: 1000000
   Next expected number: 1000001
   ```

1. Start a LogGenerator-cmd on the gap topic
    (`downstream-lg-16b.properties`).
1. Launch gap reader → `Inga gap ska visas` (no gaps).
1. Isolate dedup to measure its own throughput:

    ```bash
    /mnt/hgfs/air-gap/config/testcases/launchDedup.sh start 5
    ```

    (count ≥ partitions but ≤ available cores). Dedup periodically prints
    gap counts; verify none or very few.

1. Stop dedup instances:

    ```bash
    launchDedup.sh stop
    ```

1. Stop LogGenerator-cmd.

**What it proves.**

Baseline EPS, chain EPS, and dedup EPS are all measurable. Adjust UDP
parameters on downstream and EPS on upstream and repeat with a fresh
`groupID` to iterate.

---

## TC-17 — Dedup TLS to Kafka

Verify that dedup can connect to Kafka with TLS and (optionally) a client
certificate.

* Covers: REQ-31, Issue #3
* Implemented in: 0.1.6-SNAPSHOT
* Runner: `./run-testcase.sh 17`

**Setup.**

* SSL listener on the Kafka cluster(s) with keystore/truststore (handled by
  `./generate-kafka-certs.sh`).
* `dedup-17.env` adds the TLS env vars for Kafka (see
  `docs/Kafka-encryption.md` for the full list).

**Chain run (Docker).**

The whole chain (upstream, downstream, AND dedup) runs over the SSL
listener (9094/8094) so dedup is reading from a genuinely TLS-populated
topic, not a PLAINTEXT one — mirroring the bare-metal procedure's full
setup rather than testing dedup's TLS in isolation. No `deliverFilter`
— this is a full-delivery test (100/100), unlike TC-13's deliberate
gaps; the point here is TLS connectivity, not gap detection.

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-17-docker.properties](../../config/testcases/upstream-airgap-17-docker.properties)
  — TLS to `kafka-upstream.sitia.nu:9094,:8094`; this testcase does not
  configure authenticated UDP.
* [downstream-airgap-17-docker.properties](../../config/testcases/downstream-airgap-17-docker.properties)
  — TLS to `kafka-downstream.sitia.nu:9094,:8094`, no topic translation.
* [dedup-17-docker.env](../../config/testcases/dedup-17-docker.env)
  — `KAFKA_SECURITY_PROTOCOL=SSL` + `KAFKA_SSL_TRUSTSTORE_LOCATION=
  /airgap/certs/kafka/ssl/kafka-trust.jks` (PKCS12, password `changeit`).
  No client keystore — the Docker brokers run
  `KAFKA_SSL_CLIENT_AUTH=none` (server-auth-only TLS, no mTLS), unlike
  the committed bare-metal `dedup-17.env` which assumes mTLS with a
  client keystore.
* `upstream-lg-17.properties` / `downstream-lg-17.properties` are
  reused as-is — LogGenerator talks PLAINTEXT directly to Kafka in
  both bare-metal and Docker; TLS is specifically the AIR-GAP
  binaries' and dedup's concern, not LogGenerator's.

**A genuinely confusing pitfall this test exposed: the test env's two
Kafka clusters are signed by DIFFERENT CAs.** `kafka-upstream`'s broker
cert is signed by `airgap-testenv-ca` (regenerated more recently, at
`certs/kafka/ssl/testenv-ca.crt`); `kafka-downstream`'s broker cert is
still signed by the older `MyKafkaCA` (included in the generated
`certs/tmp/kafka-ca.crt` CA bundle, alongside `airgap-testenv-ca`).
This is a pre-existing property of the repo's cert generation history,
not something TC-17 introduced — TC-6's existing downstream config
already works around it by using a different `caFile` than its
upstream config, which is easy to miss if you're skimming for "the
TLS pattern" and copy the wrong one (an early draft of this chain
variant did exactly that, and the symptom was a confusing `tls: failed
to verify certificate: x509: certificate signed by unknown authority`
only on the downstream side). dedup's truststore
(`kafka-trust.jks`) and the generated PEM bundle (`certs/tmp/kafka-ca.crt`)
sidestep this by bundling BOTH CAs.

Two other environment-specific overrides are required because the
compose services' `environment:` blocks always win over manifest
settings for these exact keys:

* `UPSTREAM_A_BOOTSTRAP` / `DOWNSTREAM_BOOTSTRAP` (same pattern TC-6
  uses) — without these, `upstream-a`/`downstream` silently connect to
  the PLAINTEXT ports (9092/8092) while still configured for TLS,
  producing an immediate `EOF` on every metadata fetch instead of a
  clear TLS error.
* `DEDUP_BOOTSTRAP` — without this, dedup connects PLAINTEXT on
  9092/8092 instead of the SSL listener, silently defeating the whole
  point of the test (the topics exist on both listeners of the same
  broker, so nothing else would look wrong).

Manifest knobs in [testcases/17.env](../env/testcases/17.env):

* `TC_PROFILES="dedup"`.
* `UPSTREAM_A_CONFIG`, `DOWNSTREAM_CONFIG`, `DEDUP_ENV_FILE` → the
  `-docker` variants.
* `UPSTREAM_A_BOOTSTRAP=kafka-upstream.sitia.nu:9094,kafka-upstream.sitia.nu:8094`,
  `DOWNSTREAM_BOOTSTRAP=kafka-downstream.sitia.nu:9094,kafka-downstream.sitia.nu:8094`,
  `DEDUP_BOOTSTRAP=kafka-downstream.sitia.nu:9094,kafka-downstream.sitia.nu:8094`.
* `LG_PRODUCER_CONFIG`, `LG_SINK_CONFIG` (reused bare-metal files),
  `LG_STARTUP_DELAY=15` (dedup REBALANCING grace period, same as
  TC-9/10/12/13/14, plus a little extra for the TLS handshake).
* `EXPECTED_DUPLICATES=0`, `EXPECTED_MISSING=0` — full delivery expected.
* `VERIFY_SCRIPT=verify-tc17.sh`.

[verify-tc17.sh](../env/verify-tc17.sh) proves dedup actually used TLS
— not that the test happened to pass via a silent PLAINTEXT fallback:

1. dedup's own startup log shows `BOOTSTRAP_SERVERS` pointing at the
   SSL-labeled `kafka-downstream.sitia.nu:9094,:8094` (proving
   `DEDUP_BOOTSTRAP` actually reached the container).
2. No SSL/TLS handshake or authentication failure signatures
   (`SSLHandshakeException`, `SslAuthenticationException`, etc.)
   anywhere in the log.
3. dedup's own `[MISSING-REPORT]` counters show real traffic
   (`total_received > 0`, `total_emitted > 0`) — if the handshake had
   failed outright, Kafka Streams would be stuck retrying forever and
   nothing would ever reach the `dedup` topic.

Expected chain verdict:

```text
✅ testcase 17 PASS
─── testcase 17 verdict ───
  sent      : 100
  received  : 100 unique
  missing   : 0
  result    : PASS (100/100 received, 0 missing, 0 duplicate)

─── verify-script: verify-tc17.sh ───
─── verify-tc17: did dedup actually use TLS to reach Kafka? ───
verify-tc17: dedup reported: ... BOOTSTRAP_SERVERS=kafka-downstream.sitia.nu:9094,kafka-downstream.sitia.nu:8094
verify-tc17: SSL/TLS error signatures found: 0
verify-tc17: last-cycle totals over TLS: received=100, emitted=100
verify-tc17: ─── PASS: dedup connected via SSL (...), no TLS errors, received=100/emitted=100 over the connection ───
─── verify-script: PASS ───
```

**Procedure (bare-metal / interactive).**

Mirror of TC-13 but with `-17` property variants. The only extra concern is
reaching Kafka over the SSL listener:

1. Confirm reachability of 9094:

   ```bash
   nc -vz kafka-upstream.sitia.nu 9094
   ```

1. Clear the upstream `transfer` topic.
1. Create the `dedup` topic on the downstream.
1. Start LogGenerator-cmd (`downstream-lg-17.properties`).
1. Start dedup with `dedup-17.env`.
1. Start air-gap downstream (`downstream-airgap-17.properties`).
1. Start air-gap upstream (`upstream-airgap-17.properties`).
1. Generate 100 logs (`upstream-lg-17.properties`, `-l 100 --eps 100`).
1. The downstream LogGenerator receives 100 logs.

**What it proves.**

Dedup authenticates to Kafka over TLS using its configured certificates and
functions identically to the plain-text case.

---

## TC-18 — Encrypted key files

Verify that upstream, downstream, `create` and `resend` can all use
passphrase-encrypted private key files to talk to a Kafka cluster over TLS.

* Covers: REQ-32
* Implemented in: 0.1.7-SNAPSHOT
* Runner: `./run-testcase.sh 18` (adds `create`, `resend`)

**Setup.**

Kafka with mTLS enabled, using **encrypted** PKCS#12 key files (`.enc` in
`docs/Kafka-encryption.md`). The shipped `consumer.mtls2.properties`
illustrates:

```properties
security.protocol=SSL
ssl.keystore.type=PKCS12
ssl.keystore.location=/opt/kafka/config/tmp/airgap-upstream.p12
ssl.keystore.password=changeit
ssl.truststore.location=/opt/kafka/config/tmp/airgap-upstream.truststore.jks
ssl.truststore.password=changeit
```

**Chain run (Docker).**

The main upstream/downstream pipeline proves the encrypted-key path for
the air-gap binaries themselves (full delivery, 100/100, no filter —
same pattern as TC-17). `create`/`resend`'s positive AND negative cases
then run via `POST_DRAIN_SCRIPT`, since they need **four** separate
one-shot invocations with different config/bootstrap overrides — more
than the single-value `CREATE_CONFIG`/`RESEND_CONFIG` manifest vars can
express.

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-18-docker.properties](../../config/testcases/upstream-airgap-18-docker.properties),
  [downstream-airgap-18-docker.properties](../../config/testcases/downstream-airgap-18-docker.properties)
  — `keyFile=....key.enc` + `keyPasswordFile=....pw`, with the same
  asymmetric-CA fix TC-17 needed (kafka-upstream signed by
  `airgap-testenv-ca`, kafka-downstream by the older `MyKafkaCA` — the
  committed bare-metal `upstream-airgap-18.properties` uses the wrong
  one for this Docker rig).
* [upstream-lg-18-docker.properties](../../config/testcases/upstream-lg-18-docker.properties),
  [downstream-lg-18-docker.properties](../../config/testcases/downstream-lg-18-docker.properties)
  — plain full-delivery LG burst (no dedup in this test), PLAINTEXT to
  Kafka (TLS is the air-gap binaries' and create/resend's concern, not
  LogGenerator's).
* `create-18.properties` / `create-18b.properties` are reused as-is —
  their `caFile` already correctly targets kafka-downstream's CA
  (`certs/tmp/kafka-ca.crt`), matching what `create` connects to.
* [resend-18-docker.properties](../../config/testcases/resend-18-docker.properties)
  (correct password) / [resend-18b-docker.properties](../../config/testcases/resend-18b-docker.properties)
  (password commented out) — new variants fixing the committed
  `resend-18.properties`'s CA: resend reads from kafka-**upstream**
  (the `airgap-testenv-ca` cluster), so it needs the OTHER CA than
  `create` does.

[tests/env/tc18-mtls-test.sh](../env/tc18-mtls-test.sh) is the
`POST_DRAIN_SCRIPT` body. It runs four one-shot checks, each via
`docker compose --profile <svc> run --rm <svc> <svc> --resendFileName=...
[--limit=all]` with explicit per-invocation `CONFIG`/`BOOTSTRAP` env
var overrides (the repeated `<svc>` after `--rm <svc>` is required —
see TC-14's writeup for why a bare `-- --flag=value` fails against
this entrypoint):

| # | Check | Config | Expected exit |
| --- | --- | --- | --- |
| 1 | create, correct password | `create-18.properties` | 0 |
| 2 | resend, correct password | `resend-18-docker.properties` | 0 |
| 3 | create, password file removed | `create-18b.properties` | non-zero |
| 4 | resend, password file removed | `resend-18b-docker.properties` | non-zero |

The negative cases (3, 4) rely on `src/kafka/getkafka.go`'s
`createTLSConfig()` detecting the encrypted PEM header
(`Proc-Type: 4,ENCRYPTED`) and failing fast via `Logger.Panicf` when no
`keyPasswordFile` is configured — a synchronous, immediate non-zero
exit, not a hang or a silent fallback to an unencrypted/failed
connection.

Manifest knobs in [testcases/18.env](../env/testcases/18.env):

* `TC_PROFILES=""` — `create`/`resend` are invoked entirely from
  inside the hook, not as standing profiles on the main stack.
* `UPSTREAM_A_CONFIG`, `DOWNSTREAM_CONFIG` → the `-docker` variants;
  `UPSTREAM_A_BOOTSTRAP`/`DOWNSTREAM_BOOTSTRAP` → the SSL ports (same
  "environment: always wins" gotcha as TC-17).
* `LG_PRODUCER_CONFIG`, `LG_SINK_CONFIG`, `EXPECTED_DUPLICATES=0`,
  `EXPECTED_MISSING=0`.
* `LG_STARTUP_DELAY=10` — unlike TC-17 (plain TLS), upstream/downstream
  here ALSO have to read+decrypt a passphrase-protected key (PEM parse
  + legacy OpenSSL decrypt) before the TLS handshake even begins —
  extra startup latency on top of TC-17's. Without this delay, LG
  could start producing before upstream's consumer had fully
  subscribed, losing the first event or two (observed:
  `missing-ids: 1` on the very first counter). Same root-cause pattern
  as TC-9/10's dedup REBALANCING race — a grace period, not a
  missing-count tolerance.
* `POST_DRAIN_SCRIPT=tc18-mtls-test.sh`.

Expected chain output (abbreviated):

```text
─── post-drain hook: tc18-mtls-test.sh ───

tc18: ═══ Positive case: create with the CORRECT password ═══
tc18: create (correct password): exit=0 (expected zero)
tc18: create (correct password): PASS (exited 0 as expected)

tc18: ═══ Positive case: resend with the CORRECT password ═══
tc18: resend (correct password): exit=0 (expected zero)
tc18: resend (correct password): PASS (exited 0 as expected)

tc18: ═══ Negative case: create with the password file REMOVED ═══
[PANIC] Failed to configure TLS: key file '....key.enc' is encrypted but no keyPasswordFile is configured.
tc18: create (missing password): PASS (exited non-zero as expected — encrypted key correctly rejected without a password)

tc18: ═══ Negative case: resend with the password file REMOVED ═══
[PANIC] Failed to configure TLS: key file '....key.enc' is encrypted but no keyPasswordFile is configured.
tc18: resend (missing password): PASS (exited non-zero as expected — encrypted key correctly rejected without a password)

tc18: ─── PASS ───

✅ testcase 18 PASS
─── testcase 18 verdict ───
  sent      : 100
  received  : 100 unique
  missing   : 0
  result    : PASS (100/100 received, 0 missing, 0 duplicate)
```

**Procedure (bare-metal / interactive).**

1. Topic `transfer` exists on both clusters (5 partitions each). List with
   SSL to confirm.
1. Start a Kafka console consumer on the downstream `transfer`, using
   `consumer.mtls2.properties`.
1. Start a Kafka console producer on the upstream `transfer` using the
   same file.
1. Start air-gap downstream (`downstream-airgap-18.properties`). Takes
   ~30 s before the startup message hits Kafka because of the passphrase
   unlock.
1. Start air-gap upstream (`upstream-airgap-18.properties`).
1. Switch to the producer; type some events + Enter. The console-consumer
   on the downstream should echo them.
1. **Export every gap:**

   ```bash
   docker compose --profile create run --rm create -- \
     config/testcases/create-18.properties \
     --resendFileName=./tmp/resend-all.json --limit=all
   ```

   File looks like `{"type":"all","results":[]}` (no gaps yet).

1. Try to use `resend-18.properties` with the encrypted key:

   ```bash
   docker compose --profile resend run --rm resend -- \
     config/testcases/resend-18.properties \
     --resendFileName=./tmp/resend-all.json
   ```

   Operation succeeds.

1. Repeat with `create-18b.properties` which references a **wrong** key
   password → operation must **fail**.

1. Repeat with `resend-18b.properties` (wrong password) → fail.

**What it proves.**

Passphrase-encrypted key files are loaded, decrypted and used to connect to
Kafka. Mis-configured passwords fail predictably rather than silently.

---

## TC-19 — Input filter (regex)

Verify that upstream can filter out specific logs using regex rules, and
log the number of filtered/unfiltered logs.

* Covers: REQ-33, REQ-34
* Implemented in: 0.1.10-SNAPSHOT
* Runner: `./run-testcase.sh 19`

**Setup.**

* `upstream-airgap-19.properties` references the rule file
  `config/testcases/upstream-airgap-filter-19.txt`, which currently
  contains (the rule file has drifted from an earlier doc example —
  this reflects what's actually committed):

  ```text
  # Block common PII patterns
  # SSN
  deny:\b\d{3}-\d{2}-\d{4}\b
  # Email (case-insensitive)
  deny:(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}
  # Credit cards
  deny:\b\d{4}[\s-]?\d{4}[\s-]?\d{4}[\s-]?\d{4}\b
  # Credentials
  deny:(?i)(password|passwd|pwd|secret|token|api_key)\s*[:=]
  # Allow everything else
  ```

  with `inputFilterDefaultAction=allow` (the "allow everything else"
  fallback is a config-level default, not a rule-file line).
* `downstream-airgap-19.properties` is a standard UDP-to-Kafka receiver.

**Chain run (Docker).**

TC-19 is about WHICH LITERAL CONTENT gets through, not counters or
gaps — LogGenerator has no "send this exact literal string" mode, so
the real assertions run entirely inside `POST_DRAIN_SCRIPT`, which
produces hand-crafted payloads directly via `kafka-console-producer`
(bypassing LogGenerator for the actual test content). The manifest's
`LG_PRODUCER_CONFIG` (reused from TC-17, `TEST_N` counter content) is
only a quick auto-exit ANCHOR — its content can never match any deny
rule, so it's harmless noise alongside the real assertions.

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-19-docker.properties](../../config/testcases/upstream-airgap-19-docker.properties)
  — `inputFilterRules` path fixed to the Docker mount
  (`/airgap/config/testcases/upstream-airgap-filter-19.txt` — the
  committed bare-metal file points at `/mnt/hgfs/air-gap/...`, which
  doesn't exist in Docker); `logStatistics=5` (vs. the committed 60)
  so the STATISTICS line with `total_filtered`/`total_unfiltered`
  appears inside the chain's short runtime. No `deliverFilter` — full
  delivery, the point here is input filtering, not gap detection.
* [downstream-airgap-19-docker.properties](../../config/testcases/downstream-airgap-19-docker.properties)
  — standard UDP-to-Kafka receiver, no topic translation.
* The rule file itself (`upstream-airgap-filter-19.txt`) is reused
  as-is — already under `config/testcases/`, mounted read-only.

[tests/env/tc19-inputfilter-test.sh](../env/tc19-inputfilter-test.sh)
is the `POST_DRAIN_SCRIPT` body. It produces 8 literal payloads to
`kafka-upstream[transfer]` via `kafka-console-producer` (one per
line via stdin), one for every deny rule plus the "bare password with
no trailing `:`/`=`" edge case that should fall through to
`inputFilterDefaultAction=allow`:

| Expect | Payload | Matches |
| --- | --- | --- |
| ALLOW | `TC19 ALLOW plain hello world` | no rule — falls to default |
| BLOCK | `TC19 BLOCK ssn 123-45-6789 end` | SSN |
| BLOCK | `TC19 BLOCK email anders@sitia.nu end` | email |
| BLOCK | `TC19 BLOCK EMAIL ANDERS@SITIA.NU END` | email, case-insensitive |
| BLOCK | `TC19 BLOCK cc 4111 1111 1111 1111 end` | credit card |
| BLOCK | `TC19 BLOCK credentials password: hunter2` | credentials (`password` + `:`) |
| ALLOW | `TC19 ALLOW password bare word` | credentials rule needs a trailing `:`/`=` — bare "password" doesn't match, falls to default |
| BLOCK | `TC19 BLOCK apikey api_key=abc123xyz end` | credentials (`api_key` + `=`) |

Each payload is written with a space before the sensitive pattern
(`... ssn 123-45-6789`, not `..._123-45-6789`) — gluing a marker
directly onto the pattern with `_` would itself be a word character
and could suppress a leading `\b` match.

The script then:

1. Reads `kafka-downstream[transfer]` from the beginning and checks
   each payload's EXACT text is present (ALLOW) or absent (BLOCK).
   Filtered payloads aren't just missing — `src/upstream/upstream.go`
   clears their payload to empty but still sends them (to preserve the
   gap-detector's sequence), so an ALLOW/BLOCK mismatch here is a real
   filter-logic bug, not noise.
2. Greps upstream's own `STATISTICS` log for the last `total_filtered`/
   `total_unfiltered` values and checks them against the expected
   counts (`total_filtered` == 6 exactly; `total_unfiltered` >= 100
   anchor + 2 allowed, using `>=` because the anchor burst and the
   hand-crafted ALLOW payloads can straddle two 5-second STATISTICS
   intervals depending on timing, but the counter is monotonic).

Manifest knobs in [testcases/19.env](../env/testcases/19.env):

* `TC_PROFILES=""`.
* `UPSTREAM_A_CONFIG`, `DOWNSTREAM_CONFIG` → the `-docker` variants.
* `LG_PRODUCER_CONFIG` → reused TC-17 anchor burst (no `LG_SINK_CONFIG`
  — Kafka content is checked directly with `kafka-console-producer`/
  `-consumer` instead, same reasoning as TC-15).
* `TC_DRAIN_SECONDS=5`.
* `POST_DRAIN_SCRIPT=tc19-inputfilter-test.sh`, `TC19_LG_ANCHOR_LIMIT=100`,
  `TC19_PROPAGATION_WAIT=8`.

**The same vacuous-verdict quirk as TC-15** applies here: no
`LG_SINK_CONFIG` means the generic sink-log parser falls back to the
anchor LG producer's own internal duplicate-check, printing a
`testcase 19 verdict: PASS (100/100 ...)` block that looks like a real
counter check but isn't. The REAL pass/fail signal is the
`tc19: ─── PASS/FAIL ───` line.

Expected chain output (abbreviated):

```text
─── post-drain hook: tc19-inputfilter-test.sh ───
tc19: ── producing 8 literal payloads to kafka-upstream[transfer] ──
tc19: waiting 8s for payloads to flow through upstream (filter) -> UDP -> downstream -> kafka-downstream[transfer]
tc19: ── reading kafka-downstream[transfer] ──
tc19: PASS — ALLOW "TC19 ALLOW plain hello world" -> present in kafka-downstream[transfer] as expected
tc19: PASS — BLOCK "TC19 BLOCK ssn 123-45-6789 end" -> absent from kafka-downstream[transfer] as expected
tc19: PASS — BLOCK "TC19 BLOCK email anders@sitia.nu end" -> absent from kafka-downstream[transfer] as expected
tc19: PASS — BLOCK "TC19 BLOCK EMAIL ANDERS@SITIA.NU END" -> absent from kafka-downstream[transfer] as expected
tc19: PASS — BLOCK "TC19 BLOCK cc 4111 1111 1111 1111 end" -> absent from kafka-downstream[transfer] as expected
tc19: PASS — BLOCK "TC19 BLOCK credentials password: hunter2" -> absent from kafka-downstream[transfer] as expected
tc19: PASS — ALLOW "TC19 ALLOW password bare word" -> present in kafka-downstream[transfer] as expected
tc19: PASS — BLOCK "TC19 BLOCK apikey api_key=abc123xyz end" -> absent from kafka-downstream[transfer] as expected
tc19: ── checking upstream STATISTICS counters ──
tc19: total_filtered=6 (expected 6), total_unfiltered=102 (expected >= 102)
tc19: ─── PASS: input filter rules matched expected allow/block decisions, and total_filtered/total_unfiltered counters are correct ───

✅ testcase 19 PASS
```

**Procedure (bare-metal / interactive).**

1. Both Kafka clusters started.
1. Start the upstream alone — it may complain it cannot reach the downstream
   yet.
1. Start a Kafka console producer on the upstream `transfer` (SSL).
1. Type `TEST` + Enter → the console-producer shows the next `>` prompt.
1. **Check upstream logs.** Because downstream is not up:

   ```text
   [DEBUG] Send attempt 1/3 failed for id=transfer_3_1: udp-connection-refused: ... retrying in 100ms
   [WARN] Message id=transfer_3_1 sent after 2 attempt(s) - UDP delivery is not guaranteed (receiver may be down)
   ```

1. Start air-gap downstream.
1. Start a Kafka console consumer on the downstream `transfer`.
1. Type `TEST2` in the console-producer. The upstream window should **not**
   show the earlier error again, and `TEST2` appears in the downstream
   consumer.
1. Try inputs covering each deny rule in the CURRENT rule file (SSN,
   email, credit card, credentials with `:`/`=`) plus a bare `password`
   with no trailing `:`/`=`:

   | Input                 | Expected                                             |
   | --------------------- | ----------------------------------------------------- |
   | `123-45-6789`         | blocked (SSN)                                        |
   | `anders@sitia.nu`     | blocked (email)                                      |
   | `ANDERS@SITIA.NU`     | blocked (email, case-insensitive)                    |
   | `4111 1111 1111 1111` | blocked (credit card)                                |
   | `password: hunter2`   | blocked (credentials, has `:`)                       |
   | `password`            | **allowed** -- no trailing `:`/`=`, falls to default |
   | `api_key=abc123`      | blocked (credentials, has `=`)                       |

1. Wait for a statistics log line on the upstream and check
    `total_filtered`/`total_unfiltered` match what you sent (6 filtered,
    everything else -- including TEST, TEST2, and the bare `password` --
    unfiltered).

**What it proves.**

Regex filtering drops matching events on the upstream before they cross the
diode, filter counters are logged, and content that doesn't match any deny
rule falls through to the configured default action.

---

## TC-20 — TCP transport

Verify that upstream can deliver to downstream over TCP, and that a late-
starting downstream still catches up without upstream losing data.

* Covers: REQ-35
* Implemented in: 0.1.10-SNAPSHOT
* Runner: `./run-testcase.sh 20`

**Setup.**

* `upstream-airgap-20.properties` has `transport=tcp`.
* `downstream-airgap-20.properties` listens on TCP/1234.

**Procedure.**

1. Both Kafka clusters up.
1. **Start upstream only.** It logs repeated:

   ```text
   TCP connection unavailable to kafka-downstream.sitia.nu:1234
   ```

1. Start a Kafka console producer on upstream `transfer` (SSL).
1. Type `TEST` + Enter.
1. **Start downstream.** Upstream recovers:

   ```text
   [INFO] Transport status restored to running (was: TCP connection unavailable to kafka-downstream.sitia.nu:1234)
   ```

1. Start a Kafka console consumer on downstream `transfer`. The first entry
   should be `TEST`.
1. Type `TEST2` in the producer.
1. Upstream shows no further errors.
1. The consumer shows `TEST2`.

**What it proves.**

TCP transport works upstream→downstream. If downstream is late, events stay
unmarked on upstream so no logs are lost; delivery resumes as soon as
downstream is reachable.

**Chain run (Docker).**

The real `downstream` container's binary launch is held back by a new,
reusable `STARTUP_DELAY` entrypoint knob (see
[tests/env/entrypoint.sh](../env/entrypoint.sh), wired from
`DOWNSTREAM_STARTUP_DELAY` in
[docker-compose.yml](../env/docker-compose.yml)) so `upstream-a`'s TCP
connection is genuinely unavailable for the first 10s of the run — a
reusable primitive for any future testcase that needs a role to start late,
not a one-off hack. Meanwhile `lg-producer` streams 1000 counter events
through at the usual eps=50.

**Root-caused a docs/default-config mismatch while building this.**
`upstream.go`'s `transportStatus` only ever transitions away from
`"running"` in the "all retries exhausted" branch, which is unreachable
when `tcpRetryTimes=0` (the default, meaning infinite in-process retries on
the same message) — so with the stock config, the documented
`Transport status restored to running` line would **never** appear;
upstream would just block silently on the first message until downstream
came up. The chain config
([upstream-airgap-20-docker.properties](../../config/testcases/upstream-airgap-20-docker.properties))
sets `tcpRetryTimes=3` instead: each give-up cycle marks the message as
not-consumed (an explicit comment in `upstream.go` confirms Kafka
redelivers it next poll — still zero data loss) and genuinely exercises the
unavailable → error → restored transition the manual procedure describes.

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-20-docker.properties](../../config/testcases/upstream-airgap-20-docker.properties)
  — `tcpRetryTimes=3`/`tcpRetryInterval=1000` (see above); also fixes two
  copy/paste leftovers from the committed bare-metal file: `groupID` was
  stuck at `19`, and an entire TC-19 `inputFilterRules` block (pointing at
  a bare-metal-only `/mnt/hgfs/...` path) had nothing to do with TC-20 and
  was dropped.
* [downstream-airgap-20-docker.properties](../../config/testcases/downstream-airgap-20-docker.properties)
  — same as the bare-metal file with `nic=eth0`.
* [upstream-lg-20.properties](../../config/testcases/upstream-lg-20.properties) /
  [downstream-lg-20-docker.properties](../../config/testcases/downstream-lg-20-docker.properties)
  — standard LG producer/sink pair (1000 events via `kafka-upstream`,
  verified back out of `kafka-downstream[transfer]`), same shape as TC-3's.

[tests/env/verify-tc20.sh](../env/verify-tc20.sh) is the `VERIFY_SCRIPT`.
Past the generic 1000/1000-delivered verdict (which only proves delivery,
not that the late-start path was ever actually exercised), it greps
`upstream-a`'s log for:

| Check | Expected |
| --- | --- |
| `TCP connection unavailable` retry lines | > 0 (downstream really was unreachable) |
| `Transport status restored to running` | > 0 (recovered on its own, didn't crash/restart) |
| Chronological order | first "unavailable" line precedes first "restored" line |

Validated passing 3 consecutive runs.

---

## TC-21 — Two clusters, same topic, into one dedup

Verify that two separate Kafka clusters that both expose a topic named
`transfer` can be fed by two upstreams into a single downstream and
deduplicated by one dedup instance.

* Covers: REQ-36
* Implemented in: 0.1.10-SNAPSHOT
* Runner: `./run-testcase.sh 21` (adds `dual`, `second-cluster`, `dedup`)

**Setup.**

* Second upstream cluster `kafka-upstream-b`/`-b-2` is activated by the
  `second-cluster` profile.
* `topic-init-upstream-b` creates `transfer` and `transfer2` on it.
* **Partition offset trick.** The second upstream reads partitions 10–14
  (`partitionStartValue=10` in `upstream-airgap-21b.properties`) so events
  from the two clusters never collide on the same partition after
  translation. The downstream topic has 15 partitions (topic-init did
  this).

**Procedure.**

1. Cluster 1 up with `transfer`, 15 partitions.
1. Cluster 2 up with `transfer`, 15 partitions. On bare metal reset storage
   so cluster IDs differ:

   ```bash
   bin/kafka-storage.sh format -t "$KAFKA_CLUSTER_ID_1" -c config/server1.properties
   bin/kafka-storage.sh format -t "$KAFKA_CLUSTER_ID_2" -c config/server2.properties
   ```

1. **Start the two upstreams** manually, each pointing at its cluster
   (`upstream-airgap-21a.properties` and `upstream-airgap-21b.properties`).
   `21b` has `partitionStartValue=10` and a `deliverFilter` that creates
   gaps.
1. Start a LogGenerator-cmd on the downstream `dedup`
   (`downstream-lg-21.properties`).
1. Start air-gap downstream (`downstream-airgap-21.properties`).
1. Start the dedup with `dedup-21.env`:

   ```bash
   export $(grep -v '^#' config/testcases/dedup-21.env | xargs)
   java -Dlog4j.configurationFile=/opt/airgap/dedup/log4j2-1.xml \
        -jar .../air-gap-deduplication-fat-*.jar
   ```

1. Start a console-consumer on `transfer` of the downstream Kafka.
1. **Generate**, 10 logs per cluster at 1 EPS:

   ```bash
   java -jar LogGenerator-1.1-7.jar -pf upstream-lg-21a.properties -l 10 --eps 1
   java -jar LogGenerator-1.1-7.jar -pf upstream-lg-21b.properties -l 10 --eps 1
   ```

1. The downstream LogGenerator sees interleaved entries from both clusters:

   ```text
   [transfer_11_24: Cluster2_3]
   [transfer_3_24:  Cluster1_2]
   ...
   ```

1. Stop the downstream LogGenerator. Expected: ~10 received, ~10 missing
    (the detector counts after the `_` so cluster1/cluster2 events compete
    for the same ID), 3 duplicates on the three overlapping values (3, 5,
    10).
1. Gap reader:

    ```bash
    ./target/<arch>/gaps config/testcases/downstream-airgap-9.properties --topic gaps
    ```

    Expected: gaps across partitions 0–4 and 10–14.
1. **Restart upstreams** with the no-filter variants
    (`upstream-airgap-21a2.properties`, `upstream-airgap-21b2.properties`)
    using a fresh `groupID` so Kafka replays.
1. Restart the downstream LogGenerator.
1. Generate another 10 logs per cluster.
1. Stop the downstream LogGenerator. Expected: 20 received, 10 unique
    (each value delivered twice), 0 missing.
1. **Resend remaining historical gaps:**

    ```bash
    ./target/<arch>/create config/testcases/create-21.properties \
      --resendFileName=./resend-first.json
    ```

1. Copy the resulting JSON to a host with reach to cluster 1 and run
    `resend-21a.properties`; copy again to one that reaches cluster 2 and
    run `resend-21b.properties`. After a short time the gap topic shows
    `Total: 0 missing`.

**What it proves.**

Logs from two different clusters sharing a topic name arrive, are dedupped
by a single dedup, and gaps can be filled by cluster-specific resends.

**Chain run (Docker).**

Automates phases 1+2 (the test's unique claim: two clusters sharing a
topic name feeding one dedup, with no data loss after a full replay).
Phase 3 (create + cluster-scoped resend of whatever gaps are STILL open
after the phase-2 replay) is deliberately left manual-only — the
create/resend mechanism itself is already rigorously chain-tested
standalone by TC-14/TC-18, and phase 2's full replay already closes the
gaps here; re-run `./run-testcase.sh 21 -pause` to exercise phase 3 by
hand if needed.

Two new reusable runner primitives, generalized from patterns this
testcase needed but that apply to any future multi-cluster/multi-wave
testcase:

* **`lg-producer-b`** (new service in
  [docker-compose.yml](../env/docker-compose.yml)) — a second, independent
  LogGenerator producer targeting the second upstream cluster, activated
  by `LG_PRODUCER_B_CONFIG`. Not the compose `--exit-code-from` source
  (only one container can be); `run-testcase.sh` separately polls its own
  exit after the primary producer finishes, so neither cluster's stream is
  truncated by the other finishing first.
* **`UPSTREAM_B_PHASE2_CONFIG`** / **`PHASE2_RERUN_LG_PRODUCER`** (new
  manifest knobs in [run-testcase.sh](../env/run-testcase.sh)) — extend
  the existing TC-9-style `UPSTREAM_A_PHASE2_CONFIG` gap-fill mechanism to
  a second upstream, and optionally re-run both LG producers with their
  original configs during phase 2 (matching the documented "generate
  another 10 logs per cluster" step, which is what produces the "each
  value delivered twice" duplicates once combined with the fresh-groupID
  replay).

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-21a-docker.properties](../../config/testcases/upstream-airgap-21a-docker.properties) /
  [upstream-airgap-21b-docker.properties](../../config/testcases/upstream-airgap-21b-docker.properties)
  — phase 1, `deliverFilter=2,4,6` opens gaps in partitions 0-4 / 10-14
  respectively, `groupID=21a-phase1` / `21b-phase1`.
* [upstream-airgap-21a2-docker.properties](../../config/testcases/upstream-airgap-21a2-docker.properties) /
  [upstream-airgap-21b2-docker.properties](../../config/testcases/upstream-airgap-21b2-docker.properties)
  — phase 2, no `deliverFilter`, fresh `groupID=21a-phase2` / `21b-phase2`
  so Kafka replays each cluster's topic from the start.
* [downstream-airgap-21-docker.properties](../../config/testcases/downstream-airgap-21-docker.properties),
  [dedup-21-docker.env](../../config/testcases/dedup-21-docker.env) —
  plaintext Docker rewrites of the committed bare-metal/mTLS files
  (`dedup-21.env` was SSL-only, pointing at bare-metal-only
  `/mnt/hgfs/...` keystore paths).
* [upstream-lg-21a-docker.properties](../../config/testcases/upstream-lg-21a-docker.properties) /
  [upstream-lg-21b-docker.properties](../../config/testcases/upstream-lg-21b-docker.properties) /
  [downstream-lg-21-docker.properties](../../config/testcases/downstream-lg-21-docker.properties)
  — LG producer pair (10 events each at 1 EPS, matching the documented
  procedure) + sink reading dedup's `dedup` clean topic (same convention
  as TC-9/TC-11's sinks).

[tests/env/verify-tc21.sh](../env/verify-tc21.sh) is the `VERIFY_SCRIPT`
(the generic sent/received/duplicate verdict only reads cluster A's
producer log, so with a phase-2 re-run its numbers are informational, not
authoritative here). It checks:

| Check | Expected |
| --- | --- |
| Cluster 1 / Cluster 2 events reaching the sink | both > 0 (both clusters actually got dedupped together) |
| Dedup max per-cycle `total_missing` across the whole run | > 0 (gaps genuinely opened — not a trivial pass) |
| Dedup last-cycle `total_missing` | <= 5 (closed by replay; small allowance for the same windowed tail-boundary blind spot documented for TC-14) |
| Dedup last-cycle `total_received` | > 0 |

Validated passing 3 consecutive runs. Confirmed no regression on TC-9
(single-upstream phase 2) and TC-11 (dual profile, no second cluster).

---

## TC-22 — TCP: downstream restart without loss

Verify that if the downstream TCP receiver restarts, upstream does not need
to be restarted and no events are lost.

* Covers: REQ-37
* Runner: `./run-testcase.sh 22`

**Setup.**

Only upstream and downstream. No Kafka in the data path — the test uses
`source=random` upstream, counter random messages.

**Procedure.**

1. Start upstream `./upstream config/upstream-tcp.properties`. Logs:
   `TCP connection unavailable to 127.0.0.1:1234`.
1. In another terminal, start downstream
   `./downstream config/downstream-tcp.properties`. Upstream switches to
   normal logging:

   ```text
   [DEBUG] sending 1 tcp messages for id=random_0
   [DEBUG] sending 1 tcp messages for id=random_1
   ```

   Downstream shows:

   ```text
   [DEBUG] Case cleartext
   Random message 0
   Random message 1
   ```

   First message is `Random message 0`.
1. Stop downstream. Note the last received message (e.g.
   `Random message 12`).
1. Restart downstream. It logs the TCP listener startup, then begins
   receiving at the next message after the one noted:

   ```text
   [INFO] TCP listener started on 0.0.0.0:1234
   [INFO] New TCP connection from 127.0.0.1:63219
   Random message 13
   Random message 14
   ```

**What it proves.**

A passing run demonstrates reconnection without restarting upstream and no
missing or duplicate messages in that run. The verifier checks the real
downstream sequence; the generic timer-service verdict is not evidence of
delivery.

This testcase uses legacy TCP mode (`tcpAckMode=0`) without application-level
delivery acknowledgements. A successful socket write is not proof that downstream processed the event,
so this test does not establish a universal no-loss guarantee for in-flight
messages during shutdown or failure. TC-57 separately verifies opt-in
Kafka-confirmed application acknowledgements.

On orderly shutdown, downstream closes the TCP listener, drains active
connections and waits for Kafka delivery within `tcpShutdownTimeoutMs`.
Keeping the listener open after handlers stop reading would let upstream
reconnect and write events that are discarded. The local regression tests
`TestTCPShutdownDrainsBufferedFrames` and
`TestTCPShutdownBoundsIdleConnectionsAndConcurrentCalls` check draining and
deadline behavior; they do not replace the Docker restart/delivery test.

**Chain run (Docker).**

No Kafka, no LogGenerator anywhere in this testcase's data path at all
(`source=random` upstream, `target=cmd` downstream), so there's no natural
auto-exit anchor and nothing for the generic sent/received/duplicate
verdict to meaningfully compare. Two new pieces:

* **`tc22-settle-timer`** (new service in
  [docker-compose.yml](../env/docker-compose.yml), same shape as TC-8's)
  just bounds the total test duration as the `AUTO_EXIT_SERVICE` anchor.
* **`DOWNSTREAM_RESTART_AT_SECONDS` / `DOWNSTREAM_RESTART_DOWN_SECONDS`**
  (new manifest knobs in [run-testcase.sh](../env/run-testcase.sh)) — a
  host-orchestrated watchdog, modeled on TC-2's
  `UPSTREAM_A_RESTART_AT_SECONDS` but using `docker stop`/`docker start`
  (not `--force-recreate`) so the SAME downstream container persists
  across the restart — `docker logs downstream` then captures one
  continuous, gap-checkable history spanning the whole stop/restart cycle.

Config files:
[upstream-tcp-docker.properties](../../config/testcases/upstream-tcp-docker.properties) /
[downstream-tcp-docker.properties](../../config/testcases/downstream-tcp-docker.properties)
— Docker-friendly variants of the committed bare-metal files (`nic=eth0`,
`targetIP`/`targetPort` overridden by compose as usual); `tcpRetryTimes=0`
(infinite) preserved from the bare-metal file since the documented
procedure only checks for resumed delivery, not a specific
`Transport status restored to running` line (contrast TC-20, which
needed a finite retry count to exercise that log transition).

[tests/env/verify-tc22.sh](../env/verify-tc22.sh) is the `VERIFY_SCRIPT`
and the REAL pass/fail for this testcase:

| Check | Expected |
| --- | --- |
| `Random message N` count at downstream | > 0 |
| Duplicate deliveries | 0 |
| Sequence gaps (0..max) | none |
| `TCP connection unavailable` during the downtime window | > 0 |
| `New TCP connection from` at downstream | >= 2 (initial + post-restart) |

Validated passing 3 consecutive runs (120/120 messages, zero gaps, zero
duplicates each time). Confirmed no regression on TC-8 (shares the
settle-timer pattern).

---

## TC-23 — `inputFilterRules` + resend respects filters

Verify that events dropped by `inputFilterRules` do not generate gaps, and
that `resend` applies the same filter so re-sent events are also filtered.

* Covers: REQ-38, REQ-39
* Implemented in: 0.1.10-SNAPSHOT
* Runner: `./run-testcase.sh 23` (adds `dedup`, `create`, `resend`)

**Setup.**

Same as TC-9 ramp but with `-23` config variants and dedup running against
`dedup-14.env` (reused). Filtered logs are delivered to Kafka as **empty**
events — zero-length payloads — so there is no gap.

**Procedure.**

Steps 1–11: standard ramp (verify Kafka, clear topics, start
LogGenerator-cmd, dedup, downstream, upstream, open gap reader). Generate
1000 logs at eps=1000.

1. Downstream LogGenerator receives ~500 of them (every other, by the
    filter in `upstream-airgap-23.properties`).
1. Dedup MISSING-REPORT lines show ~500 received, ~500 missing.
1. **Create a resend bundle with every gap:**

    ```bash
    docker compose --profile create run --rm create -- \
      config/testcases/create-23.properties \
      --resendFileName=./resend-all.json --limit=all
    ```

1. **Resend using the filter-aware config:**

    ```bash
    docker compose --profile resend run --rm resend -- \
      config/testcases/resend-23.properties \
      --resendFileName=./resend-all.json
    ```

    Statistics:

    ```text
    [INFO] STATISTICS: {"id":"Resend","received":1000,"sent":501,...}
    ```

    i.e. resend reads 1000 events but only forwards 501 — the ones that
    pass the input filter rules.

1. Verify dedup MISSING-REPORT now shows negative `delta_missing`
    (gap-close deltas) → `Total: 0 missing`.
1. Verify the gap topic shows 0 missing.
1. **Verify the clean topic.** Dump `dedup` to a file:

    ```bash
    bin/kafka-console-consumer.sh --topic dedup \
      --bootstrap-server kafka-downstream.sitia.nu:9094 \
      --consumer.config config/consumer.mtls.properties --from-beginning > result.txt
    ```

    `grep 10 result.txt` must find nothing (every TEST_* containing a `10`
    was filtered).

**What it proves.**

Filtered events do not create downstream gaps, and `resend` honours the
input-filter rules so filtered events are not re-sent either.

**Chain run (Docker).**

Same create/resend gap-closing mechanism as TC-14 (reused heavily —
[tc23-resend.sh](../env/tc23-resend.sh) is a near-clone of
[tc14-resend.sh](../env/tc14-resend.sh)), plus the `inputFilterRules=deny:10`
content filter active on BOTH upstream and resend — **the committed
bare-metal `upstream-airgap-23.properties`/`resend-23.properties` had this
rule present but commented out**, meaning the committed config never
actually exercised REQ-38/REQ-39 even manually; enabled in the Docker
configs below.

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-23-docker.properties](../../config/testcases/upstream-airgap-23-docker.properties)
  — `deliverFilter=2,4,6` (real gaps, same as TC-14) **and**
  `inputFilterRules=deny:10` (payload cleared to empty but still sent —
  no gap — for anything containing "10").
* [resend-23-docker.properties](../../config/testcases/resend-23-docker.properties)
  — same `inputFilterRules=deny:10`, the actual new claim over TC-14:
  resend must apply the same filter when replaying gapped content, not
  resurrect it in full.
* [create-23-docker.properties](../../config/testcases/create-23-docker.properties),
  [dedup-23-docker.env](../../config/testcases/dedup-23-docker.env),
  [upstream-lg-23-docker.properties](../../config/testcases/upstream-lg-23-docker.properties),
  [downstream-lg-23-docker.properties](../../config/testcases/downstream-lg-23-docker.properties)
  — plaintext Docker variants, same shape as TC-14's.

**Known limitation, documented rather than silently tolerated:** the LG
sink's own gap/duplicate counters are informational only for this
testcase, not authoritative (see the caveat comment in
`downstream-lg-23-docker.properties`) — an input-filtered message arrives
with an empty Kafka VALUE but a non-empty KEY, and the sink's
`_(\d+)$` regex (anchored to end-of-line) falls back to matching the
KEY's own trailing offset digits when VALUE is empty, which is an
unrelated number sequence from LogGenerator's own `TEST_N` counter. The
real pass/fail is [verify-tc23.sh](../env/verify-tc23.sh):

| Check | Expected |
| --- | --- |
| Dedup reports with negative `delta_missing` | > 0 (a gap genuinely closed) |
| Dedup last-cycle `total_missing` | <= 5 (closed by resend; same tail-boundary allowance as TC-14) |
| Dedup last-cycle `total_received` | > 0 |
| Clean topic (`dedup`) messages scraped directly via `kafka-console-consumer` | > 0 |
| Clean topic VALUEs containing "10" | **0** — the actual test of REQ-38/REQ-39: neither upstream's original filtering nor resend's gap-fill may leak filtered content |

Validated passing 3 consecutive runs (0 leaked values each time).
Confirmed no regression on TC-14 (shares the create/resend mechanism).

---

## TC-24 — TLS 1.3 / mTLS over TCP

Verify that:

* TLS 1.3 can be used.
* mTLS can be used.
* Two senders can share one receiver with mTLS.
* One-way (server-only) authentication can be used.
* Downstream can be configured for encrypted-only, cleartext-only, or (as
  per REQ-42) *either but not both at once*.
* Certificates and keys can be rotated with SIGHUP without packet loss.

* Covers: REQ-41, REQ-42, REQ-43, REQ-44, REQ-47
* Implemented in: 0.1.12-SNAPSHOT
* Runner: `./run-testcase.sh 24` (optionally `dual` for the two-sender
  variant)

**Setup.**

Random-source upstream, cleartext mode first:

* `config/downstream.properties` — cleartext UDP receiver.
* `config/upstream.properties` — cleartext upstream.

Then TLS variants:

* `config/downstream-tls.properties` — TLS 1.3 TCP listener, requires client
  cert, verifies the CN with a regex.
* `config/upstream-tls.properties` — upstream over mTLS (client cert).
* `config/upstream2-tls.properties` — second upstream.
* `config/upstream-tcp.properties` — plain TCP upstream for the "connection
  is accepted but handshake fails" test.

**Procedure.**

**Part A — cleartext baseline.**

1. Start cleartext downstream:

   ```bash
   go run src/cmd/downstream/main.go config/downstream.properties
   ```

1. Start cleartext upstream:

   ```bash
   go run src/cmd/upstream/main.go config/upstream.properties
   ```

   Downstream prints `UDP listener starting on 0.0.0.0:1234 with 10 workers`
   and random messages begin to arrive.

**Part B — mTLS, two clients.**

1. Stop everything from Part A. Start the TLS downstream:

   ```bash
   go run src/cmd/downstream/main.go config/downstream-tls.properties
   ```

   `TLS TCP listener started on 0.0.0.0:1234`.

1. Start a **cleartext** upstream aimed at the TLS port. It succeeds in
   opening a TCP socket but the TLS handshake fails. Downstream logs:

   ```text
   [DEBUG] Starting handshake with 127.0.0.1:51799
   [WARN]  Handshake failed from 127.0.0.1:51799: tls: first record does not look like a TLS handshake
   ```

   Confirms REQ-42 — downstream rejects un-encrypted traffic.

1. Stop that upstream. Start the TLS upstream:

   ```bash
   go run src/cmd/upstream/main.go config/upstream-tls.properties
   ```

   Even though the config requests TLS 1.2 the server forces 1.3.
   Representative upstream log (stop upstream briefly to catch the TLS
   handshake lines):

   ```text
   [INFO] TCP TLS configured (mTLS=true, cipherSuites="TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,...")
   [DEBUG] [TLS upstream] Handshake complete, peer certs: 1, TLS 1.3 / TLS_AES_128_GCM_SHA256
   [DEBUG] [TLS upstream] Server cert subject: CN=nu.sitia.airgap.downstream-1,O=SITIA.nu,C=SE
   [INFO]  [TLS upstream] Authenticated server CN "nu.sitia.airgap.downstream-1" (pattern "^nu\\.sitia\\.airgap\\.downstream-[0-9]+$")
   [INFO] Connected to TCP server at 127.0.0.1:1234
   ```

   Downstream similarly authenticates the client's CN.

1. Start a second upstream with `upstream2-tls.properties`. Both clients
   should now be delivering messages concurrently. Downstream logs
   authentication for both CNs
   (`nu.sitia.airgap.upstream-1`, `nu.sitia.airgap.upstream-2`).

**Part C — one-way (server-only) authentication.**

1. Stop everything. Start the TLS downstream with the client-CN check
   disabled:

   ```bash
   go run src/cmd/downstream/main.go config/downstream-tls.properties --tcpTLSClientCNRegex=""
   ```

1. Start the TLS upstream; downstream now accepts the handshake with any
   client cert in the CA chain and does not reject by CN.

**Part D — SIGHUP rotation.**

1. Stop everything. Use the *binaries* (not `go run`) so Go does not
   intercept SIGHUP. Start downstream with `downstream-tls.properties`.

1. Prepare writable copies of the cert files:

   ```bash
   cp certs/upstream.crt ./tmp/upstream.crt
   cp certs/upstream.key ./tmp/upstream.key
   cp certs/upstream.key.pw ./tmp/upstream.key.pw
   ```

1. Start the upstream pointing at the writable copies:

   ```bash
   ./target/<arch>/upstream config/upstream-tls.properties \
     --tcpTLSCertFile=./tmp/upstream.crt \
     --tcpTLSKeyFile=./tmp/upstream.key \
     --tcpTLSKeyPasswordFile=./tmp/upstream.key.pw
   ```

1. Overwrite with a second certificate, then SIGHUP:

   ```bash
   cp certs/upstream2.crt ./tmp/upstream.crt
   cp certs/upstream2.key ./tmp/upstream.key
   cp certs/upstream2.key.pw ./tmp/upstream.key.pw
   kill -HUP "$(pgrep upstream)"
   ```

1. Upstream logs the reload:

   ```text
   [INFO] SIGHUP received: reopening logs with name  and reloading TLS certificates
   [DEBUG] [TLS upstream] ReloadTLSConfig: reloading TLS configuration
   ...
   [INFO] [TLS upstream] TLS certificates reloaded from ./tmp/upstream.crt; reconnecting with new cert
   ```

   Downstream re-authenticates the new client CN. No packets lost in
   transit.

**What it proves.**

TLS 1.3 is used end-to-end, mTLS works for several concurrent clients,
regex-based CN authorisation works, both one-way and mutual authentication
modes are supported, and both certificate and key can be rotated via SIGHUP
without packet loss. (Go's TLS 1.3 implementation does not expose cipher
selection; the three available suites are all NIST-approved — see
`docs/Encryption.md`.)

**Chain run (Docker).**

Automates Parts B, C, and D in full. Part A (cleartext baseline) is
skipped as redundant — already fully covered by TC-1/3/22.

Two new reusable runner primitives, added for this testcase but generally
applicable:

* **`PRE_UP_SCRIPT`** (new manifest knob in
  [run-testcase.sh](../env/run-testcase.sh), parallel to
  `POST_DRAIN_SCRIPT` but running BEFORE `docker compose up -d`) — needed
  because [tc24-pre-up.sh](../env/tc24-pre-up.sh) seeds writable
  cert-rotation copies (`/airgap/tmp/tc24-rotate.{crt,key,key.pw}`) that
  `upstream-a` reads at its very first startup; a post-up hook would run
  too late.
* **`tc24-settle-timer`** (new service in
  [docker-compose.yml](../env/docker-compose.yml), same shape as TC-8/22's)
  — bounds the initial mTLS handshake settle time; all real testing
  happens in `POST_DRAIN_SCRIPT=`[tc24-tls-test.sh](../env/tc24-tls-test.sh).

**Bugs found and fixed along the way:**

* `upstream-a`'s compose service had no `../../tmp` volume mount at all
  (only `config` and `certs`, both read-only) — needed for the
  cert-rotation files. Added (read-write, harmless for every other
  testcase, which never touches it).
* A genuinely surprising bash quirk, discovered via this testcase's
  `PRE_UP_SCRIPT` hitting an unbound-variable reference during
  development: a `VAR="$unbound_var" command` prefix-assignment, when
  `$unbound_var` is unset under `set -u`, aborts the script non-
  interactively but does **not** propagate its exit status to `$?` as
  seen by the `EXIT` trap — `cleanup_on_exit` saw `exit_code=0` and the
  chain silently reported **PASS** despite the fatal error. Root-caused
  to `PROJECT_NAME` being referenced (via the new `PRE_UP_SCRIPT` hook)
  before it was defined; fixed by moving its definition earlier. Left a
  comment on `cleanup_on_exit` documenting the quirk for future hook
  authors, since it's a real fragility (any future unbound-variable
  reference in a `VAR=val` prefix position anywhere in the hook-invocation
  code could silently mask a failure the same way).

tc24-tls-test.sh's phases (all using
[report_check](../env/lib/report.sh) assertions — these ARE the pass/fail
for this testcase; the generic sent/received/duplicate verdict is a
trivial marker-line pass, same as TC-22, not authoritative):

| Phase | Check |
| --- | --- |
| B | upstream-a authenticated downstream's server CN |
| B | downstream authenticated upstream-1's client CN |
| B | raw-bytes probe at the TLS port → downstream logs a handshake failure AND stays running |
| B | upstream-b (second concurrent mTLS client, different CN) also authenticates |
| C | downstream recreated with `tcpTLSClientCNRegex=""` → authenticates "by CA chain only", no handshake failures |
| D | downstream restored to CN-required; cert files overwritten with upstream2's cert/key; SIGHUP |
| D | upstream-a logs "TLS certificates reloaded" |
| D | downstream re-authenticates the NEW (rotated) client CN |
| D | downstream's `Random message N` sequence across the WHOLE rotation window has zero gaps — proof nothing was lost |

Validated passing 3 consecutive runs (identical results each time — gap
check always showed the same 99-value contiguous range). Confirmed no
regression on TC-1 (upstream-a's new volume mount) and TC-22 (shares the
settle-timer pattern).

---

## TC-25 — `SO_RXQ_OVFL` kernel drop counter

Verify that the downstream reports the Linux-kernel UDP overflow counter
(packets dropped by the kernel because downstream could not keep up) in its
statistics so you can distinguish kernel-dropped packets from air-gap-
dropped ones.

* Covers: REQ-49
* Implemented in: 0.1.12-SNAPSHOT
* Platform: **Linux only** (`SO_RXQ_OVFL` is a Linux socket flag).
* Runner: `./run-testcase.sh 25`

**Setup.**

Two downstream configs:

* `downstream-airgap-25.properties` — `SO_RXQ_OVFL` disabled (default).
* `downstream-airgap-25b.properties` — `SO_RXQ_OVFL` enabled and
  `logFileName=./tmp/downstream-25b.log` with `logLevel=DEBUG`.

**Procedure.**

**Negative control.**

1. Start downstream without the counter:

   ```bash
   go run src/cmd/downstream/main.go config/testcases/downstream-airgap-25.properties
   ```

1. Start upstream:

   ```bash
   go run src/cmd/upstream/main.go config/testcases/upstream-airgap-25.properties
   ```

   Downstream prints statistics. Verify `SO_RXQ_OVFL` is **not** in the
   JSON:

   ```text
   [INFO] STATISTICS: {"cache_entries":0,"eps":1,"id":"Downstream_25","interval":10,"kafka_status":"running","received":10,"sent":10,...}
   ```

**Positive control.**

1. Stop both and start downstream with the counter enabled:

   ```bash
   go run src/cmd/downstream/main.go config/testcases/downstream-airgap-25b.properties
   ```

1. In another terminal:

   ```bash
   tail -f tmp/downstream-25b.log | grep SO_RXQ_OVFL
   ```

   Statistics now include both `SO_RXQ_OVFL` (delta) and
   `SO_RXQ_OVFL_TOTAL`:

   ```text
   [INFO] STATISTICS: {"SO_RXQ_OVFL":0,"SO_RXQ_OVFL_TOTAL":0,"cache_entries":0,"eps":1,...}
   ```

1. Blast the receiver (`--eps=-1` means "as fast as possible"):

   ```bash
   go run src/cmd/upstream/main.go config/testcases/upstream-airgap-25.properties --eps=-1
   ```

   Watch the counter grow if downstream cannot keep up.

**What it proves.**

The kernel UDP overflow counter is exposed in the statistics log, so loss
caused by the kernel can be told apart from loss caused by air-gap itself.
`SO_RXQ_OVFL` has a small CPU cost and is only enabled when configured.

**Chain run (Docker).**

"Linux only" per the manual procedure note above — but every container in
this Docker rig IS Linux regardless of host OS (Docker Desktop runs a
Linux VM on macOS/Windows too), so this is fully chain-automatable despite
the platform restriction. No Kafka/LogGenerator in this testcase's data
path (`source=random` upstream, `target=cmd` downstream, same shape as
TC-22/24) — `tc25-settle-timer` just bounds the negative-control settle
window; all real testing happens in
[tc25-rxqovfl-test.sh](../env/tc25-rxqovfl-test.sh) (`POST_DRAIN_SCRIPT`).

Config files (all under [config/testcases/](../../config/testcases)):

* [upstream-airgap-25-docker.properties](../../config/testcases/upstream-airgap-25-docker.properties),
  [downstream-airgap-25-docker.properties](../../config/testcases/downstream-airgap-25-docker.properties)
  — negative control (`enableRxqOvfl=false`, the default).
* [downstream-airgap-25b-docker.properties](../../config/testcases/downstream-airgap-25b-docker.properties)
  — positive control (`enableRxqOvfl=true`). The bare-metal `25b` file
  this is modeled on is referenced throughout the manual procedure above
  but was **never actually committed** — created here.
* [upstream-airgap-25-blast-docker.properties](../../config/testcases/upstream-airgap-25-blast-docker.properties),
  [downstream-airgap-25c-docker.properties](../../config/testcases/downstream-airgap-25c-docker.properties)
  — the bonus "blast the receiver" stress phase (`eps=-1`). `target=null`
  (not `cmd`) here specifically — at "as fast as possible" throughput
  `target=cmd`'s one-print-per-message behavior produced **5.6 million**
  log lines in a 14s window on first attempt, which is pure waste (ballons
  docker's log storage for zero benefit) since the `STATISTICS` line this
  phase actually checks prints regardless of output target.
  `target=null` ("for performance testing" per
  `src/downstream/downstream.go`) discards per-message output while
  `SO_RXQ_OVFL` tracking — which happens at the UDP socket layer in
  `src/udp/receiver.go`, upstream of and independent from the output
  target — is completely unaffected.

[tc25-rxqovfl-test.sh](../env/tc25-rxqovfl-test.sh) checks:

| Check | Expected |
| --- | --- |
| Negative control: `STATISTICS` lines present | > 0 |
| Negative control: any mentioning `SO_RXQ_OVFL` | **0** |
| Positive control (downstream recreated with `enableRxqOvfl=true`): `STATISTICS` lines present | > 0 |
| Positive control: `STATISTICS` lines with `SO_RXQ_OVFL` key | > 0 |
| Positive control: `STATISTICS` lines with `SO_RXQ_OVFL_TOTAL` key | > 0 |
| Bonus blast (`eps=-1`): max `SO_RXQ_OVFL` delta observed | informational only — host/container-resource-dependent, doesn't affect pass/fail |

Validated passing 3 consecutive runs. The bonus blast check is
genuinely non-deterministic by design: one run triggered real kernel
drops (observed delta: 89260, with the earlier `target=cmd` blast
variant), later runs (with `target=null`, which processes each packet
fast enough to often avoid overflowing the kernel buffer at all) did not
— both outcomes are expected and neither fails the testcase, since
REQ-49's actual claim (the counter is exposed when enabled) is already
proven unconditionally by the positive/negative control checks above.
Confirmed no regression on TC-22/24 (share the settle-timer and
force-recreate patterns).

---

**TC-16 now also has chain-run automation**, with a delivery verdict rather
than a throughput threshold. `./run-testcases.sh`
with no arguments runs the full suite.

## TC-26 — Production configuration warning acceptance tests

* Covers: REQ-50
* Status: **Implemented**.
* Runners: Unit/subprocess lifecycle tests plus `tests/env/run-testcases.sh 26`
  for the Docker upstream/downstream red-thread smoke. The unit tests need no
  Docker; the Docker smoke needs no Kafka, LogGenerator, Java, or certificates.
* Scope: Upstream, downstream, create, resend, and Java dedup only.

The rollout scenario is a previously verified test environment copied into
production without changing its configuration. Warnings identify risks for
review, not a universal definition of an invalid production deployment.

### Initial warning catalog

Each row requires one warning for its setting when its condition applies.
Threshold comparisons are strict: equality at a stated floor is not warned.

| Application | Setting / condition | Production risk |
| --- | --- | --- |
| All four Go applications | `logLevel=DEBUG` or `TRACE` | High log volume; debug logs may expose event data |
| Upstream/downstream/resend | `logStatistics=0` | Delivery/loss counters are not periodically visible |
| Upstream | `source=random` | Synthetic traffic rather than real Kafka input |
| Upstream | non-empty `deliverFilter` | Intentionally skips some events; complementary senders must cover them |
| Upstream | `transport=tcp` and `tcpRetryTimes>0` | Stops retrying after downstream outage; messages may be lost |
| Upstream | active Kafka input without `caFile` | Kafka connection is plaintext |
| Upstream | UDP with `udpAuthEnabled=false`, or TCP without `tcpTLSEnabled` | Transport payloads are plaintext |
| Downstream | `target=cmd` or `null` | Console-only output or discarded events, not Kafka delivery |
| Downstream | active Kafka output without `caFile` | Kafka connection is plaintext |
| Downstream | `transport=tcp` without `tcpTLSCertFile` | TCP listener is plaintext |
| Downstream | TLS TCP listener with `tcpTLSClientAuth=none` or `allow` | Client authentication is not mandatory |
| Downstream | `channelBufferSize<16384` | Small queue increases backpressure/drop risk |
| Downstream | UDP `rcvBufSize<4194304` | Small requested socket buffer increases overflow risk |
| Downstream | UDP `readBufferMultiplier<16` | Reduced receive-buffer headroom |
| Downstream | `maximumDecompressSize<1048576` | Larger legitimate decompressed events are rejected |
| Create/resend | active Kafka connection without `caFile` | Kafka connection is plaintext |
| Java dedup | `WINDOW_SIZE<1000` | Windows roll quickly; old arrivals may bypass deduplication |
| Java dedup | `MAX_WINDOWS<500` | Short retained history; delayed resends may bypass deduplication |
| Java dedup | effective `state.dir` under `/tmp` or `/var/tmp` | Temporary local state may be removed, requiring restoration |
| Java dedup | effective `num.standby.replicas=0` | No warm standby state for failover |
| Java dedup | effective `security.protocol=PLAINTEXT` or `SASL_PLAINTEXT` | Kafka transport is unencrypted, even if SASL authenticates |

The dedup floors use the [FAQ's 500,000-offset example](../../docs/FAQ.md).
Warn for either small dimension even if a large other dimension compensates:
these are explicit review heuristics. Include the retained offset capacity in
the risk explanation; calculate it without 32-bit overflow.

### Settings reviewed without fixed warning thresholds

Worker counts, batch size, payload size/MTU, event rate limits, compression
thresholds, partition translations/ranges, resend date/offset ranges,
retry/commit/persistence/report intervals, fail-fast, and memory/reassembly
limits depend on throughput, packet sizes, topology, and retention policy.
Do not label their valid values unsafe based solely on arbitrary cutoffs.
`limit=first` is a valid production setting: create finds the first missing gap
in each partition, and resend replays from that offset onwards, not just that
single offset. It must not trigger a production warning.
Intentional input-content filters and redundant delivery filters require
deployment-wide coverage review; warn about configured delivery sampling
without claiming it is necessarily a mistake.

Authenticated UDP is opt-in with `udpAuthEnabled` and must be configured
consistently on sender and receiver; do not infer the security mode from
key-file names. `SO_RXQ_OVFL` is
not inherently unsafe and must not trigger a warning. A configured CA is
not proof of certificate validity or strong TLS policy. Certificate expiry,
permissions, and deployment workload sizing need separate operational checks.
Java logging is not a dedicated application environment setting; do not add
a fictional `LOG_LEVEL` knob in this first catalog.

### Executable unit acceptance contract

Go: `TransferConfiguration.WarnProductionConfiguration(phase string)`, with
either value or pointer receiver. Java: package-visible static
`PartitionDedupApp.warnProductionConfiguration(Properties effective, String phase)`.
The Java properties use resolved keys `WINDOW_SIZE`, `MAX_WINDOWS`,
`state.dir`, `num.standby.replicas`, and `security.protocol`.

Each warning is one log event with this searchable envelope:

```text
[WARN] [PRODUCTION-CONFIG] phase=startup setting=MAX_WINDOWS value=5 risk=...
```

For Java the logging framework supplies WARN severity. The message envelope
is the same; the message itself need not contain a duplicate `[WARN]`.
The risk must contain an explanation, not an empty placeholder.

Tests cover every catalog row, boundary/equality controls, inactive paths,
combined risks (no missing or duplicate warnings), startup/shutdown phase
parity, repeated evaluations, configuration immutability, and warning
visibility above WARN without changing the log threshold. Absence of the
required method is an explicit test failure, never a skipped or passing test.

From the repository root:

```bash
go test ./src/upstream ./src/downstream ./src/create ./src/resend -run ProductionWarnings -count=1
mvn -f java-streams/pom.xml -Dtest=ProductionConfigurationWarningsTest test
```

Both commands include subprocess lifecycle checks. The Docker smoke below
participates in the chain separately; it does not replace these complete
catalog and multi-application checks.

### Docker red-thread smoke

From `tests/env`, build current Linux binaries for the Docker architecture
and run:

```bash
make -C ../.. build-go              # Linux AMD64
# On ARM64 Docker hosts instead: make -C ../.. build-go-linux-arm64
# Set AIRGAP_BIN_DIR=../../target/linux-arm64 in .env for ARM64.
./run-testcases.sh 26
./run-testcase.sh 26 -pause
```

[26.env](../env/testcases/26.env) selects
[tc26-production-warnings-test.sh](../env/tc26-production-warnings-test.sh),
which runs [docker-compose.tc26.yml](../env/docker-compose.tc26.yml) in an
isolated unique project without host ports or shared-stack teardown.
See the shared [environment prerequisites](../env/README.md#prerequisites)
for build/architecture selection. This case requires only current Linux
upstream/downstream binaries and Docker Compose: no Kafka, certificates,
LogGenerator, or Java build. Its deliberately non-production settings are
warning fixtures, not a production deployment example.

| Phase | Required evidence |
| --- | --- |
| DEBUG startup | Upstream warns exactly once for DEBUG, disabled statistics, synthetic source, and plaintext TCP; downstream warns exactly once for DEBUG, disabled statistics, console target, and plaintext listener. Every warning has WARN severity and a nonempty risk. |
| DEBUG delivery | At least five distinct real application messages reach downstream despite the warning settings. |
| SIGTERM shutdown | Each application exits zero within 30 seconds; startup/shutdown warning sets match exactly, and the shutdown warning block is final output. |
| ERROR environment override | Fresh containers override file DEBUG settings with ERROR; no stale DEBUG warning, but all remaining production warnings still appear at WARN. At least five distinct messages are delivered. |
| SIGINT shutdown | Both applications exit zero within 30 seconds and repeat the exact effective warning sets as final output. |

Safe TCP queue/decompression floors and infinite retry configuration must
not produce additional warnings. Fresh containers isolate the two runs.
Any missing, duplicate, extra, malformed, or late warning/output fails the
test with a nonzero result and service logs. Delivery has a 30-second deadline.
Normal completion removes the isolated stack and temporary log captures.
`-pause` retains final **stopped** containers for inspection, since the
shutdown block cannot be tested while processes remain running.
The runner prints inspection and teardown commands. Split-machine roles and
extra profiles are unsupported.

[test-production-warnings.sh](../env/test-production-warnings.sh) checks the
shared [warning validator](../env/lib/production-warnings.sh) against valid
fixtures and rejects missing phases, unexpected values, duplicates, wrong
severity, empty risk, out-of-order phases, and output after shutdown:

```bash
bash ./test-production-warnings.sh
```

This red-thread smoke verifies Linux Docker upstream/downstream lifecycle,
not Java dedup/create/resend or the exhaustive warning catalog.

### Lifecycle acceptance

1. Start each application with multiple risk settings and valid dependencies.
   Verify exactly one startup warning per setting as the final events from
   configuration checking. Override a file risk via environment/CLI with a
   safe value; verify no stale-file warning.
2. Stop each daemon with SIGTERM and SIGINT. Also let create/resend finish
   normally and let dedup terminate via its orderly fail-fast path.
3. After all workers, Kafka clients, transports, final statistics, and
   shutdown hooks finish, verify the shutdown warning block is the final
   application log block, occurs once, and matches the effective settings.
   Include both file and stderr logging.
4. Repeat with no catalog risks: neither lifecycle phase emits production
   warnings. Delivery, configuration, exit codes, and log level are unchanged.
5. Use ERROR/FATAL thresholds: production warnings remain visible at WARN.
   Concurrent cleanup must not write application logs after the warning block.

Automated subprocess tests verify SIGINT/SIGTERM for the Go daemons, normal
completion and SIGINT/SIGTERM for create/resend, and file logging for all four
Go applications. They compare startup/shutdown warning sets and reject any
application log after the final warning block. Kafka access uses test adapters;
the Go daemon tests use real local UDP sockets. A TCP cleanup regression checks
that idle connections are closed and their handlers joined.

Java subprocess tests verify SIGTERM during startup and fail-fast termination
against an unavailable local broker, preserving the fail-fast failure exit code.
The JVM hook waits for main lifecycle cleanup and owns logger shutdown so Log4j
cannot close before the final warning block. These checks do not replace a
Kafka-backed delivery/rebalance integration run or Linux runtime verification.

---

## TC-27 — Pinned TLS provisioning, reload, rotation, and revocation

* Covers: REQ-51.01 through REQ-51.16; REQ-35 idle-connection regression.
* Status: **First, lifecycle, and core rotation batches implemented / partial REQ-51 acceptance**.
  An isolated Docker red-thread smoke test is available through
  `tests/env/run-testcase.sh 27` and can participate in the Docker chain.
* Runners: Go unit tests for parsing/policy/state transitions,
  local TCP/TLS integration tests, subprocess SIGHUP/restart tests, and the
  Docker end-to-end pinned-delivery/rejection smoke test below.
* Scope: Upstream/downstream TCP TLS, not Kafka TLS or UDP/diode transport.

### Docker red-thread smoke

Run from `tests/env`:

```bash
make -C ../.. build-go              # Linux AMD64
# On ARM64 Docker hosts instead: make -C ../.. build-go-linux-arm64
# Set AIRGAP_BIN_DIR=../../target/linux-arm64 in .env for ARM64.
./run-testcase.sh 27
./run-testcase.sh 27 -pause
```

See the shared [environment prerequisites](../env/README.md#prerequisites)
for Linux architecture/build selection. Only current Linux upstream/downstream
binaries and Docker Compose are needed; no Kafka, Java, LogGenerator, host
OpenSSL, or CA certificates are required. The data path is `source=random`
through mutually pinned TLS 1.3 to `target=cmd`.

[tc27-pinned-tls-test.sh](../env/tc27-pinned-tls-test.sh), selected by
[27.env](../env/testcases/27.env), uses
[docker-compose.tc27.yml](../env/docker-compose.tc27.yml) and the
[upstream](../../config/testcases/upstream-pinned-27-docker.properties) /
[downstream](../../config/testcases/downstream-pinned-27-docker.properties)
configurations. Each run generates two client and two server identities
using repeated real binary `--generate-tls-key` commands with
`--json-file-dir`. The generated `client-1.json` and `server-1.json` entries
are installed unchanged with mode 0600 into the opposite side's trust
directory; no hand-written JSON or PEM-to-JSON conversion is used.
All four generated JSON entries must exist and be nonempty. Only the first
public identity from each side is provisioned: `client-2.json` and
`server-2.json` remain in separate provisioning directories so their keys
stay untrusted for the rejection phases.

| Phase | Required evidence |
| --- | --- |
| Trusted A/S | Generated JSON peer names (`client-1` and `server-1`) and exact SPKI fingerprints authenticate on both sides, TLS 1.3, and at least five distinct application messages received by downstream. |
| Idle A/S | Pause upstream twice for seven seconds each, without stopping either endpoint. After each unpause, downstream receives at least five additional distinct messages. Both logs must show exactly one connection, no repeated connection summaries, no TCP read errors, and no failed send attempts. |
| Unknown client U/S | Downstream explicitly rejects U's fingerprint; no received application messages during the rejection window; both services remain running. |
| Trusted A/unknown server U | Upstream explicitly rejects U's fingerprint; no received application messages during the rejection window; both services remain running. |
| Restore A/S | Fresh exact-fingerprint authentication and at least five distinct received messages prove recovery, not merely a successful dial/write. |
| Shared trust directory | Both containers mount one directory holding both roles; upstream ignores the `client` entry and downstream ignores the `server` entry; exact fingerprints authenticate and at least five distinct messages are received. |
| Upstream with only client entries | Upstream explicitly rejects the server's known fingerprint; no received application messages; both services remain running. |
| Downstream with only server entries | Downstream explicitly rejects the client's known fingerprint; no received application messages; both services remain running. |
| Restore per-side directories | Delivery recovers again after the wrong-role phases, proving the ignored entries neither authorized nor corrupted trust. |

Recreated containers provide fresh per-phase logs, avoiding old positive
evidence contaminating negative or recovery checks. Positive/log conditions
have 30-second deadlines; negative no-delivery windows last three seconds
after explicit rejection. Failures return nonzero and include service logs.
A unique Compose project and temporary owner-only fixtures avoid disturbing
the shared test environment. Fixtures are removed after teardown, unless
`-pause` retains a successful run for inspection. This smoke test covers
TC-27.01–03 in part, not the complete reload/rotation/aging/fault matrix.
Each endpoint mounts only its own private identity directory and the opposite
peer's public trust directory. With `-pause`, all assertions still run and
the runner prints the exact project/fixture inspection and teardown commands;
remove retained private-key fixtures afterward. Split-machine roles and
extra profiles are unsupported. The test also participates in
`./run-testcases.sh 27` or a range containing 27.

### Idle-connection regression

The idle phase was confirmed failing before the 0.1.17.2 correction:
downstream logged `TCP read error ... i/o timeout` after five idle seconds,
and upstream reconnected after each pause. Successful delivery alone would
miss this bug, so the Docker verdict also requires connection reuse.
Container pause support is required for this phase.

[tcp_idle_test.go](../../src/downstream/tcp_idle_test.go) additionally tests
plain TCP, CA-mTLS, and mutually pinned TLS against the actual receiver:

* Deliver a frame, idle for six seconds, then deliver another exact frame
  on the original connection.
* Begin a frame after four idle seconds and finish two seconds later.
  Completion must use a fresh five-second frame deadline, not the remaining
  idle-poll deadline.
* Send an incomplete header or payload. Downstream must close it after the
  five-second frame timeout without delivering a partial message.

Run these regressions and the existing idle-shutdown check from repository root:

```bash
go test -race ./src/downstream -run '^TestTCP(ConnectionSurvivesIdleBetweenMessages|IncompleteMessageStillTimesOut|MessageDeadlineStartsAfterIdle)$|^TestProductionWarningsCleanupClosesIdleTCPConnections$' -count=1
```

### Common setup and evidence

Prepare a server identity S, client identities A and B, replacement keys
A2 and S2, and an untrusted identity U. Keep private keys local to their
owners. Provision both directions independently. Use separate temporary
configuration/trust directories, real TLS connections, and deterministic
test synchronization rather than fixed sleeps. Run reload/revocation tests
with both full handshakes and TLS session resumption enabled.

Record authentication outcomes, active peer/key counts, fingerprints,
connection closures, persistence results, process exit codes, and lifecycle
logs. A TLS success requires completing the handshake and successfully
exchanging application data; a connect/write alone is insufficient.
For transfer tests, record source and sink event IDs and explicitly count
missing and duplicate events. Failures must surface, not become skipped
tests or success-shaped fallbacks.

The subcase numbers correspond directly to REQ-51 subitems.

| Subcase | Procedure | Expected result |
| --- | --- | --- |
| TC-27.01 | Run existing CA-based TLS/mTLS cases. Run mutually pinned A/S with no CA. Try unknown mode, mixed endpoint modes, CA-only keys in pinned mode, conflicting settings, missing required trust, and optional client-auth in pinned mode. | Existing CA behavior remains compatible; pinned A/S authenticates; invalid combinations fail explicitly with no authentication/plaintext fallback. |
| TC-27.02 | Invoke generation for one set and several sets on each endpoint. Independently parse outputs, compare SPKI fingerprints, prove key-pair correspondence, and inspect permissions. Repeat into occupied paths; inject write failure and unsupported algorithms. | Distinct valid key-sets, canonical matching fingerprints and usable TLS wrappers. Private files are owner-only. No silent overwrite or false success; no private material in output. |
| TC-27.03 | Copy only public export/fingerprint A to S and S to A. Independently recompute fingerprints. Alter just the fingerprint, then just the key. Verify voice-readable display is identical at both ends. | Valid entries load; mismatched pairs fail. Document that replacing both consistently is not detected by a local hash check and requires independently authenticated provisioning. Private keys never leave owners. |
| TC-27.04 | Authorize A/A2 under one client identity and B under another; authorize S/S2 on upstream. Exercise each pair. Add identical duplicates, conflicting identity bindings, and wrong-role entries. | Both overlap keys inherit the same identity/permissions; peers remain distinct; wrong-role entries are ignored (the peer is denied, as with an empty store) so one shared directory can hold both roles, while conflicting entries are rejected. Duplicate entries do not duplicate authorization. Exactly one configured client identity key is active. |
| TC-27.05 | Stage a partial entry under an ignored name, copy/rename the complete entry into place, and attempt authentication before and after SIGHUP. Repeat for removal. | Staging files are ignored. Trust changes only after successful explicit reload. Ordinary file-copy/rename operations suffice; no management API is required. |
| TC-27.06 | Modify each endpoint's file settings and reload; verify environment/CLI precedence. Test unreadable/malformed config, missing directory, mismatched key pair, malformed trust entry, authentication-mode change, and unsupported runtime setting changes. Reload a valid empty peer directory. | One atomic candidate activates or the prior snapshot remains unchanged with an explicit error. Startup rejects invalid input. Empty valid directory denies all peers and revokes prior trust; missing/unreadable directory is a failure, not an empty store. |
| TC-27.07 | Connect U, a CA-signed but unpinned key, a same-CN different key, and a copied certificate without its private key. Replace an authorized certificate wrapper while keeping its SPKI; vary wrapper names/issuer/dates. Test weak/unsupported algorithms and expired explicit trust authorization. | Only authorized keys with proof of private-key possession authenticate. Wrapper changes do not alter pin identity; names/issuer/dates do not replace trust. Crypto policy and configured trust-entry expiry remain enforced. |
| TC-27.08 | Manually add A2 and reload S, then select A2 in A's config and SIGHUP A. Verify fresh A2 authentication, then remove A. Repeat server rotation S to S2 with upstream overlap pins. Transfer numbered events throughout. | Rotation completes without process restart; both keys work during overlap. Removed keys fail after reload. Queued work is not intentionally discarded; source/sink missing/duplicate counts are reported, not inferred from TLS success. |
| TC-27.09 | Change upstream active key to preauthorized A2; capture the structured exchange over the old authenticated connection. Reject fingerprint mismatch, invalid new-key possession proof, wrong identity, missing old key, and an unauthenticated announcement. Inject matching audit-log text without a packet. | Valid preauthorized replacement is acknowledged and used on a new connection. Invalid requests and log text cannot change trust; failed reload/rotation retains the old active identity and reports failure. No private key is transmitted. |
| TC-27.10 | Request unprovisioned A2 with automatic rotation omitted/disabled, then enabled. Attempt cross-client, permission-escalating, and untrusted initial-pairing requests. | Default/disabled policy rejects without changing disk or memory. Enabled policy accepts only the authenticated client's replacement under existing permissions. Initial pairing cannot bootstrap itself. |
| TC-27.11 | Interrupt each rotation step: upstream key persistence, downstream entry write/rename/durability, snapshot activation, acknowledgment, client switch. Simulate disk-full/read-only failure and dropped acknowledgment; restart both sides and retry. Replay old requests and race two distinct replacements. | No success before durable installation/activation; no premature client switch. Old keys remain available for recovery. Retries are idempotent; no duplicate authorization, identity changes, revoked-key resurrection, or silent competing-rotation overwrite. Disk and active trust converge after recovery. |
| TC-27.12 | Remove A while its connection is active and while a handshake is paused at the authorization boundary; SIGHUP S. Attempt full and resumed A connections and A-authorized rotation. Keep A2/B authorized. Repeat removal of S on upstream. Remove an automatically installed pin and restart. | Revoked-key connections close; in-progress, full, and resumed authentication cannot preserve removed trust. Retained keys remain authorized. Revoked keys cannot rotate or resurrect themselves; disk removal remains effective after restart. |
| TC-27.13 | Test insecure permissions, public entry containing private material, symlink/path escape, malformed/oversized files and packets, unsupported keys, and incomplete staged files. Exercise each documented bound at limit-1, limit, and limit+1. | Valid bounded input works; invalid/excess input is rejected explicitly without partial activation, secret disclosure, or unbounded resource use. No outside-directory trust is loaded. |
| TC-27.14 | Capture generation/startup/reload/authentication/rotation/revocation output under configured logging thresholds. Search using distinctive private-key/passphrase/session-secret/payload sentinels. | Documented public identity/fingerprint/count/result events are observable; errors actionable. No secrets/payloads leak. Unknown fingerprints are logged as untrusted, not as authenticated peer identities. |
| TC-27.15 | Load 1,000 clients with two pins each; authenticate first/middle/last entries and unknown keys. Reload while handshakes, data transfer, and rotations run concurrently. Measure lookup/reload latency and memory against the approved budget; run race detection. | All 2,000 pins work with isolated identities; lookup is indexed; snapshots remain consistent; no races or unbounded growth. Published capacity is limited to measured conditions. |
| TC-27.16 | Review the approved configuration/file/wire/crypto/replay/limit specification, then run existing CA-based TCP and unaffected UDP/Kafka tests. Verify no UDP or server automatic-rotation support is advertised by TC-27. | Design decisions are explicit before code/tests are implemented. Existing interfaces remain compatible; scope and assurance claims match actual implementation and validation. |

### Protocol-extension acceptance specifications (partially executable)

These cases refine TC-27.09–16 for the approved direction: reuse existing
application framing and `TYPE_KEY_EXCHANGE`, preserve legacy `KEY_UPDATE#`,
and add a distinctly identified, versioned pinned-rotation payload subtype.
The detailed matrix is not wholly executable or claimed passing. The approved
core contract and implemented subset are documented in
[PinnedRotation.md](../../docs/PinnedRotation.md) and the third batch below.
Remaining fault hooks, request-rate/performance budgets, and optional expiry
need further decisions. Cases referencing such a limit use its approved
value once specified, not an invented threshold.

#### Setup and assertions

Use independently provisioned server S, clients A/B, replacement A2/A3,
and unknown U. Bind A/A2 to peer-a and B to peer-b; test automatic policy
omitted, explicitly disabled, and enabled independently. Run both real
applications with temporary administrator-visible trust directories and
persistent replay state. Record exact request/response bytes at the test
endpoint, independently verify new-key signatures, and inspect disk and
active authorization separately. Do not infer packet contents from logs.

For success, prove the acceptance belongs to the exact request and arrives
on the authenticated old-key connection only after durable installation
and activation. Then prove a fresh A2 handshake and application delivery.
For rejection, require an explicit bounded rejection for authenticated,
well-framed requests, unchanged trust/replay authorization, and continued
old-key service. Malformed/untrusted transport may be closed explicitly
instead of receiving an acknowledgment. Never equate timeout with rejection.
Restart tests must use the original persistent files, not rebuilt fixtures.

#### Framing, routing, and compatibility

| Case | Procedure | Expected result |
| --- | --- | --- |
| TC-27.09-P01 | Encode a pinned request, acceptance, and rejection with the existing formatter; independently decode header, ID, lengths, checksum, and versioned subtype. Deliver TCP bytes in arbitrary read boundaries and several coalesced frames. | Existing outer framing is preserved; each complete message is decoded exactly once. TCP read boundaries do not define messages. Responses use the same framing on the same TLS connection. |
| TC-27.09-P02 | Exercise supported single/multipart exchanges, or explicit rejection of multipart exchanges if the approved profile forbids them. Mix transfer frames with rotation frames. Try missing, duplicated, reordered, and cross-connection fragments from A/B, including identical claimed message IDs. | Only complete, valid, connection/identity-isolated exchanges reach authorization. No A/B fragment mixing, partial activation, or unbounded assembly. Transfer traffic remains independently routable. |
| TC-27.09-P03 | Send unknown versions/subtypes, truncated fields, inconsistent lengths, invalid encodings, duplicate/ambiguous fields, wrong message IDs, bad checksums, and trailing data. Recompute the frame checksum after tampering with signed fields. | Parsing fails explicitly and within bounds; checksum correctness cannot bypass signature verification. No legacy-handler fallback or trust mutation. |
| TC-27.16-P01 | Retired: the legacy unauthenticated UDP key-exchange and payload-encryption path was removed. Use TC-60 for authenticated UDP encryption. | No legacy UDP encryption compatibility is claimed. |
| TC-27.16-P02 | Send pinned request/acceptance/rejection subtypes over UDP, plaintext TCP, and CA-mode TLS. Send malformed or subtype-like UDP payloads. | Pinned rotation is accepted only on its supported TLS transport; UDP payloads cannot alter pinned trust or authenticated-UDP keys. Ordinary CA/TCP behavior still works. |
| TC-27.16-P03 | Ask for initial pairing or automatic server-key rotation using the pinned subtype. Run unaffected Kafka/UDP/CA regression tests. | Requests cannot bootstrap trust or rotate server keys automatically. Unsupported scope is explicit; existing interfaces and documentation remain compatible. |

#### Old-key authorization and new-key possession

| Case | Procedure | Expected result |
| --- | --- | --- |
| TC-27.09-A01 | Preprovision A2, retain A, select A2 in upstream configuration, and reload. Capture the exchange before client switch. Independently inspect the request and verify the signature. | Request is sent over A-authenticated TLS and contains version, rotation ID, identity binding, freshness, old/new fingerprints, new public key, and bound new-key proof. No private key is transmitted. Matching acceptance precedes fresh A2 use. |
| TC-27.09-A02 | Authenticate as A but claim peer-b, B's old fingerprint, a different new-key fingerprint, or another role. Try A2 already bound to peer-b. | Local identity is derived from A's authenticated key; cross-peer/role/conflicting bindings reject without changing either peer's authorization. |
| TC-27.09-A03 | Supply no signature, malformed signature, a signature by A/U instead of A2, or a valid A2 signature over a different request. Change each bound field individually after signing. | Only proof by the proposed new key over the approved complete request is accepted. Altered version, ID, peer, role, fingerprints, key, or freshness invalidates the proof. |
| TC-27.09-A04 | Present only A2's public key/certificate without private-key possession. Try unsupported/weak keys and mismatched SPKI/fingerprint pairs. | Public material alone never authorizes rotation; crypto profile and canonical SPKI validation apply before persistence. |
| TC-27.09-A05 | Remove/revoke A before submitting the request, during a paused authorization boundary, and after proof validation but before commit. Try full and resumed connections. | Commit rechecks current old-key authorization; revoked A cannot authorize A2. No success or resurrection is caused by stale handshake/request state. |
| TC-27.09-A06 | Delete or make the old local private identity unavailable before selection of A2. Inject matching acceptance/rotation audit-log text without a packet. | Upstream does not silently switch or derive authorization from logs. It reports failure and retains the active state where usable; loss of usable old identity requires independent recovery. |
| TC-27.10-A01 | Request unprovisioned A2 with automatic policy omitted and explicitly disabled. Repeat with manually preauthorized A2. | Unprovisioned A2 receives rejection with unchanged disk/memory. Preauthorized A2 can be confirmed without enabling automatic authorization. |
| TC-27.10-A02 | Enable policy and request valid A2 as A. Try permission-escalating claims, untrusted U, and B claiming A's identity. | Only A's own replacement inherits A's existing local identity/permissions. No remote privilege creation or untrusted pairing. Old-key compromise implications remain documented. |

#### Acknowledgments, replay, and durable recovery

| Case | Procedure | Expected result |
| --- | --- | --- |
| TC-27.11-D01 | Pause at entry write, file sync, atomic rename, directory sync, replay-state durability, and snapshot activation. At each boundary inspect wire output and attempt A2 authentication. | No acceptance before required persistence and activation complete. Upstream does not switch prematurely. Final acceptance identifies the exact request/new key; disk and active authorization agree. |
| TC-27.11-D02 | Send acceptance with wrong rotation ID/key/identity/version, malformed rejection, an unsolicited response, or a response on another connection. Interrupt the old connection before response; send a duplicate response after completion. | Only a matching response on the authorized exchange changes client state. Invalid responses report failure; duplicates are harmless, and disconnect/lost response leaves a recoverable old identity. |
| TC-27.11-D03 | Inject short writes, file/directory sync errors, rename failures, read-only storage, and disk-full at each persistent write. Fail upstream replacement identity persistence before sending. | No success-shaped fallback, acceptance, or premature client switch. Original files remain recoverable; partial state is reported and reconciled according to the approved recovery protocol. No request precedes durable local replacement identity. |
| TC-27.11-D04 | Terminate/restart at every boundary in D01, then after acceptance emission, acknowledgment receipt, and client activation. Drop the acceptance after downstream commit and retry the exact request on restart. | Recovery converges disk and active trust; old identity remains available. Identical retries are idempotent with no duplicate authorization. Lost acceptance does not strand the client or invent a second replacement. |
| TC-27.11-D05 | Replay a completed request before/after restart; reuse its rotation ID with changed bytes/new key. Race A2 and A3 requests for A. Race identical retries. | Same request is handled idempotently subject to current authorization; changed-content ID reuse and conflicting replacements reject explicitly. No silent overwrite of another pending rotation or permission change. |
| TC-27.11-D06 | Test approved freshness boundaries immediately inside, at, and outside validity; future requests, stale requests, clock changes, and cross-connection proof reuse. Restart between issuance and retry. | Approved freshness/binding rules are enforced with explicit errors. Durable retry rules are distinguished from arbitrary replay; clock changes cannot silently bypass authorization. |
| TC-27.12-D01 | Accept A2 automatically, delete its public entry, SIGHUP, and restart. Replay the original request/acceptance from A and A2, including cached sessions. Separately revoke A during pending exchange. | Removed trust is not resurrected by replay state, retries, or stale acknowledgments. Revoked keys cannot rotate. Reauthorization requires explicit administrator provisioning; retained peers remain usable. |
| TC-27.11-D07 | Transfer numbered source events during accepted, rejected, retried, and interrupted rotation; retain source records and sink results across reconnects/restarts. | Report produced, delivered, missing, and duplicate IDs explicitly. Retryable queued work is not intentionally discarded; TLS success alone is not a delivery verdict or exactly-once guarantee. |

#### Bounds, observability, and concurrency

| Case | Procedure | Expected result |
| --- | --- | --- |
| TC-27.13-P01 | Exercise approved frame, assembled exchange, field, signature, ID, per-peer pending-rotation, replay-store, and request-rate bounds at limit-1/limit/limit+1. Flood incomplete exchanges while B transfers normally. | Valid bounded input works; excess input fails explicitly before partial authorization/persistence. Memory/work remain bounded and peer limits do not silently become global permission changes. |
| TC-27.14-P01 | Capture request/acceptance/rejection/retry/recovery/revocation events at every supported logging threshold. Include distinctive private-key, passphrase, session-secret, and transfer-payload sentinels. | Required public peer/role/fingerprint/rotation-ID/result evidence follows the approved logging policy; no secret/payload sentinel appears in lifecycle output. Unknown claims are not logged as authenticated identities. |
| TC-27.15-P01 | Provision 1,000 distinct clients with two distinct pins each. Authenticate all keys, plus unknown controls. Run concurrent handshakes, SIGHUP, transfers, identical retries, and competing rotations under race detection. | Every baseline pin authorizes only its own identity; no stale admission, cross-client rotation, races, deadlocks, or unbounded state growth. Capacity claims match measured conditions. |
| TC-27.15-P02 | Measure indexed authorization, full TLS handshakes, reload, durable rotation, and retained/replay-state memory at the baseline and approved concurrent load. Record platform, filesystem, warm/cold runs, percentiles, and sample counts. | Compare each measure against its separately approved latency/memory budget. Functional capacity or an average latency is not a substitute for performance acceptance; no invented threshold is a pass. |

### Required execution layers when implementation starts

* **Unit:** Canonical SPKI fingerprinting, key-set consistency, identity/role
  mapping, input bounds, configuration precedence, rotation policy, durable
  state/replay transitions, and redacted logging.
* **Local TLS integration:** Real mutual authentication, certificate-wrapper
  independence, overlapping pins, unknown-key rejection, and session resumption.
* **Subprocess:** Command generation, OS permissions, SIGHUP file reload,
  active-identity switch, immediate connection revocation, and crash/restart
  recovery. Use isolated directories and fault injection for persistence.
* **End-to-end:** Manual and opt-in automatic client rotation with numbered
  traffic, server manual rotation, production-equivalent algorithm settings,
  and retained CA-based regression coverage.

Tests must not silently disable session resumption, skip persistence errors,
or replace real handshake checks with mock pin lookups. Unit tests alone
cannot establish that TLS verification and reload hooks are correctly wired.

### Design gate before executable acceptance tests

REQ-51.16 requires approval of configuration names, key-generation command,
trust-entry layout/identity metadata, local certificate-wrapper management,
algorithm profile, reloadable settings, exchange packet framing and proofs,
freshness/replay state, resource bounds, and scale budgets. Until then,
TC-27 is not a claimed implementation or pass.

### First executable batch and proposed interface contract

The first batch defines the following concrete contract with approval to
start test-first work. Automatic rotation, replay, persistence, and
scale budgets still need their remaining design gate. The lifecycle contract
below is approved and implemented.

* Both configuration types expose
  `BuildTLSConfig() (*tls.Config, error)` to build the resolved transport TLS
  configuration without opening a network connection. Tests use an interface
  assertion so the missing method produces a test failure, not a build error.
  A subprocess test builds both binaries and proves they use it for actual
  traffic and rejection of an untrusted client.
* New settings: `tcpTLSAuthMode=ca|pinned` (default `ca`) and
  `tcpTLSTrustedKeysDir=<directory>`. Pinned identities use existing
  `tcpTLSCertFile` / `tcpTLSKeyFile`; upstream enables `tcpTLSEnabled=true`
  and downstream requires `tcpTLSClientAuth=require`.
* First pinned crypto profile: ECDSA P-256 identity keys and TLS 1.3 only
  (`MinVersion` and `MaxVersion` both TLS 1.3). This does not constitute a
  FIPS claim or finalize key-exchange/record-cipher policy.
* Key generation command on either binary:

  ```text
  upstream --generate-tls-key --tls-key-output-dir=<directory> --tls-key-name=identity --tls-key-role=client
  upstream --generate-tls-key --tls-key-output-dir=<directory> --tls-key-name=identity --tls-key-role=client
  downstream --generate-tls-key --tls-key-output-dir=<directory> --tls-key-name=identity --tls-key-role=server
  downstream --generate-tls-key --tls-key-output-dir=<directory> --tls-key-name=identity --tls-key-role=server
  ```

  Each command runs without service configuration or network startup and
  generates one keyset. Repeating the command automatically continues
  numbering, creating `identity-1` and `identity-2`, each with `.key` (PKCS#8 PEM,
  mode 0600), `.crt` (TLS wrapper), `.pub` (SPKI PUBLIC KEY PEM), and
  `.fingerprint` (canonical SHA-256 fingerprint plus newline). Print public
  fingerprints, never private keys; existing output files must not change
  when an occupied destination is rejected.
* Trust entries are standalone `*.json` files, mode 0600, in an
  administrator-controlled directory. Public-key PEM is embedded, so one
  atomic file rename installs a complete entry. Hidden files and `*.tmp`
  staging files are ignored; trust-entry symlinks are rejected.

  ```json
  {
    "version": 1,
    "peer": "sender-a",
    "role": "client",
    "publicKey": "-----BEGIN PUBLIC KEY-----\n...\n-----END PUBLIC KEY-----\n",
    "fingerprint": "SHA256:<padded-standard-Base64>"
  }
  ```

  Downstream loads `client` entries; upstream loads `server` entries.
  Multiple entries with the same peer/role allow overlapping pins.

Run from the repository root:

```bash
go test ./src/upstream ./src/downstream -run '^TestPinnedTLS' -count=1
go test ./src/internal/pinnedtest -run '^TestTLSFixture|^TestTLSLifecycleFixtureControls$|^TestPinnedTLSApplicationTransport$' -count=1
```

Both commands must pass for the implemented first batch. The second checks
the harness with real TLS controls and runs both application binaries,
verifying numbered traffic, an untrusted-client rejection, and successful
unchanged pinned reloads without interrupting active traffic.

Partial coverage: TC-27.01 mutual pinned TLS, TC-27.02 generation,
TC-27.03 fingerprint consistency, TC-27.04 overlapping keys/role separation,
TC-27.05 ignored staging files, TC-27.06 empty/missing trust directories,
TC-27.07 exact SPKI/proof of possession/expired-wrapper independence, and
TC-27.13 malformed/private/symlink trust input. Both application roles are
tested. Unsupported command errors are not accepted as proof of negative
feature behavior: successful generation is required first.

Additional coverage checks CA mutual-TLS compatibility and untrusted-CA
rejection in both roles, conflicting settings, mode restrictions, new
environment/CLI precedence, duplicate/conflicting identities, permissions,
generation argument failures, the 16 KiB trust-file size boundary, and
below/at/above-limit directory counts (including staged files).
Runtime limits are 2,000 JSON entries, 4,096 total directory entries, and
16 KiB per file. These are defensive limits, not measured scale guarantees.

This batch does **not** cover all rows above. In particular, complete input
bounds, trust expiry, packet exchange, durability,
logging thresholds, and capacity acceptance remain pending. No test is
skipped or given an unconditional failure to represent those missing cases.
The lifecycle batch below adds reload, manual rotation, and revocation
coverage. CA-mode reload behavior is unchanged.

### Second executable batch: lifecycle (approved contract, passing)

The lifecycle batch was first verified red, then implemented.
`TestPinnedTLSLifecycleDownstream` and `TestPinnedTLSLifecycleUpstream`
exercise the actual upstream/downstream executables, built with Go's race
detector. The shared fixture controls independently prove application-frame
delivery, unknown-client rejection, and genuine TLS session resumption before
testing reload. There are no skipped tests or unconditional failures.

Approved reload contract:

* Re-read the original configuration file on SIGHUP and reapply the startup
  environment and CLI overrides using existing precedence.
* In pinned mode, only `tcpTLSCertFile`, `tcpTLSKeyFile`, and
  `tcpTLSTrustedKeysDir` are reloadable. Reject authentication-mode changes
  and changes to any other resolved setting atomically, naming the setting.
* Validate the complete candidate before activation. Invalid configuration,
  identity, or trust input must retain both existing sessions and authorization
  for fresh connections, and report the candidate-specific failure. Generic
  "reload not implemented" output is not accepted as validation.
* Successful reload removes absent pins and immediately closes sessions
  authenticated by those pins. Retained pins remain authorized.
* Changing upstream's active identity establishes a new connection with that
  identity. This batch tests manual, preprovisioned overlap only; it does not
  define or implement replacement-announcement packets.
* Retain the existing `SIGHUP handling completed` log as the subprocess
  completion barrier, after activation/revocation or candidate rejection.

Executable coverage:

| Subcase | New checks |
| --- | --- |
| TC-27.05 | Ignored staging file; atomic rename; new trust denied before explicit reload and accepted afterward. |
| TC-27.06 | Both roles reject mismatched identity, mode changes, unsupported settings, invalid values, and malformed configuration without losing active traffic. Downstream rejects missing directories and malformed trust atomically. Upstream rejects a missing original configuration file. Successful empty trust denies all. Both roles' startup environment/CLI overrides survive reread. |
| TC-27.08 | Downstream rereads server identity and trusted-directory paths; new handshakes use the replacement. Upstream switches to a preauthorized client key on a new connection, including identity files replaced under unchanged paths. Downstream accepts overlap keys before retiring the old one. |
| TC-27.12 | Removing all downstream trust closes an active connection. Removing one key closes its resumed connection and rejects full/cached-ticket reconnects while retaining other connections. Upstream closes a removed-server session and rejects reconnects. |

Run from the repository root:

```bash
# Positive controls: must pass.
go test -race ./src/internal/pinnedtest -run '^TestTLSLifecycleFixtureControls$' -count=1
# Lifecycle acceptance: must pass.
go test -race ./src/internal/pinnedtest -run '^TestPinnedTLSLifecycle' -count=1
# Deterministic post-handshake admission/revocation boundary: must pass.
go test -race ./src/internal/pinnedtest -run '^TestPinnedTLSAdmissionAtRevocationBoundary$' -count=1
# All Go tests, including both batches:
go test -race ./... -count=1
```

The original red run failed because pinned reload was unsupported and
candidate-specific validation was absent. Both lifecycle suites now pass,
including race-enabled application binaries. Authentication rejection cannot be inferred
from a socket timeout or connection-refused error. A successful downstream
probe requires the application payload to reach the sink.

The admission-boundary test pauses a real TLS connection after handshake
and before session admission, activates either retained or removed trust,
and verifies current authorization governs admission even through the old
TLS verifier. It also proves later revocation closes the admitted session.

This is still partial lifecycle coverage. Upstream-side resumed sessions,
complete transfer loss/duplicate accounting,
expiry, concurrent reload stress, unreadable-file fault injection, and all
logging-threshold checks remain pending. The active-key test observes numbered
traffic across reconnection but does not claim a no-loss guarantee.
TC-27.09–11 now have core executable coverage below; their exhaustive matrix
is still pending.
TC-27.15 performance acceptance requires an agreed latency/memory budget.
The first batch's unsupported-reload regression now checks successful
unchanged reload and continued traffic.

### Third executable batch: acknowledged client rotation and recovery

The service acceptance was confirmed red before implementation. This batch
uses the versioned `PIN_TLS_V1` subtype inside existing `TYPE_KEY_EXCHANGE`
framing. Upstream exchange is opt-in; downstream automatic authorization is
independently disabled by default. Existing manual rotation remains available.
Both properties support configuration file, environment, and CLI resolution,
and policy changes require restart.

| Test | Verified behavior |
| --- | --- |
| `TestRotationWireAndProof` | Frame round trip, every signed-field mutation, malformed/unknown/duplicate/trailing JSON, oversized payload, and forbidden multipart controls. |
| `TestRotationChallengeTimeBoundaries` | Deterministic connection-challenge clock immediately below, at, and above 30 seconds with real TLS request/response. |
| `TestRotationClientRejectsUnboundAcknowledgments` | Client rejects incorrect ID/key/peer/version, unexpected public fields, and unsolicited acceptance over a real fixture TLS connection. |
| `TestRotationPolicyDurabilityAndReplay` | Default rejection without disk mutation; durable install; identical retry with policy disabled after authorization; reconstructed manager from original persistent files; no resurrection after file removal. |
| `TestRotationConcurrentRetriesAndInvalidStorage` | Concurrent identical requests produce one record; unsafe journal permissions reject. |
| `TestRotationPersistenceFailureRecovery` | Per-manager injected journal persistence failure before intent or commit; no active replacement on failure; reconstruct state from disk and reconcile retry. This does not simulate every file-write/fsync/rename crash boundary. |
| `TestRotationConflictingReplacementAndRevokedOld` | A used old key cannot authorize a competing replacement; revoked old key cannot retry. |
| `TestRotationJournalCountBoundary` | 1,999/2,000/2,001 existing records; excess rejection does not publish a public entry. |
| `TestRotationPayloadBoundary` | Payload sizes 8,191/8,192/8,193 bytes and noncanonical public fingerprint rejection. |
| `TestPublicEntryPublicationNeverOverwrites` | Complete temporary-file publication cannot overwrite occupied administrator content. |
| `TestClientRecoveryRetainsOldPrivateIdentity` | Owner-only private recovery state preserves old identity; different pending candidate rejects; completion clears recovery. |
| `TestRotationLegacyFrameIsolation` | Existing opaque `KEY_UPDATE#` frames remain unchanged and are not pinned controls. This is not a full RSA-OAEP delivery integration test. |
| `TestPinnedTLSRotationServices` | Actual binaries: default/disabled rejection, enabled durable public installation and fresh replacement authentication, and preauthorized confirmation without enabling automatic authorization. |
| `TestPinnedTLSRotationLostAcknowledgmentAndRevocation` | Actual downstream restart with original files after acceptance is deliberately not consumed; fresh-challenge retry succeeds; deletion/reload and restart preserve removal. |
| `TestPinnedTLSRotationProofAndChallengeRejection` | Actual service rejects malformed proof, cross-peer claim, and replay on another connection without authorizing replacement. |
| `TestPinnedTLSClientRotationRestartRecovery` | Actual upstream restart after rejection retains its persisted old identity; after policy enable/retry it switches, clears pending state, and restarts using the new identity. |
| `TestPinnedTLSRotationPlaintextAndUDPReject` | Actual plaintext TCP, CA-mode TLS, and UDP receiver reject pinned controls rather than dispatching authenticated-UDP exchange processing. |
| `TestPinnedTLSFunctionalCapacity2000DistinctPins` | 1,000 distinct client identities with two distinct pins each; all 2,000 complete real TLS/application round trips, unknown control rejects. No performance budget or concurrent-rotation capacity is inferred. |

Run from repository root:

```bash
go test -race ./src/internal/pinnedtls -run 'TestRotation|TestClientRecovery|TestPublicEntry' -count=1 -v
go test -race ./src/internal/pinnedtest -run 'TestPinnedTLSRotation|TestPinnedTLSClientRotationRestartRecovery|TestPinnedTLSFunctionalCapacity' -count=1 -v
go test -race ./... -count=1
```

An intent with no installed replacement requires explicit administrator
reconciliation; retry never reconstructs a missing pin. Completed old-key
bindings cannot silently authorize another distinct replacement. This is
intentional fail-closed recovery, not universal unattended convergence across
every interruption. Only one downstream process writes each trusted directory.

Still pending: expiry, full client-switch fault matrix, full write/sync/rename/directory crash injection,
remaining field bounds, journal corruption variants, all logging
thresholds/secret sentinels, multipart transfer/control interleaving, full
legacy RSA-OAEP integration, event loss/duplicate accounting during rotation,
simultaneous reload/rotation stress at baseline, and measured latency/memory
budgets. The full protocol matrix above remains the acceptance target.

### In-memory peer-pin aging acceptance

The approved aging policy is optional overlap cleanup, not trust-entry expiry.
Both endpoints use `tcpTLSPinIdleSeconds`, default zero (disabled). Positive
values apply only to pinned mode. Connected pins are protected; the last
successfully used pin per peer is retained even if idle. SIGHUP restores
disk-backed trust and resets idle periods; failed candidates do neither.

* `TestPinAgingRetainsLastUsedKeyAndHonorsBoundary`: deterministic threshold
  checks immediately below/at the idle limit; only the older overlapping key
  is purged, and the last used key remains past further deadlines.
* `TestPinAgingDisabledAndConnectedPins`: zero disables aging; connected keys
  survive; final disconnect grants a fresh idle period.
* `TestPinAgingReloadRestoresPinsAndResetsTimers`: successful snapshot reload
  restores removed memory authorization and resets timers.
* `TestPinAgingPreservesEachPeerAndDeterministicUnusedFallback`: each peer
  retains a key independently; never-used overlap ties use fingerprint order.
* `TestPinAgingWorkerStopsIdempotently`: shutdown stops and joins aging safely.
* `TestPinAgingRotationDoesNotRestoreOtherPins`: rotation activates its
  replacement while leaving unrelated aged pins inactive and unchanged on
  disk; explicit reload restores them.
* `TestPinnedTLSAgingConfiguration` in both application packages: file/env/CLI
  precedence, default/CLI disable, invalid/negative/overflow values, and
  enabled-aging rejection in CA mode.
* `TestPinnedTLSIdleAgingDownstream`: real binary retains a connected client
  while aging an unused overlap key, rejects full/cached-session attempts,
  preserves exact disk bytes, rejects a live policy change without restoring
  aged trust, and restores application delivery after valid SIGHUP.
* `TestPinnedTLSIdleAgingUpstream`: real binary retains the connected server
  key, rejects an aged server when it becomes the listener, and reconnects
  successfully after SIGHUP restores that pin.

```bash
go test -race ./src/internal/pinnedtls -run '^TestPinAging' -count=1
go test -race ./src/internal/pinnedtest -run '^TestPinnedTLSIdleAging' -count=1
go test -race ./src/upstream ./src/downstream -run '^TestPinnedTLSAgingConfiguration$' -count=1
```

Sweep scheduling is one second; deterministic unit tests verify the exact
policy boundary rather than asserting real-time scheduler precision.
Permanent removal/revocation and optional explicit expiry remain different
policies; aging never deletes public entry files or journals.

---

## TC-28 — Optional OTLP/JSON logs with create/resend recovery

Verify REQ-52 on the real upstream, downstream, dedup, create, and resend
binaries while exercising a complete operational red thread rather than merely
starting each process.

* Covers: REQ-52
* Implemented in: 0.1.14-SNAPSHOT
* Runner: `./run-testcase.sh 28` (adds `dedup`; invokes `create` and `resend`
  as one-shot Compose runs)

### Setup and format selection

TC-28 reuses TC-14's Kafka, LogGenerator, downstream, create, and resend
configuration. Its dedicated files are:

* [testcases/28.env](../env/testcases/28.env) — selects OTel format for all
  five applications and wires the post-drain and verification scripts;
* [upstream-airgap-28-docker.properties](../../config/testcases/upstream-airgap-28-docker.properties)
  — a deterministic delivery filter described below;
* [dedup-28-docker.env](../../config/testcases/dedup-28-docker.env) — fast
  five-second gap reports and a stable `INSTANCE_ID`;
* [log4j2-otel.xml](../../config/log4j2-otel.xml) — dedup's optional
  OTLP/JSON console layout. The normal PatternLayout remains the default in
  every other testcase.

The Go applications use their normal application-specific `LOG_FORMAT`
environment overrides. Dedup uses the optional OTel Log4j configuration. No
Collector or OTLP network exporter is started: TC-28 validates the records
written by the applications.

### Deterministic filtered gap

LogGenerator writes exactly 100 `TEST_N` events across five upstream Kafka
partitions, yielding offsets 0 through 19 per partition.

The upstream delivery filter includes positions 1 through 9 in a repeating
ten-position cycle and excludes position 10:

```properties
deliverFilter=1,2,3,4,5,6,7,8,9,11,12,13,14,15,16,17,18,19,21,22,23,24,25,26,27,28,29
```

With the filter's zero-based Kafka-offset mapping this deliberately drops
offsets 0 and 10 from every partition, while forwarding later offsets. Dedup
can therefore conclusively detect all ten gaps. This differs from TC-14's
odd/even filter: TC-28 never drops the finite stream's tail, so the expected
final result can be strict 100 received, 0 missing, 0 duplicate rather than a
tail-gap tolerance.

### Automated procedure

1. Start both Kafka clusters, upstream, downstream, dedup, LogGenerator
   producer, and LogGenerator sink.
2. Wait for dedup to reach its running state, then produce exactly 100 events.
3. Let the initial flow drain and query the downstream clean Kafka topic.
   [tc28-resend.sh](../env/tc28-resend.sh) requires it to contain between 1
   and 99 events, proving the filter made the first transfer incomplete before
   recovery began.
4. Run the real `create` binary on the downstream side with `--limit=all`,
   writing `tmp/tc28/downstream/resend-28-all.json`. Capture create's complete
   process log for REQ-52 validation.
5. Copy that bundle explicitly to
   `tmp/tc28/upstream/resend-28-all.json` and byte-compare source and
   destination. Create and resend do not consume the same path; this models
   the operational transfer from the downstream machine to the upstream
   machine.
6. Run the real `resend` binary on the upstream side against the copied file.
   It reads original payloads from upstream Kafka and sends them through the
   existing UDP downstream and dedup path. Capture resend's complete process
   log.
7. Wait for propagation, stop the LogGenerator sink, and require its normal
   verdict to report exactly 100 unique events, 0 missing, and 0 duplicates.
8. [verify-tc28.sh](../env/verify-tc28.sh) independently consumes the
   downstream clean Kafka topic from the beginning and requires exactly 100
   records. It also requires dedup's final confirmed missing total to be zero
   and at least one negative `delta_missing`, proving resend closed a real
   detected gap.
9. Capture upstream, downstream, and dedup container logs and validate those
   plus the create and resend logs with
   [verify_otlp.py](../env/lib/verify_otlp.py).

### OTLP/JSON assertions

For every in-scope application, the verifier requires at least one application
record and checks every OTLP/JSON record it finds:

* valid UTF-8 JSON contained on one physical line;
* exactly one `resourceLogs`, `scopeLogs`, and `logRecords` object;
* no non-OTLP siblings in the envelope;
* the expected `service.name`, a non-empty `service.version`, a non-empty
  `service.instance.id`, and a non-empty instrumentation scope;
* positive decimal-string `timeUnixNano` and `observedTimeUnixNano`;
* exact TRACE/DEBUG/INFO/WARN/ERROR/FATAL text-to-number mapping;
* a `body.stringValue`;
* unique attribute keys and correct `stringValue`, decimal-string `intValue`,
  or `boolValue` type representation;
* no signature attributes, because TC-28 leaves the optional signing
  configuration disabled.

### Semantic attribute assertions

REQ-52.09 requires a consumer to understand a record without parsing its body,
so the verifier additionally requires, for every record of every in-scope
application:

* a non-empty LogRecord `eventName` field matching the hierarchical form
  `domain.action`, for example `kafka.connect`;
* no `eventName`, `event.result`, `error.message`, or `service.version`
  attribute in the LogRecord attributes array;
* a non-empty string `error.type` on failures and no `error.type` on ordinary
  successful events;
* `.exception` EventNames with string `exception.type` or
  `exception.message`, and string `exception.stacktrace` when present.

Because every record must already carry an event name for those checks to pass,
what remains to prove is that the names are meaningful. Each application must
therefore emit at least one event in each domain it actually works in:

| Application | Required event name prefixes |
|---|---|
| upstream | `app.lifecycle.`, `kafka.`, `transport.` |
| downstream | `app.lifecycle.`, `kafka.`, `udp.` |
| dedup | `app.lifecycle.`, `kafka.` |
| create | `create.` |
| resend | `kafka.` |

This is what distinguishes a genuine conversion from one that satisfies the
letter of the requirement by stamping every record with the same placeholder
name.

Text bootstrap diagnostics before format activation and launcher/Compose output
are permitted by REQ-52.02. A timestamped plain-text application record after
the first OTLP record fails the test. This catches third-party Kafka client
logging accidentally bypassing the selected application format.

### Expected result

```text
Clean Kafka topic before resend: 1..99 events (intentionally incomplete)
create exports all detected gaps: exit 0
Explicit downstream-to-upstream bundle copy: byte-identical
resend replays copied bundle: exit 0
sent      : 100
received  : 100 unique
duplicates: 0
missing   : 0
Clean Kafka topic after resend: 100 events
Dedup gap-closing reports: > 0
Dedup final confirmed gaps: 0
upstream/downstream/dedup/create/resend REQ-52 OTLP/JSON: verified
```

### What it proves

OTLP/JSON is an optional encoding for every in-scope application and does not
change the existing transfer, filtering, gap export, explicit resend-file
copy, replay, or deduplication behavior. The existing text format remains the
default and is covered separately by the REQ-52 Go unit tests.

---

## TC-29 — Version 1 signature verification

Verify that dedicated Ed25519 signing certificates produce independently
verifiable Version 1 log checkpoints for both sides of a successful transfer,
and that tampering, missing records, a modified signature, or the wrong public
key are rejected.

* Covers: REQ-52.10
* Implemented in: 0.1.14-SNAPSHOT
* Runner: `./run-testcase.sh 29`

### Setup

TC-29 reuses TC-3's unencrypted upstream/downstream path and Kafka topics. It
uses the 100-event LogGenerator producer from TC-14 and TC-3's Kafka sink:

```text
LG producer (100 events)
  -> kafka-upstream[transfer]
  -> upstream
  -> UDP
  -> downstream
  -> kafka-downstream[transfer]
  -> LG sink
```

[testcases/29.env](../env/testcases/29.env) selects OTLP/JSON on upstream and
downstream and configures:

```properties
hash=SHA256
hash-chain=10
log-signing-cert=/airgap/certs/tmp/tc29/signer.crt
log-signing-key=/airgap/certs/tmp/tc29/signer.key
log-signer-id=urn:airgap:test:tc29
log-signing-eku=1.3.6.1.4.1.55555.29.1
```

Before Compose starts, [tc29-generate-certificate.sh](../env/tc29-generate-certificate.sh)
uses the Go standard library to create:

* a fresh self-signed Ed25519 certificate and PKCS#8 private key;
* `digitalSignature` key usage;
* the dedicated test log-signing EKU `1.3.6.1.4.1.55555.29.1`;
* URI SAN `urn:airgap:test:tc29`;
* the corresponding public-key PEM; and
* a second unrelated certificate used only for the wrong-key negative test.

One generated signing key is deliberately shared by the two test containers so
both sides can be checked against the same known public key. Production
machines should have separate signing keys.

### Version 1 window interpretation

Version 1 writes an additional signed anchor after each ten ordinary records.
Consequently, “verify the signature on event 10” means:

1. retrieve the first completed window of ten ordinary records;
2. retrieve the immediately following anchor;
3. verify the anchor signature that closes those ten records.

The exported verification window therefore contains eleven OTLP records. The
test requires `airgap.log.chain.length=10`, ten ordinary records, and exactly
one final signed anchor. It does not incorrectly treat the tenth ordinary
record as the Version 1 anchor.

### Automated procedure

1. Generate the dedicated signing certificate, private key, public key, and
   unrelated negative-test certificate before starting any container.
2. Start both Kafka clusters, upstream, downstream, the LogGenerator producer,
   and the LogGenerator sink.
3. Transfer exactly 100 `TEST_N` events and require the ordinary testcase
   verdict to report 100 unique events, zero missing, and zero duplicates.
4. Capture complete upstream and downstream container logs.
5. For each side, locate the first anchor carrying
   `airgap.log.signature`, then select every record with the same
   `airgap.log.run.id` and `airgap.log.window.id`.
6. Independently reconstruct every SHA-256 payload hash and chain link, require
   continuous sequence numbers, and reconstruct the Version 1 checkpoint
   statement without calling the production logging package.
7. Parse the generated certificate and require:
   * an Ed25519 public key;
   * `digitalSignature` key usage;
   * the configured log-signing EKU;
   * matching certificate serial;
   * a signer ID matching the certificate's sole URI SAN; and
   * an `airgap.log.key.id` equal to the SHA-256 fingerprint of the
     certificate's DER SubjectPublicKeyInfo.
8. Verify the anchor's Ed25519 signature with that public key.
9. Increase the first ordinary record's hexadecimal `airgap.log.hash` value by
   exactly one and require verification to fail.
10. Repeat the complete positive and tampered-hash checks for downstream.

[verify-tc29.sh](../env/verify-tc29.sh) also performs these vital negative
cases for both sides:

* verify with an unrelated public key and require failure;
* remove the first record from the signed window and require failure, proving
  sequence completeness is checked rather than silently skipping records; and
* flip one bit in the Base64-decoded signature and require failure, proving
  that a structurally valid but modified signature is rejected.

The independent certificate generator and verifier are implemented in
[tc29integrity/main.go](../env/lib/tc29integrity/main.go). They use only the Go
standard library and do not reuse production hash-chain or signing functions.

### Expected result

```text
sent      : 100
received  : 100 unique
duplicates: 0
missing   : 0

upstream Version 1 checkpoint: verified
upstream signed window shape: 10 ordinary records plus one anchor
upstream wrong public key: rejected
upstream record 1 hash increased by one: rejected
upstream missing record: rejected
upstream modified signature: rejected

downstream Version 1 checkpoint: verified
downstream signed window shape: 10 ordinary records plus one anchor
downstream wrong public key: rejected
downstream record 1 hash increased by one: rejected
downstream missing record: rejected
downstream modified signature: rejected
```

### What it proves

For both upstream and downstream, a completed Version 1 window can be verified
from exported OTLP/JSON records and the independently obtained signing
certificate. The key fingerprint identifies the exact public key, and changes
to a record hash, window completeness, signature, or verification key cannot
produce a successful result. The separate 100-event LogGenerator verdict
proves that enabling hashing and signing does not change successful
end-to-end delivery.

---

## TC-30 — Large-message memory bounds and adaptive backpressure

Verify that upstream remains inside a hard cgroup memory ceiling while large
Kafka records are waiting, pauses record admission during pressure, resumes
after pressure is released, and completes the transfer without an OOM kill or
restart.

* Covers: REQ-8a, REQ-8c
* Implemented in: 0.1.14-SNAPSHOT
* Runner: `./run-testcase.sh 30`

### Setup

The standalone Docker runner creates:

```text
producer (12 × 4 MiB records)
  -> Kafka[transfer]
  -> upstream (192 MiB cgroup limit)
  -> TCP drain
```

Upstream uses [upstream-airgap-30-docker.properties](../../config/testcases/upstream-airgap-30-docker.properties):

```properties
kafkaFetchDefaultBytes=1048576
kafkaMaxMessageBytes=6291456
kafkaChannelBufferSize=1
memoryHighWatermarkPercent=60
memoryLowWatermarkPercent=50
memoryCheckIntervalMs=50
goMemoryLimitPercent=40
memoryHighWatermarkLog=WARN:Upstream {upstreamId} entering high memory watermark. Pausing Kafka record admission at {memoryCurrentBytes} of {memoryUsedLimitBytes} bytes ({memoryUsedPercent} percent, from {memorySource}).
memoryLowWatermarkLog=INFO:Upstream {upstreamId} leaving high memory watermark. Resuming Kafka record admission at {memoryCurrentBytes} of {memoryUsedLimitBytes} bytes ({memoryUsedPercent} percent, from {memorySource}).
```

Both watermark events are turned on explicitly. `memoryLowWatermarkLog` is
`NONE` by default, so the resume event has to be configured to be observed, and
the two messages together prove that a configured level and a configured
template reach the log.

Kafka and the topic permit records up to 7 MiB, while upstream deliberately
accepts at most 6 MiB. The generated 4 MiB records are therefore valid but
large enough to exercise the bounded fetch, transformation, fragmentation,
and TCP-send path.

### Automated procedure

1. Build a Linux helper and start Kafka, the TCP drain, and upstream.
2. Require upstream's Kafka consumer to become ready.
3. Inside the upstream container's cgroup, start a separate helper process
   that allocates and touches 120 MiB for eight seconds. The allocation alone
   exceeds the 115.2 MiB high watermark, so triggering backpressure does not
   depend on TCP send speed. It is kept live until the pressure interval ends.
4. Sample `memory.current` throughout the run.
5. Produce twelve 4 MiB Kafka records while that pressure is active.
6. Require upstream to log a high-watermark throttle transition, at the
   configured `WARN` level and with the configured text.
7. Release the temporary allocation and require a low-watermark resume
   transition, at the configured `INFO` level and with the configured text.
   Require no watermark message to contain an unresolved placeholder.
8. Wait until Kafka reports consumer-group lag zero.
9. Require the TCP drain to have received at least the 48 MiB source payload
   (protocol headers make the actual byte count slightly larger).
10. Inspect the upstream container and require:
    * running state;
    * restart count zero;
    * `OOMKilled=false`; and
    * sampled memory no higher than the 192 MiB cgroup ceiling.

The helper in [lib/loadgen/main.go](../env/lib/loadgen/main.go) is independent
of production memory-control code. It only generates Kafka records, drains TCP
bytes, and creates deterministic cgroup pressure.

### Expected result

```text
upstream memory throttle: observed
upstream memory resume: observed
watermark templates expanded: all substituted
large Kafka records consumed: lag 0
large payload transferred: at least 50331648 TCP bytes
upstream process survival: running, restarts=0, OOMKilled=false
cgroup memory ceiling: measured peak at most 201326592 bytes
```

### What it proves

The hard fetch and channel bounds prevent unbounded Kafka-client prefetch. The
cgroup-aware high/low watermarks apply real backpressure and recover without
operator intervention, and both transitions are reported with the severity and
the wording the operator configured. Valid large records are eventually transferred, while
the upstream process remains alive below its configured operating-system
memory ceiling.

## TC-31 — Unsafe memory configuration crashes upstream (negative control)

Verify that the bounds exercised by TC-30 are what keeps upstream alive, by
running the same stack with deliberately permissive consumer settings and
requiring the process to actually be killed for exceeding its cgroup.

This test passes only when upstream is OOM-killed by its unsafe consumer memory
envelope. Survival requires investigation: producer timing, kernel reclamation
and changes to consumer buffering can all affect a negative control.

* Covers: REQ-8a
* Implemented in: 0.1.14-SNAPSHOT
* Runner: `./run-testcase.sh 31`

### Setup

```text
producer (60 × 4 MiB records)
  -> Kafka[transfer]  (broker allows 100 MiB messages and fetch responses)
  -> upstream (192 MiB cgroup limit, 3 sending threads, 32 MiB of extra pressure)
  -> TCP receiver that never reads
```

Upstream uses [upstream-airgap-31-docker.properties](../../config/testcases/upstream-airgap-31-docker.properties):

```properties
sendingThreads=[{"t0": 0}, {"t1": 0}, {"t2": 0}]
kafkaFetchDefaultBytes=100663296
kafkaMaxMessageBytes=104857600
kafkaChannelBufferSize=64
memoryHighWatermarkPercent=100
memoryLowWatermarkPercent=99
goMemoryLimitPercent=0
```

Every bound TC-30 sets is removed. A single fetch may pull 96 MiB per
partition where TC-30 allows 1 MiB, a record may be 100 MiB where TC-30 allows
6 MiB, 64 of them may queue in the consumer channel where TC-30 allows 1, and
admission is only paused at 100 percent of the limit, which the kernel never
lets the process reach. Three sending threads mean three independent consumers,
each paying that cost in full.

The receiver accepts the TCP connection but never reads from it, so upstream's
writes block and nothing drains the consumers. The container has no restart
policy, so the killed process stays dead and can be inspected.

The broker is configured for 100 MiB messages and fetch responses so that the
broker, rather than upstream, is not the component bounding memory. Note that
100 MiB is also the Kafka client's default hard response ceiling. The consumer requests
96 MiB to leave room for record-batch and response framing; requesting the
full ceiling can cause a decoding error instead of exercising memory pressure.

The test applies 32 MiB of extra cgroup pressure, less than TC-30 survives.
That is the point of the control: the unsafe configuration dies under
conditions the bounded configuration handles with room to spare.

All sixty records are acknowledged before any consumer starts. Producing them
while upstream is already reading can yield small fetches and let the unsafe
configuration survive, depending on producer and consumer timing. A bounded
start gate holds upstream until the pressure helper and memory sampler are ready.

### Automated procedure

1. Build the Linux helper and start Kafka and the stalled receiver.
2. Preload and require acknowledgements for sixty 4 MiB records, then start the
   upstream container with its application held behind the start gate.
3. Allocate 32 MiB of anonymous memory inside the upstream container and wait
   for the helper to report `pressure-ready`.
4. Take a baseline sample and start sampling `memory.current` every 100 ms.
   Sampling must start before releasing upstream because a preloaded fetch
   can kill it before the first periodic sample.
5. Release upstream to consume the acknowledged backlog.
6. Wait until the container leaves the running state, or for at most 180
   seconds.
7. Inspect the upstream container and require:
   * `OOMKilled=true` or exit code 137; and
   * an exited or dead container state.

The highest sampled memory value is diagnostic only. External `docker exec`
polling can miss a rapid allocation spike before the OOM kill, even when
sampling starts before upstream. A low or unavailable sample must not override
the container's kill verdict.

Watermark diagnostics match actual WARN transitions, not the logged configuration
template. Regardless of whether a transition occurred, survival is a failure.
Daemon-free verdict checks: `python3 -m unittest discover -s tests/env -p test_tc31_control.py`.

### Expected result

```text
unbounded consumer is killed: OOMKilled=true, exit=137
upstream did not survive: exited
TC-31: highest sampled memory: <bytes> (diagnostic only; polling can miss the OOM peak)
watermark cannot save an oversized buffer: watermark observed; consumer killed
```

### What it proves

Memory watermarks cannot rescue a consumer whose buffer envelope already
exceeds the process limit. The Kafka client decodes a whole fetch response before any of
it reaches upstream, so allocations can outrun record-admission throttling
even if a watermark transition is logged. The cost is multiplied by the
number of concurrent consumers. Bounding
`kafkaFetchDefaultBytes`, `kafkaMaxMessageBytes` and `kafkaChannelBufferSize`
against the number of sending threads, as TC-30 does, is therefore mandatory
rather than advisory.

## TC-32 — Airgap Lost Event guard replaces undeliverable records

Verify that a record upstream cannot deliver is replaced by a guard payload
carrying the same message id, that the original payload is retained on the
upstream machine, and that the delivered offset sequence has no hole for the
gap detector to chase.

* Covers: REQ-8b, REQ-8c
* Implemented in: 0.1.14-SNAPSHOT
* Runner: `./run-testcase.sh 32`

### Setup

```text
producer (alternating 1 KiB and 4 MiB records, six in total)
  -> Kafka[transfer]
  -> upstream (maxEventBytes=1048576)
  -> TCP drain that captures every delivered byte
```

Upstream uses [upstream-airgap-32-docker.properties](../../config/testcases/upstream-airgap-32-docker.properties):

```properties
maxEventBytes=1048576
lostEventGuard=true
tcpTLSCAFile=value "quoted"\backslash
lostEvent=ERROR:Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}. Original event file on upstream machine {upstream_id}: {lostEventFile}.
airgapLostEventMessageFormat=json
airgapLostEventMessage={"eventName":"message.lost","severityText":"ERROR","body":{"stringValue":"AIRGAP LOST EVENT: Event {topic_name} {partition}:{row} couldn't be delivered due to {reason}"},"attributes":[{"key":"messaging.destination.name","value":{"stringValue":"{topic_name}"}},{"key":"messaging.destination.partition.id","value":{"stringValue":"{partition}"}},{"key":"messaging.kafka.offset","value":{"intValue":"{row}"}},{"key":"error.type","value":{"stringValue":"airgap.event.lost"}},{"key":"airgap.event.lost.reason","value":{"stringValue":"{reason}"}},{"key":"service.instance.id","value":{"stringValue":"{upstreamId}"}},{"key":"airgap.event.lost.file","value":{"stringValue":"{lostEventFile}"}},{"key":"airgap.message.size","value":{"intValue":"{eventBytes}"}},{"key":"airgap.message.max_size","value":{"intValue":"{kafkaMaxMessageBytes}"}},{"key":"airgap.test.escape","value":{"stringValue":"{tcpTLSCAFile}"}}]}
lostEventDirectory=/airgap/work/lost-events
```

The delivered guard is an OTLP-shaped JSON LogRecord. TC-32 includes a
configuration value containing quotes and a backslash and requires the wire
payload to contain their JSON-escaped forms. `lostEvent` remains a text log
record and is raised from its `INFO` default to `ERROR`, so the test also proves
the configured level reaches the log.

Offsets 0, 2 and 4 carry 1 KiB records and must be delivered unchanged. Offsets
1, 3 and 5 carry 4 MiB records, above `maxEventBytes`, and must be replaced by
guards.

### Automated procedure

1. Build the Linux helper and start Kafka, the capturing TCP drain, and
   upstream.
2. Require upstream's Kafka consumer to become ready.
3. Produce six records alternating 1 KiB and 4 MiB payloads.
4. Wait until Kafka reports consumer-group lag zero.
5. Require exactly three guards in the captured TCP stream. Count marker
   occurrences as binary-safe text, not matching lines: TCP framing does not
   insert newline separators between events.
6. Require one guard to match the OTLP-shaped JSON template, including topic,
   partition, offset, reason, upstream id, lost-event file, configured record
   ceiling, and JSON-escaped quote and backslash characters.
7. Require a guard for each of offsets 1, 3 and 5, proving the delivered
   sequence is continuous.
8. Require three files in `lostEventDirectory` totalling 12 MiB, proving the
   original payloads were retained in full.
9. Require the loss to be logged at the configured `ERROR` level, with the
   configured text, for every lost record, and require no message to contain an
   unresolved placeholder.
10. Require the small records to have been delivered unchanged.
11. Require consumer lag zero, a running container, and zero restarts, proving
    the partition was neither stalled nor crashed.

### Expected result

```text
lost-event guards delivered: 3
JSON guard template rendered: matched
offset sequence preserved: all present
original payloads stored: 3
stored payloads complete: 12582912 bytes
lost events logged at the configured level: 3
lost-event templates expanded: all substituted
small records unaffected: 3
partition not stalled: lag 0
upstream process survival: running, restarts=0
```

### What it proves

An undeliverable event neither disappears silently nor blocks its partition.
Downstream receives a continuous offset sequence, so the gap detector does not
request a resend that could never succeed, while the loss stays explicit in the
delivered data, in the upstream log, and in the retained original payload. The
wire-level assertion also proves that arbitrary placeholder values cannot break
the configured JSON object.

---

## TC-33 — Lost-event retention and truncation status

Verify that upstream applies the configured retention policy safely, preserves
the age of compressed evidence, and sends one machine-readable status record
for every content file it removes. Also verify the negative path: a fresh file
must remain untouched and must not produce an alarm.

* Covers: REQ-8b
* Implemented in: 0.1.14-SNAPSHOT
* Runner: `./run-testcase.sh 33`

### Setup

```text
Kafka[source]
  -> upstream (lostEventDirectory mounted from the test workspace)
  -> downstream
  -> Kafka[transfer] and Kafka[airgap-internal]
```

The seed helper creates:

| File | Age | Expected behavior |
| --- | ---: | --- |
| `delete-me.bin` | 70 days | deleted |
| `delete-me.zip` | 70 days | deleted |
| `compress "quoted"\backslash.bin` | 10 days | zipped, source removed, original mtime retained |
| `fresh.bin` | 1 day | retained unchanged; no status |
| `.airgap-lost-interrupted.tmp` | 1 hour | removed as an interrupted write |

Upstream is configured with:

```properties
lostEventDirectory=/airgap/work/lost-events
payloadSize=512
maxEventBytes=0
maxNrMessages=4
lostEventDirectoryCompressAfterDays=7
lostEventDirectoryDeleteAfterDays=60
lostMessageTruncatedMessageFormat=json
lostMessageTruncatedMessage=WARN:{"eventName":"message.lost.truncated","severityText":"WARN","body":{"stringValue":"AIRGAP LOST MESSAGE TRUNCATED: The message file {fileName} created on {fileDate} was truncated by upstream due to lack of disc space. Current disc free space is {diskFreeBytes} bytes and the truncated file was {fileSize} bytes."},"attributes":[{"key":"file.name","value":{"stringValue":"{fileName}"}},{"key":"file.mtime","value":{"stringValue":"{fileDate}"}},{"key":"file.size","value":{"intValue":"{fileSize}"}},{"key":"airgap.disk.free_bytes","value":{"intValue":"{diskFreeBytes}"}},{"key":"service.instance.id","value":{"stringValue":"{upstreamId}"}},{"key":"airgap.event.lost.action","value":{"stringValue":"{action}"}}]}
```

The source and destination Kafka topics are intentionally different.
`topicTranslations={"source":"transfer"}` prevents the downstream result from
being consumed again by the same upstream.

### Automated procedure

1. Build the Linux binaries and helper.
2. Start Kafka, seed the retained and interrupted files, and start downstream and upstream.
3. Produce one 4 KiB record requiring more than four fragments, triggering
   retention before the original payload is retained. Downstream also has
   `maxNrMessages=4`.
4. Wait for source consumer lag zero.
5. Verify both 70-day files are absent.
6. Verify the 10-day source is absent, its ZIP archive is readable, both the
   archive and entry remain approximately 10 days old, and the payload is
   intact.
7. Verify `fresh.bin` remains intact.
8. Consume `airgap-internal` and require exactly four valid JSON records with
   `eventName=message.lost.truncated`: two `deleted`, one `compressed`, and
   one `write_failed` for the interrupted write.
   Require the quote and backslash in the compressed filename to round-trip.
9. Consume `transfer` and require the fragment-limit ALE guard but no truncation status,
   proving `TYPE_STATUS`/`STATUS` was routed only to `internalTopic`.
10. Require both processes running with zero restarts.

### Positive results

```text
retention policy: archive age preserved, fresh=true, expired=false
truncation status routing: records=4 actions=compressed:1 deleted:2 write_failed:1
guard delivery: observed
status isolation: isolated to internal topic
partition progress: lag 0
process survival: both running with zero restarts
```

### Negative results

The test fails if:

- either 70-day file remains or is compressed instead of deleted;
- compression gives the archive a fresh mtime;
- the 1-day file is changed, removed, compressed, or mentioned by a status;
- any removal lacks a status record;
- the JSON filename does not survive quote/backslash escaping;
- a truncation status appears in the transfer topic; or
- either process restarts.

### What it proves

Deletion precedes compression, archive age cannot escape retention, fresh
evidence is preserved, and every Go removal is observable downstream in the
internal topic without contaminating the transferred event stream.

---

## TC-34 — Slow UDP Kafka subscription stability

Verify that expected synchronous UDP processing delays do not interrupt Kafka
partition delivery.

* Covers: REQ-8d
* Implemented in: 0.1.14-SNAPSHOT
* Runner: `./run-testcase.sh 34`

### Setup

```text
producer (8 × 1 KiB records)
  -> Kafka[source]
  -> upstream (UDP, one event/second)
  -> downstream
  -> Kafka[transfer]
```

Upstream uses a one-record franz-go poll batch so backpressure reaches Kafka
while the current record is being delivered:

```properties
transport=udp
eps=1
kafkaChannelBufferSize=1
topicTranslations={"source":"transfer"}
```

`kafkaMaxProcessingTimeMs` remains accepted for configuration compatibility,
but franz-go does not use it to control polling or delivery. The consumer waits
for the bounded poll batch to finish before polling again and commits only
records successfully delivered downstream.

### Automated procedure

1. Build the Linux binaries and helper.
2. Start Kafka with `source`, `transfer` and `airgap-internal` topics.
3. Start a UDP downstream and the rate-limited upstream.
4. Require the upstream franz-go consumer to become ready.
5. Produce eight 1 KiB records to `source`.
6. Wait for group `tc34-Slow-udp` to reach lag zero.
7. Read the `transfer` end offset and require exactly eight records.
8. Require upstream and downstream to remain running with zero restarts.

### Expected result

```text
slow consumer progress: lag 0
Kafka-to-UDP delivery: 8 records
process survival: both running with zero restarts
```

### What it proves

The bounded franz-go poll batch allows the downstream UDP rate limit to apply
backpressure without interrupting delivery. Slow processing produces ordinary
Kafka lag while work is pending, and delivered offsets advance only after
successful downstream delivery.

## TC-35 — Log rotation closes replaced file descriptors

Verify that reloading a service after logrotate closes the descriptor of the
rotated file, and that later records, including Kafka client records, are
written to the newly opened file.

* Covers: REQ-8e
* Implemented in: 0.1.15-SNAPSHOT
* Runner: `./run-testcase.sh 35`

### Setup

```text
producer (8 x 1 KiB records)
  -> Kafka[source]
  -> upstream (UDP, logFileName=/var/log/airgap/upstream.log)
  -> downstream (logFileName=/var/log/airgap/downstream.log)
  -> Kafka[transfer]
```

Both roles write to a dedicated log file, so every rotation can be observed
through the descriptors of PID 1 inside the container:

```properties
logFileName=/var/log/airgap/upstream.log
```

### Automated procedure

1. Build the Linux binaries, the load helper, and a downstream binary built
   with the non-default `airgap_logrotate_leak` tag for the negative control.
   `AIRGAP_BIN_DIR` overrides the normal binary build/mount directory so an
   isolated rerun need not replace binaries used by another active suite.
2. Start Kafka with `source`, `transfer` and `airgap-internal` topics, then
   the UDP downstream and upstream.
3. Produce eight 1 KiB records and wait for group `tc35-Rotate` to reach lag
   zero, so both roles have an active Kafka client.
4. Require exactly one descriptor per process for the active log file.
5. Repeat three times for both roles, exactly as nightly logrotate does:
   rename the live log, send SIGHUP to PID 1, wait for the reload record, then
   compress the rotated file.
6. Require exactly one descriptor for the active log and none for any rotated
   file, including compressed and removed files reported as `(deleted)`.
7. Require the post-reload record `SIGHUP handling completed` in the new log.
8. Start a second upstream in the same consumer group to force a rebalance,
   then require franz-go partition-assignment records in the new log while the digest of the
   rotated file stays unchanged.
9. Require upstream and downstream to remain running with zero restarts.

### Expected result

```text
transfer before rotation: lag 0
descriptors before rotation: upstream=1 downstream=1
descriptors after 3 rotations: upstream=1 downstream=1
rotated-log descriptors: upstream=0 downstream=0
application records after reload: present
Kafka client records after rotation: present
rotated log after reload: unchanged
process survival: both running with zero restarts
```

### Negative control

The negative control runs once, with a downstream binary built using the
non-default `airgap_logrotate_leak` tag. That build keeps the replaced
descriptor open and retains the file object so Go's garbage collector cannot
close it nondeterministically. This affects only the tagged test build, never
the normal binaries. After a single rotation and
reload it must retain a descriptor to the rotated file:

```text
negative control: 1 retained
```

If the control ever reports `0 retained`, the descriptor checks above prove
nothing and the test fails.

### What it proves

A reload releases the rotated file, so logrotate reclaims its disk space
immediately rather than at the next service restart. Application records and
Kafka client records both follow the reopened file, and repeated rotations do
not accumulate descriptors.

## TC-36 — Kibana log integrity report

Create an operator-facing integrity report for all events returned by a Kibana
query, normally selected by a case tag. The report must show the integrity
version from the event JSON, check every available hash and chain, and fail
closed for signature material until cryptographic signature verification is
implemented.

* Covers: log integrity verification
* Implemented in: 0.1.15-SNAPSHOT
* Runner: `./run-testcase.sh 36`

The runner prints the stdout and the full report of every case, so a
command-line run shows exactly what an operator would see rather than only the
final verdict. Set `TC36_QUIET=1` to print the verdict alone.

### Setup

TC-36 is independent of the Kafka transfer Compose topology. It starts a fake
Kibana HTTP endpoint and runs the report script inside a Python 3.12 Docker
container. The endpoint returns OTLP-shaped Elasticsearch hits and requires the
API key from the temporary credentials file.

The operator script can also be used directly against Kibana:

```bash
python3 verify_integrity_report.py \
  --kibana-url https://kibana.example.com \
  --credentials-file case-1234-kibana.json \
  --index 'logs-*' \
  --query 'tags:case-1234' \
  --date-from 2026-10-10T10:00:00.000Z \
  --date-to 2026-10-10T12:00:00.000Z \
  --max-details 10 \
  --report-file case-1234-integrity.txt
```

`--query` takes an Elasticsearch **query-string** expression, not EQL, KQL, or
a Dev Tools request body. The script inserts the value verbatim into the
`query_string` clause below and sends that body to
`POST <index>/_search` through the Kibana console proxy:

```json
{
  "size": 100,
  "track_total_hits": true,
  "query": {
    "bool": {
      "filter": [
        {
          "query_string": {
            "query": "VALUE OF --query"
          }
        },
        {
          "range": {
            "@timestamp": {
              "gte": "VALUE OF --date-from",
              "lte": "VALUE OF --date-to",
              "format": "strict_date_optional_time_nanos"
            }
          }
        }
      ]
    }
  },
  "sort": [
    {
      "@timestamp": {
        "order": "asc"
      }
    }
  ]
}
```

The `range` filter is present only when `--date-from` or `--date-to` is given.
Passing a JSON object to `--query` therefore does not work: it is searched for
as literal text.

An operator holding a saved EQL search uses `--eql` instead, which is sent to
`POST <index>/_eql/search` with `@timestamp` as the timestamp field,
`event.category` as the event-category field, and the date bounds as the EQL
`filter`:

```bash
python3 verify_integrity_report.py \
  --credentials-file case-1234-kibana.json \
  --eql 'any where tags == "case-1234"' \
  --date-from 2026-10-10T10:00:00.000Z
```

`--query` and `--eql` are mutually exclusive; both accept `--date-from` and
`--date-to`. The date bounds and the selection syntax apply only to the case
query. Automatically fetched evidence always uses unbounded `query_string`
searches, so a window or rotation event outside the operator's time range is
still acquired and verified.

The credentials file may contain an API key:

```json
{
  "kibana_url": "https://kibana.example.com",
  "api_key": "base64:..."
}
```

or basic-auth credentials:

```json
{
  "kibana_url": "https://kibana.example.com",
  "username": "svc-operator",
  "password": "secret"
}
```

`--kibana-url` overrides `kibana_url`. A saved Elasticsearch response can be
checked with `--events-file` instead of querying Kibana.

### Automated procedure

1. Build the pinned verifier image and run its focused unit tests. Require an
   expired leaf that was valid at the protected event timestamp to produce a
   🧣 warning while the result remains `PASS`; require expiry at event time to
   fail. Reconstruct the public Version 1 chain and signed-checkpoint vector
   byte-for-byte, including the SPKI key ID and deterministic Ed25519
   signature.
2. Start the fake Kibana endpoint.
3. Run `verify_integrity_report.py` in the Python 3.12 container with an API
   key, an index pattern, and the query `tags:case-36`.
4. Return eleven valid events, forcing the result count above the default
   ten-event detail limit.
5. Verify that stdout contains the compact summary and the full report file
   contains all event details and ends with `Overall result: ✅`.
6. Verify two independent run/segment chains when their events are
   interleaved.
7. Verify that a chain restart is accepted only at the first record of a new
   segment and that its previous-chain value matches the segment's computed
   genesis.
8. Return, in one query, an unsupported version, a malformed hit, a tampered
   hash, an event with a deleted chain value, and a valid event after those
   failures.
9. Verify that every event is reported, that the valid event after the errors
   is still checked, and that both stdout and the full report end with
   `Overall result: ❌`.
10. Repeat the Kibana query and the interleaved-chain case with an edited
   message body, and require both to fail. See **Negative control** below.
11. Repeat the Kibana query with `--size=5` while eleven events match. Require
    the verifier to reject the truncated result instead of reporting a green
    result for the five returned events.

### Expected result

```text
✅ PASS 11 event(s) checked: 11 passed, 0 failed
Full report written to .../report.txt
Overall result: ✅
─── TC-36 Kibana integrity report verification: PASS ───
```

The negative-control runs fail instead, naming the event they caught:

```text
❌ FAIL 11 event(s) checked: 10 passed, 1 failed
[hash] ❌ FAILED (SHA256): recorded 5f340d…, computed 2c2b66…
[chain] ❌ value FAILED (SHA256): recorded 4ded2c…, computed c69afa…
Overall result: ❌
```

A truncated query fails before verification and explains how to retrieve the
complete case:

```text
❌ Kibana query matched 11 event(s), but returned 5 because --size=5; increase --size so every matching event can be verified
Overall result: ❌
```

### Negative control

Every positive case has a matching negative control, each built by editing a
message body. Without them, a verifier that never recomputes a digest would
report the positive cases as passing.

1. **Complete result set.** The query `tags:case-36-truncated` matches eleven
   events but requests only five. The verifier must fail closed using
   Elasticsearch's exact `hits.total`; it must never issue a green report for
   a partial case.
2. **Kibana path.** The query `tags:case-36-tampered` returns the same eleven
   events with one body edited after indexing and its recorded hash left
   untouched. The body-hash layer must report `[hash] ❌ FAILED` for that event,
   the other ten must still pass, and the run must fail.
3. **Interleaved chains.** One body is edited *and* its `airgap.log.hash` is
   recomputed to match, so the body-hash layer accepts it. Only the chain value
   still commits to the original body, so the chain layer must report
   `[chain] ❌ value FAILED`.
4. **Mixed failures.** The tampered event in the mixed result set is also a
   genuine body edit, verified alongside the unsupported version, malformed
   hit, and deleted chain value.

Each control must exit non-zero, name the offending event, leave the untouched
events reported as passing, and end both stdout and the full report with
`Overall result: ❌`.
If any control ever passes, the corresponding positive case proves nothing.

### What it proves

An operator can query a tagged case, authenticate to Kibana with an API key or
basic credentials, and receive a compact pass/fail answer with an attachable
full report. The verifier does not silently downgrade unknown versions,
mistake independent chains for broken chains, accept undeclared chain breaks,
or report unchecked signature material as valid.

## TC-37 — Signed hash-chain rotation and automatic evidence acquisition

Verify a CA-issued log-signing certificate, an old-key-authenticated live
rotation, and automatic retrieval of every signed window needed to prove one
operator-selected event.

* Covers: REQ-52.11, REQ-52.12
* Implemented in: 0.1.15-SNAPSHOT
* Runner: `./run-testcase.sh 37`

The runner prints the complete positive report and all three negative-control
reports, including every selected and automatically fetched evidence event.
Set `TC37_QUIET=1` to print only the testcase verdict.

### Setup

The standalone runner follows the Compose override pattern used by TC-34 and
TC-35. It combines `docker-compose.kafka-transfer.yml` with
`docker-compose.tc37.yml` under a unique project name and starts:

1. a real `airgap-upstream` process built from the current source;
2. Elasticsearch 8.15.3; and
3. Kibana 8.15.3 using that Elasticsearch node.

The runner generates an Ed25519 CA and two CA-issued leaf certificates sharing
the signer URI `urn:airgap:test:tc37`. The real upstream writes OTLP JSON logs
with a three-record SHA-256 chain and old-key-signed anchors. After one complete
window exists, `configure-log-signing.py` atomically installs the replacement
paths and the runner sends `SIGHUP` to PID 1 in the upstream container. The
upstream then writes the certificate-rotation STATUS record, closes it with an
old-key signature, activates the replacement, and produces a complete
new-key-signed window.

The loader preserves every original OTLP JSON record in `event.original` and
materializes `@timestamp`, `tags`, `service.name`,
`airgap.log.run.id`, `airgap.log.window.id`, `airgap.log.seq`, and
`airgap.log.signing.new.key.id` as searchable Elasticsearch fields. It creates
separate good, changed-body, changed-timestamp, changed-severity, changed-hash,
and changed-signature indices. The
case tag is attached to one ordinary event in the new-key-signed window.
Signature and certificate verification run in-process through pinned Python
`cryptography` and `pyOpenSSL` packages, with the generated CA as the only
initial trust root; the verifier does not invoke an OpenSSL subprocess.

### Automated procedure

1. Generate the CA plus old and new leaf certificates, and build the real
   upstream binary.
2. Start the upstream, Elasticsearch, and Kibana through the TC-37 Compose
   override and wait for all three to become ready.
3. Wait for the upstream to write an old-key-signed window, update its
   configuration through the provisioning script, and send `SIGHUP`.
4. Wait for the real process to write an authenticated rotation and a complete
   new-key-signed window.
5. Index the preserved upstream records and searchable integrity fields into
   real Elasticsearch.
6. Send the verifier's JSON `query_string` wrapper directly to Elasticsearch
   with a tagged expression and an `@timestamp` range filter. Require exactly
   one selected event.
7. Call `verify_integrity_report.py` against real Kibana with that same
   expression and `--date-from`.
8. Require the verifier to fetch that record's complete run/window and its
   new-key-signed anchor.
9. Because the new key is not initially trusted, require a second evidence
   query for the unique rotation window announcing its key ID.
10. Validate the old anchor certificate against the CA, verify the rotation
   window and old-key signature, validate the announced new certificate, and
   then verify the selected window's new-key signature.
11. Report the original record as `selected` and all additional records as
   automatically fetched `evidence`.
12. Repeat the positive verification with a real `--eql` query and the same
   `--date-from`, requiring the same selected event, the same automatically
   fetched evidence, and the same verified signature.
13. Repeat through real Elasticsearch and Kibana with the selected body,
   original timestamp, severity, and recorded hash changed, and with the
   anchor signature changed. Each mutation must fail at the corresponding
   layer and end with `Overall result: ❌`.

### Expected result

```text
real Elasticsearch selected exactly one signed case event
selection=1 selected event(s); additional evidence automatically fetched
[hash] ✅ OK (SHA256)
[chain] ✅ value OK (SHA256)
[signature] ✅ verified (Ed25519)
Overall result: ✅
✅ tc37-signed-chain-test passed
```

### What it proves

The result is not based on fabricated search responses or logger-only fixture
objects. A real Air-gap service produces and rotates the signed chain, real
Elasticsearch executes the case and evidence queries, and real Kibana proxies
the verifier requests. An operator needs only the case query. The verifier
fetches bounded, identity-specific evidence, establishes the initial signer
through the configured CA, follows an old-key-authenticated certificate
transition, and rejects changed contents, hashes, or signatures. A running
service can adopt a CA-issued replacement on `SIGHUP` without an
unauthenticated gap in its local log chain.

## TC-38 — Repeated JSON logs and failed-mTLS reconnect rate

### Purpose

Reproduce a misconfigured mutual-TLS deployment using the actual upstream and
downstream binaries, not generated logger fixtures. Verify that failed
connections do not spin, repeated events remain machine-readable, and valid
credentials restore delivery.

### Run

```bash
cd tests/env
./run-testcase.sh 38
# Optional: retain the isolated containers and artifacts.
./run-testcase.sh 38 -pause
```

Requires host Go, Python 3, OpenSSL, and Docker Compose. The runner builds current
Linux AMD64 binaries, creates a one-day test identity in a temporary directory,
and starts `docker-compose.tc38.yml` with a unique project name. No Kafka,
external ports, existing certificates, or other running test stacks are used.

### Procedure and assertions

1. Start a TLS 1.3 downstream requiring a client certificate; start the random
   upstream without one. No unauthenticated random payload may be delivered.
2. Set `tcpRetryInterval=300`. Downstream handshake-failure timestamps must be
   at least 270 ms apart (30 ms scheduling/network tolerance), with at least
   eight observed failures across the two failing phases.
3. With `AIRGAP_LOG_REPEAT_INTERVAL=2000`, require a real, stable upstream
   server-authentication event to acquire an OTLP integer `airgap.repeat.count`
   greater than one, despite interleaved retry diagnostics. The initial event
   must omit the count; repeated events must preserve body, event name,
   severity, and original semantic attributes.
4. Recreate the upstream with interval `0`. Require at least five individual
   server-authentication events and no repeat-count attributes anywhere in its
   JSON log. This negative control proves suppression is configurable.
5. Recreate the upstream with a valid client certificate and key. Require
   downstream client-authentication evidence and actual `Random message`
   payload output.

### Expected result

```text
PASS: downstream observed repeated missing-client-certificate failures
PASS: Log rate limiting: repeated events grouped at the 2000 ms interval
PASS: Sender rate limiting: 300 ms reconnect interval respected (30 ms timing tolerance)
PASS: unauthenticated clients delivered no random messages
PASS: corrected client certificate authenticates and real payload delivery resumes
PASS: TC-38 repeated JSON logs and failed-mTLS reconnect rate
```

On success the runner removes its own isolated containers and temporary files.
Checks and the final verdict are green on success and red on failure, including
explicit sender rate-limiting and log rate-limiting checks. `NO_COLOR=1` disables
ANSI colors.
On failure it tears down the containers but preserves logs, binaries, and test
credentials at the printed artifact path. `-pause` preserves both.

## TC-39 — Properties comments and pinned-TLS SIGHUP

### Purpose

Reproduce the downstream reload failure caused by a commented configuration
line and
verify consistent comment handling in real upstream and downstream processes.
Use pinned mutual TLS to exercise strict configuration rereading, not just
log-file reopening.

### Run

```bash
cd tests/env
./run-testcase.sh 39
# Optional: retain containers and artifacts.
./run-testcase.sh 39 -pause
```

Requires host Go and Docker Compose. The runner builds Linux AMD64 binaries in
a temporary directory and generates fresh client/server identities and trust
entries using those binaries. It uses an isolated Compose network with no
published ports, Kafka, or deployment credentials.

### Procedure and assertions

1. Start both roles with full-line comments (including a commented `targetIP`),
   indented comments, and inline comments after spaces and tabs. Require real
   random payload delivery and the exact instance ID `tcp#1` in startup logs.
2. Send SIGHUP to each role. Require completion and successful pinned-TLS reload
   without TLS or signing reload errors. Require new payload after both reloads.
3. Add an uncommented unknown setting to downstream. Require a specific strict
   reload error and continued payload on the active connection.
4. Restore the valid configuration and require a successful reload.
5. Restart upstream to establish a fresh TLS connection and require new payload.

### Expected result

All checks and the final TC-39 verdict pass (green; red on failure).
`NO_COLOR=1` disables colors. Successful runs remove their containers and
temporary files. Failed runs tear down containers but retain artifacts at the
printed path; `-pause` retains both containers and artifacts.

## TC-40 — Downstream Kafka startup retry

### Purpose and run

Verify that downstream started before its local Kafka waits with ERROR retries,
recovers without a process restart, and can be stopped cleanly while waiting.

```bash
cd tests/env
./run-testcase.sh 40
```

Requires Go and Docker Compose. The runner builds current Linux AMD64 binaries,
uses the shared Kafka-transfer Compose topology with no published ports, and
explicitly starts downstream without dependencies or a restart policy.

### Assertions

1. With Kafka absent, require at least two producer-unavailable ERROR records
   and no FATAL/PANIC. Use `kafkaRetryInterval=500` and disable repeat suppression
   for this test.
2. Start Kafka, initialize topics, and require producer connection and transport
   listener startup. The downstream container's process start timestamp must
   remain unchanged and restart count must remain zero.
3. Start a random-source upstream and consume actual `Random message` payload
   from Kafka, proving downstream producer recovery.
4. For a separate shutdown control, recreate downstream targeting a closed local
   port with `kafkaRetryInterval=60000`. Once `Retrying in 60000 ms` confirms it
   has entered the retry wait, send
   SIGTERM and require exit code 0 within ten seconds, the startup-canceled
   message, and no FATAL/PANIC.

Successful checks and the final verdict are green; failures are red.
`NO_COLOR=1` disables colors. Successful runs remove containers and temporary
files; failed runs retain artifacts at the printed path. `-pause` retains both.

## TC-41 — Graceful upgrade from legacy JSON gap records

Verify that gaps written by dedup 0.1.10-SNAPSHOT in the legacy JSON format
are still exported by the current `create` after an in-place dedup upgrade,
without per-record errors.

* Covers: REQ-53, REQ-54
* Implemented in: 0.1.17-SNAPSHOT
* Runner: `./run-testcase.sh 41`

### Run

```bash
cd tests/env
./run-testcase.sh 41
# Optional: retain containers and artifacts.
./run-testcase.sh 41 -pause
# Negative control: the same scenario with create 0.1.16 must FAIL.
TC41_CREATE_REF=0.1.16-SNAPSHOT ./run-testcase.sh 41
```

Requires host Go, git tags, Docker Compose and the current dedup fat JAR
(`make build-java`). The legacy dedup is built from git tag
`TC41_LEGACY_TAG` (default `0.1.10-SNAPSHOT`) with host Maven, or the
`maven:3.9-eclipse-temurin-17` image when Maven is absent, and cached under
`${XDG_CACHE_HOME:-~/.cache}/airgap-tests/`. `TC41_LEGACY_DEDUP_JAR` and
`TC41_CURRENT_DEDUP_JAR` override the JARs. Without a current-JAR override,
host Maven resolves the exact project version from `java-streams/pom.xml`;
the runner requires that version's Linux AMD64 JAR and logs its path.
It never falls back to an older or higher-version artifact left in `target`.
The stack is isolated (single
Kafka broker, no published ports); both dedup versions share one state volume
and `APPLICATION_ID`, with `WINDOW_SIZE=100` and `MAX_WINDOWS=2`.

### Procedure and assertions

1. Produce `transfer` records keyed `source_0_<offset>` for offsets 0–399,
   omitting 5, 10–12 and 350. Start the legacy dedup and require JSON gap
   records `source_0:0` with `[[5],[10,12]]` (window purged once offset 200
   arrives) and `source_0:300` with `[[50]]`.
2. Stop the legacy dedup, produce offsets 400–599 omitting 450, and start the
   current dedup in place. Require a binary record `source:0:400`, the current
   dedup still running, and no binary record for window 0, so that window
   exists only in the legacy format. The new offsets push the restored
   windows 200 and 300 out of range; require tombstones for both
   `source:0:300` and `source_0:300` (REQ-54).
3. Run the current `create` with `limit=all`. Require exit 0, no
   `Failed to parse gap message`, no ERROR/FATAL records, and exactly one
   legacy-record summary line.
4. Require the bundle entry for `source`/0 to contain exactly
   `[[5],[10,12],[450]]`: the legacy-only window purged before the upgrade
   and the new post-upgrade gap. Gap 350 is absent because its window was
   purged and tombstoned after the upgrade.

### Expected result

All checks and the final TC-41 verdict pass (green; red on failure).
With `TC41_CREATE_REF=0.1.16-SNAPSHOT` the run fails: one parse ERROR per
legacy record and a bundle without `[5]` and `[10,12]`. `NO_COLOR=1` disables
colors. Successful runs remove containers and temporary files; failed runs
retain artifacts at the printed path. `-pause` retains both.

## TC-42 — Bounded gap topic: tombstones for purged windows

Verify that dedup repairs an existing delete-only gap topic at startup and
tombstones every purged window so the compacted topic keeps only active windows.

* Covers: REQ-54
* Implemented in: 0.1.17-SNAPSHOT
* Runner: `./run-testcase.sh 42`

### Run

```bash
cd tests/env
./run-testcase.sh 42
# Optional: retain containers and artifacts.
./run-testcase.sh 42 -pause
```

Requires host Go, Docker Compose and the current dedup fat JAR
(`make build-java`); `TC42_CURRENT_DEDUP_JAR` overrides the JAR and
`TC42_WAIT_SECONDS` (default 180) the compaction timeout. Without a JAR
override, host Maven resolves the exact project version and the runner
requires that version's Linux AMD64 JAR, not the first filename in `target`.
The selected path is logged; missing builds fail with instructions to rebuild.
The stack is
isolated (single Kafka broker, no published ports). Dedup runs with
`WINDOW_SIZE=100`, `MAX_WINDOWS=2`, `GAP_EMIT_INTERVAL_SEC=1` and a WARN-level
log4j configuration. The broker uses `log.cleaner.backoff.ms=1000` and the
gap topic initially `cleanup.policy=delete`, `segment.ms=2000`,
`min.cleanable.dirty.ratio=0.01`, `min.compaction.lag.ms=0` and
`delete.retention.ms=1000`.

### Procedure and assertions

1. Require the existing gap topic to have `cleanup.policy=delete`. Start a
   console consumer that captures every record, including tombstones, then
   start dedup and require it to repair the policy to exactly `compact`.
2. Produce 20 windows of `transfer` records keyed `source_0_<offset>`, one
   window every 2 seconds, each missing offset `N*100+5`, so every window is
   emitted and all but the last two are purged.
3. Require the latest captured record to be a tombstone for 18 keys and a live
   record only for `source:0:1800` and `source:0:1900`.
4. Require 18 dedup WARN lines `left the detection range with 1 missing
   offsets`.
5. Require at most 2 distinct keys physically in the gap topic once
   compaction and tombstone removal have run.
6. Run `create` with `limit=all` and a 1 GiB container memory limit.
   Require exit 0, no ERROR/FATAL records, and
   the bundle entry for `source`/0 to be exactly `[[1805],[1905]]`.
7. Insert three binary gap snapshots with `WINDOW_SIZE=5000000`, each missing
   every other offset. These are valid live windows within `MAX_WINDOWS=5200`
   and contain 7,500,000 singleton gaps, yielding approximately 77 MB of JSON.
   Run `create` twice under the same 1 GiB limit. Require exit 0 and Docker
   `OOMKilled=false`, stream-verify every absolute gap, and require the bundle's
   modification time to change on the second run. This reproduces the live
   fragmented state without generating weeks of duplicate snapshots.

### Expected result

All checks and the final TC-42 verdict pass (green; red on failure).
This small regression does not replace a 24-hour production soak test.
The pre-fix `create` is OOM-killed (exit 137, Docker `OOMKilled=true`) in the
fragmented-window phase.
With a dedup built before automatic gap-policy repair, the policy and
compaction checks fail. With a
dedup built before REQ-54 the tombstone, WARN and key-count checks fail (all
20 keys remain) and the bundle contains every window's gap. `NO_COLOR=1`
disables colors. Successful runs remove containers and temporary files;
failed runs retain artifacts at the printed path. `-pause` retains both.

## TC-43 — Upstream waits for Kafka at startup

Verify that upstream with `source=kafka` survives a missing local Kafka at
startup and forwards events once Kafka is up, without a restart.

* Covers: REQ-55
* Implemented in: 0.1.17-SNAPSHOT
* Runner: `./run-testcase.sh 43`

### Run

```bash
cd tests/env
./run-testcase.sh 43
# Optional: retain containers and artifacts.
./run-testcase.sh 43 -pause
```

Requires host Go and Docker Compose. The stack is isolated (single Kafka
broker, no published ports) and the containers have no restart policy.

### Procedure and assertions

1. Start downstream (`target=kafka`, topic translation `source` → `transfer`)
   and upstream (`source=kafka`, topic `source`, `kafkaRetryInterval=500`)
   while Kafka is not running.
2. Require at least 3 upstream WARN lines `Kafka consumer group client
   unavailable:`, no FATAL/PANIC, and the upstream container still running
   with its original start time and restart count 0.
3. Start Kafka and create the topics. Produce events to `source` until one
   arrives in `transfer`. Require delivery within 120 seconds, no
   FATAL/PANIC, and the same upstream process.
4. Restart upstream against a closed port (`127.0.0.1:1`) with
   `kafkaRetryInterval=60000`, wait for `Retrying in 1m0s`, then stop it with
   a 10-second timeout. Require exit code 0 and the log line
   `context cancelled while waiting for Kafka`.

### Expected result

All checks and the final TC-43 verdict pass (green; red on failure). With an
upstream built before REQ-55 (and without `kafkaRetryInterval`, which it does
not know) upstream logs `[FATAL] [PANIC] Error creating consumer group client
after retry` and exits, so step 2 fails. `NO_COLOR=1` disables colors.
Successful runs remove containers and temporary files; failed runs retain
artifacts at the printed path. `-pause` retains both.

## TC-44 — Kafka outage during a run: recovery and bounded failure logging

Verify that upstream and downstream survive a Kafka outage in the middle of a
run, resume on their own, and keep failure logging bounded. The logger's
repeat-grouping behavior is covered by Go unit tests; franz-go may expose only
a small number of terminal producer failures during an outage.

* Covers: REQ-56
* Implemented in: 0.1.17-SNAPSHOT
* Runner: `./run-testcase.sh 44`

### Run

```bash
cd tests/env
./run-testcase.sh 44
# Optional: retain containers and artifacts.
./run-testcase.sh 44 -pause
```

Requires host Go and Docker Compose. The stack is isolated (single Kafka
broker, no published ports) and the containers have no restart policy. The
default `AIRGAP_LOG_REPEAT_INTERVAL` (10 s) is used. `TC44_OUTAGE_SECONDS`
(default 60) sets the outage length.

### Procedure and assertions

1. Start Kafka, downstream (`target=kafka`, translation `source` →
   `transfer`), an upstream with `source=random` at 20 events/s, and an
   upstream with `source=kafka` reading `source` with `logStatistics=5`.
   Require an event produced to `source` to arrive in `transfer`.
2. Stop Kafka for 60 seconds, then start it again.
3. Require an event produced to `source` after the restart to arrive in
   `transfer`, and the `transfer` offset to grow from the random upstream.
4. Require all three containers to be the same processes (start time,
   restart count 0), still running, with no FATAL/PANIC.
5. Require downstream to write at most 60 `Failed to send message` lines for
   the outage. Report any `Message repeated` summaries observed, but do not
   require a fixed number of callbacks or summaries.
6. Require the `source=kafka` upstream to write at most 40 `Kafka status
   changed to error` lines, a `Kafka status restored to running` line after
   the restart, and `kafka_status` `running` in its last STATISTICS line.

The runner prints the outage log lines (first records and any `Message repeated`
summaries) for downstream send failures and upstream status changes, in green
when the logging check passes and red when it fails.

### Expected result

All checks and the final TC-44 verdict pass (green; red on failure). With
binaries built before REQ-56 the processes recover, but downstream writes one
line per failed send (about 700) and the logging check fails.
`NO_COLOR=1` disables colors. Successful runs remove containers and temporary
files; failed runs retain artifacts at the printed path. `-pause` retains both.

## TC-45 — Mixed-version upgrade: UDP and plain TCP

Verify event compatibility between `0.1.10-SNAPSHOT` (legacy) and
`0.1.17.1-SNAPSHOT` (modern), independently of the current working tree.

* Covers: REQ-19 (fragmented payloads), REQ-35 (TCP transport).
* Added in: 0.1.17.1-SNAPSHOT.
* Runner: [tc45-mixed-version-upgrade-test.sh](../env/tc45-mixed-version-upgrade-test.sh),
  selected by [45.env](../env/testcases/45.env).
* Compose: [docker-compose.tc45.yml](../env/docker-compose.tc45.yml) over
  the shared Kafka-transfer base.

### Run

```bash
cd tests/env
./run-testcase.sh 45
# Optional: retain containers and artifacts.
./run-testcase.sh 45 -pause
```

Requires host Git, Go, Make, Docker Compose, a running Docker daemon, and
both release tags locally. Missing tags can be fetched with
`git fetch origin tag 0.1.10-SNAPSHOT tag 0.1.17.1-SNAPSHOT`.
The runner builds Linux AMD64 binaries from archived release sources,
using each release's version generator, and records the resolved commit
IDs. ARM64 Docker hosts require AMD64 emulation. No prebuilt application
binaries or LogGenerator installation are required.

### Matrix

| Upstream | Downstream | Transport | Expected |
| --- | --- | --- | --- |
| 0.1.10-SNAPSHOT | 0.1.17.1-SNAPSHOT | UDP | Exact delivery |
| 0.1.17.1-SNAPSHOT | 0.1.10-SNAPSHOT | UDP | Exact delivery |
| 0.1.10-SNAPSHOT | 0.1.17.1-SNAPSHOT | Plain TCP | Exact delivery |
| 0.1.17.1-SNAPSHOT | 0.1.10-SNAPSHOT | Plain TCP | Exact delivery |

Transport TLS, including pinned keys, is intentionally excluded.
`0.1.10-SNAPSHOT` does not implement transport TLS. This case does not
certify encrypted UDP, compression, configuration-file migration, or a
live rolling restart; it checks the mixed-version pairings encountered
when either endpoint is upgraded first.

### Procedure and assertions

1. Start an isolated Kafka broker, with no published ports. For each matrix
   row, create fresh single-partition source and destination topics.
2. The [fixture](../env/lib/tc45fixture/main.go) seeds six deterministic
   records of sizes 0, 1, 128, 1400, 8192, and 32768 bytes, checking source
   offsets 0–5. Binary values include non-text bytes.
3. Start downstream, wait up to 60 seconds for its listener log, then start
   upstream. Use `source=kafka`, `target=kafka`, `payloadSize=1400`,
   and compression disabled. Translate the source topic
   to the destination; startup/status events go to a separate internal topic.
   The larger records exercise multipart reassembly.
4. Within 40 seconds, require exactly six destination records whose keys
   are the original `sourceTopic_0_offset` identities and whose values
   match byte-for-byte, including the empty value. Unknown identities,
   altered values, consumer errors, missing records, and duplicates fail.
   Observe for another two seconds after all six arrive to detect duplicates.
5. Require both role containers still running with restart count zero and
   no FATAL/PANIC log entries. Save per-scenario configs, logs, and verdicts,
   stop the roles, and repeat for the next row.

### Expected result and artifacts

All four rows and the final TC-45 verdict pass. `NO_COLOR=1` disables colors.
Normal success removes the isolated Compose stack and temporary files.
Failure returns nonzero, removes the stack, and retains artifacts at the
printed path. `-pause` retains both the stack and artifacts; the last
scenario's roles have been stopped, while Kafka remains available.
The artifact directory contains `legacy.commit`, `modern.commit`, archived
sources and built binaries, plus each scenario's configurations and logs.

## TC-46 — Bounded dedup state and transaction-safe crash recovery

* Covers: REQ-4, REQ-59.
* Implemented in: 0.1.18-SNAPSHOT.
* Runner: [verify-dedup-state.sh](../env/verify-dedup-state.sh),
  selected by [46.env](../env/testcases/46.env).
* Compose: [docker-compose.dedup-state.yml](../env/docker-compose.dedup-state.yml).
* Assertions: [DedupStateIT.java](../../java-streams/src/test/java/nu/sitia/airgap/streams/DedupStateIT.java).

### Run and setup

```bash
cd tests/env
./run-testcase.sh 46
# Or include it in the automated chain:
./run-testcases.sh 46
```

Requires Docker Compose with a running Docker daemon, Maven and Java 17+.
No prebuilt JAR, Go binary or LogGenerator is required. The runner builds the
current working tree and runs the normal Java unit suite plus the Maven
`docker-tests` integration profile.

Kafka runs in an isolated Docker Compose project; dedup runs as separate host
JVM processes with real RocksDB state. The broker binds only to localhost port
19092; set `DEDUP_TEST_KAFKA_PORT` to use another free port, or `KAFKA_IMAGE`
to select another compatible broker image. Each test uses unique
application/topic names and fresh temporary local state directories.

The broker defaults to delete-only, 12-hour retention, reproducing the unsafe
changelog defaults found during soak testing. Its message limit is increased
only so the oversized legacy fixture can be seeded; dedup's producer retains
the default `max.request.size=1048576`.

### Procedure and assertions

1. **Crash after commit:** start dedup with a ten-minute legacy snapshot
   interval and a 100 ms commit interval. Send `export_0_1` and wait for its
   committed output. Force-kill dedup, restart with an empty local state
   directory, then send the delayed copy and `export_0_2`. Require committed
   output keys exactly `[export_0_1, export_0_2]`.
2. **Oversized legacy migration:** seed a Java-serialized detector with two
   five-million-offset windows containing alternating received/missing
   offsets. Require the fixture to exceed 1 MiB. Start dedup, send the next
   unique event, and require committed output without an oversized-record
   crash. Kill it, cold-restore again, send old duplicates and a new marker.
   Require only the unique events and inspect committed changelog records:
   new nonlegacy state values must be at most 8,192 bytes.
3. **Existing changelog policy:** pre-create a delete-only changelog. Start
   dedup and require its effective policy to be `compact` before processing.
4. **New changelog policy:** remove the pre-created changelog, start dedup
   against the delete-only broker default, and require the Streams-created
   changelog to use `compact`.
5. **Crash before commit:** start dedup with a five-second commit interval.
   Observe the first output physically with a `read_uncommitted` consumer
   and confirm it is not visible with `read_committed`. Force-kill dedup,
   cold-restore, resend the original event and a new marker. Require
   committed keys exactly `[export_0_1, export_0_2]`: the abandoned
   transaction must not introduce a visible duplicate.

### Expected result, evidence and limits

All five integration tests and the normal unit suite pass; Maven and the
runner exit zero and print a final TC-46 PASS summary. Any assertion, startup,
build or teardown failure returns nonzero.

Before the fix, the first three regression scenarios failed: the crash test
produced `[export_0_1, export_0_1, export_0_2]`, oversized state failed at the
producer limit, and the changelog remained delete-only. After the fix, these
scenarios pass along with the two additional policy/abort-replay checks.

Maven reports remain under `java-streams/target/surefire-reports/` and
`java-streams/target/failsafe-reports/`; child JVM logs remain under
`java-streams/target/dedup-it-logs/`. The isolated stack is removed on success
or failure. `-pause` is unsupported and explicitly rejected.

This case proves bounded state writes and transaction-safe duplicate history
across hard crashes and cold restoration. It does not test the UDP transport,
TLS/ACL enforcement, actual 12-hour retention expiry, production-scale
throughput or a 30-day soak. State already deleted before upgrade is not
reconstructed. TC-9 separately checks the packaged Java 17 container's
Kafka-outage and restart stability.

## TC-47 — Upstream self-recovery from memory watermark pauses

* Covers: REQ-60, REQ-8a
* Implemented in: 0.1.18-SNAPSHOT
* Runner: `./run-testcase.sh 47`

From the repository root:

```bash
bash tests/env/run-testcases.sh 47
```

The normal Go suite includes the memory recovery unit regressions:

```bash
go test ./src/upstream ./src/kafka
```

### Setup and procedure

Requires Go and Docker Compose. The standalone runner builds the current
upstream and test helper for the Docker engine's native architecture; no
prebuilt application binary or LogGenerator is used. It creates a unique
isolated Compose project with no published ports.

1. Run the upstream cgroup regression test in a real 1 GiB container.
   Disable automatic GC and its soft memory trigger **only in this fixture**
   to deterministically represent idle unreclaimed heap. Allocate and touch
   pages in that same process until cgroup usage exceeds 83%. Retain small
   live buffers for 60 concurrent waiters and drop the other references.
   Call the production memory controller using the default watermarks.
   Require every waiter to resume within ten seconds and measured total
   usage to reach the low watermark. No helper process exits or releases
   memory, and the fixture does not run GC for the controller.
2. Start a real Kafka broker and create `transfer` with 30 partitions. Seed
   1,000,020 acknowledged records of 1,024 bytes round-robin **before**
   starting upstream. Timestamps are ten minutes old so the delayed group
   can drain without waiting for wall-clock ageing.
3. Start the real upstream in a separate 1 GiB cgroup, with two sending
   groups (`sec0` and `sec-120`) and default memory/fetch settings. A TCP
   drain records the byte count; statistics and resume messages are enabled.
4. Require both groups to contain 30 partition rows with lag zero, and the
   sink to receive at least `2 * 1000020 * 1024` payload bytes. Require the
   same upstream process to remain running with zero restarts, no OOM kill
   and no `abandoned subscription` messages.

The drain deadline is one hour to accommodate slow developer machines;
this is not a throughput threshold. The deterministic first phase **requires**
a pause and recovery. The backlog phase may remain below the high watermark
with the corrected defaults; it verifies complete delivery, not a mandatory
second pause.

### Before/after evidence and limits

Before the fix, the unit tests failed on equal Go/resume targets and missing
reclamation. The real cgroup test left all 60 waiters paused and usage around
937 MB until its deadline. After the fix, reclamation returned the idle heap
to the OS while retaining the live buffers, reducing measured usage below
the resume threshold.

Failure returns nonzero and preserves the work directory printed in the
verdict, including logs, seed acknowledgement and both groups' lag reports.
Success removes only this project's containers, volumes and temporary
directory. `-pause` is unsupported.

This case does not certify UDP delivery, authentication, every large-record
memory envelope or production-scale soak behavior. It cannot require progress
when the live working set itself exceeds the resume budget.

The Go production-warning tests additionally verify startup/shutdown warnings
for enabled targets with fewer than ten percentage points below the resume
watermark (including 69/70 and 45/50), disabled override (0/70), the 60/70
non-warning boundary, and effective environment/CLI overrides. Separate
subprocess tests require 70/70, 80/70 and 100/70 to fail promptly during
startup with an actionable diagnostic, before contacting Kafka.

The warning tests also cover high/low watermark gaps of one and four
percentage points (warn), five points (no narrow-hysteresis warning), combined
Go-headroom/hysteresis risks, and the non-Kafka-source exemption.

## TC-48 — Periodic memory-stall STATUS and recovery

* Covers: REQ-60, REQ-8c
* Implemented in: 0.1.18-SNAPSHOT
* Runner: `./run-testcase.sh 48`

From the repository root:

```bash
bash tests/env/run-testcases.sh 48
```

Requires Go and Docker Compose. Builds current upstream, downstream and helper
for the Docker engine's native architecture. Uses an isolated Kafka broker,
plaintext TCP transport and a 192 MiB upstream cgroup; no published ports.

1. Start upstream with statistics disabled and a two-second stall-alert
   interval. Hold 120 MiB in a separate process **inside the same cgroup**
   for sixteen seconds, keeping total usage above the resume threshold
   despite upstream's reclamation. Wait for the production pause transition.
2. Produce an event during the pause. Require at least two local stall WARNs.
   After the helper releases pressure, require the resume transition,
   cessation of periodic alerts, consumer lag zero, and no restart or OOM.
3. Repeat with `memoryStallStatusIntervalSeconds=0`. Require a real pause
   and recovery, but no periodic local or downstream stall alerts.
4. Read the internal and normal event topics to their known end offsets.
   Require repeated stall STATUS records with usage/limit/resume/source
   details in the internal topic, none from the disabled run, and none in
   the normal event topic.

This is an observability test, not the self-recovery proof: TC-47 separately
requires recovery without an external process releasing memory. The Go unit
suite additionally verifies the 60-second default, property/environment/CLI
precedence, invalid intervals, exact first/repeat boundaries, recovery timer
reset, single emission across 60 concurrent callers, STATUS framing and
error propagation, and repeated local logging plus cancellation with a
blocked transport. Downstream STATUS is best effort, not guaranteed delivery.

Failure preserves the printed work directory and diagnostics; success removes
only the isolated project's containers, volumes and temporary directory.
`-pause` is unsupported.

## TC-49 — Delayed Kafka subscription stability

* Runner: `./run-testcase.sh 49`

An end-to-end phase runs upstream and downstream services over UDP with
three Kafka consumer groups configured for immediate, three-minute and
24-hour delivery. It sends 36 records to each of three source partitions
with timestamps chosen to trigger roughly one-minute waits. It verifies
the downstream Kafka records and committed offsets, checks for abandoned
subscriptions, and checks both services remain running and shut down cleanly.

The runner prints the paths of its upstream and downstream logs at startup.
With `./run-testcases.sh --log-dir tmp/logs 49`, the logs are retained in a
new `tmp/logs/tc49.XXXXXX/` directory on success or failure; without
`--log-dir`, they are under `tests/env/tmp/tc49.XXXXXX/`. The directory also
contains service console logs and, on failure, Kafka startup and broker logs.
The upstream log can be followed while the test runs.

The separate Kafka regression phase runs the franz-go delayed-delivery
integration test (`TestFranzUpstreamWithKafka`) inside the isolated stack:
it seeds 100 records into a fresh topic and consumes them with an immediate
and a three-second-delayed consumer group, checking record ids, order, that
no record is delivered before its timestamp plus the configured delay, and
clean consumer shutdown. The Go unit suite additionally checks that failed
deliveries are not marked for commit and that cancellation interrupts a
pending delayed delivery (`TestFranzBatchDoesNotMarkFailedDelivery`,
`TestFranzBatchCancelsBeforeDelayedDelivery`).

This is not a 24-hour soak or a production throughput benchmark. Requires Go
and Docker Compose. The isolated project uses the Docker engine's native
architecture; `-pause` is unsupported.

### Delayed delivery with franz-go

Long delayed-delivery waits no longer close and reopen subscriptions (the
Sarama-era bounded pause/resume mechanism, dedicated rereaders and
"closed dead subscription" messages are gone). The franz-go consumer delivers
each bounded poll batch per partition, waiting per record until its timestamp
plus the configured delay has passed; the next batch is not polled until the
current one is delivered, so at most one poll batch (up to
`kafkaChannelBufferSize` records) is held per group. Rebalances remain allowed
while waiting: when partitions are revoked, their in-flight deliveries are
cancelled and delivered offsets are committed. `kafkaMaxProcessingTimeMs` and
`kafkaDelayedReadBuffer` remain accepted for configuration compatibility but
no longer control delivery. The behavior requires no downstream connection,
ICMP or acknowledgment.

## TC-50 — Create/resend after downstream Kafka outage

* Runner: `./run-testcase.sh 50`

An isolated upstream-to-downstream UDP pipeline uses separate two-broker
Kafka clusters and the deduplicator. After four baseline records, the test
stops both downstream Kafka brokers while leaving upstream Kafka running.
It sends five more records and verifies that downstream's aggregated ERROR
diagnostic accounts for five dropped events, including any discarded queued
records. The test uses a one-second repeat interval rather than requiring a
log line for each event. After restarting downstream Kafka, four later records
make the missing offsets detectable.

The test checks that `create` exports exactly the five outage offsets and
that `resend` restores all 13 original records to the clean topic exactly
once with their original payloads. A second `create` export must contain no
remaining gaps. Both upstream Kafka brokers and all three applications must
remain running without restarting.

The test needs Go, Python 3, Docker Compose and a built deduplication fat
JAR under `java-streams/target`. It uses one source partition and checks a
detectable interior gap, not missing tail records or production throughput.
Failure artifacts are retained in the printed `tests/env/tmp/tc50.XXXXXX`
directory; `-pause` is unsupported.

## TC-51 — TCP and TLS transport throughput

* Runner: `./run-testcase.sh 51` or `./run-testcases.sh --log-dir tmp/logs 51`

Runs the production upstream and downstream TCP adapters over real loopback
sockets in a Linux container, separately for plain TCP, CA-verified TLS 1.2
and CA-verified TLS 1.3. Each connection carries 20,000 records with 256-byte
payloads through production framing and parsing. Every received ID and
payload must match, in order, and delivered throughput must reach at least 5,000
events/second for each transport. Results include elapsed time and measured
EPS. The threshold catches the former blocking 1 ms health probe per frame;
it is not a production capacity target.

TCP peer closure is detected by a background connection reader rather than
per-frame read deadlines. The Go regression suite checks idle closure and
reconnection for TCP and both TLS versions, stale connection failures and
monitor shutdown. TC-22 and TC-44 exercise receiver restart recovery; none of
these tests makes a successful TCP write a downstream acknowledgment.

Requires Go and Docker. TLS uses an ephemeral test certificate and verifies
the server certificate. Kafka, deduplication, disk I/O, physical-network
latency and rate limiting are intentionally excluded; TC-16 remains the
separate end-to-end UDP performance procedure. Run on a machine with spare
CPU capacity, without race instrumentation, to avoid load-induced failures.
`-pause` is unsupported.

## TC-52 — Sustained Kafka → upstream → downstream → Kafka throughput

* Runner: `./run-testcases.sh --log-dir tmp/logs 52`
* Requires Go, Docker, OpenSSL and Python 3.

An isolated source Kafka broker and a separate target Kafka broker each use
ten partitions. One upstream process runs one configured sending thread.
The consumer processes its ten partition claims concurrently; this is one consumer
group, not ten groups retransmitting the same records.
The workload cycles through every payload size from 400 to 1,600 bytes,
including fragmentation boundaries. UDP, plain TCP and CA-verified TLS 1.3
each run for **five measured minutes**, after a 20-second warmup.

Delivered EPS is counted by a `read_committed` consumer of the target Kafka
topic, not by upstream socket writes or downstream's enqueue statistics.
Every payload, partition, sequence and timestamp is validated, and final
acknowledged source and delivered target counts must agree. Missing,
duplicate or corrupted records fail the case; losses are not concealed.
There is no fixed EPS pass threshold: compare measured results on the same
hardware and with identical settings.

The load generator keeps at most 10,000 active records outstanding to bound
its queue and application backlog. After five seconds overdue, a record's
load credit is released while its identity remains tracked as missing, so a
lossy baseline stays under load. Late deliveries remain validated and counted.
100,000 overdue records abort an excessively lossy workload. Kafka topic
retention is bounded to 100 MiB per partition with 16 MiB segments; retained
test data must not be used as a complete post-run record inventory.

Each run retains binary build metadata, exact properties, per-second
delivered rates and Kafka lag, source/target counts, mean generation-to-Kafka
latency, Docker CPU/memory/I/O samples and all service logs in the printed
`tc52.XXXXXX/` result directory. These are local-container measurements with
single-broker replication, not production capacity certification.
The UDP phase enables `enableRxqOvfl` so downstream statistics include Linux
socket receive-queue drops (`SO_RXQ_OVFL` and `SO_RXQ_OVFL_TOTAL`). These count
datagrams, not missing application records; loss of one fragment can prevent
an entire record from being delivered. A zero counter does not rule out loss
elsewhere in the path. UDP remains best effort under saturation, and any
missing record still fails the test, including records sent during warmup.
After the retained-results path and before the final verdict, the runner
prints a Markdown table of delivered EPS for the selected transports, rounded
to whole events/second with thousands separators. Values come from this run's
`summary.json` files. Failed measurements include their actual duration and
error; missing or invalid summaries display `N/A` and fail the case.

Settings:

```bash
# Defaults: all three protocols, 300 measured seconds, 20 seconds warmup.
./run-testcase.sh 52

# Short fixture validation only; not a five-minute performance result.
TC52_DURATION=8 TC52_WARMUP=3 ./run-testcase.sh 52

# Run exactly the same harness against frozen baseline or candidate binaries.
TC52_BIN_DIR=/absolute/linux-binary-directory TC52_PROTOCOLS="tcp tls" ./run-testcase.sh 52
```

`TC52_BATCH_SIZE` defaults to the batch-calibrated downstream setting, or
the maximum currently accepted value, 512, outside a calibrated batch.
`TC52_KAFKA_POLL_SIZE` controls upstream `kafkaChannelBufferSize`, retaining
the batch-calibrated upstream setting, or the application default of 4 outside
a calibrated batch. Explicit testcase settings override calibrated defaults.
`TC52_TCP_ACK_MODE` defaults to `0` (legacy socket-write delivery and Kafka
leader acknowledgements). A positive value enables Kafka-confirmed application
ACKs and `acks=all` on both TCP/TLS endpoints; the harness verifies each
endpoint actually activates the requested mode and `TC52_TCP_ACK_MAX_IN_FLIGHT`
window (default 256). UDP is unaffected. Batch calibration separately tunes
positive ACK modes for TC-59; TC-52's default delivery mode remains unchanged.
`TC52_WINDOW` defaults to 10,000; increase it if the measured active
window limits the pipeline rather than the applications. Keep both settings
identical between comparisons. `TC52_LOAD_BIN` can supply a frozen Linux load
helper; its build metadata is retained alongside the application metadata.
The unmodified 0.1.20 downstream dispatcher sent at most one batch per 10 ms
tick, nominally capping a batch of 512 at 51,200 Kafka records/s and a batch of
32 at 3,200/s. The new dispatcher instead wakes immediately for full batches
and bounds pending storage; the 10 ms tick flushes partial batches.

`bash tests/env/calibrate-test-kafka.sh RESULTS_DIR [BIN_DIR]` reuses this
strict workload over TCP to compare upstream poll limits and downstream buffer
sizes. It retains all trials, repeats combinations and selects smaller
settings within 5% of the fastest median delivered EPS. See
[Kafka buffering calibration](../../README.md#calibrating-kafka-buffering-in-docker).
It is also run once by the batch runner, before UDP calibration and testcase
execution. Start and selected/effective settings appear in the terminal and
live `overview.log`; evidence is retained under `kafka-calibration/`.
Recommendations are inherited by the batch's Kafka-backed application paths,
including standalone Docker/native test runners. Deliberate test-specific
environment/CLI overrides are preserved. Failure aborts batch setup, not an
individual testcase. Production defaults are not changed.
Calibration now has separate legacy and Kafka-confirmed stages. Each selects
poll/buffer settings independently, with the confirmed stage also sweeping
positive ACK modes and in-flight windows (default 256/512/1024/4096). Smaller
windows within 5% of fastest median throughput are preferred after poll/buffer
selection, before ACK batch size. Positive modes never compete against
legacy delivery. The batch runner can atomically
save editable profiles with `--save-calibration [PATH]` and skip both Kafka
and UDP preflights with `--load-calibration [PATH]` (default `calibration.json`).
Saving always runs full Kafka and UDP calibration regardless of testcase
selection; the file is replaced only after both succeed.
See [saving and reusing calibration](../../README.md#saving-and-reusing-testcase-calibration)
for JSON validation and override precedence.

For a historical health-probe comparison, freeze the unmodified
`0.1.19-SNAPSHOT` (`3cfd517b066d8214b65a5d489a3cf2db7ea5007c`) applications
before applying the tester's `MSG_PEEK | MSG_DONTWAIT` patch to its upstream
adapter in an isolated checkout. Run both upstream binaries with the same
frozen historical downstream and load helper, using identical settings.
This before/after pair isolates the supplied patch; comparing either with
0.1.20 also includes other intervening production changes. The tag matches
the old blocking probe but does not establish the tester's exact build.
Historical runs retain their fragmentation-boundary defect: report missing
records and the failing verdict alongside delivered EPS rather than fixing
the historical source or relaxing delivery checks.
The old blocking probe can also make healthy records take longer than the
five-second credit expiry. Credit replacement then grows the backlog until
the overdue-record safety limit aborts the run. In that case, report the
actual measured duration, not a five-minute result, and do not classify all
remaining outstanding records as confirmed transmission losses.
`-pause` is unsupported.

## TC-53 — UDP receiver batching and loss regression

* Runner: `./run-testcases.sh --log-dir tmp/logs 53`
* Requires Go and Docker.

This isolated fixture builds the actual downstream binary for the Docker
host's architecture and sends production-protocol UDP datagrams directly to
its bound receiver using a single paced sender socket. It sends a burst,
idles, sends one sparse probe, and leaves the wire quiet for the full sparse
latency limit before repeating. The helper does
not wait for Kafka delivery before scheduling later datagrams.

Every test record is consumed from the isolated target Kafka topic and
validated byte-for-byte, including its protocol topic/partition/offset
identity, stress payload sequence and timestamp. Duplicate, unexpected,
missing or corrupt records fail; the run requires exact expected
cardinality and final per-partition Kafka end offsets. Payload timestamps
are deterministic per-run identities; separate send-time measurements
track sparse-probe latency without storing a timestamp for every record.
Sparse-probe send-to-Kafka latency has a configurable upper
bound, so a partially filled batch cannot silently wait for a long batch
timeout. The runner also records the downstream container's `/proc/net/snmp`
before and after the workload, requires zero `Udp:RcvbufErrors` delta, and
checks the downstream `SO_RXQ_OVFL` plus UDP batch/datagram/queue telemetry.
No host sysctl is changed. The workload and diagnostics are retained in the
printed `tests/env/tmp/airgap-tc53-<run-id>` directory; `-pause` is unsupported.

This transport-isolating regression starts at the UDP wire protocol and ends
at downstream Kafka. It does not exercise production upstream delivery,
deduplication or end-to-end retry behavior, and is not production capacity
certification. Optional CPU contention is intentionally omitted; qualify
capacity and host-specific contention separately.

Defaults provide a short smoke run: 3 cycles of 2-second 10,000-datagram/s
bursts, each followed by 1 second idle, one sparse probe and a 2.1-second
quiet observation interval, with 600-byte payloads. Even with idle set to zero,
probes follow at least 100 ms of silence. A longer repeated-burst qualification can run:

```bash
TC53_RATE=60000 TC53_DURATION=30 TC53_IDLE=60 TC53_CYCLES=10 ./run-testcase.sh 53
```

For a sustained 10-minute run without inter-cycle idle:

```bash
TC53_RATE=60000 TC53_DURATION=600 TC53_IDLE=0 TC53_CYCLES=1 ./run-testcase.sh 53
```

`TC53_MAX_SPARSE_LATENCY` defaults to 2 seconds, `TC53_DRAIN_TIMEOUT` to 30
seconds, and `TC53_BATCH_SIZE` to 512 (maximum supported). The helper bounds
its exact-identity bitmap to 50 million expected records and rejects larger
workloads rather than weakening verification.

`TC53_WORKERS` defaults to 10, matching downstream's normal default and
TC-52. The receiver uses one socket and a shared work queue. Use
`TC53_WORKERS=1` explicitly for a single-worker diagnostic, not as the
production-default configuration. Earlier single-worker diagnostic runs
lost records under sustained load; retain and report those failures rather
than treating this fixture as a zero-loss guarantee.

The runner samples Docker CPU/memory/I/O for only its own downstream and Kafka
containers, retaining `docker-stats.jsonl` and sampler errors alongside the
exact properties, workload, Kafka/receiver logs and socket counters.
CPU priority, GC settings, host sysctls and queue capacity are not adjusted.

## TC-54 — UDP pacing comparison

* Runner: `./run-testcases.sh --log-dir tmp/logs 54`

Reuses TC-52's Docker Kafka-to-Kafka UDP pipeline. `run-testcases.sh` runs
`calibrate-test-udp.sh` once before the batch, without injecting a stall. It
runs the combined `upstream --calibrate` / `downstream --calibrate`
calibration (see TC-62) on the stress topology, with the batch's current Kafka
settings as the only Kafka candidates. The UDP profile's pacing rate is tested
with 2, 10, and 20 downstream workers; lossy candidates are excluded, and
rates within 1% of the best count as tied, preferring fewer workers.
The pacing recommendation is a default for UDP upstreams throughout that batch; TCP/TLS and explicit
pacing settings (including zero to disable pacing) are unchanged. Testcases
that require their original load or settings set `TC_UDP_CALIBRATION=0` in
their manifests (TC-16, 25, 30, 31, 45, 47, and 48). A failed preflight aborts
the batch before any testcase starts.

TC-54 reuses the batch's result (or runs the shared preflight when invoked
standalone). It runs **unpaced**, **paced with fixed settings**, and **paced with
the calibrated settings**, in that order. Each mode uses the same binaries,
400–1,600 byte payloads, fresh Kafka state, a three-second warmup and 20 measured
seconds. During each measurement, pauses the isolated downstream container, requests a
20 ms wait, then unpauses it. The actual stall also includes Docker command
overhead and varies by host.

Both paced modes must deliver every acknowledged record with zero socket drops.
Missing records in the unpaced baseline are reported without failing the test.
Duplicate or corrupt records, infrastructure errors, and incomplete
measurements fail any mode. TC-52's original strict delivery checks are unchanged.

The final table reports delivered EPS, p99 generation-to-Kafka latency
(rounded up to the nearest millisecond), missing records and UDP socket drops.
Latency is measured only for records delivered within the measurement window.
Below the table, TC-54 prints the calibrated properties for the current Docker
host. The results directory retains each mode's exact configuration and logs
and a copy of `pacing.properties`. With `--log-dir`, shared preflight logs and
the original recommendation are retained in that directory's `udp-calibration/`.
A successful preflight does not guarantee delivery during the injected stall.

The default test caps (12,000 datagrams/s and 14,000,000 encoded payload bytes/s)
are conservative fixture settings, not production recommendations. Override
them with `TC54_DATAGRAMS_PER_SECOND` and `TC54_BYTES_PER_SECOND`;
`TC54_BURST_DATAGRAMS` adjusts the packet burst for both paced modes, and `TC54_DURATION` and
`TC54_WARMUP` control the phase lengths. The sender shares
one budget across all sending threads, including fragments and control
datagrams, with a default burst of 32 datagrams and at most 64 KiB of payload.
Pacing does not change `eps` or require a return path across the diode.

## TC-55 — Source separation and scoped resend

* Runner: `./run-testcases.sh --log-dir tmp/logs 55`
* No UDP calibration; does not support `-pause`.
* The common-clean-topic flow requires Maven and a JDK, and uses the TC-46
  broker fixture's loopback port (`DEDUP_TEST_KAFKA_PORT`, default 19092).

Compiles Linux upstream/resend binaries and focused Go test binaries. Isolated
Docker tests verify default/configured source IDs across restarts without
identity files or confirmation, startup/discovered-topic underscore rejection,
normal/encrypted/empty/lost-event IDs, source routing, and bundle scoping.
One-to-one upstream topic translations are reversed for resend reads and
restored in retransmitted IDs.

A dedicated Kafka broker verifies default raw-topic creation, growth from two
to five partitions, and actual persistence in partition 4. A real upstream
Kafka-to-UDP-to-downstream-handler-to-Kafka flow starts two upstream processes
before the source topic exists. They read identical source offsets under two
different IDs and must land in different raw topics. An actual resend binary
replays only its source's entry from a mixed-source bundle. A separate consumer
test discovers a topic created after startup and reads its retained record.

An additional end-to-end test uses native upstream/downstream binaries, a
dedup child JVM and Docker Kafka. Two independent consumer groups represent
redundant upstreams with the same source ID. A new matching source topic is
created after startup, retained records are produced, and SIGHUP is sent to
both upstreams. The test verifies both copies in the automatically created
raw topic, waits for dedup to commit all raw copies, and verifies exactly one
copy of every identity and payload in the existing common clean topic.
Neither downstream nor dedup is restarted. Discovery uses metadata refresh;
SIGHUP is handled but is not required to discover matching topics.

Deduplicator discovery, missing-gap-topic startup, raw partition growth,
changelog expansion, cold restore and active-owner failover are covered by
TC-46. Run both cases, and the full Linux suite, before production enablement.
The focused Linux tests also inject 10,000 producer failures with changing
topics, IDs and error causes: queued events must be discarded, producer
admission must have a deadline, and failures must produce an initial
ERROR plus a repeat summary rather than per-event log output.

## TC-56 — Graceful TCP shutdown

* Runner: `./run-testcases.sh --log-dir tmp/logs 56`
* Isolated Kafka broker and Linux binaries; no exposed host ports or UDP
  calibration. Does not support `-pause`.

Concurrent upstream/downstream SIGTERM must drain all four already-fetched
source records and commit offset 4. This is tested with legacy socket-write
delivery and ACK-every-20 delivery, including a partial ACK batch.

An unavailable peer with a 200 ms drain budget must report incomplete shutdown
and leave unsent source offsets uncommitted. A paused Kafka broker checks that
downstream reports incomplete delivery without extending its 200 ms budget.
Focused Go tests also cover blocked writes, pacing cancellation and failed
application ACKs during shutdown.

## TC-57 — Kafka-confirmed TCP acknowledgements

* Runner: `./run-testcases.sh --log-dir tmp/logs 57`
* No UDP calibration, exposed host ports or LogGenerator dependency.
* Does not support `-pause`; the runner controls only its own isolated broker.

Compiles Linux upstream/downstream binaries and a Go integration-test binary.
A dedicated Kafka broker exercises source Kafka -> upstream -> TCP ->
downstream -> destination Kafka, verifying payloads, source identities and
actual committed source offsets.

The batch sweep tests sizes **1, 16, 32, 64 and 128**, sending 257 events to
include partial batches. A forwarding proxy measures production ACK p50/p95/max
latency and peak outstanding event identities, bounded at 256. Every source
offset must be committed only after receiving its Kafka-confirmed ACK. These
small local runs are calibration smoke evidence, not capacity recommendations.

Failure scenarios use ACK-every-20 and verify no source offset advancement:

* A one-replica destination requiring `min.insync.replicas=2` rejects
  `acks=all` production.
* The broker is paused after source records have been fetched, while the TCP
  connection remains usable; queued/unconfirmed events must not be acknowledged.
* A downstream with application ACKs disabled rejects an ACK-requesting
  upstream without a socket-write fallback.
* A proxy forwards negotiation but discards production ACKs. Kafka persistence
  alone cannot advance source offsets. Upstream is killed abruptly; restarting
  with the return
  channel restored must replay all 20 events and commit offset 20 only after
  ACKs; destination offsets must prove the additional replay.
* A downstream crash after negotiation but before production leaves source
  offsets uncommitted; restarting both endpoints must deliver all 20 events.

An additional mid-transfer crash case sends 257 events with `tcpAckMode=20`.
A proxy allows exactly 37 events into downstream Kafka, then holds the rest.
Downstream is killed abruptly; source commits must not exceed those 37 events.
Only downstream is restarted, while the same upstream process stays running
and reconnects automatically. The destination must contain every one of the
257 event identities and the source must commit offset 257. Duplicate
destination records are permitted; missing events are not.

Mode `0` retains legacy socket-write delivery; mode `1` confirms each event.
Mode `1` and mode `128` are also tested with a negotiated one-event window.
An ACK-enabled downstream also accepts a legacy upstream. The test intentionally
uses one broker for functional checks, not replicated-durability certification.

## TC-58 — Source-separated TCP ACL and outage recovery

* Runner: `./run-testcase.sh 58`
* Separate source and target Kafka brokers; the target enables Kafka's real
  `StandardAuthorizer`. No exposed host ports or UDP calibration.
* Positive `tcpAckMode=20`; duplicate raw records are allowed, missing events
  or commits beyond Kafka-confirmed events are failures.

After both applications start, deny raw-topic CREATE at both cluster and topic
scope. The first tagged event must not create its raw topic or commit its source
offset. Restore permission and verify automatic topic creation and replay.
Next deny WRITE, then restore it and verify the source committed prefix advances
only after delivery.

Grow the source from one partition to four while raw-topic ALTER is denied.
The upstream uses `topicPattern` and its ten-second metadata refresh to discover
the added source partitions without restarting.
Events from source partition 3 must neither expand the raw topic nor commit that
partition. Restoring ALTER must expand raw partitions from 1 to 4 and recover
the exact identities/payloads.

Finally pause only target Kafka, keeping source Kafka available. Observe new
events crossing TCP while their source offsets remain uncommitted, then SIGKILL
downstream. Resume target Kafka and restart only downstream: the original
upstream must recover all 27 unique tagged events across partitions 0 and 3,
with final source commits 24 and 3 respectively.

This is isolated functional ACL/outage coverage, not a site soak, warm-standby,
source-ID collision, deployment migration or replicated-durability certification.

## TC-59 — Legacy versus Kafka-confirmed TCP throughput

* Runner: `./run-testcase.sh 59`; reuses TC-52 with separate source/target
  brokers, ten partitions and 400–1600-byte payloads.
* Runs legacy mode `0` (`acks=1`) and a positive mode (`acks=all`) sequentially.
  Default measurement/warmup: 300/20 seconds per profile; shorten with
  `TC52_DURATION` / `TC52_WARMUP` for fixture validation only.
* No UDP preflight or `-pause`; both profiles require exact delivery,
  validated payloads, zero missing events and healthy applications.

The terminal table and retained `ack-comparison.csv` show ACK mode, Kafka
acks, poll/buffer sizes, ACK window, delivered EPS, MiB/s, mean/p99 latency,
total delivered records and missing events. EPS covers the measurement
interval; delivered totals also include warmup/drain.

In a calibrated or loaded batch, the legacy profile uses the ordinary
effective defaults and the confirmed profile uses its separately selected
positive settings. Existing testcases are not switched to confirmed delivery.
Standalone defaults are positive mode 128/window 256 and the same poll/buffer
as legacy. Overrides: `TC59_ACK_KAFKA_POLL_SIZE`, `TC59_ACK_BATCH_SIZE`,
`TC59_ACK_MODE`, `TC59_ACK_MAX_IN_FLIGHT`.

```sh
./run-testcases.sh --save-calibration ./tmp/calibration.json 59
./run-testcases.sh --load-calibration ./tmp/calibration.json 59
TC52_DURATION=30 TC52_WARMUP=3 ./run-testcase.sh 59
```

Saving with only TC-59 selected still calibrates UDP for reuse by other
testcases. TC-59 itself does not use UDP pacing.
After a successful batch, its TCP table is repeated after `chain OK`, alongside
TC-54's unpaced/fixed/calibrated UDP table and TC-60's fixed and calibrated
authenticated UDP benchmark rows when those testcases also ran and passed.
TC-65 adds calibrated experimental hybrid UDP rows, and TC-66 adds a separate
hybrid TLS/ML-DSA TCP table. If TC-54 did not pass, the available UDP results
are printed in their own table.
The repeated results are appended to `overview.log` as well.

For an ACK-mode-only comparison, match confirmed poll/buffer overrides to
`TC52_KAFKA_POLL_SIZE` / `TC52_BATCH_SIZE`. Otherwise the table compares tuned
profiles, not ACK mode in isolation. A single-broker workload does not certify
replicated durability or production capacity.

## TC-60 — Authenticated UDP sender authentication

* Runner: `./run-testcase.sh 60`; one Kafka broker for authentication checks,
  no exposed host ports or `-pause`. Upstream, downstream, resend and
  `airgap-cert-subject` run as real processes over loopback UDP inside the test
  container; see [UDP sender authentication](../../docs/UDP-Sender-Authentication.md).
* Certificates are P-256 with `keyUsage=digitalSignature,keyAgreement` and
  unencrypted PKCS#8 keys, generated by OpenSSL 3 in the container. DNs in the
  properties files are the unchanged `airgap-cert-subject` output, including an
  escaped comma (`O=TC60\, Inc.`).

Checks:

1. Downstream with `udpAuthEnabled=true` but no identity or trust settings
   exits at startup and names the missing settings.
2. Pin mode, with the sender DN in `udpAuthSenderAllowlistFile`:
   * A trusted upstream delivers 20 events after its two-second preannouncement,
     and downstream logs its STATUS as `unauthenticated category=startup`.
   * A legacy upstream is rejected (`Rejected non-authenticated datagram`).
   * An upstream presenting the trusted DN with a different key is rejected
     (`rejected key exchange`).
   * None of the legacy or rejected events reach Kafka, while later trusted
     events do.
   * Resend with the trusted identity redelivers offsets 0–2.
3. CA mode: an upstream certificate issued by the trusted CA delivers 10 events;
   a self-signed upstream is rejected and none of its events reach Kafka.

Run against binaries built without authenticated UDP, all three tests fail.
This replaces the earlier standalone `test-udp-auth-fail-closed.sh` placeholder.
TC-60 does not cover certificate rotation, expiry, imports, CRLs or packet loss;
the `src/udpauth` unit tests cover those.

The test also runs two `airgap-load stress` profiles through real authenticated
UDP upstream/downstream pairs, each with a 20-second warmup and **60 measured
seconds**:

* **Fixed:** 12,000 datagrams/s, 14,000,000 bytes/s, burst 32, poll size 4,
  downstream batch size 32 and 10 workers.
* **Calibrated:** the batch's UDP pacing, worker count and effective Kafka
  poll/batch settings. Standalone runs perform the shared UDP calibration
  first if no pacing recommendation was supplied.

Both use the authenticated mode's built-in HPKE/AES-GCM encryption (not legacy
UDP encryption), fresh source/destination topics and consumer groups, and a
20 ms downstream process pause during measurement. This is a separate
process-level stall from TC-54's Docker container pause. Both require complete
delivery and zero socket drops, then emit separately labelled EPS, p99 latency,
missing-record and socket-drop rows for the final and overview tables.

The shared calibration still measures plaintext UDP; the calibrated profile
tests its recommendation with authentication/encryption enabled, rather than
performing a separate authenticated rate search. A recommendation that loses
records fails the test instead of silently falling back to fixed settings.
Neither longer measurements nor zero loss guarantee production latency.
`TC60_BENCH_DURATION` can override the measured interval for fixture validation.
Settings and per-second samples are logged, and each profile's JSON summary is
retained in the printed `tc60-results.*` directory.

## TC-61 — airgap-configure output runs the components

* Runner: `./run-testcase.sh 61`; one Kafka broker, no exposed host ports,
  no UDP calibration or `-pause`. `airgap-configure`, upstream and downstream
  run as real Linux processes inside the test container; see
  [airgap-configure](../../docs/UDP-Sender-Authentication.md).
* The test answers prompts by id (`upstream.topic`, `shared.targetPort`, ...)
  and presses Enter for every other prompt, so it does not depend on prompt
  order.

Checks:

1. A configuration directory that does not exist is rejected before any
   prompt, and is not created.
2. Generation 1: every answered id is prompted, all nine files
   (`upstream`, `resend`, `downstream`, `create` as `.properties` and `.env`,
   plus `dedup-1.env`) are written with mode 0600, and the shared target port
   reaches both upstream and downstream. The dedup `RAW_TOPICS` compatibility
   check requires the downstream output topic.
3. Generation 2: a second run announces generation 2, offers every
   generation-1 answer as its default, and Enter-only answers produce files
   whose active values equal generation 1.
4. Generation 3 with `--minimal`: every file has fewer active settings than
   generation 2 and only values equal to generation 2, a default such as
   upstream `logLevel` is omitted, and a following normal run still offers
   every generation-1 answer.
5. Downstream started with an empty properties file and only the variables
   from `downstream-3.env`, and upstream started from the minimal
   `upstream-3.properties`, deliver 20 Kafka events over loopback UDP through
   the generated topic translation.

Dedup is not started; its env file is checked for generation and mode only.

## TC-62 — Combined Kafka/UDP calibration

* Runner: `./run-testcase.sh 62`; one Kafka broker, no exposed host ports,
  no UDP calibration or `-pause`. `upstream --calibrate` and the
  `downstream --calibrate` helper run as real Linux processes inside the test
  container with short calibration options (two poll and batch sizes, two UDP
  rates, workers 1 and 2); see
  [Calibration](../../docs/UDP-Sender-Authentication.md#calibration-options).
* Installation files are UDP files as `airgap-configure` writes them, with the
  TCP TLS settings preserved in `# airgap-configure:` comments, a source topic
  with three partitions, and a destination topic with two.

Checks:

1. Combined calibration: the legacy TCP, confirmed TCP, and UDP stages run in
   that order, followed by the end-to-end check; each profile succeeds with
   values drawn from the configured candidates; the UDP overhead warning is
   logged; the helper exits 0 when calibration finishes; the result is an
   owner-only version-2 file with no partial file left; and the installation
   files are unchanged.
2. TCP TLS without fallback: with a certificate upstream does not trust, both
   TCP profiles fail with a certificate reason, UDP is skipped, a partial
   result is written, and calibration does not fall back to plaintext.
3. Conflicting options: different `udp.rates` on the two sides stop both
   upstream and the helper with an error naming the option.
4. Missing helper: with no helper listening, upstream gives up after the
   connect timeout, every profile fails naming the helper address, and only
   `calibration.partial.json` is written.
5. Invalid arguments: removed UDP-only flags (`--rates`), unknown option
   fields, and `--output` on the helper are rejected.

Additional local Go tests (`go test ./src/downstream -run TestCalibrationHelperPortPreflight`)
cover REQ-62.02 startup port checks without Kafka:

1. A TCP or UDP socket occupying the configured data port causes the helper
   to return an error naming the transport and address before it waits for a
   client. Effective environment overrides are honored.
2. An occupied control port, including a control port matching the TCP data
   port, fails with a clear error; failed checks release the control listener.
3. Free ports allow the helper to listen, and the temporary data-port probes
   are released before it waits for a client.
4. The downstream command exits nonzero and prints the conflicting TCP data
   address and bind error instead of waiting for upstream.

`go test ./src/downstream -run TestCalibrationTrialRepeatedWarnings` verifies
that the plaintext TCP and missing-memory-limit warnings appear once across
trials, including TCP shutdown, while other warnings and errors remain visible.

## TC-64 — UDP encryption without sender certificates

* Covers: REQ-64.
* Status: **Implemented**. TC-6 remains retired; its legacy protocol must not
  be restored.
* Run `bash tests/env/run-testcase.sh 64` for certificate and raw-key delivery
  and resend through real upstream, downstream, Kafka and resend processes.
  Run `go test -race ./src/udpauth ./src/configure ./src/internal/udpauthrt`
  for protocol, key lifecycle and configuration checks. The existing TC-60
  pinned- and CA-sender process tests cover authenticated-mode regressions.

Checks:

1. Provision a P-256 recipient certificate and matching private key, then run
   upstream, resend and downstream with encryption-only explicitly enabled.
   Verify delivery, retransmission, fragmentation and opaque UDP payloads.
2. Repeat with a pinned raw P-256 public key and matching private key; reject
   missing, malformed, incompatible and mismatched keys without plaintext
   fallback. Confirm private material is never copied upstream.
3. Verify wrong recipient keys, altered ciphertext and malformed key exchanges
   are rejected. An authenticated-only receiver must reject encryption-only
   exchanges, and encryption-only mode must not claim sender authentication.
4. Verify overlapping pre-issued certificates switch only after their
   `notBefore`, and that one active raw key is rotated using the documented
   coordinated manual procedure.
5. Confirm startup warnings describe unauthenticated senders and replay, and
   existing plaintext and authenticated UDP regression tests still pass.

Post-quantum/hybrid tests are covered separately by TC-65.

## TC-65 — Experimental hybrid UDP

* Covers the experimental UDP profile under draft REQ-65; this does not meet
  the production approval or replay-prevention requirements.
* Run `bash tests/env/run-testcase.sh 65` or
  `bash tests/env/tc65-udp-hybrid-test.sh`.
* The isolated Docker test runs upstream, downstream, Kafka and resend with
  both encryption-only and ML-DSA-65 authenticated modes. It checks initial
  delivery and resend delivery.
* Each mode also runs a calibrated throughput profile using the same plaintext
  UDP calibration, load generator, 20-second warmup, 60-second measurement,
  20 ms downstream process stall and zero-loss/socket-drop gates as TC-60.
  The recommendation is not calibrated specifically for hybrid encryption;
  a lossy profile fails rather than falling back. `TC60_BENCH_DURATION` may
  shorten the measured interval for fixture validation. Result summaries and
  standalone calibration logs are retained in the printed `tc65-results.*`
  directory.
* This is not an independent interoperability or security review.
* Run `go test -race ./src/udpauth ./src/configure ./src/cmd/airgap-udp-hybrid-keygen ./src/internal/udpauthrt`
  for protocol, provisioning, configuration and lifecycle tests.

## TC-66 — Hybrid TLS and ML-DSA mutual authentication throughput

* Covers the hybrid TCP TLS profile under draft REQ-65.
* Run `bash tests/env/run-testcase.sh 66` or
  `bash tests/env/tc66-pq-tls-throughput-test.sh`.
* Uses TC-59's legacy and confirmed ACK workload and settings, including
  its calibrated Kafka/ACK profile when supplied by a batch. Both endpoints
  require X25519MLKEM768 key exchange and ML-DSA peer leaf certificates;
  short-lived ML-DSA-65 CA and client/server certificates are generated for
  the test. This measures upstream-to-downstream mutual TLS, not Kafka TLS
  or Java interoperability.
* Default warmup and measurement are 20 and 300 seconds per profile;
  `TC52_WARMUP` and `TC52_DURATION` may shorten these for fixture validation.
  The comparison and per-profile summaries are retained in `tc66.*`.
  Successful batch runs repeat the table after `chain OK`.

## TC-67 — Hybrid Kafka TLS end-to-end

* Covers Kafka hybrid key exchange under draft REQ-65.
* Run `bash tests/env/run-testcase.sh 67` or
  `bash tests/env/tc67-pq-kafka-test.sh`. Requires Docker, Go, Maven, OpenSSL,
  keytool, and an image of JDK 27 with SunJSSE X25519MLKEM768 support. The
  default image is `eclipse-temurin:27-jdk`; `TC67_JDK_IMAGE` overrides it.
* The isolated test builds current upstream, downstream and dedup artifacts
  and runs them against a Kafka broker using JDK 27. Its sole advertised client
  listener uses TLS 1.3 and is restricted to X25519MLKEM768. The test verifies
  a hybrid handshake and rejects a classical-only handshake. Both Go clients
  and Java dedup explicitly require hybrid key exchange.
* Five records travel from the source topic through upstream, downstream and
  dedup. A duplicate is inserted into the raw topic before a sentinel record;
  the clean topic must contain each event exactly once.
* This tests one local single-broker configuration, not deployed broker or
  CA interoperability. Kafka certificate authentication is classical RSA;
  this test does not enable Java's ML-DSA peer requirement. The broker controller
  listener and upstream-to-downstream TCP link are plaintext inside the
  isolated test network, so this is not a fully post-quantum deployment.

## TC-68 — Hybrid Kafka and TCP TLS with ML-DSA end-to-end

* Run `bash tests/env/run-testcase.sh 68` or
  `bash tests/env/tc68-pq-e2e-test.sh`. Requires Docker, Go, Maven, OpenSSL,
  keytool and the JDK 27 Docker image used by TC-67.
* The Kafka broker uses BCJSSE, requires hybrid TLS and client certificates,
  and presents an ML-DSA-65 leaf. Upstream, downstream and Java dedup require
  hybrid exchange and ML-DSA broker authentication. Java also presents an
  ML-DSA client certificate. The test checks the negotiated group and broker
  leaf, and rejects classical-only key exchange and an absent client certificate.
* The upstream-to-downstream TCP connection separately requires hybrid TLS
  and ML-DSA mutual authentication. The test verifies delivery through Kafka,
  both air-gap components and dedup, including duplicate removal.
* The test uses an ephemeral classical CA and a plaintext controller listener;
  it does not demonstrate a fully post-quantum trust chain, UDP protection,
  external CA or deployed broker compatibility, or independent security review.
