package tokgon_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tokgon/internal/bench"
	"tokgon/internal/config"
	"tokgon/internal/contextrank"
	"tokgon/internal/creds"
	"tokgon/internal/decision"
	"tokgon/internal/gates"
	"tokgon/internal/indexer"
	"tokgon/internal/logfilter"
	"tokgon/internal/redact"
	"tokgon/internal/store"
	"tokgon/internal/updater"
)

func TestSecretRedactionAndCap(t *testing.T) {
	raw := "Authorization: Bearer super_secret_token_123456\nCF_API_TOKEN=abcdef1234567890\nkey=sk-proj1234567890abcdefghijklmnop"
	clean := redact.CleanAndTruncate(raw, 4096)
	if strings.Contains(clean, "super_secret_token_123456") || strings.Contains(clean, "abcdef1234567890") || strings.Contains(clean, "sk-proj1234567890") {
		t.Fatalf("expected secrets to be redacted, got: %s", clean)
	}
}

func TestClaudeStreamingMessageIDDedup(t *testing.T) {
	tmp := t.TempDir()
	fp := filepath.Join(tmp, "sess1.jsonl")
	// Simulate 3 streaming lines with identical message.id (thinking, text, tool_use)
	lines := []string{
		`{"type":"user","timestamp":"2026-11-01T10:00:00Z","cwd":"D:\\demo\\app","message":{"role":"user","content":"Fix handler.go"}}`,
		`{"type":"assistant","timestamp":"2026-11-01T10:00:02Z","cwd":"D:\\demo\\app","message":{"id":"msg_same_01","role":"assistant","model":"claude-opus-5-5","content":[{"type":"thinking","thinking":"analyzing..."}],"usage":{"input_tokens":100,"cache_read_input_tokens":5000,"cache_creation_input_tokens":200,"output_tokens":300}}}`,
		`{"type":"assistant","timestamp":"2026-11-01T10:00:03Z","cwd":"D:\\demo\\app","message":{"id":"msg_same_01","role":"assistant","model":"claude-opus-5-5","content":[{"type":"tool_use","name":"Edit","input":{"file_path":"D:\\demo\\app\\handler.go"}}],"usage":{"input_tokens":100,"cache_read_input_tokens":5000,"cache_creation_input_tokens":200,"output_tokens":300}}}`,
		`{"type":"assistant","timestamp":"2026-11-01T10:00:04Z","cwd":"D:\\demo\\app","message":{"id":"msg_same_01","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"Updated handler.go."}],"usage":{"input_tokens":100,"cache_read_input_tokens":5000,"cache_creation_input_tokens":200,"output_tokens":300}}}`,
	}
	if err := os.WriteFile(fp, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(fp)
	rec, ok := indexer.ParseClaudeSession(fp, fi)
	if !ok {
		t.Fatal("expected valid claude session")
	}
	if rec.InputTokens != 100 || rec.CacheReadTokens != 5000 || rec.OutputTokens != 300 {
		t.Fatalf("expected deduplicated tokens 100/5000/300, got %d/%d/%d", rec.InputTokens, rec.CacheReadTokens, rec.OutputTokens)
	}
	if rec.FileEdits != 1 {
		t.Fatalf("expected 1 file edit, got %d", rec.FileEdits)
	}
}

func TestLogFilterCompression(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 400; i++ {
		b.WriteString("2026-12-01T10:00:00Z INFO healthcheck ok worker_pool_status=idle\n")
	}
	b.WriteString("panic: runtime error: invalid memory address or nil pointer dereference\n")
	b.WriteString("  at internal/worker/runner.go:142\n")
	for i := 0; i < 200; i++ {
		b.WriteString("2026-12-01T10:00:05Z DEBUG draining metrics queue\n")
	}
	b.WriteString("FAIL\ttokgon/internal/worker\t0.412s\n")

	res, err := logfilter.Compress(context.Background(), logfilter.Options{
		Text:     b.String(),
		Query:    "worker nil pointer panic",
		MaxLines: 60,
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.TokensSaved <= 1000 {
		t.Fatalf("expected >1000 tokens saved, got %d", res.TokensSaved)
	}
	if !strings.Contains(res.FilteredText, "nil pointer dereference") {
		t.Fatalf("expected root cause panic preserved in filtered output:\n%s", res.FilteredText)
	}
}

func TestStopHookShadowAndMaxOneRetry(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.Open(filepath.Join(tmp, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Create a transcript where code was modified without running build/test
	tp := filepath.Join(tmp, "transcript.jsonl")
	transcript := strings.Join([]string{
		`{"step_index":1,"type":"USER_INPUT","content":"Update service.go and make sure tests pass"}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","input_tokens":500,"output_tokens":120,"tool_calls":[{"name":"edit_file","args":{"Path":"D:/repo/service.go"}}]}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","input_tokens":600,"output_tokens":80,"content":"Done updating service.go!"}`,
	}, "\n")
	_ = os.WriteFile(tp, []byte(transcript), 0o600)

	stdinPayload, _ := json.Marshal(map[string]any{
		"conversationId":     "conv-123",
		"workspacePaths":     []string{"D:/repo"},
		"transcriptPath":     tp,
		"lastUserInput":      "Update service.go and make sure tests pass",
		"terminationReason":  "NO_TOOL_CALL",
		"fullyIdle":          true,
		"continuationActive": false,
		"executionNum":       0,
	})

	// 1. Shadow mode MUST observe only and return decision=""
	shadowCfg := config.DefaultSettings()
	shadowCfg.Mode = config.ModeShadow
	outShadow := gates.HandleAntigravityStop(stdinPayload, shadowCfg, db, nil)
	if string(outShadow) != `{"decision":""}` {
		t.Fatalf("shadow mode must not block stop, got: %s", string(outShadow))
	}

	// 2. Active mode: 1st stop returns decision="continue", 2nd stop for same turn returns decision="" (max 1 retry!)
	activeCfg := config.DefaultSettings()
	activeCfg.Mode = config.ModeActive
	activeCfg.MaxStopRetries = 1

	out1 := gates.HandleAntigravityStop(stdinPayload, activeCfg, db, nil)
	if !strings.Contains(string(out1), `"decision":"continue"`) {
		t.Fatalf("expected 1st active stop to request continue, got: %s", string(out1))
	}
	out2 := gates.HandleAntigravityStop(stdinPayload, activeCfg, db, nil)
	if string(out2) != `{"decision":""}` {
		t.Fatalf("expected 2nd active stop to stop cleanly (max 1 retry cap), got: %s", string(out2))
	}

	// 3. Coexistence guard: ERROR terminationReason must immediately yield to continuity-hook.cjs
	errPayload, _ := json.Marshal(map[string]any{
		"conversationId":    "conv-err",
		"terminationReason": "ERROR",
		"fullyIdle":         true,
	})
	outErr := gates.HandleAntigravityStop(errPayload, activeCfg, db, nil)
	if string(outErr) != `{"decision":""}` {
		t.Fatalf("ERROR termination must yield immediately, got: %s", string(outErr))
	}
}

func TestUpdaterSemVerAndChecksum(t *testing.T) {
	if updater.CompareSemVer("1.2.0", "1.1.0") <= 0 {
		t.Fatal("expected 1.2.0 > 1.1.0")
	}
	if updater.CompareSemVer("1.1.0", "1.1.0-rc.2") <= 0 {
		t.Fatal("expected stable 1.1.0 > prerelease 1.1.0-rc.2")
	}
	cs := "aaa111  tokgon_linux_amd64.tar.gz\nbbb222 *tokgon_windows_amd64.zip\n"
	if got := updater.FindChecksum(cs, "tokgon_linux_amd64.tar.gz"); got != "aaa111" {
		t.Fatalf("unexpected checksum: %s", got)
	}
	if got := updater.FindChecksum(cs, "tokgon_windows_amd64.zip"); got != "bbb222" {
		t.Fatalf("unexpected checksum: %s", got)
	}
}

func TestCodexCumulativeTokenDedupAndContextRank(t *testing.T) {
	tmp := t.TempDir()
	rollout := filepath.Join(tmp, "rollout-2026-12-01.jsonl")
	lines := []string{
		`{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"cx-1","cwd":"D:\\demo\\srv"}}`,
		`{"timestamp":"2026-12-01T10:00:01Z","type":"turn_context","payload":{"model":"gpt-6.1-sol"}}`,
		`{"timestamp":"2026-12-01T10:00:02Z","type":"event_msg","payload":{"type":"task_started"}}`,
		`{"timestamp":"2026-12-01T10:00:05Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":10000,"cached_input_tokens":8000,"output_tokens":200,"reasoning_output_tokens":50}}}}`,
		`{"timestamp":"2026-12-01T10:00:09Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":25000,"cached_input_tokens":22000,"output_tokens":500,"reasoning_output_tokens":120}}}}`,
	}
	_ = os.WriteFile(rollout, []byte(strings.Join(lines, "\n")), 0o600)
	fi, _ := os.Stat(rollout)
	rec, ok := indexer.ParseCodexSession(rollout, fi)
	if !ok {
		t.Fatal("expected valid codex session")
	}
	// Cumulative 25000 total - 22000 cached = 3000 uncached!
	if rec.InputTokens != 3000 || rec.CacheReadTokens != 22000 || rec.OutputTokens != 500 {
		t.Fatalf("expected 3000/22000/500, got %d/%d/%d", rec.InputTokens, rec.CacheReadTokens, rec.OutputTokens)
	}

	// Verify Context Ranker on sample files
	_ = os.WriteFile(filepath.Join(tmp, "auth_jwt.go"), []byte("package main\nfunc VerifyJWTToken(tok string) error { return nil }\n"), 0o600)
	_ = os.WriteFile(filepath.Join(tmp, "styles.css"), []byte("body { background: #000; }\n"), 0o600)
	rk, err := contextrank.Rank(context.Background(), tmp, "JWT token verification bug", 3, nil, nil)
	if err != nil || len(rk.RankedFiles) == 0 || rk.RankedFiles[0].RelPath != "auth_jwt.go" {
		t.Fatalf("expected auth_jwt.go ranked #1, got: %+v (err=%v)", rk, err)
	}
}

func TestSmartPoolRotationAndFailover(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.Open(filepath.Join(tmp, "pool.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := config.DefaultSettings()
	cfg.RotationStrategy = config.StrategyFreeFirst
	cfg.DailyNeuronLimit = 9000

	endpoints := []creds.Endpoint{
		{Name: "jev-backup", Kind: "jev", Secret: "jev-k1", Tier: "backup", Enabled: true},
		{Name: "cf-free-1", Kind: "cloudflare", AccountID: "acc1", Secret: "tok1", Tier: "free", Enabled: true},
		{Name: "cf-free-2", Kind: "cloudflare", AccountID: "acc2", Secret: "tok2", Tier: "free", Enabled: true},
	}

	cf1QuotaHit := false
	var callOrder []string

	pool := decision.NewPoolWithTransport(cfg, db, endpoints, func(ctx context.Context, ep creds.Endpoint, req decision.Request) (decision.Response, error) {
		callOrder = append(callOrder, ep.Name)
		if ep.Name == "cf-free-1" && cf1QuotaHit {
			return decision.Response{}, decision.ErrQuotaReached
		}
		return decision.Response{
			Provider:    ep.Kind,
			Model:       "@cf/cloudflare/clef-flash",
			InputTokens: 50000, // ~172.75 Neurons per call
			Answers:     map[string]decision.Answer{"q": {Prob: 0.9}},
		}, nil
	})

	req := decision.Request{
		State:     "sample state",
		Questions: map[string]decision.Question{"q": {Type: decision.QuestionNoul, Instructions: "ok?"}},
	}

	// Call 1 & Call 2 MUST rotate across cf-free-1 and cf-free-2 (least Neurons used first), NEVER touching jev-backup!
	r1, err := pool.Decide(context.Background(), req)
	if err != nil || !strings.Contains(r1.Provider, "cf-free-1") {
		t.Fatalf("call 1 expected cf-free-1, got %v (err=%v)", r1.Provider, err)
	}
	r2, err := pool.Decide(context.Background(), req)
	if err != nil || !strings.Contains(r2.Provider, "cf-free-2") {
		t.Fatalf("call 2 expected cf-free-2 (wear-leveling), got %v (err=%v)", r2.Provider, err)
	}

	// Now simulate cf-free-1 hitting HTTP 429 daily limit AND cf-free-2 exceeding 9,000 Neurons -> MUST seamlessly failover to jev-backup!
	cf1QuotaHit = true
	db.RecordEndpointSuccess("cf-free-2", 2600000, 9005.0, 45)

	r3, err := pool.Decide(context.Background(), req)
	if err != nil || !strings.Contains(r3.Provider, "jev-backup") {
		t.Fatalf("call 3 expected automatic failover to jev-backup after both free accounts exhausted, got %v (err=%v)", r3.Provider, err)
	}
}

func TestEmpiricalSavingsBenchmarkPortableFixtures(t *testing.T) {
	tmp := t.TempDir()
	db, err := store.Open(filepath.Join(tmp, "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rep, err := bench.RunSavingsBenchmark(context.Background(), config.DefaultSettings(), db, nil, 8)
	if err != nil {
		t.Fatal(err)
	}
	if rep.DataSource != "builtin_portable_fixtures" {
		t.Fatalf("expected builtin_portable_fixtures on empty DB, got %s", rep.DataSource)
	}
	if rep.LogNetSavingsPct < 70.0 || rep.LogAvgErrorRecallPct < 99.0 {
		t.Fatalf("expected >70%% savings and ~100%% error recall, got %.1f%% / %.1f%%", rep.LogNetSavingsPct, rep.LogAvgErrorRecallPct)
	}
}

func TestJevAndClefOpenAPISchemaAndStructuredState(t *testing.T) {
	// 1. Verify TypeSafe Jev OpenAPI v0.2.0: native JSON object state + {"type":"noul","noul":0.94}
	var gotJevStateIsObject bool
	jevSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			t.Errorf("unexpected Jev path: %s", r.URL.Path)
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if _, ok := payload["state"].(map[string]any); ok {
			gotJevStateIsObject = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"model": "jev-latest",
			"answers": {
				"unfinished_tasks": {"type": "noul", "noul": 0.94},
				"tone": {"type": "choice", "choice": "urgent", "confidence": 0.88, "probabilities": {"urgent": 0.88, "calm": 0.12}}
			},
			"usage": {"input_tokens": 140, "output_tokens": 12}
		}`))
	}))
	defer jevSrv.Close()

	jevProv := decision.NewJev("ts_test_key", "jev-latest").WithBaseURL(jevSrv.URL)
	jevResp, err := jevProv.Decide(context.Background(), decision.Request{
		State:    "fallback string",
		StateObj: map[string]any{"user_request": "Fix bug and run tests", "verify_commands_run": 0},
		Questions: map[string]decision.Question{
			"unfinished_tasks": {Type: decision.QuestionNoul, Instructions: "Does `user_request` remain unfinished?"},
			"tone":             {Type: decision.QuestionChoice, Instructions: "Pick tone", Options: []string{"urgent", "calm"}},
		},
	})
	if err != nil {
		t.Fatalf("jev Decide failed: %v", err)
	}
	if !gotJevStateIsObject {
		t.Fatal("expected JevProvider to send native JSON object in `state` when StateObj is provided")
	}
	if jevResp.Answers["unfinished_tasks"].Prob != 0.94 {
		t.Fatalf("expected Jev NoulAnswer {\"noul\":0.94} parsed as Prob=0.94, got %v", jevResp.Answers["unfinished_tasks"].Prob)
	}
	if jevResp.Answers["tone"].Choice != "urgent" {
		t.Fatalf("expected Jev ChoiceAnswer urgent, got %s", jevResp.Answers["tone"].Choice)
	}

	// 2. Verify Cloudflare Clef Workers AI envelope: {"success":true,"result":{"answers":{"urgent":{"p_null":0.91}}}}
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"success": true,
			"result": {
				"answers": {
					"urgent": {"p_null": 0.91}
				},
				"usage": {"prompt_tokens": 210}
			}
		}`))
	}))
	defer cfSrv.Close()

	cfProv := decision.NewCloudflare("acc123", "tok123").WithBaseURL(cfSrv.URL)
	cfResp, err := cfProv.Decide(context.Background(), decision.Request{
		State: "=== chunk_0 ===\npanic: nil pointer",
		Questions: map[string]decision.Question{
			"urgent": {Type: decision.QuestionNoul, Instructions: "Does `chunk_0` contain a panic?"},
		},
	})
	if err != nil {
		t.Fatalf("cloudflare Decide failed: %v", err)
	}
	if cfResp.Answers["urgent"].Prob != 0.91 || cfResp.InputTokens != 210 {
		t.Fatalf("expected Clef p_null=0.91 and tokens=210, got %+v", cfResp)
	}
}

func TestRouterDecisionLogsAndTrafficSummary(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "router_logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := config.DefaultSettings()
	pool := decision.NewPoolWithTransport(cfg, st, []creds.Endpoint{
		{Name: "jev-main", Kind: "jev", Secret: "k1", Tier: "backup", Enabled: true},
	}, func(_ context.Context, ep creds.Endpoint, _ decision.Request) (decision.Response, error) {
		return decision.Response{
			Provider:    "jev",
			Model:       "jev-latest",
			InputTokens: 180,
			Answers:     map[string]decision.Answer{"keep": {Prob: 0.96}},
		}, nil
	})
	eng := decision.NewEngine(cfg, st, pool)

	req := decision.Request{
		Caller: "filter_log",
		State:  "panic: nil pointer in router",
		Questions: map[string]decision.Question{
			"keep": {Type: decision.QuestionNoul, Instructions: "Is there a panic?"},
		},
	}
	// 1st call -> live Jev
	r1, err := eng.Decide(context.Background(), req)
	if err != nil || r1.CacheHit {
		t.Fatalf("expected live call first, got err=%v hit=%v", err, r1.CacheHit)
	}
	// 2nd identical call -> 0ms SQLite cache hit
	r2, err := eng.Decide(context.Background(), req)
	if err != nil || !r2.CacheHit {
		t.Fatalf("expected 0ms cache hit second, got err=%v hit=%v", err, r2.CacheHit)
	}

	sum := st.GetRouterTrafficSummary()
	if sum.TotalCalls != 2 || sum.JevCalls != 1 || sum.CacheHits != 1 || sum.FilterLogCalls != 2 {
		t.Fatalf("unexpected router traffic summary: %+v", sum)
	}
	logs, err := st.GetRecentDecisionLogs(10)
	if err != nil || len(logs) != 2 {
		t.Fatalf("expected 2 decision_logs entries, got %d (err=%v)", len(logs), err)
	}
}
