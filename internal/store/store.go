package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

type SessionRecord struct {
	SessionID          string  `json:"session_id"`
	Agent              string  `json:"agent"` // "claude" | "antigravity"
	IsSubagent         bool    `json:"is_subagent"`
	RepoPath           string  `json:"repo_path"`
	RepoName           string  `json:"repo_name"`
	Model              string  `json:"model"`
	StartedAt          string  `json:"started_at"`
	EndedAt            string  `json:"ended_at"`
	DurationSec        int64   `json:"duration_sec"`
	UserTurns          int     `json:"user_turns"`
	AssistantSteps     int     `json:"assistant_steps"`
	InputTokens        int64   `json:"input_tokens"`
	CacheReadTokens    int64   `json:"cache_read_tokens"`
	CacheWriteTokens   int64   `json:"cache_write_tokens"`
	OutputTokens       int64   `json:"output_tokens"`
	ThinkingTokens     int64   `json:"thinking_tokens"`
	EstAPICostUSD      float64 `json:"est_api_cost_usd"`
	ToolCalls          int     `json:"tool_calls"`
	FileReads          int     `json:"file_reads"`
	UniqueFilesRead    int     `json:"unique_files_read"`
	DuplicateFileReads int     `json:"duplicate_file_reads"`
	FileEdits          int     `json:"file_edits"`
	UniqueFilesEdited  int     `json:"unique_files_edited"`
	ReworkEdits        int     `json:"rework_edits"`
	CommandRuns        int     `json:"command_runs"`
	TestRuns           int     `json:"test_runs"`
	LargeOutputs       int     `json:"large_outputs"`
	LargeOutputTokens  int64   `json:"large_output_tokens"`
	LastUserPrompt     string  `json:"last_user_prompt"`
	StopSummary        string  `json:"stop_summary"`
	SourceFile         string  `json:"source_file"`
	FileMtimeUnix      int64   `json:"file_mtime_unix"`
	FileSizeBytes      int64   `json:"file_size_bytes"`
}

type GateEvent struct {
	ID              int64   `json:"id"`
	CreatedAt       string  `json:"created_at"`
	Agent           string  `json:"agent"`
	SessionID       string  `json:"session_id"`
	RepoPath        string  `json:"repo_path"`
	Mode            string  `json:"mode"`     // "shadow" | "active" | "replay"
	Provider        string  `json:"provider"` // "local" | "clef-flash" | "clef"
	Verdict         string  `json:"verdict"`  // "pass" | "incomplete" | "skip"
	ActionTaken     string  `json:"action_taken"`
	IncompleteProb  float64 `json:"incomplete_prob"`
	MissingTestProb float64 `json:"missing_test_prob"`
	Reason          string  `json:"reason"`
	LatencyMs       int64   `json:"latency_ms"`
	InputTokens     int     `json:"input_tokens"`
	NeuronsUsed     float64 `json:"neurons_used"`
	CacheHit        bool    `json:"cache_hit"`
}

type LogFilterEvent struct {
	ID             int64   `json:"id"`
	CreatedAt      string  `json:"created_at"`
	Source         string  `json:"source"`
	Provider       string  `json:"provider"`
	RawBytes       int     `json:"raw_bytes"`
	FilteredBytes  int     `json:"filtered_bytes"`
	RawTokens      int     `json:"raw_tokens"`
	FilteredTokens int     `json:"filtered_tokens"`
	TokensSaved    int     `json:"tokens_saved"`
	LatencyMs      int64   `json:"latency_ms"`
	NeuronsUsed    float64 `json:"neurons_used"`
}

