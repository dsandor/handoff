"""Tests for plugin/bin/handoff, the launcher that finds or fetches the binary."""

import functools
import hashlib
import http.server
import json
import os
import platform
import stat
import subprocess
import sys
import tempfile
import threading
import unittest

HERE = os.path.dirname(os.path.realpath(__file__))
LAUNCHER = os.path.join(HERE, "..", "bin", "handoff")
with open(os.path.join(HERE, "..", ".claude-plugin", "plugin.json")) as f:
    VERSION = json.load(f)["version"]


def fake_binary(path, version, label="fake"):
    """Write an executable that answers `version` and echoes anything else."""
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        f.write(
            "#!%s\nimport sys\n"
            "if sys.argv[1:] == ['version']:\n    print('handoff %s')\n"
            "else:\n    print('%s ' + ' '.join(sys.argv[1:]))\n" % (sys.executable, version, label)
        )
    os.chmod(path, 0o755)
    return path


def asset_name():
    system = {"Darwin": "darwin", "Linux": "linux"}[platform.system()]
    machine = {"x86_64": "amd64", "amd64": "amd64", "arm64": "arm64", "aarch64": "arm64"}[platform.machine()]
    return "handoff_%s_%s" % (system, machine)


class QuietHandler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass


class LauncherTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = os.path.realpath(self.tmp.name)
        self.state = os.path.join(self.root, "state")
        self.pathdir = os.path.join(self.root, "path")
        os.makedirs(self.pathdir)
        self.env = {
            "HOME": os.path.join(self.root, "home"),
            "HANDOFF_HOME": self.state,
            "PATH": self.pathdir,
        }

    def cached(self):
        return os.path.join(self.state, "bin", "handoff-" + VERSION)

    def run_launcher(self, *args, launcher=LAUNCHER, **env):
        e = dict(self.env)
        e.update(env)
        return subprocess.run(
            [sys.executable, launcher] + list(args),
            env=e, capture_output=True, text=True, timeout=60,
        )

    def test_handoff_bin_wins(self):
        fake = fake_binary(os.path.join(self.root, "custom", "handoff"), "0.0.1")
        fake_binary(self.cached(), VERSION, "cached")
        r = self.run_launcher("version", "x", HANDOFF_BIN=fake)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stdout.strip(), "fake version x")

    def test_cached_binary_used(self):
        fake_binary(self.cached(), VERSION, "cached")
        r = self.run_launcher("threads")
        self.assertEqual(r.stdout.strip(), "cached threads", r.stderr)

    def test_path_binary_used_and_launcher_skipped(self):
        first = os.path.join(self.root, "first")
        os.makedirs(first)
        os.symlink(os.path.realpath(LAUNCHER), os.path.join(first, "handoff"))
        fake_binary(os.path.join(self.pathdir, "handoff"), VERSION, "onpath")
        r = self.run_launcher("threads", launcher=os.path.join(first, "handoff"),
                              PATH=first + os.pathsep + self.pathdir)
        self.assertEqual(r.stdout.strip(), "onpath threads", r.stderr)

    def test_old_binary_on_path_skipped(self):
        fake_binary(os.path.join(self.pathdir, "handoff"), "0.2.0", "old")
        fake_binary(os.path.join(self.env["HOME"], "go", "bin", "handoff"), "dev", "devbuild")
        r = self.run_launcher("threads")
        self.assertEqual(r.stdout.strip(), "devbuild threads", r.stderr)

    def test_newer_binary_on_path_accepted(self):
        fake_binary(os.path.join(self.pathdir, "handoff"), "99.0.0", "newer")
        r = self.run_launcher("threads")
        self.assertEqual(r.stdout.strip(), "newer threads", r.stderr)

    def test_hook_without_binary_is_silent(self):
        r = self.run_launcher("hook", "stop")
        self.assertEqual((r.returncode, r.stdout, r.stderr), (0, "", ""))

    def test_other_without_binary_explains(self):
        r = self.run_launcher("threads")
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertIn("make install", r.stderr)

    def serve(self, directory):
        handler = functools.partial(QuietHandler, directory=directory)
        srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        self.addCleanup(srv.server_close)
        return "http://127.0.0.1:%d" % srv.server_address[1]

    def release(self, checksum=None):
        rel = os.path.join(self.root, "release")
        binary = fake_binary(os.path.join(rel, asset_name()), VERSION, "downloaded")
        with open(binary, "rb") as f:
            digest = hashlib.sha256(f.read()).hexdigest()
        with open(os.path.join(rel, "checksums.txt"), "w") as f:
            f.write("%s  some_other_file\n%s  %s\n" % ("0" * 64, checksum or digest, asset_name()))
        return self.serve(rel)

    def test_download_and_verify(self):
        url = self.release()
        r = self.run_launcher("setup", "-status", HANDOFF_RELEASE_URL=url)
        self.assertEqual(r.stdout.strip(), "downloaded setup -status", r.stderr)
        self.assertTrue(os.path.exists(self.cached()))
        self.assertTrue(os.stat(self.cached()).st_mode & stat.S_IXUSR)
        self.assertEqual(os.listdir(os.path.dirname(self.cached())), ["handoff-" + VERSION])

    def test_mcp_download_keeps_stdout_clean(self):
        url = self.release()
        r = self.run_launcher("mcp", HANDOFF_RELEASE_URL=url)
        self.assertEqual(r.stdout.strip(), "downloaded mcp", r.stderr)

    def test_checksum_mismatch_rejected(self):
        url = self.release(checksum="f" * 64)
        r = self.run_launcher("setup", HANDOFF_RELEASE_URL=url)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertIn("checksum mismatch", r.stderr)
        bindir = os.path.dirname(self.cached())
        self.assertEqual(os.listdir(bindir) if os.path.isdir(bindir) else [], [])

    def test_download_unavailable_explains(self):
        url = self.serve(self.root)  # no release files here
        r = self.run_launcher("setup", HANDOFF_RELEASE_URL=url)
        self.assertEqual(r.returncode, 1)
        self.assertIn("make install", r.stderr)

    def test_state_dir_with_space(self):
        state = os.path.join(self.root, "has space")
        fake_binary(os.path.join(state, "bin", "handoff-" + VERSION), VERSION, "spaced")
        r = self.run_launcher("threads", HANDOFF_HOME=state)
        self.assertEqual(r.stdout.strip(), "spaced threads", r.stderr)

    def test_two_launcher_copies_do_not_recurse(self):
        # Two copies of the plugin can both be on PATH (a marketplace copy and
        # a checkout). Each must not keep asking the other for its version.
        import shutil
        import time
        dirs = []
        for name in ("a", "b"):
            plug = os.path.join(self.root, name)
            shutil.copytree(os.path.join(HERE, ".."), plug, ignore=shutil.ignore_patterns("tests", "__pycache__"))
            dirs.append(os.path.join(plug, "bin"))
        start = time.time()
        r = self.run_launcher("hook", "stop", launcher=os.path.join(dirs[0], "handoff"),
                              PATH=os.pathsep.join(dirs + [os.path.dirname(sys.executable)]))
        self.assertEqual((r.returncode, r.stdout, r.stderr), (0, "", ""))
        self.assertLess(time.time() - start, 3)

    def test_setup_skill_only_preapproves_setup(self):
        # The skill must not pre-approve other subcommands: `watch -cmd` runs
        # arbitrary commands and `invite -url` opens the server to the network.
        with open(os.path.join(HERE, "..", "skills", "setup", "SKILL.md")) as f:
            lines = [l.strip() for l in f if l.startswith("allowed-tools:")]
        self.assertEqual(lines, ['allowed-tools: Bash("${CLAUDE_PLUGIN_ROOT}/bin/handoff" setup *)'])

    def test_default_state_dir_matches_go(self):
        # Same rule as os.UserConfigDir in the binary.
        if platform.system() == "Darwin":
            state = os.path.join(self.env["HOME"], "Library", "Application Support", "handoff")
        else:
            state = os.path.join(self.env["HOME"], ".config", "handoff")
        fake_binary(os.path.join(state, "bin", "handoff-" + VERSION), VERSION, "default")
        env = {k: v for k, v in self.env.items() if k != "HANDOFF_HOME"}
        r = subprocess.run([sys.executable, LAUNCHER, "threads"], env=env, capture_output=True, text=True, timeout=60)
        self.assertEqual(r.stdout.strip(), "default threads", r.stderr)


if __name__ == "__main__":
    unittest.main()
