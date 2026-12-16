# Air-gap integration test environment

This directory contains the Docker Compose environment and runners for
end-to-end tests of air-gap services. It can exercise the path from Kafka
through upstream, UDP or TCP, and downstream to Kafka, with optional dedup,
create, and resend services. Some cases use isolated Compose projects or
require multiple Linux hosts.

Use the [testcase catalogue](../docs/TESTCASES.md) for each case's scope,
requirements, setup, procedure, assertions, and expected result. This README
covers the shared environment, prerequisites, and ways to run and maintain it.
The package-install smoke tests are separate; see the
[package-test guide](../README.md).
The repository-root Compose project is a separate RPM-installed demo.
TC-53 is a standalone receiver regression: it sends framed UDP datagrams
directly to downstream and verifies every record through its isolated Kafka
topic. See the [testcase catalogue](../docs/TESTCASES.md) for settings,
scope limitations, and retained diagnostics.

## Environment overview

| Component | How it is selected or updated |
| --- | --- |
| Common OS baseline | Set `AIRGAP_BASE_IMAGE` in `.env`; applies to upstream, downstream and the systemd fixture. |
| Role-specific OS | Override `UPSTREAM_BASE_IMAGE`, `DOWNSTREAM_BASE_IMAGE` or `SYSTEMD_BASE_IMAGE` independently. |
| Kafka | Set `KAFKA_IMAGE` in `.env`, then pull or recreate the Kafka services. |
| Dedup JVM | Set `DEDUP_IMAGE` in `.env`, then pull or recreate the dedup service. |
| LogGenerator JVM | Set `LG_IMAGE`; defaults to `DEDUP_IMAGE`. |
| Elasticsearch / Kibana | Set `ELASTIC_STACK_VERSION` for both, or `ELASTICSEARCH_IMAGE` / `KIBANA_IMAGE` individually. |
| Integrity verifier | Set `INTEGRITY_BASE_IMAGE` (Python base); dependencies remain pinned by its requirements file. |
| Other test helpers | Set `TC7_GO_IMAGE`, `TC8_SETTLE_IMAGE`, `BUSYBOX_IMAGE` or `MAVEN_IMAGE`. |
| Air-gap binaries | Build on the host; containers use the mounted build directory. |
| Air-gap configuration | Edit files under `../../config` or select a case with the runner. |

The service image is deliberately minimal. Air-gap binaries and the dedup JAR
are mounted from the host rather than baked into it.

Image defaults live in [lib/docker-images.sh](lib/docker-images.sh).
All numbered runners load them, including standalone scripts and Docker-run
helpers. Image settings in the shared, shell-compatible `.env` override those
defaults; exported environment settings take precedence over `.env`. Separate
upstream/downstream image tags prevent one role's build from silently replacing
the other role's OS. These project-local images are built, not pulled from a
registry. A common OS override still needs to provide the tools
required by each fixture (in particular `dnf` and systemd for TC-8).

For example, from the repository root:

```bash
AIRGAP_BASE_IMAGE=docker.io/library/rockylinux:9 \
KAFKA_IMAGE=docker.io/confluentinc/confluent-local:7.6.1 \
  bash tests/env/run-testcases.sh 26,30
```

Changing an image does not adapt broker settings or certify compatibility
with a new major Kafka release; rerun the relevant regressions after changes.

### Testcase project names and isolation

Numbered tests use `airgap-tcNN-<unique-run-id>` Compose projects, for example
`airgap-tc08-a12b34c56d78`. Container and network names use that project rather
than fixed `airgap-testenv` names. Nested TC-8 systemd and TC-9 restart fixtures
add a descriptive suffix to their parent project's name. Docker-run helpers
carry the same project label. Runners print their project name, and paused
stacks print inspection/teardown instructions using it.

Before calibration or testcase execution, `run-testcases.sh` stops and removes
**all containers whose names start with `airgap-tc`**, including retained stacks
from other runs. Volumes and images are preserved; cleanup failure aborts the
batch. Help, invalid selections and skip-only batches do not perform cleanup.
Do not run batches concurrently with other numbered testcases.
After each testcase, teardown targets only the current case's project.
Export the printed `COMPOSE_PROJECT_NAME` when inspecting or explicitly
reusing a retained stack; leave it unset for a fresh independent run.
Project-scoped names do not remove other concurrency constraints: TC-16 uses
fixed host-network ports, TC-46's published broker port is configurable, and
some tests still share host evidence/build/certificate paths.

TC-16 saves each side's project name in `TC16_RESULTS_DIR` (`us.project` and
`ds.project`) so `verify`, `stop-us` and `reset-*` address the original stacks
across invocations. Use a separate results directory for independent runs.
The unnumbered package and chaos suites retain descriptive suite names;
they also accept `COMPOSE_PROJECT_NAME` and image overrides in their Compose
files.

## Two-machine calibration environment

Use `start-upstream.sh` and `start-downstream.sh` on separate machines when
you want disposable test Kafka brokers rather than the staging installation's
brokers. These scripts build **the current local source**, including uncommitted
changes, for the Docker engine's Linux architecture. They start one Kafka broker
and an idle tools container per machine. They do **not** automatically run the
upstream/downstream application: run the wizard and then calibration explicitly,
just as on staging.

Requirements: Go matching `go.mod`, a working Docker engine, Docker Compose v2,
and room for the broker data. Remote Docker engines are not supported: bind
mounts must refer to the same filesystem as the launcher. Docker Desktop on
macOS and Docker Engine on Linux are supported. These stacks use
`airgap-stage-*` project names, so the numbered batch runner's `airgap-tc*`
cleanup does not remove them.

### Start each machine

From the repository root, on the upstream machine:

```bash
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream \
  --data-dir /large-disk/airgap-upstream-kafka
```

On the downstream machine:

```bash
bash tests/env/start-downstream.sh --work-dir /data/airgap-downstream \
  --data-dir /large-disk/airgap-downstream-kafka
```

