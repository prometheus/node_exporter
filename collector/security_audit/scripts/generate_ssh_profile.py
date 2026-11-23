#!/usr/bin/env python3
"""Collect Linux shell builds and prepare one OneAgent SSH profile."""

import argparse
import json
import os
from pathlib import Path
import platform
import re
import shlex
import shutil
import subprocess
import sys
import tempfile
from urllib.error import HTTPError
from urllib.parse import quote

from update_ssh_profiles import atomic_json, extract_package, fetch, inspect


SCRIPT_DIR = Path(__file__).resolve().parent
ROLES = ("bash", "zsh")
DEBUG_SERVERS = {
    "debian": "https://debuginfod.debian.net",
    "ubuntu": "https://debuginfod.ubuntu.com",
    "fedora": "https://debuginfod.fedoraproject.org",
}
ELF_ARCHES = {"Advanced Micro Devices X86-64": "amd64", "AArch64": "arm64"}
OS_FIELDS = {"ID", "ID_LIKE", "VERSION_ID", "VERSION_CODENAME"}
DELETED_SUFFIX = " (deleted)"


def run(command, timeout=30, **kwargs):
    """Run a local tool with stable output and surface its useful error text."""
    result = subprocess.run(command, capture_output=True, text=True, timeout=timeout,
                            env=dict(os.environ, LC_ALL="C"), **kwargs)
    if result.returncode:
        message = result.stderr.strip() or result.stdout.strip() or f"exit {result.returncode}"
        raise ValueError(f"{Path(command[0]).name}: {message[-2000:]}")
    return result.stdout


def elf_identity(path):
    """Read the architecture and full GNU Build ID of a binary or debug ELF."""
    readelf = shutil.which("readelf") or shutil.which("llvm-readelf")
    if not readelf:
        raise ValueError("readelf or llvm-readelf is required to inspect an ELF")
    content = run([readelf, "-h", "-n", str(path)])
    machine = re.search(r"^[ \t]*Machine:[ \t]*(.+)$", content, re.MULTILINE)
    build_ids = set(re.findall(r"Build ID:[ \t]*([0-9a-fA-F]+)[ \t]*$", content, re.MULTILINE))
    arch = ELF_ARCHES.get(machine[1].strip()) if machine else None
    if not re.search(r"Class:\s*ELF64", content) or not re.search(r"Data:.*little endian", content):
        arch = None
    build_id = next(iter(build_ids)).lower() if len(build_ids) == 1 else None
    return arch, build_id


def package_owner(path):
    """Record the exact installed package owning the selected on-disk ELF, if known."""
    aliases = [str(path)]
    if str(path).startswith("/usr/bin/"):
        aliases.append(f"/bin/{path.name}")
    if shutil.which("dpkg-query"):
        for alias in aliases:
            try:
                owner = run(["dpkg-query", "-S", "--", alias]).splitlines()[0].split(": ", 1)[0]
                fmt = "${Package}\t${Version}\t${Architecture}"
                name, version, arch = run(["dpkg-query", "-W", f"-f={fmt}", "--", owner]).split("\t")
                return {"format": "deb", "name": name, "version": version, "arch": arch}
            except (ValueError, IndexError):
                continue
    if shutil.which("rpm"):
        fmt = r"%{NAME}\t%{EPOCHNUM}:%{VERSION}-%{RELEASE}\t%{ARCH}\n"
        for alias in aliases:
            try:
                name, version, arch = run(["rpm", "-qf", "--qf", fmt, "--", alias]).strip().split("\t")
                return {"format": "rpm", "name": name, "version": version, "arch": arch}
            except ValueError:
                continue
    raise ValueError("no DEB or RPM package owns this executable")


