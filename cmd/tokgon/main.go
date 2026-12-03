package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"tokgon/internal/audit"
	"tokgon/internal/bench"
	"tokgon/internal/config"
	"tokgon/internal/contextrank"
	"tokgon/internal/creds"
	"tokgon/internal/dashboard"
	"tokgon/internal/decision"
	"tokgon/internal/gates"
	"tokgon/internal/indexer"
	"tokgon/internal/installer"
	"tokgon/internal/logfilter"
	"tokgon/internal/mcp"
	"tokgon/internal/store"
	"tokgon/internal/updater"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		return
	}
	sub := os.Args[1]
	args := os.Args[2:]

	switch sub {
	case "version", "--version", "-v":
		fmt.Printf("tokgon v%s\n", config.Version)
	case "help", "--help", "-h":
		printUsage()
	case "sync":
		cmdSync(args)
	case "stats", "status":
		cmdStats(args)
	case "audit":
		cmdAudit(args)
	case "dashboard":
		cmdDashboard(args)
	case "setup":
		cmdSetup(args)
	case "update", "self-update":
		cmdUpdate(args)
	case "uninstall":
		cmdUninstall()
	case "doctor":
		cmdDoctor(args)
	case "mode", "enable", "disable":
		cmdMode(sub, args)
	case "auth":
		cmdAuth(args)
	case "bench":
		cmdBench(args)
	case "filter-log":
		cmdFilterLog(args)
	case "rank-context":
		cmdRankContext(args)
	case "clear-logs":
		_, st, _ := openApp()
		defer st.Close()
		if err := st.ClearRouterLogs(); err != nil {
			fmt.Fprintf(os.Stderr, "Clear logs error: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("Cleared all router/gate/filter logs and reset ledger counters to 0.")
	case "mcp":
		cmdMCP()
	case "hook":
		cmdHook(args)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", sub)
		printUsage()
		os.Exit(1)
	}
}

func openApp() (config.Settings, *store.Store, *decision.Engine) {
	cfg, _ := config.Load()
	dbPath, err := config.DBPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "DB path error: %v\n", err)
		os.Exit(1)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "SQLite open error: %v\n", err)
		os.Exit(1)
	}
	var eng *decision.Engine
	if prov, err := decision.ResolveProvider(cfg, st); err == nil {
		eng = decision.NewEngine(cfg, st, prov)
	}
	return cfg, st, eng
}

func cmdSync(args []string) {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	force := fs.Bool("force", false, "Re-index all session files even if unchanged")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	_, st, _ := openApp()
	defer st.Close()

	sum, err := indexer.SyncAll(st, *force)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Sync failed: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		outJSON(sum)
		return
	}
	fmt.Printf("Synced in %dms | Claude: %d/%d | Antigravity: %d/%d | Codex: %d/%d\n",
		sum.ElapsedMs, sum.ClaudeUpdated, sum.ClaudeScanned, sum.AntigravityUpdated, sum.AntigravityScanned, sum.CodexUpdated, sum.CodexScanned)
}

func cmdStats(args []string) {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	days := fs.Int("days", 30, "Lookback window in days (0 = all time)")
	agent := fs.String("agent", "all", "Filter by agent: all|claude|antigravity|codex")
	repo := fs.String("repo", "", "Filter by repository substring")
	noSync := fs.Bool("no-sync", false, "Skip quick incremental sync")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	cfg, st, _ := openApp()
	defer st.Close()

	if !*noSync {
		_, _ = indexer.SyncAll(st, false)
	}

	ov, err := st.GetOverview(*days, *agent, *repo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Stats query error: %v\n", err)
		os.Exit(1)
	}
	agents, _ := st.GetAgentBreakdowns(*days, *repo)
	repos, _ := st.GetRepoBreakdowns(*days, *agent, 10)

	if *asJSON {
		outJSON(map[string]any{
			"settings": cfg,
			"overview": ov,
			"agents":   agents,
			"repos":    repos,
		})
		return
	}

	windowLabel := fmt.Sprintf("Last %d days", *days)
	if *days <= 0 {
		windowLabel = "All-time history"
	}
	fmt.Printf("================================================================================\n")
	fmt.Printf(" TOKGON v%s TELEMETRY (%s) | Mode: %s | Neurons: %.1f/%d\n",
		config.Version, windowLabel, strings.ToUpper(cfg.Mode), ov.TodayNeurons, cfg.DailyNeuronLimit)
	fmt.Printf("================================================================================\n")
	fmt.Printf(" Sessions       : %d total (%d Claude, %d Antigravity, %d Codex) | %d turns\n",
		ov.TotalSessions, ov.ClaudeSessions, ov.AntigravitySessions, ov.CodexSessions, ov.TotalUserTurns)
	fmt.Printf(" Direct Tokens  : %s uncached input + %s output (Thinking: %s)\n",
		fmtTok(ov.InputTokens), fmtTok(ov.OutputTokens), fmtTok(ov.ThinkingTokens))
	fmt.Printf(" Prompt Cache   : %s cache read (%.1f%% cache hit) | API-equiv value: ~$%.0f\n",
		fmtTok(ov.CacheReadTokens), ov.CacheHitRatioPct, ov.EstAPICostUSD)
	fmt.Printf(" Waste Signals  : %d duplicate reads (%.1f%%) | %d rework edits | %d huge outputs (~%s tok)\n",
		ov.DuplicateFileReads, ov.DuplicateReadPct, ov.ReworkEdits, ov.LargeOutputs, fmtTok(ov.LargeOutputTokens))
	fmt.Printf(" Tokgon ROI    : Stop Audit flagged %d/%d checks | Token Savers saved %s tokens (%d runs)\n",
		ov.GateFlagged, ov.GateChecks, fmtTok(ov.LogTokensSaved), ov.LogFilterRuns)
	fmt.Printf("--------------------------------------------------------------------------------\n")
	fmt.Printf(" %-14s %8s %12s %12s %10s %10s %8s\n", "AGENT", "SESSIONS", "UNCACHED IN", "OUTPUT", "CACHE %", "DUP READ%", "REWORK")
	for _, a := range agents {
		fmt.Printf(" %-14s %8d %12s %12s %9.1f%% %9.1f%% %8d\n",
			a.Agent, a.Sessions, fmtTok(a.InputTokens), fmtTok(a.OutputTokens), a.CacheHitPct, a.DuplicateReadPct, a.ReworkEdits)
	}
	if len(repos) > 0 {
		fmt.Printf("--------------------------------------------------------------------------------\n")
		fmt.Printf(" %-26s %10s %12s %12s %9s %8s\n", "TOP REPOSITORIES", "SESSIONS", "UNCACHED IN", "OUTPUT", "CACHE %", "REWORK")
		for _, r := range repos {
			name := r.RepoName
			if len(name) > 26 {
				name = name[:25] + "…"
			}
			fmt.Printf(" %-26s %10d %12s %12s %8.1f%% %8d\n",
				name, r.Sessions, fmtTok(r.InputTokens), fmtTok(r.OutputTokens), r.CacheHitPct, r.ReworkEdits)
		}
	}
	fmt.Printf("================================================================================\n")
}