Use directories writable by the current user, or prepare those directories
before running. `--data-dir` must be a dedicated Kafka directory: a small init
container sets **that directory's** ownership to Kafka's UID/GID `1000:1000`.
It does not recursively change existing files. The tools container runs as
the invoking user's UID/GID so generated configuration and results remain
editable on the host. On SELinux hosts, the mounts use `:z`.

Defaults, when options are omitted:

| Setting | Default |
| --- | --- |
| Work directory | `tests/env/tmp/calibration-upstream` or `calibration-downstream` |
| Broker data directory | `WORK_DIR/kafka-data` |
| Host bind address | `0.0.0.0` (`--bind-address` overrides it) |
| Transport ports | TCP **and** UDP 1234 (`--port` changes both) |
| Calibration control | TCP 1236 (`--control-port` changes it) |
| Kafka bootstrap inside either tools container | `kafka:9092`, plaintext |
| Provisioned topics in each broker | `transfer` and `airgap-internal`, 10 partitions each |

Kafka and its controller are **not published** to the host/network. Both
`kafka:9092` names refer to their respective local Docker stack; do not use
the other machine's staging Kafka hostname or TLS client settings.
Published ports only forward traffic: the application/helper must be running
inside the tools container before the ports serve requests.

Restrict TCP 1236 and TCP/UDP 1234 to the peer machine in the host firewall
and any network firewall/security group. The scripts do not change firewall
rules. For example, with firewalld, select the receiving interface's actual
zone and add peer-restricted rules for those three protocol/port combinations.
Do not expose unauthenticated calibration control to an untrusted network.

### Generate configuration

The scripts create starter upstream/downstream properties only if that component
has no generated properties/env files yet. They never overwrite your generated
configuration. On either machine, run the wizard (upstream example):

```bash
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream \
  exec airgap-configure /airgap/work/config
```

Use these values:

* Source: `kafka`; topic: `transfer`; transport: `udp`.
* Kafka bootstrap for both sides: `kafka:9092`; leave Kafka TLS files empty.
* Upstream destination: the **downstream host's reachable IP/DNS**, not
  `localhost`, `kafka`, or a Docker-only container name.
* Downstream bind address: **`0.0.0.0`**, not its host's external IP. That IP
  is not assigned to the bridge-network container.
* Network interface: **`eth0`** inside both containers, not the host NIC.
* Shared target port: `1234`, or the downstream launcher's `--port`.
* Keep topic translations empty for this simple `transfer`-to-`transfer` test.
* Leave UDP authentication off for the calibration baseline. The existing
  calibration does not measure authenticated/encrypted UDP overhead.

The wizard writes a new generation (for example `upstream-2.properties`).
Use the generation it actually prints, not necessarily `2`.
Its native checks run inside the container with the freshly built binaries.
For certificates/files used later, put them under `WORK_DIR/work/certs` and
use `/airgap/work/certs/...` paths in configuration.

Copy the generated `WORK_DIR/work/config/` contents to the other machine's
`WORK_DIR/work/config/`. Both containers use `/airgap/work`, so the same
properties paths work on either machine. Alternatively run the wizard on
both and ensure topic names, destination address and transport port agree.

### Run calibration

Place the same optional JSON options file at `WORK_DIR/work/options.json`
on each machine. For a smaller initial run:

```json
{
  "topics": ["transfer"],
  "kafka": {
    "pollSizes": [32, 128],
    "batchSizes": [128, 512],
    "ackModes": [32],
    "ackWindows": [256, 512],
    "repetitions": 1,
    "durationSeconds": 5
  },
  "udp": {"rates": [12000, 24000], "workerCounts": [2, 10]}
}
```

Start downstream first, leaving its terminal open:

```bash
bash tests/env/start-downstream.sh --work-dir /data/airgap-downstream exec \
  downstream --calibrate /airgap/work/config/downstream-2.properties \
  --options=/airgap/work/options.json
```

Then upstream, in its own terminal:

```bash
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream exec \
  upstream --calibrate /airgap/work/config/upstream-2.properties \
  --options=/airgap/work/options.json \
  --output=/airgap/work/results/calibration.json
```

The result persists at `/data/airgap-upstream/work/results/calibration.json`;
an incomplete run writes `calibration.partial.json` instead. Rerun the wizard
and provide `/airgap/work/results/calibration.json` when it asks for calibration
results. Copy the file to the other host too if running the wizard there.
These are container/network-path measurements, not certification of a
production diode or differently sized staging host.

To retry a failed calibration, restart the downstream helper and rerun the same
upstream command with the same output path. Upstream automatically loads
`calibration.partial.json`, reuses successful profiles for the selected topics,
and retries failed or skipped profiles. Each successful stage is checkpointed;
a failed UDP sweep does not require repeating successful TCP sweeps. Keep the
partial file when changing UDP options to investigate loss. Move it aside to
force a fresh run after changing the installation or Kafka calibration options.
Malformed checkpoints stop startup without being overwritten.

If changing the control port, set `control.port` in the options file on both
sides to match downstream's `--control-port`. If changing the transport port,
set `targetPort` in **both properties files** to downstream's `--port`.
No Docker socket or repository tree is mounted into the tools container.

### Storage, inspection and stopping

The broker defaults to **1 GiB per partition**, **one-hour retention**, 16 MiB
segments and a ten-second retention check. With the two supplied ten-partition
topics, budget roughly 20 GiB plus active segments, metadata and deletion
headroom; **at least 30 GiB free per machine is recommended**. Retention is
asynchronous, **not a hard disk quota**. More topics/partitions, overrides, and
Docker image/container storage need more space. The launcher warns when the
data filesystem has less than 30 GiB free; on Docker Desktop also monitor
the VM disk's free space.

This short retention is for disposable synthetic data only. It can remove
records needed by long or stalled runs; do not use these brokers for production.
Calibration still injects records and advances group offsets. Existing data
and topic-specific retention overrides are preserved across restarts.

Use the same `--work-dir` for every subsequent command; saved settings retain
the original data directory, ports and images:

