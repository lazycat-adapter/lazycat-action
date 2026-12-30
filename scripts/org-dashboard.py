#!/usr/bin/env python3
"""Aggregate status across LazyCat *-adapter repositories into Markdown, releases.json, and alerts.

Uses only the Python standard library. Supports scanning local checkouts (--local-dir)
or a GitHub organization via REST API (--org).
"""

from __future__ import annotations

import argparse
import base64
import datetime as dt
import json
import os
import re
import subprocess
import sys
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

DEFAULT_STORE_URL = "https://dl.lazycatmicroserver.com/appstore/metarepo"
DEFAULT_ORG = "lazycat-adapter"
STANDARD_WORKFLOW_REF = "lazycat-adapter/lazycat-action/.github/workflows/lazycat.yml@v1"
ADAPTER_REPO_NAME_RE = re.compile(r"^[a-z0-9]+(?:-[a-z0-9]+)*-adapter$")


def _simple_yaml_scalar(text: str, key: str) -> str:
    pattern = re.compile(rf"(?m)^[ \t]*{re.escape(key)}:[ \t]*['\"]?([^'\"\n#]+?)['\"]?[ \t]*(?:#.*)?$")
    match = pattern.search(text)
    return match.group(1).strip() if match else ""


def _parse_nested_lock(text: str) -> dict[str, Any]:
    """Minimal parser for .lazycat-action.lock.yml fields without PyYAML dependency."""
    result: dict[str, Any] = {
        "status": "",
        "app_version": "",
        "package_id": "",
        "source_version": "",
        "review_status": "",
        "review_id": "",
    }
    section = ""
    in_reviews = False
    current_review: dict[str, str] = {}
    reviews: list[dict[str, str]] = []

    for raw_line in text.splitlines():
        if not raw_line.strip() or raw_line.lstrip().startswith("#"):
            continue
        indent = len(raw_line) - len(raw_line.lstrip(" "))
        line = raw_line.strip()

        if indent == 0:
            if current_review:
                reviews.append(current_review)
                current_review = {}
            in_reviews = False
            if line.startswith("status:"):
                result["status"] = line.split(":", 1)[1].strip().strip("'\"")
            elif line.startswith("application:"):
                section = "application"
            elif line.startswith("source:"):
                section = "source"
            elif line.startswith("reviews:"):
                section = "reviews"
                in_reviews = True
            else:
                section = ""
            continue

        if in_reviews:
            if line.startswith("- "):
                if current_review:
                    reviews.append(current_review)
                    current_review = {}
                line = line[2:].strip()
            if ":" in line:
                k, v = line.split(":", 1)
                current_review[k.strip()] = v.strip().strip("'\"")
            continue

        if ":" in line:
            k, v = line.split(":", 1)
            k = k.strip()
            v = v.strip().strip("'\"")
            if section == "application":
                if k == "version" and not result["app_version"]:
                    result["app_version"] = v
                elif k == "package_id" and not result["package_id"]:
                    result["package_id"] = v
            elif section == "source":
                if k == "version" and not result["source_version"]:
                    result["source_version"] = v

    if current_review:
        reviews.append(current_review)
    if reviews:
        latest = reviews[-1]
        result["review_status"] = latest.get("status", "")
        result["review_id"] = latest.get("id", "")
    return result


def _parse_workflow_info(workflow_text: str) -> dict[str, Any]:
    ref_match = re.search(r"uses:\s*([^\s#]*lazycat-action[^\s#]*)", workflow_text)
    uses_ref = ref_match.group(1).strip() if ref_match else ""
    is_standard_v1 = uses_ref == STANDARD_WORKFLOW_REF
    has_force_rebuild = "force-rebuild" in workflow_text
    has_concurrency = bool(re.search(r"(?m)^concurrency:", workflow_text))
    has_schedule = bool(re.search(r"(?m)^[ \t]+schedule:", workflow_text))
    return {
        "uses_ref": uses_ref,
        "standard_v1": is_standard_v1,
        "has_force_rebuild": has_force_rebuild,
        "has_concurrency": has_concurrency,
        "has_schedule": has_schedule,
    }


def _parse_official_enabled(action_cfg: str) -> bool | None:
    match = re.search(r"(?ms)^[ \t]*official:\s*\n(.*?)(?:^[ \t]{0,2}[a-zA-Z0-9_-]+:|\Z)", action_cfg)
    if not match:
        return None
    block = match.group(1)
    enabled_match = re.search(r"(?m)^[ \t]+enabled:\s*(true|false)\b", block, re.IGNORECASE)
    if not enabled_match:
        return None
    return enabled_match.group(1).lower() == "true"