func cmdAudit(args []string) {
	fs := flag.NewFlagSet("audit", flag.ExitOnError)
	days := fs.Int("days", 30, "Lookback window in days (0 = all time)")
	agent := fs.String("agent", "all", "Filter by agent: all|claude|antigravity|codex")
	repo := fs.String("repo", "", "Filter by repository substring")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	_, st, eng := openApp()
	defer st.Close()
	_, _ = indexer.SyncAll(st, false)

	rep, err := audit.Generate(context.Background(), st, eng, *days, *agent, *repo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Audit failed: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		outJSON(rep)
		return
	}

	fmt.Printf("================================================================================\n")
	fmt.Printf(" TOKGON WORKFLOW & TOKEN EFFICIENCY AUDIT | Score: %d/100 (Grade %s)\n", rep.OverallScore, rep.Grade)
	fmt.Printf("================================================================================\n")
	for _, d := range rep.Dimensions {
		fmt.Printf(" [%3d/100] %-28s (%-15s) %s\n", d.Score, d.Name, d.Metric, d.Finding)
	}
	fmt.Printf("--------------------------------------------------------------------------------\n")
	fmt.Printf(" Live Net Saved So Far   : %s tokens (~$%.2f across %d MCP filter/rank calls, net of overhead)\n",
		fmtTok(rep.Savings.LiveNetTokensSaved), rep.Savings.LiveSavedUSD, rep.Savings.LiveCalls)
	fmt.Printf(" Recoverable In Window   : ~%s tokens (~$%.0f API-equiv: %s log bloat + %s dup reads)\n",
		fmtTok(rep.Savings.RecoverableTotalTokens), rep.Savings.RecoverableEstUSD,
		fmtTok(rep.Savings.RecoverableLogTokens), fmtTok(rep.Savings.RecoverableReadTokens))
	fmt.Printf(" Verify With Real Bench  : Run `tokgon bench` to test exact Before-vs-After compression on your logs!\n")
	if rep.ClefAuditVerdict != "" {
		fmt.Printf("--------------------------------------------------------------------------------\n")
		fmt.Printf(" Decision Model Diagnosis : %s\n", rep.ClefAuditVerdict)
	}
	fmt.Printf("--------------------------------------------------------------------------------\n")
	fmt.Printf(" Actionable Recommendations:\n")
	for i, rec := range rep.Recommendations {
		fmt.Printf("  %d. %s\n", i+1, rec)
	}
	if len(rep.WorstSessions) > 0 {
		fmt.Printf("--------------------------------------------------------------------------------\n")
		fmt.Printf(" Top High-Waste Sessions to Review:\n")
		for _, w := range rep.WorstSessions {
			fmt.Printf("  - %-11s %-16s (%s) -> %s\n", w.Agent, trunc(w.RepoName, 16), w.StartedAt[:10], w.Diagnosis)
		}
	}
	fmt.Printf("================================================================================\n")
}

