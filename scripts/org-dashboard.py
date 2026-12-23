#!/usr/bin/env python3
"""Aggregate status across LazyCat *-adapter repositories into Markdown and releases.json.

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
import sys
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

DEFAULT_STORE_URL = "https://dl.lazycatmicroserver.com/appstore/metarepo/v3/applications"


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
    is_standard_v1 = uses_ref == "lazycat-adapter/lazycat-action/.github/workflows/lazycat.yml@v1"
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


def _fetch_store_version(store_url: str, package_id: str, timeout: float = 10.0) -> str:
    if not package_id:
        return ""
    url = f"{store_url.rstrip('/')}/{package_id}"
    req = urllib.request.Request(url, headers={"User-Agent": "lazycat-action-org-dashboard/1.0"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            if resp.status != 200:
                return ""
            data = json.loads(resp.read().decode("utf-8", errors="replace"))
    except (urllib.error.URLError, TimeoutError, json.JSONDecodeError, ValueError):
        return ""
    version = data.get("version")
    if isinstance(version, dict):
        return str(version.get("name", "")).strip()
    return ""


def _read_local_repo(repo_dir: Path, store_url: str | None) -> dict[str, Any]:
    pkg_text = (repo_dir / "package.yml").read_text(encoding="utf-8", errors="replace") if (repo_dir / "package.yml").is_file() else ""
    cfg_text = (repo_dir / "lazycat-action.yml").read_text(encoding="utf-8", errors="replace") if (repo_dir / "lazycat-action.yml").is_file() else ""
    lock_text = (repo_dir / ".lazycat-action.lock.yml").read_text(encoding="utf-8", errors="replace") if (repo_dir / ".lazycat-action.lock.yml").is_file() else ""
    wf_path = repo_dir / ".github" / "workflows" / "update.yml"
    wf_text = wf_path.read_text(encoding="utf-8", errors="replace") if wf_path.is_file() else ""

    lock = _parse_nested_lock(lock_text)
    package_id = _simple_yaml_scalar(pkg_text, "package") or lock["package_id"]
    local_version = _simple_yaml_scalar(pkg_text, "version") or lock["app_version"]
    official_enabled = _parse_official_enabled(cfg_text)
    wf = _parse_workflow_info(wf_text)
    store_version = _fetch_store_version(store_url, package_id) if (store_url and package_id) else ""

    drift: list[str] = []
    if wf["uses_ref"] and not wf["standard_v1"]:
        drift.append("non-v1-ref")
    if wf["uses_ref"] and not wf["has_force_rebuild"]:
        drift.append("no-force-rebuild")
    if wf["uses_ref"] and not wf["has_concurrency"]:
        drift.append("no-concurrency")

    return {
        "repo": repo_dir.name,
        "package_id": package_id,
        "local_version": local_version,
        "source_version": lock["source_version"],
        "store_version": store_version,
        "lock_status": lock["status"],
        "review_status": lock["review_status"],
        "review_id": lock["review_id"],
        "official_enabled": official_enabled,
        "workflow": wf,
        "drift": drift,
    }


def _github_get_json(url: str, token: str | None) -> Any:
    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "lazycat-action-org-dashboard/1.0",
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


def scan_github_org(org: str, token: str | None, store_url: str | None) -> list[dict[str, Any]]:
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
        lock_text = _github_read_file(org, name, ".lazycat-action.lock.yml", token)
        wf_text = _github_read_file(org, name, ".github/workflows/update.yml", token)
        lock = _parse_nested_lock(lock_text)
        package_id = _simple_yaml_scalar(pkg_text, "package") or lock["package_id"]
        local_version = _simple_yaml_scalar(pkg_text, "version") or lock["app_version"]
        wf = _parse_workflow_info(wf_text)
        store_version = _fetch_store_version(store_url, package_id) if (store_url and package_id) else ""
        drift: list[str] = []
        if wf["uses_ref"] and not wf["standard_v1"]:
            drift.append("non-v1-ref")
        if wf["uses_ref"] and not wf["has_force_rebuild"]:
            drift.append("no-force-rebuild")
        if wf["uses_ref"] and not wf["has_concurrency"]:
            drift.append("no-concurrency")
        entries.append(
            {
                "repo": name,
                "package_id": package_id,
                "local_version": local_version,
                "source_version": lock["source_version"],
                "store_version": store_version,
                "lock_status": lock["status"],
                "review_status": lock["review_status"],
                "review_id": lock["review_id"],
                "official_enabled": _parse_official_enabled(cfg_text),
                "workflow": wf,
                "drift": drift,
            }
        )
    return entries


def scan_local_dir(local_dir: Path, store_url: str | None) -> list[dict[str, Any]]:
    entries: list[dict[str, Any]] = []
    for child in sorted(local_dir.iterdir()):
        if not child.is_dir() or not child.name.endswith("-adapter"):
            continue
        entries.append(_read_local_repo(child, store_url))
    return entries


def detect_conflicts(entries: list[dict[str, Any]]) -> dict[str, list[str]]:
    by_pkg: dict[str, list[str]] = {}
    for entry in entries:
        pkg = entry.get("package_id", "")
        if not pkg:
            continue
        by_pkg.setdefault(pkg, []).append(entry["repo"])
    return {pkg: repos for pkg, repos in sorted(by_pkg.items()) if len(repos) > 1}


def render_markdown(entries: list[dict[str, Any]], conflicts: dict[str, list[str]], generated_at: str) -> str:
    lines = [
        "# LazyCat Adapter Org Dashboard",
        "",
        f"Generated at: `{generated_at}` | Total adapters: **{len(entries)}**",
        "",
    ]
    if conflicts:
        lines.append("## Package ID Conflicts")
        lines.append("")
        for pkg, repos in conflicts.items():
            lines.append(f"- `{pkg}`: {', '.join(f'`{r}`' for r in repos)}")
        lines.append("")
    lines.extend(
        [
            "| Repo | Package ID | Local | Store | Official | Review | Lock | Drift |",
            "| --- | --- | --- | --- | --- | --- | --- | --- |",
        ]
    )
    for e in entries:
        official = "on" if e["official_enabled"] is True else ("off" if e["official_enabled"] is False else "?")
        review = e["review_status"] or "-"
        if e["review_id"]:
            review = f"{review} (#{e['review_id']})"
        drift = ", ".join(e["drift"]) if e["drift"] else "ok"
        lines.append(
            f"| `{e['repo']}` | `{e['package_id'] or '-'}` | `{e['local_version'] or '-'}` | "
            f"`{e['store_version'] or '-'}` | {official} | {review} | {e['lock_status'] or '-'} | {drift} |"
        )
    lines.append("")
    return "\n".join(lines)


def build_report(entries: list[dict[str, Any]]) -> dict[str, Any]:
    generated_at = dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds")
    conflicts = detect_conflicts(entries)
    return {
        "generated_at": generated_at,
        "total": len(entries),
        "conflicts": conflicts,
        "adapters": entries,
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Generate LazyCat adapter org dashboard and releases.json")
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--local-dir", type=Path, help="Local directory containing *-adapter repos")
    source.add_argument("--org", help="GitHub organization name")
    parser.add_argument("--store-url", default=DEFAULT_STORE_URL, help="Official store metadata base URL")
    parser.add_argument("--no-store-fetch", action="store_true", help="Skip live App Store version queries")
    parser.add_argument("--markdown-out", type=Path, help="Write Markdown table to this path")
    parser.add_argument("--json-out", type=Path, help="Write releases.json to this path")
    args = parser.parse_args(argv)

    store_url = None if args.no_store_fetch else args.store_url
    if args.local_dir is not None:
        entries = scan_local_dir(args.local_dir, store_url)
    else:
        token = os.environ.get("GITHUB_TOKEN") or os.environ.get("GH_TOKEN")
        entries = scan_github_org(args.org, token, store_url)

    report = build_report(entries)
    markdown = render_markdown(entries, report["conflicts"], report["generated_at"])

    if args.json_out:
        args.json_out.parent.mkdir(parents=True, exist_ok=True)
        args.json_out.write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    if args.markdown_out:
        args.markdown_out.parent.mkdir(parents=True, exist_ok=True)
        args.markdown_out.write_text(markdown, encoding="utf-8")
    if not args.markdown_out and not args.json_out:
        sys.stdout.write(markdown)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
