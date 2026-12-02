<h1 align="center">
  Tokgon
</h1>

<p align="center">
  <strong>将决策模型（<a href="https://developers.cloudflare.com/workers-ai/concepts/decision-models/">Cloudflare Clef</a> 与 <a href="https://typesafe.ai">TypeSafe Jev</a>）落地到日常 AI Agent 工作流</strong>
</p>

<p align="center">
  <a href="README.md">🇻🇳 Tiếng Việt</a> · <a href="README.en.md">🇬🇧 English</a> · <strong>🇨🇳 简体中文</strong> · <a href="https://truongqv12.github.io/tokgon/">🌐 官方网站与交互式图谱</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/license-MIT-0d9488?style=flat-square" alt="License: MIT" />
  <img src="https://img.shields.io/badge/Decision%20Models-Cloudflare%20Clef%20%2B%20TypeSafe%20Jev-f97316?style=flat-square" alt="Cloudflare Clef + TypeSafe Jev" />
  <img src="https://img.shields.io/badge/Go-CGO__ENABLED%3D0%20Static-2563eb?style=flat-square&logo=go&logoColor=white" alt="Static Go Binary" />
  <img src="https://img.shields.io/badge/OS-Linux%20%7C%20CentOS%20%7C%20macOS%20%7C%20Windows-4f46e5?style=flat-square" alt="Supported OS" />
  <img src="https://img.shields.io/badge/Idle%20RAM-0%20MB%20(Zero%20Daemon)-16a34a?style=flat-square" alt="0 MB Idle RAM" />
</p>

<p align="center">
  <strong>Tokgon</strong> 是一款单文件纯静态编译的开源工具，用于将 <strong>Cloudflare Clef</strong> 与 <strong>TypeSafe Jev</strong> 这类快速结构化决策模型（System-1）直接接入 Claude Code、Google Antigravity、OpenAI Codex CLI、Cursor 与 OpenCode。通过让 Clef 与 Jev 先行完成长日志筛选、相关文件重排与概率评估（<code>noul</code> / <code>choice</code> / <code>score</code>），主大模型只需处理高价值内容，从而自然实现 <strong>削减 62%–91% 冗余输入 Token 并保持 ~92.4% Prompt Cache 命中率</strong>。
</p>

<p align="center">
  <img src="docs/assets/terminal-demo.gif" alt="Tokgon 实机健康检查、前后对比测试与 30 天工作流审计" width="980" />
</p>

---

## 为什么值得引入 Clef 与 Jev —— 以及如何正确调用

通用大语言模型擅长深度推理与内容生成，但如果让它直接阅读数千行重复日志或盲目打开几十个文件，既耗时又容易冲刷上下文缓存。

**Cloudflare Clef** 与 **TypeSafe Jev** 专为结构化判断设计：毫秒级响应（`~40–200ms`）、零生成废话（`0` 输出 Token），直接返回经过校准的 `noul`（0..1 是/否概率）、`choice`（多选分布）与 `score`（量表评分）。但实际使用中常见两大痛点：

1. **缺少与本地 AI Agent 的连接层**：官方文档主要面向业务后端接口开发，尚未直接接入日常 Agent 工具链。
2. **直接裸调 API 容易踩坑影响准确率**：例如在一个问题里混用“或/且”导致概率分散、批量提问时忽略了**模型无法看到问题键名（Question ID）**而未写明数据路径、传入杂乱纯文本而非结构化 JSON `state`，或误把 `confidence` 当作判断阈值。

### Tokgon 的处理方式

- **自动结构化封装与原子提问**：自动脱敏敏感凭据（`.env`、`Bearer`、`sk-*`、`apikey_*`），组装 `< 12 KB` 的结构化 `StateObj`，拆分为独立原子 `noul` 问题并在指令中标明字段路径。
- **确定性逻辑先行**：ANSI 清理、重复行折叠、修改文件计数等精确规则直接在本地 Go 中 `< 2ms` 完成，仅将语义判断交由 Clef / Jev。
- **四层多账号轮询**：本地 SQLite `SHA-256` 缓存（`0ms`）→ 优先轮询多个免费 **Cloudflare Clef** 账号（每日 `N × 9,000 Neurons = $0`）→ 免费额度耗尽时平滑切换至 **TypeSafe Jev** → 断网环境下回退本地规则。

<p align="center">
  <img src="docs/assets/workflow-animated.en.svg" alt="Tokgon 工作机制与四层 Clef/Jev 轮询池" width="980" />
</p>

---

## Clef / Jev 路由配额看板与统计图导出（`tokgon dashboard`）

运行 `tokgon dashboard`（关闭后后台占用 `0 MB`）即可实时查看四级路由流量分布（`SQLite 0ms 缓存` · `Cloudflare Clef 免费池` · `TypeSafe Jev` · `本地兜底`）、各账号每日 Neuron 额度与 `00:00 UTC` 重置倒计时、实时请求明细日志，并支持自动隐藏私有目录名称导出 `1600×900` 高清统计卡片：

<p align="center">
  <img src="docs/assets/dashboard-router-view.png" alt="Tokgon Clef 与 Jev 路由配额及实时请求日志看板" width="980" />
</p>

<p align="center">
  <img src="docs/assets/dashboard-flex-card.png" alt="Tokgon Dashboard 导出的统计概览图" width="960" />
</p>

---

## 安装与配置

```sh
# Linux、CentOS 7/8/9、Ubuntu、Alpine 与 macOS
curl -fsSL https://raw.githubusercontent.com/truongqv12/tokgon/main/install.sh | sh
```

```powershell
# Windows PowerShell
irm https://raw.githubusercontent.com/truongqv12/tokgon/main/install.ps1 | iex
```

```bash
# 可选安装配套 Skill（兼容 Cursor / OpenCode / Claude 插件市场）
npx skills add truongqv12/tokgon --skill tokgon

# 配置免费 Cloudflare Clef 与 TypeSafe Jev 密钥池
tokgon auth wizard
tokgon doctor
```

基于 [MIT License](LICENSE) 协议开源发布。
