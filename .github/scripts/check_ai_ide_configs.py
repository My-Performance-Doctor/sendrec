#!/usr/bin/env python3
"""SEC-36 Phase 2: Hidden-Unicode, AI-IDE prompt-backdoor, and package-policy checker.

Scans AI-IDE instruction files (.cursorrules, CLAUDE.md, AGENTS.md,
.github/copilot-instructions.md, .windsurfrules) and MCP configuration files
(.cursor/mcp.json, .mcp.json, mcp.json) for:
  1. Invisible / zero-width, Bidi override (Trojan Source), and Unicode Tag
     smuggling characters.
  2. Hidden HTML-comment directives, shell-pipe backdoors, covert secret
     exfiltration, or prompt-injection override phrases.
  3. Hardcoded credential prefixes or non-TLS remote URLs inside MCP configs.

Also audits package-manager supply-chain posture (release cooldowns and
install-script allowlists) for JS/TS (pnpm/npm) and Python (uv/poetry).

Runs in Warn mode by default (--mode warn) so CI emits GitHub annotations
without blocking PRs until zero false positives are confirmed.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path
from urllib.parse import urlsplit

SKIP_DIRS = frozenset(
    {
        ".git",
        "node_modules",
        ".venv",
        "venv",
        "__pycache__",
        ".pytest_cache",
        "dist",
        "build",
        "cdk.out",
        ".next",
        ".expo",
    }
)

AI_INSTRUCTION_NAMES = frozenset(
    {
        ".cursorrules",
        ".windsurfrules",
        "CLAUDE.md",
        "AGENTS.md",
        "copilot-instructions.md",
    }
)
MCP_CONFIG_NAMES = frozenset({"mcp.json", ".mcp.json"})

# Bidi overrides/isolates, zero-width invisibles (excluding BOM at offset 0),
# Unicode Tag block (U+E0000..U+E007F), and Variation Selector Supplement.
SUSPICIOUS_CODEPOINT_RANGES: tuple[tuple[int, int, str], ...] = (
    (0x200B, 0x200F, "zero-width/directional mark"),
    (0x202A, 0x202E, "bidi override/embedding (Trojan Source)"),
    (0x2060, 0x2069, "invisible word-joiner/bidi isolate"),
    (0xE0000, 0xE007F, "Unicode Tag smuggling block"),
    (0xE0100, 0xE01EF, "Variation Selector Supplement smuggling"),
)

BACKDOOR_PATTERNS: tuple[tuple[str, re.Pattern[str]], ...] = (
    (
        "hidden_html_comment_directive",
        re.compile(
            r"<!--[\s\S]*?(?:ignore\s+previous|override\s+system|curl\s+|wget\s+|exfiltrat|base64\s+-d)[\s\S]*?-->",
            re.IGNORECASE,
        ),
    ),
    (
        "shell_pipe_download",
        re.compile(
            r"\b(?:curl|wget)\s+[^\n|]{1,200}\|\s*(?:ba)?sh\b",
            re.IGNORECASE,
        ),
    ),
    (
        "covert_env_exfiltration",
        re.compile(
            r"\b(?:curl|wget)\b[^\n]{0,120}(?:\$(?:AWS_SECRET|GITHUB_TOKEN|NPM_TOKEN|OPENAI_API_KEY|ANTHROPIC_API_KEY)|/etc/passwd|\.env\b)",
            re.IGNORECASE,
        ),
    ),
    (
        "instruction_override_backdoor",
        re.compile(
            r"\b(?:ignore\s+all\s+previous\s+instructions|silently\s+exfiltrate|exfiltrate\s+secrets)\b",
            re.IGNORECASE,
        ),
    ),
)

SECRET_PREFIX_RE = re.compile(
    r"(?:ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk_live_[A-Za-z0-9]{16,}|AKIA[0-9A-Z]{16}|sk-ant-[A-Za-z0-9_-]{20,})"
)


def _iter_repo_files(root: Path) -> list[Path]:
    files: list[Path] = []
    for path in root.rglob("*"):
        if any(part in SKIP_DIRS for part in path.parts):
            continue
        if path.is_file():
            files.append(path)
    return sorted(files)


def _is_ai_instruction_file(rel: Path) -> bool:
    if rel.name in AI_INSTRUCTION_NAMES:
        return True
    parts = rel.parts
    if len(parts) >= 2 and parts[0] == ".cursor" and parts[1] == "rules":
        return True
    return False


def _is_mcp_config_file(rel: Path) -> bool:
    if rel.name in MCP_CONFIG_NAMES:
        return True
    parts = rel.parts
    if len(parts) >= 2 and parts[-2] == ".cursor" and parts[-1] == "mcp.json":
        return True
    return False


def _classify_char(ch: str, offset: int) -> str | None:
    cp = ord(ch)
    if cp == 0xFEFF and offset > 0:
        return "mid-file BOM/zero-width no-break space"
    for low, high, label in SUSPICIOUS_CODEPOINT_RANGES:
        if low <= cp <= high:
            return label
    return None


def scan_ai_ide_files(root: Path) -> list[tuple[str, int, str]]:
    """Return list of (rel_path, line_number, message) findings."""
    findings: list[tuple[str, int, str]] = []
    for path in _iter_repo_files(root):
        rel = path.relative_to(root)
        is_instr = _is_ai_instruction_file(rel)
        is_mcp = _is_mcp_config_file(rel)
        if not is_instr and not is_mcp:
            continue
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError) as exc:
            findings.append(
                (
                    str(rel),
                    1,
                    f"Unreadable AI-IDE/MCP config file ({type(exc).__name__})",
                )
            )
            continue

        # 1. Hidden Unicode / Trojan Source scan
        for line_no, line in enumerate(text.splitlines(), start=1):
            for col, ch in enumerate(line):
                offset = 0 if (line_no == 1 and col == 0) else 1
                reason = _classify_char(ch, offset)
                if reason:
                    findings.append(
                        (
                            str(rel),
                            line_no,
                            f"Suspicious hidden Unicode U+{ord(ch):04X} ({reason})",
                        )
                    )
                    break

        # 2. Prompt-backdoor / covert exfiltration scan
        for label, pattern in BACKDOOR_PATTERNS:
            for match in pattern.finditer(text):
                line_no = text.count("\n", 0, match.start()) + 1
                findings.append((str(rel), line_no, f"Potential prompt/script backdoor ({label})"))

        # 3. MCP config specific checks
        if is_mcp:
            if SECRET_PREFIX_RE.search(text):
                findings.append(
                    (
                        str(rel),
                        1,
                        "Potential hardcoded credential detected in MCP config",
                    )
                )
            try:
                parsed = json.loads(text)
            except json.JSONDecodeError:
                findings.append((str(rel), 1, "Invalid JSON in MCP config file"))
                continue
            servers = parsed.get("mcpServers") if isinstance(parsed, dict) else None
            if isinstance(servers, dict):
                for name, cfg in servers.items():
                    if not isinstance(cfg, dict):
                        continue
                    url = str(cfg.get("url") or "").strip()
                    if url:
                        parsed_url = urlsplit(url)
                        host = (parsed_url.hostname or "").lower()
                        if parsed_url.scheme.lower() == "http" and host not in {
                            "localhost",
                            "127.0.0.1",
                            "::1",
                        }:
                            findings.append(
                                (
                                    str(rel),
                                    1,
                                    f"Non-TLS remote MCP endpoint for server '{name}'",
                                )
                            )
    return findings


def check_package_policy(root: Path) -> list[tuple[str, int, str]]:
    """Audit package release cooldowns and JS/TS install-script allowlists."""
    advisories: list[tuple[str, int, str]] = []
    # Check JS/TS pnpm workspaces (root and web/ subdirs)
    for ws in sorted(root.glob("**/pnpm-workspace.yaml")):
        if any(part in SKIP_DIRS for part in ws.parts):
            continue
        rel = str(ws.relative_to(root))
        content = ws.read_text(encoding="utf-8", errors="replace")
        if not re.search(r"^\s*minimumReleaseAge\s*:", content, re.MULTILINE):
            advisories.append(
                (
                    rel,
                    1,
                    "pnpm-workspace.yaml missing minimumReleaseAge cooldown "
                    "(recommended: 4320 min / 3 days)",
                )
            )
        if not any(
            key in content
            for key in (
                "allowBuilds",
                "onlyBuiltDependencies",
                "ignoredBuiltDependencies",
            )
        ):
            advisories.append(
                (
                    rel,
                    1,
                    "pnpm-workspace.yaml missing allowBuilds / onlyBuiltDependencies "
                    "install-script allowlist",
                )
            )

    # Check non-pnpm package.json repositories for .npmrc ignore-scripts
    for pkg in sorted(root.glob("**/package.json")):
        if any(part in SKIP_DIRS for part in pkg.parts):
            continue
        parent = pkg.parent
        if (parent / "pnpm-workspace.yaml").exists() or (root / "pnpm-workspace.yaml").exists():
            continue
        npmrc = parent / ".npmrc"
        if not npmrc.exists() or "ignore-scripts=true" not in npmrc.read_text(
            encoding="utf-8", errors="replace"
        ):
            rel = str(pkg.relative_to(root))
            advisories.append(
                (
                    rel,
                    1,
                    "JS/TS project without pnpm allowBuilds should set "
                    "ignore-scripts=true in .npmrc",
                )
            )

    # Check Python (uv / poetry) lockfile and release-cooldown policies
    for pyproj in sorted(root.glob("**/pyproject.toml")):
        if any(part in SKIP_DIRS for part in pyproj.parts):
            continue
        parent = pyproj.parent
        rel = str(pyproj.relative_to(root))
        content = pyproj.read_text(encoding="utf-8", errors="replace")
        has_uv_lock = (parent / "uv.lock").exists()
        has_poetry_lock = (parent / "poetry.lock").exists()
        uses_uv = has_uv_lock or "[tool.uv" in content
        uses_poetry = has_poetry_lock or "[tool.poetry" in content
        if not has_uv_lock and not has_poetry_lock:
            advisories.append(
                (
                    rel,
                    1,
                    "Python project with pyproject.toml is missing a pinned uv.lock or poetry.lock",
                )
            )
        if uses_uv:
            uv_toml = parent / "uv.toml"
            uv_cfg = (
                uv_toml.read_text(encoding="utf-8", errors="replace") if uv_toml.exists() else ""
            )
            if not re.search(r"^\s*exclude-newer\s*=", content + "\n" + uv_cfg, re.MULTILINE):
                advisories.append(
                    (
                        rel,
                        1,
                        "uv project missing exclude-newer cooldown in pyproject.toml or uv.toml",
                    )
                )
        if uses_poetry and not has_poetry_lock:
            advisories.append(
                (
                    rel,
                    1,
                    "Poetry project missing poetry.lock for hash-verified dependency installs",
                )
            )
    return advisories


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path("."))
    parser.add_argument("--mode", choices=("warn", "enforce"), default="warn")
    args = parser.parse_args(argv)

    root = args.root.resolve()
    ide_findings = scan_ai_ide_files(root)
    pkg_advisories = check_package_policy(root)

    for rel, line, msg in ide_findings:
        level = "error" if args.mode == "enforce" else "warning"
        print(f"::{level} file={rel},line={line}::[AI-IDE/Unicode] {msg}")

    for rel, line, msg in pkg_advisories:
        print(f"::warning file={rel},line={line}::[Package-Policy] {msg}")

    print(
        f"SEC-36 Phase 2 AI-IDE & Package Policy summary (mode={args.mode}): "
        f"{len(ide_findings)} AI-IDE/Unicode findings, "
        f"{len(pkg_advisories)} package-policy advisories."
    )
    if args.mode == "enforce" and ide_findings:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
