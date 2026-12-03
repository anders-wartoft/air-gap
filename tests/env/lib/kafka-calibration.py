#!/usr/bin/env python3
"""Select Kafka buffering settings only from completely verified stress trials."""

import csv
import json
import math
from pathlib import Path
import statistics
import sys


def read_trial(directory, duration):
    summaries = list(directory.glob("tc52.*/tcp/summary.json"))
    if len(summaries) != 1:
        raise ValueError(f"{directory}: expected exactly one TCP stress summary")
    path = summaries[0]
    summary = read_summary(path, duration)
    return summary["delivered_eps"], summary["p99_latency_ms"]


def read_summary(path, duration):
    summary = json.loads(path.read_text())
    if path.with_name("driver-exit.txt").read_text().strip() != "0":
        raise ValueError(f"{path}: stress driver failed")
    eps = summary["delivered_eps"]
    counts = [summary[key] for key in ("source_acknowledged", "total_delivered", "measured_records")]
    if (type(eps) not in (int, float) or not math.isfinite(eps) or eps <= 0
            or any(type(count) is not int or count <= 0 for count in counts)
            or counts[0] != counts[1] or counts[2] > counts[1]
            or type(summary["outstanding"]) is not int or summary["outstanding"] != 0 or summary.get("errors")
            or type(summary["measurement_seconds"]) not in (int, float)
            or summary["measurement_seconds"] != duration
            or not math.isclose(eps, counts[2] / duration, rel_tol=1e-9)):
        raise ValueError(f"{path}: incomplete, lossy or invalid measurement")
    latency = summary["p99_latency_ms"]
    if type(latency) is not int or latency < 0:
        raise ValueError(f"{path}: missing or invalid p99 latency")
    return summary


