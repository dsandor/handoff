"""The Kubernetes manifests must stay in step with the release and keep the
rules the server depends on. Checked as text, so no YAML library is needed."""
import json
import pathlib
import re
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[2]
K8S = ROOT / "deploy" / "k8s"
SERVERS = ["handoff.yaml", "handoff-secret-tokens.yaml"]


def code(text):
    """The manifest without its comments."""
    return "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))


class Manifests(unittest.TestCase):
    def test_image_tag_is_the_plugin_version(self):
        version = json.loads((ROOT / "plugin/.claude-plugin/plugin.json").read_text())["version"]
        for name in SERVERS:
            tags = re.findall(r"ghcr\.io/dsandor/handoff:(\S+)", code((K8S / name).read_text()))
            self.assertEqual(tags, [version], name)

    def test_readme_names_the_plugin_version(self):
        version = json.loads((ROOT / "plugin/.claude-plugin/plugin.json").read_text())["version"]
        tags = set(re.findall(r"ghcr\.io/dsandor/handoff:([0-9][^\s`]*)", (ROOT / "README.md").read_text()))
        self.assertEqual(tags, {version})

    def test_ingress_example_survives_uncommenting(self):
        text = (K8S / "ingress.example.yaml").read_text()
        self.assertNotIn("annotations: {}", text)
        self.assertIn("  # annotations:\n", text)

    def test_one_pod_only(self):
        for name in SERVERS:
            text = code((K8S / name).read_text())
            self.assertRegex(text, r"\n  replicas: 1\n", name)
            self.assertRegex(text, r"strategy:\n    type: Recreate\n", name)
            self.assertIn("accessModes: [ReadWriteOnce]", text, name)

    def test_secret_is_mounted_whole(self):
        text = code((K8S / "handoff-secret-tokens.yaml").read_text())
        self.assertNotIn("subPath", text)
        self.assertIn("secretName: handoff-tokens", text)
        self.assertRegex(text, r"name: HANDOFF_INIT_TOKENS\n\s+value: \"0\"")
        self.assertRegex(text, r"name: HANDOFF_TOKENS_FILE\n\s+value: /tokens/tokens.txt")

    def test_volume_tokens_use_the_image_defaults(self):
        text = code((K8S / "handoff.yaml").read_text())
        self.assertNotIn("HANDOFF_TOKENS_FILE", text)
        self.assertNotIn("HANDOFF_INIT_TOKENS", text)

    def test_image_defaults(self):
        docker = (ROOT / "Dockerfile").read_text()
        for want in ["HANDOFF_DATA=/data/handoffs.json", "HANDOFF_TOKENS_FILE=/data/tokens.txt", "HANDOFF_INIT_TOKENS=1"]:
            self.assertIn(want, docker)


if __name__ == "__main__":
    unittest.main()
