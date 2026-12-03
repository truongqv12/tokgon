package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"tokgon/internal/config"
	"tokgon/internal/creds"
	"tokgon/internal/decision"
	"tokgon/internal/store"
	"tokgon/internal/updater"
)

type CheckItem struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok" | "warn" | "info" | "fail"
	Detail string `json:"detail"`
}

type SetupResult struct {
	InstalledBinary string      `json:"installed_binary"`
	OSPlatform      string      `json:"os_platform"`
	HeadlessSSH     bool        `json:"headless_ssh"`
	BackupsCreated  []string    `json:"backups_created"`
	Steps           []CheckItem `json:"steps"`
}

func SetupGlobal(currentExe string, installHooks bool) (SetupResult, error) {
	res := SetupResult{
		OSPlatform:  runtime.GOOS + "/" + runtime.GOARCH,
		HeadlessSSH: config.IsHeadlessOrSSH(),
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return res, err
	}

	// 1. Install binary into universal OS bin directory (~/.local/bin or /usr/local/bin on Linux/CentOS/macOS, %LOCALAPPDATA%\Tokgon\bin on Windows)
	binDir, err := config.DefaultInstallBinDir()
	if err != nil {
		return res, err
	}
	binName := "tokgon"
	if runtime.GOOS == "windows" {
		binName = "tokgon.exe"
	}
	targetExe := filepath.Join(binDir, binName)

	if !sameFilePath(currentExe, targetExe) {
		if binBytes, readErr := os.ReadFile(currentExe); readErr == nil {
			if repErr := updater.AtomicReplaceBinary(targetExe, binBytes); repErr == nil {
				res.Steps = append(res.Steps, CheckItem{Name: "Install Binary", Status: "ok", Detail: targetExe})
			} else {
				targetExe = currentExe
				res.Steps = append(res.Steps, CheckItem{Name: "Install Binary", Status: "warn", Detail: "Using current path (" + repErr.Error() + ")"})
			}
		}
	} else {
		res.Steps = append(res.Steps, CheckItem{Name: "Install Binary", Status: "ok", Detail: targetExe})
	}

	// Refresh ALL existing `tokgon` binaries across PATH & common user bin folders (e.g. ~/bin/tokgon.exe)
	// Note: Go's exec.LookPath on Windows checks "." first, which would miss ~/bin/tokgon.exe when run from build dir!
	if binBytes, readErr := os.ReadFile(currentExe); readErr == nil {
		seenDirs := map[string]bool{}
		candDirs := append(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator)),
			filepath.Join(home, "bin"),
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, "go", "bin"),
		)
		for _, dir := range candDirs {
			dir = strings.TrimSpace(dir)
			if dir == "" || dir == "." {
				continue
			}
			normDir := strings.ToLower(filepath.Clean(dir))
			if seenDirs[normDir] {
				continue
			}
			seenDirs[normDir] = true
			otherExe := filepath.Join(dir, binName)
			if sameFilePath(otherExe, targetExe) || sameFilePath(otherExe, currentExe) {
				continue
			}
			if fi, stErr := os.Stat(otherExe); stErr == nil && !fi.IsDir() {
				if updater.AtomicReplaceBinary(otherExe, binBytes) == nil {
					res.Steps = append(res.Steps, CheckItem{Name: "Synced PATH Binary", Status: "ok", Detail: otherExe})
				}
			}
		}
	}

	// Ensure target binDir is in user PATH across Windows, Linux, CentOS, and macOS
	if pathDetail, pathStatus := ensureBinInPath(binDir, home); pathDetail != "" {
		res.Steps = append(res.Steps, CheckItem{Name: "System PATH", Status: pathStatus, Detail: pathDetail})
	}

	res.InstalledBinary = targetExe
	slashExe := filepath.ToSlash(targetExe)

	cfg, _ := config.Load()
	_ = config.Save(cfg)

	agentsConfigured := 0

	// 2. Antigravity (auto-detected if ~/.gemini/config exists or `agy` is installed)
	agyConfigDir := filepath.Join(home, ".gemini", "config")
	_, agyCLI := exec.LookPath("agy")
	if info, err := os.Stat(agyConfigDir); (err == nil && info.IsDir()) || agyCLI == nil {
		_ = os.MkdirAll(agyConfigDir, 0o755)
		agentsConfigured++
		mcpPath := filepath.Join(agyConfigDir, "mcp_config.json")
		if bak, _ := backupIfExists(mcpPath, "agy_mcp_config.json"); bak != "" {
			res.BackupsCreated = append(res.BackupsCreated, bak)
		}
		if err := mergeMCPServer(mcpPath, slashExe, false); err != nil {
			res.Steps = append(res.Steps, CheckItem{Name: "Antigravity MCP", Status: "fail", Detail: err.Error()})
		} else {
			res.Steps = append(res.Steps, CheckItem{Name: "Antigravity MCP", Status: "ok", Detail: mcpPath})
		}

		rulesDir := filepath.Join(agyConfigDir, "rules")
		if os.MkdirAll(rulesDir, 0o755) == nil {
			_ = os.Remove(filepath.Join(rulesDir, "devgate-log-filter.md"))
			_ = os.Remove(filepath.Join(rulesDir, "tokgon-log-filter.md"))
			ruleFile := filepath.Join(rulesDir, "tokgon.md")
			_ = os.WriteFile(ruleFile, []byte(lightweightPolicyRule(true)), 0o644)
		}

		res.Steps = append(res.Steps, CheckItem{Name: "Antigravity Rule", Status: "ok", Detail: filepath.Join(rulesDir, "tokgon.md")})
		if installHooks {
			hooksPath := filepath.Join(agyConfigDir, "hooks.json")
			if bak, _ := backupIfExists(hooksPath, "agy_hooks.json"); bak != "" {
				res.BackupsCreated = append(res.BackupsCreated, bak)
			}
			if err := mergeAntigravityHook(hooksPath, slashExe); err != nil {
				res.Steps = append(res.Steps, CheckItem{Name: "Antigravity Audit Hook", Status: "fail", Detail: err.Error()})
			} else {
				res.Steps = append(res.Steps, CheckItem{Name: "Antigravity Audit Hook", Status: "ok", Detail: hooksPath + " (mode=" + cfg.Mode + ")"})
			}
		}
	}

	// 3. Claude Code (auto-detected if ~/.claude or ~/.claude.json exists or `claude` CLI is installed)
	claudeDir := filepath.Join(home, ".claude")
	claudeJsonPath := filepath.Join(home, ".claude.json")
	_, claudeCLI := exec.LookPath("claude")
	_, claudeDirErr := os.Stat(claudeDir)
	_, claudeJsonErr := os.Stat(claudeJsonPath)
	if claudeDirErr == nil || claudeJsonErr == nil || claudeCLI == nil {
		agentsConfigured++
		_ = os.MkdirAll(claudeDir, 0o755)
		if bak, _ := backupIfExists(claudeJsonPath, "claude.json"); bak != "" {
			res.BackupsCreated = append(res.BackupsCreated, bak)
		}
		if err := mergeMCPServer(claudeJsonPath, slashExe, true); err != nil {
			res.Steps = append(res.Steps, CheckItem{Name: "Claude Code MCP", Status: "fail", Detail: err.Error()})
		} else {
			res.Steps = append(res.Steps, CheckItem{Name: "Claude Code MCP", Status: "ok", Detail: claudeJsonPath})
		}

		claudeRulesDir := filepath.Join(claudeDir, "rules")
		if os.MkdirAll(claudeRulesDir, 0o755) == nil {
			claudeRulePath := filepath.Join(claudeRulesDir, "tokgon.md")
			_ = os.WriteFile(claudeRulePath, []byte(lightweightPolicyRule(false)), 0o644)
			res.Steps = append(res.Steps, CheckItem{Name: "Claude Rule", Status: "ok", Detail: claudeRulePath})
		}

		if installHooks {
			settingsPath := filepath.Join(claudeDir, "settings.json")
			if bak, _ := backupIfExists(settingsPath, "claude_settings.json"); bak != "" {
				res.BackupsCreated = append(res.BackupsCreated, bak)
			}
			if err := mergeClaudeStopHook(settingsPath, slashExe); err != nil {
				res.Steps = append(res.Steps, CheckItem{Name: "Claude Audit Hook", Status: "fail", Detail: err.Error()})
			} else {
				res.Steps = append(res.Steps, CheckItem{Name: "Claude Audit Hook", Status: "ok", Detail: settingsPath + " (mode=" + cfg.Mode + ")"})
			}
		}
	}

	// 4. OpenAI Codex CLI (auto-detected if ~/.codex exists or `codex` CLI is installed — common on Linux/CentOS servers!)
	codexDir := filepath.Join(home, ".codex")
	_, codexCLI := exec.LookPath("codex")
	if info, err := os.Stat(codexDir); (err == nil && info.IsDir()) || codexCLI == nil {
		agentsConfigured++
		_ = os.MkdirAll(codexDir, 0o755)
		tomlPath := filepath.Join(codexDir, "config.toml")
		if bak, _ := backupIfExists(tomlPath, "codex_config.toml"); bak != "" {
			res.BackupsCreated = append(res.BackupsCreated, bak)
		}
		if err := mergeCodexMCP(tomlPath, slashExe); err != nil {
			res.Steps = append(res.Steps, CheckItem{Name: "Codex CLI MCP", Status: "fail", Detail: err.Error()})
		} else {
			res.Steps = append(res.Steps, CheckItem{Name: "Codex CLI MCP", Status: "ok", Detail: tomlPath})
		}
	}

	// 5. Companion Skill installation for universal ~/.agents/skills, Claude, and Antigravity skill catalogs
	skillInstalled := installCompanionSkills(home)
	if len(skillInstalled) > 0 {
		res.Steps = append(res.Steps, CheckItem{
			Name:   "Companion Agent Skill",
			Status: "ok",
			Detail: strings.Join(skillInstalled, ", "),
		})
	}

	if agentsConfigured == 0 {
		res.Steps = append(res.Steps, CheckItem{
			Name:   "Agent Detection",
			Status: "info",
			Detail: "No Claude Code, Codex, or Antigravity config found yet; re-run `tokgon setup` after installing an agent.",
		})
	}
	return res, nil
}

