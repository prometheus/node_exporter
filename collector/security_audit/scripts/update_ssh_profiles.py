#!/usr/bin/env python3
"""Fetch official shell builds into a maintenance cache; publish only functionally verified profiles."""

import argparse
import datetime
import bz2
import gzip
import hashlib
import json
import lzma
import os
from pathlib import Path
import shutil
import re
import subprocess
import tempfile
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET

OFFICIAL_HOSTS = {
    "deb.debian.org", "archive.debian.org", "debuginfod.debian.net",
    "archive.ubuntu.com", "ports.ubuntu.com", "ddebs.ubuntu.com", "debuginfod.ubuntu.com",
    "archives.fedoraproject.org", "download.fedoraproject.org", "kojipkgs.fedoraproject.org",
    "debuginfod.fedoraproject.org", "repo.ctyun.cn",
}
MATRIX = [("CTyunOS", "23.01"), ("Ubuntu", "22.04"), ("Ubuntu", "24.04"),
          ("Debian", "11"), ("Debian", "12"), ("Debian", "13"), ("Fedora", "42")]
SCENARIOS = {"ordinary", "alias", "builtin", "repeated", "multiline", "two_sessions"}


def digest(path):
    """Hash large official artifacts without loading them entirely into memory."""
    h = hashlib.sha256()
    with open(path, "rb") as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def fetch(url, cache, expected=None):
    """Use HTTPS official origins only, checking redirects and optional repository checksums."""
    class OfficialRedirect(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, request, fp, code, message, headers, destination):
            """Reject redirect origins before issuing the next request."""
            check_url(destination)
            return super().redirect_request(request, fp, code, message, headers, destination)

    def check_url(value):
        parsed = urllib.parse.urlparse(value)
        if parsed.scheme != "https" or parsed.hostname not in OFFICIAL_HOSTS:
            raise ValueError("not an approved official HTTPS origin: " + value)

    check_url(url)
    destination = cache / (hashlib.sha256(url.encode()).hexdigest() + "-" + Path(urllib.parse.urlparse(url).path).name)
    if not destination.exists():
        opener = urllib.request.build_opener(OfficialRedirect())
        with opener.open(url, timeout=60) as response, tempfile.NamedTemporaryFile(dir=cache, delete=False) as output:
            temporary = Path(output.name)
            try:
                shutil.copyfileobj(response, output)
                output.close()
                temporary.replace(destination)
            finally:
                temporary.unlink(missing_ok=True)
    checksum = digest(destination)
    if expected and checksum.lower() != expected.lower():
        destination.unlink()
        raise ValueError("repository SHA-256 mismatch: " + url)
    return destination, {"url": url, "sha256": checksum}


def unpack_bytes(path):
    """Decode repository metadata, including Fedora zstd metadata when zstd is installed."""
    data = path.read_bytes()
    if data.startswith(b"\xfd7zXZ"):
        return lzma.decompress(data)
    if data.startswith(b"\x1f\x8b"):
        return gzip.decompress(data)
    if data.startswith(b"BZh"):
        return bz2.decompress(data)
    if data.startswith(b"\x28\xb5\x2f\xfd"):
        return subprocess.check_output(["zstd", "-dc", str(path)])
    return data


def deb_packages(path):
    """Read Debian-control package records without depending on apt or dpkg."""
    result = {}
    for record in unpack_bytes(path).decode().split("\n\n"):
        fields = dict(line.split(": ", 1) for line in record.splitlines() if ": " in line and not line.startswith(" "))
        if fields.get("Package") in {"bash", "zsh"}:
            result[fields["Package"]] = fields
    return result


