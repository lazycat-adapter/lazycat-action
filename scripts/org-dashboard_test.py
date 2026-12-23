import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

MODULE_PATH = Path(__file__).with_name("org-dashboard.py")
SPEC = importlib.util.spec_from_file_location("org_dashboard", MODULE_PATH)
assert SPEC and SPEC.loader
org_dashboard = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(org_dashboard)


class OrgDashboardTest(unittest.TestCase):
    def _write_adapter(
        self,
        root: Path,
        name: str,
        pkg_id: str,
        version: str,
        wf_ref: str = "lazycat-adapter/lazycat-action/.github/workflows/lazycat.yml@v1",
        official: str = "true",
        force_rebuild: bool = True,
        concurrency: bool = True,
    ) -> None:
        d = root / name
        (d / ".github" / "workflows").mkdir(parents=True)
        (d / "package.yml").write_text(f"package: {pkg_id}\nversion: {version}\n", encoding="utf-8")
        (d / "lazycat-action.yml").write_text(
            f"version: 2\nstores:\n  official:\n    enabled: {official}\n",
            encoding="utf-8",
        )
        (d / ".lazycat-action.lock.yml").write_text(
            "status: submitted\n"
            f"application:\n  package_id: {pkg_id}\n  version: {version}\n"
            "source:\n  version: 2.0.0\n"
            "reviews:\n  - id: 12345\n    status: waiting\n",
            encoding="utf-8",
        )
        conc_line = "concurrency:\n  group: test\n  cancel-in-progress: false\n" if concurrency else ""
        fr_line = "      force-rebuild: false\n" if force_rebuild else ""
        (d / ".github" / "workflows" / "update.yml").write_text(
            f"name: Update\n{conc_line}jobs:\n  update:\n    uses: {wf_ref}\n    with:\n{fr_line}",
            encoding="utf-8",
        )

    def test_scan_local_dir_detects_conflicts_and_drift(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_adapter(root, "alpha-adapter", "cloud.lazycat.app.shared", "1.0.0")
            self._write_adapter(
                root,
                "beta-adapter",
                "cloud.lazycat.app.shared",
                "1.1.0",
                wf_ref="wcaqrl/lazycat-action/.github/workflows/lazycat.yml@v1",
                official="false",
                force_rebuild=False,
                concurrency=False,
            )
            entries = org_dashboard.scan_local_dir(root, None)
            report = org_dashboard.build_report(entries)
            self.assertEqual(report["total"], 2)
            self.assertEqual(
                report["conflicts"],
                {"cloud.lazycat.app.shared": ["alpha-adapter", "beta-adapter"]},
            )
            beta = next(e for e in report["adapters"] if e["repo"] == "beta-adapter")
            self.assertFalse(beta["official_enabled"])
            self.assertEqual(beta["review_id"], "12345")
            self.assertEqual(beta["review_status"], "waiting")
            self.assertEqual(beta["drift"], ["non-v1-ref", "no-force-rebuild", "no-concurrency"])

            out_json = root / "releases.json"
            out_md = root / "dashboard.md"
            org_dashboard.main(
                [
                    "--local-dir",
                    str(root),
                    "--no-store-fetch",
                    "--json-out",
                    str(out_json),
                    "--markdown-out",
                    str(out_md),
                ]
            )
            loaded = json.loads(out_json.read_text(encoding="utf-8"))
            self.assertEqual(loaded["total"], 2)
            self.assertIn("Package ID Conflicts", out_md.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
