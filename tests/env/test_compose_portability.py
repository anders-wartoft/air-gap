"""Daemon-free Compose portability checks and broker-file permission regression."""

import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tempfile
import unittest


HERE = Path(__file__).resolve().parent
TRANSFER_OVERRIDES = {"tc34", "tc35", "tc40", "tc43", "tc44", "tc45", "tc49"}


@unittest.skipUnless(shutil.which("docker"), "Docker Compose CLI is required")
class ComposePortabilityTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temporary = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.temporary.cleanup)
        cls.environment = {
            key: os.environ[key] for key in ("PATH", "HOME") if key in os.environ
        }
        cls.environment["COMPOSE_PROJECT_NAME"] = "airgap-tc08-portability"
        cls.environment.update({
            "KAFKA_IMAGE": "docker.io/confluentinc/confluent-local:7.6.1",
            "AIRGAP_BASE_IMAGE": "docker.io/library/rockylinux:9",
            "DOWNSTREAM_BASE_IMAGE": "docker.io/library/rockylinux:9",
        })
        for name in (
            "TC_WORK", "TC27_WORK_DIR", "TC30_WORK", "TC31_WORK", "TC32_WORK",
            "TC33_WORK", "TC35_LEAK_BIN", "TC38_WORK", "TC39_WORK", "TC48_WORK",
            "TC49_LOG_DIR",
            "TC52_WORK", "TC52_RESULTS", "TC53_WORK", "TC53_RESULTS",
        ):
            cls.environment[name] = cls.temporary.name
        cls.models = {}
        for path in sorted(HERE.glob("docker-compose*.yml")):
            command = [
                "docker", "compose", "--env-file", os.devnull, "--profile", "*",
            ]
            if path.stem.split(".")[-1] in TRANSFER_OVERRIDES:
                command += ["-f", str(HERE / "docker-compose.kafka-transfer.yml")]
            elif path.stem.split(".")[-1] == "tc50":
                command += ["-f", str(HERE / "docker-compose.yml")]
            command += ["-f", str(path), "config", "--format", "json"]
            completed = subprocess.run(
                command, cwd=HERE, env=cls.environment, capture_output=True,
                text=True, timeout=30,
            )
            if completed.returncode:
                raise AssertionError(f"{path.name}: {completed.stderr}")
            cls.models[path.name] = json.loads(completed.stdout)

    def assert_qualified(self, image):
        registry, separator, _ = image.partition("/")
        self.assertTrue(separator, f"Unqualified image: {image}")
        self.assertTrue(
            registry == "localhost" or "." in registry or ":" in registry,
            f"Unqualified registry: {image}",
        )

    def test_all_images_and_build_defaults_are_qualified(self):
        for filename, model in self.models.items():
            for name, service in model["services"].items():
                with self.subTest(file=filename, service=name):
                    if "image" in service:
                        self.assert_qualified(service["image"])
                    else:
                        self.assertIn("build", service)
                    base = service.get("build", {}).get("args", {}).get("BASE_IMAGE")
                    if base:
                        self.assert_qualified(base)
        for name in ("Dockerfile", "Dockerfile.tc8-systemd", "Dockerfile.integrity-report"):
            text = (HERE / name).read_text()
            for image in re.findall(r"^(?:FROM |ARG BASE_IMAGE=)(\S+)", text, re.M):
                if not image.startswith("${"):
                    self.assert_qualified(image)
        for line in (HERE / ".env.example").read_text().splitlines():
            if re.match(r"(?:UPSTREAM_BASE|DOWNSTREAM_BASE|KAFKA|DEDUP)_IMAGE=", line):
                self.assert_qualified(line.split("=", 1)[1])

    def test_shared_bind_mounts_are_labeled_without_relabeling_cgroups(self):
        for filename, model in self.models.items():
            for name, service in model["services"].items():
                for volume in service.get("volumes", []):
                    if volume["type"] != "bind":
                        continue
                    with self.subTest(file=filename, service=name, mount=volume):
                        label = volume.get("bind", {}).get("selinux")
                        if volume["source"] == "/sys/fs/cgroup":
                            self.assertIsNone(label)
                        else:
                            self.assertEqual(label, "z")

    def test_main_stack_preserves_names_used_by_runner_and_hooks(self):
        main = self.models["docker-compose.yml"]
        for name, service in main["services"].items():
            self.assertEqual(
                service["container_name"], f"airgap-tc08-portability-{name}-1", name
            )
        self.assertEqual(main["networks"]["airgap"]["name"], "airgap-tc08-portability_airgap")
        for filename, model in self.models.items():
            if filename != "docker-compose.yml":
                for name, service in model["services"].items():
                    if filename == "docker-compose.tc50.yml" and name in main["services"]:
                        self.assertEqual(service.get("container_name"),
                                         main["services"][name].get("container_name"))
                    else:
                        self.assertNotIn("container_name", service, filename)

    def test_application_images_are_project_scoped_with_matching_build_bases(self):
        for filename, model in self.models.items():
            images = {}
            for name, service in model["services"].items():
                image = service.get("image", "")
                if not image.startswith("localhost/"):
                    continue
                with self.subTest(file=filename, service=name):
                    self.assertTrue(image.startswith("localhost/airgap-tc08-portability-"), image)
                    if "build" not in service:
                        self.assertTrue(any(
                            other.get("image") == image and "build" in other
                            for other in model["services"].values()
                        ), f"{name} must reuse an image built by this project")
                        continue
                    self.assertEqual(service["pull_policy"], "build")
                    base = service["build"]["args"]["BASE_IMAGE"]
                    if image in images:
                        self.assertEqual(images[image], base, "different bases share an image tag")
                    images[image] = base

    def test_every_compose_image_and_build_base_is_overridable(self):
        for path in sorted(HERE.glob("docker-compose*.yml")):
            for line in path.read_text().splitlines():
                if re.match(r"\s+(?:image|BASE_IMAGE):", line):
                    self.assertIn("${", line, f"{path.name}: {line}")

    def test_role_image_overrides_reach_every_service(self):
        overrides = {
            "AIRGAP_BASE_IMAGE": "example.org/test/base:override",
            "UPSTREAM_BASE_IMAGE": "example.org/test/upstream:override",
            "DOWNSTREAM_BASE_IMAGE": "example.org/test/downstream:override",
            "KAFKA_IMAGE": "example.org/test/kafka:override",
            "DEDUP_IMAGE": "example.org/test/jvm:override",
            "LG_IMAGE": "example.org/test/lg:override",
            "SYSTEMD_BASE_IMAGE": "example.org/test/systemd:override",
            "ELASTICSEARCH_IMAGE": "example.org/test/elasticsearch:override",
            "KIBANA_IMAGE": "example.org/test/kibana:override",
            "TC7_GO_IMAGE": "example.org/test/go:override",
            "TC8_SETTLE_IMAGE": "example.org/test/busybox:override",
        }
        for filename, original in self.models.items():
            command = ["docker", "compose", "--env-file", os.devnull, "--profile", "*"]
            if Path(filename).stem.split(".")[-1] in TRANSFER_OVERRIDES:
                command += ["-f", str(HERE / "docker-compose.kafka-transfer.yml")]
            elif Path(filename).stem.split(".")[-1] == "tc50":
                command += ["-f", str(HERE / "docker-compose.yml")]
            command += ["-f", str(HERE / filename), "config", "--format", "json"]
            completed = subprocess.run(
                command, cwd=HERE, env={**self.environment, **overrides},
                capture_output=True, text=True, timeout=30,
            )
            self.assertEqual(completed.returncode, 0, completed.stderr)
            changed = json.loads(completed.stdout)
            for name, before in original["services"].items():
                after = changed["services"][name]
                with self.subTest(file=filename, service=name):
                    if "build" in before:
                        role = "SYSTEMD" if name == "systemd" else (
                            "UPSTREAM" if "upstream" in name or name == "resend" else "DOWNSTREAM"
                        )
                        self.assertEqual(after["build"]["args"]["BASE_IMAGE"], overrides[f"{role}_BASE_IMAGE"])
                    elif before.get("image", "").startswith("localhost/"):
                        self.assertEqual(after["image"], before["image"])
                    elif "image" in before:
                        self.assertNotEqual(before["image"], after["image"], name)

    def render_kafka_model(self, filename, **overrides):
        command = ["docker", "compose", "--env-file", os.devnull, "--profile", "*"]
        if Path(filename).stem.split(".")[-1] in TRANSFER_OVERRIDES:
            command += ["-f", str(HERE / "docker-compose.kafka-transfer.yml")]
        elif Path(filename).stem.split(".")[-1] == "tc50":
            command += ["-f", str(HERE / "docker-compose.yml")]
        command += ["-f", str(HERE / filename), "config", "--format", "json"]
        environment = dict(self.environment, AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE="128",
                           AIRGAP_DOWNSTREAM_BATCH_SIZE="32", **overrides)
        completed = subprocess.run(command, cwd=HERE, env=environment, capture_output=True, text=True, timeout=30)
        self.assertEqual(completed.returncode, 0, completed.stderr)
        return json.loads(completed.stdout)

    def test_calibrated_kafka_settings_reach_every_application_service(self):
        checked = 0
        for filename in self.models:
            model = self.render_kafka_model(filename)
            for name, service in model["services"].items():
                command = service.get("command") or []
                entrypoint = service.get("entrypoint") or []
                roles = []
                if command and command[0] in ("upstream", "downstream"):
                    roles.append(command[0])
                elif entrypoint and Path(entrypoint[0]).name in ("upstream", "downstream"):
                    roles.append(Path(entrypoint[0]).name)
                elif filename in ("docker-compose.tc56.yml", "docker-compose.tc57.yml") and name == "tests":
                    roles = ["upstream", "downstream"]
                for role in roles:
                    with self.subTest(file=filename, service=name, role=role):
                        variable, expected = (
                            ("AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE", "128") if role == "upstream"
                            else ("AIRGAP_DOWNSTREAM_BATCH_SIZE", "32")
                        )
                        self.assertEqual(service.get("environment", {}).get(variable), expected)
                        checked += 1
        self.assertGreater(checked, 30, "Check actual application services, not only helper containers")

    def test_stress_and_batching_test_overrides_win_over_calibration(self):
        stress = self.render_kafka_model("docker-compose.tc52.yml", TC52_KAFKA_POLL_SIZE="7", TC52_BATCH_SIZE="64")
        self.assertEqual(stress["services"]["upstream"]["environment"]["AIRGAP_UPSTREAM_KAFKA_CHANNEL_BUFFER_SIZE"], "7")
        self.assertEqual(stress["services"]["downstream"]["environment"]["AIRGAP_DOWNSTREAM_BATCH_SIZE"], "64")
        batching = self.render_kafka_model("docker-compose.tc53.yml", TC53_BATCH_SIZE="16")
        self.assertEqual(batching["services"]["downstream"]["environment"]["AIRGAP_DOWNSTREAM_BATCH_SIZE"], "16")

    def test_loggenerator_uses_readonly_script_mount_and_shell(self):
        for filename in ("docker-compose.yml", "docker-compose.tc16.yml"):
            model = self.models[filename]
            self.assertNotIn("configs", model)
            for name, service in model["services"].items():
                if not name.startswith("lg-"):
                    continue
                with self.subTest(file=filename, service=name):
                    self.assertEqual(
                        service["entrypoint"], ["/bin/sh", "/airgap/lg-entrypoint.sh"]
                    )
                    mounts = [
                        volume for volume in service["volumes"]
                        if volume["target"] == "/airgap/lg-entrypoint.sh"
                    ]
                    self.assertEqual(len(mounts), 1)
                    self.assertEqual(mounts[0]["source"], str(HERE / "lg-entrypoint.sh"))
                    self.assertTrue(mounts[0]["read_only"])

    def test_auxiliary_compose_images_are_overridable(self):
        root = HERE.parent.parent
        overrides = {
            name: f"example.org/test/{name.lower()}:override"
            for name in (
                "ROCKY_IMAGE", "UBUNTU_IMAGE", "ALPINE_IMAGE", "KAFKA_IMAGE",
                "UPSTREAM_BASE_IMAGE", "DOWNSTREAM_BASE_IMAGE", "CHAOS_BASE_IMAGE",
                "DEDUP_IMAGE", "DEDUP_PACKAGE_BASE_IMAGE",
            )
        }
        for path in (
            root / "docker-compose.yml",
            root / "tests/docker-compose.yml",
            root / "tests/chaos-testing/docker-compose.yml",
        ):
            completed = subprocess.run(
                ["docker", "compose", "--env-file", os.devnull, "-f", str(path),
                 "config", "--format", "json"],
                cwd=root, env={**self.environment, **overrides},
                capture_output=True, text=True, timeout=30,
            )
            self.assertEqual(completed.returncode, 0, completed.stderr)
            for name, service in json.loads(completed.stdout)["services"].items():
                with self.subTest(file=path, service=name):
                    self.assertIn(service["image"], overrides.values())
                    self.assertNotIn("container_name", service)


