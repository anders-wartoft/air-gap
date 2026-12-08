import contextlib
import copy
import hashlib
import io
import json
import tempfile
import unittest
from pathlib import Path

import verify_log_chain as verifier


SERVICE_NAME = "airgap-test"
INSTANCE_ID = "test-instance"
PROCESS_START = 1_700_000_000_000_000_000
ALGORITHM = "SHA256"
SEGMENT = "segment-1"


def genesis() -> bytes:
    return hashlib.sha256(
        verifier.CHAIN_DOMAIN
        + b"\x00genesis\x00"
        + SERVICE_NAME.encode()
        + b"\x00"
        + INSTANCE_ID.encode()
        + b"\x00"
        + PROCESS_START.to_bytes(8, "big")
    ).digest()


def make_record(
    seq: int, body: str, previous: bytes, restart: bool = False
) -> tuple[dict, bytes]:
    payload_hash = hashlib.sha256(body.encode()).digest()
    severity_text = b"INFO"
    time_unix_nano = PROCESS_START + seq
    chain = hashlib.sha256(
        verifier.CHAIN_DOMAIN
        + b"\x00"
        + previous
        + seq.to_bytes(8, "big")
        + time_unix_nano.to_bytes(8, "big")
        + (9).to_bytes(4, "big")
        + len(severity_text).to_bytes(4, "big")
        + severity_text
        + payload_hash
    ).digest()
    attributes = [
        {"key": "airgap.log.hash.alg", "value": {"stringValue": ALGORITHM}},
        {"key": "airgap.log.hash", "value": {"stringValue": payload_hash.hex()}},
        {"key": "airgap.log.seq", "value": {"intValue": str(seq)}},
        {"key": "airgap.log.run.id", "value": {"stringValue": "run-1"}},
        {"key": "airgap.log.segment.id", "value": {"stringValue": SEGMENT}},
        {"key": "airgap.log.chain.prev", "value": {"stringValue": previous.hex()}},
        {"key": "airgap.log.chain", "value": {"stringValue": chain.hex()}},
    ]
    if restart:
        attributes.extend([
            {
                "key": "airgap.log.chain.restart",
                "value": {"boolValue": True},
            },
            {
                "key": "airgap.log.process.start_unix_nano",
                "value": {"intValue": str(PROCESS_START)},
            },
        ])
    return {
        "resourceLogs": [{
            "resource": {"attributes": [
                {"key": "service.name", "value": {"stringValue": SERVICE_NAME}},
                {"key": "service.instance.id", "value": {"stringValue": INSTANCE_ID}},
            ]},
            "scopeLogs": [{
                "logRecords": [{
                    "timeUnixNano": str(time_unix_nano),
                    "severityNumber": 9,
                    "severityText": "INFO",
                    "attributes": attributes,
                    "body": {"stringValue": body},
                }],
            }],
        }],
    }, chain


def write_export(records: list[dict]) -> Path:
    temporary = tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", delete=False)
    with temporary:
        for record in records:
            temporary.write(json.dumps(record) + "\n")
    return Path(temporary.name)


class ChainRestartTests(unittest.TestCase):
    def test_valid_restart_checks_segment_genesis(self) -> None:
        record, _ = make_record(4, "segment start", genesis(), restart=True)
        path = write_export([record])
        self.addCleanup(path.unlink, missing_ok=True)

        with contextlib.redirect_stdout(io.StringIO()):
            verifier.verify(str(path))

    def test_restart_marker_cannot_hide_an_edited_previous_record(self) -> None:
        first, original_chain = make_record(4, "original event", genesis(), restart=True)
        second, _ = make_record(5, "next event", original_chain)

        edited_first, _ = make_record(4, "edited event", genesis(), restart=True)
        forged_second = copy.deepcopy(second)
        attributes = forged_second["resourceLogs"][0]["scopeLogs"][0]["logRecords"][0]["attributes"]
        attributes.extend([
            {
                "key": "airgap.log.chain.restart",
                "value": {"boolValue": True},
            },
            {
                "key": "airgap.log.process.start_unix_nano",
                "value": {"intValue": str(PROCESS_START)},
            },
        ])
        path = write_export([edited_first, forged_second])
        self.addCleanup(path.unlink, missing_ok=True)

        with contextlib.redirect_stderr(io.StringIO()), self.assertRaisesRegex(
            verifier.VerificationError, "not the first record"
        ):
            verifier.verify(str(path))

    def test_restart_must_use_recomputed_genesis(self) -> None:
        record, _ = make_record(4, "segment start", b"forged".ljust(32, b"\x00"), restart=True)
        path = write_export([record])
        self.addCleanup(path.unlink, missing_ok=True)

        with contextlib.redirect_stderr(io.StringIO()), self.assertRaisesRegex(
            verifier.VerificationError, "expected segment genesis"
        ):
            verifier.verify(str(path))


if __name__ == "__main__":
    unittest.main()