def collect_executable(path, resolved, source, export_dir):
    """Collect identity from the actual ELF and report optional fields separately."""
    deleted = resolved.endswith(DELETED_SUFFIX)
    disk_path = Path(resolved[:-len(DELETED_SUFFIX)] if deleted else resolved)
    role = disk_path.name
    entry = {"source": source, "programType": role, "path": resolved, "warnings": []}
    try:
        entry["arch"], entry["buildId"] = elf_identity(path)
        if not entry["arch"]:
            entry["warnings"].append("ELF architecture is outside the supported amd64/arm64 LP64 profiles")
        if not entry["buildId"]:
            entry["warnings"].append("missing or ambiguous GNU Build ID")
    except (OSError, ValueError, subprocess.TimeoutExpired) as error:
        entry["warnings"].append(str(error))
    if role in ROLES:
        try:
            entry["version"] = run([str(path), "--version"]).splitlines()[0]
        except (OSError, ValueError, IndexError, subprocess.TimeoutExpired) as error:
            entry["warnings"].append(f"version unavailable: {error}")
    try:
        if deleted or not path.samefile(disk_path):
            raise ValueError("the running ELF differs from the on-disk path")
        entry["package"] = package_owner(disk_path)
    except (OSError, ValueError, subprocess.TimeoutExpired) as error:
        entry["warnings"].append(f"package unavailable: {error}")
    if export_dir and role in ROLES and entry.get("arch") and entry.get("buildId"):
        try:
            export_dir.mkdir(parents=True, exist_ok=True)
            destination = export_dir / f"{role}-{entry['arch']}-{entry['buildId']}.elf"
            with tempfile.TemporaryDirectory(dir=export_dir) as temporary:
                snapshot = Path(temporary) / "shell.elf"
                shutil.copyfile(path, snapshot)
                if elf_identity(snapshot) != (entry["arch"], entry["buildId"]):
                    raise ValueError("ELF changed during export")
                snapshot.replace(destination)
            entry["exportedElf"] = destination.name
        except (OSError, ValueError, subprocess.TimeoutExpired) as error:
            entry["warnings"].append(f"ELF export failed: {error}")
    return entry


def distribution_metadata():
    """Read supported os-release fields as data without sourcing the file."""
    for path in (Path("/etc/os-release"), Path("/usr/lib/os-release")):
        try:
            lines = path.read_text(encoding="utf-8").splitlines()
        except OSError:
            continue
        fields = {}
        for line in lines:
            name, separator, value = line.partition("=")
            if separator and name in OS_FIELDS:
                try:
                    fields[name] = " ".join(shlex.split(value))
                except ValueError:
                    continue
        return fields
    return {}


def collect_metadata(argv):
    """Write transferable metadata without collecting SSH addresses or command history."""
    parser = argparse.ArgumentParser(prog="collect_ssh_profile_metadata.sh", description=__doc__)
    parser.add_argument("pid", type=int, help=argparse.SUPPRESS)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--export-elf", type=Path, metavar="DIR")
    args = parser.parse_args(argv)
    if platform.system() != "Linux":
        parser.error("metadata collection requires the target Linux host")
    os_release = distribution_metadata()
    report = {"formatVersion": 1, "sessionPid": args.pid, "kernelRelease": platform.release(),
              "machine": platform.machine(), "osRelease": os_release, "executables": [], "warnings": []}
    path = Path(f"/proc/{args.pid}/exe")
    try:
        report["executables"].append(collect_executable(path, os.readlink(path), "session", args.export_elf))
    except OSError as error:
        report["warnings"].append(f"session executable unavailable: {error}")
    for role in ROLES:
        executable = shutil.which(role)
        if executable:
            path = Path(executable).absolute()
            report["executables"].append(collect_executable(path, str(path.resolve()), "path", args.export_elf))
    if not os_release:
        report["warnings"].append("distribution metadata unavailable")
    if not any(entry["programType"] in ROLES and entry.get("arch") and entry.get("buildId")
               for entry in report["executables"]):
        report["warnings"].append("no supported Bash/Zsh ELF with a Build ID found")
        atomic_json(args.output, report)
        return 2
    atomic_json(args.output, report)
    return 0


def load_json(path):
    """Read a workflow JSON object and identify malformed sources by path."""
    with path.open(encoding="utf-8") as contents:
        data = json.load(contents)
    if not isinstance(data, dict):
        raise ValueError(f"expected a JSON object in {path}")
    return data


def select_target(info, role):
    """Prefer the current Bash/Zsh build, then the requested PATH shell."""
    entries = info.get("executables", [])
    if info.get("formatVersion") != 1 or not isinstance(entries, list) or not all(isinstance(e, dict) for e in entries):
        raise ValueError("expected version 1 metadata from collect_ssh_profile_metadata.sh")
    session = next((entry for entry in entries if entry.get("source") == "session"), {})
    if role is None:
        role = session["programType"] if session.get("programType") in ROLES else "bash"
    if session.get("programType") == role:
        target = session
    else:
        target = next((entry for entry in entries if entry.get("source") == "path" and entry.get("programType") == role), None)
    if target is None:
        raise ValueError(f"metadata has no {role} executable")
    arch = target.get("arch")
    build_id = target.get("buildId")
    if arch not in ELF_ARCHES.values() or not isinstance(build_id, str) or not re.fullmatch(r"(?:[0-9a-fA-F]{2}){1,64}", build_id):
        raise ValueError(f"{role} metadata requires a supported ELF architecture and a complete GNU Build ID")
    return target, (role, arch, build_id.lower())