def _parse_state_file(action_cfg: str) -> str:
    match = re.search(r"(?ms)^state:\s*\n(.*?)(?:^[a-zA-Z0-9_-]+:|\Z)", action_cfg)
    if match:
        file_match = re.search(
            r"(?m)^[ \t]+file:[ \t]*['\"]?([^'\"\n#]+?)['\"]?[ \t]*(?:#.*)?$",
            match.group(1),
        )
        if file_match:
            val = file_match.group(1).strip()
            if val and not val.startswith("/") and ".." not in val.split("/"):
                return val
    return ".lazycat-action.lock.yml"


def load_policy(policy_file: Path | None) -> dict[str, Any]:
    if policy_file is None:
        return {"org": DEFAULT_ORG, "shared": [], "testing": [], "manual_submit": {}}
    data = json.loads(policy_file.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError("policy file must be a JSON object")
    manual_submit = data.get("manual_submit") or {}
    if not isinstance(manual_submit, dict):
        raise ValueError("policy manual_submit must be a JSON object")
    return {
        "org": str(data.get("org") or DEFAULT_ORG).strip(),
        "shared": list(data.get("shared") or []),
        "testing": list(data.get("testing") or []),
        "manual_submit": {str(k).strip(): str(v).strip() for k, v in manual_submit.items()},
    }


def _fetch_store_info(store_url: str, package_id: str, timeout: float = 10.0) -> dict[str, Any]:
    empty = {"store_version": "", "store_name": "", "downloads": None}
    if not package_id:
        return empty
    base = store_url.rstrip("/")
    url = f"{base}/zh/v3/app_{package_id}.json"
    req = urllib.request.Request(url, headers={"User-Agent": "lazycat-action-org-dashboard/1.1"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            if resp.status != 200:
                return empty
            data = json.loads(resp.read().decode("utf-8", errors="replace"))
    except (urllib.error.URLError, TimeoutError, json.JSONDecodeError, ValueError):
        return empty
    version = data.get("version")
    store_version = str(version.get("name", "")).strip() if isinstance(version, dict) else ""
    info = data.get("information")
    store_name = str(info.get("name", "")).strip() if isinstance(info, dict) else ""
    count = data.get("count")
    downloads = count.get("downloads") if isinstance(count, dict) and isinstance(count.get("downloads"), int) else None
    return {"store_version": store_version, "store_name": store_name, "downloads": downloads}


def _repo_belongs_to_org(repo_dir: Path, org: str) -> bool:
    if not (repo_dir / ".git").exists():
        return False
    try:
        proc = subprocess.run(
            ["git", "-C", str(repo_dir), "remote", "get-url", "origin"],
            capture_output=True,
            text=True,
            check=False,
            timeout=5,
        )
    except (OSError, subprocess.SubprocessError):
        return False
    if proc.returncode != 0:
        return False
    remote = proc.stdout.strip()
    target = org.lower()
    return (
        f"github.com:{target}/" in remote.lower()
        or f"github.com/{target}/" in remote.lower()
    )


def _build_entry(
    repo_name: str,
    pkg_text: str,
    cfg_text: str,
    lock_text: str,
    wf_text: str,
    store_url: str | None,
    policy: dict[str, Any],
    ci_info: dict[str, Any] | None = None,
) -> dict[str, Any]:
    lock = _parse_nested_lock(lock_text)
    package_id = _simple_yaml_scalar(pkg_text, "package") or lock["package_id"]
    local_version = _simple_yaml_scalar(pkg_text, "version") or lock["app_version"]
    official_enabled = _parse_official_enabled(cfg_text)
    wf = _parse_workflow_info(wf_text)
    store_info = _fetch_store_info(store_url, package_id) if (store_url and package_id) else {"store_version": "", "store_name": "", "downloads": None}

    manual_notes: dict[str, str] = policy.get("manual_submit", {})
    if repo_name in manual_notes:
        repo_policy = "manual_submit"
        policy_note = manual_notes[repo_name]
    else:
        repo_policy = "auto_sync"
        policy_note = ""

    drift: list[str] = []
    if not ADAPTER_REPO_NAME_RE.match(repo_name):
        drift.append("invalid-repo-name")
    if repo_policy != "manual_submit":
        if wf["uses_ref"] and not wf["standard_v1"]:
            drift.append("non-v1-ref")
        if wf["uses_ref"] and not wf["has_force_rebuild"]:
            drift.append("no-force-rebuild")
        if wf["uses_ref"] and not wf["has_concurrency"]:
            drift.append("no-concurrency")

    return {
        "repo": repo_name,
        "package_id": package_id,
        "local_version": local_version,
        "source_version": lock["source_version"],
        "store_version": store_info["store_version"],
        "store_name": store_info["store_name"],
        "downloads": store_info["downloads"],
        "lock_status": lock["status"],
        "review_status": lock["review_status"],
        "review_id": lock["review_id"],
        "official_enabled": official_enabled,
        "policy": repo_policy,
        "policy_note": policy_note,
        "workflow": wf,
        "ci": ci_info or {},
        "drift": drift,
    }


def _read_local_repo(repo_dir: Path, store_url: str | None, policy: dict[str, Any]) -> dict[str, Any]:
    pkg_text = (repo_dir / "package.yml").read_text(encoding="utf-8", errors="replace") if (repo_dir / "package.yml").is_file() else ""
    cfg_text = (repo_dir / "lazycat-action.yml").read_text(encoding="utf-8", errors="replace") if (repo_dir / "lazycat-action.yml").is_file() else ""
    state_file = _parse_state_file(cfg_text)
    lock_path = repo_dir / state_file
    lock_text = lock_path.read_text(encoding="utf-8", errors="replace") if lock_path.is_file() else ""
    if not lock_text and state_file != ".lazycat-action.lock.yml":
        fallback = repo_dir / ".lazycat-action.lock.yml"
        lock_text = fallback.read_text(encoding="utf-8", errors="replace") if fallback.is_file() else ""
    wf_path = repo_dir / ".github" / "workflows" / "update.yml"
    wf_text = wf_path.read_text(encoding="utf-8", errors="replace") if wf_path.is_file() else ""
    return _build_entry(repo_dir.name, pkg_text, cfg_text, lock_text, wf_text, store_url, policy)


def _github_get_json(url: str, token: str | None) -> Any:
    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "lazycat-action-org-dashboard/1.1",
    }
    if token:
        headers["Authorization"] = f"Bearer {token}"
    req = urllib.request.Request(url, headers=headers)
    with urllib.request.urlopen(req, timeout=20) as resp:
        return json.loads(resp.read().decode("utf-8"))


def _github_read_file(org: str, repo: str, path: str, token: str | None) -> str:
    url = f"https://api.github.com/repos/{org}/{repo}/contents/{path}"
    try:
        data = _github_get_json(url, token)
    except urllib.error.HTTPError as err:
        if err.code == 404:
            return ""
        raise
    content = data.get("content", "")
    if not content:
        return ""
    return base64.b64decode(content).decode("utf-8", errors="replace")


def _github_latest_workflow_run(org: str, repo: str, token: str | None) -> dict[str, Any]:
    url = f"https://api.github.com/repos/{org}/{repo}/actions/workflows/update.yml/runs?per_page=1"
    try:
        data = _github_get_json(url, token)
    except (urllib.error.URLError, TimeoutError, json.JSONDecodeError, ValueError):
        return {}
    runs = data.get("workflow_runs") if isinstance(data, dict) else None
    if not isinstance(runs, list) or not runs:
        return {}
    latest = runs[0]
    if not isinstance(latest, dict):
        return {}
    return {
        "run_id": latest.get("id"),
        "run_number": latest.get("run_number"),
        "status": latest.get("status") or "",
        "conclusion": latest.get("conclusion") or "",
        "html_url": latest.get("html_url") or "",
        "created_at": latest.get("created_at") or "",
    }


def scan_github_org(org: str, token: str | None, store_url: str | None, policy: dict[str, Any]) -> list[dict[str, Any]]:
    repos: list[dict[str, Any]] = []
    page = 1
    while True:
        batch = _github_get_json(f"https://api.github.com/orgs/{org}/repos?per_page=100&page={page}", token)
        if not batch:
            break
        for r in batch:
            name = r.get("name", "")
            if name.endswith("-adapter") and not r.get("archived", False):
                repos.append(r)
        if len(batch) < 100:
            break
        page += 1

    entries: list[dict[str, Any]] = []
    for r in sorted(repos, key=lambda x: x["name"]):
        name = r["name"]
        pkg_text = _github_read_file(org, name, "package.yml", token)
        cfg_text = _github_read_file(org, name, "lazycat-action.yml", token)
        state_file = _parse_state_file(cfg_text)
        lock_text = _github_read_file(org, name, state_file, token)
        if not lock_text and state_file != ".lazycat-action.lock.yml":
            lock_text = _github_read_file(org, name, ".lazycat-action.lock.yml", token)
        wf_text = _github_read_file(org, name, ".github/workflows/update.yml", token)
        ci_info = _github_latest_workflow_run(org, name, token)
        entries.append(_build_entry(name, pkg_text, cfg_text, lock_text, wf_text, store_url, policy, ci_info=ci_info))
    return entries


def scan_local_dir(
    local_dir: Path,
    store_url: str | None,
    policy: dict[str, Any],
    only_org: str | None = None,
) -> list[dict[str, Any]]:
    entries: list[dict[str, Any]] = []
    for child in sorted(local_dir.iterdir()):
        if not child.is_dir() or not child.name.endswith("-adapter"):
            continue
        if only_org and not _repo_belongs_to_org(child, only_org):
            continue
        entries.append(_read_local_repo(child, store_url, policy))
    return entries


def detect_conflicts(entries: list[dict[str, Any]]) -> dict[str, list[str]]:
    by_pkg: dict[str, list[str]] = {}
    for entry in entries:
        pkg = entry.get("package_id", "")
        if not pkg:
            continue
        by_pkg.setdefault(pkg, []).append(entry["repo"])
    return {pkg: repos for pkg, repos in sorted(by_pkg.items()) if len(repos) > 1}


def collect_alerts(entries: list[dict[str, Any]], conflicts: dict[str, list[str]]) -> list[str]:
    alerts: list[str] = []
    for pkg, repos in conflicts.items():
        repo_list = ", ".join(f"`{r}`" for r in repos)
        alerts.append(f"**包名冲突** `{pkg}`：{repo_list}")
    for e in entries:
        repo = e["repo"]
        if e.get("policy") == "manual_submit":
            if "invalid-repo-name" in e.get("drift", []):
                alerts.append(f"**仓库命名不规范** `{repo}`：需符合全小写连字符规范 `^[a-z0-9]+(?:-[a-z0-9]+)*-adapter$`")
            continue
        if e.get("review_status") == "rejected":
            rid = f" (`#{e['review_id']}`)" if e.get("review_id") else ""
            alerts.append(f"**审核被拒** `{repo}`{rid}：当前版本 `{e['local_version'] or '-'}`")
        if e.get("lock_status") == "packaged":
            alerts.append(f"**停留在 packaged** `{repo}`：版本 `{e['local_version'] or '-'}` 尚未完成提审")
        ci = e.get("ci") or {}
        if ci.get("conclusion") in ("failure", "timed_out", "startup_failure"):
            run_num = f"#{ci['run_number']}" if ci.get("run_number") else "-"
            link = f"（[查看日志]({ci['html_url']})）" if ci.get("html_url") else ""
            alerts.append(f"**CI 运行失败** `{repo}`：最近一次运行 `{run_num}` 结论为 `{ci['conclusion']}`{link}")
        if e.get("drift"):
            alerts.append(f"**工作流/命名异常** `{repo}`：{', '.join(e['drift'])}")
    return alerts


def _nowrap(text: str) -> str:
    """Insert Word Joiners between characters so GitHub tables don't wrap CJK cells vertically."""
    if not text:
        return ""
    return "\u2060".join(text.replace(" ", "\u00a0"))


def _min_width_header(label: str, nbsp_count: int) -> str:
    """Pad a left-aligned header cell with non-breaking spaces to reserve minimum column width on GitHub."""
    return _nowrap(label) + ("\u00a0" * nbsp_count)


def _sync_badge(entry: dict[str, Any]) -> str:
    if entry.get("policy") == "manual_submit":
        return _nowrap("🔒 人工")
    if entry.get("review_status") == "rejected":
        return _nowrap("❌ 被拒")
    if entry.get("lock_status") == "packaged":
        return _nowrap("📦 未提审")
    ci = entry.get("ci") or {}
    if ci.get("conclusion") in ("failure", "timed_out", "startup_failure"):
        return _nowrap("❌ CI失败")
    local_v = entry.get("local_version", "")
    store_v = entry.get("store_version", "")
    if store_v and local_v == store_v:
        return _nowrap("✅ 已同步")
    if store_v and local_v != store_v:
        return _nowrap("⏳ 待更新")
    if entry.get("review_status") == "waiting":
        return _nowrap("⏳ 审核中")
    if not store_v:
        return _nowrap("🆕 未上架")
    return "-"


def render_alerts_markdown(alerts: list[str], generated_at: str, org: str) -> str:
    if not alerts:
        return ""
    lines = [
        f"自动巡检时间：`{generated_at}` | 组织：`{org}` | 异常总数：**{len(alerts)}**",
        "",
    ]
    for item in alerts:
        lines.append(f"- {item}")
    lines.extend(
        [
            "",
            "> 本 Issue 由组织看板 workflow 自动维护；全部异常修复后将自动关闭。",
        ]
    )
    return "\n".join(lines) + "\n"


def render_markdown(
    entries: list[dict[str, Any]],
    conflicts: dict[str, list[str]],
    alerts: list[str],
    policy: dict[str, Any],
    generated_at: str,
) -> str:
    org = policy.get("org") or DEFAULT_ORG
    auto_count = sum(1 for e in entries if e.get("policy") != "manual_submit")
    manual_count = sum(1 for e in entries if e.get("policy") == "manual_submit")
    synced_count = sum(
        1
        for e in entries
        if e.get("policy") != "manual_submit" and e.get("store_version") and e.get("local_version") == e.get("store_version")
    )
    waiting_count = sum(1 for e in entries if e.get("review_status") == "waiting")

    lines = [
        f"# {org}",
        "",
        "懒猫微服应用自动化适配组织 — 坚持**一应用一仓**、统一复用 [`lazycat-action@v1`](https://github.com/lazycat-adapter/lazycat-action) 引擎与 SDK 发布通道。",
        "",
        f"> 🕒 最近巡检：`{generated_at}` · 总计 **{len(entries)}** 个适配仓 · 自动跟进 **{auto_count}** · 人工/关闭 **{manual_count}** · 商店已同步 **{synced_count}** · 审核中 **{waiting_count}** · 异常告警 **{len(alerts)}**",
        "",
        f"📥 **需要接入新应用或反馈问题？** 前往 [提交新应用接入 / 问题反馈 Issue](https://github.com/{org}/.github/issues/new/choose)。",
        "",
    ]

    shared = policy.get("shared") or []
    testing = policy.get("testing") or []
    if shared or testing:
        lines.extend(
            [
                "## 🧱 公用与测试仓库",
                "",
                "| 仓库 | 类型 | 说明 |",
                "| --- | --- | --- |",
            ]
        )
        for item in shared:
            name = item.get("repo", "")
            note = item.get("note", "")
            lines.append(f"| [`{name}`](https://github.com/{org}/{name}) | 公用 | {note} |")
        for item in testing:
            name = item.get("repo", "")
            note = item.get("note", "")
            lines.append(f"| [`{name}`](https://github.com/{org}/{name}) | 测试 | {note} |")
        lines.append("")

    if conflicts:
        lines.extend(["## 🚨 包名冲突", ""])
        for pkg, repos in conflicts.items():
            lines.append(f"- `{pkg}`: {', '.join(f'`{r}`' for r in repos)}")
        lines.append("")

    if alerts:
        lines.extend(["## ⚠️ 待处理异常", ""])
        for item in alerts:
            lines.append(f"- {item}")
        lines.append("")

    lines.extend(
        [
            "## 📦 应用适配总览",
            "",
            f"| {_min_width_header('包名', 62)} | {_min_width_header('仓库', 44)} | {_min_width_header('本地 / 商店', 22)} | {_nowrap('状态')} | {_min_width_header('审核', 28)} | {_nowrap('备注')} |",
            "| :--- | :--- | :--- | :---: | :--- | :--- |",
        ]
    )
    for e in entries:
        repo = e["repo"]
        repo_link = f"[`{repo}`](https://github.com/{org}/{repo})"
        pkg = e["package_id"]
        pkg_cell = f"[`{pkg}`](https://lazycat.cloud/appstore/detail/{pkg})" if pkg else "-"
        local_v = e["local_version"] or "-"
        store_v = e["store_version"] or "-"
        version_cell = f"`{local_v}`\u00a0/\u00a0`{store_v}`"
        if e["review_status"]:
            if e["review_id"]:
                review = f"`{e['review_status']} #{e['review_id']}`"
            else:
                review = f"`{e['review_status']}`"
        elif e["lock_status"] and e["lock_status"] != "submitted":
            review = f"`{e['lock_status']}`"
        else:
            review = "-"
        if e.get("policy") == "manual_submit":
            note = _nowrap("人工维护")
        elif e["drift"]:
            note = ", ".join(e["drift"])
        else:
            note = "ok"
        lines.append(
            f"| {pkg_cell} | {repo_link} | {version_cell} | {_sync_badge(e)} | {review} | {note} |"
        )
    lines.append("")

    manual_notes: dict[str, str] = policy.get("manual_submit") or {}
    if manual_notes:
        lines.extend(
            [
                "## 🔒 不开启自动提交的仓库",
                "",
                "以下仓库按约定关闭自动提交审核，巡检脚本不会将其标记为工作流漂移或异常：",
                "",
            ]
        )
        for repo, reason in manual_notes.items():
            lines.append(f"- [`{repo}`](https://github.com/{org}/{repo})：{reason}")
        lines.append("")

    lines.extend(
        [
            "---",
            "",
            f"数据快照：[`releases.json`](https://github.com/{org}/.github/blob/main/releases.json) · 组织规范：[`AGENTS.md`](https://github.com/{org}/.github/blob/main/AGENTS.md)",
            "",
        ]
    )
    return "\n".join(lines)


def build_report(entries: list[dict[str, Any]], policy: dict[str, Any] | None = None) -> dict[str, Any]:
    effective_policy = policy or {"org": DEFAULT_ORG, "shared": [], "testing": [], "manual_submit": {}}
    generated_at = dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds")
    conflicts = detect_conflicts(entries)
    alerts = collect_alerts(entries, conflicts)
    return {
        "generated_at": generated_at,
        "org": effective_policy.get("org") or DEFAULT_ORG,
        "total": len(entries),
        "shared": effective_policy.get("shared") or [],
        "testing": effective_policy.get("testing") or [],
        "manual_submit": effective_policy.get("manual_submit") or {},
        "conflicts": conflicts,
        "alerts": alerts,
        "adapters": entries,
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Generate LazyCat adapter org dashboard and releases.json")
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--local-dir", type=Path, help="Local directory containing *-adapter repos")
    source.add_argument("--org", help="GitHub organization name")
    parser.add_argument("--only-org", help="When using --local-dir, include only repos whose origin belongs to this GitHub org")
    parser.add_argument("--policy-file", type=Path, help="Optional JSON policy file defining shared/testing/manual_submit repos")
    parser.add_argument("--store-url", default=DEFAULT_STORE_URL, help="Official store metarepo base URL")
    parser.add_argument("--no-store-fetch", action="store_true", help="Skip live App Store version queries")
    parser.add_argument("--markdown-out", type=Path, help="Write Markdown table to this path")
    parser.add_argument("--json-out", type=Path, help="Write releases.json to this path")
    parser.add_argument("--alerts-out", type=Path, help="Write alert issue Markdown body (empty when no alerts)")
    args = parser.parse_args(argv)

    policy = load_policy(args.policy_file)
    if args.org:
        policy["org"] = args.org
    elif args.only_org:
        policy["org"] = args.only_org

    store_url = None if args.no_store_fetch else args.store_url
    if args.local_dir is not None:
        entries = scan_local_dir(args.local_dir, store_url, policy, only_org=args.only_org)
    else:
        token = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN")
        entries = scan_github_org(args.org, token, store_url, policy)

    report = build_report(entries, policy)
    markdown = render_markdown(entries, report["conflicts"], report["alerts"], policy, report["generated_at"])
    alerts_md = render_alerts_markdown(report["alerts"], report["generated_at"], report["org"])

    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    if args.markdown_out:
        args.markdown_out.parent.mkdir(parents=True, exist_ok=True)
        args.markdown_out.write_text(markdown, encoding="utf-8")
    if args.alerts_out:
        args.alerts_out.parent.mkdir(parents=True, exist_ok=True)
        args.alerts_out.write_text(alerts_md, encoding="utf-8")
    if not args.markdown_out and not args.json_out and not args.alerts_out:
        sys.stdout.write(markdown)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