func UninstallGlobal() ([]CheckItem, error) {
	var steps []CheckItem
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	agyConfigDir := filepath.Join(home, ".gemini", "config")
	if removeMapKeyInJSON(filepath.Join(agyConfigDir, "mcp_config.json"), "mcpServers", "tokgon") == nil {
		steps = append(steps, CheckItem{Name: "Antigravity MCP", Status: "ok", Detail: "Removed"})
	}
	if removeTopKeyInJSON(filepath.Join(agyConfigDir, "hooks.json"), "tokgon-acceptance") == nil {
		steps = append(steps, CheckItem{Name: "Antigravity Hook", Status: "ok", Detail: "Removed"})
	}
	_ = os.Remove(filepath.Join(agyConfigDir, "rules", "tokgon-log-filter.md"))
	_ = os.Remove(filepath.Join(agyConfigDir, "rules", "tokgon.md"))
	_ = os.RemoveAll(filepath.Join(agyConfigDir, "skills", "tokgon"))
	_ = os.RemoveAll(filepath.Join(home, ".agents", "skills", "tokgon"))

	if removeMapKeyInJSON(filepath.Join(home, ".claude.json"), "mcpServers", "tokgon") == nil {
		steps = append(steps, CheckItem{Name: "Claude Code MCP", Status: "ok", Detail: "Removed"})
	}
	if removeClaudeStopHook(filepath.Join(home, ".claude", "settings.json")) == nil {
		steps = append(steps, CheckItem{Name: "Claude Hook", Status: "ok", Detail: "Removed"})
	}
	_ = os.Remove(filepath.Join(home, ".claude", "rules", "tokgon.md"))
	_ = os.RemoveAll(filepath.Join(home, ".claude", "skills", "tokgon"))
	if removeCodexMCP(filepath.Join(home, ".codex", "config.toml")) == nil {
		steps = append(steps, CheckItem{Name: "Codex CLI MCP", Status: "ok", Detail: "Removed"})
	}
	return steps, nil
}