def official_packages(distro, version, arch, cache):
    """Resolve one release-repository package snapshot per shell, preserving its exact package version."""
    if distro in {"Ubuntu", "Debian"}:
        if distro == "Debian":
            release = {"11": "bullseye", "12": "bookworm", "13": "trixie"}[version]
            roots = ["https://deb.debian.org/debian", "https://archive.debian.org/debian"]
            components = ["main"]
        else:
            release = {"22.04": "jammy", "24.04": "noble"}[version]
            roots = ["https://ports.ubuntu.com/ubuntu-ports" if arch == "arm64" else "https://archive.ubuntu.com/ubuntu"]
            components = ["main", "universe"]
        result = {}
        errors = []
        for component in components:
            for root in roots:
                url = f"{root}/dists/{release}/{component}/binary-{arch}/Packages.xz"
                try:
                    metadata, origin = fetch(url, cache)
                    for name, record in deb_packages(metadata).items():
                        result[name] = {"version": record["Version"], "url": root + "/" + record["Filename"],
                                        "sha256": record["SHA256"], "metadata": origin}
                    break
                except Exception as error:
                    errors.append(str(error))
            else:
                raise RuntimeError("; ".join(errors))
        return result
    rpm_arch = "aarch64" if arch == "arm64" else "x86_64"
    root = (f"https://archives.fedoraproject.org/pub/archive/fedora/linux/releases/{version}/Everything/{rpm_arch}/os/"
            if distro == "Fedora" else f"https://repo.ctyun.cn/hostos/ctyunos-{version}/everything/{rpm_arch}/os/")
    repomd, origin = fetch(root + "repodata/repomd.xml", cache)
    document = ET.fromstring(repomd.read_bytes())
    ns = {"r": "http://linux.duke.edu/metadata/repo"}
    primary = document.find("r:data[@type='primary']", ns)
    if primary is None:
        raise ValueError("official repository has no primary metadata")
    checksum = primary.find("r:checksum", ns)
    if checksum.get("type") != "sha256":
        raise ValueError("official metadata has no SHA-256 checksum")
    metadata, _ = fetch(urllib.parse.urljoin(root, primary.find("r:location", ns).get("href")), cache, checksum.text)
    result = {}
    ns = {"p": "http://linux.duke.edu/metadata/common"}
    for _, package in ET.iterparse(__import__("io").BytesIO(unpack_bytes(metadata)), events=["end"]):
        if package.tag != "{" + ns["p"] + "}package":
            continue
        name = package.findtext("p:name", namespaces=ns)
        if name in {"bash", "zsh"}:
            package_version = package.find("p:version", ns)
            checksum = package.find("p:checksum", ns)
            if checksum.get("type") != "sha256":
                raise ValueError("official package has no SHA-256 checksum")
            result[name] = {"version": package_version.get("ver") + "-" + package_version.get("rel"),
                            "url": urllib.parse.urljoin(root, package.find("p:location", ns).get("href")),
                            "sha256": checksum.text, "metadata": origin}
        package.clear()
    return result


def extract_package(package, destination):
    """Extract official packages into a disposable directory, never installing them on the host."""
    destination.mkdir(parents=True, exist_ok=True)
    with package.open("rb") as stream:
        is_deb = stream.read(8) == b"!<arch>\n"
    if is_deb:
        # A .deb is an ar archive. Extract only its data tar member.
        names = subprocess.check_output(["ar", "t", str(package)], text=True).splitlines()
        name = next(item for item in names if item.startswith("data.tar"))
        with tempfile.NamedTemporaryFile(dir=destination.parent) as data:
            subprocess.run(["ar", "p", str(package), name], stdout=data, check=True)
            data.flush()
            subprocess.run(["bsdtar", "-xf", data.name, "-C", str(destination)], check=True)
    else:
        subprocess.run(["bsdtar", "-xf", str(package), "-C", str(destination)], check=True)


def inspect(tool, binary, role, debug=None, source=None):
    """Invoke the same Go resolver as production, accepting explicit diagnostic failure results."""
    command = [str(tool), "--binary", str(binary), "--program-type", role]
    if debug:
        command += ["--debug-file", str(debug)]
    if source:
        command += ["--source-dir", str(source)]
    run = subprocess.run(command, text=True, capture_output=True)
    if run.returncode not in {0, 2}:
        raise RuntimeError(run.stderr[-2000:])
    return json.loads(run.stdout)


