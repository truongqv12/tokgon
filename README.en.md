<h1 align="center">
  Tokgon
</h1>

<p align="center">
  <strong>Practical <a href="https://developers.cloudflare.com/workers-ai/concepts/decision-models/">Cloudflare Clef</a> &amp; <a href="https://typesafe.ai">TypeSafe Jev</a> Decision Harness for Daily AI Agent Workflows</strong>
</p>

<p align="center">
  <a href="README.md">🇻🇳 Tiếng Việt</a> · <strong>🇬🇧 English</strong> · <a href="README.zh-CN.md">🇨🇳 简体中文</a> · <a href="https://truongqv12.github.io/tokgon/">🌐 Live Website &amp; Interactive Maps</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/license-MIT-0d9488?style=flat-square" alt="License: MIT" />
  <img src="https://img.shields.io/badge/Decision%20Models-Cloudflare%20Clef%20%2B%20TypeSafe%20Jev-f97316?style=flat-square" alt="Cloudflare Clef + TypeSafe Jev" />
  <img src="https://img.shields.io/badge/Go-CGO__ENABLED%3D0%20Static-2563eb?style=flat-square&logo=go&logoColor=white" alt="Static Go Binary" />
  <img src="https://img.shields.io/badge/OS-Linux%20%7C%20CentOS%20%7C%20macOS%20%7C%20Windows-4f46e5?style=flat-square" alt="Supported OS" />
  <img src="https://img.shields.io/badge/Idle%20RAM-0%20MB%20(Zero%20Daemon)-16a34a?style=flat-square" alt="0 MB Idle RAM" />
</p>

<p align="center">
  <strong>Tokgon</strong> is a single-binary open-source harness that connects <strong>System-1 Decision Models</strong> (<strong>Cloudflare Clef</strong> &amp; <strong>TypeSafe Jev</strong>) directly to daily AI agents — Claude Code, Google Antigravity, OpenAI Codex CLI, Cursor, and OpenCode. By delegating structured sifting, file ranking, and probability checks (<code>noul</code>, <code>choice</code>, <code>score</code>) to Clef and Jev before noisy data hits your main LLM, <strong>62%–91% noise reduction and ~92.4% Prompt Cache preservation</strong> happen naturally without ever blocking shell commands.
</p>

<p align="center">
  <img src="docs/assets/terminal-demo.gif" alt="Tokgon live Clef/Jev pool check, empirical Before-vs-After benchmark, and 30-day workflow audit" width="980" />
</p>

---

## Why Clef &amp; Jev Matter — And How Tokgon Applies Them Properly

Frontier LLMs excel at multi-step reasoning and generation, yet struggle with cost and context pollution when forced to scan thousands of repetitive log lines or open dozens of unrelated files.

**Cloudflare Clef** and **TypeSafe Jev** solve a different problem: fast (`~40–200ms`), zero-output-token (`0` generated prose) calibrated judgments across `noul` (0..1 yes/no probability), `choice` (option probabilities), and `score` (ordered rubrics). In practice, however, most developers haven't wired them into daily agent workflows because:

1. **Vendor docs focus on product backends**, leaving a gap between raw REST APIs and local coding/research agents.
2. **Naive API calls degrade decision accuracy**:
   - Joining conditions with `"or"` / `"and"` splits probability mass instead of measuring atomic statements.
   - Sending batched questions without explicit field paths fails because **question IDs are not visible to the model**.
   - Passing flat text instead of structured JSON `state`, or gating on distribution `confidence` instead of `noul` probability bands (`< 0.30` / `>= 0.72`).

### What Tokgon Handles Under the Hood