@unittest.skipUnless(shutil.which("docker"), "Docker Compose CLI is required")
class TC6StartupTests(unittest.TestCase):
    def test_tc6_waits_for_local_udp_listener_without_changing_other_cases(self):
        environment = {
            key: os.environ[key] for key in ("PATH", "HOME") if key in os.environ
        }
        command = [
            "docker", "compose", "--env-file", os.devnull, "--profile", "*",
            "-f", str(HERE / "docker-compose.yml"), "config", "--format", "json",
        ]
        baseline = subprocess.run(
            command, cwd=HERE, env=environment, capture_output=True, text=True, timeout=30,
        )
        self.assertEqual(baseline.returncode, 0, baseline.stderr)
        main = json.loads(baseline.stdout)["services"]
        self.assertTrue(main["downstream"]["healthcheck"]["disable"])
        self.assertEqual(
            main["upstream-a"]["depends_on"]["downstream"]["condition"],
            "service_started",
        )
        self.assertFalse(main["upstream-a"]["depends_on"]["downstream"]["required"])
        completed = subprocess.run(
            ["bash", "-c", 'set -a; source testcases/06.env; exec "$@"', "tc6", *command],
            cwd=HERE, env=environment, capture_output=True, text=True, timeout=30,
        )
        self.assertEqual(completed.returncode, 0, completed.stderr)
        services = json.loads(completed.stdout)["services"]
        dependency = services["upstream-a"]["depends_on"]["downstream"]
        self.assertEqual(dependency["condition"], "service_healthy")
        self.assertTrue(dependency["required"], "an unhealthy downstream must block startup")
        healthcheck = services["downstream"]["healthcheck"]
        self.assertFalse(healthcheck.get("disable", False))
        self.assertEqual(
            healthcheck["test"],
            ["CMD-SHELL", "ss -H -uln 'sport = :1234' | grep -q ."],
        )