func Doctor(cfg config.Settings, st *store.Store) []CheckItem {
	var items []CheckItem
	home, _ := os.UserHomeDir()

	envNote := runtime.GOOS + "/" + runtime.GOARCH
	if config.IsHeadlessOrSSH() {
		envNote += " (Headless / SSH Server)"
	}
	items = append(items, CheckItem{
		Name:   "Platform & Runtime",
		Status: "ok",
		Detail: fmt.Sprintf("v%s on %s | repo=%s | mode=%s", config.Version, envNote, cfg.GitHubRepo, cfg.Mode),
	})

	for _, tool := range []string{"git", "rg", "claude", "codex", "agy"} {
		if p, err := exec.LookPath(tool); err == nil {
			items = append(items, CheckItem{Name: "Detected: " + tool, Status: "ok", Detail: p})
		} else if tool == "git" {
			items = append(items, CheckItem{Name: "Detected: " + tool, Status: "warn", Detail: "not found in PATH"})
		}
	}

	if fileContains(filepath.Join(home, ".gemini", "config", "mcp_config.json"), `"tokgon"`) {
		items = append(items, CheckItem{Name: "Antigravity Integration", Status: "ok", Detail: "MCP + Stop Audit registered"})
	}
	if fileContains(filepath.Join(home, ".claude.json"), `"tokgon"`) {
		items = append(items, CheckItem{Name: "Claude Code Integration", Status: "ok", Detail: "MCP + Stop Audit registered"})
	}
	if fileContains(filepath.Join(home, ".codex", "config.toml"), `[mcp_servers.tokgon]`) {
		items = append(items, CheckItem{Name: "Codex CLI Integration", Status: "ok", Detail: "MCP registered in config.toml"})
	}

	if st != nil {
		ov, err := st.GetOverview(0, "", "")
		if err == nil {
			items = append(items, CheckItem{
				Name:   "SQLite Telemetry DB",
				Status: "ok",
				Detail: fmt.Sprintf("%d sessions (%d Claude, %d Antigravity, %d Codex) | Neurons today: %.1f/%d",
					ov.TotalSessions, ov.ClaudeSessions, ov.AntigravitySessions, ov.CodexSessions, ov.TodayNeurons, cfg.DailyNeuronLimit),
			})
		}
	}

	prov, err := decision.ResolveProvider(cfg, st)
	if err != nil {
		items = append(items, CheckItem{
			Name:   "Decision Pool Status",
			Status: "info",
			Detail: fmt.Sprintf("0 cloud endpoints configured (Local Engine active, $0). Run `tokgon auth wizard` or `tokgon auth add-cf` to add Clef/Jev."),
		})
	} else {
		_ = prov
		pool, _ := creds.LoadPool()
		var ledger map[string]store.EndpointLedgerStat
		if st != nil {
			ledger, _ = st.GetTodayEndpointStats()
		}
		freeSlots := 0
		for _, ep := range pool {
			if ep.Enabled && ep.Kind == "cloudflare" && strings.EqualFold(ep.Tier, "free") {
				freeSlots++
			}
		}
		items = append(items, CheckItem{
			Name:   "Rotation Pool Summary",
			Status: "ok",
			Detail: fmt.Sprintf("%d endpoint(s) | strategy=%s | daily free budget=%d Neurons ($0)", len(pool), cfg.RotationStrategy, freeSlots*cfg.DailyNeuronLimit),
		})

		nowUnix := time.Now().Unix()
		for _, ep := range pool {
			stRow := ledger[ep.Name]
			if !ep.Enabled {
				items = append(items, CheckItem{Name: "Pool [" + ep.Name + "]", Status: "info", Detail: "disabled"})
				continue
			}
			cooldownStr := "ready"
			if stRow.CooldownUntilUnix > nowUnix {
				remMin := (stRow.CooldownUntilUnix - nowUnix) / 60
				cooldownStr = fmt.Sprintf("COOLDOWN (%dm left: %s)", remMin, stRow.LastError)
			}

			// Live ping each endpoint individually
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			start := time.Now()
			var single decision.Provider
			if ep.Kind == "cloudflare" {
				single = decision.NewCloudflare(ep.AccountID, ep.Secret)
			} else {
				single = decision.NewJev(ep.Secret, ep.Model)
			}
			resp, pingErr := single.Decide(ctx, decision.Request{
				Model: ep.Model,
				State: "Build succeeded and all unit tests passed.",
				Questions: map[string]decision.Question{
					"ok": {Type: decision.QuestionNoul, Instructions: "Did the tests pass?"},
				},
			})
			cancel()
			lat := time.Since(start).Milliseconds()

			quotaNote := fmt.Sprintf("reqs=%d", stRow.Requests)
			if ep.Kind == "cloudflare" && strings.EqualFold(ep.Tier, "free") {
				quotaNote = fmt.Sprintf("neurons=%.1f/%d, reqs=%d", stRow.NeuronsUsed, cfg.DailyNeuronLimit, stRow.Requests)
			}
			if pingErr != nil {
				if st != nil {
					st.RecordEndpointPing(ep.Name, lat, pingErr.Error())
				}
				items = append(items, CheckItem{
					Name:   fmt.Sprintf("Pool [%s] (%s/%s)", ep.Name, ep.Kind, ep.Tier),
					Status: "fail",
					Detail: fmt.Sprintf("PING FAILED (%dms) | %s | %s | err=%v", lat, quotaNote, cooldownStr, pingErr),
				})
			} else {
				if st != nil {
					st.RecordEndpointPing(ep.Name, lat, "")
				}
				items = append(items, CheckItem{
					Name:   fmt.Sprintf("Pool [%s] (%s/%s)", ep.Name, ep.Kind, ep.Tier),
					Status: "ok",
					Detail: fmt.Sprintf("OK (%dms, prob=%.2f) | %s | state=%s | src=%s", lat, resp.Answers["ok"].Prob, quotaNote, cooldownStr, ep.Source),
				})
			}
		}
	}
	return items
}

