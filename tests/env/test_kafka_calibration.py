import importlib.util
from datetime import datetime, timezone
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch


HERE = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("kafka_calibration", HERE / "lib/kafka-calibration.py")
calibration = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(calibration)
FILE_SPEC = importlib.util.spec_from_file_location("calibration_file", HERE / "lib/calibration-file.py")
calibration_file = importlib.util.module_from_spec(FILE_SPEC)
FILE_SPEC.loader.exec_module(calibration_file)


class KafkaCalibrationTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def trial(self, poll, batch, repeat, eps, **changes):
        path = self.root / f"u{poll}-d{batch}-r{repeat}" / "tc52.fixture" / "tcp"
        path.mkdir(parents=True)
        measured = round(eps * 10)
        summary = dict(delivered_eps=eps, source_acknowledged=measured + 100, total_delivered=measured + 100,
                       measured_records=measured, outstanding=0, measurement_seconds=10, p99_latency_ms=25)
        summary.update(changes)
        (path / "summary.json").write_text(json.dumps(summary))
        (path / "driver-exit.txt").write_text("0\n")
        return path

    def ack_trial(self, poll, batch, mode, repeat, eps, window=256, **changes):
        path = self.trial(poll, batch, repeat, eps, **changes)
        directory = self.root / f"a{mode}-u{poll}-d{batch}-w{window}-r{repeat}"
        path.parents[1].rename(directory)
        return directory / "tc52.fixture/tcp"

    def run_progress_calibration(self, fail_trial=None, repeats="2", modes="32,128"):
        directory = self.root / "project/tests/env"
        (directory / "lib").mkdir(parents=True)
        shutil.copy2(HERE / "calibrate-test-kafka.sh", directory)
        for name in ("kafka-calibration.sh", "kafka-calibration.py", "calibration-file.py"):
            shutil.copy2(HERE / "lib" / name, directory / "lib")
        (directory / "lib/docker-test.sh").write_text("")
        (directory / "tc52-kafka-transport-stress-test.sh").write_text(
            'set -e\n'
            'printf "trial\\n" >> "$FAKE_CALLS"\n'
            'if [[ "$(wc -l < "$FAKE_CALLS" | tr -d " ")" == "${FAIL_TRIAL:-}" ]]; then exit 1; fi\n'
            'mkdir -p "$AIRGAP_TEST_LOG_DIR/tc52.fixture/tcp"\n'
            'printf \'{"delivered_eps":1000,"measurement_seconds":10,"source_acknowledged":10100,'
            '"total_delivered":10100,"measured_records":10000,"outstanding":0,"p99_latency_ms":25}\\n\' '
            '> "$AIRGAP_TEST_LOG_DIR/tc52.fixture/tcp/summary.json"\n'
            'printf "0\\n" > "$AIRGAP_TEST_LOG_DIR/tc52.fixture/tcp/driver-exit.txt"\n'
            'printf \'{"upstream":{"hostname":"u-host","cores":20},"downstream":{"hostname":"d-host","cores":8}}\\n\' '
            '> "$TC52_MACHINE_METADATA_FILE"\n'
        )
        binaries = self.root / "stubs"
        binaries.mkdir()
        for name, body in (("docker", 'printf "amd64\\n"\n'), ("go", "exit 0\n")):
            executable = binaries / name
            executable.write_text("#!/usr/bin/env bash\n" + body)
            executable.chmod(0o755)
        environment = dict(os.environ, PATH=f"{binaries}:{os.environ['PATH']}",
                           FAKE_CALLS=str(self.root / "calls"), KAFKA_CALIBRATION_UPSTREAM="32",
                           KAFKA_CALIBRATION_DOWNSTREAM="32,128", KAFKA_CALIBRATION_ACK_MODES=modes,
                           KAFKA_CALIBRATION_ACK_WINDOWS="256,512", KAFKA_CALIBRATION_REPEATS=repeats,
                           KAFKA_CALIBRATION_DURATION="10", KAFKA_CALIBRATION_WARMUP="0")
        environment.pop("KAFKA_CALIBRATION_ACK_WINDOW", None)
        environment.pop("FAIL_TRIAL", None)
        if fail_trial is not None:
            environment["FAIL_TRIAL"] = str(fail_trial)
        return subprocess.run(
            ["bash", str(directory / "calibrate-test-kafka.sh"), str(self.root / "results")],
            env=environment, capture_output=True, text=True, timeout=15,
        )

    def test_progress_counts_both_stages_all_dimensions_and_repetitions(self):
        result = self.run_progress_calibration()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        percentages = re.findall(r"(\d+,\d)% Kafka calibration complete", result.stdout)
        self.assertEqual(percentages, [f"{number},0" for number in range(0, 101, 5)])
        confirmed = next(line for line in result.stdout.splitlines() if line.startswith("Confirmed TCP calibration:"))
        self.assertIn("20,0% Kafka calibration complete", confirmed)
        self.assertTrue((self.root / "results/calibration.json").is_file())
        meta = json.loads((self.root / "results/calibration.json").read_text())["meta"]
        self.assertEqual(meta["upstream"]["cores"], 20)
        self.assertEqual(meta["downstream"]["hostname"], "d-host")

    def test_failed_trial_is_not_counted_as_complete(self):
        result = self.run_progress_calibration(fail_trial=2, repeats="1", modes="32")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        percentages = re.findall(r"(\d+,\d)% Kafka calibration complete", result.stdout)
        self.assertEqual(percentages, ["0,0", "16,6"])
        self.assertFalse((self.root / "results/calibration.json").exists())

    def test_selects_smallest_settings_within_five_percent_of_fastest_median(self):
        for poll, batch, rates in [(32, 32, [960, 960, 50]), (32, 128, [1000, 1000, 2000]),
                                  (128, 32, [1100, 900, 1000]), (128, 128, [1200, 800, 900])]:
            for repeat, eps in enumerate(rates, 1):
                self.trial(poll, batch, repeat, eps)
        selected = calibration.recommend(self.root, [32, 128], [32, 128], 3, 10)
        self.assertEqual(selected[:2], (32, 32))
        self.assertEqual((self.root / "upstream.properties").read_text(), "kafkaChannelBufferSize=32\n")
        self.assertEqual((self.root / "downstream.properties").read_text(), "batchSize=32\n")

    def test_rejects_loss_invalid_throughput_and_incomplete_workloads(self):
        for changes in (dict(total_delivered=999, outstanding=1), dict(delivered_eps=float("nan")),
                        dict(delivered_eps=0), dict(errors="corruption"), dict(measurement_seconds=9),
                        dict(measured_records=0), dict(p99_latency_ms=None), dict(delivered_eps=1234),
                        dict(outstanding=False)):
            with self.subTest(changes=changes), tempfile.TemporaryDirectory() as directory:
                root = self.root
                self.root = Path(directory)
                try:
                    self.trial(32, 32, 1, 1000, **changes)
                    with self.assertRaises(ValueError):
                        calibration.recommend(self.root, [32], [32], 1, 10)
                    self.assertFalse((self.root / "upstream.properties").exists())
                finally:
                    self.root = root

    def test_rejects_failed_driver_and_missing_repetition_without_recommendation(self):
        path = self.trial(32, 32, 1, 1000)
        (path / "driver-exit.txt").write_text("1\n")
        with self.assertRaises(ValueError):
            calibration.recommend(self.root, [32], [32], 1, 10)
        (path / "driver-exit.txt").write_text("0\n")
        with self.assertRaises(ValueError):
            calibration.recommend(self.root, [32], [32], 2, 10)
        self.assertFalse((self.root / "downstream.properties").exists())

    def test_existing_results_are_not_overwritten(self):
        recommendation = self.root / "upstream.properties"
        recommendation.write_text("kafkaChannelBufferSize=32\n")
        environment = dict(os.environ, KAFKA_CALIBRATION_UPSTREAM="4", KAFKA_CALIBRATION_DOWNSTREAM="32",
                           KAFKA_CALIBRATION_REPEATS="1", KAFKA_CALIBRATION_DURATION="1",
                           KAFKA_CALIBRATION_WARMUP="0")
        result = subprocess.run(["bash", str(HERE / "calibrate-test-kafka.sh"), str(self.root)],
                                env=environment, capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("fresh results directory", result.stderr)
        self.assertEqual(recommendation.read_text(), "kafkaChannelBufferSize=32\n")

    def test_positive_ack_selection_has_no_legacy_competitor(self):
        for poll, batch, mode, rate in (
                (32, 32, 32, 500), (32, 32, 128, 1000), (32, 128, 32, 600), (32, 128, 128, 900),
                (128, 32, 32, 1020), (128, 32, 128, 1100), (128, 128, 32, 1080), (128, 128, 128, 1150)):
            self.ack_trial(poll, batch, mode, 1, rate)
        selected = calibration.recommend_ack(self.root, [32, 128], [32, 128], [32, 128], 1, 10, [256])
        self.assertEqual(selected[:4], (128, 32, 128, 256))
        self.assertIn("tcpAckMode=128", (self.root / "confirmed.properties").read_text())
        with self.assertRaisesRegex(ValueError, "positive ACK"):
            calibration.recommend_ack(self.root, [32], [32], [0, 128], 1, 10, [256])

    def test_confirmed_buffer_is_selected_independently_of_legacy_winner(self):
        root = self.root
        self.root = root / "legacy"
        for batch, rate in ((128, 80000), (512, 90000)):
            for repeat in (1, 2):
                self.trial(512, batch, repeat, rate)
        legacy = calibration.recommend(self.root, [512], [128, 512], 2, 10)
        self.assertEqual(legacy[1], 512)
        self.root = root / "confirmed"
        for batch, mode, rates in ((128, 32, [26000, 25000]), (128, 128, [25800, 25200]),
                                   (512, 32, [12400, 12500]), (512, 128, [12300, 12500])):
            for repeat, rate in enumerate(rates, 1):
                self.ack_trial(512, batch, mode, repeat, rate)
        selected = calibration.recommend_ack(self.root, [512], [128, 512], [32, 128], 2, 10, [256])
        self.assertEqual(selected[:4], (512, 128, 32, 256))
        self.assertIn("batchSize=128\n", (self.root / "confirmed.properties").read_text())
        self.assertEqual(len((self.root / "ack-comparison.csv").read_text().splitlines()), 5)
        result = subprocess.run(
            ["python3", str(HERE / "lib/kafka-calibration.py"), "--ack", str(self.root),
             "512", "128,512", "32,128", "2", "10", "256"],
            capture_output=True, text=True, timeout=10,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("batchSize=128", result.stdout)

    def test_confirmed_selection_requires_all_buffer_candidates_and_repetitions(self):
        self.ack_trial(512, 128, 32, 1, 26000)
        with self.assertRaises(ValueError):
            calibration.recommend_ack(self.root, [512], [128, 512], [32], 1, 10, [256])
        self.ack_trial(512, 512, 32, 1, 12400, outstanding=1)
        with self.assertRaises(ValueError):
            calibration.recommend_ack(self.root, [512], [128, 512], [32], 1, 10, [256])
        with self.assertRaises(ValueError):
            calibration.recommend_ack(self.root, [512], [128], [32], 2, 10, [256])
        self.assertFalse((self.root / "confirmed.properties").exists())
        self.assertFalse((self.root / "ack-comparison.csv").exists())

    def test_window_sweep_selects_and_exports_smallest_window_near_fastest(self):
        for window, rate in ((256, 15000), (1024, 40000), (4096, 42000)):
            for repeat in (1, 2):
                self.ack_trial(512, 128, 32, repeat, rate, window=window)
        selected = calibration.recommend_ack(self.root, [512], [128], [32], 2, 10, [256, 1024, 4096])
        self.assertEqual(selected[:4], (512, 128, 32, 1024))
        self.assertIn("tcpAckMaxInFlight=1024\n", (self.root / "confirmed.properties").read_text())
        self.assertIn("512,128,32,4096,42000", (self.root / "ack-comparison.csv").read_text())
        result = subprocess.run(
            ["python3", str(HERE / "lib/kafka-calibration.py"), "--ack", str(self.root),
             "512", "128", "32", "2", "10", "256,1024,4096"],
            capture_output=True, text=True, timeout=10,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("tcpAckMaxInFlight=1024", result.stdout)

    def test_window_preference_precedes_ack_batch_and_missing_window_aborts(self):
        for window, mode, rate in ((256, 32, 900), (256, 128, 1080), (1024, 32, 1100), (1024, 128, 1120)):
            self.ack_trial(512, 128, mode, 1, rate, window=window)
        selected = calibration.recommend_ack(self.root, [512], [128], [32, 128], 1, 10, [256, 1024])
        self.assertEqual(selected[:4], (512, 128, 128, 256))
        (self.root / "confirmed.properties").unlink()
        (self.root / "ack-comparison.csv").unlink()
        with self.assertRaises(ValueError):
            calibration.recommend_ack(self.root, [512], [128], [32, 128], 1, 10, [256, 1024, 4096])
        self.assertFalse((self.root / "confirmed.properties").exists())
        self.assertFalse((self.root / "ack-comparison.csv").exists())
        for windows in ([], [0], [65536], [True]):
            with self.subTest(windows=windows), self.assertRaisesRegex(ValueError, "in-flight windows"):
                calibration.recommend_ack(self.root, [512], [128], [32], 1, 10, windows)

    def test_script_rejects_invalid_window_lists_and_preserves_single_window_override(self):
        environment = dict(os.environ)
        environment.pop("KAFKA_CALIBRATION_ACK_WINDOWS", None)
        environment.pop("KAFKA_CALIBRATION_ACK_WINDOW", None)
        invalid = [dict(KAFKA_CALIBRATION_ACK_WINDOWS=value)
                   for value in ("", "0", "256,256", "1024,256", "65536", "1,2,3,4,5,6,7")]
        invalid += [dict(KAFKA_CALIBRATION_ACK_WINDOW="256,1024"),
                    dict(KAFKA_CALIBRATION_ACK_WINDOW="256", KAFKA_CALIBRATION_ACK_WINDOWS="256,1024")]
        destination = self.root / "not-created"
        for settings in invalid:
            with self.subTest(settings=settings):
                result = subprocess.run(
                    ["bash", str(HERE / "calibrate-test-kafka.sh"), str(destination)],
                    env=dict(environment, **settings), capture_output=True, text=True, timeout=10,
                )
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertIn("window", result.stderr.lower())
                self.assertFalse(destination.exists())
        result = subprocess.run(
            ["bash", str(HERE / "calibrate-test-kafka.sh"), str(self.root)],
            env=dict(environment, KAFKA_CALIBRATION_ACK_WINDOW="1024"),
            capture_output=True, text=True, timeout=10,
        )
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("fresh results directory", result.stderr)

    def test_editable_calibration_validation_and_duplicate_keys(self):
        document = dict(schemaVersion=1, legacyTcp=dict(kafkaChannelBufferSize=32, batchSize=128),
                        confirmedTcp=dict(kafkaChannelBufferSize=512, batchSize=128, tcpAckMode=64, tcpAckMaxInFlight=256),
                        udp=dict(numWorkers=2, burstDatagrams=32, bytesPerSecond=14000000, datagramsPerSecond=10000))
        path = self.root / "calibration.json"
        path.write_text(json.dumps(document))
        self.assertEqual(calibration_file.load(path, True), document)
        command = subprocess.run(["python3", str(HERE / "lib/calibration-file.py"), "load", str(path), "1"],
                                 capture_output=True, text=True, timeout=10)
        self.assertEqual(command.stdout.strip(), "32 128 512 128 64 256 10000 14000000 32 2")
        for invalid in (0, -1, True, 65536, "32", 32.5):
            with self.subTest(mode=invalid):
                document["confirmedTcp"]["tcpAckMode"] = invalid
                with self.assertRaises(ValueError):
                    calibration_file.validate(document)
        path.write_text('{"schemaVersion":1,"schemaVersion":1}')
        with self.assertRaisesRegex(ValueError, "duplicate"):
            calibration_file.load(path)

    def test_version_two_results_use_first_topic_with_required_profiles(self):
        def ok(**values):
            return dict(status="success", values=values)
        legacy = ok(kafkaChannelBufferSize=32, batchSize=128)
        confirmed = ok(kafkaChannelBufferSize=512, batchSize=128, tcpAckMode=32, tcpAckMaxInFlight=256)
        udp = ok(datagramsPerSecond=10000, bytesPerSecond=14000000, burstDatagrams=32, numWorkers=2)
        failed = dict(status="failed", reason="records were missing")
        document = dict(schemaVersion=2, meta=dict(created="2026-12-11T10:33:43Z", hostname="upstream-1"), topics={
            "b": dict(legacyTcp=legacy, confirmedTcp=confirmed, udp=udp),
            "a": dict(legacyTcp=failed, confirmedTcp=confirmed, udp=udp),
            # Byte ordering puts "B" before "a" and "b".
            "B": dict(legacyTcp=legacy, confirmedTcp=confirmed, udp=dict(status="skipped", reason="legacy failed")),
        })
        path = self.root / "calibration.partial.json"
        path.write_text(json.dumps(document))
        kafka_only = calibration_file.load(path)
        self.assertIsNone(kafka_only["udp"])
        self.assertEqual(kafka_only["legacyTcp"], legacy["values"])
        self.assertEqual(kafka_only["meta"], document["meta"])
        command = subprocess.run(["python3", str(HERE / "lib/calibration-file.py"), "load", str(path), "1"],
                                 capture_output=True, text=True, timeout=10)
        self.assertEqual(command.returncode, 0, command.stderr)
        self.assertEqual(command.stdout.strip(), "32 128 512 128 32 256 10000 14000000 32 2")
        self.assertIn("topic b", command.stderr)
        for invalid in (None, [], "host", {"hostname": 1}, {"hostname": None}):
            with self.subTest(meta=invalid):
                document["meta"] = invalid
                path.write_text(json.dumps(document))
                with self.assertRaisesRegex(ValueError, "meta"):
                    calibration_file.load(path, True)
        del document["meta"]
        path.write_text(json.dumps(document))
        self.assertEqual(calibration_file.load(path, True)["udp"], udp["values"])
        document["topics"]["b"]["udp"] = failed
        path.write_text(json.dumps(document))
        with self.assertRaisesRegex(ValueError, "no topic"):
            calibration_file.load(path, True)
        for broken in (dict(status="success"), dict(status="done", values={}), dict(status="failed"),
                       dict(status="success", values=dict(kafkaChannelBufferSize=0, batchSize=1))):
            with self.subTest(profile=broken):
                document["topics"]["b"]["legacyTcp"] = broken
                path.write_text(json.dumps(document))
                with self.assertRaises(ValueError):
                    calibration_file.load(path)

    def test_failed_save_preserves_existing_file_and_removes_temporary_file(self):
        path = self.root / "calibration.json"
        path.write_text("existing calibration\n")
        environment = dict(AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="32", AIRGAP_DOWNSTREAM_BATCH_SIZE="128",
                           AIRGAP_TEST_ACK_KAFKA_POLL_SIZE="512", AIRGAP_TEST_ACK_BATCH_SIZE="128",
                           AIRGAP_TEST_TCP_ACK_MODE="32", AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT="256",
                           AIRGAP_TEST_UDP_PACING="10000,3000000000,32", AIRGAP_TEST_NUM_WORKERS="2")
        with patch.object(calibration_file.os, "replace", side_effect=OSError("replace denied")):
            with self.assertRaisesRegex(OSError, "replace denied"):
                calibration_file.save(path, environment)
        self.assertEqual(path.read_text(), "existing calibration\n")
        self.assertEqual(list(self.root.iterdir()), [path])
        environment["AIRGAP_TEST_TCP_ACK_MODE"] = "0"
        with self.assertRaises(ValueError):
            calibration_file.save(path, environment)
        self.assertEqual(path.read_text(), "existing calibration\n")
        environment["AIRGAP_TEST_TCP_ACK_MODE"] = "32"
        calibration_file.save(path, environment)
        document = calibration_file.load(path, True)
        self.assertEqual(document["udp"]["bytesPerSecond"], 3000000000)
        meta = document["meta"]
        created = datetime.fromisoformat(meta["UTC"].replace("Z", "+00:00"))
        self.assertTrue(meta["UTC"].endswith("Z"))
        self.assertLess(abs((datetime.now(timezone.utc) - created).total_seconds()), 10)
        runner = meta["runner"]
        self.assertTrue(runner["hostname"])
        self.assertTrue(runner["os"])
        self.assertTrue(runner["arch"])
        self.assertGreater(runner["cores"], 0)
        self.assertGreater(runner["ramBytes"], 0)
        self.assertTrue(runner["processor"])
        command = subprocess.run(["python3", str(HERE / "lib/calibration-file.py"), "load", str(path), "1"],
                                 capture_output=True, text=True, timeout=10)
        self.assertEqual(command.returncode, 0, command.stderr)
        self.assertEqual(command.stdout.strip(), "32 128 512 128 32 256 10000 3000000000 32 2")
        for invalid in (None, [], {"created": 123}, {"hostname": None}):
            with self.subTest(meta=invalid), self.assertRaisesRegex(ValueError, "meta"):
                calibration_file.validate(dict(document, meta=invalid))
        document["unexpected"] = 1
        with self.assertRaises(ValueError):
            calibration_file.validate(document)

    def test_batch_metadata_prefers_ipv4_and_reports_lookup_failures(self):
        def address(ip):
            return (0, 0, 0, "", (ip, 0))
        with patch.object(calibration_file.socket, "gethostname", return_value="runner-1"), \
                patch.object(calibration_file.socket, "getaddrinfo", return_value=[
                    address("::1"), address("2001:db8::1"), address("192.0.2.10"), address("127.0.0.1")]):
            meta = calibration_file.batch_metadata()
        self.assertEqual(meta["runner"]["hostname"], "runner-1")
        self.assertEqual(meta["runner"]["ip"], "192.0.2.10")
        with patch.object(calibration_file.socket, "gethostname", return_value="runner-1"), \
                patch.object(calibration_file.socket, "getaddrinfo", return_value=[address("2001:db8::1")]):
            self.assertEqual(calibration_file.batch_metadata()["runner"]["ip"], "2001:db8::1")
        for addresses in ([address("127.0.0.1")], OSError("lookup unavailable")):
            with self.subTest(addresses=addresses), \
                    patch.object(calibration_file.socket, "gethostname", return_value="runner-1"), \
                    patch.object(calibration_file.socket, "getaddrinfo") as lookup, \
                    patch.object(calibration_file.sys, "stderr", new_callable=io.StringIO) as errors:
                if isinstance(addresses, OSError):
                    lookup.side_effect = addresses
                else:
                    lookup.return_value = addresses
                meta = calibration_file.batch_metadata()
                self.assertNotIn("ip", meta["runner"])
                self.assertEqual(meta["runner"]["hostname"], "runner-1")
                self.assertIn("warning", errors.getvalue())

    def test_hardware_metadata_linux_and_macos(self):
        for system, cpuinfo, processor in (
            ("Linux", "processor: 0\nmodel name: Lab CPU\n", "Lab CPU"),
            ("Linux", "processor: 0\nHardware: Lab ARM\n", "Lab ARM"),
            ("Linux", "processor: 0\nCPU implementer: 0x61\nCPU part: 0x000\n", "ARM implementer 0x61, part 0x000"),
            ("Darwin", "", "Apple M4"),
        ):
            def read_text(path):
                return "MemFree: 1 kB\nMemTotal: 16777216 kB\n" if str(path) == "/proc/meminfo" else cpuinfo
            def sysctl(command, **kwargs):
                self.assertEqual(kwargs["timeout"], 2)
                return subprocess.CompletedProcess(command, 0, "17179869184\n" if command[-1] == "hw.memsize" else "Apple M4\n")
            with self.subTest(system=system, processor=processor), \
                    patch.object(calibration_file.platform, "system", return_value=system), \
                    patch.object(calibration_file.os, "cpu_count", return_value=10), \
                    patch.object(calibration_file.Path, "read_text", read_text), \
                    patch.object(calibration_file.subprocess, "run", side_effect=sysctl):
                self.assertEqual(calibration_file.hardware_metadata(), {
                    "cores": 10, "ramBytes": 17179869184, "RAM": "16.00 GiB", "processor": processor,
                })

    def test_hardware_metadata_warns_and_preserves_available_fields(self):
        for memory in ("MemTotal: 0 kB", "MemTotal: -1 kB", "MemTotal: 1 MB", "MemFree: 1 kB"):
            def read_text(path):
                return memory if str(path) == "/proc/meminfo" else "model name: Lab CPU\n"
            with self.subTest(memory=memory), \
                    patch.object(calibration_file.platform, "system", return_value="Linux"), \
                    patch.object(calibration_file.os, "cpu_count", return_value=2), \
                    patch.object(calibration_file.Path, "read_text", read_text), \
                    patch.object(calibration_file.sys, "stderr", new_callable=io.StringIO) as errors:
                self.assertEqual(calibration_file.hardware_metadata(), {"cores": 2, "processor": "Lab CPU"})
                self.assertIn("ramBytes", errors.getvalue())
        with patch.object(calibration_file.platform, "system", return_value="Darwin"), \
                patch.object(calibration_file.os, "cpu_count", return_value=None), \
                patch.object(calibration_file.subprocess, "run", side_effect=subprocess.TimeoutExpired("sysctl", 2)), \
                patch.object(calibration_file.sys, "stderr", new_callable=io.StringIO) as errors:
            self.assertEqual(calibration_file.hardware_metadata(), {})
            for name in ("cores", "ramBytes", "processor"):
                self.assertIn(name, errors.getvalue())

    def test_capture_and_save_distinct_endpoint_machines(self):
        machines_path = self.root / "machines.json"
        def capture(command, **kwargs):
            side = command[8]
            self.assertIn(side, ("upstream", "downstream"))
            self.assertEqual(command[:3], ["docker", "compose", "-p"])
            self.assertEqual(kwargs["timeout"], 15)
            output = (f"{side}-host\nx86_64\n{20 if side == 'upstream' else 8}\n"
                      "\n__MEMINFO__\nMemTotal: 67108864 kB\n"
                      f"\n__CPUINFO__\nprocessor: 0\nmodel name: {side} CPU\n")
            return subprocess.CompletedProcess(command, 0, output)
        with patch.object(calibration_file.subprocess, "run", side_effect=capture):
            calibration_file.capture_machines(machines_path, "test-project", "compose.yml")
        meta = calibration_file.batch_metadata({"AIRGAP_CALIBRATION_MACHINES_FILE": str(machines_path)})
        self.assertEqual(meta["upstream"]["cores"], 20)
        self.assertEqual(meta["downstream"]["cores"], 8)
        self.assertEqual(meta["upstream"]["processor"], "upstream CPU")
        self.assertEqual(meta["downstream"]["hostname"], "downstream-host")
        self.assertEqual(meta["upstream"]["RAM"], "64.00 GiB")
        calibration_file.validate_metadata({"meta": meta})
        for invalid in (
            {"upstream": None}, {"downstream": "host"}, {"upstream": {"cores": True}},
            {"upstream": {"cores": 1.5}}, {"upstream": {"cores": 0}},
            {"downstream": {"ramBytes": "64GB"}}, {"downstream": {"RAM": 64}},
        ):
            with self.subTest(meta=invalid), self.assertRaisesRegex(ValueError, "meta"):
                calibration_file.validate_metadata({"meta": invalid})

    def test_capture_failure_does_not_substitute_runner_hardware(self):
        machines_path = self.root / "machines.json"
        with patch.object(calibration_file.subprocess, "run", side_effect=OSError("Docker unavailable")), \
                patch.object(calibration_file.sys, "stderr", new_callable=io.StringIO) as errors:
            calibration_file.capture_machines(machines_path, "test-project", "compose.yml")
            meta = calibration_file.batch_metadata({"AIRGAP_CALIBRATION_MACHINES_FILE": str(machines_path)})
            self.assertNotIn("upstream", meta)
            self.assertNotIn("downstream", meta)
            self.assertIn("runner", meta)
            self.assertIn("capturing upstream", errors.getvalue())
            self.assertIn("capturing downstream", errors.getvalue())
            self.assertIn("not substituted", errors.getvalue())

    def test_ack_table_checks_delivery_and_writes_both_profile_settings(self):
        for mode, name in ((0, "tcp-legacy"), (128, "tcp-confirmed")):
            path = self.trial(32, 128, 1, 1000, delivered_mib_per_second=1.5, mean_latency_ms=12)
            target = self.root / name
            path.rename(target)
            (target / "upstream.properties").write_text(f"kafkaChannelBufferSize=32\ntcpAckMode={mode}\ntcpAckMaxInFlight=256\n")
            (target / "downstream.properties").write_text("batchSize=128\n")
        calibration.print_ack_comparison(self.root, 10)
        text = (self.root / "ack-comparison.csv").read_text()
        self.assertIn("0,1,32,128,0,1000", text)
        self.assertIn("128,all,32,128,256,1000", text)
        path = self.root / "tcp-confirmed/summary.json"
        summary = json.loads(path.read_text())
        summary["outstanding"] = 1
        path.write_text(json.dumps(summary))
        with self.assertRaises(ValueError):
            calibration.print_ack_comparison(self.root, 10)


if __name__ == "__main__":
    unittest.main()
