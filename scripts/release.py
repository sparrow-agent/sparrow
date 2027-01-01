"""macOS package verification and GitHub draft promotion for Sparrow."""
import argparse
from contextlib import contextmanager
import tarfile
import tempfile
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import urllib.request

REPO = "sparrow-agent/sparrow"
API = f"repos/{REPO}/releases"
TARGET = "darwin-arm64"
MANIFEST = f"update-{TARGET}.json"
DIST = Path("dist") / TARGET
NUMBER = r"(?:0|[1-9][0-9]*)"
VERSION = rf"{NUMBER}\.{NUMBER}\.{NUMBER}(?:-beta\.{NUMBER})?"


def require(ok, message):
    if not ok:
        raise SystemExit(message)


def run(*args):
    return subprocess.check_output(args, text=True).strip()


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def version_key(version):
    require(re.fullmatch(VERSION, version), "invalid version")
    core, _, beta = version.partition("-beta.")
    return tuple(map(int, core.split("."))) + (not beta, int(beta or 0))


def permissions(path):
    return path.stat().st_mode & 0o777


def bundle(directory, version):
    app = directory / "Sparrow.app"
    binary = app / "Contents/MacOS/Sparrow"
    require(binary.is_file() and permissions(binary) & 0o100 and os.access(binary, os.X_OK), "missing executable")
    for key, value in {"CFBundleIdentifier": "dev.sparrow-agent.sparrow",
                       "CFBundleShortVersionString": version}.items():
        actual = run("/usr/libexec/PlistBuddy", "-c", f"Print :{key}", app / "Contents/Info.plist")
        require(actual == value, f"unexpected {key}: {actual}")
    require(run("lipo", "-archs", binary) == "arm64", "expected arm64")
    library = app / "Contents/Resources/libghostty-vt.dylib"
    require(library.is_file() and library.resolve() == app.resolve() / "Contents/Resources/libghostty-vt.dylib",
            "missing or redirected libghostty-vt.dylib")
    require(permissions(library) & 0o400, "unreadable terminal library")
    require(run("lipo", "-archs", library) == "arm64", "expected arm64 libghostty-vt.dylib")
    run("codesign", "--verify", "--strict", library)
    run("codesign", "--verify", "--deep", "--strict", app)
    run("hdiutil", "verify", directory / f"sparrow-{version}-arm64.dmg")


@contextmanager
def mounted_image(image):
    # Never recursively remove a mount point, even if detach fails.
    mount = Path(tempfile.mkdtemp(prefix="sparrow-image-"))
    try:
        run("hdiutil", "attach", "-readonly", "-nobrowse", "-noautoopen",
            "-mountpoint", mount, image)
        try:
            yield mount / "Sparrow.app"
        finally:
            run("hdiutil", "detach", mount)
    finally:
        if not mount.is_mount():
            mount.rmdir()


def check_archive(app, archive):
    # MyGo WriteArchive stores the app relative to its parent. Compare bytes
    # with the verified bundle without ever extracting a member to disk.
    expected = {p.relative_to(app.parent).as_posix(): p for p in [app, *app.rglob("*")]}
    with tarfile.open(archive, "r:gz") as tar:
        for member in tar:
            path = expected.pop(member.name, None)
            require(path is not None and not path.is_symlink(), f"unexpected update path: {member.name}")
            if member.isdir():
                require(path.is_dir(), f"wrong directory: {member.name}")
                continue
            require(member.isfile() and path.is_file() and member.size == path.stat().st_size,
                    f"invalid update file: {member.name}")
            require(member.mode & 0o777 == permissions(path), f"update permissions differ: {member.name}")
            with tar.extractfile(member) as stream:
                digest = hashlib.sha256()
                for block in iter(lambda: stream.read(1024 * 1024), b""):
                    digest.update(block)
            require(digest.hexdigest() == sha(path), f"update content differs: {member.name}")
    require(not expected, f"missing update files: {sorted(expected)}")


def final_assets(directory, version, signed):
    app = directory / "Sparrow.app"
    library = Path("Contents/Resources/libghostty-vt.dylib")
    if signed:
        check_archive(app, directory / f"sparrow-{version}-{TARGET}.tar.gz")
    with mounted_image(directory / f"sparrow-{version}-arm64.dmg") as installed:
        require(not installed.is_symlink() and installed.is_dir(), "missing DMG app")
        for relative in (library, Path("Contents/MacOS/Sparrow"), Path("Contents/Info.plist")):
            path = installed / relative
            require(path.is_file() and path.resolve() == installed.resolve() / relative and
                    sha(path) == sha(app / relative), f"missing or different DMG file: {relative}")
            require(permissions(path) == permissions(app / relative), f"DMG permissions differ: {relative}")
        require(permissions(installed / "Contents/MacOS/Sparrow") & 0o100, "DMG executable not runnable")
        require(permissions(installed / library) & 0o400, "DMG library not readable")
        run("codesign", "--verify", "--deep", "--strict", installed)
        run("codesign", "--verify", "--strict", installed / library)
        require(run("lipo", "-archs", installed / library) == "arm64", "wrong DMG library architecture")
        if not signed:
            subprocess.run(["bash", "scripts/check-terminal-bundle.sh", installed], check=True)


