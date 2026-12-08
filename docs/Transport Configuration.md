# Transport Configuration - UDP and TCP

## Overview

Air-gap supports UDP and TCP for sending messages between upstream and downstream. Both protocols support compression, fragmentation, and automatic retry logic. Authenticated UDP provides encrypted UDP transport; TCP security is configured with TLS. End-to-end recovery also requires gap detection and resend.

## Transport Types

### UDP (Default)

**Characteristics:**

- Connectionless protocol
- Fast, low latency
- No delivery guarantee at transport level (reliability handled by Kafka offset tracking)
- Good for hardware diodes and high-throughput scenarios
- Suitable when transient packet loss is acceptable

**When to use UDP:**

- Hardware diode environments where only UDP can pass
- High-throughput scenarios (10,000+ events/sec)
- Low-latency requirements
- Network bandwidth is limited

### TCP

**Characteristics:**

- Connection-oriented protocol
- Connection state validation before each send
- Automatic reconnection on connection loss
- Ordered byte stream; a successful write confirms socket acceptance, not
  downstream application processing or Kafka persistence
- Better for unreliable networks with temporary disconnections

**When to use TCP:**

- Software-based connections (no hardware diode)
- Network with frequent temporary outages
- Requirement for connection state awareness
- Lower throughput scenarios (< 10,000 events/sec)

## Configuration

### Setting the Transport Type

Both upstream and downstream support a `transport` configuration parameter:

```bash
# Use TCP (default is UDP if not specified)
transport=tcp

# Or explicitly use UDP
transport=udp
```

### Environment Variable Override

Transport selection can be overridden with environment variables:

**Upstream:**

```bash
export AIRGAP_UPSTREAM_TRANSPORT=tcp
./upstream config/upstream.properties
```

**Downstream:**

```bash
export AIRGAP_DOWNSTREAM_TRANSPORT=tcp
./downstream config/downstream.properties
```

### Example Configuration Files

**upstream.properties with TCP:**

```bash
id=Upstream_1
nic=en0
targetIP=192.168.1.100
targetPort=1234
transport=tcp
source=kafka
bootstrapServers=kafka:9092
topic=source-topic
groupID=upstream-group
```

**downstream.properties with TCP:**

```bash
id=Downstream_1
nic=en0
targetIP=0.0.0.0
targetPort=1234
transport=tcp
bootstrapServers=kafka:9092
topic=destination-topic
```

UDP encryption and sender authentication use authenticated UDP rather than
the removed legacy payload-encryption settings. See
[UDP sender authentication](UDP-Sender-Authentication.md).

## Reliability Features

### Message Retry Logic

Upstream retries failed sends automatically. The strategy differs by transport:

**TCP retry strategy (configurable):**

