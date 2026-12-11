#!/usr/bin/env python3
"""Read and atomically save editable, versioned testcase calibration profiles."""

from datetime import datetime, timezone
import ipaddress
import json
import os
from pathlib import Path
import platform
import socket
import subprocess
import sys
import tempfile


PROFILE_FIELDS = {
    "legacyTcp": {"kafkaChannelBufferSize": 65536, "batchSize": 512},
    "confirmedTcp": {"kafkaChannelBufferSize": 65536, "batchSize": 512,
                     "tcpAckMode": 65535, "tcpAckMaxInFlight": 65535},
    "udp": {"datagramsPerSecond": sys.maxsize, "bytesPerSecond": sys.maxsize,
            "burstDatagrams": 256, "numWorkers": 128},
}


def validate_profile(label, name, profile):
    fields = PROFILE_FIELDS[name]
    if not isinstance(profile, dict) or set(profile) != set(fields):
        raise ValueError(f"{label}: expected exactly {', '.join(fields)}")
    for key, maximum in fields.items():
        value = profile[key]
        if type(value) is not int or not 1 <= value <= maximum:
            raise ValueError(f"{label}.{key}: expected integer 1..{maximum}, got {value!r}")


def validate(document, require_udp=False):
    if not isinstance(document, dict) or set(document) - {"meta"} != {"schemaVersion", *PROFILE_FIELDS}:
        raise ValueError("expected schemaVersion, legacyTcp, confirmedTcp, udp and optional meta; unknown/missing keys are invalid")
    if type(document["schemaVersion"]) is not int or document["schemaVersion"] != 1:
        raise ValueError("unsupported schemaVersion; expected integer 1")
    validate_metadata(document)
    for name in PROFILE_FIELDS:
        profile = document[name]
        if name == "udp" and profile is None:
            if require_udp:
                raise ValueError("selected UDP testcases require a complete udp profile")
            continue
        validate_profile(name, name, profile)
    return document


def validate_metadata(document):
    if "meta" in document:
        meta = document["meta"]
        if not isinstance(meta, dict):
            raise ValueError("meta must be an object")
        for key, value in meta.items():
            if key in ("upstream", "downstream", "runner"):
                if not isinstance(value, dict):
                    raise ValueError(f"meta.{key} must be a machine object")
                for name, field in value.items():
                    if name in ("cores", "ramBytes"):
                        if type(field) is not int or not 1 <= field <= (1 << 63) - 1:
                            raise ValueError(f"meta.{key}.{name} must be a positive integer")
                    elif not isinstance(field, str):
                        raise ValueError(f"meta.{key}.{name} must be a string")
            elif not isinstance(value, str):
                raise ValueError(f"meta.{key} must be a string")


def batch_metadata(environment=None):
    runner = {
        "os": platform.system().lower(),
        "arch": platform.machine(),
    }
    runner.update(hardware_metadata())
    try:
        hostname = socket.gethostname()
        if not hostname:
            raise OSError("hostname is empty")
        runner["hostname"] = hostname
        addresses = socket.getaddrinfo(hostname, None, type=socket.SOCK_DGRAM)
        ips = {ipaddress.ip_address(address[4][0]) for address in addresses}
        usable = sorted((ip for ip in ips if not (
            ip.is_loopback or ip.is_unspecified or ip.is_multicast or ip.is_link_local
        )), key=lambda ip: (ip.version, int(ip)))
        if usable:
            runner["ip"] = str(usable[0])
        else:
            print("Calibration metadata warning: hostname has no usable non-loopback IP address; ip omitted",
                  file=sys.stderr)
    except OSError as error:
        print(f"Calibration metadata warning: hostname/IP lookup failed: {error}", file=sys.stderr)
    meta = {
        "UTC": datetime.now(timezone.utc).isoformat(timespec="seconds").replace("+00:00", "Z"),
        "generator": "calibration-file.py",
        "runner": runner,
    }
    machines_file = (environment or {}).get("AIRGAP_CALIBRATION_MACHINES_FILE")
    if machines_file:
        try:
            machines = json.loads(Path(machines_file).read_text(), object_pairs_hook=unique_keys)
        except OSError as error:
            print(f"Calibration metadata warning: reading endpoint machines: {error}", file=sys.stderr)
        else:
            validate_metadata({"meta": machines})
            if set(machines) - {"upstream", "downstream"}:
                raise ValueError("endpoint machines file expects only upstream/downstream")
            meta.update(machines)
    if not all(side in meta for side in ("upstream", "downstream")):
        print("Calibration metadata warning: endpoint machine information is incomplete; "
              "runner hardware is not substituted for missing endpoints", file=sys.stderr)
    return meta


