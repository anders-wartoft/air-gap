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
    return eps, latency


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


def main(args):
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
