"""Exercise the scheduled Ubuntu planner without calling GitHub."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import textwrap
import unittest


class Nightly(unittest.TestCase):
    def test_history(self):
        workflow = Path(".github/workflows/macos.yml").read_text()
        planner = textwrap.dedent(workflow.split("run: |\n", 1)[1].split("\n  macos-check:", 1)[0])
        mock = r"""
gh() {
  if [[ $2 == */workflows/* ]]; then
    if ((COUNT)); then seq 1 "$COUNT"; fi
  else
    local id=${2%/jobs}
    jq -r "$4" "${id##*/}.json"
  fi
}
"""
        for history, skip in [
                ([], False), (["success"], True), (["skipped", "success"], True),
                (["legacy"], False), (["failure", "success"], False),
                (["cancelled", "success"], False), (["upload-skipped"], False)]:
            with self.subTest(history=history), tempfile.TemporaryDirectory() as tmp:
                for i, status in enumerate(history, 1):
                    job = dict(name="macos-check", conclusion=status, steps=[])
                    if status == "legacy":
                        job["conclusion"] = "success"
                    else:
                        if status == "upload-skipped":
                            job["conclusion"], status = "success", "skipped"
                        job["steps"].append(dict(name="Upload verified DMG", conclusion=status))
                    Path(tmp, f"{i}.json").write_text(json.dumps(dict(jobs=[job])))
                output = Path(tmp, "output")
                output.touch()
                subprocess.run(["bash", "-euc", mock + planner], check=True, cwd=tmp,
                               env=dict(os.environ, COUNT=str(len(history)), GITHUB_OUTPUT=str(output),
                                        GITHUB_REPOSITORY="example/test", GITHUB_SHA="abc"))
                self.assertEqual(output.read_text().strip(), "skip=true" if skip else "")

    def test_missing_apple_credentials(self):
        result = subprocess.run(["bash", "scripts/configure-apple-release.sh"], capture_output=True,
                                env=dict(PATH=os.environ["PATH"], GITHUB_ACTIONS="true",
                                         RUNNER_ENVIRONMENT="github-hosted", RUNNER_OS="macOS"))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(b"MACOS_CERTIFICATE", result.stderr)

    def test_notary_uses_certificate_keychain(self):
        script = Path("scripts/configure-apple-release.sh").resolve()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "mygo.json").write_text('{"macos":{}}')
            mocks = {
                "security": """
case "$1" in
  create-keychain) echo "$4" > created ;;
  find-identity) echo '1) TEST "Developer ID Application: Example (TEAM)"' ;;
esac
""",
                "base64": "cat",
                "xcrun": 'test "$4" = --keychain && echo "$5" > profile',
            }
            for name, body in mocks.items():
                tool = root / name
                tool.write_text("#!/bin/sh\n" + body + "\n")
                tool.chmod(0o700)
            subprocess.run(["bash", script], check=True, cwd=root, env=dict(
                PATH=tmp + os.pathsep + os.environ["PATH"], RUNNER_TEMP=tmp,
                RUNNER_ENVIRONMENT="github-hosted", RUNNER_OS="macOS", GITHUB_ACTIONS="true",
                MACOS_CERTIFICATE="mock", MACOS_CERTIFICATE_PASSWORD="mock",
                APPLE_ID="mock", APPLE_TEAM_ID="TEAM", APPLE_APP_PASSWORD="mock"))
            chain = (root / "created").read_text().strip()
            self.assertTrue(chain.startswith(tmp + "/"))
            self.assertEqual((root / "profile").read_text().strip(), chain)
            config = json.loads((root / "mygo.json").read_text())
            self.assertEqual(config["macos"]["notarize"]["keychain"], chain)