def profile_key(profile):
    """Normalize the GNU Build ID for exact offline profile matching."""
    return profile.get("programType"), profile.get("arch"), str(profile.get("buildId", "")).lower()


def reusable_profile(args, key, attempts):
    """Find a complete library or selected autocheck entry for the exact build."""
    sources = []
    if args.library.exists():
        sources.append(("library", load_json(args.library).get("sshProfiles", [])))
    if args.autocheck:
        checks = load_json(args.autocheck).get("checks", [])
        sources.append(("autocheck", [check.get("profile") for check in checks
                                      if isinstance(check, dict) and profile_key(check) == key
                                      and (check.get("selectedSource") == "offline" or
                                           check.get("selectedSource") == "automatic" and check.get("autoStatus") == "success")]))
    for source, profiles in sources:
        matches = [item for item in profiles if isinstance(item, dict) and profile_key(item) == key]
        if matches:
            if any(item != matches[0] for item in matches[1:]):
                raise ValueError(f"conflicting profiles for the exact build in {source}")
            return matches[0], source
        attempts.append({"source": source, "result": "no exact match"})
    return None, None


def require_identity(path, key):
    """Reject executables and debug artifacts belonging to another build."""
    identity = elf_identity(path)
    if identity != key[1:]:
        raise ValueError(f"ELF identity mismatch for {path}: found {identity}, expected {key[1:]}")
    return path


def host_executable(info, target, key, attempts):
    """Find a live session or installed ELF with the recorded identity."""
    candidates = []
    pid = info.get("sessionPid")
    if target["source"] == "session" and isinstance(pid, int) and pid > 1:
        candidates.append(Path(f"/proc/{pid}/exe"))
    path = target.get("path")
    if isinstance(path, str) and path.startswith("/") and not path.endswith(DELETED_SUFFIX):
        candidates.append(Path(path))
    installed = shutil.which(key[0])
    if installed:
        candidates.append(Path(installed).absolute())
    for path in dict.fromkeys(candidates):
        try:
            return require_identity(path, key)
        except (OSError, ValueError, subprocess.TimeoutExpired) as error:
            attempts.append({"source": str(path), "result": str(error)})
    return None


def package_elf(package, directory, key, debug=False):
    """Extract one package and select its matching executable or split debug ELF."""
    extract_package(package, directory)
    build_id = key[2]
    if debug:
        candidates = [directory / f"usr/lib/debug/.build-id/{build_id[:2]}/{build_id[2:]}.debug"]
        candidates.extend(sorted((directory / "usr/lib/debug").rglob("*.debug")))
    else:
        candidates = [directory / "usr/bin" / key[0], directory / "bin" / key[0]]
    for candidate in dict.fromkeys(candidates):
        resolved = candidate.resolve()
        if directory.resolve() in resolved.parents and resolved.is_file() and elf_identity(resolved) == key[1:]:
            return resolved
    raise ValueError(f"{package} contains no matching {'debug ELF' if debug else 'executable'} for Build ID {build_id}")


def download_ctyunos(args, target, key, workspace, debug):
    """Download the exact RPM from operator-selected CTyunOS repos without installing it."""
    if not args.repoid:
        raise ValueError("CTyunOS download needs --repoid; run dnf repolist --all and specify the official repositories")
    package = target.get("package", {})
    if not isinstance(package, dict) or package.get("format") != "rpm":
        raise ValueError("CTyunOS download needs the installed RPM metadata; rerun collect_ssh_profile_metadata.sh on the host")
    name, version, arch = (package.get(field, "") for field in ("name", "version", "arch"))
    if (not isinstance(name, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.+-]*", name)
            or not isinstance(version, str) or not re.fullmatch(r"[0-9]+:[A-Za-z0-9_.+~^]+-[A-Za-z0-9_.+~^]+", version)
            or arch != {"amd64": "x86_64", "arm64": "aarch64"}[key[1]]):
        raise ValueError("invalid CTyunOS RPM name, version or architecture; rerun collect_ssh_profile_metadata.sh on the host")
    dnf = shutil.which("dnf")
    if not dnf:
        raise ValueError("CTyunOS download requires dnf; use a host with dnf or supply the matching RPM files")
    if not shutil.which("bsdtar"):
        raise ValueError("CTyunOS RPM extraction requires bsdtar; make it available or supply extracted ELF files")
    try:
        run([dnf, "-q", "download", "--help"])
    except ValueError as error:
        raise ValueError(f"CTyunOS requires a working dnf download command; check the download plugin: {error}") from error

    spec = f"{name}{'-debuginfo' if debug else ''}-{version}.{arch}"
    destination = workspace / ("rpm-debug" if debug else "rpm-binary")
    destination.mkdir()
    repos = [f"--enablerepo={repo}" for repo in args.repoid]
    try:
        run([dnf, "-q", "--disablerepo=*", *repos, "download", "--destdir", str(destination), spec], timeout=180)
    except (ValueError, subprocess.TimeoutExpired) as error:
        raise ValueError(f"CTyunOS could not download {spec}; check the selected official repositories with dnf repolist --all: {error}") from error
    packages = sorted(destination.glob("*.rpm"))
    if len(packages) != 1:
        raise ValueError(f"CTyunOS expected one matching RPM for {spec}, found {len(packages)}; check the selected repositories")
    return package_elf(packages[0], destination / "extracted", key, debug=debug)