- Default: retry indefinitely (`tcpRetryTimes=0`) with 1-second pause between attempts
- Upstream keeps retrying failed TCP writes by default, including while downstream is restarted
- Sending resumes automatically as soon as the downstream comes back
- All three parameters are configurable; see [TCP Retry Configuration](#tcp-retry-configuration) below

**UDP retry strategy (fixed):**

- Maximum 30 attempts with 100ms pause (3 seconds total)
- If all 30 attempts fail, the message is not marked as consumed; a new Kafka consumer session resumes from the committed offset
- Only on transient failures (I/O errors)

**Example log output (TCP, default warn level):**

```bash
[WARN] Send attempt 1/∞ failed for id=transfer_4_23: TCP connection unavailable to 127.0.0.1:1234, retrying in 1000ms
[INFO] Message id=transfer_4_23 successfully sent after 2 attempt(s)
```

**Kafka Integration:**

- For TCP with infinite retries (`tcpRetryTimes=0`): upstream retries a failed write until it succeeds or the process is stopped.
- For TCP with finite retries or UDP: if all attempts fail, the Kafka message is not marked as consumed. The consumer session ends and consumption resumes from the committed offset in a new session.
- In the default `tcpAckMode=0`, a successful TCP write is not a downstream Kafka acknowledgement. Failed downstream records are not automatically requeued. Use deduplication, gap detection, `create` and `resend` for missing offsets; a lost tail may need a later offset to expose the gap. Synthetic random traffic has no source Kafka record to resend.

### TCP application acknowledgements

Application ACKs are optional and require a bidirectional TCP connection. They
cannot cross a strictly one-way diode. Configure both endpoints, initially with:

```properties
transport=tcp
tcpAckMode=32
tcpAckMaxInFlight=256
tcpAckTimeoutMs=5000
tcpAckFlushIntervalMs=10
```

`tcpAckMode=0` is the default and preserves socket-write offset handling without
application ACKs. A positive `N` batches up to `N` Kafka-confirmed events;
`1` acknowledges each event. Negative values are invalid. Partial batches flush
within the configured interval after Kafka confirmation, subject to scheduling and
socket-write time. The in-flight bound is independent of batch size: a smaller
window reduces the negotiated batch size. Downstream shares its event credits
across all ACK connections and bounds per-connection fragment assembly.

These four properties also support command-line overrides and the corresponding
`AIRGAP_UPSTREAM_TCP_ACK_*` / `AIRGAP_DOWNSTREAM_TCP_ACK_*` environment variables:
`MODE`, `MAX_IN_FLIGHT`, `TIMEOUT_MS`, and `FLUSH_INTERVAL_MS`.
ACK mode requires upstream `source=kafka`, `lostEventGuard=true`, and downstream
`target=kafka`. The start-time filter remains an intentional source-record skip.

The endpoints negotiate a versioned, checksummed control protocol before data.
An ACK-enabled downstream still accepts legacy upstreams, but those connections
retain legacy guarantees. An upstream requesting ACKs **never falls back** when
downstream disables ACKs, rejects negotiation, or is an older unsupported
version. Its source offsets remain uncommitted and can replay after restart.

Downstream sends event identities only after Kafka's producer callback reports
success. Receiving, reassembling or queueing an event is not a confirmation.
Upstream advances only the contiguous acknowledged prefix of each source
partition. Kafka failures, dropped queues, partial writes, lost ACKs and
connection replacement cannot advance past an unconfirmed record. Previously
Kafka-confirmed ACKs may legitimately arrive after a broker failure, including
in ACK-every-20 mode.

ACK-enabled downstream uses Kafka `acks=all`; legacy configuration retains
leader-only acknowledgements. For production durability, use replication factor
at least **3** and `min.insync.replicas` at least **2**. A single-replica topic
does not become redundant merely by selecting `acks=all`. Transactions are not
required for these per-event confirmations.

Kafka's `acks=all` waits for all current in-sync replicas, not every configured
replica; writes fail when the in-sync replica count is below
`min.insync.replicas`. Kafka acknowledgement does not require each replica to
physically flush the record to disk. The producer acknowledgement level is
selected automatically by ACK mode, not configured independently.

ACK deadlines fail the connection and leave unconfirmed source offsets
uncommitted. Reconnect/replay can duplicate events already persisted by Kafka,
especially after losing the return channel; use deduplication and retain source
Kafka data long enough for recovery. A TCP close alone proves no persistence.

[TC-57](../tests/docs/TESTCASES.md#tc-57--kafka-confirmed-tcp-acknowledgements)
tests real Kafka and both binaries, including outage and restart recovery.
Its 1/16/32/64/128 batch sweep measures ACK latency and the flight bound, but
is a functional calibration smoke test, not a production-capacity benchmark.

Kafka buffering is calibrated separately with
[`calibrate-test-kafka.sh`](../tests/env/calibrate-test-kafka.sh), which measures
upstream `kafkaChannelBufferSize` and downstream `batchSize` using verified
Kafka-to-TCP-to-Kafka delivery. These are consumer poll and producer-buffer
limits, distinct from `tcpAckMode`'s application ACK batch.
See [Kafka buffering calibration](../README.md#calibrating-kafka-buffering-in-docker)
for settings, selection criteria and limitations.

### Graceful TCP shutdown

Both endpoints use one overall SIGTERM drain budget, default **30 seconds**:

```properties
tcpShutdownTimeoutMs=30000
```

Override it with `AIRGAP_UPSTREAM_TCP_SHUTDOWN_TIMEOUT_MS` or
`AIRGAP_DOWNSTREAM_TCP_SHUTDOWN_TIMEOUT_MS`, or `--tcpShutdownTimeoutMs=...`.
This is a shutdown budget, not an additional per-event ACK timeout.

Upstream stops Kafka polling but lets its already-fetched batch finish within
the remaining budget, including pacing and application ACK waits. It attempts
to commit only handled offsets, sends final status and closes TCP. ACK mode
requires Kafka-confirmed receipts; legacy mode retains socket-write semantics.
An ACK failure during draining is reported as incomplete shutdown, not success.

Downstream closes its listener, lets existing connections drain, and waits for
Kafka producer completion within the same budget. On expiry, blocked transport
and producer operations are interrupted and incomplete shutdown is logged.
Unconfirmed offsets remain uncommitted and may replay; ACK deadlines still
apply during draining. Do not interpret TCP closure as proof of persistence.

[TC-56](../tests/docs/TESTCASES.md#tc-56--graceful-tcp-shutdown) checks concurrent
shutdown in legacy and ACK-every-20 modes, blocked writes, a 200 ms unavailable
peer deadline and a stalled Kafka producer.

### Status Tracking

Transport status is continuously monitored and reported:

**Status Field:**

- `status: "running"` - Transport is operational
- `status: "<error message>"` - Transport encountered an error

**Log Messages:**

- **ERROR** level when status changes from "running" to an error state
- **INFO** level when status is restored from error to "running"
- Error status is included in periodic statistics output

**Example statistics with status:**

```json
{
  "id": "Upstream_1",
  "eps": 150,
  "status": "running",
  "total_sent": 45000,
  ...
}
```

## TCP-Specific Features

### TCP Retry Configuration

When `transport=tcp`, upstream retries failed sends according to three configurable parameters:

| Property | Env variable | Default | Description |
| --- | --- | --- | --- |
| `tcpRetryInterval` | `AIRGAP_UPSTREAM_TCP_RETRY_INTERVAL` | `1000` | Milliseconds between send retries; also the minimum interval between TCP connection attempts per adapter |
| `tcpRetryTimes` | `AIRGAP_UPSTREAM_TCP_RETRY_TIMES` | `0` | Max retries; `0` = infinite (never give up) |
| `tcpRetryErrorLevel` | `AIRGAP_UPSTREAM_TCP_RETRY_ERROR_LEVEL` | `WARN` | Log level for per-attempt retry messages (`DEBUG`/`INFO`/`WARN`/`ERROR`) |

The connection cooldown applies across messages and concurrent sending threads,
not just within one failed-send retry loop. This also bounds reconnects when a
TLS 1.3 peer rejects authentication after the client's dial initially succeeds.
An attempt during the cooldown returns a send error to the normal retry loop;
it does not open another socket. Healthy established connections have no extra
delay. Certificate-rotation control exchanges are not subject to this send-path
cooldown.

To summarize repeated application log messages independently of retry timing,
set `AIRGAP_LOG_REPEAT_INTERVAL` (default 10000 ms; `0` disables it).
See [Logging](Logging.md#repeated-messages).

**Default behaviour (recommended for production):**

```properties
transport=tcp
# Not required — these are the defaults:
tcpRetryInterval=1000
tcpRetryTimes=0
tcpRetryErrorLevel=WARN
```

With `tcpRetryTimes=0`, failed writes keep retrying while the process runs. This does not establish that the receiver processed the event or that downstream Kafka stored it.

**Quieter retry logging:**

```properties
tcpRetryErrorLevel=debug   # Only visible when logLevel=debug
```

**Finite retries (fall back to Kafka reprocessing after N failures):**

```properties
tcpRetryTimes=10           # Give up after 10 attempts (10 seconds at default interval)
tcpRetryInterval=1000
```

When finite retries are exhausted, upstream returns `false` to the Kafka handler without marking that message. The consumer session ends and a new session resumes from the committed offset, potentially replaying earlier messages. This only handles detected send failures, not downstream Kafka write failures.

### Connection Health Check

Before each send attempt, TCP validates the connection health:

**Mechanism:**

- Sets a 1ms read deadline
- Attempts a non-blocking read to detect dead connections
- Immediately closes and reconnects if connection is detected as dead
- Prevents sending to stale connections

### Automatic Reconnection

When TCP connection fails:

1. Connection is immediately closed
2. Next send attempt triggers automatic reconnection
3. Reconnection failures are logged and status is updated
4. Upstream doesn't fail on startup if downstream is unavailable (lazy connection)

**Example log output:**

```bash
[INFO] Connected to TCP server at 192.168.1.100:1234
[ERROR] Transport status changed to error: failed to reconnect to TCP server: connection refused (was: running)
[INFO] Transport status restored to running (was: failed to reconnect to TCP server: connection refused)
```

## UDP-Specific Behavior

### Transient Failure Handling

UDP is connectionless, so transient errors (ICMP connection refused) are handled specially:

**Important:** UDP "write succeeded" does not guarantee delivery. When retries eventually succeed after initial failures, a WARNING is logged:

```bash
[DEBUG] Send attempt 1/3 failed for id=transfer_3_0: connection refused, retrying in 100ms
[WARN] Message id=transfer_3_0 sent after 2 attempt(s) - UDP delivery is not guaranteed (receiver may be down)
```

**This warning indicates:**

- The message was accepted by the kernel
- But the remote receiver may not be receiving it
- Delivery confirmation depends on Kafka gap detection
- The downstream server should be checked if warnings appear frequently

### UDP pacing

Unpaced upstream sending can overrun the downstream receive buffer and drop
datagrams silently (visible as `RcvbufErrors`/`SO_RXQ_OVFL` on the downstream
host). Optional sender pacing smooths bursts with a shared datagram and byte
budget across all sending threads:

```properties
# upstream.properties — both rates 0 (default) = pacing disabled
udpPacingDatagramsPerSecond=24000
udpPacingBytesPerSecond=33600000
udpPacingBurstDatagrams=32
```

Keep the burst at least `udpPacingDatagramsPerSecond / 1000`: each pacer timer
wake-up releases at most one burst, so smaller values cap effective throughput
below the configured rate. Use `upstream --calibrate` with the `downstream --calibrate` helper to
measure the highest loss-free rate for a link before installing the diode — see
[Calibrating Kafka and UDP](../README.md#calibrating-kafka-and-udp-before-installing-a-data-diode) in the README.

## Monitoring Transport Health

### Log Levels

**ERROR:**

- Transport connection failures
- Status changes to error state
- Failed message delivery after all retries

**WARN (UDP only):**

- Messages sent after transient retries
- Indicates potential delivery uncertainty

**INFO:**

- Status restoration from error to running
- Successful delivery after retries
- Connection establishment

**DEBUG:**

- Individual retry attempts
- Connection health checks
- Detailed error information

### Statistics

Enable periodic statistics reporting to monitor transport health:

**Upstream example:**

```bash
logStatistics=60  # Report every 60 seconds
```

**Statistics include:**

- `status` field showing transport state
- `eps` (events per second) - throughput
- `total_sent` - cumulative messages sent
- `interval` - reporting interval

### Troubleshooting

**TCP Connection Refused:**

- Check if downstream is running: `netstat -an | grep 1234`
- Verify firewall allows TCP on configured port
- Check network connectivity: `ping 192.168.1.100`

**UDP Connection Refused (with eventual success):**

- Normal behavior if downstream recovers quickly
- Monitor for persistent warnings
- Check downstream logs for errors
- Verify MTU settings if using custom MTU values

**Status Always in Error:**

- Check network connectivity
- Verify target IP and port are correct
- Check firewall rules
- For TCP: verify downstream is accepting connections
- For UDP: verify downstream is listening on correct port

**Message Loss:**

- Monitor Kafka gap detection output
- Check statistics `status` field for errors
- Enable DEBUG logging to see retry details
- Verify downstream is processing messages (check Kafka consumer groups)

## Performance Considerations

### TCP vs UDP Throughput

**UDP:**

- Higher throughput (less overhead)
- Better for sustained high-rate transfers (>10,000 eps)
- Can occasionally lose messages (handled by gap detection)

**TCP:**

- Lower throughput (connection overhead)
- Better reliability for unreliable networks
- Slightly higher latency

### Configuration Tuning

**For high throughput (UDP):**

```bash
mtu=9000           # Larger packets (jumbo frames)
transport=udp
payloadSize=8000   # Optimize fragmentation
```

**For reliability (TCP):**

```bash
transport=tcp
payloadSize=4096      # Conservative fragmentation
tcpRetryInterval=1000 # 1 second between retries
tcpRetryTimes=0       # Retry detected write failures indefinitely
tcpRetryErrorLevel=warn
```

## Migration Between Transports

To switch from UDP to TCP:

1. Stop upstream and downstream gracefully
2. Update configuration files to add `transport=tcp`
3. Verify network connectivity to new port
4. Start downstream first, then upstream
5. Monitor statistics and logs for any issues

To switch back to UDP:

1. Update configuration files to `transport=udp`
2. Restart applications
3. Gap detection will handle any missed messages

## Version Compatibility

Added in 0.1.8-SNAPSHOT

- TCP support
- Automatic reconnection
- Conditional message marking
- Retry logging improvements

Added later:

- `tcpRetryInterval`, `tcpRetryTimes`, `tcpRetryErrorLevel` — configurable TCP retry behaviour with default infinite retries for detected write failures

Both UDP and TCP use the same underlying message protocol and are fully compatible at the application level.
