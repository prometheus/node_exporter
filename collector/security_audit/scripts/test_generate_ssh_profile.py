"""Regression tests for exact-build SSH profile generation and CTyunOS downloads."""

import argparse
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

import generate_ssh_profile as generator


class GenerationTests(unittest.TestCase):
    """Exercise the generation paths without relying on a live package repository."""

    def setUp(self):
        """Prepare an isolated profile request and its exact RPM identity."""
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.args = argparse.Namespace(mode="host", library=self.root / "library.json", autocheck=None,
                                       tool=self.root / "ssh-profile", no_network=False,
                                       repoid=["official", "official-debug"], binary=None, binary_package=None,
                                       debug_file=None, debug_package=None)
        self.key = ("bash", "arm64", "c0ffee")
        self.target = {"programType": "bash", "source": "session", "arch": "arm64", "buildId": "c0ffee",
                       "package": {"format": "rpm", "name": "bash", "version": "0:5.2.15-9.ctl3", "arch": "aarch64"}}
        self.info = {"formatVersion": 1, "executables": [self.target], "osRelease": {"ID": "CTyunOS"}}

    def test_ctyunos_releases_share_download_path(self):
        """Accept CTyunOS regardless of VERSION_ID and validate the downloaded pair."""
        binary, debug = self.root / "bash", self.root / "bash.debug"
        profile = {"programType": "bash", "arch": "arm64", "buildId": "c0ffee"}
        for release in ("23.01", "22.06", "25.07", None):
            with self.subTest(release=release), \
                    patch.object(generator, "host_executable", return_value=None), \
                    patch.object(generator, "download_ctyunos", side_effect=[binary, debug]) as download, \
                    patch.object(generator, "parse_with_tool", side_effect=[None, profile]) as parse:
                if release is None:
                    self.info["osRelease"].pop("VERSION_ID", None)
                else:
                    self.info["osRelease"]["VERSION_ID"] = release
                result = generator.generate(self.args, self.info, self.target, self.key, {"attempts": []})
                self.assertEqual(result, (profile, "official-debug"))
                self.assertEqual([call.args[-1] for call in download.call_args_list], [False, True])
                self.assertEqual(parse.call_args.args[1:4], (binary, self.key, debug))

    def test_download_uses_exact_rpm_and_selected_repositories(self):
        """Check the precise binary and debuginfo NEVRA and the DNF repo switches."""
        def fake_dnf(command, **kwargs):
            """Create the single RPM that a successful download would have written."""
            if "--destdir" in command:
                Path(command[-2], "package.rpm").touch()

        with patch.object(generator.shutil, "which", side_effect=lambda name: f"/usr/bin/{name}"), \
                patch.object(generator, "run", side_effect=fake_dnf) as run, \
                patch.object(generator, "package_elf") as extract:
            for debug in (False, True):
                generator.download_ctyunos(self.args, self.target, self.key, self.root, debug)
                self.assertEqual(run.call_args_list[-2].args[0], ["/usr/bin/dnf", "-q", "download", "--help"])
                command = run.call_args.args[0]
                name = "bash-debuginfo" if debug else "bash"
                self.assertEqual(command[-1], f"{name}-0:5.2.15-9.ctl3.aarch64")
                self.assertEqual(command[2:5], ["--disablerepo=*", "--enablerepo=official", "--enablerepo=official-debug"])
                self.assertEqual(extract.call_args.kwargs, {"debug": debug})

    def test_missing_repo_id_writes_diagnostic(self):
        """A failed host generation points to the repository lookup command."""
        info = self.root / "info.json"
        output = self.root / "sshProfiles.json"
        info.write_text(json.dumps(self.info))
        with patch.object(generator.platform, "system", return_value="Linux"), \
                patch.object(generator, "host_executable", return_value=None), \
                patch.object(generator, "run") as run:
            result = generator.main(["--mode", "host", "--info", str(info), "--output", str(output),
                                     "--library", str(self.args.library), "--tool", sys.executable])
        self.assertEqual(result, 2)
        self.assertFalse(output.exists())
        diagnostic = json.loads(output.with_name("sshProfiles.json.diagnostics.json").read_text())
        self.assertIn("--repoid", diagnostic["error"])
        self.assertIn("dnf repolist --all", diagnostic["error"])
        run.assert_not_called()

    def test_missing_rpm_information_or_tools(self):
        """Report the missing prerequisite before asking DNF to download anything."""
        with self.assertRaisesRegex(ValueError, "installed RPM metadata"):
            generator.download_ctyunos(self.args, {}, self.key, self.root, True)
        for missing in ("dnf", "bsdtar"):
            with self.subTest(missing=missing), \
                    patch.object(generator.shutil, "which", side_effect=lambda name: None if name == missing else name), \
                    patch.object(generator, "run") as run:
                with self.assertRaisesRegex(ValueError, missing):
                    generator.download_ctyunos(self.args, self.target, self.key, self.root, True)
                run.assert_not_called()
        with patch.object(generator.shutil, "which", side_effect=lambda name: name), \
                patch.object(generator, "run", side_effect=ValueError("No such command: download")) as run:
            with self.assertRaisesRegex(ValueError, "download plugin"):
                generator.download_ctyunos(self.args, self.target, self.key, self.root, True)
            run.assert_called_once()

    def test_matching_build_required_after_rpm_extraction(self):
        """Reject an RPM with the requested version whose ELF has a different Build ID."""
        def extract(package, directory):
            """Place a fixture at the in-package executable path."""
            path = directory / "usr/bin/bash"
            path.parent.mkdir(parents=True)
            path.touch()

        with patch.object(generator, "extract_package", side_effect=extract), \
                patch.object(generator, "elf_identity", return_value=("arm64", "deadbeef")):
            with self.assertRaisesRegex(ValueError, "contains no matching executable for Build ID c0ffee"):
                generator.package_elf(self.root / "bash.rpm", self.root / "extracted", self.key)

    def test_ctyunos_offline_skips_repositories(self):
        """Local mode and explicit offline mode can use an ELF without calling DNF."""
        profile = {"programType": "bash", "arch": "arm64", "buildId": "c0ffee"}
        self.args.binary = self.root / "bash.elf"
        self.args.repoid = []
        for mode, no_network in (("host", True), ("local", False)):
            with self.subTest(mode=mode), \
                    patch.object(generator, "require_identity", return_value=self.args.binary), \
                    patch.object(generator, "parse_with_tool", return_value=profile), \
                    patch.object(generator, "download_ctyunos") as download:
                self.args.mode, self.args.no_network = mode, no_network
                self.assertEqual(generator.generate(self.args, self.info, self.target, self.key, {"attempts": []}),
                                 (profile, "local-elf"))
                download.assert_not_called()

    def test_debian_exact_package_fallback(self):
        """Preserve the Debian official package lookup after a debuginfod miss."""
        self.target["package"] = {"format": "deb", "name": "bash", "version": "1:5.2.15-2+b13", "arch": "arm64"}
        missing = HTTPError("https://debuginfod.debian.net", 404, "Not found", {}, None)
        archive = self.root / "bash.deb"
        with patch.object(generator, "fetch", side_effect=[missing, (archive, {})]) as fetch, \
                patch.object(generator, "package_elf") as extract:
            generator.download_artifact(self.args, self.target, self.key, self.root, [], "debian", debug=False)
        self.assertTrue(fetch.call_args.args[0].endswith("bash_5.2.15-2%2Bb13_arm64.deb"))
        extract.assert_called_once_with(archive, self.root / "executable", self.key, debug=False)


if __name__ == "__main__":
    unittest.main()