class BrokerPermissionTests(unittest.TestCase):
    def test_existing_and_new_broker_files_readable_without_exposing_ca_key(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            env_dir = root / "tests/env"
            env_dir.mkdir(parents=True)
            script = env_dir / "generate-kafka-certs.sh"
            shutil.copy2(HERE / script.name, script)
            ssl = root / "certs/kafka/ssl"
            ssl.mkdir(parents=True)
            ca = ssl / "testenv-ca.key"
            ca.write_text("private test CA fixture")
            ca.chmod(0o600)
            (ssl / "testenv-ca.crt").write_text(
                "-----BEGIN CERTIFICATE-----\nfixture\n-----END CERTIFICATE-----\n"
            )
            brokers = [
                ssl / f"{name}.keystore.jks"
                for name in ("kafka-upstream", "kafka-upstream-b", "kafka-downstream")
            ]
            credentials = [
                ssl / name for name in (
                    "kafka-keystore-creds", "kafka-key-creds", "kafka-truststore-creds"
                )
            ]
            for path in brokers + credentials:
                path.write_text(f"existing {path.name}")
                path.chmod(0o600)
            client = root / "certs/tmp"
            client.mkdir()
            for name in ("airgap-upstream", "airgap-downstream"):
                for suffix in ("key", "crt", "key.enc", "pw"):
                    (client / f"{name}.{suffix}").write_text("client fixture")

            tools = root / "tools"
            tools.mkdir()
            openssl = tools / "openssl"
            openssl.write_text(
                '#!/bin/sh\n'
                'case "$*" in *-fingerprint*) echo "SHA256 Fingerprint=AB:CD"; exit 0;; esac\n'
                'while [ "$#" -gt 0 ]; do\n'
                '  if [ "$1" = -out ]; then printf generated > "$2"; exit 0; fi\n'
                '  shift\n'
                'done\n'
                'echo "Unexpected openssl invocation" >&2\nexit 1\n'
            )
            keytool = tools / "keytool"
            keytool.write_text(
                '#!/bin/sh\n'
                '[ "$1" != -list ] || exit 1\n'
                '[ "$1" = -importcert ] || exit 2\n'
                'while [ "$#" -gt 0 ]; do\n'
                '  if [ "$1" = -keystore ]; then printf trust > "$2"; exit 0; fi\n'
                '  shift\n'
                'done\nexit 2\n'
            )
            for tool in (openssl, keytool):
                tool.chmod(0o755)
            environment = dict(os.environ)
            environment["PATH"] = f"{tools}:{os.environ['PATH']}"
            for existing in (True, False):
                with self.subTest(existing=existing):
                    if not existing:
                        brokers[0].unlink()
                        credentials[0].unlink()
                    completed = subprocess.run(
                        ["bash", str(script)], env=environment, capture_output=True,
                        text=True, timeout=15,
                    )
                    self.assertEqual(
                        completed.returncode, 0, completed.stdout + completed.stderr
                    )
                    for path in brokers + credentials + [ssl / "kafka-trust.jks"]:
                        self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o644, path)
                    self.assertEqual(stat.S_IMODE(ca.stat().st_mode), 0o600)
                    self.assertEqual(ca.read_text(), "private test CA fixture")
                    self.assertEqual(
                        brokers[1].read_text(), f"existing {brokers[1].name}"
                    )


if __name__ == "__main__":
    unittest.main()
