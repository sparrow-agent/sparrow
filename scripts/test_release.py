import json
import tarfile
from contextlib import nullcontext
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import release as r


class PackageTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name) / r.TARGET
        self.dir.mkdir()
        self.version = "0.1.0-beta.2"
        self.archive = f"sparrow-{self.version}-{r.TARGET}.tar.gz"
        self.url = f"https://github.com/{r.REPO}/releases/download/v{self.version}/"
        self.manifest = dict(version=self.version, notes="更新", size=3,
                             url=self.url + self.archive, signature="a", signature2="b")
        (self.dir / "Sparrow.app").mkdir()
        for name in ("install.sh", f"sparrow-{self.version}-arm64.dmg", self.archive):
            (self.dir / name).write_bytes(b"abc")
        self.checksums()

    def checksums(self):
        lines = [f"{r.sha(p)}  {p.name}\n" for p in self.dir.iterdir()
                 if p.is_file() and p.name != r.MANIFEST]
        (self.dir.parent / "SHA256SUMS").write_text("".join(lines))

    def verify(self):
        (self.dir / r.MANIFEST).write_text(json.dumps(self.manifest))
        return r.assets(self.dir, self.version, True)

    def test_manifest(self):
        self.assertEqual(self.verify()[-1].name, r.MANIFEST)
        for key, bad in (("version", "0.1.0"), ("size", 2), ("url", "other"),
                         ("signature", " "), ("signature2", "")):
            with self.subTest(key=key), patch.dict(self.manifest, {key: bad}):
                with self.assertRaises(SystemExit):
                    self.verify()
        (self.dir / self.archive).write_bytes(b"xyz")
        with self.assertRaisesRegex(SystemExit, "SHA256"):
            self.verify()

    def test_delta(self):
        name = f"sparrow-0.1.0-beta.1-to-{self.version}-{r.TARGET}.delta"
        self.manifest["deltas"] = [{"from": "0.1.0-beta.1", "url": self.url + name,
                                    "size": 3, "signature": "a", "signature2": "b"}]
        with self.assertRaises(FileNotFoundError):
            self.verify()
        (self.dir / name).write_bytes(b"abc")
        self.checksums()
        self.assertIn(self.dir / name, self.verify())

    def test_architecture(self):
        exe = self.dir / "Sparrow.app/Contents/MacOS/Sparrow"
        exe.parent.mkdir(parents=True)
        exe.touch(mode=0o755)
        with patch.object(r, "run", side_effect=["dev.sparrow-agent.sparrow", self.version, "x86_64"]):
            with self.assertRaisesRegex(SystemExit, "arm64"):
                r.bundle(self.dir, self.version)

    def test_terminal_library(self):
        contents = self.dir / "Sparrow.app/Contents"
        exe = contents / "MacOS/Sparrow"
        exe.parent.mkdir(parents=True)
        exe.touch(mode=0o755)
        lib = contents / "Resources/libghostty-vt.dylib"
        lib.parent.mkdir()
        info = ["dev.sparrow-agent.sparrow", self.version, "arm64"]
        for redirect in (False, True):
            if redirect:
                lib.symlink_to(exe)
            with patch.object(r, "run", side_effect=info):
                with self.assertRaisesRegex(SystemExit, "missing or redirected"):
                    r.bundle(self.dir, self.version)
        lib.unlink()
        lib.touch()
        with patch.object(r, "run", side_effect=info + ["x86_64"]):
            with self.assertRaisesRegex(SystemExit, "arm64 libghostty"):
                r.bundle(self.dir, self.version)
        with patch.object(r, "run", side_effect=info + ["arm64", subprocess.CalledProcessError(1, "codesign")]) as run:
            with self.assertRaises(subprocess.CalledProcessError):
                r.bundle(self.dir, self.version)
            run.assert_called_with("codesign", "--verify", "--strict", lib)

    def test_final_dmg_library(self):
        relative = Path("Contents/Resources/libghostty-vt.dylib")
        staged = self.dir / "Sparrow.app" / relative
        staged.parent.mkdir(parents=True)
        staged.write_bytes(b"abc")
        mounted = self.dir.parent / "mounted/Sparrow.app"
        lib = mounted / relative
        lib.parent.mkdir(parents=True)
        with patch.object(r, "mounted_image", return_value=nullcontext(mounted)):
            for content in (None, b"xyz"):
                if content:
                    lib.write_bytes(content)
                (self.dir / f"sparrow-{self.version}-arm64.dmg").write_bytes(content or b"missing")
                self.checksums()
                self.verify()
                with self.assertRaisesRegex(SystemExit, "DMG file"):
                    r.final_assets(self.dir, self.version, False)

    def test_final_update_library(self):
        staged = self.dir / "Sparrow.app"
        lib = staged / "Contents/Resources/libghostty-vt.dylib"
        lib.parent.mkdir(parents=True)
        archive = self.dir / self.archive
        for case in ("ok", "missing", "different", "link", "escape", "duplicate"):
            with self.subTest(case=case):
                lib.write_bytes(b"abc")
                if case == "missing":
                    lib.unlink()
                elif case == "different":
                    lib.write_bytes(b"xyz")
                elif case == "link":
                    lib.unlink()
                    lib.symlink_to("/outside")
                with tarfile.open(archive, "w:gz") as tar:
                    tar.add(staged, arcname="Sparrow.app")
                    if case == "escape":
                        tar.addfile(tarfile.TarInfo("../outside"))
                    if case == "duplicate":
                        tar.add(lib, arcname=lib.relative_to(self.dir).as_posix())
                if lib.is_symlink():
                    lib.unlink()
                lib.write_bytes(b"abc")
                self.manifest["size"] = archive.stat().st_size
                self.checksums()
                self.verify()
                if case == "ok":
                    r.check_archive(staged, archive)
                else:
                    with self.assertRaisesRegex(SystemExit, "update"):
                        r.final_assets(self.dir, self.version, True)

    def test_final_executable_mode(self):
        app = self.dir / "Sparrow.app"
        executable = "Contents/MacOS/Sparrow"
        library = "Contents/Resources/libghostty-vt.dylib"
        mounted = self.dir.parent / "mounted/Sparrow.app"
        for root in (app, mounted):
            for name in (executable, library, "Contents/Info.plist"):
                file = root / name
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_bytes(b"identical")
                file.chmod(0o755 if name == executable else 0o644)
        (mounted / executable).chmod(0o644)
        with patch.object(r, "mounted_image", return_value=nullcontext(mounted)):
            with self.assertRaisesRegex(SystemExit, "DMG permissions differ"):
                r.final_assets(self.dir, self.version, False)

        def strip_execute(member):
            if member.name == "Sparrow.app/" + executable:
                member.mode = 0o644
            return member

        archive = self.dir / self.archive
        with tarfile.open(archive, "w:gz") as tar:
            tar.add(app, arcname="Sparrow.app", filter=strip_execute)
        self.manifest["size"] = archive.stat().st_size
        self.checksums()
        self.verify()
        with self.assertRaisesRegex(SystemExit, "update permissions differ"):
            r.final_assets(self.dir, self.version, True)

    def test_build_guards(self):
        for args in (["--snapshot", "--platform", "darwin/amd64"],
                     ["--upload", "--version", "v0.1.0-beta.1"],
                     ["--snapshot", "--version", "vv0.1.0"]):
            with self.subTest(args=args):
                result = subprocess.run(["bash", "scripts/release-build.sh", *args],
                                        env={"PATH": os.environ["PATH"]}, capture_output=True)
                self.assertNotEqual(result.returncode, 0)