```bash
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream status
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream logs
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream kafka \
  kafka-topics --bootstrap-server kafka:9092 --list
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream exec /bin/bash
bash tests/env/start-upstream.sh --work-dir /data/airgap-upstream stop
```

Substitute `start-downstream.sh` and its work directory on the downstream host.
`stop` removes only that stack's containers/network, **not Kafka data or work
files**. No reset/delete command is provided. To rebuild with newer source,
stop, then repeat the original start command, including any custom data/bind/port
options. Starting over a running tools container is refused to protect active
calibration sessions. Image overrides use the usual `KAFKA_IMAGE`,
`UPSTREAM_BASE_IMAGE`, `DOWNSTREAM_BASE_IMAGE`, and `AIRGAP_BASE_IMAGE` settings.

## Platform and host requirements

Docker Compose v2 is the reference runtime. The Compose files support Docker
Desktop on macOS and Docker Engine/Compose on Rocky Linux 9. Podman may work
where its Compose provider supports the features used by the environment, but
not every case is portable to every runtime, host, or architecture. Cases with
systemd, cgroup, diode/network, or native Linux host-network requirements have
additional prerequisites described in the [catalogue](../docs/TESTCASES.md).

On SELinux hosts, repository and testcase mounts use shared `z` labeling because
multiple containers mount the same files. Do not change this to private `Z`
labeling, disable SELinux, or recursively change repository ownership. Use a
dedicated checkout and testcase work directories: the mount option relabels
source paths. Docker Desktop accepts the same mount options without SELinux.

Provision Docker Engine and non-root user access as part of machine setup.
Test wrappers require access to the already-running engine; they do not start
or stop the system daemon with sudo. Leave Docker running after tests; runners
remove their test containers, not the shared engine.

The Kafka certificates generated for this environment are disposable test
credentials. Do not use production credentials. Generated broker keystores,
truststores, and password files are readable by the broker's container user
(and other local users); the test CA private key is not made world-readable.

## Portability and regression checks

Validate Compose models and portability invariants without starting containers:

```bash
python3 -m unittest discover -s tests/env -p 'test_compose_portability.py'
bash tests/env/test-docker-settings.sh
```

Run from the repository root. This requires the Docker Compose CLI but does
not pull images or start containers. These checks cover all Compose models,
testcase-scoped names/networks, role-specific image overrides and shared
`.env`/environment precedence. Run verifier and host-owned fixture
regressions without a container engine:

```bash
bash tests/env/test-verifier-regressions.sh
```

When retrying a failed main-stack run after changing images or Compose files,
remove the old stack and its volumes first. From this directory:

```bash
docker compose --profile '*' down -v --remove-orphans
./run-testcases.sh --log-dir ../../tmp/logs 1 -- -- --build --force-recreate
```

The two `--` separators forward Compose options through both runners. The
second command starts with testcase 1; retry other cases by number as needed.
The runner prints the startup-log path before `compose up -d`; tail that file
if startup stalls. `LG_MAX_WAIT` bounds producer monitoring, not image pulls
or Compose startup.

### Standalone Compose testcases

Some isolated cases share a Kafka-transfer base Compose file and add a small
case-specific override. For example:

```bash
TC_WORK=/tmp/tc34 docker compose \
  -f docker-compose.kafka-transfer.yml \
  -f docker-compose.tc34.yml \
  config
```

Keep the base file first because relative paths and merge behavior are
resolved from that model. Validate merged models with `docker compose ...
config` when changing either file. The testcase catalogue describes which
cases use standalone projects and their case-specific requirements.

## CI batch runs and machine-readable results

Calibration files written by `--save-calibration` include a `meta` object with
UTC creation time (`UTC`, ending in `Z`), separate `upstream` and `downstream`
machine objects captured from the Kafka preflight containers, and `generator`.
Each machine includes processor model, logical `cores`, readable `RAM` in GiB,
numeric `ramBytes`, hostname, OS, and architecture when available. RAM is the
OS-visible total, not a container's memory quota; CPU counts are logical, not
physical cores. A separate `runner` object describes the launching machine.
Its IP is resolved from the runner's hostname,
preferring a non-loopback IPv4 address, then IPv6; unavailable information
produces a warning and is omitted. This describes the machine running the
batch, not the endpoint containers. Missing endpoint details are never filled
with runner hardware. Older files without metadata or with flat string
metadata remain supported, and metadata does not change imported tuning.

Use `run-testcases.sh` for one case, a comma-separated selection, ranges, or
all available cases. It continues after testcase failures:

```bash
# Run one case and produce JSON.
./tests/env/run-testcases.sh --json artifacts/results.json 39

# Run a selection, producing both report formats and retaining complete logs.
./tests/env/run-testcases.sh \
  --json artifacts/results.json --junit artifacts/junit.xml \
  --log-dir artifacts/logs '1-15,17-'

# Include TC-16's staged benchmark (automatically resets only TC-16 data).
./tests/env/run-testcases.sh --junit artifacts/junit.xml '1-'

# Quicker end-to-end pass; reuse saved calibration to avoid preflight runs.
./tests/env/run-testcases.sh --fast --load-calibration calibration.json
```

`--fast` runs just TC-3 (normal Kafka-to-UDP-to-Kafka delivery) and TC-9
(delivery and deduplication). With an explicit selection it runs only those
two cases within the selection; other selected cases are reported as skipped,
even when named individually. Fast mode is a smoke test, not a replacement
for the full suite: it does not cover encryption, TLS, resend, performance,
or most failure scenarios. Run without `--fast` for broader coverage.

Fast mode does not shorten or bypass Kafka/UDP calibration for runnable cases.
Use `--load-calibration` with a previously saved file to skip calibration; an
explicit `--save-calibration` still runs calibration even if every selected
testcase is skipped.

Paths for `--json`, `--junit`, and `--log-dir` are relative to the caller's
working directory. Either report format, both, or neither can be selected.
Reports require Python 3.8+ (standard library only). Without `--log-dir`,
per-case batch logs are temporary; individual runners may retain additional
failure artifacts. Use a fresh output directory per CI job. Reports are
written at the end of a completed batch, including batches with failed cases;
an interrupted run or setup error is not guaranteed to produce reports.