func cmdUpdate(args []string) {
	cfg, _ := config.Load()
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	repo := fs.String("repo", cfg.GitHubRepo, "GitHub owner/repo hosting releases")
	checkOnly := fs.Bool("check", false, "Only check GitHub Releases without installing")
	channel := fs.String("channel", "stable", "Release channel: stable|rc")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	includeRC := strings.EqualFold(*channel, "rc") || strings.EqualFold(*channel, "prerelease")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	if *checkOnly {
		res, err := updater.CheckLatest(ctx, *repo, config.Version, includeRC)
		if err != nil {
			if *asJSON {
				outJSON(map[string]any{"ok": false, "repo": *repo, "current_version": config.Version, "error": err.Error()})
				os.Exit(1)
			}
			fmt.Fprintf(os.Stderr, "Update check (%s): %v\n", *repo, err)
			os.Exit(1)
		}
		if *asJSON {
			outJSON(res)
			return
		}
		if res.UpdateNeeded {
			fmt.Printf("Update available: v%s -> v%s (%s)\nRun `tokgon update` to install.\n", res.CurrentVersion, res.LatestVersion, res.ReleaseURL)
		} else {
			fmt.Printf("Tokgon v%s is already up to date (latest: v%s).\n", res.CurrentVersion, res.LatestVersion)
		}
		return
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Cannot determine current executable path: %v\n", err)
		os.Exit(1)
	}

	// Persist custom repo if specified
	if *repo != "" && *repo != cfg.GitHubRepo {
		cfg.GitHubRepo = *repo
		_ = config.Save(cfg)
	}

	wasRunning := dashboard.IsDashboardRunning(cfg.DashboardPort)
	res, err := updater.SelfUpdate(ctx, *repo, config.Version, includeRC, exe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Self-update failed: %v\n", err)
		os.Exit(1)
	}
	// Execute `setup` using the NEWLY downloaded binary so the latest embedded skills, rules, hooks, and PATH copies are applied!
	targetBin := res.UpdatedBinary
	if targetBin == "" {
		targetBin = exe
	}
	setupCmd := exec.Command(targetBin, "setup")
	if !*asJSON {
		setupCmd.Stdout = os.Stdout
		setupCmd.Stderr = os.Stderr
	}
	_ = setupCmd.Run()

	if wasRunning {
		_, _ = dashboard.StartBackgroundDaemon(targetBin, cfg.DashboardPort, false)
	}

	if *asJSON {
		outJSON(res)
		return
	}
	if !res.UpdateNeeded {
		fmt.Printf("Tokgon v%s is already at the latest release (skills, rules & hooks refreshed).\n", res.CurrentVersion)
		return
	}
	fmt.Printf("Successfully updated Tokgon v%s -> v%s (SHA-256 verified) + refreshed all skills, rules & hooks!\n", res.CurrentVersion, res.LatestVersion)
	if wasRunning {
		fmt.Printf("Restarted background Tokgon Dashboard at http://127.0.0.1:%d\n", cfg.DashboardPort)
	}
}

func cmdDashboard(args []string) {
	cfg, _ := config.Load()

	fs := flag.NewFlagSet("dashboard", flag.ExitOnError)
	port := fs.Int("port", cfg.DashboardPort, "Local HTTP port")
	noOpen := fs.Bool("no-open", false, "Do not open browser automatically")
	daemon := fs.Bool("d", false, "Run Dashboard in background (detached daemon)")
	daemonLong := fs.Bool("daemon", false, "Run Dashboard in background (detached daemon)")
	stopDaemon := fs.Bool("stop", false, "Stop running background Dashboard")
	_ = fs.Parse(args)

	if *stopDaemon || (fs.NArg() > 0 && strings.EqualFold(fs.Arg(0), "stop")) {
		if dashboard.StopBackgroundDaemon(*port) {
			fmt.Printf("Stopped Tokgon Dashboard on http://127.0.0.1:%d\n", *port)
		} else {
			fmt.Printf("No Tokgon Dashboard running on port %d.\n", *port)
		}
		return
	}

	if *daemon || *daemonLong {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Cannot resolve executable path: %v\n", err)
			os.Exit(1)
		}
		url, err := dashboard.StartBackgroundDaemon(exe, *port, !*noOpen)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed starting background dashboard: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Tokgon Dashboard running in background at %s (stop with: tokgon dashboard --stop)\n", url)
		return
	}

	_, st, _ := openApp()
	defer st.Close()
	_, _ = indexer.SyncAll(st, false)
	if err := dashboard.Serve(*port, !*noOpen, st); err != nil {
		fmt.Fprintf(os.Stderr, "Dashboard error: %v\n", err)
		os.Exit(1)
	}
}