func ensureBinInPath(binDir, home string) (string, string) {
	pathEnv := os.Getenv("PATH")
	sep := string(os.PathListSeparator)
	for _, p := range strings.Split(pathEnv, sep) {
		if sameFilePath(strings.TrimSpace(p), binDir) {
			return binDir + " (already in PATH)", "ok"
		}
	}

	if runtime.GOOS == "windows" {
		// Append to User PATH via PowerShell [Environment]::SetEnvironmentVariable safely without truncating system PATH
		psCmd := fmt.Sprintf(`$u = [Environment]::GetEnvironmentVariable('Path','User'); if (-not $u) { $u = '' }; $parts = $u -split ';' | Where-Object { $_ -ne '' }; if ($parts -notcontains '%s') { $newP = ($parts + '%s') -join ';'; [Environment]::SetEnvironmentVariable('Path', $newP, 'User') }`,
			strings.ReplaceAll(binDir, "'", "''"), strings.ReplaceAll(binDir, "'", "''"))
		if err := exec.Command("powershell", "-NoProfile", "-Command", psCmd).Run(); err == nil {
			return "Added " + binDir + " to Windows User PATH (open new terminal to use `tokgon`)", "ok"
		}
		return "Add " + binDir + " to your PATH", "info"
	}

	// Linux / CentOS / macOS: idempotently add ~/.local/bin export to ~/.bashrc / ~/.zshrc if present
	exportLine := `export PATH="$HOME/.local/bin:$PATH"`
	updated := []string{}
	for _, rc := range []string{".bashrc", ".zshrc", ".profile"} {
		rcPath := filepath.Join(home, rc)
		b, err := os.ReadFile(rcPath)
		if err != nil {
			continue
		}
		if strings.Contains(string(b), ".local/bin") {
			continue
		}
		f, err := os.OpenFile(rcPath, os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = f.WriteString("\n# Added by Tokgon\n" + exportLine + "\n")
			_ = f.Close()
			updated = append(updated, rc)
		}
	}
	if len(updated) > 0 {
		return fmt.Sprintf("Added ~/.local/bin to %s (run `source ~/%s`)", strings.Join(updated, ", "), updated[0]), "ok"
	}
	return "Ensure " + binDir + " is in your $PATH", "info"
}