def proc_value(path, *keys):
    return proc_text_value(Path(path).read_text(), *keys)


def proc_text_value(text, *keys):
    lines = text.splitlines()
    for key in keys:
        for line in lines:
            name, separator, value = line.partition(":")
            if separator and name.strip() == key and value.strip():
                return value.strip()
    raise ValueError(f"missing {'/'.join(keys)}")


def linux_processor(cpuinfo):
    try:
        return proc_text_value(cpuinfo, "model name", "Hardware", "Processor")
    except ValueError:
        implementer = proc_text_value(cpuinfo, "CPU implementer")
        part = proc_text_value(cpuinfo, "CPU part")
        return f"ARM implementer {implementer}, part {part}"


def hardware_metadata():
    meta = {}
    cores = os.cpu_count()
    if cores is not None and cores > 0:
        meta["cores"] = cores
    else:
        print("Calibration metadata warning: CPU count unavailable; cores omitted", file=sys.stderr)
    system = platform.system()
    for field in ("ramBytes", "processor"):
        try:
            if system == "Linux":
                if field == "ramBytes":
                    fields = proc_value("/proc/meminfo", "MemTotal").split()
                    if len(fields) != 2 or fields[1] != "kB":
                        raise ValueError("expected MemTotal in kB")
                    value = str(int(fields[0]) * 1024)
                else:
                    value = linux_processor(Path("/proc/cpuinfo").read_text())
            elif system == "Darwin":
                key = "hw.memsize" if field == "ramBytes" else "machdep.cpu.brand_string"
                value = subprocess.run(
                    ["/usr/sbin/sysctl", "-n", key], capture_output=True, text=True,
                    check=True, timeout=2,
                ).stdout.strip()
            else:
                raise ValueError(f"hardware metadata is unsupported on {system}")
            if not value or (field == "ramBytes" and int(value) <= 0):
                raise ValueError(f"invalid {field}: {value!r}")
            meta[field] = int(value) if field == "ramBytes" else value
            if field == "ramBytes":
                meta["RAM"] = f"{int(value) / (1 << 30):.2f} GiB"
        except (OSError, ValueError, subprocess.SubprocessError) as error:
            print(f"Calibration metadata warning: reading {field}: {error}; field omitted", file=sys.stderr)
    return meta