def atomic_json(path, document):
    """Publish a complete JSON file in the destination directory."""
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as output:
        temporary = Path(output.name)
        try:
            json.dump(document, output, indent=2, ensure_ascii=False)
            output.write("\n")
            output.close()
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)


def retain_verification(manifest, manifest_path, entry, candidate):
    """Keep prior functional evidence only when the official artifact and semantic profile are unchanged."""
    profiles = candidate.get("sshProfiles", [])
    if len(profiles) != 1 or entry.get("parseStatus") != "success":
        return
    fields = ["distro", "release", "arch", "programType", "buildId"]
    semantic = hashlib.sha256(json.dumps(profiles[0], sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    for old in manifest["entries"]:
        if any(old.get(key) != entry.get(key) for key in fields) or old.get("functionalStatus") != "passed":
            continue
        checksum = entry.get("binaryPackage", {}).get("sha256")
        if not checksum or old.get("binaryPackage", {}).get("sha256") != checksum:
            continue
        path = Path(old.get("verificationReport", ""))
        if path.parent != Path("profile_verification"):
            continue
        evidence_path = manifest_path.parent / path
        if not evidence_path.is_file() or digest(evidence_path) != old.get("verificationReportSha256"):
            continue
        if json.loads(evidence_path.read_text()).get("profileSha256") != semantic:
            continue
        for key in ["functionalStatus", "verificationReport", "verificationReportSha256", "verifiedKernels"]:
            if key in old:
                entry[key] = old[key]


def fetch_matrix(args):
    """Record every matrix cell, including unavailable official repositories and unresolved ABI evidence."""
    cache = args.cache_dir.resolve()
    cache.mkdir(parents=True, exist_ok=True)
    manifest = {"formatVersion": 1, "kernelMinimum": "5.10", "entries": []}
    if args.manifest.exists():
        manifest = json.loads(args.manifest.read_text())
    symbol_roots = {"Debian": "https://debuginfod.debian.net", "Ubuntu": "https://debuginfod.ubuntu.com",
                    "Fedora": "https://debuginfod.fedoraproject.org"}
    for distro, version in MATRIX:
        for arch in ["amd64", "arm64"]:
            if args.only and f"{distro}:{version}:{arch}" not in args.only:
                continue
            try:
                packages = official_packages(distro, version, arch, cache)
                repository_error = None
            except Exception as error:
                packages, repository_error = {}, str(error)
            for role in ["bash", "zsh"]:
                entry = {"distro": distro, "release": version, "arch": arch, "programType": role,
                         "fetchStatus": "unavailable", "parseStatus": "not_run", "functionalStatus": "not_run"}
                report = {}
                try:
                    if role not in packages:
                        raise RuntimeError(repository_error or "shell package missing from official release repository")
                    record = packages[role]
                    entry.update(packageVersion=record["version"], metadata=record["metadata"])
                    package, origin = fetch(record["url"], cache, record["sha256"])
                    entry.update(fetchStatus="downloaded", binaryPackage=origin)
                    with tempfile.TemporaryDirectory(dir=cache) as temporary:
                        root = Path(temporary)
                        extract_package(package, root)
                        binaries = [p for p in [root / "bin" / role, root / "usr/bin" / role] if p.is_file()]
                        if not binaries:
                            raise ValueError("executable missing from official package")
                        binary = binaries[0]
                        report = inspect(args.tool, binary, role)
                        check = report["checks"][0]
                        entry["buildId"] = check.get("buildId", "")
                        if check["autoStatus"] != "success" and entry["buildId"] and distro in symbol_roots:
                            try:
                                debug, origin = fetch(symbol_roots[distro] + "/buildid/" + entry["buildId"] + "/debuginfo", cache)
                                entry["debugFile"] = origin
                                report = inspect(args.tool, binary, role, debug)
                                check = report["checks"][0]
                            except Exception as error:
                                entry["debugFetchError"] = str(error)
                        candidate = cache / (f"{distro}-{version}-{arch}-{role}.json")
                        atomic_json(candidate, report)
                        entry.update(parseStatus=check["autoStatus"], candidateFile=candidate.name)
                        if check["autoStatus"] == "success":
                            entry["parserAbi"] = check["profile"]["parserAbi"]
                        else:
                            entry["reason"] = check.get("autoError", "parse failed")
                except Exception as error:
                    entry["reason"] = str(error)
                entry["checkedAt"] = datetime.datetime.now(datetime.timezone.utc).isoformat()
                retain_verification(manifest, args.manifest, entry, report)
                manifest["entries"] = [old for old in manifest["entries"] if
                    (old["distro"], old["release"], old["arch"], old["programType"]) != (distro, version, arch, role)]
                manifest["entries"].append(entry)
                # Preserve completed cells even if an operator interrupts a later download.
                atomic_json(args.manifest, manifest)
                print(f"{distro} {version} {arch} {role}: {entry['fetchStatus']}/{entry['parseStatus']}/{entry['functionalStatus']}", flush=True)


def merge_verified(args):
    """Merge only a candidate bound by checksum to passing functional evidence for the exact build."""
    document = json.loads(args.import_profile.read_text())
    evidence = json.loads(args.verification_report.read_text())
    if evidence.get("candidateSha256") != digest(args.import_profile):
        raise ValueError("functional evidence candidate SHA-256 mismatch")
    profiles = document["sshProfiles"]
    if len(profiles) != 1 or document["checks"][0]["autoStatus"] != "success":
        raise ValueError("expected one complete successful automatic candidate")
    profile = profiles[0]
    key = lambda p: (p["programType"], p["arch"], p["buildId"])
    if tuple(evidence.get(field) for field in ["programType", "arch", "buildId"]) != key(profile):
        raise ValueError("functional evidence build identity mismatch")
    if any(evidence.get("scenarios", {}).get(name) != "passed" for name in SCENARIOS):
        raise ValueError("all required command scenarios must pass")
    kernel = re.match(r"^(\d+)\.(\d+)", evidence.get("kernelRelease", ""))
    if evidence.get("probeAttachment") != "passed" or not kernel or tuple(map(int, kernel.groups())) < (5, 10):
        raise ValueError("missing successful real probe attachment evidence")
    library = json.loads(args.library.read_text())
    existing = next((old for old in library["sshProfiles"] if key(old) == key(profile)), None)
    if existing is not None and existing != profile:
        raise ValueError("conflicting profile; existing entry preserved")
    manifest = json.loads(args.manifest.read_text())
    matches = [entry for entry in manifest["entries"] if tuple(entry.get(field) for field in ["programType", "arch", "buildId"]) == key(profile)]
    if not matches or any(entry.get("parseStatus") != "success" or "binaryPackage" not in entry for entry in matches):
        raise ValueError("candidate is not backed by a parsed official package in the source manifest")
    if existing is None:
        library["sshProfiles"].append(profile)
        atomic_json(args.library, library)
    else:
        print("identical profile already present")
    for entry in manifest["entries"]:
        if tuple(entry.get(field) for field in ["programType", "arch", "buildId"]) == key(profile):
            entry.update(functionalStatus="passed", verificationReportSha256=digest(args.verification_report))
    atomic_json(args.manifest, manifest)


def inspect_official_package(args):
    """Import a locally downloaded official package with explicit source and checksum evidence."""
    origin = json.loads(args.origin_json.read_text())
    for field in ["distro", "release", "arch", "programType", "packageVersion", "binaryPackage"]:
        if not origin.get(field):
            raise ValueError("missing official package provenance: " + field)
    if any(not re.fullmatch(r"[A-Za-z0-9._-]+", origin[k]) for k in ["distro", "release"]):
        raise ValueError("distro/release must be safe path components")
    if origin["arch"] not in {"amd64", "arm64"} or origin["programType"] not in {"bash", "zsh"}:
        raise ValueError("unsupported package architecture or shell")
    for file, source in [(args.inspect_package, origin["binaryPackage"]), (args.debug_file, origin.get("debugFile"))]:
        if file is None:
            continue
        if not source or not source.get("url") or not source.get("sha256"):
            raise ValueError("missing artifact origin or checksum")
        parsed = urllib.parse.urlparse(source["url"])
        if parsed.scheme != "https" or parsed.hostname not in OFFICIAL_HOSTS or digest(file) != source["sha256"]:
            raise ValueError("official origin or SHA-256 mismatch")
    args.cache_dir.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=args.cache_dir) as temporary:
        root = Path(temporary)
        extract_package(args.inspect_package.resolve(), root)
        binary = next((p for p in [root / "bin" / origin["programType"], root / "usr/bin" / origin["programType"]] if p.is_file()), None)
        if binary is None:
            raise ValueError("shell missing from package")
        document = inspect(args.tool, binary, origin["programType"], args.debug_file, args.source_dir)
        check = document["checks"][0]
        if check.get("arch") != origin["arch"]:
            raise ValueError("ELF architecture differs from provenance")
        label = f"{origin['distro']}-{origin['release']}-{origin['arch']}-{origin['programType']}"
        candidate = args.cache_dir / (label + ".json")
        atomic_json(candidate, document)
    entry = dict(origin, buildId=check.get("buildId", ""), fetchStatus="imported_official",
                 parseStatus=check["autoStatus"], functionalStatus="not_run", candidateFile=candidate.name,
                 checkedAt=check["checkedAt"])
    if check.get("profile"):
        entry["parserAbi"] = check["profile"]["parserAbi"]
    else:
        entry["reason"] = check.get("autoError", "failed")
    manifest = json.loads(args.manifest.read_text()) if args.manifest.exists() else {"formatVersion": 1, "kernelMinimum": "5.10", "entries": []}
    fields = ["distro", "release", "arch", "programType"]
    retain_verification(manifest, args.manifest, entry, document)
    manifest["entries"] = [old for old in manifest["entries"] if any(old.get(k) != entry[k] for k in fields)] + [entry]
    atomic_json(args.manifest, manifest)
    print(candidate)


def main():
    """Expose explicit network-fetch and evidence-gated publication maintenance modes."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cache-dir", type=Path, default=Path("/tmp/ssh-profile-official"))
    parser.add_argument("--tool", type=Path, default=Path("./ssh-profile"))
    parser.add_argument("--manifest", type=Path, default=Path("collector/security_audit/ssh_profile_sources.json"))
    parser.add_argument("--library", type=Path, default=Path("ebpfConfig.json"))
    parser.add_argument("--only", action="append", help="limit download: e.g. Debian:12:arm64 (repeatable)")
    parser.add_argument("--fetch-matrix", action="store_true")
    parser.add_argument("--import-profile", type=Path)
    parser.add_argument("--verification-report", type=Path)
    parser.add_argument("--inspect-package", type=Path, help="inspect an already downloaded official .deb/.rpm without network access")
    parser.add_argument("--origin-json", type=Path, help="official package provenance and SHA-256 sidecar")
    parser.add_argument("--debug-file", type=Path, help="matching extracted debug ELF for --inspect-package")
    parser.add_argument("--source-dir", type=Path, help="optional official source evidence for --inspect-package")
    args = parser.parse_args()
    args.tool = args.tool.resolve()
    allowed = {f"{distro}:{version}:{arch}" for distro, version in MATRIX for arch in ["amd64", "arm64"]}
    if args.only and any(value not in allowed for value in args.only):
        parser.error("--only must select a combination in the initial matrix")
    if sum([args.fetch_matrix, bool(args.import_profile), bool(args.inspect_package)]) != 1:
        parser.error("choose exactly one of --fetch-matrix, --inspect-package, or --import-profile")
    if args.import_profile and not args.verification_report:
        parser.error("--import-profile requires --verification-report")
    if args.fetch_matrix:
        fetch_matrix(args)
    elif args.inspect_package:
        if not args.origin_json:
            parser.error("--inspect-package requires --origin-json")
        inspect_official_package(args)
    else:
        merge_verified(args)


if __name__ == "__main__":
    main()