func cmdSetup(args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	skipHooks := fs.Bool("skip-hooks", false, "Register MCP only without Stop audit hooks")
	githubRepo := fs.String("repo", "", "Optional GitHub owner/repo for future `tokgon update`")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	if *githubRepo != "" {
		cfg, _ := config.Load()
		cfg.GitHubRepo = *githubRepo
		_ = config.Save(cfg)
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Cannot resolve executable path: %v\n", err)
		os.Exit(1)
	}
	res, err := installer.SetupGlobal(exe, !*skipHooks)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Setup failed: %v\n", err)
		os.Exit(1)
	}

	_, st, _ := openApp()
	syncSum, _ := indexer.SyncAll(st, false)
	_ = st.Close()

	if *asJSON {
		outJSON(map[string]any{"setup": res, "initial_sync": syncSum})
		return
	}
	fmt.Printf("Tokgon v%s Setup Complete (%s)! Binary: %s\n", config.Version, res.OSPlatform, res.InstalledBinary)
	for _, s := range res.Steps {
		fmt.Printf("  [%-4s] %-24s %s\n", strings.ToUpper(s.Status), s.Name, s.Detail)
	}
	if len(res.BackupsCreated) > 0 {
		fmt.Printf("  [BACK] Saved %d timestamped backup(s) prior to config merge.\n", len(res.BackupsCreated))
	}
	fmt.Printf("  [SYNC] Indexed %d Claude + %d Antigravity + %d Codex sessions in %dms.\n",
		syncSum.ClaudeScanned, syncSum.AntigravityScanned, syncSum.CodexScanned, syncSum.ElapsedMs)
}

func cmdUninstall() {
	steps, err := installer.UninstallGlobal()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Uninstall error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Tokgon agent integrations cleanly removed:")
	for _, s := range steps {
		fmt.Printf("  [%-4s] %-24s %s\n", strings.ToUpper(s.Status), s.Name, s.Detail)
	}
}

func cmdDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	cfg, st, _ := openApp()
	defer st.Close()

	checks := installer.Doctor(cfg, st)
	if *asJSON {
		outJSON(checks)
		return
	}
	fmt.Println("Tokgon Doctor Report:")
	for _, c := range checks {
		fmt.Printf("  [%-4s] %-26s %s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
	}
}

func cmdMode(invoked string, args []string) {
	cfg, _ := config.Load()
	switch invoked {
	case "enable":
		cfg.Enabled = true
		if cfg.Mode == config.ModeOff {
			cfg.Mode = config.ModeShadow
		}
		_ = config.Save(cfg)
		fmt.Printf("Tokgon enabled (mode=%s)\n", cfg.Mode)
		return
	case "disable":
		cfg.Enabled = false
		cfg.Mode = config.ModeOff
		_ = config.Save(cfg)
		fmt.Println("Tokgon disabled (mode=off)")
		return
	}

	if len(args) == 0 {
		fmt.Printf("Current mode: %s (enabled=%v, provider=%s, max_stop_retries=%d)\n", cfg.Mode, cfg.Enabled, cfg.Provider, cfg.MaxStopRetries)
		return
	}
	target := strings.ToLower(strings.TrimSpace(args[0]))
	if target != config.ModeShadow && target != config.ModeActive && target != config.ModeOff {
		fmt.Fprintf(os.Stderr, "Usage: tokgon mode [shadow|active|off]\n")
		os.Exit(1)
	}
	cfg.Mode = target
	cfg.Enabled = target != config.ModeOff
	_ = config.Save(cfg)
	fmt.Printf("Switched Tokgon Stop Audit mode -> %s\n", strings.ToUpper(cfg.Mode))
}