def download_artifact(args, target, key, workspace, attempts, distro, debug):
    """Use the distribution's exact build lookup, with Debian package fallback for missing entries."""
    kind = "debuginfo" if debug else "executable"
    if distro == "ctyunos":
        attempts.append({"source": "CTyunOS RPM repositories", "result": f"requested {kind}"})
        return download_ctyunos(args, target, key, workspace, debug)

    url = f"{DEBUG_SERVERS[distro]}/buildid/{key[2]}/{kind}"
    attempts.append({"source": url, "result": "requested"})
    try:
        return require_identity(fetch(url, workspace)[0], key)
    except HTTPError as error:
        package = target.get("package")
        if distro != "debian" or error.code not in (404, 410) or not isinstance(package, dict):
            raise
        role, arch, _ = key
        version = package.get("version", "")
        if (package.get("format") != "deb" or package.get("name") != role or package.get("arch") != arch
                or not isinstance(version, str) or not re.fullmatch(r"(?:[0-9]+:)?[0-9][0-9A-Za-z.+~\-]*", version)):
            raise
        # Debian pools omit the epoch from filenames. The unpacked ELF still has to match the Build ID.
        version = quote(version.split(":")[-1], safe="")
        name = f"{role}-dbgsym" if debug else role
        repository = "debian-debug" if debug else "debian"
        url = f"https://deb.debian.org/{repository}/pool/main/{role[0]}/{role}/{name}_{version}_{arch}.deb"
        attempts.append({"source": url, "result": "requested exact package"})
        return package_elf(fetch(url, workspace)[0], workspace / kind, key, debug=debug)


def parse_with_tool(tool, binary, key, debug, attempts):
    """Accept only a complete parser result for the same program and Build ID."""
    report = inspect(tool, binary, key[0], debug=debug)
    check = report["checks"][0]
    profile = check.get("profile")
    if check.get("autoStatus") == "success" and isinstance(profile, dict) and profile_key(check) == profile_key(profile) == key:
        return profile
    attempts.append({"source": str(debug or binary), "result": check.get("autoError") or "parser result identity mismatch"})
    return None


def generate(args, info, target, key, diagnostics):
    """Resolve one profile from existing evidence, local ELF data or an official source."""
    attempts = diagnostics["attempts"]
    cached, source = reusable_profile(args, key, attempts)
    if cached is not None:
        command = [str(args.tool), "--validate-config"]
        binary = require_identity(args.binary, key) if args.binary else None
        if binary is None and args.mode == "host":
            binary = host_executable(info, target, key, attempts)
        if binary:
            command += ["--binary", str(binary)]
        run(command, input=json.dumps({"sshProfiles": [cached]}))
        return cached, source

    os_release = info.get("osRelease", {})
    if not isinstance(os_release, dict):
        raise ValueError("osRelease must be an object")
    distro = str(os_release.get("ID", "")).strip().lower()
    can_download = not args.no_network and (distro in DEBUG_SERVERS or (distro == "ctyunos" and args.mode == "host"))
    with tempfile.TemporaryDirectory(prefix="oneagent-ssh-profile-") as temporary:
        workspace = Path(temporary)
        binary = require_identity(args.binary, key) if args.binary else None
        if args.binary_package:
            binary = package_elf(args.binary_package, workspace / "binary-package", key)
        if binary is None and args.mode == "host":
            binary = host_executable(info, target, key, attempts)
        if binary is None and can_download:
            binary = download_artifact(args, target, key, workspace, attempts, distro, debug=False)
            diagnostics["executableSource"] = "official-download"
        if binary is None:
            raise ValueError("matching executable unavailable; supply --binary or --binary-package")

        debug = require_identity(args.debug_file, key) if args.debug_file else None
        if args.debug_package:
            debug = package_elf(args.debug_package, workspace / "debug-package", key, debug=True)
        profile = parse_with_tool(args.tool, binary, key, debug, attempts)
        if profile:
            return profile, diagnostics.get("executableSource", "local-elf")
        if debug is not None:
            raise ValueError("matching ELF and debug files did not satisfy the parser ABI; see diagnostic attempts")
        if not can_download:
            raise ValueError("parser could not verify this build; see the diagnostic attempts and provide matching DWARF files")

        debug = download_artifact(args, target, key, workspace, attempts, distro, debug=True)
        profile = parse_with_tool(args.tool, binary, key, debug, attempts)
        if profile:
            return profile, "official-debug"
        raise ValueError("matching ELF and debug files did not satisfy the parser ABI; see diagnostic attempts")


