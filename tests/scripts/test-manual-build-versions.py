"""Regression tests for manual versions and the staged-version warning."""

import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]
HOOK = ROOT / "tests/scripts/check-staged-versions.sh"


class ManualVersionTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        for directory in ("build", "src/version", "java-streams", "tests/scripts", "bin"):
            (self.root / directory).mkdir(parents=True, exist_ok=True)
        for name in ("variables.mk", "java.mk", "go.mk"):
            shutil.copy2(ROOT / "build" / name, self.root / "build" / name)
        self.go = self.root / "src/version/version.go"
        self.pom = self.root / "java-streams/pom.xml"
        self.go.write_text('package version\n\nvar GitVersion = "1.2.3"\n')
        self.pom.write_text("<project>\n  <version>1.2.3</version>\n</project>\n")
        (self.root / "Makefile").write_text(
            "include build/variables.mk\ninclude build/java.mk\ninclude build/go.mk\n"
            ".PHONY: nfpm print-version\nnfpm:\n\t@true\n"
            "print-version:\n\t@printf '%s\\n' '$(PKG_VERSION)'\n"
        )
        mvn = self.root / "bin/mvn"
        mvn.write_text(
            '#!/bin/sh\nprintf "%s\\n" "$*" >> ../maven-calls\n'
            'mkdir -p target\n'
            'if [ "${MOCK_MISSING_JAR:-0}" != 1 ]; then\n'
            '  printf jar > target/air-gap-deduplication-fat-1.2.3-linux-amd64.jar\nfi\n'
        )
        mvn.chmod(0o755)
        verifier = self.root / "tests/scripts/verify-dedup-native-libraries.sh"
        verifier.write_text('#!/bin/sh\n[ -s "$1" ] && printf "%s\\n" "$1" > verified\n')
        verifier.chmod(0o755)
        self.env = dict(os.environ, PATH=f"{self.root / 'bin'}:{os.environ['PATH']}")

    def run_command(self, *args, env=None):
        return subprocess.run(args, cwd=self.root, env=env or self.env,
                              capture_output=True, text=True, timeout=30)

    def test_builds_do_not_rewrite_versions_and_package_override_is_independent(self):
        original_go, original_pom = self.go.read_text(), self.pom.read_text()
        result = self.run_command("make", "build-java", "PKG_VERSION=9.9.9")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.pom.read_text(), original_pom)
        self.assertEqual((self.root / "maven-calls").read_text().splitlines(),
                         ["clean package -DskipTests -Dbuild.number=2"])
        self.assertEqual((self.root / "verified").read_text().strip(),
                         "java-streams/target/air-gap-deduplication-fat-1.2.3-linux-amd64.jar")
        result = self.run_command("make", "-n", "upstream")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("Generating version file", result.stdout)
        self.assertEqual(self.go.read_text(), original_go)
        for args, version in [((), "1.2.3"), (("PKG_VERSION=8.7.6",), "8.7.6")]:
            result = self.run_command("make", "-s", "print-version", *args)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.strip(), version)

    def test_java_build_reports_missing_jar(self):
        result = self.run_command("make", "build-java",
                                  env=dict(self.env, MOCK_MISSING_JAR="1"))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Expected exactly one Linux AMD64 deduplication JAR", result.stderr)

    def test_hook_checks_index_not_worktree_and_does_not_block(self):
        self.assertEqual(self.run_command("git", "init", "-q").returncode, 0)
        self.assertEqual(self.run_command("git", "add", "src/version/version.go",
                                          "java-streams/pom.xml").returncode, 0)
        self.pom.write_text("<project>\n  <version>2.0.0</version>\n</project>\n")
        result = self.run_command("sh", str(HOOK))
        self.assertEqual(result.returncode, 0)
        self.assertEqual(result.stderr, "")
        self.assertEqual(self.run_command("git", "add", "java-streams/pom.xml").returncode, 0)
        self.pom.write_text("<project>\n  <version>1.2.3</version>\n</project>\n")
        result = self.run_command("sh", str(HOOK))
        self.assertEqual(result.returncode, 0)
        self.assertIn("Go=1.2.3, Java=2.0.0", result.stderr)

    def test_hook_warns_when_staged_version_cannot_be_read(self):
        self.assertEqual(self.run_command("git", "init", "-q").returncode, 0)
        result = self.run_command("sh", str(HOOK))
        self.assertEqual(result.returncode, 0)
        self.assertIn("version comparison skipped", result.stderr)


if __name__ == "__main__":
    unittest.main()
