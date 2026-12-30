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