def main(argv):
    """Write the copyable profile and keep evidence and errors in a separate JSON file."""
    root = (SCRIPT_DIR / "../../..").resolve()
    bundled_library = SCRIPT_DIR / "ebpfConfig.json"
    bundled_tool = SCRIPT_DIR / "ssh-profile"
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mode", choices=("host", "local"), required=True)
    parser.add_argument("--info", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--diagnostics", type=Path, help="default: <output>.diagnostics.json")
    parser.add_argument("--program-type", choices=ROLES)
    parser.add_argument("--library", type=Path, default=bundled_library if bundled_library.is_file() else root / "ebpfConfig.json")
    parser.add_argument("--autocheck", type=Path)
    parser.add_argument("--tool", type=Path, default=bundled_tool if bundled_tool.is_file() else root / "ssh-profile")
    binary = parser.add_mutually_exclusive_group()
    binary.add_argument("--binary", type=Path)
    binary.add_argument("--binary-package", type=Path)
    debug = parser.add_mutually_exclusive_group()
    debug.add_argument("--debug-file", type=Path)
    debug.add_argument("--debug-package", type=Path)
    parser.add_argument("--no-network", action="store_true")
    parser.add_argument("--repoid", action="append", default=[], help="official CTyunOS repository ID, repeatable")
    args = parser.parse_args(argv)
    if args.mode == "host" and platform.system() != "Linux":
        parser.error("--mode host requires the target Linux host")
    if any(not re.fullmatch(r"[A-Za-z0-9_.:-]+", repo) for repo in args.repoid):
        parser.error("--repoid requires a literal repository ID")
    diagnostics_path = args.diagnostics or args.output.with_name(args.output.name + ".diagnostics.json")
    protected = [args.info, args.library, args.autocheck, args.tool, args.binary, args.binary_package,
                 args.debug_file, args.debug_package, bundled_library, root / "ebpfConfig.json"]
    destinations = {args.output.resolve(), diagnostics_path.resolve()}
    if len(destinations) != 2 or any(path and path.resolve() in destinations for path in protected):
        parser.error("output and diagnostics must have distinct paths away from inputs")
    diagnostics = {"status": "failed", "attempts": [], "fieldVerification": "not_run"}
    try:
        args.tool = args.tool.resolve()
        if not os.access(args.tool, os.X_OK) or not args.tool.is_file():
            raise ValueError(f"ssh-profile executable missing: {args.tool}; use --tool or the Linux bundle")
        info = load_json(args.info)
        target, key = select_target(info, args.program_type)
        diagnostics.update(zip(("programType", "arch", "buildId"), key))
        profile, source = generate(args, info, target, key, diagnostics)
        output = {"sshProfiles": [profile]}
        atomic_json(args.output, output)
        diagnostics.update(status="success", source=source)
    except (OSError, ValueError, KeyError, TypeError, IndexError, RuntimeError, subprocess.SubprocessError) as error:
        diagnostics["error"] = str(error)
        print(f"SSH profile unavailable: {error}", file=sys.stderr)
    atomic_json(diagnostics_path, diagnostics)
    return 0 if diagnostics["status"] == "success" else 2


if __name__ == "__main__":
    if sys.argv[1:2] == ["--collect-pid"]:
        sys.exit(collect_metadata(sys.argv[2:]))
    sys.exit(main(sys.argv[1:]))
