import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


HERE = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("kafka_calibration", HERE / "lib/kafka-calibration.py")
calibration = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(calibration)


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


if __name__ == "__main__":
    unittest.main()
