import http.server
import importlib.util
import json
import tempfile
import threading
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
        lock_status: str = "submitted",
        review_status: str = "waiting",
        review_id: str = "12345",
    ) -> None:
        d = root / name
        (d / ".github" / "workflows").mkdir(parents=True)
        (d / "package.yml").write_text(f"package: {pkg_id}\nversion: {version}\n", encoding="utf-8")
        (d / "lazycat-action.yml").write_text(
            f"version: 2\nstores:\n  official:\n    enabled: {official}\n",
            encoding="utf-8",
        )
        (d / ".lazycat-action.lock.yml").write_text(
            f"status: {lock_status}\n"
            f"application:\n  package_id: {pkg_id}\n  version: {version}\n"
            "source:\n  version: 2.0.0\n"
            f"reviews:\n  - id: {review_id}\n    status: {review_status}\n",
            encoding="utf-8",
        )
        conc_line = "concurrency:\n  group: test\n  cancel-in-progress: false\n" if concurrency else ""
        fr_line = "      force-rebuild: false\n" if force_rebuild else ""
        (d / ".github" / "workflows" / "update.yml").write_text(
            f"name: Update\n{conc_line}jobs:\n  update:\n    uses: {wf_ref}\n    with:\n{fr_line}",
            encoding="utf-8",
        )

    def test_scan_local_dir_with_policy_and_alerts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_adapter(root, "alpha-adapter", "cloud.lazycat.app.shared", "1.0.0", review_status="rejected")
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
            self._write_adapter(
                root,
                "manual-adapter",
                "peter.lazycat.app.manual",
                "2.0.0",
                official="false",
                force_rebuild=False,
                concurrency=False,
            )
            policy_path = root / "org-policy.json"
            policy_path.write_text(
                json.dumps(
                    {
                        "org": "lazycat-adapter",
                        "shared": [{"repo": "lazycat-action", "note": "公用引擎"}],
                        "testing": [{"repo": "cloner-builder", "note": "测试仓"}],
                        "manual_submit": {"manual-adapter": "内部约定，不开启自动提交"},
                    }
                ),
                encoding="utf-8",
            )

            out_json = root / "releases.json"
            out_md = root / "README.md"
            out_alerts = root / "alerts.md"
            org_dashboard.main(
                [
                    "--local-dir",
                    str(root),
                    "--policy-file",
                    str(policy_path),
                    "--no-store-fetch",
                    "--json-out",
                    str(out_json),
                    "--markdown-out",
                    str(out_md),
                    "--alerts-out",
                    str(out_alerts),
                ]
            )
            loaded = json.loads(out_json.read_text(encoding="utf-8"))
            self.assertEqual(loaded["total"], 3)
            self.assertEqual(
                loaded["conflicts"],
                {"cloud.lazycat.app.shared": ["alpha-adapter", "beta-adapter"]},
            )
            manual = next(e for e in loaded["adapters"] if e["repo"] == "manual-adapter")
            self.assertEqual(manual["policy"], "manual_submit")
            self.assertEqual(manual["drift"], [])

            beta = next(e for e in loaded["adapters"] if e["repo"] == "beta-adapter")
            self.assertEqual(beta["drift"], ["non-v1-ref", "no-force-rebuild", "no-concurrency"])

            md_text = out_md.read_text(encoding="utf-8")
            self.assertIn("lazycat-action", md_text)
            self.assertIn("cloner-builder", md_text)
            self.assertIn("不开启自动提交的仓库", md_text)
            self.assertIn("包名冲突", md_text)
            self.assertIn("| :--- | :--- | :--- | :---: | :--- | :--- |", md_text)
            header_line = next(line for line in md_text.splitlines() if org_dashboard._nowrap("包名") in line and org_dashboard._nowrap("仓库") in line)
            self.assertLess(header_line.index(org_dashboard._nowrap("包名")), header_line.index(org_dashboard._nowrap("仓库")))
            manual_row = next(line for line in md_text.splitlines() if "`peter.lazycat.app.manual`" in line)
            self.assertLess(manual_row.index("`peter.lazycat.app.manual`"), manual_row.index("`manual-adapter`"))
            self.assertIn(org_dashboard._nowrap("🔒 人工"), md_text)
            self.assertIn(org_dashboard._nowrap("❌ 被拒"), md_text)
            self.assertIn("\u2060", org_dashboard._sync_badge(manual))
            alerts_text = out_alerts.read_text(encoding="utf-8")
            self.assertIn("审核被拒", alerts_text)
            self.assertIn("包名冲突", alerts_text)
            self.assertNotIn("manual-adapter", alerts_text)

    def test_fetch_store_info_and_zero_alerts(self) -> None:
        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self) -> None:  # noqa: N802
                if self.path == "/zh/v3/app_cloud.lazycat.app.demo.json":
                    body = json.dumps(
                        {
                            "package": "cloud.lazycat.app.demo",
                            "information": {"name": "Demo"},
                            "version": {"name": "1.2.3"},
                            "count": {"downloads": 42},
                        }
                    ).encode("utf-8")
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                else:
                    self.send_response(404)
                    self.end_headers()

            def log_message(self, format: str, *args: object) -> None:  # noqa: A002
                return

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        port = server.server_address[1]
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                self._write_adapter(
                    root,
                    "demo-adapter",
                    "cloud.lazycat.app.demo",
                    "1.2.3",
                    review_status="approved",
                )
                out_json = root / "releases.json"
                out_alerts = root / "alerts.md"
                org_dashboard.main(
                    [
                        "--local-dir",
                        str(root),
                        "--store-url",
                        f"http://127.0.0.1:{port}",
                        "--json-out",
                        str(out_json),
                        "--alerts-out",
                        str(out_alerts),
                    ]
                )
                loaded = json.loads(out_json.read_text(encoding="utf-8"))
                entry = loaded["adapters"][0]
                self.assertEqual(entry["store_version"], "1.2.3")
                self.assertEqual(entry["downloads"], 42)
                self.assertEqual(out_alerts.read_text(encoding="utf-8"), "")
        finally:
            server.shutdown()
            server.server_close()


    def test_repo_naming_validation(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_adapter(root, "vue-torrent-adapter", "cloud.lazycat.app.vuetorrent", "1.0.0", review_status="approved")
            self._write_adapter(root, "VueTorrent-adapter", "cloud.lazycat.app.vuetorrent2", "1.0.0", review_status="approved")
            self._write_adapter(root, "bad_name-adapter", "peter.lazycat.app.bad", "1.0.0", official="false", force_rebuild=False, concurrency=False, review_status="approved")
            policy = {
                "org": "lazycat-adapter",
                "shared": [],
                "testing": [],
                "manual_submit": {"bad_name-adapter": "人工维护"},
            }
            entries = org_dashboard.scan_local_dir(root, None, policy)
            report = org_dashboard.build_report(entries, policy)
            by_name = {e["repo"]: e for e in report["adapters"]}
            self.assertEqual(by_name["vue-torrent-adapter"]["drift"], [])
            self.assertIn("invalid-repo-name", by_name["VueTorrent-adapter"]["drift"])
            self.assertEqual(by_name["bad_name-adapter"]["drift"], ["invalid-repo-name"])
            alerts_text = "\n".join(report["alerts"])
            self.assertIn("VueTorrent-adapter", alerts_text)
            self.assertIn("bad_name-adapter", alerts_text)
            self.assertNotIn("vue-torrent-adapter", alerts_text)

    def test_custom_state_file_and_ci_failure_alert(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self._write_adapter(
                root,
                "custom-adapter",
                "cloud.lazycat.app.custom",
                "2026.12.29",
                lock_status="submitted",
                review_status="waiting",
                review_id="11111",
            )
            d = root / "custom-adapter"
            (d / "lazycat-action.yml").write_text(
                "version: 2\nstate:\n  file: .lazycat-action.custom.lock.yml\nstores:\n  official:\n    enabled: true\n",
                encoding="utf-8",
            )
            (d / ".lazycat-action.custom.lock.yml").write_text(
                "status: submitted\n"
                "application:\n  package_id: cloud.lazycat.app.custom\n  version: 2026.12.29\n"
                "source:\n  version: 2026.12.29\n"
                "reviews:\n  - id: 99999\n    status: approved\n",
                encoding="utf-8",
            )
            entry = org_dashboard._read_local_repo(d, None, {"org": "lazycat-adapter", "shared": [], "testing": [], "manual_submit": {}})
            self.assertEqual(entry["review_id"], "99999")
            self.assertEqual(entry["review_status"], "approved")

            ci_entry = org_dashboard._build_entry(
                "failing-adapter",
                "package: cloud.lazycat.app.failing\nversion: 1.0.0\n",
                "version: 2\nstores:\n  official:\n    enabled: true\n",
                "status: submitted\nreviews:\n  - id: 1\n    status: approved\n",
                "jobs:\n  update:\n    uses: lazycat-adapter/lazycat-action/.github/workflows/lazycat.yml@v1\n",
                None,
                {"org": "lazycat-adapter", "shared": [], "testing": [], "manual_submit": {}},
                ci_info={"run_number": 10, "conclusion": "failure", "html_url": "https://github.com/lazycat-adapter/failing-adapter/actions/runs/10"},
            )
            report = org_dashboard.build_report([ci_entry])
            self.assertTrue(any("CI 运行失败" in a and "failing-adapter" in a and "#10" in a for a in report["alerts"]))
            self.assertEqual(org_dashboard._sync_badge(ci_entry), org_dashboard._nowrap("❌ CI失败"))


if __name__ == "__main__":
    unittest.main()