const (
	codexBeginMarker = "# >>> tokgon mcp >>>"
	codexEndMarker   = "# <<< tokgon mcp <<<"
)

func mergeCodexMCP(tomlPath, slashExe string) error {
	raw, _ := os.ReadFile(tomlPath)
	cleaned := stripCodexBlock(string(raw))
	block := fmt.Sprintf("\n%s\n[mcp_servers.tokgon]\ncommand = %q\nargs = [\"mcp\"]\n%s\n", codexBeginMarker, slashExe, codexEndMarker)
	out := strings.TrimRight(cleaned, " \t\r\n") + "\n" + block
	return os.WriteFile(tomlPath, []byte(out), 0o600)
}

func removeCodexMCP(tomlPath string) error {
	raw, err := os.ReadFile(tomlPath)
	if err != nil {
		return err
	}
	cleaned := stripCodexBlock(string(raw))
	return os.WriteFile(tomlPath, []byte(strings.TrimRight(cleaned, " \t\r\n")+"\n"), 0o600)
}

func stripCodexBlock(s string) string {
	for {
		start := strings.Index(s, codexBeginMarker)
		if start < 0 {
			break
		}
		end := strings.Index(s[start:], codexEndMarker)
		if end < 0 {
			s = s[:start]
			break
		}
		s = s[:start] + s[start+end+len(codexEndMarker):]
	}
	return s
}