The batch UDP preflight calibrates pacing once with 10 workers, then tests
2 and 20 workers at the same calibrated pacing settings. The initial
confirmation trial is reused for the 10-worker comparison.
It selects the highest measured loss-free rate, prints
the chosen worker count and applies it to downstream test containers. Set
`CALIBRATION_WORKERS` to another increasing comma-separated list if needed.
Candidates that lose records are excluded; operational failures or no
loss-free candidate abort the preflight. Rates at the same cap may differ
because of measurement noise and do not establish maximum capacity. Results
are synthetic, host-specific measurements, not a production capacity guarantee.

The final chain summary shows each selected testcase with its result, duration,
and paths declared in its `TC_OVERVIEW_PATHS` manifest. Additional paths for
the same testcase appear on indented lines. Generic source/target and
partial-path rows appear when selected tests exercise those paths; tests
without a representative data flow appear under component and configuration checks.
TC-52 is mapped only to its selected `TC52_PROTOCOLS` (TLS uses TCP).
A row shows the whole-test outcome, not an independent path verdict: tests
may stop during setup, exercise multiple paths, intentionally filter or lose
records, or verify recovery rather than ordinary delivery. On a color terminal,
passed paths are green, skipped paths are white, and testcase labels are white.
A failed path is red if the failure's location is unknown. For TC-3 only, a red `UDP -X` and red
`FAIL` on an otherwise white path indicate that upstream reported sending
events before a later downstream statistics sample reported no UDP datagrams.
This is an observed gap, not proof of its cause. Missing or inconclusive
evidence leaves the failure unlocalized. Resend currently supports UDP only.
Statuses and case IDs appear in both color and plain-text output. Color is
also emitted through pipes such as `tee`; set `NO_COLOR=1` for plain output.
`TERM=dumb` defaults to plain text unless `FORCE_COLOR=1` is set. `NO_COLOR`
disables color even when forced. The retained overview is always plain text.

With `--log-dir`, `overview.log` in that directory is updated immediately with
the selected worker count, testcase `RUNNING`/`SKIP` headings with short captions
from each manifest's `TC_TITLE`, and the same per-testcase
path results as they finish, including runtimes, skip reasons and failed-case
log names. The final chain summary and batch totals are also appended. It is
plain text and overwritten when a new batch starts, just like the per-case logs.
Follow a running batch:

```bash
tail -f artifacts/logs/overview.log
```

An interrupted run may end with a `RUNNING` entry and no batch-complete line.

### Exit codes and report schema

| Batch exit code | Meaning |
| --- | --- |
| `0` | No executed case failed. Skips, including an entirely skipped selection, are allowed. |
| `1` | At least one testcase failed; other selected cases were still attempted. |
| `2` | Invalid arguments/selection or a batch setup/log/report-writing error. |

An explicitly named nonexistent case is an error. Ranges include only available
manifests; missing numbers inside a range are not errors. A testcase's own
positive exit code is preserved in JSON, but any testcase failure makes the
batch return `1`.

```json
{
  "results": {
    "TC-15": {"status": "passed", "code": 0, "durationSeconds": 42},
    "TC-16": {"status": "passed", "code": 0, "durationSeconds": 60},
    "TC-17": {"status": "failed", "code": 7, "durationSeconds": 18}
  },
  "summary": {"passed": 2, "failed": 1, "skipped": 0}
}
```

Only selected cases appear. Numeric codes are `0` for passed, `-1` for skipped,
and the actual positive process exit code for failed. JUnit maps them to
ordinary testcases, `<skipped>`, and `<failure>` respectively, with runtimes
and up to the last 64 KiB of failed-case log output (ANSI/control characters
removed for XML). Keep full logs with `--log-dir`.

### GitLab CI example

The CI worker needs the usual testcase prerequisites (including Go, Docker
Compose, and any case-specific dependencies), plus Python 3.8+ for reports.
Run batch jobs serially on a given Docker daemon: some cases use shared
container names/ports and are not isolated across concurrent jobs.

```yaml
docker-testcases:
  stage: test
  script:
    - ./tests/env/run-testcases.sh --json artifacts/results.json --junit artifacts/junit.xml --log-dir artifacts/logs '1-15,17-'
  artifacts:
    when: always
    paths:
      - artifacts/
    reports:
      junit: artifacts/junit.xml
```

The runner's exit code fails the job automatically; `when: always` preserves
reports and logs even on a failing batch. Avoid `|| true` on the runner command,
which would hide test failures.

### Staged performance testcase