- **Structured State &amp; Atomic Questions**: Automatically scrubs secrets (`.env`, `Bearer`, `sk-*`, `apikey_*`), builds structured JSON `StateObj` (`< 12 KB`), splits checks into atomic `noul` questions, and embeds explicit field paths inside each question.
- **Deterministic Rules First**: Exact checks (ANSI stripping, duplicate line folding, file-edit counts) run in Go in `< 2ms`; Clef and Jev evaluate only semantic ambiguity.
- **4-Tier Multi-Account Rotation**: Checks SQLite `SHA-256` cache (`0ms`) → rotates across free **Cloudflare Clef** accounts (`N × 9,000 Neurons/day = $0`) → fails over to **TypeSafe Jev** when free caps hit `429` → falls back to local Go rules offline.

<p align="center">
  <img src="docs/assets/workflow-animated.en.svg" alt="Tokgon Visual Context Funnel and 4-Tier Clef/Jev Rotation Pool" width="980" />
</p>

### 4-Lane End-to-End Execution Flow

<p align="center">
  <img src="docs/assets/workflow-diagram.svg" alt="Tokgon 4-Lane End-to-End Working Workflow" width="980" />
</p>

---

## Clef / Jev Router Dashboard &amp; Shareable Summary Card (`tokgon dashboard`)

Run `tokgon dashboard` (`0 MB` background daemon when closed) to monitor your 4-tier decision router in real time (`SQLite Cache 0ms` · `Cloudflare Clef Free` · `TypeSafe Jev` · `Local Go <2ms`), track per-account daily Neuron quotas and `00:00 UTC` reset timers, inspect live request logs, and export a privacy-safe `1600×900` PNG summary card:

<p align="center">
  <img src="docs/assets/dashboard-router-view.png" alt="Tokgon 4-Tier Clef and Jev Router Quota and Live Request Log Dashboard" width="980" />
</p>

<p align="center">
  <img src="docs/assets/dashboard-flex-card.png" alt="Summary Card exported from Tokgon Dashboard" width="960" />
</p>

---

## Install &amp; Configure `Clef` + `Jev`

```sh
# Linux, CentOS 7/8/9, RHEL, Ubuntu, Alpine & macOS
curl -fsSL https://raw.githubusercontent.com/truongqv12/tokgon/main/install.sh | sh
```

```powershell
# Windows PowerShell
irm https://raw.githubusercontent.com/truongqv12/tokgon/main/install.ps1 | iex
```

```bash
# Optional companion skill for Cursor, OpenCode, or Claude Marketplace
npx skills add truongqv12/tokgon --skill tokgon

# Configure Cloudflare Clef Free ($0) + TypeSafe Jev backup pool
tokgon auth wizard
tokgon doctor
```

---

## Empirical Results Across `1,195` Real Sessions

| Measurement | Recorded Result | Notes |
| :--- | :--- | :--- |
| **System-1 Replay (`tokgon bench replay`)** | **`100.0%` agreement** with `jev-latest` (`P50 = 207ms`) | Runs offline on `.jsonl` history, `0` main LLM quota used |
| **Large Log Filtering (`tokgon bench savings`)** | **`-62.7%` to `-91.2%` net token reduction** (incl. `220` MCP overhead) | **`100.0%`** root-cause Panic / FAIL / Error recall |
| **Prompt Cache Utilization** | **`92.4%` cache hit rate** | Keeps primary reasoning model warm throughout sessions |
| **30-Day Waste Audit (`tokgon audit`)** | **`82.69M` recoverable tokens** identified | `68.49M` log bloat + `14.19M` duplicate file reads |

---

## Roadmap Beyond Software Development

- **v1.0 (Current)** — Structured Clef/Jev MCP tools (`decide`, `filter_log`, `rank_context`), 4-tier rotation, session audit, and shareable summary cards.
- **v1.2 — Long-Document &amp; Research Triage**: Section-level `noul` relevance scoring across reports, contracts, and PDF/Markdown collections before synthesis.
- **v1.4 — Operations &amp; Tabular Data Filtering**: High-volume CSV/JSON sifting and `$0` Clef-backed ticket/conversation classification.
- **v2.0 — Editorial Verification &amp; Multi-Agent Budgets**: Automated citation checks, rubric scoring, and real-time token budget controls across agent teams.

Released under the [MIT License](LICENSE).