func mergeMCPServer(jsonPath, slashExe string, includeStdioType bool) error {
	root, err := readJSONObject(jsonPath)
	if err != nil {
		return err
	}
	mcpServers, ok := root["mcpServers"].(map[string]any)
	if !ok || mcpServers == nil {
		mcpServers = make(map[string]any)
	}
	entry := map[string]any{
		"command": slashExe,
		"args":    []string{"mcp"},
	}
	if includeStdioType {
		entry["type"] = "stdio"
	}
	mcpServers["tokgon"] = entry
	root["mcpServers"] = mcpServers
	return writeJSONObject(jsonPath, root)
}

func mergeAntigravityHook(hooksPath, slashExe string) error {
	root, err := readJSONObject(hooksPath)
	if err != nil {
		return err
	}
	root["tokgon-acceptance"] = map[string]any{
		"enabled": true,
		"Stop": []map[string]any{
			{
				"type":    "command",
				"command": slashExe + " hook antigravity stop",
				"timeout": 10,
			},
		},
	}
	return writeJSONObject(hooksPath, root)
}

func mergeClaudeStopHook(settingsPath, slashExe string) error {
	root, err := readJSONObject(settingsPath)
	if err != nil {
		return err
	}
	hooksObj, ok := root["hooks"].(map[string]any)
	if !ok || hooksObj == nil {
		hooksObj = make(map[string]any)
	}

	cmdStr := slashExe + " hook claude stop"
	var stopList []any
	if existing, ok := hooksObj["Stop"].([]any); ok {
		for _, item := range existing {
			raw, _ := json.Marshal(item)
			if strings.Contains(string(raw), "hook claude stop") {
				continue
			}
			stopList = append(stopList, item)
		}
	}
	stopList = append(stopList, map[string]any{
		"hooks": []map[string]any{
			{
				"type":    "command",
				"command": cmdStr,
				"timeout": 10,
			},
		},
	})
	hooksObj["Stop"] = stopList
	root["hooks"] = hooksObj
	return writeJSONObject(settingsPath, root)
}

func removeClaudeStopHook(settingsPath string) error {
	root, err := readJSONObject(settingsPath)
	if err != nil {
		return err
	}
	hooksObj, ok := root["hooks"].(map[string]any)
	if !ok || hooksObj == nil {
		return nil
	}
	existing, ok := hooksObj["Stop"].([]any)
	if !ok {
		return nil
	}
	var kept []any
	for _, item := range existing {
		raw, _ := json.Marshal(item)
		if strings.Contains(string(raw), "hook claude stop") {
			continue
		}
		kept = append(kept, item)
	}
	hooksObj["Stop"] = kept
	root["hooks"] = hooksObj
	return writeJSONObject(settingsPath, root)
}

func removeTopKeyInJSON(path, key string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	root, err := readJSONObject(path)
	if err != nil {
		return err
	}
	delete(root, key)
	return writeJSONObject(path, root)
}

func removeMapKeyInJSON(path, parentKey, childKey string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	root, err := readJSONObject(path)
	if err != nil {
		return err
	}
	if sub, ok := root[parentKey].(map[string]any); ok {
		delete(sub, childKey)
		root[parentKey] = sub
	}
	return writeJSONObject(path, root)
}

func readJSONObject(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]any), nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return make(map[string]any), nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("failed parsing %s: %w", path, err)
	}
	if out == nil {
		out = make(map[string]any)
	}
	return out, nil
}