def capture_machines(path, project, compose_file):
    machines = {}
    script = (
        'set -e; cat /proc/sys/kernel/hostname; uname -m; nproc; '
        'printf "\\n__MEMINFO__\\n"; cat /proc/meminfo; '
        'printf "\\n__CPUINFO__\\n"; cat /proc/cpuinfo'
    )
    for side in ("upstream", "downstream"):
        try:
            output = subprocess.run(
                ["docker", "compose", "-p", project, "-f", compose_file,
                 "exec", "-T", side, "sh", "-c", script],
                capture_output=True, text=True, check=True, timeout=15,
            ).stdout
            identity, rest = output.split("\n__MEMINFO__\n", 1)
            meminfo, cpuinfo = rest.split("\n__CPUINFO__\n", 1)
            hostname, arch, cores = identity.strip().splitlines()
            fields = proc_text_value(meminfo, "MemTotal").split()
            if len(fields) != 2 or fields[1] != "kB":
                raise ValueError("expected MemTotal in kB")
            ram = int(fields[0]) * 1024
            machines[side] = {
                "hostname": hostname, "os": "linux", "arch": arch,
                "cores": int(cores), "ramBytes": ram, "RAM": f"{ram / (1 << 30):.2f} GiB",
                "scope": "container",
            }
            try:
                machines[side]["processor"] = linux_processor(cpuinfo)
            except ValueError as error:
                print(f"Calibration metadata warning: {side} processor: {error}; field omitted",
                      file=sys.stderr)
            validate_metadata({"meta": {side: machines[side]}})
        except (OSError, ValueError, subprocess.SubprocessError) as error:
            machines.pop(side, None)
            print(f"Calibration metadata warning: capturing {side} machine: {error}; field omitted",
                  file=sys.stderr)
    write_document(path, machines)


def unique_keys(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate JSON key: {key}")
        result[key] = value
    return result


def profile_values(topic, name, profile):
    """Return a successful version 2 profile's values, or None for failed/skipped."""
    if not isinstance(profile, dict) or profile.get("status") not in ("success", "failed", "skipped"):
        raise ValueError(f"topic {topic}: {name}: expected status success, failed or skipped")
    if profile["status"] != "success":
        if not isinstance(profile.get("reason"), str) or not profile["reason"]:
            raise ValueError(f"topic {topic}: {name}: a {profile['status']} profile needs a reason")
        return None
    if not isinstance(profile.get("values"), dict):
        raise ValueError(f"topic {topic}: {name}: a successful profile needs values")
    return profile["values"]


def from_version_two(document, require_udp):
    """Select the byte-ordered first topic that has every required profile."""
    if set(document) - {"meta"} != {"schemaVersion", "topics"} or not isinstance(document["topics"], dict):
        raise ValueError("schemaVersion 2 expects schemaVersion, topics and optional meta")
    validate_metadata(document)
    required = [*PROFILE_FIELDS] if require_udp else ["legacyTcp", "confirmedTcp"]
    candidates = []
    for topic in sorted(document["topics"], key=lambda name: name.encode()):
        profiles = document["topics"][topic]
        if not isinstance(profiles, dict) or set(profiles) != set(PROFILE_FIELDS):
            raise ValueError(f"topic {topic}: expected exactly {', '.join(PROFILE_FIELDS)}")
        values = {name: profile_values(topic, name, profiles[name]) for name in PROFILE_FIELDS}
        for name, profile in values.items():
            if profile is not None:
                validate_profile(f"topic {topic}: {name}", name, profile)
        candidates.append((topic, values))
    for topic, values in candidates:
        if all(values[name] is not None for name in required):
            print(f"Calibration file: using topic {topic}", file=sys.stderr)
            result = dict(schemaVersion=1, **values)
            if "meta" in document:
                result["meta"] = document["meta"]
            return validate(result, require_udp)
    raise ValueError(f"no topic has successful {', '.join(required)} profiles")


def load(path, require_udp=False):
    document = json.loads(Path(path).read_text(), object_pairs_hook=unique_keys)
    if isinstance(document, dict) and document.get("schemaVersion") == 2 and type(document["schemaVersion"]) is int:
        return from_version_two(document, require_udp)
    return validate(document, require_udp)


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
    document["meta"] = batch_metadata(environment)
    validate_metadata(document)
    write_document(path, document)


def write_document(path, document):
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
    elif len(args) == 4 and args[0] == "capture-machines":
        capture_machines(*args[1:])
    else:
        raise ValueError("usage: calibration-file.py save PATH | load PATH REQUIRE_UDP(0|1) | "
                         "capture-machines PATH PROJECT COMPOSE_FILE")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"Calibration file error: {error}", file=sys.stderr)
        sys.exit(1)
