---
name: tokgon
description: >-
  System-1 Token Diet, Multi-Account Clef/Jev Pool Router, and AI Agent Workflow Auditor
  for Claude Code, Google Antigravity, OpenAI Codex CLI, Cursor, and OpenCode.
  Use when filtering large logs/documents, ranking relevant workspace files, running fast
  typed System-1 decisions (noul/choice/score), auditing token waste & Prompt Cache
  efficiency, or managing free-first Cloudflare Clef + TypeSafe Jev rotation pools.
license: MIT
metadata:
  author: truongqv12
  version: "1.0.6"
---

# Tokgon — System-1 Token Diet & Agent Workflow Auditor

`tokgon` pairs **System-1 Decision Models** ([Cloudflare Clef](https://developers.cloudflare.com/workers-ai/concepts/decision-models/) & [TypeSafe Jev](https://typesafe.ai)) with deterministic local analysis to eliminate wasted context tokens, preserve your ~92% Prompt Cache, rotate free-tier accounts at `$0/month`, and empirically audit how AI agents work across software engineering, deep research, content, and operations.

## Install Binary (If `tokgon` Is Not Yet Installed)

```bash
# Linux, CentOS 7/8/9, RHEL, Ubuntu, Alpine & macOS
curl -fsSL https://raw.githubusercontent.com/truongqv12/tokgon/main/install.sh | sh

# Windows PowerShell
irm https://raw.githubusercontent.com/truongqv12/tokgon/main/install.ps1 | iex
```

## When to Call Tokgon (Direct CLI or MCP)

1. **Noisy Outputs / Long Logs (`> 200` lines)** → Pipe or filter via CLI `<cmd> 2>&1 | tokgon filter-log --query "<error>"` / `tokgon filter-log --file <path> --query "<error>"`, or call MCP `tokgon_filter_log`. Saves `62%–91%` uncached tokens while keeping `100%` of root-cause error lines.
2. **Unfamiliar Multi-Module Repo or Document Tree** → Run `tokgon rank-context --repo <dir> --query "<task>"` or call MCP `tokgon_rank_context` before opening dozens of files.
3. **Fast Calibrated Judgments (`0` output tokens)** → Call MCP `tokgon_decide` (`state`, `question`, optional `options`) to get calibrated System-1 `noul` probabilities (`0..1`) or `choice` classifications via the free-first Clef/Jev pool.

## Core CLI Commands

```bash
tokgon doctor                       # 4-layer health check + live RTT ping across Clef/Jev pool
tokgon stats --days 30              # Token, Prompt Cache %, duplicate read & rework breakdown
tokgon audit --days 30              # 0-100 efficiency score, ROI & System-1 bottleneck diagnosis
tokgon bench                        # Empirical Before-vs-After token savings & recall benchmark
tokgon dashboard                    # Open local dark-mode analytics & benchmark Web UI
tokgon auth wizard                  # Add Cloudflare Clef Free ($0) & TypeSafe Jev keys
tokgon auth list                    # Inspect pool ledger, daily Neurons & cooldown status
tokgon mode [shadow|active|off]     # Control end-of-turn Stop Audit (never touches PreToolUse)
tokgon update                       # Atomic SHA-256 verified self-update from GitHub Releases
```