func writeJSONObject(path string, obj map[string]any) error {
	raw, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

func backupIfExists(srcPath, label string) (string, error) {
	if _, err := os.Stat(srcPath); err != nil {
		return "", nil
	}
	bDir, err := config.BackupsDir()
	if err != nil {
		return "", err
	}
	ts := time.Now().Format("20060102-150405")
	dst := filepath.Join(bDir, fmt.Sprintf("%s.%s.bak", label, ts))
	if err := copyFile(srcPath, dst); err != nil {
		return "", err
	}
	return dst, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func sameFilePath(a, b string) bool {
	ca, _ := filepath.Abs(a)
	cb, _ := filepath.Abs(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func fileContains(path, sub string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(b), sub)
}

func lightweightPolicyRule(withFrontmatter bool) string {
	body := "# Tokgon System-1 Context & Log Diet\n\n" +
		"## Rule\n" +
		"- **Noisy build/test/server commands (>150 lines expected):** Pipe command output directly through CLI `<cmd> 2>&1 | tokgon filter-log --query \"<error or goal>\"` (or `tokgon filter-log --file <log_path> --query \"<error>\"`) so Clef/Jev strips repetitive noise before it enters context.\n" +
		"- **Unfamiliar code repo exploration (>20 source files):** Run CLI `tokgon rank-context --repo <dir> --query \"<bug or feature>\"` first in terminal to get the top 8 scored source files before opening candidate files one by one.\n" +
		"- **Skip on non-code tasks:** Do not run `tokgon` for short commands, known direct file reads, or Office/document folders (`.docx`, `.xlsx`, `.pdf`).\n"
	if !withFrontmatter {
		return body
	}
	return "---\ntrigger: always_on\n---\n\n" + body
}

func companionSkillMarkdown() string {
	return "---\n" +
		"name: tokgon\n" +
		"description: Operate Tokgon — System-1 Token Diet, Clef/Jev Multi-Account Pool Router, and AI Agent Workflow Auditor for Claude Code, Antigravity, Codex, Cursor, and OpenCode.\n" +
		"license: MIT\n" +
		"metadata:\n" +
		"  author: truongqv12\n" +
		"  version: \"" + config.Version + "\"\n" +
		"---\n\n" +
		"# Tokgon — System-1 Token Diet & Agent Auditor\n\n" +
		"Use `tokgon` to cut noisy CLI/repo context waste, rotate free Cloudflare Clef + TypeSafe Jev System-1 pools at $0, and audit agent workflow discipline.\n\n" +
		"## Fast CLI Commands (Preferred for Coding Agents)\n" +
		"- `<cmd> 2>&1 | tokgon filter-log --query \"<error>\"` (or `tokgon filter-log --file <path> --query \"<error>\"`): Strip repetitive build/test/server log noise (>150 lines) while keeping 100% of root-cause error lines.\n" +
		"- `tokgon rank-context --repo <dir> --query \"<bug or feature>\"`: Score and return the top 8 relevant source files in unfamiliar repositories (>20 files) before reading files one by one.\n" +
		"- `tokgon mode [shadow|active|off]`: Switch Stop Gate between passive observation (`shadow`) and 1-retry missing-test / unfinished-work reminder (`active`).\n" +
		"- `tokgon dashboard -d` | `tokgon dashboard --stop`: Start or stop the detached background Web UI at `http://127.0.0.1:19460`.\n" +
		"- `tokgon update`: Self-update binary from GitHub Releases and automatically refresh all skills, rules, hooks, and MCP configs.\n" +
		"- `tokgon stats [--days 30]` | `tokgon audit [--days 30]` | `tokgon bench`: Inspect token usage, cache hit %, and empirical compression benchmarks.\n" +
		"- `tokgon auth wizard` | `tokgon auth list` | `tokgon doctor`: Manage and test Cloudflare Clef + TypeSafe Jev accounts.\n\n" +
		"## MCP Tools\n" +
		"- `tokgon_filter_log`, `tokgon_rank_context`, `tokgon_decide`\n"
}

func installCompanionSkills(home string) []string {
	var installed []string
	skillBody := []byte(companionSkillMarkdown())
	candidates := []string{
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".gemini", "config", "skills"),
		filepath.Join(home, ".claude", "skills"),
	}
	for _, parent := range candidates {
		if info, err := os.Stat(parent); err == nil && info.IsDir() {
			dstDir := filepath.Join(parent, "tokgon")
			if os.MkdirAll(dstDir, 0o755) == nil {
				dstFile := filepath.Join(dstDir, "SKILL.md")
				if os.WriteFile(dstFile, skillBody, 0o644) == nil {
					installed = append(installed, dstDir)
				}
			}
		}
	}
	return installed
}