def verify_notarization(directory, version):
    app = directory / "Sparrow.app"
    dmg = directory / f"sparrow-{version}-arm64.dmg"
    run("spctl", "--assess", "--type", "execute", app)
    run("codesign", "--verify", "--strict", dmg)
    for artifact in (app, dmg):
        run("xcrun", "stapler", "validate", artifact)


def assets(directory, version, signed):
    require(re.fullmatch(VERSION, version), "invalid version")
    sums = directory.parent / "SHA256SUMS"
    expected = {f"sparrow-{version}-arm64.dmg", "install.sh"}
    if signed:
        manifest = json.loads((directory / MANIFEST).read_text())
        require(manifest["version"] == version and manifest["notes"].strip(), "wrong version or empty notes")
        base = f"https://github.com/{REPO}/releases/download/v{version}/"

        def archive(entry, name):
            require(name not in expected and entry["url"] == base + name, f"unexpected URL for {name}")
            require(type(entry["size"]) is int and entry["size"] == (directory / name).stat().st_size, f"wrong size for {name}")
            for field in ("signature", "signature2"):
                require(entry[field].strip(), f"missing {field}")
            expected.add(name)

        archive(manifest, f"sparrow-{version}-{TARGET}.tar.gz")
        deltas = manifest.get("deltas", [])
        require(isinstance(deltas, list), "invalid deltas")
        if not deltas:
            print("No applicable delta provided by MyGo, checking full archive only")
        for delta in deltas:
            old = delta["from"]
            require(version_key(old) < version_key(version), "invalid delta base")
            archive(delta, f"sparrow-{old}-to-{version}-{TARGET}.delta")

    lines = []
    for name in sorted(expected):
        path = directory / name
        require(path.is_file() and path.stat().st_size, f"missing or empty {name}")
        lines.append(f"{sha(path)}  {name}")
    require(sorted(sums.read_text().splitlines()) == sorted(lines), "SHA256SUMS mismatch")
    if signed:
        expected.add(MANIFEST)
    require({p.name for p in directory.iterdir()} == expected | {"Sparrow.app"}, "unexpected assets")
    # Upload manifests last. SHA256SUMS covers all other MyGo downloads.
    return [sums] + [directory / n for n in sorted(expected, key=lambda n: (n == MANIFEST, n))]


def api(path, *args):
    raw = run("gh", "api", path, *args)
    return json.loads(raw) if raw else None


def notes(tag):
    return run("bash", "scripts/extract-release-notes.sh", tag)


def check_notes(item, body):
    require(item["body"].replace("\r\n", "\n").strip() == body, "release notes changed")


def validate_target(tag, commit):
    config = json.loads(Path("mygo.json").read_text())
    require(re.fullmatch("v" + VERSION, tag) and tag == "v" + config["version"], "invalid tag")
    require(os.environ["GITHUB_REPOSITORY"] == config["updates"]["github"] == REPO, "wrong repo")
    require(os.environ["GITHUB_REF"] == "refs/tags/" + tag, "not a tag push")
    require(run("git", "rev-parse", "HEAD") == commit, "wrong checkout")
    require(api(f"repos/{REPO}/commits/refs/tags/{tag}")["sha"] == commit, "tag moved")
    comparison = api(f"repos/{REPO}/compare/{commit}...main?per_page=1")
    require(comparison["merge_base_commit"]["sha"] == commit, "tag commit is not on main")


def check_release(item, tag, commit, draft=True):
    require(item["tag_name"] == tag and item["target_commitish"] == commit, "wrong release target")
    require(item["draft"] is draft, "unexpected draft status")
    require(item["prerelease"] is ("-" in tag), "wrong release channel")
    return item


def releases():
    pages = api(API + "?per_page=100", "--paginate", "--slurp")
    require(isinstance(pages, list) and pages and all(isinstance(p, list) for p in pages),
            "invalid release list")
    return [r for page in pages for r in page]