def print_ack_comparison(root, duration):
    rows = []
    for name in ("tcp-legacy", "tcp-confirmed"):
        directory = root / name
        summary = read_summary(directory / "summary.json", duration)
        upstream = dict(line.split("=", 1) for line in (directory / "upstream.properties").read_text().splitlines())
        downstream = dict(line.split("=", 1) for line in (directory / "downstream.properties").read_text().splitlines())
        mode = int(upstream.get("tcpAckMode", "0"))
        if (name == "tcp-legacy" and mode != 0) or (name == "tcp-confirmed" and mode <= 0):
            raise ValueError(f"{directory}: incorrect ACK mode for comparison profile")
        for key in ("delivered_mib_per_second", "mean_latency_ms"):
            value = summary[key]
            if type(value) not in (int, float) or not math.isfinite(value) or value < 0:
                raise ValueError(f"{directory}: invalid {key}")
        rows.append((mode, "all" if mode else "1", int(upstream["kafkaChannelBufferSize"]),
                     int(downstream["batchSize"]), int(upstream["tcpAckMaxInFlight"]) if mode else 0,
                     summary["delivered_eps"], summary["delivered_mib_per_second"], summary["mean_latency_ms"],
                     summary["p99_latency_ms"], summary["total_delivered"], summary["outstanding"]))
    with (root / "ack-comparison.csv").open("w", newline="") as output:
        writer = csv.writer(output)
        writer.writerow(("tcpAckMode", "kafkaAcks", "kafkaChannelBufferSize", "batchSize", "maxInFlight",
                         "delivered_eps", "delivered_mib_per_second", "mean_latency_ms", "p99_latency_ms",
                         "total_delivered", "missing"))
        writer.writerows(rows)
    print("| TCP ACK mode | Kafka acks | Poll | Buffer | ACK window | Delivered EPS | MiB/s | Mean ms | p99 ms | Delivered records | Missing |")
    print("|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
    for row in rows:
        print(f"| {row[0]} | {row[1]} | {row[2]} | {row[3]} | {row[4] or '-'} | {row[5]:,.0f} | "
              f"{row[6]:.2f} | {row[7]:.1f} | {row[8]:,} | {row[9]:,} | {row[10]} |")


def recommend(root, upstream, downstream, repeats, duration):
    rows = []
    for poll in upstream:
        for batch in downstream:
            measurements = [
                read_trial(root / f"u{poll}-d{batch}-r{repeat}", duration)
                for repeat in range(1, repeats + 1)
            ]
            rows.append((poll, batch, statistics.median(rate for rate, _ in measurements),
                         max(latency for _, latency in measurements)))
    fastest = max(row[2] for row in rows)
    selected = min((row for row in rows if row[2] >= fastest * 0.95),
                   key=lambda row: (row[0], row[1]))
    with (root / "batch-comparison.csv").open("w", newline="") as output:
        writer = csv.writer(output)
        writer.writerow(("kafkaChannelBufferSize", "batchSize", "median_delivered_eps", "worst_p99_latency_ms"))
        writer.writerows(rows)
    (root / "upstream.properties").write_text(f"kafkaChannelBufferSize={selected[0]}\n")
    (root / "downstream.properties").write_text(f"batchSize={selected[1]}\n")
    return selected


def recommend_ack(root, upstream, downstream, modes, repeats, duration, windows):
    if not modes or any(type(mode) is not int or not 1 <= mode <= 65535 for mode in modes):
        raise ValueError("confirmed calibration requires positive ACK modes; legacy mode is a separate profile")
    if not windows or any(type(window) is not int or not 1 <= window <= 65535 for window in windows):
        raise ValueError("confirmed calibration requires in-flight windows in 1..65535")
    rows = []
    for poll in upstream:
        for batch in downstream:
            for mode in modes:
                for window in windows:
                    measurements = [read_trial(root / f"a{mode}-u{poll}-d{batch}-w{window}-r{repeat}", duration)
                                    for repeat in range(1, repeats + 1)]
                    rows.append((poll, batch, mode, window, statistics.median(rate for rate, _ in measurements),
                                 max(latency for _, latency in measurements)))
    fastest = max(row[4] for row in rows)
    selected = min((row for row in rows if row[4] >= fastest * 0.95), key=lambda row: (row[0], row[1], row[3], row[2]))
    with (root / "ack-comparison.csv").open("w", newline="") as output:
        writer = csv.writer(output)
        writer.writerow(("kafkaChannelBufferSize", "batchSize", "tcpAckMode", "tcpAckMaxInFlight",
                         "median_delivered_eps", "worst_p99_latency_ms"))
        writer.writerows(rows)
    (root / "confirmed.properties").write_text(
        f"kafkaChannelBufferSize={selected[0]}\nbatchSize={selected[1]}\n"
        f"tcpAckMode={selected[2]}\ntcpAckMaxInFlight={selected[3]}\n")
    return selected


def main(args):
    if len(args) == 3 and args[0] == "--comparison":
        print_ack_comparison(Path(args[1]), int(args[2]))
        return
    if len(args) == 8 and args[0] == "--ack":
        selected = recommend_ack(Path(args[1]), [int(n) for n in args[2].split(",")],
                                 [int(n) for n in args[3].split(",")],
                                 [int(n) for n in args[4].split(",")], int(args[5]), int(args[6]),
                                 [int(n) for n in args[7].split(",")])
        print(f"Confirmed TCP calibration: kafkaChannelBufferSize={selected[0]}, batchSize={selected[1]}, "
              f"tcpAckMode={selected[2]}, tcpAckMaxInFlight={selected[3]}, median={selected[4]:.0f} delivered events/s")
        return
    if len(args) != 5:
        raise ValueError("usage: kafka-calibration.py RESULTS UPSTREAM DOWNSTREAM REPEATS DURATION")
    root = Path(args[0])
    selected = recommend(root, [int(n) for n in args[1].split(",")],
                         [int(n) for n in args[2].split(",")], int(args[3]), int(args[4]))
    print(f"Kafka calibration: kafkaChannelBufferSize={selected[0]}, batchSize={selected[1]}, "
          f"median={selected[2]:.0f} delivered events/s; smaller settings within 5% of fastest")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"Kafka calibration failed: {error}; no valid recommendation", file=sys.stderr)
        sys.exit(1)