func cmdAuth(args []string) {
	cfg, st, _ := openApp()
	defer st.Close()

	if len(args) == 0 || args[0] == "status" || args[0] == "list" {
		printAuthPool(cfg, st)
		return
	}

	switch args[0] {
	case "wizard":
		runAuthWizard(cfg)

	case "strategy":
		if len(args) < 2 {
			fmt.Printf("Current rotation strategy: %s (options: free-first | round-robin | fastest)\n", cfg.RotationStrategy)
			return
		}
		target := strings.ToLower(strings.TrimSpace(args[1]))
		if target != config.StrategyFreeFirst && target != config.StrategyRoundRobin && target != config.StrategyFastest {
			fmt.Fprintln(os.Stderr, "Usage: tokgon auth strategy [free-first|round-robin|fastest]")
			os.Exit(1)
		}
		cfg.RotationStrategy = target
		_ = config.Save(cfg)
		fmt.Printf("Updated rotation strategy -> %s\n", cfg.RotationStrategy)

	case "remove", "rm":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: tokgon auth remove <endpoint-name>")
			os.Exit(1)
		}
		removed, err := creds.RemovePoolEndpoint(args[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error removing endpoint: %v\n", err)
			os.Exit(1)
		}
		if removed {
			fmt.Printf("Removed endpoint %q from pool.\n", args[1])
		} else {
			fmt.Printf("Endpoint %q not found in stored pool.\n", args[1])
		}

	case "clear":
		_ = creds.DeleteAll()
		fmt.Println("Cleared all stored Decision Model credentials.")

	case "cloudflare", "add-cf":
		fs := flag.NewFlagSet("auth add-cf", flag.ExitOnError)
		name := fs.String("name", "", "Unique label in rotation pool (e.g. cf-free-1, cf-free-2)")
		acc := fs.String("account", "", "Cloudflare Account ID")
		tok := fs.String("token", "", "Cloudflare Workers AI API Token")
		tier := fs.String("tier", "free", "Tier: free (9,000 Neurons/day cap) or backup")
		model := fs.String("model", "", "Optional model override (default @cf/cloudflare/clef-flash)")
		noVerify := fs.Bool("no-verify", false, "Save without live network ping")
		_ = fs.Parse(args[1:])
		if *acc == "" || *tok == "" {
			fmt.Fprintln(os.Stderr, "Usage: tokgon auth add-cf [--name cf-free-1] --account <ACCOUNT_ID> --token <API_TOKEN> [--tier free|backup]")
			os.Exit(1)
		}
		epName := strings.TrimSpace(*name)
		if epName == "" {
			pool, _ := creds.LoadPool()
			epName = fmt.Sprintf("cf-free-%d", len(pool)+1)
		}
		if !*noVerify {
			prov := decision.NewCloudflare(*acc, *tok)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			m := *model
			if m == "" {
				m = cfg.CloudflareModel
			}
			resp, err := prov.Decide(ctx, decision.Request{
				Model: m,
				State: "All go build and go test checks passed with exit code 0.",
				Questions: map[string]decision.Question{
					"passed": {Type: decision.QuestionNoul, Instructions: "Did build and tests pass?"},
				},
			})
			cancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Live Cloudflare ping failed (credentials NOT saved): %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Verified Cloudflare %s! (passed_prob=%.2f, input_tokens=%d)\n", resp.Model, resp.Answers["passed"].Prob, resp.InputTokens)
		}
		if err := creds.SavePoolEndpoint(creds.Endpoint{
			Name:      epName,
			Kind:      "cloudflare",
			AccountID: *acc,
			Secret:    *tok,
			Model:     *model,
			Tier:      *tier,
			Enabled:   true,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "Failed saving endpoint: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Added [%s] (cloudflare/%s) to rotation pool!\n", epName, *tier)

	case "jev", "add-jev":
		fs := flag.NewFlagSet("auth add-jev", flag.ExitOnError)
		name := fs.String("name", "", "Unique label in rotation pool (e.g. jev-backup-1)")
		key := fs.String("key", "", "TypeSafe Jev API Key")
		tier := fs.String("tier", "backup", "Tier: backup (used after free pool) or free (rotated first)")
		model := fs.String("model", "", "Optional model override (default jev-latest)")
		noVerify := fs.Bool("no-verify", false, "Save without live network ping")
		_ = fs.Parse(args[1:])
		if *key == "" {
			fmt.Fprintln(os.Stderr, "Usage: tokgon auth add-jev [--name jev-1] --key <JEV_API_KEY> [--tier backup|free]")
			os.Exit(1)
		}
		epName := strings.TrimSpace(*name)
		if epName == "" {
			pool, _ := creds.LoadPool()
			epName = fmt.Sprintf("jev-%d", len(pool)+1)
		}
		if !*noVerify {
			prov := decision.NewJev(*key, *model)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			resp, err := prov.Decide(ctx, decision.Request{
				State: "All unit tests passed with zero errors.",
				Questions: map[string]decision.Question{
					"passed": {Type: decision.QuestionNoul, Instructions: "Did unit tests pass?"},
				},
			})
			cancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Live Jev ping failed (key NOT saved): %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Verified TypeSafe %s! (passed_prob=%.2f)\n", resp.Model, resp.Answers["passed"].Prob)
		}
		if err := creds.SavePoolEndpoint(creds.Endpoint{
			Name:    epName,
			Kind:    "jev",
			Secret:  *key,
			Model:   *model,
			Tier:    *tier,
			Enabled: true,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "Failed saving endpoint: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Added [%s] (jev/%s) to rotation pool!\n", epName, *tier)

	default:
		fmt.Fprintln(os.Stderr, "Usage: tokgon auth [list|wizard|add-cf|add-jev|remove|strategy|clear]")
		os.Exit(1)
	}
}

func printAuthPool(cfg config.Settings, st *store.Store) {
	pool, err := creds.LoadPool()
	fmt.Printf("Rotation Strategy : %s (free-first = exhaust all $0 free accounts before backup keys)\n", cfg.RotationStrategy)
	if err != nil || len(pool) == 0 {
		fmt.Println("Configured Pool   : EMPTY (running 100% Local Engine at $0)")
		fmt.Println("\nQuick Setup Options:")
		fmt.Println("  1) Interactive Wizard : tokgon auth wizard")
		fmt.Println("  2) Add Cloudflare Free: tokgon auth add-cf --name cf1 --account <ID> --token <TOKEN>")
		fmt.Println("  3) Add TypeSafe Jev   : tokgon auth add-jev --name jev1 --key <JEV_KEY> --tier backup")
		fmt.Println("  4) Linux/CentOS Env   : export TOKGON_POOL=\"cf:<ACC1>:<TOK1>,cf:<ACC2>:<TOK2>,jev:<KEY>\"")
		return
	}
	ledger, _ := st.GetTodayEndpointStats()
	nowUnix := time.Now().Unix()
	fmt.Printf("Configured Pool   : %d endpoint(s)\n", len(pool))
	fmt.Printf("--------------------------------------------------------------------------------\n")
	fmt.Printf(" %-14s %-11s %-7s %-14s %-18s %s\n", "NAME", "PROVIDER", "TIER", "ACCOUNT/KEY", "TODAY QUOTA", "STATUS")
	for _, ep := range pool {
		l := ledger[ep.Name]
		masked := creds.Mask(ep.Secret)
		if ep.Kind == "cloudflare" {
			masked = creds.Mask(ep.AccountID)
		}
		quota := fmt.Sprintf("%d reqs", l.Requests)
		if ep.Kind == "cloudflare" && strings.EqualFold(ep.Tier, "free") {
			quota = fmt.Sprintf("%.1f/%d N", l.NeuronsUsed, cfg.DailyNeuronLimit)
		}
		status := "READY"
		if !ep.Enabled {
			status = "DISABLED"
		} else if l.CooldownUntilUnix > nowUnix {
			status = fmt.Sprintf("COOLDOWN (%dm)", (l.CooldownUntilUnix-nowUnix)/60)
		}
		fmt.Printf(" %-14s %-11s %-7s %-14s %-18s %s\n", ep.Name, ep.Kind, ep.Tier, masked, quota, status)
	}
	fmt.Printf("--------------------------------------------------------------------------------\n")
}

func runAuthWizard(cfg config.Settings) {
	in := bufio.NewReader(os.Stdin)
	ask := func(prompt, def string) string {
		if def != "" {
			fmt.Printf("%s [%s]: ", prompt, def)
		} else {
			fmt.Printf("%s: ", prompt)
		}
		line, _ := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return def
		}
		return line
	}

	fmt.Println("=== Tokgon Decision Provider Pool Wizard ===")
	fmt.Println("Tip: You can add multiple free Cloudflare accounts (each adds +9,000 free Neurons/day ~2.8M tokens/day at $0) plus optional Jev backup keys.")
	kind := strings.ToLower(ask("Provider kind (cloudflare / jev)", "cloudflare"))
	if strings.HasPrefix(kind, "c") {
		pool, _ := creds.LoadPool()
		defName := fmt.Sprintf("cf-free-%d", len(pool)+1)
		name := ask("Endpoint label", defName)
		acc := ask("Cloudflare Account ID (from dash.cloudflare.com -> Workers & Pages)", "")
		tok := ask("Cloudflare API Token (Workers AI Read/Edit permission)", "")
		tier := ask("Tier (free / backup)", "free")
		cmdAuth([]string{"add-cf", "--name", name, "--account", acc, "--token", tok, "--tier", tier})
	} else {
		pool, _ := creds.LoadPool()
		defName := fmt.Sprintf("jev-%d", len(pool)+1)
		name := ask("Endpoint label", defName)
		key := ask("TypeSafe Jev API Key (from typesafe.ai)", "")
		tier := ask("Tier (backup / free)", "backup")
		cmdAuth([]string{"add-jev", "--name", name, "--key", key, "--tier", tier})
	}
	_ = cfg
}

func cmdBench(args []string) {
	sub := "all"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = strings.ToLower(args[0])
		rest = args[1:]
	}
	if sub != "all" && sub != "savings" && sub != "replay" {
		fmt.Fprintln(os.Stderr, "Usage: tokgon bench [all|savings|replay] [--limit 16] [--json]")
		os.Exit(1)
	}
	fs := flag.NewFlagSet("bench", flag.ExitOnError)
	limit := fs.Int("limit", 16, "Number of real historical samples to benchmark")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(rest)

	cfg, st, eng := openApp()
	defer st.Close()
	_, _ = indexer.SyncAll(st, false)

	if sub == "savings" || sub == "all" {
		sav, err := bench.RunSavingsBenchmark(context.Background(), cfg, st, eng, *limit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Savings benchmark error: %v\n", err)
			os.Exit(1)
		}
		if *asJSON && sub == "savings" {
			outJSON(sav)
			return
		}
		if !*asJSON {
			printSavingsBench(sav)
		} else if sub == "all" {
			repRes, _ := bench.RunReplay(context.Background(), cfg, st, eng, *limit)
			outJSON(map[string]any{"savings": sav, "replay": repRes})
			return
		}
	}

	if sub == "replay" || sub == "all" {
		res, err := bench.RunReplay(context.Background(), cfg, st, eng, *limit)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Replay benchmark error: %v\n", err)
			os.Exit(1)
		}
		if *asJSON {
			outJSON(res)
			return
		}
		printReplayBench(res)
	}
}

