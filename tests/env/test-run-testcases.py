"""Batch runner/report regression tests using isolated manifests and stub cases."""

import json
import errno
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import time
import unittest
import xml.etree.ElementTree as ET


HERE = Path(__file__).resolve().parent
TCP_TABLE = (
    "| TCP ACK mode | Kafka acks | Poll | Buffer | ACK window | Delivered EPS | MiB/s | Mean ms | p99 ms | Delivered records | Missing |\n"
    "|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n"
    "| 0 | 1 | 4 | 128 | - | 72,725 | 69.36 | 137.3 | 974 | 23,505,710 | 0 |\n"
    "| 32 | all | 512 | 32 | 256 | 26,552 | 25.32 | 376.7 | 932 | 8,452,353 | 0 |"
)
UDP_TABLE = (
    "| UDP pacing | Delivered EPS | p99 latency (ms) | Missing records | Socket drops (datagrams) |\n"
    "|---|---:|---:|---:|---:|\n"
    "| Off | 20,000 | 950 | 100 | 120 |\n"
    "| On (fixed settings) | 10,000 | 500 | 0 | 0 |\n"
    "| On (calibrated) | 15,000 | 400 | 0 | 0 |"
)


class BatchRunnerTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.runner = self.root / "env"
        self.runner.mkdir()
        (self.runner / "testcases").mkdir()
        (self.runner / "lib").mkdir()
        shutil.copy2(HERE / "run-testcases.sh", self.runner)
        shutil.copy2(HERE / "lib/chain-report.py", self.runner / "lib")
        for name in ("docker-test.sh", "docker-images.sh", "udp-calibration.sh", "kafka-calibration.sh", "calibration-file.py"):
            shutil.copy2(HERE / "lib" / name, self.runner / "lib")
        (self.runner / "calibrate-test-kafka.sh").write_text(
            'printf "preflight\\n" >> kafka-calls\n'
            'printf "kafka\\n" >> calibration-order\n'
            'mkdir -p "$1"\n'
            'printf "kafkaChannelBufferSize=128\\n" > "$1/upstream.properties"\n'
            'printf "batchSize=32\\n" > "$1/downstream.properties"\n'
            'printf "kafkaChannelBufferSize=512\\nbatchSize=32\\ntcpAckMode=64\\ntcpAckMaxInFlight=1024\\n" > "$1/confirmed.properties"\n'
            'echo "Kafka calibration trial progress"\n'
            'printf \'{"upstream":{"hostname":"u-host","cores":20},"downstream":{"hostname":"d-host","cores":8}}\\n\' > "$1/machines.json"\n'
        )
        (self.runner / "calibrate-test-udp.sh").write_text(
            'printf "preflight\\n" >> pacing-calls\n'
            'printf "udp=%s,%s\\n" "$AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE" '
            '"$AIRGAP_DOWNSTREAM_BATCH_SIZE" >> calibration-order\n'
            'printf "%s\\n" udpPacingDatagramsPerSecond=10000 udpPacingBytesPerSecond=14000000 '
            'udpPacingBurstDatagrams=32 > "$1/pacing.properties"\n'
            'printf "numWorkers=4\\n" > "$1/worker-recommendation.properties"\n'
        )
        for number, paths in ((1, "udp"), (2, "udp create"), (3, "tcp")):
            (self.runner / f"testcases/{number:02}.env").write_text(
                f'TC_RUNNER=stub\nTC_OVERVIEW_PATHS="{paths}"\n'
            )
        (self.runner / "testcases/16.env").write_text(
            'TC_MANUAL_REASON="Manual performance benchmark <manual> & review"\n'
            "TC_RUNNER=must-not-run\nTC_OVERVIEW_PATHS=tcp\n"
        )
        (self.runner / "testcases/17.env").write_text(
            "# No auto-exit configured\nTC_OVERVIEW_PATHS=create\n"
        )
        stub = self.runner / "run-testcase.sh"
        stub.write_text(
            '#!/usr/bin/env bash\n'
            'set -a; source "testcases/$(printf "%02d" "$1").env"; set +a\n'
            'printf "%s\\n" "$*" >> calls\n'
            'printf "%s=%s\\n" "$1" "${AIRGAP_TEST_UDP_PACING:-}" >> pacing-calls\n'
            'printf "%s=%s\\n" "$1" "${AIRGAP_TEST_NUM_WORKERS:-}" >> worker-calls\n'
            'printf "%s=%s,%s\\n" "$1" "${AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE:-}" '
            '"${AIRGAP_DOWNSTREAM_BATCH_SIZE:-}" >> kafka-calls\n'
            'printf "%s=%s,%s,%s,%s\\n" "$1" "$AIRGAP_TEST_ACK_KAFKA_POLL_SIZE" "$AIRGAP_TEST_ACK_BATCH_SIZE" '
            '"$AIRGAP_TEST_TCP_ACK_MODE" "$AIRGAP_TEST_TCP_ACK_MAX_IN_FLIGHT" >> ack-calls\n'
            'printf "\\033[31mcase <failure> & output\\001\\033[0m\\n"\n'
            'if [[ "${STUB_NO_THROUGHPUT:-}" != "$1" ]]; then\n'
            '  case "$1" in\n'
            f"    59) cat <<'TABLE'\n{TCP_TABLE}\nTABLE\n;;\n"
            f"    54) cat <<'TABLE'\n{UDP_TABLE}\nTABLE\n;;\n"
            f"    66) cat <<'TABLE'\n{TCP_TABLE}\nTABLE\n;;\n"
            '    60) printf "%s\\n" "TC60_UDP_PERF|fixed|8,000|1,200|0|0" '
            '"TC60_UDP_PERF|calibrated|16,000|900|0|0";;\n'
            '    65) printf "%s\\n" "TC65_UDP_PERF|encryption-only|12,000|800|0|0" '
            '"TC65_UDP_PERF|authenticated|11,000|900|0|0";;\n'
            '  esac\n'
            'fi\n'
            'if [[ "$1" == 3 && "${STUB_TC3_GAP:-}" == 1 ]]; then\n'
            '  echo "AIRGAP_PATH_GAP udp upstream_to_downstream"; exit 7\n'
            'fi\n'
            'if [[ "$1" == 2 ]]; then exit 7; fi\n'
        )
        stub.chmod(0o755)
        self.environment = dict(os.environ)
        for name in ("AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE", "AIRGAP_DOWNSTREAM_BATCH_SIZE",
                     "AIRGAP_TEST_KAFKA_POLL_SIZE", "AIRGAP_TEST_KAFKA_BATCH_SIZE"):
            self.environment.pop(name, None)
        self.environment["NO_COLOR"] = "1"
        # A stub case must never reach Docker, even on a machine without it.
        docker = self.root / "docker"
        docker.write_text('#!/usr/bin/env bash\nprintf "%s\\n" "$*" >> "$0.calls"\nexit 0\n')
        docker.chmod(0o755)
        self.environment["PATH"] = f"{self.root}:{os.environ['PATH']}"

    def run_batch(self, *args):
        return subprocess.run(
            ["bash", str(self.runner / "run-testcases.sh"), *args],
            cwd=self.root, env=self.environment, capture_output=True, text=True,
            timeout=15,
        )

    def test_successful_batch_reprints_throughput_tables_after_chain_ok(self):
        for number in (54, 59, 60, 65, 66):
            shutil.copy2(HERE / f"testcases/{number}.env", self.runner / f"testcases/{number}.env")
        result = self.run_batch("--log-dir", "logs", "54,59,60,65,66")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        final = result.stdout.split("chain OK\n", 1)[1]
        self.assertIn(TCP_TABLE, final)
        self.assertIn(UDP_TABLE, final)
        self.assertEqual(final.count("| TCP ACK mode |"), 2)
        self.assertEqual(final.count("| UDP pacing |"), 1)
        self.assertLess(final.index(TCP_TABLE), final.index(UDP_TABLE))
        self.assertIn("injected downstream stall", final)
        self.assertIn("| On (fixed + authenticated + encrypted, TC-60) | 8,000 | 1,200 | 0 | 0 |", final)
        self.assertIn("| On (calibrated + authenticated + encrypted, TC-60) | 16,000 | 900 | 0 | 0 |", final)
        self.assertIn("Hybrid TLS + ML-DSA mutual authentication throughput (TC-66)", final)
        self.assertIn("| On (calibrated + encrypted, hybrid experimental, TC-65) | 12,000 | 800 | 0 | 0 |", final)
        self.assertIn("| On (calibrated + authenticated + encrypted, hybrid experimental, TC-65) | 11,000 | 900 | 0 | 0 |", final)
        overview = (self.root / "logs/overview.log").read_text()
        self.assertTrue(overview.endswith(final.lstrip()), overview)

    def test_authenticated_profiles_have_their_own_table_without_tc54(self):
        shutil.copy2(HERE / "testcases/60.env", self.runner / "testcases/60.env")
        result = self.run_batch("--log-dir", "logs", "60")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        final = result.stdout.split("chain OK\n", 1)[1]
        self.assertEqual(final.count("| UDP pacing |"), 1)
        self.assertIn("| On (fixed + authenticated + encrypted, TC-60) | 8,000 | 1,200 | 0 | 0 |", final)
        self.assertIn("| On (calibrated + authenticated + encrypted, TC-60) | 16,000 | 900 | 0 | 0 |", final)
        self.assertIn("preflight", (self.runner / "pacing-calls").read_text())

    def test_hybrid_udp_profiles_have_their_own_table(self):
        shutil.copy2(HERE / "testcases/65.env", self.runner / "testcases/65.env")
        result = self.run_batch("65")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        final = result.stdout.split("chain OK\n", 1)[1]
        self.assertIn("Experimental hybrid UDP throughput (TC-65)", final)
        self.assertEqual(final.count("| UDP pacing |"), 1)
        self.assertIn("calibrated + encrypted, hybrid experimental", final)
        self.assertIn("calibrated + authenticated + encrypted, hybrid experimental", final)

    def test_classical_and_hybrid_udp_share_table_without_tc54(self):
        for number in (60, 65):
            shutil.copy2(HERE / f"testcases/{number}.env", self.runner / f"testcases/{number}.env")
        result = self.run_batch("60,65")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        final = result.stdout.split("chain OK\n", 1)[1]
        self.assertEqual(final.count("| UDP pacing |"), 1)
        self.assertIn("calibrated + authenticated + encrypted, TC-60", final)
        self.assertIn("calibrated + encrypted, hybrid experimental, TC-65", final)

    def test_invalid_hybrid_profile_rows_fail_before_chain_ok(self):
        shutil.copy2(HERE / "testcases/65.env", self.runner / "testcases/65.env")
        encrypted = "TC65_UDP_PERF|encryption-only|12000|800|0|0"
        authenticated = "TC65_UDP_PERF|authenticated|11000|900|0|0"
        for rows in ([encrypted], [encrypted, encrypted], [encrypted, authenticated + "|extra"],
                     [encrypted, authenticated.replace("11000", "bad")]):
            with self.subTest(rows=rows):
                (self.runner / "run-testcase.sh").write_text(
                    "#!/usr/bin/env bash\nprintf '%s\\n' " +
                    " ".join(f"'{row}'" for row in rows) + "\n"
                )
                result = self.run_batch("65")
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertNotIn("chain OK", result.stdout)
                self.assertIn("TC-65 UDP performance", result.stderr)

    def test_invalid_authenticated_profile_rows_fail_before_chain_ok(self):
        shutil.copy2(HERE / "testcases/60.env", self.runner / "testcases/60.env")
        fixed = "TC60_UDP_PERF|fixed|8000|1200|0|0"
        calibrated = "TC60_UDP_PERF|calibrated|16000|900|0|0"
        for rows in (
            [fixed], [fixed, fixed], [fixed, calibrated, calibrated],
            [fixed, calibrated.replace("calibrated", "unknown")],
            [fixed, calibrated.replace("16000", "bad")],
            [fixed, calibrated + "|extra"],
        ):
            with self.subTest(rows=rows):
                (self.runner / "run-testcase.sh").write_text(
                    "#!/usr/bin/env bash\nprintf '%s\\n' " +
                    " ".join(f"'{row}'" for row in rows) + "\n"
                )
                result = self.run_batch("60")
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertNotIn("chain OK", result.stdout)
                self.assertIn("TC-60 UDP performance", result.stderr)

    def test_throughput_summary_ignores_stale_unselected_and_skipped_logs(self):
        shutil.copy2(HERE / "testcases/59.env", self.runner / "testcases/59.env")
        with (self.runner / "testcases/59.env").open("a") as manifest:
            manifest.write('TC_MANUAL_REASON="Skipped comparison"\n')
        logs = self.root / "logs"
        logs.mkdir()
        (logs / "tc-59.log").write_text(TCP_TABLE + "\n")
        (logs / "tc-54.log").write_text(UDP_TABLE + "\n")
        result = self.run_batch("--log-dir", "logs", "3,59")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(result.stdout.endswith("chain OK\n"), result.stdout)
        overview = (logs / "overview.log").read_text()
        self.assertNotIn("| TCP ACK mode |", overview)
        self.assertNotIn("| UDP pacing |", overview)

    def test_missing_comparison_table_fails_before_chain_ok(self):
        for number in (54, 59, 66):
            with self.subTest(number=number):
                shutil.copy2(HERE / f"testcases/{number}.env", self.runner / f"testcases/{number}.env")
                self.environment["STUB_NO_THROUGHPUT"] = str(number)
                result = self.run_batch(str(number))
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn(f"TC-{number} throughput table", result.stderr)
                self.assertNotIn("chain OK", result.stdout)

    def test_truncated_comparison_table_fails_before_chain_ok(self):
        for number, table in ((54, UDP_TABLE), (59, TCP_TABLE)):
            with self.subTest(number=number):
                shutil.copy2(HERE / f"testcases/{number}.env", self.runner / f"testcases/{number}.env")
                stub = self.runner / "run-testcase.sh"
                stub.write_text(stub.read_text().replace(table, table.rsplit("\n", 1)[0]))
                result = self.run_batch(str(number))
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn(f"TC-{number} throughput table", result.stderr)
                self.assertNotIn("chain OK", result.stdout)

    def test_calibration_elapsed_times_are_reported_after_each_preflight(self):
        clock = self.root / "clock"
        clock.write_text("1000\n")
        self.environment["FAKE_CLOCK"] = str(clock)
        date = self.root / "date"
        date.write_text(
            '#!/usr/bin/env bash\n'
            'if [[ "$*" == +%s ]]; then cat "$FAKE_CLOCK"; else exec /bin/date "$@"; fi\n'
        )
        date.chmod(0o755)
        for name, timestamp in (("kafka", 1087), ("udp", 1099)):
            with (self.runner / f"calibrate-test-{name}.sh").open("a") as calibration:
                calibration.write(f'printf "{timestamp}\\n" > "$FAKE_CLOCK"\n')
        result = self.run_batch("--log-dir", "timed", "1")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        overview = (self.root / "timed/overview.log").read_text()
        for message in ("Kafka calibration: completed in 1m27s (87s)",
                        "UDP calibration: completed in 12s (12s)"):
            self.assertIn(message, result.stdout)
            self.assertIn(message, overview)
        self.assertLess(overview.index("Kafka calibration: completed"), overview.index("UDP calibration: running"))
        self.assertLess(overview.index("UDP calibration: completed"), overview.index("testcase 1 - RUNNING"))

    def test_saved_calibration_roundtrips_and_loading_skips_both_preflights(self):
        first = self.run_batch("--save-calibration", "tuning/calibration.json", "1")
        self.assertEqual(first.returncode, 0, first.stdout + first.stderr)
        path = self.root / "tuning/calibration.json"
        document = json.loads(path.read_text())
        self.assertEqual(document["confirmedTcp"]["tcpAckMaxInFlight"], 1024)
        self.assertEqual(document["meta"]["upstream"]["cores"], 20)
        self.assertEqual(document["meta"]["downstream"]["cores"], 8)
        self.assertTrue(document["meta"]["UTC"].endswith("Z"))
        document["legacyTcp"]["kafkaChannelBufferSize"] = 64
        document["confirmedTcp"]["tcpAckMode"] = 128
        document["udp"]["numWorkers"] = 2
        path.write_text(json.dumps(document))
        for name in ("kafka-calls", "pacing-calls", "ack-calls", "calibration-order"):
            (self.runner / name).unlink()
        second = self.run_batch("--load-calibration", str(path), "--log-dir", "loaded", "1,3")
        self.assertEqual(second.returncode, 0, second.stdout + second.stderr)
        self.assertEqual((self.runner / "kafka-calls").read_text().splitlines(), ["1=64,32", "3=64,32"])
        self.assertEqual((self.runner / "ack-calls").read_text().splitlines(), ["1=512,32,128,1024", "3=512,32,128,1024"])
        self.assertNotIn("preflight", (self.runner / "pacing-calls").read_text())
        self.assertFalse((self.runner / "calibration-order").exists())
        self.assertIn("all calibration skipped", (self.root / "loaded/overview.log").read_text())
        self.assertNotIn("calibration: completed in", (self.root / "loaded/overview.log").read_text())
        self.assertEqual((self.runner / "worker-calls").read_text().splitlines()[-2:], ["1=2", "3=2"])

    def test_saving_tc59_calibrates_udp_without_enabling_testcase_pacing(self):
        shutil.copy2(HERE / "testcases/59.env", self.runner / "testcases/59.env")
        saved = self.run_batch("--save-calibration", "tuning.json", "--log-dir", "saved", "59")
        self.assertEqual(saved.returncode, 0, saved.stdout + saved.stderr)
        document = json.loads((self.root / "tuning.json").read_text())
        self.assertEqual(document["udp"], dict(datagramsPerSecond=10000, bytesPerSecond=14000000,
                                               burstDatagrams=32, numWorkers=4))
        self.assertEqual((self.runner / "calibration-order").read_text().splitlines(), ["kafka", "udp=128,32"])
        self.assertEqual((self.runner / "pacing-calls").read_text().splitlines(), ["preflight", "59="])
        self.assertLess(saved.stdout.index("UDP calibration: completed"), saved.stdout.index("Calibration saved:"))
        self.assertLess(saved.stdout.index("Calibration saved:"), saved.stdout.index("running testcase 59"))
        loaded = self.run_batch("--load-calibration", "tuning.json", "1,59")
        self.assertEqual(loaded.returncode, 0, loaded.stdout + loaded.stderr)
        self.assertEqual((self.runner / "calibration-order").read_text().splitlines(), ["kafka", "udp=128,32"])
        self.assertEqual((self.runner / "pacing-calls").read_text().splitlines(),
                         ["preflight", "59=", "1=10000,14000000,32", "59="])

    def test_saving_skip_only_selection_still_runs_full_calibration(self):
        saved = self.run_batch("--save-calibration", "tuning.json", "16,17")
        self.assertEqual(saved.returncode, 0, saved.stdout + saved.stderr)
        self.assertIsNotNone(json.loads((self.root / "tuning.json").read_text())["udp"])
        self.assertEqual((self.runner / "calibration-order").read_text().splitlines(), ["kafka", "udp=128,32"])
        self.assertFalse((self.runner / "calls").exists())
        self.assertIn("stopping and removing all airgap-tc* containers", saved.stdout)

    def test_failed_udp_calibration_when_saving_tc59_preserves_existing_file(self):
        shutil.copy2(HERE / "testcases/59.env", self.runner / "testcases/59.env")
        (self.runner / "calibrate-test-udp.sh").write_text("exit 7\n")
        path = self.root / "tuning.json"
        path.write_text("previous calibration\n")
        failed = self.run_batch("--save-calibration", "tuning.json", "--log-dir", "failed", "59")
        self.assertEqual(failed.returncode, 2, failed.stdout + failed.stderr)
        self.assertIn("UDP calibration failed", failed.stderr)
        self.assertIn("UDP calibration: FAILED", (self.root / "failed/overview.log").read_text())
        self.assertFalse((self.runner / "calls").exists())
        self.assertEqual(path.read_text(), "previous calibration\n")

    def test_default_calibration_filename_and_invalid_files_do_not_start_cases(self):
        with (self.runner / "testcases/03.env").open("a") as manifest:
            manifest.write("TC_UDP_CALIBRATION=0\n")
        saved = self.run_batch("--save-calibration", "3")
        self.assertEqual(saved.returncode, 0, saved.stdout + saved.stderr)
        path = self.root / "calibration.json"
        document = json.loads(path.read_text())
        self.assertIsNotNone(document["udp"])
        document["udp"] = None
        path.write_text(json.dumps(document))
        valid = self.run_batch("--load-calibration", "3")
        self.assertEqual(valid.returncode, 0, valid.stdout + valid.stderr)
        (self.runner / "testcases/52.env").write_text("TC_RUNNER=stub\n")
        fast = self.run_batch("--fast", "--load-calibration", "3,52")
        self.assertEqual(fast.returncode, 0, fast.stdout + fast.stderr)
        self.assertIn("Skipped in --fast mode", fast.stdout)
        before = (self.runner / "calls").read_text()
        docker_before = (self.root / "docker.calls").read_text()
        rejected_udp = self.run_batch("--load-calibration", "1")
        self.assertEqual(rejected_udp.returncode, 2)
        self.assertIn("complete udp profile", rejected_udp.stderr)
        document["confirmedTcp"]["tcpAckMode"] = 0
        path.write_text(json.dumps(document))
        rejected_mode = self.run_batch("--load-calibration", "3")
        self.assertEqual(rejected_mode.returncode, 2)
        self.assertEqual((self.runner / "calls").read_text(), before)
        self.assertEqual((self.root / "docker.calls").read_text(), docker_before)
        conflict = self.run_batch("--save-calibration", "--load-calibration", "3")
        self.assertEqual(conflict.returncode, 2)
        self.assertIn("mutually exclusive", conflict.stderr)

    def test_equals_paths_save_effective_role_overrides(self):
        self.environment["AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE"] = "64"
        self.environment["AIRGAP_DOWNSTREAM_BATCH_SIZE"] = "128"
        saved = self.run_batch("--save-calibration=tuning.json", "1")
        self.assertEqual(saved.returncode, 0, saved.stdout + saved.stderr)
        document = json.loads((self.root / "tuning.json").read_text())
        self.assertEqual(document["legacyTcp"], dict(kafkaChannelBufferSize=64, batchSize=128))
        loaded = self.run_batch("--load-calibration=tuning.json", "1")
        self.assertEqual(loaded.returncode, 0, loaded.stdout + loaded.stderr)
        self.assertEqual((self.runner / "kafka-calls").read_text().splitlines()[-1], "1=64,128")

    def test_calibration_cannot_alias_a_report_or_overview(self):
        for args in (("--save-calibration=./results.json", "--json", "results.json"),
                     ("--load-calibration=logs/../results.json", "--junit", "results.json"),
                     ("--save-calibration=./logs/overview.log", "--log-dir", "logs")):
            with self.subTest(args=args):
                result = self.run_batch(*args, "1")
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("paths must differ", result.stderr)
        self.assertFalse((self.root / "docker.calls").exists())
        self.assertFalse((self.runner / "calls").exists())

    def test_mixed_results_both_formats_and_logs(self):
        completed = self.run_batch(
            "--json", "reports/results.json", "--junit", "reports/junit.xml",
            "--log-dir", "logs", "1,2,16,17,3,1", "--", "--build",
        )
        self.assertEqual(completed.returncode, 1, completed.stdout + completed.stderr)
        report = json.loads((self.root / "reports/results.json").read_text())
        self.assertEqual(list(report["results"]), ["TC-1", "TC-2", "TC-16", "TC-17", "TC-3"])
        self.assertEqual(
            [result["code"] for result in report["results"].values()], [0, 7, -1, -1, 0]
        )
        self.assertEqual(report["summary"], {"passed": 2, "failed": 1, "skipped": 2})
        self.assertIn("Manual performance", report["results"]["TC-16"]["reason"])
        self.assertEqual((self.runner / "calls").read_text().splitlines(), [
            "1 --build", "2 --build", "3 --build",
        ])
        self.assertTrue((self.root / "logs/tc-2.log").is_file())
        overview = (self.root / "logs/overview.log").read_text()
        lines = overview.split("─── chain summary ───", 1)[0].splitlines()
        markers = [line for line in lines if line.startswith(("---", "───", "✅", "❌", "🤔"))]
        self.assertEqual(len(markers), 11)
        self.assertEqual(markers[0], "--- batch started: 1 2 16 17 3 ---")
        self.assertEqual(markers[1], "─── testcase 1 - RUNNING ───")
        self.assertRegex(markers[2], r"^✅ testcase 1\s+.*\(PASS, \d+s\)$")
        self.assertEqual(markers[3], "─── testcase 2 - RUNNING ───")
        self.assertRegex(markers[4], r"^❌ testcase 2\s+.*\(FAIL, \d+s\)$")
        self.assertEqual(markers[5], "─── testcase 16 - SKIP ───")
        self.assertRegex(markers[6], r"^🤔 testcase 16\s+.*\(SKIP\)$")
        self.assertEqual(markers[7], "─── testcase 17 - SKIP ───")
        self.assertRegex(markers[8], r"^🤔 testcase 17\s+.*\(SKIP\)$")
        self.assertEqual(markers[9], "─── testcase 3 - RUNNING ───")
        self.assertRegex(markers[10], r"^✅ testcase 3\s+.*\(PASS, \d+s\)$")
        self.assertIn("--- batch complete: 2 passed, 1 failed, 2 skipped ---", overview)
        self.assertIn("exit code: 7;", overview)
        self.assertIn("log: tc-2.log", overview)
        self.assertIn("reason: Manual performance", overview)
        self.assertNotIn("\x1b", overview)
        suite = ET.parse(self.root / "reports/junit.xml").getroot()
        self.assertEqual(suite.get("tests"), "5")
        self.assertEqual(suite.get("failures"), "1")
        self.assertEqual(suite.get("skipped"), "2")
        self.assertIsNone(suite.find("./testcase[@name='TC-1']/failure"))
        failed = suite.find("./testcase[@name='TC-2']/failure")
        self.assertIn("<failure> & output", failed.text)
        self.assertNotIn("\x1b", failed.text)
        self.assertNotIn("\x01", failed.text)
        self.assertEqual(
            suite.find("./testcase[@name='TC-16']/skipped").get("message"),
            "Manual performance benchmark <manual> & review",
        )

    def test_pass_and_skip_exit_zero(self):
        for selection in ("1", "16", "1,16", "1-1,16-17"):
            with self.subTest(selection=selection):
                completed = self.run_batch("--json", "results.json", selection)
                self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
                report = json.loads((self.root / "results.json").read_text())
                self.assertEqual(report["summary"]["failed"], 0)

    def test_fast_defaults_to_delivery_and_dedup_cases(self):
        (self.runner / "testcases/09.env").write_text(
            'TC_RUNNER=stub\nTC_OVERVIEW_PATHS="udp"\n'
        )
        completed = self.run_batch("--fast", "--json", "results.json")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertEqual((self.runner / "calls").read_text().splitlines(), ["3", "9"])
        report = json.loads((self.root / "results.json").read_text())
        self.assertEqual(set(report["results"]), {"TC-3", "TC-9"})
        self.assertEqual(report["summary"], {"passed": 2, "failed": 0, "skipped": 0})

    def test_fast_skips_other_cases_in_selection_and_reports_reason(self):
        (self.runner / "testcases/52.env").write_text(
            'TC_RUNNER=stub\nTC_OVERVIEW_PATHS="udp"\n'
        )
        with (self.runner / "testcases/03.env").open("a") as manifest:
            manifest.write("TC_UDP_CALIBRATION=0\n")
        completed = self.run_batch(
            "--fast", "--long", "--json", "results.json", "--junit", "junit.xml",
            "--log-dir", "logs", "3,16,52",
        )
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertEqual((self.runner / "calls").read_text().splitlines(), ["3"])
        self.assertEqual((self.runner / "calibration-order").read_text().splitlines(), ["kafka"])
        report = json.loads((self.root / "results.json").read_text())
        self.assertEqual(report["summary"], {"passed": 1, "failed": 0, "skipped": 2})
        self.assertEqual(report["results"]["TC-52"]["code"], -1)
        reason = "Skipped in --fast mode (not a smoke testcase)"
        self.assertEqual(report["results"]["TC-52"]["reason"], reason)
        self.assertEqual(
            ET.parse(self.root / "junit.xml").getroot()
            .find("./testcase[@name='TC-52']/skipped").get("message"),
            reason,
        )
        self.assertIn(reason, completed.stdout)
        self.assertIn(reason, (self.root / "logs/overview.log").read_text())
        self.assertIn("Manual performance", report["results"]["TC-16"]["reason"])

    def test_fast_only_other_cases_do_not_start_calibration_or_docker(self):
        for number in (16, 47, 52, 59, 60, 62, 65, 66):
            (self.runner / f"testcases/{number:02}.env").write_text("TC_RUNNER=stub\n")
        completed = self.run_batch("--fast", "--json", "results.json", "16-66")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertFalse((self.runner / "calls").exists())
        self.assertFalse((self.runner / "calibration-order").exists())
        self.assertFalse((self.root / "docker.calls").exists())
        report = json.loads((self.root / "results.json").read_text())
        self.assertEqual(report["summary"], {"passed": 0, "failed": 0, "skipped": 9})
        for number in (16, 47, 52, 59, 60, 62, 65, 66):
            self.assertEqual(
                report["results"][f"TC-{number}"]["reason"],
                "Skipped in --fast mode (not a smoke testcase)",
            )

    def test_fast_save_calibration_runs_even_when_all_cases_are_skipped(self):
        (self.runner / "testcases/52.env").write_text("TC_RUNNER=stub\n")
        completed = self.run_batch("--fast", "--save-calibration", "tuning.json", "52")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertIsNotNone(json.loads((self.root / "tuning.json").read_text())["udp"])
        self.assertEqual((self.runner / "calibration-order").read_text().splitlines(), ["kafka", "udp=128,32"])
        self.assertFalse((self.runner / "calls").exists())

    def test_slow_cases_run_normally_without_fast(self):
        (self.runner / "testcases/52.env").write_text("TC_RUNNER=stub\n")
        completed = self.run_batch("52")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertEqual((self.runner / "calls").read_text().splitlines(), ["52"])

    def test_junit_only_and_default_selection(self):
        completed = self.run_batch("--junit", "junit.xml")
        self.assertEqual(completed.returncode, 1, completed.stdout + completed.stderr)
        suite = ET.parse(self.root / "junit.xml").getroot()
        self.assertEqual(suite.get("tests"), "5")

    def test_existing_no_report_mode(self):
        completed = self.run_batch("1,16")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertIn("chain OK", completed.stdout)

    def test_path_overview_uses_selected_case_verdicts(self):
        completed = self.run_batch("--log-dir", "logs", "1,2,3,16,17")
        self.assertEqual(completed.returncode, 1, completed.stdout + completed.stderr)
        overview = completed.stdout.split("─── chain summary ───", 1)[1]
        self.assertRegex(overview, r"✅ testcase 1\s+.*\(PASS, \d+s\)")
        self.assertRegex(overview, r"❌ testcase 2\s+.*\(FAIL, \d+s\)")
        self.assertRegex(overview, r"\n {16}\[Kafka gaps\].*\(FAIL, \d+s\)")
        self.assertRegex(overview, r"✅ testcase 3\s+.*\(PASS, \d+s\)")
        self.assertRegex(overview, r"🤔 testcase 16\s+.*\(SKIP\)")
        self.assertRegex(overview, r"🤔 testcase 17\s+.*\(SKIP\)")
        self.assertNotIn("[resend] -> TCP", overview)
        self.assertIn("not a proven cause", overview)
        self.assertNotIn("\x1b", overview)
        retained = (self.root / "logs/overview.log").read_text()
        terminal_summary = overview.split("  total runtime:", 1)[0].strip()
        retained_summary = retained.split("─── chain summary ───", 1)[1].split("--- batch complete:", 1)[0].strip()
        self.assertEqual(terminal_summary, retained_summary)
        self.assertNotIn("\x1b", retained)
        self.assertIn(str(self.root / "logs/tc-2.log"), completed.stdout)

    def test_path_overview_skipped_and_unselected_are_not_passes(self):
        completed = self.run_batch("16,17")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        overview = completed.stdout.split("─── chain summary ───", 1)[1]
        self.assertRegex(overview, r"🤔 testcase 16\s+.*\(SKIP\)")
        self.assertRegex(overview, r"🤔 testcase 17\s+.*\(SKIP\)")
        self.assertNotIn("(PASS,", overview)

    def test_real_representative_manifests_cover_expected_paths(self):
        for number in (3, 14):
            shutil.copy2(
                HERE / f"testcases/{number:02}.env",
                self.runner / f"testcases/{number:02}.env",
            )
        completed = self.run_batch("3,14")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        overview = completed.stdout.split("─── chain summary ───", 1)[1]
        self.assertEqual(overview.count("(PASS,"), 4)
        self.assertIn("[upstream] -> UDP", overview)
        self.assertIn("[Kafka gaps] -> [create] -> [File]", overview)
        self.assertIn("[resend] -> UDP", overview)
        self.assertEqual(overview.count("testcase 14 "), 1)

    def test_all_real_manifests_have_supported_overview_mappings(self):
        supported = {
            "tcp", "udp", "create", "resend_udp", "tcp_source", "tcp_sink",
            "udp_receiver", "tcp_adapter", "other",
        }
        for manifest in sorted((HERE / "testcases").glob("[0-9][0-9].env")):
            with self.subTest(manifest=manifest.name):
                assignments = [
                    line.partition("=")[2].strip().strip('"').split()
                    for line in manifest.read_text().splitlines()
                    if line.startswith("TC_OVERVIEW_PATHS=")
                ]
                self.assertEqual(len(assignments), 1)
                self.assertTrue(assignments[0])
                self.assertFalse(set(assignments[0]) - supported)
                titles = [
                    line.partition("=")[2].strip().strip('"')
                    for line in manifest.read_text().splitlines()
                    if line.startswith("TC_TITLE=")
                ]
                self.assertEqual(len(titles), 1)
                self.assertTrue(titles[0])

    def test_real_partial_and_recovery_cases_are_mapped_to_their_paths(self):
        for number in (8, 22, 30, 50, 51, 53):
            shutil.copy2(
                HERE / f"testcases/{number:02}.env",
                self.runner / f"testcases/{number:02}.env",
            )
        completed = self.run_batch("8,22,30,50,51,53")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        overview = completed.stdout.split("─── chain summary ───", 1)[1]
        lines = overview.splitlines()
        generic_tcp = next(line for line in lines if "[source] -> [upstream] -> TCP" in line)
        udp_kafka = next(line for line in lines if "[upstream] -> UDP" in line and "[Kafka]" in line)
        udp_receiver = next(line for line in lines if "[UDP test sender]" in line)
        tcp_sink = next(line for line in lines if "[test receiver]" in line)
        tcp_adapter = next(line for line in lines if "[upstream TCP adapter]" in line)
        other = next(line for line in lines if "[Other component" in line)
        self.assertNotIn("[Kafka] -> [upstream] -> TCP -> [downstream] -> [Kafka]", overview)
        self.assertIn("testcase 22", generic_tcp)
        self.assertIn("testcase 50", udp_kafka)
        self.assertIn("testcase 53", udp_receiver)
        self.assertIn("testcase 30", tcp_sink)
        self.assertIn("testcase 51", tcp_adapter)
        self.assertIn("testcase 8", other)
        self.assertRegex(overview, r"\n {16}\[Kafka gaps\] -> \[create\] -> \[File\] \(PASS, \d+s\)")
        self.assertRegex(overview, r"\n {16}\[File\] \+ \[Kafka\] -> \[resend\] -> UDP -> \[downstream\] -> \[Kafka\] \(PASS, \d+s\)")

    def test_tc55_includes_source_scoped_udp_resend_path(self):
        shutil.copy2(
            HERE / "testcases/55.env", self.runner / "testcases/55.env",
        )
        completed = self.run_batch("55")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        overview = completed.stdout.split("─── chain summary ───", 1)[1]
        self.assertIn("[File] + [Kafka] -> [resend] -> UDP -> [downstream] -> [Kafka]", overview)

    def test_tc52_maps_only_configured_protocols(self):
        shutil.copy2(HERE / "testcases/52.env", self.runner / "testcases/52.env")
        self.environment.pop("TC52_PACING_COMPARISON", None)
        for protocols, udp, tcp in ((None, True, True), ("udp", True, False), ("tls", False, True),
                                    ("udp tcp", True, True)):
            with self.subTest(protocols=protocols):
                if protocols is None:
                    self.environment.pop("TC52_PROTOCOLS", None)
                else:
                    self.environment["TC52_PROTOCOLS"] = protocols
                completed = self.run_batch("52")
                self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
                lines = completed.stdout.split("─── chain summary ───", 1)[1].splitlines()
                for protocol, expected in (("UDP", udp), ("TCP", tcp)):
                    self.assertEqual(
                        any(f"[upstream] -> {protocol}" in line for line in lines),
                        expected, lines,
                    )
        self.environment["TC52_PROTOCOLS"] = "tcp"
        self.environment["TC52_PACING_COMPARISON"] = "1"
        completed = self.run_batch("52")
        lines = completed.stdout.split("─── chain summary ───", 1)[1].splitlines()
        self.assertTrue(any("[upstream] -> UDP" in line for line in lines))
        self.assertFalse(any("[upstream] -> TCP" in line for line in lines))

    def test_udp_gap_marker_requires_a_failed_mapped_tc3(self):
        (self.runner / "testcases/03.env").write_text(
            "TC_RUNNER=stub\nTC_OVERVIEW_PATHS=udp\n"
        )
        self.environment["STUB_TC3_GAP"] = "1"
        completed = self.run_batch("2,3")
        self.assertEqual(completed.returncode, 1, completed.stdout + completed.stderr)
        overview = completed.stdout.split("─── chain summary ───", 1)[1]
        self.assertRegex(overview, r"❌ testcase 3\s+.*UDP -X \[downstream\].*\(FAIL, \d+s\)")
        self.assertRegex(overview, r"❌ testcase 2\s+.*UDP -> \[downstream\].*\(FAIL, \d+s\)")
        completed = self.run_batch("--log-dir", "logs", "3")
        overview = (self.root / "logs/overview.log").read_text()
        self.assertRegex(overview, r"❌ testcase 3\s+.*UDP -X \[downstream\].*\(FAIL, \d+s\)")
        self.assertEqual(completed.returncode, 1)

    def test_udp_gap_detection_requires_fresh_unambiguous_counters(self):
        helper = HERE / "lib/udp-path-diagnostic.sh"
        listener = "UDP socket 0: SO_RCVBUF requested=100 effective=100\n"
        downstream = 'STATISTICS: {"id":"Downstream_3","time":20,"total_received":0,"udp_read_datagrams_total":0}\n'
        upstream = 'STATISTICS: {"id":"Upstream_3","time":10,"total_messages_sent":3}\n'
        cases = (
            (listener + downstream, upstream, True),
            (downstream, upstream, False),
            (listener + downstream, "", False),
            (listener + downstream.replace('"udp_read_datagrams_total":0', '"udp_read_datagrams_total":1'), upstream, False),
            (listener + downstream.replace('"total_received":0', '"total_received":1'), upstream, False),
            (listener + downstream.replace('"udp_read_datagrams_total":0', '"other":0'), upstream, False),
            (listener + downstream, upstream.replace('"time":10', '"time":20'), False),
            (listener + downstream, upstream.replace('"total_messages_sent":3', '"total_messages_sent":0'), False),
            (listener + downstream + downstream.replace('"udp_read_datagrams_total":0', '"udp_read_datagrams_total":1'), upstream, False),
            (listener + downstream + 'STATISTICS: {"id":"Downstream_3"\n', upstream, False),
            (listener + downstream, upstream + upstream.replace('"total_messages_sent":3', '"total_messages_sent":0').replace('"time":10', '"time":15'), False),
            (listener + downstream, upstream.replace('"total_messages_sent":3', '"total_messages_sent":3.5'), False),
        )
        for down_log, up_log, expected in cases:
            with self.subTest(down_log=down_log, up_log=up_log):
                result = subprocess.run(
                    ["bash", "-c", 'source "$1"; airgap_tc3_udp_reception_gap "$2" "$3"',
                     "bash", str(helper), down_log, up_log],
                    capture_output=True, text=True,
                )
                self.assertEqual(result.returncode == 0, expected, result.stderr)

    def test_path_overview_terminal_colors_and_no_color(self):
        for no_color, gap, only_gap in (
            (False, False, False), (True, False, False),
            (False, True, False), (False, True, True),
        ):
            with self.subTest(no_color=no_color, gap=gap, only_gap=only_gap):
                environment = dict(self.environment, TERM="xterm")
                if gap:
                    (self.runner / "testcases/03.env").write_text(
                        "TC_RUNNER=stub\nTC_OVERVIEW_PATHS=udp\n"
                    )
                    environment["STUB_TC3_GAP"] = "1"
                if no_color:
                    environment["NO_COLOR"] = "1"
                else:
                    environment.pop("NO_COLOR", None)
                master, slave = os.openpty()
                try:
                    process = subprocess.Popen(
                        ["bash", str(self.runner / "run-testcases.sh"),
                         "3" if only_gap else "1,2,3"],
                        cwd=self.root, env=environment, stdout=slave,
                        stderr=subprocess.DEVNULL,
                    )
                    os.close(slave)
                    slave = -1
                    output = bytearray()
                    while True:
                        try:
                            chunk = os.read(master, 4096)
                        except OSError as error:
                            if error.errno == errno.EIO:
                                break
                            raise
                        if not chunk:
                            break
                        output.extend(chunk)
                    self.assertEqual(process.wait(timeout=15), 1)
                finally:
                    if slave != -1:
                        os.close(slave)
                    os.close(master)
                overview = output.decode().split("─── chain summary ───", 1)[1]
                if no_color:
                    self.assertNotIn("\x1b", overview)
                elif only_gap:
                    self.assertIn(
                        "\x1b[0;37mtestcase 3  \x1b[0m \x1b[0;37m[Kafka] -> [upstream] -> UDP "
                        "\x1b[0;31m-X\x1b[0;37m [downstream] -> [Kafka] "
                        "(\x1b[0;31mFAIL\x1b[0;37m, ",
                        overview,
                    )
                elif gap:
                    self.assertIn(
                        "\x1b[0;37mtestcase 3  \x1b[0m \x1b[0;37m[Kafka] -> [upstream] -> UDP "
                        "\x1b[0;31m-X\x1b[0;37m [downstream] -> [Kafka] "
                        "(\x1b[0;31mFAIL\x1b[0;37m, ",
                        overview,
                    )
                    self.assertIn(
                        "\x1b[0;37mtestcase 2  \x1b[0m \x1b[0;31m[Kafka] -> [upstream] -> UDP",
                        overview,
                    )
                else:
                    self.assertIn(
                        "\x1b[0;37mtestcase 3  \x1b[0m \x1b[0;32m[Kafka] -> [upstream] -> TCP -> [downstream] -> "
                        "[Kafka] (PASS, ",
                        overview,
                    )
                    self.assertIn(
                        "\x1b[0;37mtestcase 2  \x1b[0m \x1b[0;31m[Kafka] -> [upstream] -> UDP -> [downstream] -> "
                        "[Kafka] (FAIL, ",
                        overview,
                    )
                    self.assertNotIn("[PASS]", overview)

    def test_color_for_pipes_and_no_color_override(self):
        self.environment.pop("FORCE_COLOR", None)
        self.environment["TERM"] = "xterm"
        self.environment.pop("NO_COLOR", None)
        completed = self.run_batch("--log-dir", "logs", "1")
        overview = completed.stdout.split("─── chain summary ───", 1)[1]
        self.assertIn(
            "\x1b[0;37mtestcase 1  \x1b[0m \x1b[0;32m[Kafka] -> [upstream] -> UDP -> [downstream] -> "
            "[Kafka] (PASS, ",
            overview,
        )
        self.assertRegex(
            overview,
            r"\x1b\[0;32m\[Kafka\] -> \[upstream\] -> UDP -> \[downstream\] -> "
            r"\[Kafka\] \(PASS, \d+s\)\x1b\[0m",
        )
        self.assertNotIn("\x1b", (self.root / "logs/overview.log").read_text())
        self.environment["TERM"] = "dumb"
        completed = self.run_batch("1")
        self.assertNotIn("\x1b", completed.stdout.split("─── chain summary ───", 1)[1])
        self.environment["TERM"] = "xterm"
        self.environment["NO_COLOR"] = "1"
        completed = self.run_batch("1")
        self.assertNotIn("\x1b", completed.stdout.split("─── chain summary ───", 1)[1])

    def test_retained_summary_matches_colored_terminal(self):
        self.environment.pop("NO_COLOR", None)
        self.environment["TERM"] = "xterm"
        completed = self.run_batch("--log-dir", "logs", "1,2,16")
        self.assertEqual(completed.returncode, 1, completed.stdout + completed.stderr)
        terminal = completed.stdout.split("─── chain summary ───", 1)[1]
        self.assertIn("\x1b[0;37mtestcase 16 \x1b[0m \x1b[0;37m", terminal)
        self.assertIn("\n                \x1b[0;31m[Kafka gaps]", terminal)
        terminal = re.sub(r"\x1b\[[0-9;]*m", "", terminal)
        terminal = terminal.split("  total runtime:", 1)[0].strip()
        retained = (self.root / "logs/overview.log").read_text()
        summary = retained.split("─── chain summary ───", 1)[1].split("--- batch complete:", 1)[0].strip()
        self.assertEqual(terminal, summary)

    def test_pacing_preflight_runs_once_and_preserves_exceptions(self):
        manifest = self.runner / "testcases/03.env"
        manifest.write_text("TC_RUNNER=stub\nTC_UDP_CALIBRATION=0\n")
        completed = self.run_batch("--log-dir", "logs", "1,3,2")
        self.assertEqual(completed.returncode, 1, completed.stdout + completed.stderr)
        self.assertEqual((self.runner / "pacing-calls").read_text().splitlines(), [
            "preflight", "1=10000,14000000,32", "3=", "2=10000,14000000,32",
        ])
        self.assertIn("udpPacingBurstDatagrams=32",
                      (self.root / "logs/udp-calibration/pacing.properties").read_text())
        self.assertEqual((self.runner / "worker-calls").read_text().splitlines(), [
            "1=4", "3=4", "2=4",
        ])
        self.assertIn("4 workers", (self.root / "logs/overview.log").read_text())

    def test_kafka_calibration_is_logged_once_and_reaches_every_runnable_case(self):
        (self.runner / "testcases/03.env").write_text("TC_RUNNER=stub\nTC_UDP_CALIBRATION=0\n")
        completed = self.run_batch("--log-dir", "logs", "1,3,16,2")
        self.assertEqual(completed.returncode, 1, completed.stdout + completed.stderr)
        self.assertEqual((self.runner / "kafka-calls").read_text().splitlines(), [
            "preflight", "1=128,32", "3=128,32", "2=128,32",
        ])
        self.assertEqual((self.runner / "calibration-order").read_text().splitlines(), [
            "kafka", "udp=128,32",
        ])
        for output in (completed.stdout, (self.root / "logs/overview.log").read_text()):
            self.assertEqual(output.count("Kafka calibration: running once before the batch"), 1)
            self.assertIn("selected upstream kafkaChannelBufferSize=128; downstream batchSize=32", output)
            self.assertLess(output.index("Kafka calibration: selected"), output.index("testcase 1"))
        self.assertIn("Kafka calibration trial progress", completed.stdout)
        self.assertTrue((self.root / "logs/kafka-calibration/preflight.log").is_file())

    def test_kafka_calibration_preserves_explicit_environment_overrides(self):
        self.environment.update(AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="7", AIRGAP_DOWNSTREAM_BATCH_SIZE="64")
        completed = self.run_batch("3")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertEqual((self.runner / "kafka-calls").read_text().splitlines(), ["preflight", "3=7,64"])
        self.assertIn("selected upstream kafkaChannelBufferSize=128; downstream batchSize=32", completed.stdout)
        self.assertIn("batch defaults upstream kafkaChannelBufferSize=7; downstream batchSize=64", completed.stdout)

    def test_failed_or_invalid_kafka_calibration_starts_neither_udp_nor_cases(self):
        script = self.runner / "calibrate-test-kafka.sh"
        for command in (
            "exit 7",
            'mkdir -p "$1"; echo malformed > "$1/upstream.properties"; echo batchSize=32 > "$1/downstream.properties"',
            'mkdir -p "$1"; echo kafkaChannelBufferSize=128 > "$1/upstream.properties"; echo batchSize=513 > "$1/downstream.properties"',
        ):
            with self.subTest(command=command):
                script.write_text(command + "\n")
                completed = self.run_batch("--log-dir", "logs", "1")
                self.assertEqual(completed.returncode, 2, completed.stdout + completed.stderr)
                self.assertFalse((self.runner / "calls").exists())
                self.assertFalse((self.runner / "pacing-calls").exists())
                self.assertIn("Kafka calibration: FAILED", (self.root / "logs/overview.log").read_text())

    def test_deliberate_fixed_poll_fixtures_override_batch_defaults(self):
        fixed_polls = {30: 1, 31: 64, 32: 2, 33: 2, 34: 1, 49: 1}
        for number in fixed_polls:
            shutil.copy2(HERE / f"testcases/{number:02}.env", self.runner / f"testcases/{number:02}.env")
        completed = self.run_batch("1," + ",".join(str(number) for number in fixed_polls))
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        self.assertEqual((self.runner / "kafka-calls").read_text().splitlines(), [
            "preflight", "1=128,32",
            *[f"{number}={poll},32" for number, poll in fixed_polls.items()],
        ])

    def stub_container_cleanup(self):
        (self.root / "docker").write_text(
            '#!/usr/bin/env bash\n'
            'printf "%s\\n" "$*" >> docker-calls\n'
            'if [[ "$1" == ps || "$1" == stop || "$1" == rm ]]; then\n'
            '  [[ "${STUB_CLEANUP_FAIL:-}" != "$1" ]] || exit 9\n'
            '  if [[ "$1" == ps ]]; then\n'
            '    printf "%s\\n" "${STUB_CONTAINERS:-}"\n'
            '  else\n'
            '    printf "cleanup-%s\\n" "$1" >> pacing-calls\n'
            '  fi\n'
            'fi\n'
        )

    def test_container_cleanup_precedes_calibration_and_targets_only_prefix(self):
        self.stub_container_cleanup()
        self.environment["STUB_CONTAINERS"] = (
            "abc airgap-tc02-old-kafka-1\n"
            "def airgap-tc22-old-upstream-1\n"
            "ghi other-airgap-tc22-kafka-1\n"
            "jkl unrelated"
        )
        completed = self.run_batch("1")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        calls = (self.runner / "docker-calls").read_text().splitlines()
        self.assertEqual(calls[:3], [
            "ps -a --filter name=^/airgap-tc --format {{.ID}} {{.Names}}",
            "stop --timeout 30 abc def",
            "rm abc def",
        ])
        self.assertEqual((self.runner / "pacing-calls").read_text().splitlines(), [
            "cleanup-stop", "cleanup-rm", "preflight", "1=10000,14000000,32",
        ])

    def test_empty_container_cleanup_starts_cases_without_stop_or_remove(self):
        self.stub_container_cleanup()
        completed = self.run_batch("3")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        calls = (self.runner / "docker-calls").read_text().splitlines()
        self.assertTrue(calls[0].startswith("ps -a --filter name=^/airgap-tc "))
        self.assertFalse(any(call.startswith(("stop ", "rm ")) for call in calls))

    def test_container_cleanup_failure_aborts_before_calibration(self):
        self.stub_container_cleanup()
        self.environment["STUB_CONTAINERS"] = "abc airgap-tc02-old-kafka-1"
        for operation in ("ps", "stop", "rm"):
            with self.subTest(operation=operation):
                self.environment["STUB_CLEANUP_FAIL"] = operation
                completed = self.run_batch("1")
                self.assertEqual(completed.returncode, 2, completed.stdout + completed.stderr)
                self.assertIn("container cleanup failed", completed.stderr)
                self.assertFalse((self.runner / "calls").exists())
                pacing = self.runner / "pacing-calls"
                if pacing.exists():
                    self.assertNotIn("preflight", pacing.read_text())

    def test_container_cleanup_does_not_run_for_help_invalid_or_skip_only(self):
        self.stub_container_cleanup()
        for selection, expected_code in (("--help", 0), ("99", 2), ("16,17", 0)):
            with self.subTest(selection=selection):
                completed = self.run_batch(selection)
                self.assertEqual(completed.returncode, expected_code,
                                 completed.stdout + completed.stderr)
                self.assertFalse((self.runner / "docker-calls").exists())
                self.assertFalse((self.runner / "kafka-calls").exists())

    def test_udp_preflight_sorts_and_deduplicates_kafka_candidates(self):
        shutil.copy2(HERE / "calibrate-test-udp.sh", self.runner)
        binaries = self.root / "bin"
        binaries.mkdir()
        for name in ("upstream", "downstream"):
            (binaries / name).touch()
        (self.root / "docker").write_text(
            '#!/usr/bin/env bash\n'
            'case " $* " in *" up -d "*) exit 73;; esac\n'
            'exit 0\n'
        )
        for poll, ack_poll, batch, ack_batch in (
            (4, 512, 512, 128),
            (512, 4, 512, 32),
            (4, 512, 32, 512),
            (128, 128, 512, 512),
        ):
            with self.subTest(poll=poll, ack_poll=ack_poll, batch=batch, ack_batch=ack_batch):
                environment = dict(self.environment)
                environment.update({
                    "TC52_KAFKA_POLL_SIZE": str(poll),
                    "TC52_BATCH_SIZE": str(batch),
                    "AIRGAP_TEST_ACK_KAFKA_POLL_SIZE": str(ack_poll),
                    "AIRGAP_TEST_ACK_BATCH_SIZE": str(ack_batch),
                })
                results = self.root / f"calibration-{poll}-{ack_poll}-{batch}-{ack_batch}"
                completed = subprocess.run(
                    ["bash", str(self.runner / "calibrate-test-udp.sh"),
                     str(results), str(binaries)],
                    cwd=self.root, env=environment, capture_output=True, text=True, timeout=10,
                )
                self.assertEqual(completed.returncode, 73, completed.stdout + completed.stderr)
                options = json.loads((results / "options.json").read_text())
                self.assertEqual(options["kafka"]["pollSizes"], sorted({poll, ack_poll}))
                self.assertEqual(options["kafka"]["batchSizes"], sorted({batch, ack_batch}))

    def test_failed_or_invalid_preflight_starts_no_cases(self):
        script = self.runner / "calibrate-test-udp.sh"
        for command in (
            "exit 7", 'echo malformed > "$1/pacing.properties"',
            'printf "%s\\n" udpPacingDatagramsPerSecond=10000 udpPacingBytesPerSecond=14000000 '
            'udpPacingBurstDatagrams=32 > "$1/pacing.properties"; echo numWorkers=0 > "$1/worker-recommendation.properties"',
        ):
            with self.subTest(command=command):
                script.write_text(command + "\n")
                completed = self.run_batch("--log-dir", "logs", "1")
                self.assertEqual(completed.returncode, 2, completed.stdout + completed.stderr)
                self.assertFalse((self.runner / "calls").exists())
                self.assertIn("UDP calibration: FAILED", (self.root / "logs/overview.log").read_text())

    def test_overview_headers_include_manifest_titles(self):
        titles = {
            3: "Plain-text UDP delivery: source to destination",
            16: "Performance: generation, UDP transfer and delivery verification",
        }
        for number, title in titles.items():
            manifest = self.runner / f"testcases/{number:02}.env"
            manifest.write_text(manifest.read_text() + f'TC_TITLE="{title}"\n')
        self.environment["TC_TITLE"] = "Do not inherit this title"
        completed = self.run_batch("--log-dir", "logs", "3,1,16")
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        overview = (self.root / "logs/overview.log").read_text()
        self.assertIn(f"─── testcase 3 {titles[3]} - RUNNING ───", overview)
        self.assertIn("─── testcase 1 - RUNNING ───", overview)
        self.assertIn(f"─── testcase 16 {titles[16]} - SKIP ───", overview)
        self.assertNotIn("Do not inherit this title", overview)

    def test_overview_is_live_and_overwritten_on_next_run(self):
        stub = self.runner / "run-testcase.sh"
        stub.write_text(
            '#!/usr/bin/env bash\n'
            'if [[ "$1" == 3 ]]; then\n'
            '  touch waiting\n'
            '  read -r release\n'
            'fi\n'
        )
        logs = self.root / "logs"
        logs.mkdir()
        overview = logs / "overview.log"
        overview.write_text("previous run\n")
        with subprocess.Popen(
            ["bash", str(self.runner / "run-testcases.sh"), "--log-dir", "logs", "1,3"],
            cwd=self.root, env=self.environment, stdin=subprocess.PIPE,
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
        ) as process:
            try:
                deadline = time.monotonic() + 5
                while not (self.runner / "waiting").exists() and process.poll() is None:
                    self.assertLess(time.monotonic(), deadline, "stub did not start")
                    time.sleep(0.02)
                self.assertIsNone(process.poll())
                live = overview.read_text()
                self.assertIn("─── testcase 1 - RUNNING ───", live)
                self.assertRegex(live, r"✅ testcase 1\s+\[Kafka\].*\(PASS, \d+s\)")
                self.assertIn("─── testcase 3 - RUNNING ───", live)
                self.assertNotIn("previous run", live)
                self.assertNotIn("testcase 3  [Kafka]", live)
                self.assertNotIn("batch complete", live)
                _, error = process.communicate("continue\n", timeout=5)
                self.assertEqual(process.returncode, 0, error)
            finally:
                if process.poll() is None:
                    process.kill()
                    process.communicate()
        self.assertRegex(overview.read_text(), r"✅ testcase 1\s+.*\(PASS, \d+s\)")
        self.assertIn("--- batch complete: 2 passed, 0 failed, 0 skipped ---", overview.read_text())

    def test_unwritable_overview_is_runner_error(self):
        (self.root / "logs/overview.log").mkdir(parents=True)
        completed = self.run_batch("--log-dir", "logs", "1")
        self.assertEqual(completed.returncode, 2, completed.stdout + completed.stderr)
        self.assertIn("cannot initialize overview log", completed.stderr)
        self.assertFalse((self.runner / "calls").exists())

    def test_report_failure_is_runner_error(self):
        (self.runner / "lib/chain-report.py").write_text("raise OSError('report failure')\n")
        completed = self.run_batch("--json", "results.json", "1")
        self.assertEqual(completed.returncode, 2, completed.stdout + completed.stderr)
        self.assertIn("failed to write results report", completed.stderr)

    def test_invalid_options_selections_and_paths(self):
        for args in (
            ("--json",), ("--junit", ""), ("--bogus",),
            ("1,99",), ("3-1",), ("99-100",),
            ("--json", "same", "--junit", "same", "1"),
            ("--json", str(self.runner), "1"),
        ):
            with self.subTest(args=args):
                completed = self.run_batch(*args)
                self.assertEqual(completed.returncode, 2, completed.stdout + completed.stderr)
                self.assertFalse((self.runner / "calls").exists())


if __name__ == "__main__":
    unittest.main()