class DraftTests(unittest.TestCase):
    tag = "v0.1.0-beta.1"
    draft = dict(id=1, tag_name=tag, target_commitish="abc", draft=True,
                 prerelease=True, body="notes", assets=[])

    @patch.object(r, "api")
    def test_create_and_retry(self, api):
        api.side_effect = [[[]], self.draft, [[self.draft]]]
        for _ in range(2):
            self.assertEqual(r.prepare(self.tag, "abc", "notes"), 1)
        self.assertEqual(api.call_count, 3)

    @patch.object(r, "api")
    def test_stop_before_write(self, api):
        for change in (dict(draft=False), dict(target_commitish="moved"), dict(prerelease=False)):
            api.reset_mock()
            api.return_value = [[dict(self.draft, **change)]]
            with self.assertRaises(SystemExit):
                r.prepare(self.tag, "abc", "notes")
            api.assert_called_once()
        api.side_effect = OSError("offline")
        with self.assertRaises(OSError):
            r.prepare(self.tag, "abc", "notes")

    def test_remote(self):
        item = {"assets": [dict(name="a", digest="sha256:abc", state="uploaded")]}
        r.check_remote(item, {"a": "sha256:abc"})
        for expected in ({}, {"a": "changed"}, {"a": "sha256:abc", "b": "missing"}):
            with self.assertRaises(SystemExit):
                r.check_remote(item, expected)

    @patch.dict(os.environ, GITHUB_REF_NAME=tag, GITHUB_SHA="abc", RELEASE_ID="1",
                ASSET_HASHES=json.dumps({r.MANIFEST: "sha256:abc"}))
    @patch.object(r, "notes", return_value="notes")
    @patch.object(r, "validate_target")
    @patch.object(r, "api")
    def test_publish_rechecks_before_patch(self, api, target, notes):
        item = dict(self.draft, assets=[dict(name=r.MANIFEST, digest="sha256:abc", state="uploaded")])
        api.side_effect = [item, dict(item, draft=False)]
        with patch.object(r, "check_notes"), self.assertRaisesRegex(SystemExit, "draft"):
            r.release("publish")
        self.assertEqual(target.call_count, 2)
        self.assertEqual(api.call_count, 2)
        self.assertEqual(api.call_args.args, (r.API + "/1",))

    def test_version_order(self):
        versions = ["0.1.0-beta.2", "0.1.0-beta.10", "0.1.0", "0.2.0-beta.1"]
        self.assertEqual(sorted(reversed(versions), key=r.version_key), versions)

    @patch.object(r, "releases")
    def test_latest(self, releases):
        releases.return_value = [
            dict(tag_name="v1.10.0", draft=False, prerelease=False),
            dict(tag_name="v2.0.0", draft=True, prerelease=False),
            dict(tag_name="v2.0.0-beta.1", draft=False, prerelease=True),
        ]
        self.assertIn("make_latest=false", r.publish_flags("v2.0.0-beta.2"))
        releases.assert_not_called()
        self.assertIn("make_latest=false", r.publish_flags("v1.9.1"))
        self.assertIn("make_latest=true", r.publish_flags("v1.10.1"))

    @patch.object(r, "run", return_value="abc")
    @patch.object(r, "api")
    def test_tag_ancestry(self, api, run):
        tag = "v" + json.loads(Path("mygo.json").read_text())["version"]
        with patch.dict(os.environ, GITHUB_REPOSITORY=r.REPO, GITHUB_REF="refs/tags/" + tag):
            api.side_effect = [{"sha": "def"}]
            with self.assertRaisesRegex(SystemExit, "moved"):
                r.validate_target(tag, "abc")
            api.side_effect = [{"sha": "abc"}, {"merge_base_commit": {"sha": "parent"}}]
            with self.assertRaisesRegex(SystemExit, "not on main"):
                r.validate_target(tag, "abc")
            api.side_effect = [{"sha": "abc"}, {"merge_base_commit": {"sha": "abc"}}]
            r.validate_target(tag, "abc")