func printSavingsBench(sav bench.SavingsBenchReport) {
	fmt.Printf("================================================================================\n")
	fmt.Printf(" TOKGON EMPIRICAL TOKEN-SAVINGS BENCHMARK (Before vs After, Net of Overhead)\n")
	fmt.Printf("================================================================================\n")
	fmt.Printf(" Data Source          : %s | Engine: %s (%dms)\n", sav.DataSource, sav.ProviderMode, sav.ElapsedMs)
	fmt.Printf(" Agent Quota Consumed : %s\n", sav.AgentQuotaConsumed)
	fmt.Printf("--------------------------------------------------------------------------------\n")
	fmt.Printf(" [SUITE 1] Huge Log & Terminal Output Compression (%d real dumps tested):\n", sav.LogSamples)
	fmt.Printf("   Baseline Raw Ingested      : %s tokens\n", fmtTok(int64(sav.LogBaselineTokens)))
	fmt.Printf("   After Tokgon (+220 ovhd)  : %s tokens\n", fmtTok(int64(sav.LogAfterWithOverhead)))
	fmt.Printf("   NET TOKENS SAVED           : %s tokens (%.1f%% net reduction!)\n",
		fmtTok(int64(sav.LogNetTokensSaved)), sav.LogNetSavingsPct)
	fmt.Printf("   Root-Cause Error Recall    : %.1f%% of error/panic/FAIL lines preserved\n", sav.LogAvgErrorRecallPct)
	for i, c := range sav.LogCases {
		if i >= 6 {
			break
		}
		fmt.Printf("     - %-16s %-14s %7s -> %6s tok | Net -%5.1f%% | Recall %5.1f%% (%dms)\n",
			trunc(c.SourceLabel, 16), trunc(c.RepoName, 14), fmtTok(int64(c.RawTokens)),
			fmtTok(int64(c.FilteredTokens+c.MCPOverhead)), c.NetSavingsPct, c.ErrorRecallPct, c.LatencyMs)
	}
	fmt.Printf("--------------------------------------------------------------------------------\n")
	fmt.Printf(" [SUITE 2] Multi-File Repo Exploration vs Context Ranker (%d real sessions):\n", sav.ContextSamples)
	fmt.Printf("   Baseline Session File Reads: %s tokens\n", fmtTok(int64(sav.ContextBaselineTokens)))
	fmt.Printf("   Top-8 Ranked (+MCP ovhd)   : %s tokens\n", fmtTok(int64(sav.ContextAfterTokens)))
	fmt.Printf("   NET EXPLORATION SAVED      : %s tokens (%.1f%% reduction) | Ground-Truth Recall@8: %.1f%%\n",
		fmtTok(int64(sav.ContextNetTokensSaved)), sav.ContextNetSavingsPct, sav.ContextAvgRecallPct)
	for i, c := range sav.ContextCases {
		if i >= 5 {
			break
		}
		fmt.Printf("     - %-12s %-14s read %2d files (%s) -> top-%d (%s) | Net %5.1f%% | Hit %d/%d edited files\n",
			c.SessionID, trunc(c.RepoName, 14), c.ActualFilesRead, fmtTok(int64(c.BaselineReadTokens)),
			c.RankedTopK, fmtTok(int64(c.RankedReadTokens)), c.NetSavingsPct, c.TargetsHitInTopK, c.GroundTruthTargets)
	}
	if sav.Projected30dTotalSaved > 0 {
		fmt.Printf("--------------------------------------------------------------------------------\n")
		fmt.Printf(" [30-DAY PROJECTED ROI ON THIS MACHINE] (Based on measured %.1f%% log compression):\n", sav.LogNetSavingsPct)
		fmt.Printf("   Est. Monthly Net Saved     : ~%s tokens / 30 days (~$%.0f API-equivalent value)\n",
			fmtTok(sav.Projected30dTotalSaved), sav.Projected30dUSD)
	}
}

