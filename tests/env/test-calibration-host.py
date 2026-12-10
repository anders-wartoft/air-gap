"""Isolated lifecycle tests for the two-machine calibration launchers."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


HERE = Path(__file__).resolve().parent


class CalibrationHostTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.env_dir = self.root / "tests/env"
        (self.env_dir / "lib").mkdir(parents=True)
        for name in ("start-upstream.sh", "start-downstream.sh", "docker-compose.calibration-host.yml"):
            shutil.copy2(HERE / name, self.env_dir)
        for name in ("calibration-host.sh", "docker-test.sh", "docker-images.sh"):
            shutil.copy2(HERE / "lib" / name, self.env_dir / "lib")
        self.commands = self.root / "commands"
        self.commands.mkdir()
        docker = self.commands / "docker"
        docker.write_text(
            "#!/usr/bin/env python3\n"
            "import json, os, sys\n"
            "with open(os.environ['COMMAND_LOG'], 'a') as log:\n"
            "    log.write(json.dumps(sys.argv[1:]) + '\\n')\n"
            "args = sys.argv[1:]\n"
            "if args[0] == 'info':\n"
            "    if os.environ.get('DAEMON_FAIL'): sys.exit(9)\n"
            "    if '--format' in args: print('aarch64')\n"
            "if 'ps' in args and os.environ.get('TOOLS_RUNNING'): print('container-id')\n"
            "if 'ps' in args and os.environ.get('STATUS_FAIL'): sys.exit(6)\n"
            "if '/airgap/bin/airgap-cert-subject' in args: sys.exit(2)\n"
        )
        docker.chmod(0o755)
        go = self.commands / "go"
        go.write_text(
            '#!/usr/bin/env bash\n'
            '[[ "${GOOS:-}" == linux && "${GOARCH:-}" == arm64 && "${CGO_ENABLED:-}" == 0 ]] || exit 8\n'
            '[[ "${BUILD_FAIL:-}" != 1 ]] || exit 7\n'
            'out=""; while (( $# )); do if [[ "$1" == -o ]]; then out="$2"; shift; fi; shift; done\n'
            'for name in upstream downstream resend create airgap-configure airgap-cert-subject; do\n'
            '  printf "test binary\\n" > "$out/$name"\n'
            'done\n'
        )
        go.chmod(0o755)
        self.log = self.root / "docker.jsonl"
        self.work = self.root / "stack with spaces"
        self.environment = dict(os.environ, PATH=f"{self.commands}:{os.environ['PATH']}",
                                COMMAND_LOG=str(self.log))

    def run_script(self, *args, role="upstream"):
        return subprocess.run(
            ["bash", str(self.env_dir / f"start-{role}.sh"),
             "--work-dir", str(self.work), *args],
            env=self.environment, capture_output=True, text=True, timeout=10,
        )

    def calls(self):
        if not self.log.exists():
            return []
        return [json.loads(line) for line in self.log.read_text().splitlines()]

    def test_start_builds_seeds_and_publishes_saved_settings(self):
        data = self.root / "data with ' quote"
        result = self.run_script("--data-dir", str(data), "--port", "2234",
                                 "--control-port", "2236")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        for binary in ("upstream", "downstream", "resend", "create", "airgap-configure", "airgap-cert-subject"):
            self.assertTrue((self.work / "bin" / binary).is_file())
        settings = (self.work / "compose.env").read_text()
        self.assertIn("AIRGAP_STAGE_PORT='2234'", settings)
        self.assertIn("AIRGAP_STAGE_CONTROL_PORT='2236'", settings)
        self.assertIn("data with \\' quote", settings)
        upstream = (self.work / "work/config/upstream-1.properties").read_text()
        self.assertIn("bootstrapServers=kafka:9092\n", upstream)
        self.assertIn("source=kafka\n", upstream)
        self.assertIn("nic=eth0\n", upstream)
        self.assertIn("targetIP=0.0.0.0", (self.work / "work/config/downstream-1.properties").read_text())
        calls = self.calls()
        self.assertTrue(any("up" in call and "--wait" in call for call in calls))
        self.assertEqual(sum("kafka-topics" in call for call in calls), 2)

    def test_lifecycle_preserves_data_and_forwards_command_arguments(self):
        result = self.run_script(role="downstream")
        self.assertEqual(result.returncode, 0, result.stderr)
        config = self.work / "work/config/upstream-1.properties"
        config.write_text("custom configuration\n")
        for command in (("exec", "printf", "%s", "argument with spaces"),
                        ("kafka", "kafka-topics", "--list"), ("status",), ("logs",), ("stop",)):
            result = self.run_script(*command, role="downstream")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertTrue(any(call[-4:] == ["tools", "printf", "%s", "argument with spaces"]
                            for call in self.calls()))
        down = next(call for call in self.calls() if "down" in call)
        self.assertNotIn("-v", down)
        self.assertNotIn("--volumes", down)
        result = self.run_script(role="downstream")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(config.read_text(), "custom configuration\n")

    def test_bad_arguments_do_not_start_docker(self):
        for args in (("--port", "0"), ("--port", "1236"), ("--control-port", "65536"),
                     ("--bind-address", "999.1.1.1"), ("--port", "01234"),
                     ("--work-dir",), ("exec",), ("start", "unexpected")):
            with self.subTest(args=args):
                result = self.run_script(*args)
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertEqual(self.calls(), [])

    def test_running_tools_are_not_rebuilt(self):
        self.assertEqual(self.run_script().returncode, 0)
        binary = self.work / "bin/upstream"
        binary.write_text("keep running binary")
        self.environment["TOOLS_RUNNING"] = "1"
        result = self.run_script()
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("already running", result.stderr)
        self.assertEqual(binary.read_text(), "keep running binary")

    def test_work_directory_cannot_be_shared_between_roles(self):
        self.assertEqual(self.run_script().returncode, 0)
        result = self.run_script(role="downstream")
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertIn("another role", result.stderr)

    def test_failed_running_state_check_does_not_rebuild(self):
        self.assertEqual(self.run_script().returncode, 0)
        binary = self.work / "bin/upstream"
        binary.write_text("unchanged")
        self.environment["STATUS_FAIL"] = "1"
        result = self.run_script()
        self.assertEqual(result.returncode, 6, result.stdout + result.stderr)
        self.assertEqual(binary.read_text(), "unchanged")

    def test_data_directory_must_be_dedicated(self):
        for data in (self.work, self.root):
            with self.subTest(data=data):
                result = self.run_script("--data-dir", str(data))
                self.assertEqual(result.returncode, 2, result.stdout + result.stderr)
                self.assertIn("--data-dir", result.stderr)
                self.assertFalse(any("up" in call for call in self.calls()))

    def test_build_and_engine_errors_are_explicit(self):
        for setting in ("BUILD_FAIL", "DAEMON_FAIL"):
            with self.subTest(setting=setting):
                self.environment[setting] = "1"
                result = self.run_script()
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(any("up" in call for call in self.calls()))
                self.environment.pop(setting)


if __name__ == "__main__":
    unittest.main()