def publish_flags(tag):
    flags = ["-F", "draft=false"]
    if "-" in tag:
        return flags + ["-F", "prerelease=true", "-f", "make_latest=false"]
    # Compare all public stable releases, including any not currently marked latest.
    stable = [version_key(item["tag_name"][1:]) for item in releases()
              if not item["draft"] and not item["prerelease"]
              and re.fullmatch("v" + VERSION, item["tag_name"])]
    latest = not stable or version_key(tag[1:]) > max(stable)
    return flags + ["-f", "make_latest=" + str(latest).lower()]


def prepare(tag, commit, body):
    matches = [r for r in releases() if r["tag_name"] == tag]
    require(len(matches) <= 1, "ambiguous release")
    if matches:
        item = check_release(matches[0], tag, commit)
        check_notes(item, body)
    else:
        item = api(API, "-f", f"tag_name={tag}", "-f", f"name={tag}",
                   "-f", f"target_commitish={commit}", "-f", f"body={body}",
                   "-F", "draft=true", "-F", "prerelease=" + str("-" in tag).lower())
        check_release(item, tag, commit)
    return item["id"]


def upload_asset(rid, path):
    url = f"https://uploads.github.com/{API}/{rid}/assets?name={path.name}"
    req = urllib.request.Request(url, data=path.read_bytes(), headers={
        "Authorization": "Bearer " + os.environ["GH_TOKEN"],
        "Content-Type": "application/octet-stream",
    })
    with urllib.request.urlopen(req, timeout=180) as response:
        require(response.status == 201, "upload failed")


def check_remote(item, hashes):
    remote = item["assets"]
    require(len(remote) == len(hashes) and all(a["state"] == "uploaded" for a in remote)
            and {a["name"]: a["digest"] for a in remote} == hashes, "remote asset mismatch")


def output(key, value):
    with open(os.environ["GITHUB_OUTPUT"], "a") as f:
        print(f"{key}={json.dumps(value)}", file=f)


def release(action):
    tag, commit = os.environ["GITHUB_REF_NAME"], os.environ["GITHUB_SHA"]
    validate_target(tag, commit)
    signing = "ad-hoc 签名，尚未公证" if "-" in tag else "Developer ID 签名，已公证"
    body = notes(tag) + (f"\n\nmacOS 13+ Apple Silicon · {signing}。"
                         f"请下载 sparrow-{tag[1:]}-arm64.dmg 和 SHA256SUMS，"
                         f"按[安装说明](https://github.com/{REPO}/blob/{tag}/README.md)校验后安装。")
    if action == "prepare":
        output("id", prepare(tag, commit, body))
        return
    rid = int(os.environ["RELEASE_ID"])
    path = f"{API}/{rid}"

    def current(draft=True):
        item = check_release(api(path), tag, commit, draft)
        check_notes(item, body)
        return item

    item = current()
    if action == "guard":
        return
    if action == "upload":
        files = assets(DIST, tag[1:], True)
        expected_notes = subprocess.check_output(
            ["bash", "scripts/extract-release-notes.sh", tag],
            env=dict(os.environ, PREV_TAG="", RAW_NOTES="1"), text=True).strip()
        require(json.loads((DIST / MANIFEST).read_text())["notes"].strip() == expected_notes,
                "update notes differ from changelog")
        hashes = {p.name: "sha256:" + sha(p) for p in files}
        require(all(a["name"] in hashes for a in item["assets"]), "unexpected stale assets")
        for asset in item["assets"]:
            current()
            api(f"{API}/assets/{asset['id']}", "-X", "DELETE")
        for file in files:
            current()
            upload_asset(rid, file)
        check_remote(current(), hashes)
        output("hashes", hashes)
        return

    hashes = json.loads(os.environ["ASSET_HASHES"])
    require(hashes and MANIFEST in hashes, "missing build results")
    check_remote(item, hashes)
    flags = publish_flags(tag)
    validate_target(tag, commit)
    check_remote(current(), hashes)
    api(path, "-X", "PATCH", *flags)
    check_remote(current(False), hashes)
    url = f"https://github.com/{REPO}/releases/download/{tag}/{MANIFEST}"
    with urllib.request.urlopen(url, timeout=60) as response:
        require("sha256:" + hashlib.sha256(response.read()).hexdigest() == hashes[MANIFEST],
                "public update manifest mismatch")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="action", required=True)
    verify = commands.add_parser("verify")
    verify.add_argument("--dir", type=Path, required=True)
    verify.add_argument("--version", required=True)
    verify.add_argument("--with-updates", action="store_true")
    for name in ("prepare", "guard", "upload", "publish"):
        commands.add_parser(name)
    args = parser.parse_args()
    if args.action == "verify":
        assets(args.dir, args.version, args.with_updates)
        bundle(args.dir, args.version)
        final_assets(args.dir, args.version, args.with_updates)
        if args.with_updates and "-" not in args.version:
            verify_notarization(args.dir, args.version)
    else:
        release(args.action)