func printReplayBench(res bench.ReplaySummary) {
	fmt.Printf("================================================================================\n")
	fmt.Printf(" [SUITE 3] STOP-AUDIT REPLAY BENCHMARK (%d real sessions, %dms)\n", res.SamplesTested, res.ElapsedMs)
	fmt.Printf("================================================================================\n")
	fmt.Printf(" Local Go Rules       : Flagged %d/%d (%.1f%%) turns with unverified code edits / deferred items\n",
		res.LocalFlaggedCount, res.SamplesTested, res.LocalFlaggedPct)
	if res.CloudAvailable {
		fmt.Printf(" Decision Model API   : Flagged %d/%d (%.1f%%) | Agreement: %.1f%% | P50=%dms P95=%dms\n",
			res.CloudFlaggedCount, res.SamplesTested, res.CloudFlaggedPct, res.AgreementPct, res.LatencyP50Ms, res.LatencyP95Ms)
	} else {
		fmt.Printf(" Decision Model API   : Local Engine only (`tokgon auth wizard` to add Clef/Jev pool)\n")
	}
	shown := 0
	for _, c := range res.Cases {
		if c.LocalVerdict == "incomplete" || c.CloudVerdict == "incomplete" || shown < 6 {
			fmt.Printf("   [%-10s] %-11s %-16s edits=%d verify=%d -> %s\n",
				strings.ToUpper(c.LocalVerdict), c.Agent, trunc(c.RepoName, 16), c.CodeFilesEdited, c.VerifyCmdsRun, trunc(c.Reason, 60))
			shown++
			if shown >= 8 {
				break
			}
		}
	}
	fmt.Printf("================================================================================\n")
}

func cmdFilterLog(args []string) {
	fs := flag.NewFlagSet("filter-log", flag.ExitOnError)
	filePath := fs.String("file", "", "Path to large log file")
	query := fs.String("query", "", "Optional focus query")
	sessionID := fs.String("session", "", "Optional session ID for telemetry")
	maxLines := fs.Int("max-lines", 80, "Max lines to keep")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	var inlineText string
	if *filePath == "" {
		b, _ := io.ReadAll(os.Stdin)
		inlineText = string(b)
	}
	if *filePath == "" && strings.TrimSpace(inlineText) == "" {
		fmt.Fprintln(os.Stderr, "Usage: tokgon filter-log --file <build.log> [--query '...'] (or pipe via stdin)")
		os.Exit(1)
	}

	_, st, eng := openApp()
	defer st.Close()
	if strings.TrimSpace(*sessionID) == "" {
		_, _ = indexer.SyncAll(st, false)
	}

	res, err := logfilter.Compress(context.Background(), logfilter.Options{
		Text:      inlineText,
		FilePath:  *filePath,
		Query:     *query,
		MaxLines:  *maxLines,
		Source:    "cli",
		SessionID: *sessionID,
	}, eng, st)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Filter failed: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		outJSON(res)
		return
	}
	fmt.Printf("[Tokgon Log Filter: %d -> %d lines | ~%d tokens saved | %dms]\n\n%s\n",
		res.RawLines, res.KeptLines, res.TokensSaved, res.LatencyMs, res.FilteredText)
}

