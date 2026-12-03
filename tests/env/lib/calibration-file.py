#!/usr/bin/env python3
"""Read and atomically save editable, versioned testcase calibration profiles."""

import json
import os
from pathlib import Path
import sys
import tempfile


PROFILE_FIELDS = {
    "legacyTcp": {"kafkaChannelBufferSize": 65536, "batchSize": 512},
    "confirmedTcp": {"kafkaChannelBufferSize": 65536, "batchSize": 512,
                     "tcpAckMode": 65535, "tcpAckMaxInFlight": 65535},
    "udp": {"datagramsPerSecond": sys.maxsize, "bytesPerSecond": sys.maxsize,
            "burstDatagrams": 256, "numWorkers": 128},
}


def validate(document, require_udp=False):
    if not isinstance(document, dict) or set(document) != {"schemaVersion", *PROFILE_FIELDS}:
        raise ValueError("expected schemaVersion, legacyTcp, confirmedTcp and udp; unknown/missing keys are invalid")
    if type(document["schemaVersion"]) is not int or document["schemaVersion"] != 1:
        raise ValueError("unsupported schemaVersion; expected integer 1")
    for name, fields in PROFILE_FIELDS.items():
        profile = document[name]
        if name == "udp" and profile is None:
            if require_udp:
                raise ValueError("selected UDP testcases require a complete udp profile")
            continue
        if not isinstance(profile, dict) or set(profile) != set(fields):
            raise ValueError(f"{name}: expected exactly {', '.join(fields)}")
        for key, maximum in fields.items():
            value = profile[key]
            if type(value) is not int or not 1 <= value <= maximum:
                raise ValueError(f"{name}.{key}: expected integer 1..{maximum}, got {value!r}")
    return document


def unique_keys(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate JSON key: {key}")
        result[key] = value
    return result


def load(path, require_udp=False):
    return validate(json.loads(Path(path).read_text(), object_pairs_hook=unique_keys), require_udp)


def save(path, environment):
    pacing = environment.get("AIRGAP_TEST_UDP_PACING", "")
    udp = None
    if pacing:
        values = pacing.split(",")
        if len(values) != 3:
            raise ValueError("AIRGAP_TEST_UDP_PACING must contain datagrams,bytes,burst")
        udp = dict(zip(("datagramsPerSecond", "bytesPerSecond", "burstDatagrams"), map(int, values)))
        udp["numWorkers"] = int(environment["AIRGAP_TEST_NUM_WORKERS"])
    document = validate({
        "schemaVersion": 1,
        "legacyTcp": {
            "kafkaChannelBufferSize": int(environment["AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE"]),
            "batchSize": int(environment["AIRGAP_DOWNSTREAM_BATCH_SIZE"]),
        },
        "confirmedTcp": {
            "kafkaChannelBufferSize": int(environment["AIRGAP_TEST_ACK_KAFKA_POLL_SIZE"]),
            "batchSize": int(environment["AIRGAP_TEST_ACK_BATCH_SIZE"]),
            "tcpAckMode": int(environment["AIRGAP_TEST_TCP_ACK_MODE"]),
            "tcpAckMaxInFlight": int(environment["AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT"]),
        },
        "udp": udp,
    })
    destination = Path(path)
    destination.parent.mkdir(parents=True, exist_ok=True)
    temporary = None
    try:
        with tempfile.NamedTemporaryFile(mode="w", dir=destination.parent, delete=False) as output:
            temporary = Path(output.name)
            json.dump(document, output, indent=2)
            output.write("\n")
        os.replace(temporary, destination)
    finally:
        if temporary is not None and temporary.exists():
            temporary.unlink()


def main(args):
    if len(args) == 2 and args[0] == "save":
        save(args[1], os.environ)
    elif len(args) == 3 and args[0] == "load" and args[2] in ("0", "1"):
        document = load(args[1], args[2] == "1")
        values = [document[name][key] for name in ("legacyTcp", "confirmedTcp") for key in PROFILE_FIELDS[name]]
        values += [document["udp"][key] for key in PROFILE_FIELDS["udp"]] if document["udp"] is not None else ["-"] * 4
        print(" ".join(map(str, values)))
    else:
        raise ValueError("usage: calibration-file.py save PATH | load PATH REQUIRE_UDP(0|1)")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"Calibration file error: {error}", file=sys.stderr)
        sys.exit(1)