func Open(dbPath string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS sessions (
	session_id TEXT PRIMARY KEY,
	agent TEXT NOT NULL,
	is_subagent INTEGER NOT NULL DEFAULT 0,
	repo_path TEXT NOT NULL DEFAULT '',
	repo_name TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL DEFAULT '',
	ended_at TEXT NOT NULL DEFAULT '',
	duration_sec INTEGER NOT NULL DEFAULT 0,
	user_turns INTEGER NOT NULL DEFAULT 0,
	assistant_steps INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	thinking_tokens INTEGER NOT NULL DEFAULT 0,
	est_api_cost_usd REAL NOT NULL DEFAULT 0,
	tool_calls INTEGER NOT NULL DEFAULT 0,
	file_reads INTEGER NOT NULL DEFAULT 0,
	unique_files_read INTEGER NOT NULL DEFAULT 0,
	duplicate_file_reads INTEGER NOT NULL DEFAULT 0,
	file_edits INTEGER NOT NULL DEFAULT 0,
	unique_files_edited INTEGER NOT NULL DEFAULT 0,
	rework_edits INTEGER NOT NULL DEFAULT 0,
	command_runs INTEGER NOT NULL DEFAULT 0,
	test_runs INTEGER NOT NULL DEFAULT 0,
	large_outputs INTEGER NOT NULL DEFAULT 0,
	large_output_tokens INTEGER NOT NULL DEFAULT 0,
	last_user_prompt TEXT NOT NULL DEFAULT '',
	stop_summary TEXT NOT NULL DEFAULT '',
	source_file TEXT NOT NULL DEFAULT '',
	file_mtime_unix INTEGER NOT NULL DEFAULT 0,
	file_size_bytes INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_sessions_started ON sessions(started_at);
CREATE INDEX IF NOT EXISTS idx_sessions_agent ON sessions(agent);
CREATE INDEX IF NOT EXISTS idx_sessions_repo ON sessions(repo_name);
CREATE INDEX IF NOT EXISTS idx_sessions_source ON sessions(source_file);

CREATE TABLE IF NOT EXISTS decision_cache (
	cache_key TEXT PRIMARY KEY,
	provider TEXT NOT NULL,
	model TEXT NOT NULL,
	response_json TEXT NOT NULL,
	created_unix INTEGER NOT NULL,
	expires_unix INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS neuron_ledger (
	day_utc TEXT PRIMARY KEY,
	requests INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	neurons_used REAL NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS gate_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at TEXT NOT NULL,
	agent TEXT NOT NULL,
	session_id TEXT NOT NULL,
	repo_path TEXT NOT NULL,
	mode TEXT NOT NULL,
	provider TEXT NOT NULL,
	verdict TEXT NOT NULL,
	action_taken TEXT NOT NULL,
	incomplete_prob REAL NOT NULL DEFAULT 0,
	missing_test_prob REAL NOT NULL DEFAULT 0,
	reason TEXT NOT NULL DEFAULT '',
	latency_ms INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	neurons_used REAL NOT NULL DEFAULT 0,
	cache_hit INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_gate_events_created ON gate_events(created_at);
CREATE INDEX IF NOT EXISTS idx_gate_events_mode ON gate_events(mode);

CREATE TABLE IF NOT EXISTS log_filter_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at TEXT NOT NULL,
	source TEXT NOT NULL,
	provider TEXT NOT NULL,
	raw_bytes INTEGER NOT NULL,
	filtered_bytes INTEGER NOT NULL,
	raw_tokens INTEGER NOT NULL,
	filtered_tokens INTEGER NOT NULL,
	tokens_saved INTEGER NOT NULL,
	latency_ms INTEGER NOT NULL,
	neurons_used REAL NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_log_filter_created ON log_filter_events(created_at);

CREATE TABLE IF NOT EXISTS turn_stop_retries (
	turn_key TEXT PRIMARY KEY,
	retry_count INTEGER NOT NULL DEFAULT 0,
	updated_unix INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS provider_ledger (
	endpoint_name TEXT NOT NULL,
	day_utc TEXT NOT NULL,
	requests INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	neurons_used REAL NOT NULL DEFAULT 0,
	errors INTEGER NOT NULL DEFAULT 0,
	cooldown_until_unix INTEGER NOT NULL DEFAULT 0,
	last_latency_ms INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (endpoint_name, day_utc)
);

CREATE TABLE IF NOT EXISTS decision_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at TEXT NOT NULL,
	caller TEXT NOT NULL DEFAULT 'decide',
	provider TEXT NOT NULL DEFAULT '',
	endpoint_name TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	question_summary TEXT NOT NULL DEFAULT '',
	answer_summary TEXT NOT NULL DEFAULT '',
	input_tokens INTEGER NOT NULL DEFAULT 0,
	neurons_used REAL NOT NULL DEFAULT 0,
	latency_ms INTEGER NOT NULL DEFAULT 0,
	cache_hit INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'ok'
);
CREATE INDEX IF NOT EXISTS idx_decision_logs_created ON decision_logs(created_at);
`
	_, err := s.db.Exec(schema)
	return err
}

func (s *Store) NeedsSync(sourceFile string, mtimeUnix, sizeBytes int64) bool {
	var oldMtime, oldSize int64
	err := s.db.QueryRow(`SELECT file_mtime_unix, file_size_bytes FROM sessions WHERE source_file = ? LIMIT 1`, sourceFile).Scan(&oldMtime, &oldSize)
	if err != nil {
		return true
	}
	return oldMtime != mtimeUnix || oldSize != sizeBytes
}

func (s *Store) UpsertSessionsBatch(recs []SessionRecord) error {
	if len(recs) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`
INSERT INTO sessions (
	session_id, agent, is_subagent, repo_path, repo_name, model,
	started_at, ended_at, duration_sec, user_turns, assistant_steps,
	input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, thinking_tokens,
	est_api_cost_usd, tool_calls, file_reads, unique_files_read, duplicate_file_reads,
	file_edits, unique_files_edited, rework_edits, command_runs, test_runs,
	large_outputs, large_output_tokens, last_user_prompt, stop_summary,
	source_file, file_mtime_unix, file_size_bytes
) VALUES (
	?,?,?,?,?,?, ?,?,?,?,?, ?,?,?,?,?, ?,?,?,?,?, ?,?,?,?,?, ?,?,?,?, ?,?,?
) ON CONFLICT(session_id) DO UPDATE SET
	agent=excluded.agent,
	is_subagent=excluded.is_subagent,
	repo_path=excluded.repo_path,
	repo_name=excluded.repo_name,
	model=excluded.model,
	started_at=excluded.started_at,
	ended_at=excluded.ended_at,
	duration_sec=excluded.duration_sec,
	user_turns=excluded.user_turns,
	assistant_steps=excluded.assistant_steps,
	input_tokens=excluded.input_tokens,
	cache_read_tokens=excluded.cache_read_tokens,
	cache_write_tokens=excluded.cache_write_tokens,
	output_tokens=excluded.output_tokens,
	thinking_tokens=excluded.thinking_tokens,
	est_api_cost_usd=excluded.est_api_cost_usd,
	tool_calls=excluded.tool_calls,
	file_reads=excluded.file_reads,
	unique_files_read=excluded.unique_files_read,
	duplicate_file_reads=excluded.duplicate_file_reads,
	file_edits=excluded.file_edits,
	unique_files_edited=excluded.unique_files_edited,
	rework_edits=excluded.rework_edits,
	command_runs=excluded.command_runs,
	test_runs=excluded.test_runs,
	large_outputs=excluded.large_outputs,
	large_output_tokens=excluded.large_output_tokens,
	last_user_prompt=excluded.last_user_prompt,
	stop_summary=excluded.stop_summary,
	source_file=excluded.source_file,
	file_mtime_unix=excluded.file_mtime_unix,
	file_size_bytes=excluded.file_size_bytes
`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()

	for _, r := range recs {
		sub := 0
		if r.IsSubagent {
			sub = 1
		}
		_, err := stmt.Exec(
			r.SessionID, r.Agent, sub, r.RepoPath, r.RepoName, r.Model,
			r.StartedAt, r.EndedAt, r.DurationSec, r.UserTurns, r.AssistantSteps,
			r.InputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.OutputTokens, r.ThinkingTokens,
			r.EstAPICostUSD, r.ToolCalls, r.FileReads, r.UniqueFilesRead, r.DuplicateFileReads,
			r.FileEdits, r.UniqueFilesEdited, r.ReworkEdits, r.CommandRuns, r.TestRuns,
			r.LargeOutputs, r.LargeOutputTokens, r.LastUserPrompt, r.StopSummary,
			r.SourceFile, r.FileMtimeUnix, r.FileSizeBytes,
		)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetTodayNeurons() (float64, int, int, error) {
	day := time.Now().UTC().Format("2006-01-02")
	var reqs, inTok int
	var neurons float64
	err := s.db.QueryRow(`SELECT requests, input_tokens, neurons_used FROM neuron_ledger WHERE day_utc = ?`, day).Scan(&reqs, &inTok, &neurons)
	if err == sql.ErrNoRows {
		return 0, 0, 0, nil
	}
	return neurons, reqs, inTok, err
}

func (s *Store) AddNeuronUsage(inputTokens int, neurons float64) error {
	day := time.Now().UTC().Format("2006-01-02")
	_, err := s.db.Exec(`
INSERT INTO neuron_ledger (day_utc, requests, input_tokens, neurons_used)
VALUES (?, 1, ?, ?)
ON CONFLICT(day_utc) DO UPDATE SET
	requests = requests + 1,
	input_tokens = input_tokens + excluded.input_tokens,
	neurons_used = neurons_used + excluded.neurons_used
`, day, inputTokens, neurons)
	return err
}

type EndpointLedgerStat struct {
	EndpointName      string  `json:"endpoint_name"`
	Requests          int     `json:"requests"`
	InputTokens       int     `json:"input_tokens"`
	NeuronsUsed       float64 `json:"neurons_used"`
	Errors            int     `json:"errors"`
	CooldownUntilUnix int64   `json:"cooldown_until_unix"`
	LastLatencyMs     int64   `json:"last_latency_ms"`
	LastError         string  `json:"last_error"`
}

func (s *Store) GetTodayEndpointStats() (map[string]EndpointLedgerStat, error) {
	day := time.Now().UTC().Format("2006-01-02")
	out := make(map[string]EndpointLedgerStat)
	rows, err := s.db.Query(`
SELECT endpoint_name, requests, input_tokens, neurons_used, errors, cooldown_until_unix, last_latency_ms, last_error
FROM provider_ledger WHERE day_utc = ?`, day)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var st EndpointLedgerStat
		if err := rows.Scan(&st.EndpointName, &st.Requests, &st.InputTokens, &st.NeuronsUsed, &st.Errors, &st.CooldownUntilUnix, &st.LastLatencyMs, &st.LastError); err == nil {
			out[st.EndpointName] = st
		}
	}
	return out, nil
}

func (s *Store) RecordEndpointSuccess(endpointName string, inputTokens int, neurons float64, latencyMs int64) {
	day := time.Now().UTC().Format("2006-01-02")
	_, _ = s.db.Exec(`
INSERT INTO provider_ledger (endpoint_name, day_utc, requests, input_tokens, neurons_used, cooldown_until_unix, last_latency_ms, last_error)
VALUES (?, ?, 1, ?, ?, 0, ?, '')
ON CONFLICT(endpoint_name, day_utc) DO UPDATE SET
	requests = requests + 1,
	input_tokens = input_tokens + excluded.input_tokens,
	neurons_used = neurons_used + excluded.neurons_used,
	cooldown_until_unix = 0,
	last_latency_ms = CASE WHEN provider_ledger.last_latency_ms = 0 THEN excluded.last_latency_ms ELSE (provider_ledger.last_latency_ms * 7 + excluded.last_latency_ms * 3) / 10 END,
	last_error = ''
`, endpointName, day, inputTokens, neurons, latencyMs)
}

func (s *Store) RecordEndpointCooldown(endpointName string, cooldownUntilUnix int64, errMsg string) {
	day := time.Now().UTC().Format("2006-01-02")
	if len(errMsg) > 200 {
		errMsg = errMsg[:200]
	}
	_, _ = s.db.Exec(`
INSERT INTO provider_ledger (endpoint_name, day_utc, requests, errors, cooldown_until_unix, last_error)
VALUES (?, ?, 0, 1, ?, ?)
ON CONFLICT(endpoint_name, day_utc) DO UPDATE SET
	errors = errors + 1,
	cooldown_until_unix = excluded.cooldown_until_unix,
	last_error = excluded.last_error
`, endpointName, day, cooldownUntilUnix, errMsg)
}

func (s *Store) GetCache(key string) (string, bool) {
	var raw string
	now := time.Now().Unix()
	err := s.db.QueryRow(`SELECT response_json FROM decision_cache WHERE cache_key = ? AND expires_unix > ?`, key, now).Scan(&raw)
	if err != nil {
		return "", false
	}
	return raw, true
}

func (s *Store) PutCache(key, provider, model, responseJSON string, ttl time.Duration) {
	now := time.Now().Unix()
	exp := now + int64(ttl.Seconds())
	_, _ = s.db.Exec(`
INSERT INTO decision_cache (cache_key, provider, model, response_json, created_unix, expires_unix)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(cache_key) DO UPDATE SET
	response_json = excluded.response_json,
	created_unix = excluded.created_unix,
	expires_unix = excluded.expires_unix
`, key, provider, model, responseJSON, now, exp)
}

func (s *Store) RecordGateEvent(ev GateEvent) error {
	hit := 0
	if ev.CacheHit {
		hit = 1
	}
	if ev.CreatedAt == "" {
		ev.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.Exec(`
INSERT INTO gate_events (
	created_at, agent, session_id, repo_path, mode, provider, verdict, action_taken,
	incomplete_prob, missing_test_prob, reason, latency_ms, input_tokens, neurons_used, cache_hit
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, ev.CreatedAt, ev.Agent, ev.SessionID, ev.RepoPath, ev.Mode, ev.Provider, ev.Verdict, ev.ActionTaken,
		ev.IncompleteProb, ev.MissingTestProb, ev.Reason, ev.LatencyMs, ev.InputTokens, ev.NeuronsUsed, hit)
	return err
}

func (s *Store) RecordLogFilterEvent(ev LogFilterEvent) error {
	if ev.CreatedAt == "" {
		ev.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.Exec(`
INSERT INTO log_filter_events (
	created_at, source, provider, raw_bytes, filtered_bytes, raw_tokens, filtered_tokens, tokens_saved, latency_ms, neurons_used
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, ev.CreatedAt, ev.Source, ev.Provider, ev.RawBytes, ev.FilteredBytes, ev.RawTokens, ev.FilteredTokens, ev.TokensSaved, ev.LatencyMs, ev.NeuronsUsed)
	return err
}

func (s *Store) IncrementStopRetry(turnKey string) int {
	now := time.Now().Unix()
	var cnt int
	_ = s.db.QueryRow(`SELECT retry_count FROM turn_stop_retries WHERE turn_key = ?`, turnKey).Scan(&cnt)
	cnt++
	_, _ = s.db.Exec(`
INSERT INTO turn_stop_retries (turn_key, retry_count, updated_unix)
VALUES (?, ?, ?)
ON CONFLICT(turn_key) DO UPDATE SET retry_count = excluded.retry_count, updated_unix = excluded.updated_unix
`, turnKey, cnt, now)
	return cnt
}

type OverviewStats struct {
	TotalSessions       int     `json:"total_sessions"`
	ClaudeSessions      int     `json:"claude_sessions"`
	AntigravitySessions int     `json:"antigravity_sessions"`
	CodexSessions       int     `json:"codex_sessions"`
	TotalUserTurns      int     `json:"total_user_turns"`
	InputTokens         int64   `json:"input_tokens"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheWriteTokens    int64   `json:"cache_write_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	ThinkingTokens      int64   `json:"thinking_tokens"`
	CacheHitRatioPct    float64 `json:"cache_hit_ratio_pct"`
	EstAPICostUSD       float64 `json:"est_api_cost_usd"`
	TotalFileReads      int     `json:"total_file_reads"`
	DuplicateFileReads  int     `json:"duplicate_file_reads"`
	DuplicateReadPct    float64 `json:"duplicate_read_pct"`
	TotalFileEdits      int     `json:"total_file_edits"`
	ReworkEdits         int     `json:"rework_edits"`
	LargeOutputs        int     `json:"large_outputs"`
	LargeOutputTokens   int64   `json:"large_output_tokens"`
	GateChecks          int     `json:"gate_checks"`
	GateFlagged         int     `json:"gate_flagged"`
	LogFilterRuns       int     `json:"log_filter_runs"`
	LogTokensSaved      int64   `json:"log_tokens_saved"`
	TodayNeurons        float64 `json:"today_neurons"`
}

func buildWhere(days int, agent, repo string) (string, []any) {
	var conds []string
	var args []any
	if days > 0 {
		cutoff := time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339)
		conds = append(conds, "started_at >= ?")
		args = append(args, cutoff)
	}
	if agent != "" && agent != "all" {
		conds = append(conds, "agent = ?")
		args = append(args, agent)
	}
	if repo != "" {
		conds = append(conds, "(LOWER(repo_name) LIKE ? OR LOWER(repo_path) LIKE ?)")
		q := "%" + strings.ToLower(repo) + "%"
		args = append(args, q, q)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

func (s *Store) GetOverview(days int, agent, repo string) (OverviewStats, error) {
	var st OverviewStats
	where, args := buildWhere(days, agent, repo)
	q := fmt.Sprintf(`
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN agent='claude' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN agent='antigravity' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN agent='codex' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(user_turns), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(cache_read_tokens), 0),
	COALESCE(SUM(cache_write_tokens), 0),
	COALESCE(SUM(output_tokens), 0),
	COALESCE(SUM(thinking_tokens), 0),
	COALESCE(SUM(est_api_cost_usd), 0),
	COALESCE(SUM(file_reads), 0),
	COALESCE(SUM(duplicate_file_reads), 0),
	COALESCE(SUM(file_edits), 0),
	COALESCE(SUM(rework_edits), 0),
	COALESCE(SUM(large_outputs), 0),
	COALESCE(SUM(large_output_tokens), 0)
FROM sessions %s`, where)

	err := s.db.QueryRow(q, args...).Scan(
		&st.TotalSessions, &st.ClaudeSessions, &st.AntigravitySessions, &st.CodexSessions,
		&st.TotalUserTurns, &st.InputTokens, &st.CacheReadTokens, &st.CacheWriteTokens,
		&st.OutputTokens, &st.ThinkingTokens, &st.EstAPICostUSD,
		&st.TotalFileReads, &st.DuplicateFileReads, &st.TotalFileEdits, &st.ReworkEdits,
		&st.LargeOutputs, &st.LargeOutputTokens,
	)
	if err != nil {
		return st, err
	}
	totalPrompt := st.InputTokens + st.CacheReadTokens + st.CacheWriteTokens
	if totalPrompt > 0 {
		st.CacheHitRatioPct = float64(st.CacheReadTokens) * 100.0 / float64(totalPrompt)
	}
	if st.TotalFileReads > 0 {
		st.DuplicateReadPct = float64(st.DuplicateFileReads) * 100.0 / float64(st.TotalFileReads)
	}

	_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN verdict='incomplete' THEN 1 ELSE 0 END), 0) FROM gate_events WHERE mode IN ('shadow','active')`).Scan(&st.GateChecks, &st.GateFlagged)
	_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(tokens_saved), 0) FROM log_filter_events`).Scan(&st.LogFilterRuns, &st.LogTokensSaved)
	st.TodayNeurons, _, _, _ = s.GetTodayNeurons()
	return st, nil
}

type AgentBreakdown struct {
	Agent            string  `json:"agent"`
	Sessions         int     `json:"sessions"`
	UserTurns        int     `json:"user_turns"`
	InputTokens      int64   `json:"input_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheHitPct      float64 `json:"cache_hit_pct"`
	EstAPICostUSD    float64 `json:"est_api_cost_usd"`
	DuplicateReadPct float64 `json:"duplicate_read_pct"`
	ReworkEdits      int     `json:"rework_edits"`
	LargeOutputs     int     `json:"large_outputs"`
}

func (s *Store) GetAgentBreakdowns(days int, repo string) ([]AgentBreakdown, error) {
	where, args := buildWhere(days, "", repo)
	q := fmt.Sprintf(`
SELECT
	agent,
	COUNT(*),
	COALESCE(SUM(user_turns), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(cache_read_tokens), 0),
	COALESCE(SUM(cache_write_tokens), 0),
	COALESCE(SUM(output_tokens), 0),
	COALESCE(SUM(est_api_cost_usd), 0),
	COALESCE(SUM(file_reads), 0),
	COALESCE(SUM(duplicate_file_reads), 0),
	COALESCE(SUM(rework_edits), 0),
	COALESCE(SUM(large_outputs), 0)
FROM sessions %s
GROUP BY agent
ORDER BY COUNT(*) DESC`, where)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentBreakdown
	for rows.Next() {
		var b AgentBreakdown
		var cw int64
		var reads, dupReads int
		if err := rows.Scan(&b.Agent, &b.Sessions, &b.UserTurns, &b.InputTokens, &b.CacheReadTokens, &cw, &b.OutputTokens, &b.EstAPICostUSD, &reads, &dupReads, &b.ReworkEdits, &b.LargeOutputs); err != nil {
			return nil, err
		}
		tot := b.InputTokens + b.CacheReadTokens + cw
		if tot > 0 {
			b.CacheHitPct = float64(b.CacheReadTokens) * 100.0 / float64(tot)
		}
		if reads > 0 {
			b.DuplicateReadPct = float64(dupReads) * 100.0 / float64(reads)
		}
		out = append(out, b)
	}
	return out, nil
}

type RepoBreakdown struct {
	RepoName           string  `json:"repo_name"`
	RepoPath           string  `json:"repo_path"`
	Sessions           int     `json:"sessions"`
	ClaudeSessions     int     `json:"claude_sessions"`
	AgySessions        int     `json:"agy_sessions"`
	InputTokens        int64   `json:"input_tokens"`
	CacheReadTokens    int64   `json:"cache_read_tokens"`
	OutputTokens       int64   `json:"output_tokens"`
	CacheHitPct        float64 `json:"cache_hit_pct"`
	EstAPICostUSD      float64 `json:"est_api_cost_usd"`
	DuplicateFileReads int     `json:"duplicate_file_reads"`
	ReworkEdits        int     `json:"rework_edits"`
	LargeOutputTokens  int64   `json:"large_output_tokens"`
}

func (s *Store) GetRepoBreakdowns(days int, agent string, limit int) ([]RepoBreakdown, error) {
	if limit <= 0 {
		limit = 20
	}
	where, args := buildWhere(days, agent, "")
	q := fmt.Sprintf(`
SELECT
	CASE WHEN repo_name='' THEN '(general / global)' ELSE repo_name END as rname,
	MAX(repo_path),
	COUNT(*),
	SUM(CASE WHEN agent='claude' THEN 1 ELSE 0 END),
	SUM(CASE WHEN agent='antigravity' THEN 1 ELSE 0 END),
	SUM(input_tokens),
	SUM(cache_read_tokens),
	SUM(cache_write_tokens),
	SUM(output_tokens),
	SUM(est_api_cost_usd),
	SUM(duplicate_file_reads),
	SUM(rework_edits),
	SUM(large_output_tokens)
FROM sessions %s
GROUP BY rname
ORDER BY SUM(input_tokens + output_tokens) DESC
LIMIT %d`, where, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RepoBreakdown
	for rows.Next() {
		var r RepoBreakdown
		var cw int64
		if err := rows.Scan(&r.RepoName, &r.RepoPath, &r.Sessions, &r.ClaudeSessions, &r.AgySessions, &r.InputTokens, &r.CacheReadTokens, &cw, &r.OutputTokens, &r.EstAPICostUSD, &r.DuplicateFileReads, &r.ReworkEdits, &r.LargeOutputTokens); err != nil {
			return nil, err
		}
		tot := r.InputTokens + r.CacheReadTokens + cw
		if tot > 0 {
			r.CacheHitPct = float64(r.CacheReadTokens) * 100.0 / float64(tot)
		}
		out = append(out, r)
	}
	return out, nil
}

type DailyPoint struct {
	Day             string  `json:"day"`
	Sessions        int     `json:"sessions"`
	ClaudeSessions  int     `json:"claude_sessions"`
	AgySessions     int     `json:"agy_sessions"`
	InputTokens     int64   `json:"input_tokens"`
	CacheReadTokens int64   `json:"cache_read_tokens"`
	OutputTokens    int64   `json:"output_tokens"`
	EstAPICostUSD   float64 `json:"est_api_cost_usd"`
}

func (s *Store) GetDailySeries(days int, agent, repo string) ([]DailyPoint, error) {
	where, args := buildWhere(days, agent, repo)
	extra := "started_at != ''"
	if where == "" {
		where = "WHERE " + extra
	} else {
		where += " AND " + extra
	}
	q := fmt.Sprintf(`
SELECT
	SUBSTR(started_at, 1, 10) as d,
	COUNT(*),
	SUM(CASE WHEN agent='claude' THEN 1 ELSE 0 END),
	SUM(CASE WHEN agent='antigravity' THEN 1 ELSE 0 END),
	SUM(input_tokens),
	SUM(cache_read_tokens),
	SUM(output_tokens),
	SUM(est_api_cost_usd)
FROM sessions %s
GROUP BY d
ORDER BY d ASC`, where)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyPoint
	for rows.Next() {
		var p DailyPoint
		if err := rows.Scan(&p.Day, &p.Sessions, &p.ClaudeSessions, &p.AgySessions, &p.InputTokens, &p.CacheReadTokens, &p.OutputTokens, &p.EstAPICostUSD); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (s *Store) GetTopSessions(days int, agent, repo, sortBy string, limit int) ([]SessionRecord, error) {
	if limit <= 0 {
		limit = 25
	}
	orderCol := "(input_tokens + output_tokens) DESC"
	switch sortBy {
	case "recent":
		orderCol = "started_at DESC"
	case "cost":
		orderCol = "est_api_cost_usd DESC"
	case "waste":
		orderCol = "(duplicate_file_reads + rework_edits * 3 + large_outputs * 5) DESC"
	}
	where, args := buildWhere(days, agent, repo)
	q := fmt.Sprintf(`
SELECT
	session_id, agent, is_subagent, repo_path, repo_name, model,
	started_at, ended_at, duration_sec, user_turns, assistant_steps,
	input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, thinking_tokens,
	est_api_cost_usd, tool_calls, file_reads, unique_files_read, duplicate_file_reads,
	file_edits, unique_files_edited, rework_edits, command_runs, test_runs,
	large_outputs, large_output_tokens, last_user_prompt, stop_summary,
	source_file, file_mtime_unix, file_size_bytes
FROM sessions %s
ORDER BY %s
LIMIT %d`, where, orderCol, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionRecord
	for rows.Next() {
		var r SessionRecord
		var sub int
		if err := rows.Scan(
			&r.SessionID, &r.Agent, &sub, &r.RepoPath, &r.RepoName, &r.Model,
			&r.StartedAt, &r.EndedAt, &r.DurationSec, &r.UserTurns, &r.AssistantSteps,
			&r.InputTokens, &r.CacheReadTokens, &r.CacheWriteTokens, &r.OutputTokens, &r.ThinkingTokens,
			&r.EstAPICostUSD, &r.ToolCalls, &r.FileReads, &r.UniqueFilesRead, &r.DuplicateFileReads,
			&r.FileEdits, &r.UniqueFilesEdited, &r.ReworkEdits, &r.CommandRuns, &r.TestRuns,
			&r.LargeOutputs, &r.LargeOutputTokens, &r.LastUserPrompt, &r.StopSummary,
			&r.SourceFile, &r.FileMtimeUnix, &r.FileSizeBytes,
		); err != nil {
			return nil, err
		}
		r.IsSubagent = sub == 1
		out = append(out, r)
	}
	return out, nil
}

func (s *Store) GetRecentGateEvents(limit int) ([]GateEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`
SELECT id, created_at, agent, session_id, repo_path, mode, provider, verdict, action_taken,
       incomplete_prob, missing_test_prob, reason, latency_ms, input_tokens, neurons_used, cache_hit
FROM gate_events
ORDER BY id DESC
LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GateEvent
	for rows.Next() {
		var e GateEvent
		var hit int
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Agent, &e.SessionID, &e.RepoPath, &e.Mode, &e.Provider, &e.Verdict, &e.ActionTaken,
			&e.IncompleteProb, &e.MissingTestProb, &e.Reason, &e.LatencyMs, &e.InputTokens, &e.NeuronsUsed, &hit); err != nil {
			return nil, err
		}
		e.CacheHit = hit == 1
		out = append(out, e)
	}
	return out, nil
}

type DecisionLogRecord struct {
	ID              int64   `json:"id"`
	CreatedAt       string  `json:"created_at"`
	Caller          string  `json:"caller"`
	Provider        string  `json:"provider"`
	EndpointName    string  `json:"endpoint_name"`
	Model           string  `json:"model"`
	QuestionSummary string  `json:"question_summary"`
	AnswerSummary   string  `json:"answer_summary"`
	InputTokens     int     `json:"input_tokens"`
	NeuronsUsed     float64 `json:"neurons_used"`
	LatencyMs       int64   `json:"latency_ms"`
	CacheHit        bool    `json:"cache_hit"`
	Status          string  `json:"status"`
}

type RouterTrafficSummary struct {
	TotalCalls         int     `json:"total_calls"`
	CacheHits          int     `json:"cache_hits"`
	ClefCalls          int     `json:"clef_calls"`
	JevCalls           int     `json:"jev_calls"`
	LocalFallbacks     int     `json:"local_fallbacks"`
	ErrorCalls         int     `json:"error_calls"`
	TotalInputTokens   int64   `json:"total_input_tokens"`
	TotalNeurons       float64 `json:"total_neurons"`
	AvgLiveLatencyMs   int64   `json:"avg_live_latency_ms"`
	FilterLogCalls     int     `json:"filter_log_calls"`
	RankContextCalls   int     `json:"rank_context_calls"`
	AuditAndGateCalls  int     `json:"audit_and_gate_calls"`
	DirectDecideCalls  int     `json:"direct_decide_calls"`
	ResetCountdownSecs int64   `json:"reset_countdown_secs"`
}

func (s *Store) RecordDecisionLog(rec DecisionLogRecord) {
	if rec.CreatedAt == "" {
		rec.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if rec.Caller == "" {
		rec.Caller = "decide"
	}
	hit := 0
	if rec.CacheHit {
		hit = 1
	}
	_, _ = s.db.Exec(`
INSERT INTO decision_logs (
	created_at, caller, provider, endpoint_name, model, question_summary, answer_summary,
	input_tokens, neurons_used, latency_ms, cache_hit, status
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, rec.CreatedAt, rec.Caller, rec.Provider, rec.EndpointName, rec.Model, rec.QuestionSummary, rec.AnswerSummary,
		rec.InputTokens, rec.NeuronsUsed, rec.LatencyMs, hit, rec.Status)
}

func (s *Store) GetRecentDecisionLogs(limit int) ([]DecisionLogRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`
SELECT id, created_at, caller, provider, endpoint_name, model, question_summary, answer_summary,
       input_tokens, neurons_used, latency_ms, cache_hit, status
FROM decision_logs
ORDER BY id DESC
LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DecisionLogRecord
	for rows.Next() {
		var r DecisionLogRecord
		var hit int
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.Caller, &r.Provider, &r.EndpointName, &r.Model,
			&r.QuestionSummary, &r.AnswerSummary, &r.InputTokens, &r.NeuronsUsed, &r.LatencyMs, &hit, &r.Status); err == nil {
			r.CacheHit = hit == 1
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Store) GetAllTimeEndpointStats() (map[string]EndpointLedgerStat, error) {
	out := make(map[string]EndpointLedgerStat)
	rows, err := s.db.Query(`
SELECT endpoint_name, COALESCE(SUM(requests),0), COALESCE(SUM(input_tokens),0), COALESCE(SUM(neurons_used),0),
       COALESCE(SUM(errors),0), COALESCE(MAX(cooldown_until_unix),0), COALESCE(MAX(last_latency_ms),0), COALESCE(MAX(last_error),'')
FROM provider_ledger
GROUP BY endpoint_name`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var st EndpointLedgerStat
		if err := rows.Scan(&st.EndpointName, &st.Requests, &st.InputTokens, &st.NeuronsUsed,
			&st.Errors, &st.CooldownUntilUnix, &st.LastLatencyMs, &st.LastError); err == nil {
			out[st.EndpointName] = st
		}
	}
	return out, nil
}

func (s *Store) GetEndpointCacheHits() map[string]int {
	out := make(map[string]int)
	rows, err := s.db.Query(`SELECT endpoint_name, COUNT(*) FROM decision_logs WHERE cache_hit = 1 AND endpoint_name != '' GROUP BY endpoint_name`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var cnt int
		if err := rows.Scan(&name, &cnt); err == nil {
			out[name] = cnt
		}
	}
	return out
}

func (s *Store) GetRouterTrafficSummary() RouterTrafficSummary {
	var sum RouterTrafficSummary
	nowUTC := time.Now().UTC()
	nextMid := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day()+1, 0, 0, 0, 0, time.UTC)
	sum.ResetCountdownSecs = int64(nextMid.Sub(nowUTC).Seconds())

	_ = s.db.QueryRow(`
SELECT
	COUNT(*),
	COALESCE(SUM(CASE WHEN cache_hit = 1 THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN cache_hit = 0 AND status = 'ok' AND (LOWER(provider) LIKE '%clef%' OR LOWER(provider) LIKE '%cloudflare%') THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN cache_hit = 0 AND status = 'ok' AND LOWER(provider) LIKE '%jev%' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN cache_hit = 0 AND status = 'ok' AND LOWER(provider) LIKE '%local%' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN status != 'ok' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(neurons_used), 0),
	COALESCE(CAST(AVG(CASE WHEN cache_hit = 0 AND latency_ms > 0 THEN latency_ms END) AS INTEGER), 0),
	COALESCE(SUM(CASE WHEN caller = 'filter_log' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN caller = 'rank_context' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN caller IN ('audit', 'stop_gate', 'bench_replay') THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN caller IN ('decide', 'mcp_decide', 'playground', 'doctor', 'health_ping') THEN 1 ELSE 0 END), 0)
FROM decision_logs`).Scan(
		&sum.TotalCalls, &sum.CacheHits, &sum.ClefCalls, &sum.JevCalls, &sum.LocalFallbacks,
		&sum.ErrorCalls, &sum.TotalInputTokens, &sum.TotalNeurons, &sum.AvgLiveLatencyMs,
		&sum.FilterLogCalls, &sum.RankContextCalls, &sum.AuditAndGateCalls, &sum.DirectDecideCalls,
	)

	// Reconcile any earlier provider_ledger counts recorded prior to decision_logs
	if allEp, err := s.GetAllTimeEndpointStats(); err == nil {
		var ledgerClef, ledgerJev int
		var ledgerTok int64
		var ledgerNeurons float64
		for name, ep := range allEp {
			ledgerTok += int64(ep.InputTokens)
			ledgerNeurons += ep.NeuronsUsed
			if strings.Contains(strings.ToLower(name), "jev") {
				ledgerJev += ep.Requests
			} else {
				ledgerClef += ep.Requests
			}
			if ep.LastLatencyMs > 0 && sum.AvgLiveLatencyMs == 0 {
				sum.AvgLiveLatencyMs = ep.LastLatencyMs
			}
		}
		if ledgerJev > sum.JevCalls {
			sum.JevCalls = ledgerJev
		}
		if ledgerClef > sum.ClefCalls {
			sum.ClefCalls = ledgerClef
		}
		if ledgerTok > sum.TotalInputTokens {
			sum.TotalInputTokens = ledgerTok
		}
		if ledgerNeurons > sum.TotalNeurons {
			sum.TotalNeurons = ledgerNeurons
		}
		minTot := sum.CacheHits + sum.ClefCalls + sum.JevCalls + sum.LocalFallbacks + sum.ErrorCalls
		if minTot > sum.TotalCalls {
			diff := minTot - sum.TotalCalls
			sum.TotalCalls = minTot
			sum.AuditAndGateCalls += diff
		}
	}
	return sum
}