TC-16 is a staged benchmark with a dedicated runner and is included in batch
runs. Unlike the other cases, it requires native Linux host networking; its
machine-specific procedures, prerequisites, reset commands, and measurement
guidance are in the [TC-16 guide](TC-16.md) and
[catalogue entry](../docs/TESTCASES.md#tc-16--performance--throughput).

Runner/report regressions can be tested without Docker:

```bash
python3 tests/env/test-run-testcases.py -v
```

## Topology

The Kafka layout mirrors the real deployment: each cluster is a two-broker
KRaft cluster. On the real nodes both brokers run on the same host; here each
broker is its own container, but they still form a single cluster and clients
bootstrap against both brokers. Each broker exposes **both** a PLAINTEXT
listener and an SSL listener at the same time, so a client can pick either
protocol (or run both side-by-side for comparison).

```text
                      upstream cluster (one host)                                     downstream cluster (one host)
  ┌────────────────────────────────────────────────┐              ┌──────────────────────────────────────────────────┐
  │ kafka-upstream   (node 1, PLAIN 9092 SSL 9094) │              │ kafka-downstream   (node 1, PLAIN 9092 SSL 9094) │
  │ kafka-upstream-2 (node 2, PLAIN 8092 SSL 8094) │              │ kafka-downstream-2 (node 2, PLAIN 8092 SSL 8094) │
  └────────────────────────────────────────────────┘              └──────────────────────────────────────────────────┘
                   ▲                                                          ▲        ▲
                   │                                                          │        │
            (kafka)│                                                   (kafka)│ (kafka)│
                   │                                                          │        │
          ┌────────┴────────┐                ┌────────────┐  ─(kafka)─>  ─────┘        │
          │   upstream-a    │  ─(UDP/TCP)─>  │ downstream │                            │
          └─────────────────┘                └────────────┘                            │
          ┌─────────────────┐                      ▲                                   │
          │   upstream-b    │  ─(UDP/TCP)─>────────┘                                   │
          │   (profile dual)│                                                          │
          └─────────────────┘                                                          │
                                                                                       │
                                                            ┌──────────────────┐       │
                                                            │ dedup, create,   │  ─────┘
                                                            │ resend (profiles)│
                                                            └──────────────────┘

  Second upstream cluster for cross-cluster testcases (profile second-cluster):
  kafka-upstream-b (node 1), kafka-upstream-b-2 (node 2)
```

* `upstream-a` always runs.
* `upstream-b` runs under profile `dual`.
* A second upstream cluster `kafka-upstream-b` / `kafka-upstream-b-2` runs
  under profile `second-cluster` (TC-21 only).
* `dedup`, `create`, `resend` run under their own profiles.
* A one-shot `topic-init` service formats both clusters with the standard
  topic set (`transfer`, `transfer2`, `dedup`, `dedup2`, `gaps`, `gaps2`,
  `transfer-11a`, `transfer-11b`, `transfer-12a`, `transfer-12b`) before
  anything else runs. See [TESTCASES.md](../docs/TESTCASES.md#topic-bootstrap).

## Prerequisites

1. From `tests/env`, build the air-gap binaries for the architecture the
   containers will run on (Linux). `-C ../..` runs make from the repository
   root, where the Makefile is:

   ```bash
   make -C ../.. build-go              # produces target/linux-amd64/{upstream,downstream,create,resend,gaps}
   # or
   make -C ../.. build-go-all          # linux-amd64 + linux-arm64 + darwin-arm64
   make -C ../.. build-java            # produces java-streams/target/air-gap-deduplication-fat-*.jar
   ```

   Default binary mount is `../../target/linux-amd64`. On Apple Silicon / arm64
   Linux hosts, set `AIRGAP_BIN_DIR=../../target/linux-arm64` in `.env`.

2. Install Docker and the Compose plugin (v2).

3. Install `openssl` and `keytool` (from a JDK). The testcase runner
   automatically generates the Kafka broker keystores and air-gap client
   credentials before starting containers. If using Compose directly,
   generate them first from `tests/env`:

   ```bash
   ./generate-kafka-certs.sh
   ```

   The Compose brokers need these files at startup because their SSL listeners
   are enabled even when clients use PLAINTEXT. See
   [Kafka SSL / PLAINTEXT dual listener](#kafka-ssl--plaintext-dual-listener)
   for details.

4. Obtain the external LogGenerator JAR and manually place it in
   `tests/env/bin/`. Its filename must match `LogGenerator-*.jar`, for example:

   ```text
   tests/env/bin/LogGenerator-1.1-6.jar
   ```

   LogGenerator is not included in this repository and is separate from the
   dedup JAR built with `make build-java`. See
   [LogGenerator automation](#loggenerator-automation) for details.

## Quick usage

```bash
cd tests/env
cp .env.example .env
source lib/docker-test.sh                            # shared image defaults/overrides for manual Compose
docker compose up --build                             # single pair, default configs
docker compose --profile dual --profile second-cluster up  # two upstreams, two upstream clusters
docker compose down -v                                # clean shutdown + wipe volumes
```

Run a specific test case by number:

```bash
./run-testcase.sh 11                 # single machine, auto-exit + teardown when done
./run-testcase.sh 11 up-only         # upstream half only (see "Two machines")
./run-testcase.sh 11 down-only       # downstream half only
./run-testcase.sh 11 -pause          # run, then LEAVE containers up for inspection
```

For a paused stack, first export the `COMPOSE_PROJECT_NAME` printed by the
runner before issuing manual Compose commands.

With `-pause` (also `--pause` / `-p`), the stack stays up after `lg-producer`
finishes so you can inspect topics, copy log files, and open shells inside
containers. The runner prints a cheat sheet of ready-to-copy
`docker compose exec` / `kafka-console-consumer` / `docker cp` commands and
leaves the stack running until you tear it down with
`docker compose down -v --remove-orphans`.

Two environment knobs tune the auto-exit behaviour:

* `TC_DRAIN_SECONDS` (default **15**) — after `lg-producer` exits, the
  runner waits this long for in-flight events to propagate through the full
  pipeline before teardown. Raise it for larger `limit=` / higher `eps=`
  runs. Without this drain window the stack would be torn down mid-flight
  and the `MISSING-REPORT` output from `dedup` would record false positives.
* `LG_MAX_WAIT` (default **120**) — hard safety timeout. If `lg-producer`
  never exits within this many seconds, the runner bails with exit 124 and
  tears down anyway.

```bash
TC_DRAIN_SECONDS=30 ./run-testcase.sh 11     # longer drain for high-volume runs
LG_MAX_WAIT=120   ./run-testcase.sh 11       # shorter safety timeout
```

Teardown is always guaranteed: the runner installs a trap on
`EXIT`/`INT`/`TERM`/`HUP`, so even Ctrl-C or `kill` on the runner leaves zero
containers behind (except in `-pause` mode).

Chain several test cases back-to-back:

```bash
./run-testcases.sh              # all available cases
./run-testcases.sh 9-14
./run-testcases.sh 9,11,12
```

See [TESTCASES.md](../docs/TESTCASES.md) for the full catalogue and
[REQUIREMENTS.md](../docs/REQUIREMENTS.md) for the requirements each case covers.

## Updating the OS independently

The OS image is a build arg on the Dockerfile. The air-gap binary is **not**
baked in, so an OS bump never requires a rebuild of air-gap itself.

```bash
# in .env
UPSTREAM_BASE_IMAGE=rockylinux:9.4
DOWNSTREAM_BASE_IMAGE=rockylinux:9.4
```

Then rebuild only the air-gap containers:

```bash
docker compose build upstream-a upstream-b downstream
docker compose up -d
```

Valid values for `UPSTREAM_BASE_IMAGE` / `DOWNSTREAM_BASE_IMAGE` are any Linux
image whose package manager is one of `dnf`, `microdnf`, `apt-get`, or `apk`
(the Dockerfile auto-detects). Verified examples:

* `rockylinux:9`, `rockylinux:9.4`, `rockylinux:10`
* `almalinux:9`, `almalinux:10`
* `ubuntu:22.04`, `ubuntu:24.04`, `debian:12`
* `alpine:3.19`, `alpine:3.20`

The upstream and downstream sides can be upgraded independently of each other
and independently of Kafka.

## Updating Kafka independently

Kafka runs in its own containers and is referenced only by image tag:

```bash
# in .env
KAFKA_IMAGE=confluentinc/confluent-local:7.7.0
```

Then pull and restart only the Kafka services:

```bash
docker compose pull kafka-upstream kafka-upstream-2 kafka-downstream kafka-downstream-2
docker compose up -d kafka-upstream kafka-upstream-2 kafka-downstream kafka-downstream-2
```

Any image that honours the `KAFKA_*` environment variables used in
`docker-compose.yml` works — the compose services run Kafka in KRaft mode
(no ZooKeeper). Verified examples:

* `confluentinc/confluent-local:7.6.1` — default
* `confluentinc/confluent-local:7.7.0`
* `apache/kafka:3.7.0`
* `bitnami/kafka:3.7` — uses `KAFKA_CFG_*` variable names instead; prefer the
  Confluent or Apache images unless you have reason not to.

The dedup JVM image is also parameterised — bump `DEDUP_IMAGE` in `.env` to
move between `eclipse-temurin:17-jre-noble`, `eclipse-temurin:21-jre-noble`,
etc.

## Kafka SSL / PLAINTEXT dual listener

Every Kafka broker starts with **two listeners live at the same time**:

| Listener  | Port on broker 1 | Port on broker 2 | Auth                       |
| --------- | ---------------- | ---------------- | -------------------------- |
| PLAINTEXT | 9092             | 8092             | none                       |
| SSL       | 9094             | 8094             | server cert only (no mTLS) |

A client picks one or the other via its `bootstrap.servers` list and
`security.protocol`. In production you can simply remove the PLAINTEXT
listener from `KAFKA_LISTENERS` / `KAFKA_ADVERTISED_LISTENERS` and keep SSL.

### One-time setup

Run this before the first `docker compose up` (see Prerequisites, step 3):

```bash
cd tests/env
./generate-kafka-certs.sh
```

That script is idempotent. It generates:

* `certs/kafka/ssl/testenv-ca.{crt,key}` — a per-test-env CA.
* `certs/kafka/ssl/kafka-upstream.keystore.jks` — SAN includes
  `kafka-upstream.sitia.nu`, `kafka-upstream`, `kafka-upstream-2`.
* `certs/kafka/ssl/kafka-upstream-b.keystore.jks` — matching alt-cluster SAN.
* `certs/kafka/ssl/kafka-downstream.keystore.jks` — generated **only if
  missing**; a pre-existing file is kept untouched.
* `certs/kafka/ssl/kafka-trust.jks` — contains the test-env CA **and** any CA
  already present in a pre-existing `kafka-*.truststore.jks`.
* `kafka-keystore-creds` / `kafka-key-creds` / `kafka-truststore-creds` —
  one-line password files consumed by the Confluent image's
  `KAFKA_SSL_*_CREDENTIALS` env vars.
* `certs/tmp/kafka-ca.crt` — a PEM CA bundle containing both the generated
  test-env CA and the CA from the shipped downstream truststore.
* `certs/tmp/airgap-{upstream,downstream}.{crt,key,key.enc,pw}` —
  client certificates, plain keys, passphrase-encrypted PKCS#8 keys, and
  their generated password files (including the files required by TC-18).

The runner calls this script before every testcase; direct Compose runs need
the manual setup above. Existing client credentials are kept. If a plain key
or certificate is missing, the pair and its encrypted key are regenerated;
if a password is missing, a new password and matching encrypted key are
generated. Missing or empty encrypted keys are regenerated too. Key generation
supports both OpenSSL and macOS's bundled LibreSSL. Generated credentials stay
ignored by Git, are readable inside the test containers, and must **never** be
used in production.

To verify fresh-clone generation, broker trust, encrypted-key/password
matching, repeat setup, and recovery of missing files without Docker:

```bash
bash test-generate-kafka-certs.sh
```

Default password is `changeit`; override with
`KAFKA_KEYSTORE_PASSWORD=... ./generate-kafka-certs.sh` for a one-off, or set
it in `.env` so compose picks it up as well.

### Using the SSL listener from Kafka CLI

Create a client properties file (same format as the shipped
`certs/kafka/consumer.mtls.properties`, minus the keystore stanza since mTLS
is off):

```properties
security.protocol=SSL
ssl.truststore.location=/etc/kafka/secrets/kafka-trust.jks
ssl.truststore.password=changeit
```

Then from inside any Kafka broker container:

```bash
docker compose exec kafka-upstream \
  kafka-topics \
    --bootstrap-server kafka-upstream:9094,kafka-upstream-2:8094 \
    --command-config /path/to/client-ssl.properties \
    --list
```

The same file plugs into `kafka-console-producer` / `kafka-console-consumer`
as `--producer.config` / `--consumer.config`.

### Using the SSL listener from the air-gap binaries

The upstream, downstream, create, resend, and dedup services take Kafka TLS
options via their own config keys:

* `certFile` + `keyFile` + `caFile` — only `caFile` is needed when the broker
  does not require a client cert (our default). Point `caFile` at the shipped
  CA, e.g. the testenv one in `/airgap/certs/kafka/ssl/testenv-ca.crt`.
* Override via env var for the Docker environment:
  `AIRGAP_UPSTREAM_CA_FILE=/airgap/certs/kafka/ssl/testenv-ca.crt`.
* Switch the bootstrap list to the SSL port, e.g.
  `UPSTREAM_A_BOOTSTRAP=kafka-upstream:9094,kafka-upstream-2:8094` in `.env`.

### When mTLS does become a requirement

Flip the broker env var `KAFKA_SSL_CLIENT_AUTH: none` to `required` and point
each client at a keystore (for example the shipped
`certs/kafka/downstream.p12` or a freshly generated one). The current
testcases do not need this; it's a one-line change when the day comes.

## LogGenerator automation

The test cases use **LogGenerator** (a Java tool, external to this repo) as
their traffic source and as a convenient Kafka-consumer sink that prints the
events it receives. Drop any `LogGenerator-*.jar` into `tests/env/bin/` on the
host:

```bash
ls tests/env/bin/
# LogGenerator-1.1-6.jar
```

Two Compose services use it:

* **`lg-producer`** (profile `lg-producer`) — reads a producer-side
  `.properties` file, writes to Kafka, and exits when its `limit=N` is
  reached.
* **`lg-sink`** (profile `lg-sink`) — reads a sink-side `.properties` file
  (typically a Kafka consumer), prints the events it receives, and stays up
  until the stack tears down.

Both resolve the jar via a glob (`LogGenerator-*.jar`), so the version in the
filename is irrelevant — update the jar whenever a new release is published
and keep running.

### Wiring a testcase to LogGenerator

In `testcases/NN.env`, add either or both of:

```env
LG_PRODUCER_CONFIG=/airgap/config/testcases/upstream-lg-9.properties
LG_SINK_CONFIG=/airgap/config/testcases/downstream-lg-9.properties
```

The runner then:

1. Automatically activates the `lg-producer` and `lg-sink` profiles.
2. Starts the whole stack in detached mode (`docker compose up -d`).
3. Tails `lg-producer`, `lg-sink`, `dedup`, and the air-gap services' logs
   while the test runs.
4. Polls `docker inspect` on the `lg-producer` container every 2 s **and**
   in parallel tails its logs for a `transferred N lines` completion marker.
   Either path triggers the exit — on Docker Desktop `docker inspect` has
   been seen to keep reporting `status=running` for a surprisingly long
   time after the Java process has already exited, so the log-based
   detector is authoritative. A heartbeat prints every 10 s with the current
   state and the last log line from `lg-producer`, and a diagnostic peek is
   dumped at 30 s if the producer still hasn't exited.
5. Waits `TC_DRAIN_SECONDS` seconds (default 15) so the final events can
   finish propagating upstream → UDP → downstream → kafka → dedup → sink.
   Without this drain window the stack would get torn down mid-flight and
   the `MISSING-REPORT` output from `dedup` would record false positives.
6. Dumps the final `docker logs` tail for `lg-producer`, `lg-sink`, and
   `dedup` so the summary (`Transaction: transferred N lines` and
   `Number of unique received numbers: N`) is always visible in the
   terminal, even if the background log tail buffered.
7. Tears the whole stack down with `docker compose down -v --remove-orphans`
   via a trap, so Ctrl-C / signals also clean up cleanly. Suppress the
   teardown with `-pause` on the command line.

Polling `docker inspect` instead of `docker compose wait` avoids a race on
Docker Desktop where `wait` intermittently reports "no containers for
project" immediately after `up -d` returns. The `topic-init-*` services can
still exit cleanly during startup without tripping the shutdown — the
runner only keys off the `lg-producer` container's state. This is also why
the runner does **not** use `--exit-code-from` or `--abort-on-container-exit`.

To tweak LG behaviour per testcase without editing the shipped properties
file, pass CLI overrides via `LG_PRODUCER_ARGS` / `LG_SINK_ARGS`:

```env
LG_PRODUCER_ARGS=-l 1000 --eps 1000
```

If a legacy LG config file still contains bare-metal IPs, set
`LG_PRODUCER_SED` or `LG_SINK_SED` to a sed expression that rewrites them to
the Docker network hostnames at run time without touching the file. Example:

```env
LG_PRODUCER_SED=s|192\.168\.153\.14[0-9]|kafka-upstream.sitia.nu|g
```

The shipped LG property files under `config/testcases/*-lg-*.properties`
already use the `*.sitia.nu` hostnames that are DNS aliases on the Kafka
brokers in this environment, so `LG_SED` is empty by default.

### Chaining

`./run-testcases.sh` selects cases by ID, comma-separated list, or range.
Each case runs through `run-testcase.sh`, with teardown between cases, so a
batch is a sequence of independent runs. See the
[batch runner guide](#ci-batch-runs-and-machine-readable-results) for examples
and report options.

## Picking a testcase manually

If you prefer to drive compose yourself, set these three values in `.env` and
run `docker compose up`:

```env
UPSTREAM_A_CONFIG=/airgap/config/testcases/upstream-airgap-11a.properties
UPSTREAM_B_CONFIG=/airgap/config/testcases/upstream-airgap-11b.properties
DOWNSTREAM_CONFIG=/airgap/config/testcases/downstream-airgap-11a.properties
```

The testcase properties reference bare-metal hostnames
(`kafka-upstream.sitia.nu`, `enp2s0`, …). Those are overridden with
container-friendly values via `AIRGAP_UPSTREAM_*` / `AIRGAP_DOWNSTREAM_*`
environment variables (see `.env.example`), so the testcase files themselves
stay untouched.

## Running across two machines (diode or diode-restricted firewall)

The compose project is split by Compose service names, so each half can run
on a separate machine. Services do **not** have cross-side `depends_on`
entries, so starting only the upstream half or only the downstream half is
safe.

### Two-machine prerequisites

* Both machines must have Docker + Compose and a checked-out copy of this repo
  with the air-gap binaries built from the repository root (`make build-go`,
  `make build-java`).
* An IP route from the upstream machine to the downstream machine on
  **UDP/1234** (or **TCP/1234** for the TCP-based testcases 6, 20, 22, 24).
* For a real data-diode: a one-way link that physically prevents return
  traffic. See `docs/Transport Configuration.md` for the recommended ARP /
  routing setup.
* For a firewall emulating diode semantics: a stateless rule set that permits
  only `UPSTREAM_IP -> DOWNSTREAM_IP:1234/udp` outbound and drops everything
  in the reverse direction (no ESTABLISHED/RELATED matching).

### Layout

```text
┌────────── Upstream machine ──────────┐    ┌────────── Downstream machine ──────────┐
│ kafka-upstream    (compose service)  │    │ kafka-downstream    (compose service)  │
│ kafka-upstream-2  (compose service)  │    │ kafka-downstream-2  (compose service)  │
│ kafka-upstream-b (profile 2nd clust) │    │ downstream          (compose service)  │
│ upstream-a        (compose service)  │────┼─ UDP/1234 ──▶  (listen on 0.0.0.0)     │
│ upstream-b        (profile dual)     │    │ dedup               (profile dedup)    │
└──────────────────────────────────────┘    └────────────────────────────────────────┘
                                   (diode or diode-restricted firewall between them)
```

### 1. Pick a static IP on each machine

Record the two IPs; call them `UPSTREAM_HOST_IP` and `DOWNSTREAM_HOST_IP`.
These must survive reboots — `/etc/network/interfaces`, `nmcli`, or your IaC
of choice.

### 2. Make UDP/TCP leave the Docker network

Both the upstream and the downstream air-gap containers must bind the host
network for the diode path. The simplest option is to publish the UDP port:

```yaml
# on the DOWNSTREAM machine, override in a local docker-compose.override.yml
services:
  downstream:
    ports:
      - "1234:1234/udp"   # or /tcp for testcases 6, 20, 22, 24
```

```yaml
# on the UPSTREAM machine
services:
  upstream-a:
    network_mode: host    # outbound UDP leaves the host directly; no NAT return path
```

`network_mode: host` is important on the upstream side when a real diode is
present — Docker's user-defined bridge network expects return packets for NAT
state and a diode never sends any.

### 3. Configure the testcase for cross-host

On the **upstream** machine, in `.env`:

```env
UPSTREAM_A_TARGET_IP=<DOWNSTREAM_HOST_IP>
UPSTREAM_B_TARGET_IP=<DOWNSTREAM_HOST_IP>
UPSTREAM_A_BOOTSTRAP=kafka-upstream:9092,kafka-upstream-2:8092
UPSTREAM_B_BOOTSTRAP=kafka-upstream:9092,kafka-upstream-2:8092
UPSTREAM_A_NIC=<physical NIC facing the diode>
```

On the **downstream** machine, in `.env`:

```env
DOWNSTREAM_NIC=<physical NIC receiving from the diode>
DOWNSTREAM_BOOTSTRAP=kafka-downstream:9092,kafka-downstream-2:8092
```

### 4. Start the halves

Upstream machine:

```bash
./run-testcase.sh 11 up-only                     # upstream half
./run-testcase.sh 11 up-only dual                # add second upstream
./run-testcase.sh 21 up-only dual second-cluster # two upstreams, two clusters
```

Downstream machine:

```bash
./run-testcase.sh 11 down-only          # downstream + kafka-downstream pair
./run-testcase.sh 11 down-only dedup    # also start the deduplicator
```

The runner prints which services it starts and which Compose profiles it
activates so you can double-check before traffic flows.

### 5. Diode-specific checklist

* Set `transport=udp` in the upstream and downstream configs (default). Avoid
  TCP for the diode path; TCP needs a back-channel.
* Add a **static ARP entry** on the upstream for the downstream MAC so the
  upstream never issues ARP that the diode would drop. See
  `docs/Transport Configuration.md`.
* Add a **static route** on the upstream so the kernel does not consult the
  default gateway for the diode destination.
* Pin a **payloadSize** matching the diode's MTU
  (`AIRGAP_UPSTREAM_PAYLOAD_SIZE`) so the upstream does not try to auto-detect
  the MTU across a one-way link.
* Disable return-path features (do not use `transport=tcp` and do not try to
  run the dedup or resend on the upstream side).

### 6. Diode-restricted firewall ruleset (reference)

Linux `nftables` example that behaves like a diode for air-gap traffic without
a physical appliance:

```nft
table inet airgap {
  chain forward {
    type filter hook forward priority 0; policy drop;

    # Allow one-way UDP from upstream to downstream
    ip saddr $UPSTREAM_HOST_IP ip daddr $DOWNSTREAM_HOST_IP \
      udp dport 1234 accept

    # Explicitly drop return path — no stateful match
    ip saddr $DOWNSTREAM_HOST_IP ip daddr $UPSTREAM_HOST_IP drop
  }
}
```

Equivalent iptables:

```bash
iptables -P FORWARD DROP
iptables -A FORWARD -s $UPSTREAM_HOST_IP -d $DOWNSTREAM_HOST_IP \
  -p udp --dport 1234 -j ACCEPT
iptables -A FORWARD -s $DOWNSTREAM_HOST_IP -d $UPSTREAM_HOST_IP -j DROP
```

Keep **stateful** matching (`-m conntrack`, `ct state established,related`)
**out** of the ruleset. A stateful rule turns the firewall back into a
bidirectional device and defeats the purpose of the test.

## Scope boundaries

This Compose environment focuses on integration and end-to-end testing; package
installation smoke tests are covered separately in [`tests/`](../README.md).
It does not model multiple concurrent dedup instances (`dedup@1`, `dedup@2`,
and so on); use `config/testcases/launchDedup.sh` for that deployment shape.
Cases that need real multi-host networking or special host privileges require
the setup described in the [testcase catalogue](../docs/TESTCASES.md).