func cmdRankContext(args []string) {
	fs := flag.NewFlagSet("rank-context", flag.ExitOnError)
	repo := fs.String("repo", ".", "Repository path")
	query := fs.String("query", "", "Task or bug query")
	sessionID := fs.String("session", "", "Optional session ID for telemetry")
	topK := fs.Int("top", 8, "Number of top ranked files")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	q := strings.TrimSpace(*query)
	if q == "" && fs.NArg() > 0 {
		q = strings.Join(fs.Args(), " ")
	}
	if q == "" {
		fmt.Fprintln(os.Stderr, "Usage: tokgon rank-context --repo <path> --query \"<bug or task description>\"")
		os.Exit(1)
	}

	_, st, eng := openApp()
	defer st.Close()
	if strings.TrimSpace(*sessionID) == "" {
		_, _ = indexer.SyncAll(st, false)
	}

	res, err := contextrank.RankWithOptions(context.Background(), contextrank.RankOptions{
		RepoRoot:  *repo,
		Query:     q,
		TopK:      *topK,
		SessionID: *sessionID,
	}, eng, st)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Rank failed: %v\n", err)
		os.Exit(1)
	}
	if *asJSON {
		outJSON(res)
		return
	}
	fmt.Printf("[Tokgon Context Ranker | %d candidates -> top %d | ~%d read tokens avoided | %s | %dms]\n",
		res.TotalCandidates, len(res.RankedFiles), res.EstTokensAvoided, res.Provider, res.LatencyMs)
	for i, c := range res.RankedFiles {
		fmt.Printf(" %2d. %-42s (score=%.1f, %d bytes)\n", i+1, c.RelPath, c.CombinedScore, c.FileBytes)
		for _, ln := range c.SampleLines {
			fmt.Printf("      %s\n", ln)
		}
	}
}

func cmdMCP() {
	cfg, st, eng := openApp()
	defer st.Close()
	if err := mcp.ServeStdio(cfg, st, eng); err != nil {
		os.Exit(1)
	}
}

func cmdHook(args []string) {
	if len(args) < 2 {
		_, _ = os.Stdout.Write([]byte(`{}`))
		return
	}
	agent := strings.ToLower(args[0])
	event := strings.ToLower(args[1])
	raw, _ := io.ReadAll(os.Stdin)

	cfg, st, eng := openApp()
	defer st.Close()

	if event != "stop" {
		_, _ = os.Stdout.Write([]byte(`{}`))
		return
	}

	switch agent {
	case "antigravity", "agy":
		_, _ = os.Stdout.Write(gates.HandleAntigravityStop(raw, cfg, st, eng))
	case "claude":
		_, _ = os.Stdout.Write(gates.HandleClaudeStop(raw, cfg, st, eng))
	default:
		_, _ = os.Stdout.Write([]byte(`{}`))
	}
}

func outJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func fmtTok(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "—"
	}
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func printUsage() {
	fmt.Printf(`Tokgon v%s — Open-Source Decision-Driven Token Optimizer & AI Coding Auditor
Supports: Claude Code · Antigravity · Codex CLI | OS: Linux, CentOS, macOS, Windows (0 MB Idle)

Usage:
  tokgon setup [--repo o/r]     Auto-detect & configure installed agents (MCP + Shadow Stop Audit)
  tokgon update [--check]       Self-update binary from GitHub Releases (SHA-256 verified, 0 server)
  tokgon stats [--days 30]      Show real token, cache hit %%, duplicate read & rework breakdown
  tokgon audit [--days 30]      Score workflow efficiency (0-100) & diagnose token leaks
  tokgon dashboard [--port N]   Launch embedded Web Dashboard (prints SSH tunnel hint on CentOS/Linux)
  tokgon rank-context -q "..."  Rank top relevant files in a repo (local scan + Clef/Jev scoring)
  tokgon filter-log --file F    Compress huge noisy build/test logs into root-cause error lines
  tokgon bench replay [-limit]  Run $0 Historical Transcript Replay Benchmark (0 agent quota!)
  tokgon auth [cloudflare|jev]  Configure Cloudflare Clef Free ($0) or TypeSafe Jev API credentials
  tokgon mode [shadow|active|off] Toggle end-of-turn Stop Audit (never blocks shell commands!)
  tokgon doctor                 Verify OS, agents, SQLite store, and live Decision Model API
  tokgon uninstall              Cleanly remove Tokgon integrations (preserving all user configs)
`, config.Version)
}
