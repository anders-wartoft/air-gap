"""Regression tests for manually maintained Go and Java build versions."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]


class ManualBuildVersionTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        for directory in ("build", "src/version", "java-streams", "tests/scripts", "bin"):
            (self.root / directory).mkdir(parents=True, exist_ok=True)
        for name in ("variables.mk", "java.mk"):
            shutil.copy2(ROOT / "build" / name, self.root / "build" / name)
        (self.root / "src/version/version.go").write_text(
            'package version\n\nvar GitVersion = "1.2.3"\n'
        )
        (self.root / "java-streams/pom.xml").write_text("<project><version>4.5.6</version></project>\n")
        (self.root / "Makefile").write_text(
            "include build/variables.mk\ninclude build/java.mk\n"
            ".PHONY: nfpm print-version\n"
            "nfpm:\n\t@true\n"
            "print-version:\n\t@printf '%s\\n' '$(PKG_VERSION)'\n"
        )
        mvn = self.root / "bin/mvn"
        mvn.write_text(
            '#!/bin/sh\n'
            'printf "%s\\n" "$*" >> ../maven-calls\n'
            'mkdir -p target\n'
            'if [ "${MOCK_MISSING_JAR:-0}" != 1 ]; then\n'
            '  printf jar > target/air-gap-deduplication-fat-4.5.6-linux-amd64.jar\n'
            'fi\n'
        )
        mvn.chmod(0o755)
        verifier = self.root / "tests/scripts/verify-dedup-native-libraries.sh"
        verifier.write_text('#!/bin/sh\n[ -s "$1" ] && printf "%s\\n" "$1" > verified\n')
        verifier.chmod(0o755)
        self.environment = dict(os.environ, PATH=f"{self.root / 'bin'}:{os.environ['PATH']}")

    def run_make(self, *args, env=None):
        return subprocess.run(
            ["make", *args], cwd=self.root, env=env or self.environment,
            capture_output=True, text=True, timeout=30,
        )

    def test_java_build_preserves_pom_and_uses_its_jar_with_package_override(self):
        pom = self.root / "java-streams/pom.xml"
        original = pom.read_text()
        result = self.run_make("build-java", "PKG_VERSION=9.9.9")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(pom.read_text(), original)
        self.assertEqual((self.root / "maven-calls").read_text().splitlines(),
                         ["clean package -DskipTests -Dbuild.number=2"])
        self.assertEqual((self.root / "java-streams/target/air-gap-deduplication-fat.jar").read_text(), "jar")
        self.assertEqual((self.root / "verified").read_text().strip(),
                         "java-streams/target/air-gap-deduplication-fat-4.5.6-linux-amd64.jar")

    def test_java_build_reports_missing_jar(self):
        env = dict(self.environment, MOCK_MISSING_JAR="1")
        result = self.run_make("build-java", env=env)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Expected exactly one Linux AMD64 deduplication JAR", result.stderr)

    def test_package_version_uses_go_version_and_supports_override(self):
        result = self.run_make("-s", "print-version")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), "1.2.3")
        override = self.run_make("-s", "print-version", "PKG_VERSION=8.7.6")
        self.assertEqual(override.returncode, 0, override.stderr)
        self.assertEqual(override.stdout.strip(), "8.7.6")


if __name__ == "__main__":
    unittest.main()
