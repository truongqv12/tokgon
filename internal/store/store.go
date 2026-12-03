package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

type SessionRecord struct {
	SessionID          string  `json:"session_id"`
	Agent              string  `json:"agent"` // "claude" | "antigravity" | "codex"
	IsSubagent         bool    `json:"is_subagent"`
	ParentSessionID    string  `json:"parent_session_id,omitempty"`
	WorkerRole         string  `json:"worker_role,omitempty"`
	SessionTitle       string  `json:"session_title,omitempty"`
	TokgonCalls        int     `json:"tokgon_calls"`
	TokgonTokensSaved  int64   `json:"tokgon_tokens_saved,omitempty"`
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
	SessionID      string  `json:"session_id,omitempty"`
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
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(8000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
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
	if err != nil {
		return err
	}
	// Idempotent column migrations for existing databases
	alters := []string{
		`ALTER TABLE sessions ADD COLUMN parent_session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN worker_role TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN session_title TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE sessions ADD COLUMN tokgon_calls INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN tokgon_tokens_saved INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE decision_logs ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE decision_logs ADD COLUMN human_summary TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE decision_logs ADD COLUMN tokens_saved INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE decision_logs ADD COLUMN is_synthetic INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE decision_logs ADD COLUMN raw_tokens INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE decision_logs ADD COLUMN kept_tokens INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE decision_logs ADD COLUMN request_payload TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE decision_logs ADD COLUMN response_payload TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE log_filter_events ADD COLUMN session_id TEXT NOT NULL DEFAULT ''`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_parent ON sessions(parent_session_id)`,
		`CREATE INDEX IF NOT EXISTS idx_decision_logs_session ON decision_logs(session_id)`,
		`DELETE FROM decision_logs WHERE caller IN ('audit', 'health_ping', 'doctor', 'bench', 'bench_replay', 'playground')`,
	}
	for _, stmt := range alters {
		_, _ = s.db.Exec(stmt)
	}
	return nil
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
	session_id, agent, is_subagent, parent_session_id, worker_role, session_title, tokgon_calls, tokgon_tokens_saved,
	repo_path, repo_name, model,
	started_at, ended_at, duration_sec, user_turns, assistant_steps,
	input_tokens, cache_read_tokens, cache_write_tokens, output_tokens, thinking_tokens,
	est_api_cost_usd, tool_calls, file_reads, unique_files_read, duplicate_file_reads,
	file_edits, unique_files_edited, rework_edits, command_runs, test_runs,
	large_outputs, large_output_tokens, last_user_prompt, stop_summary,
	source_file, file_mtime_unix, file_size_bytes
) VALUES (
	?,?,?,?,?,?,?,?, ?,?,?, ?,?,?,?,?, ?,?,?,?,?, ?,?,?,?,?, ?,?,?,?,?, ?,?,?,?, ?,?,?
) ON CONFLICT(session_id) DO UPDATE SET
	agent=excluded.agent,
	is_subagent=CASE WHEN excluded.is_subagent=1 THEN 1 ELSE sessions.is_subagent END,
	parent_session_id=CASE WHEN excluded.parent_session_id!='' THEN excluded.parent_session_id ELSE sessions.parent_session_id END,
	worker_role=CASE WHEN excluded.worker_role!='' THEN excluded.worker_role ELSE sessions.worker_role END,
	session_title=CASE WHEN excluded.session_title!='' THEN excluded.session_title ELSE sessions.session_title END,
	tokgon_calls=excluded.tokgon_calls,
	tokgon_tokens_saved=excluded.tokgon_tokens_saved,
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
			r.SessionID, r.Agent, sub, r.ParentSessionID, r.WorkerRole, r.SessionTitle, r.TokgonCalls, r.TokgonTokensSaved,
			r.RepoPath, r.RepoName, r.Model,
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
	created_at, session_id, source, provider, raw_bytes, filtered_bytes, raw_tokens, filtered_tokens, tokens_saved, latency_ms, neurons_used
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, ev.CreatedAt, ev.SessionID, ev.Source, ev.Provider, ev.RawBytes, ev.FilteredBytes, ev.RawTokens, ev.FilteredTokens, ev.TokensSaved, ev.LatencyMs, ev.NeuronsUsed)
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
		conds = append(conds, "(LOWER(repo_name) LIKE ? OR LOWER(repo_path) LIKE ? OR LOWER(session_id) LIKE ? OR LOWER(parent_session_id) LIKE ? OR LOWER(session_title) LIKE ?)")
		q := "%" + strings.ToLower(repo) + "%"
		args = append(args, q, q, q, q, q)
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
	var sessSaved int64
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(tokgon_tokens_saved), 0) FROM sessions`).Scan(&sessSaved)
	if sessSaved > st.LogTokensSaved {
		st.LogTokensSaved = sessSaved
	}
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
	session_id, agent, is_subagent, parent_session_id, worker_role, session_title, tokgon_calls,
	repo_path, repo_name, model,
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
			&r.SessionID, &r.Agent, &sub, &r.ParentSessionID, &r.WorkerRole, &r.SessionTitle, &r.TokgonCalls,
			&r.RepoPath, &r.RepoName, &r.Model,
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
	SessionID       string  `json:"session_id,omitempty"`
	Caller          string  `json:"caller"`
	Provider        string  `json:"provider"`
	EndpointName    string  `json:"endpoint_name"`
	Model           string  `json:"model"`
	QuestionSummary string  `json:"question_summary"`
	AnswerSummary   string  `json:"answer_summary"`
	HumanSummary    string  `json:"human_summary,omitempty"`
	InputPreview    string  `json:"input_preview,omitempty"`
	OutputPreview   string  `json:"output_preview,omitempty"`
	RawTokens       int     `json:"raw_tokens"`
	KeptTokens      int     `json:"kept_tokens"`
	TokensSaved     int     `json:"tokens_saved"`
	InputTokens     int     `json:"input_tokens"`
	NeuronsUsed     float64 `json:"neurons_used"`
	LatencyMs       int64   `json:"latency_ms"`
	CacheHit        bool    `json:"cache_hit"`
	Status          string  `json:"status"`
	HasPayload      bool    `json:"has_payload"`
	RequestPayload  string  `json:"request_payload,omitempty"`
	ResponsePayload string  `json:"response_payload,omitempty"`
	IsSynthetic     bool    `json:"is_synthetic,omitempty"`
}

type ModelShareItem struct {
	BucketKey      string  `json:"bucket_key"`
	TierKind       string  `json:"tier_kind"` // "clef" | "jev" | "cache" | "local"
	Provider       string  `json:"provider"`
	EndpointName   string  `json:"endpoint_name"`
	Model          string  `json:"model"`
	Calls          int     `json:"calls"`
	SharePct       float64 `json:"share_pct"`
	InputTokens    int64   `json:"input_tokens"`
	RawTokens      int64   `json:"raw_tokens"`
	KeptTokens     int64   `json:"kept_tokens"`
	TokensSaved    int64   `json:"tokens_saved"`
	CompressionPct float64 `json:"compression_pct"`
	NeuronsUsed    float64 `json:"neurons_used"`
	AvgLatencyMs   int64   `json:"avg_latency_ms"`
}

type RouterTrafficSummary struct {
	TotalCalls         int     `json:"total_calls"`
	CacheHits          int     `json:"cache_hits"`
	ClefCalls          int     `json:"clef_calls"`
	JevCalls           int     `json:"jev_calls"`
	LocalFallbacks     int     `json:"local_fallbacks"`
	ErrorCalls         int     `json:"error_calls"`
	ClefSharePct       float64 `json:"clef_share_pct"`
	JevSharePct        float64 `json:"jev_share_pct"`
	CacheSharePct      float64 `json:"cache_share_pct"`
	LocalSharePct      float64 `json:"local_share_pct"`
	TotalInputTokens   int64   `json:"total_input_tokens"`
	TotalRawTokens     int64   `json:"total_raw_tokens"`
	TotalKeptTokens    int64   `json:"total_kept_tokens"`
	TotalTokensSaved   int64   `json:"total_tokens_saved"`
	NetCompressionPct  float64 `json:"net_compression_pct"`
	TotalNeurons       float64 `json:"total_neurons"`
	AvgLiveLatencyMs   int64   `json:"avg_live_latency_ms"`
	FilterLogCalls     int     `json:"filter_log_calls"`
	RankContextCalls   int     `json:"rank_context_calls"`
	AuditAndGateCalls  int     `json:"audit_and_gate_calls"`
	DirectDecideCalls  int     `json:"direct_decide_calls"`
	FilterLogPct       float64 `json:"filter_log_pct"`
	RankContextPct     float64 `json:"rank_context_pct"`
	GatePct            float64 `json:"gate_pct"`
	DecidePct          float64 `json:"decide_pct"`
	ResetCountdownSecs int64   `json:"reset_countdown_secs"`
}

func capPayloadText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "\n... [truncated]"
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
	synth := 0
	if rec.IsSynthetic {
		synth = 1
	}
	reqBody := capPayloadText(rec.RequestPayload, 24000)
	respBody := capPayloadText(rec.ResponsePayload, 24000)
	_, _ = s.db.Exec(`
INSERT INTO decision_logs (
	created_at, session_id, caller, provider, endpoint_name, model,
	question_summary, answer_summary, human_summary,
	raw_tokens, kept_tokens, tokens_saved,
	input_tokens, neurons_used, latency_ms, cache_hit, status, is_synthetic,
	request_payload, response_payload
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, rec.CreatedAt, rec.SessionID, rec.Caller, rec.Provider, rec.EndpointName, rec.Model,
		rec.QuestionSummary, rec.AnswerSummary, rec.HumanSummary,
		rec.RawTokens, rec.KeptTokens, rec.TokensSaved,
		rec.InputTokens, rec.NeuronsUsed, rec.LatencyMs, hit, rec.Status, synth,
		reqBody, respBody)
}

func (s *Store) GetRecentDecisionLogs(limit int) ([]DecisionLogRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`
SELECT id, created_at, session_id, caller, provider, endpoint_name, model,
       question_summary, answer_summary, human_summary,
       raw_tokens, kept_tokens, tokens_saved,
       input_tokens, neurons_used, latency_ms, cache_hit, status,
       request_payload, response_payload
FROM decision_logs
WHERE is_synthetic = 0 AND caller NOT IN ('audit', 'health_ping', 'doctor', 'bench', 'bench_replay', 'playground')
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
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.SessionID, &r.Caller, &r.Provider, &r.EndpointName, &r.Model,
			&r.QuestionSummary, &r.AnswerSummary, &r.HumanSummary,
			&r.RawTokens, &r.KeptTokens, &r.TokensSaved,
			&r.InputTokens, &r.NeuronsUsed, &r.LatencyMs, &hit, &r.Status, &r.RequestPayload, &r.ResponsePayload); err == nil {
			r.CacheHit = hit == 1
			r.HasPayload = r.RequestPayload != "" || r.ResponsePayload != ""
			populateHumanIO(&r)
			if len(r.RequestPayload)+len(r.ResponsePayload) > 20000 {
				r.RequestPayload = ""
				r.ResponsePayload = ""
			}
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Store) GetDecisionLogByID(id int64) (DecisionLogRecord, bool) {
	var r DecisionLogRecord
	var hit int
	err := s.db.QueryRow(`
SELECT id, created_at, session_id, caller, provider, endpoint_name, model,
       question_summary, answer_summary, human_summary,
       raw_tokens, kept_tokens, tokens_saved,
       input_tokens, neurons_used, latency_ms, cache_hit, status,
       request_payload, response_payload
FROM decision_logs
WHERE id = ?
LIMIT 1`, id).Scan(
		&r.ID, &r.CreatedAt, &r.SessionID, &r.Caller, &r.Provider, &r.EndpointName, &r.Model,
		&r.QuestionSummary, &r.AnswerSummary, &r.HumanSummary,
		&r.RawTokens, &r.KeptTokens, &r.TokensSaved,
		&r.InputTokens, &r.NeuronsUsed, &r.LatencyMs, &hit, &r.Status,
		&r.RequestPayload, &r.ResponsePayload,
	)
	if err != nil {
		return r, false
	}
	r.CacheHit = hit == 1
	r.HasPayload = r.RequestPayload != "" || r.ResponsePayload != ""
	populateHumanIO(&r)
	return r, true
}

// ClearRouterLogs purges synthetic/test/old router logs and resets ledger counters so users can run clean live tests.
func (s *Store) ClearRouterLogs() error {
	stmts := []string{
		`DELETE FROM decision_logs`,
		`DELETE FROM log_filter_events`,
		`DELETE FROM gate_events`,
		`DELETE FROM decision_cache`,
		`DELETE FROM neuron_ledger`,
		`UPDATE provider_ledger SET requests = 0, input_tokens = 0, neurons_used = 0, errors = 0, last_error = ''`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// RecordEndpointPing updates diagnostic latency without polluting real request counters.
func (s *Store) RecordEndpointPing(endpointName string, latencyMs int64, errMsg string) {
	if endpointName == "" {
		return
	}
	day := time.Now().UTC().Format("2006-01-02")
	_, _ = s.db.Exec(`
INSERT INTO provider_ledger (endpoint_name, day_utc, requests, input_tokens, neurons_used, errors, cooldown_until_unix, last_latency_ms, last_error)
VALUES (?, ?, 0, 0, 0, 0, 0, ?, ?)
ON CONFLICT(endpoint_name, day_utc) DO UPDATE SET
	last_latency_ms = CASE WHEN excluded.last_latency_ms > 0 THEN excluded.last_latency_ms ELSE provider_ledger.last_latency_ms END,
	last_error = excluded.last_error
`, endpointName, day, latencyMs, errMsg)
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
	rows, err := s.db.Query(`SELECT endpoint_name, COUNT(*) FROM decision_logs WHERE is_synthetic = 0 AND cache_hit = 1 AND endpoint_name != '' GROUP BY endpoint_name`)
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
	COALESCE(SUM(raw_tokens), 0),
	COALESCE(SUM(kept_tokens), 0),
	COALESCE(SUM(tokens_saved), 0),
	COALESCE(SUM(neurons_used), 0),
	COALESCE(CAST(AVG(CASE WHEN cache_hit = 0 AND latency_ms > 0 AND NOT LOWER(provider) LIKE '%local%' THEN latency_ms END) AS INTEGER), 0),
	COALESCE(SUM(CASE WHEN caller = 'filter_log' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN caller = 'rank_context' THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN caller IN ('stop_gate', 'audit_live') THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN caller IN ('decide', 'mcp_decide', 'playground') THEN 1 ELSE 0 END), 0)
FROM decision_logs
WHERE is_synthetic = 0 AND caller NOT IN ('audit', 'health_ping', 'doctor', 'bench', 'bench_replay', 'playground')`).Scan(
		&sum.TotalCalls, &sum.CacheHits, &sum.ClefCalls, &sum.JevCalls, &sum.LocalFallbacks,
		&sum.ErrorCalls, &sum.TotalInputTokens, &sum.TotalRawTokens, &sum.TotalKeptTokens, &sum.TotalTokensSaved, &sum.TotalNeurons, &sum.AvgLiveLatencyMs,
		&sum.FilterLogCalls, &sum.RankContextCalls, &sum.AuditAndGateCalls, &sum.DirectDecideCalls,
	)

	if sum.TotalCalls > 0 {
		denom := float64(sum.TotalCalls)
		sum.ClefSharePct = float64(sum.ClefCalls) * 100.0 / denom
		sum.JevSharePct = float64(sum.JevCalls) * 100.0 / denom
		sum.CacheSharePct = float64(sum.CacheHits) * 100.0 / denom
		sum.LocalSharePct = float64(sum.LocalFallbacks) * 100.0 / denom
		sum.FilterLogPct = float64(sum.FilterLogCalls) * 100.0 / denom
		sum.RankContextPct = float64(sum.RankContextCalls) * 100.0 / denom
		sum.GatePct = float64(sum.AuditAndGateCalls) * 100.0 / denom
		sum.DecidePct = float64(sum.DirectDecideCalls) * 100.0 / denom
	}
	if sum.TotalRawTokens > 0 && sum.TotalTokensSaved > 0 {
		sum.NetCompressionPct = float64(sum.TotalTokensSaved) * 100.0 / float64(sum.TotalRawTokens)
	}
	return sum
}

func classifyTierKind(cacheHit bool, prov string) string {
	if cacheHit {
		return "cache"
	}
	low := strings.ToLower(prov)
	switch {
	case strings.Contains(low, "jev"):
		return "jev"
	case strings.Contains(low, "clef") || strings.Contains(low, "cloudflare"):
		return "clef"
	default:
		return "local"
	}
}

func (s *Store) GetDecisionModelBreakdown() []ModelShareItem {
	rows, err := s.db.Query(`
SELECT
	cache_hit,
	provider,
	endpoint_name,
	model,
	COUNT(*) AS calls,
	COALESCE(SUM(input_tokens), 0),
	COALESCE(SUM(raw_tokens), 0),
	COALESCE(SUM(kept_tokens), 0),
	COALESCE(SUM(tokens_saved), 0),
	COALESCE(SUM(neurons_used), 0),
	COALESCE(CAST(AVG(CASE WHEN latency_ms > 0 THEN latency_ms END) AS INTEGER), 0)
FROM decision_logs
WHERE is_synthetic = 0 AND caller NOT IN ('audit', 'health_ping', 'doctor', 'bench', 'bench_replay', 'playground')
GROUP BY cache_hit, provider, endpoint_name, model
ORDER BY calls DESC, provider ASC`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var items []ModelShareItem
	totalCalls := 0
	for rows.Next() {
		var hit int
		var it ModelShareItem
		if rows.Scan(&hit, &it.Provider, &it.EndpointName, &it.Model, &it.Calls,
			&it.InputTokens, &it.RawTokens, &it.KeptTokens, &it.TokensSaved, &it.NeuronsUsed, &it.AvgLatencyMs) == nil {
			it.TierKind = classifyTierKind(hit == 1, it.Provider)
			shortModel := strings.TrimPrefix(it.Model, "@cf/cloudflare/")
			if hit == 1 {
				it.BucketKey = fmt.Sprintf("SQLite Cache 0ms (%s)", firstNonEmptyStr(it.EndpointName, shortModel))
				it.AvgLatencyMs = 0
			} else if it.TierKind == "local" {
				it.BucketKey = fmt.Sprintf("Local Go (%s)", firstNonEmptyStr(it.Provider, "deterministic"))
			} else if it.EndpointName != "" {
				it.BucketKey = fmt.Sprintf("%s [%s]", firstNonEmptyStr(shortModel, it.Provider), it.EndpointName)
			} else {
				it.BucketKey = firstNonEmptyStr(shortModel, it.Provider)
			}
			if it.RawTokens > 0 && it.TokensSaved > 0 {
				it.CompressionPct = float64(it.TokensSaved) * 100.0 / float64(it.RawTokens)
			}
			totalCalls += it.Calls
			items = append(items, it)
		}
	}
	if totalCalls > 0 {
		for i := range items {
			items[i].SharePct = float64(items[i].Calls) * 100.0 / float64(totalCalls)
		}
	}
	return items
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return "-"
}

type SubagentLink struct {
	ChildSessionID  string
	ParentSessionID string
	WorkerRole      string
	ParentTitle     string
}

func (s *Store) ApplySubagentLinks(links []SubagentLink) error {
	if len(links) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	childStmt, err := tx.Prepare(`
UPDATE sessions
SET is_subagent = 1,
    parent_session_id = ?,
    worker_role = CASE WHEN ? != '' THEN ? ELSE worker_role END
WHERE session_id = ?`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer childStmt.Close()

	parentStmt, err := tx.Prepare(`
UPDATE sessions
SET session_title = CASE WHEN ? != '' THEN ? ELSE session_title END,
    worker_role = CASE WHEN worker_role = '' THEN 'coordinator' ELSE worker_role END
WHERE session_id = ?`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer parentStmt.Close()

	seenParents := make(map[string]string)
	for _, lk := range links {
		if lk.ChildSessionID != "" && lk.ParentSessionID != "" && lk.ChildSessionID != lk.ParentSessionID {
			_, _ = childStmt.Exec(lk.ParentSessionID, lk.WorkerRole, lk.WorkerRole, lk.ChildSessionID)
		}
		if lk.ParentSessionID != "" {
			if lk.ParentTitle != "" || seenParents[lk.ParentSessionID] == "" {
				seenParents[lk.ParentSessionID] = lk.ParentTitle
			}
		}
	}
	for pid, title := range seenParents {
		_, _ = parentStmt.Exec(title, title, pid)
	}

	// Propagate parent's repo_path and repo_name to swarm/subagent workers running in isolated ~/.gemini worktrees
	_, _ = tx.Exec(`
UPDATE sessions
SET repo_path = (SELECT p.repo_path FROM sessions p WHERE p.session_id = sessions.parent_session_id),
    repo_name = (SELECT p.repo_name FROM sessions p WHERE p.session_id = sessions.parent_session_id)
WHERE parent_session_id != '' AND repo_name = ''
  AND EXISTS (SELECT 1 FROM sessions p WHERE p.session_id = sessions.parent_session_id AND p.repo_name != '')`)

	return tx.Commit()
}

// ResolveActiveSessionForPath maps a working directory (including Antigravity swarm worktrees) to the active session_id.
func (s *Store) BackfillUnlinkedDecisionLogs() error {
	_, err := s.db.Exec(`
UPDATE decision_logs
SET session_id = COALESCE((
	SELECT sess.session_id
	FROM sessions sess
	WHERE sess.tokgon_calls > 0
	  AND sess.started_at != ''
	  AND CAST(strftime('%s', decision_logs.created_at) AS INTEGER) >= CAST(strftime('%s', sess.started_at) AS INTEGER) - 15
	  AND CAST(strftime('%s', decision_logs.created_at) AS INTEGER) <= CAST(strftime('%s', sess.ended_at) AS INTEGER) + 120
	ORDER BY sess.is_subagent ASC, ABS(CAST(strftime('%s', decision_logs.created_at) AS INTEGER) - CAST(strftime('%s', sess.started_at) AS INTEGER)) ASC
	LIMIT 1
), '')
WHERE is_synthetic = 0 AND session_id = ''`)
	return err
}

func (s *Store) ResolveActiveSessionForPath(cwd string) string {
	clean := filepath.ToSlash(strings.TrimSpace(cwd))
	if clean == "" {
		return ""
	}
	low := strings.ToLower(clean)

	// 1. Check Antigravity worktree pattern: /.gemini/antigravity/worktrees/<parent-uuid>/<worker-folder>
	if idx := strings.Index(low, "/worktrees/"); idx >= 0 {
		rest := clean[idx+len("/worktrees/"):]
		parts := strings.Split(rest, "/")
		if len(parts) >= 1 && len(parts[0]) >= 20 {
			parentID := "agy:" + parts[0]
			if len(parts) >= 2 && strings.HasPrefix(strings.ToLower(parts[1]), "swarm-") {
				rolePart := parts[1][len("swarm-"):]
				if dash := strings.LastIndex(rolePart, "-"); dash > 0 {
					role := rolePart[:dash]
					var childID string
					if err := s.db.QueryRow(`SELECT session_id FROM sessions WHERE parent_session_id = ? AND worker_role = ? LIMIT 1`, parentID, role).Scan(&childID); err == nil && childID != "" {
						return childID
					}
				}
			}
			return parentID
		}
	}

	// 2. Match most recently updated session in the same repo_path or repo_name (within last 48h preferred)
	cutoff := time.Now().Add(-48 * time.Hour).Unix()
	winClean := filepath.FromSlash(clean)
	baseName := strings.ToLower(filepath.Base(winClean))
	var sid string
	err := s.db.QueryRow(`
SELECT session_id FROM sessions
WHERE (LOWER(repo_path) = LOWER(?) OR LOWER(repo_name) = ?)
  AND file_mtime_unix >= ?
ORDER BY is_subagent ASC, file_mtime_unix DESC
LIMIT 1`, winClean, baseName, cutoff).Scan(&sid)
	if err == nil && sid != "" {
		return sid
	}
	return ""
}

type ActiveConversationItem struct {
	SessionID     string `json:"session_id"`
	RawID         string `json:"raw_id"`
	Agent         string `json:"agent"`
	Title         string `json:"title"`
	RepoName      string `json:"repo_name"`
	MemberCount   int    `json:"member_count"`
	TokgonCalls   int    `json:"tokgon_calls"`
	LastActiveSec int64  `json:"last_active_sec"`
	EndedAt       string `json:"ended_at"`
}

func stripSessionPrefix(sid string) string {
	for _, p := range []string{"agy:", "claude:", "codex:"} {
		if strings.HasPrefix(sid, p) {
			return sid[len(p):]
		}
	}
	return sid
}

func (s *Store) GetRecentActiveConversations(limit int) ([]ActiveConversationItem, error) {
	if limit <= 0 {
		limit = 8
	}
	rows, err := s.db.Query(`
SELECT
	p.session_id,
	p.agent,
	p.session_title,
	p.last_user_prompt,
	p.repo_name,
	p.ended_at,
	p.file_mtime_unix,
	1 + (SELECT COUNT(*) FROM sessions c WHERE c.parent_session_id = p.session_id) AS member_count,
	p.tokgon_calls + COALESCE((SELECT SUM(c.tokgon_calls) FROM sessions c WHERE c.parent_session_id = p.session_id), 0)
	  + (SELECT COUNT(*) FROM decision_logs d WHERE d.is_synthetic = 0 AND (d.session_id = p.session_id OR d.session_id IN (SELECT c2.session_id FROM sessions c2 WHERE c2.parent_session_id = p.session_id))) AS total_tokgon,
	MAX(p.file_mtime_unix, COALESCE((SELECT MAX(c3.file_mtime_unix) FROM sessions c3 WHERE c3.parent_session_id = p.session_id), 0)) AS latest_mtime
FROM sessions p
WHERE p.parent_session_id = '' AND p.is_subagent = 0
ORDER BY latest_mtime DESC
LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	nowUnix := time.Now().Unix()
	var out []ActiveConversationItem
	for rows.Next() {
		var it ActiveConversationItem
		var title, prompt string
		var parentMtime, latestMtime int64
		if err := rows.Scan(&it.SessionID, &it.Agent, &title, &prompt, &it.RepoName, &it.EndedAt, &parentMtime, &it.MemberCount, &it.TokgonCalls, &latestMtime); err != nil {
			continue
		}
		it.RawID = stripSessionPrefix(it.SessionID)
		it.Title = strings.TrimSpace(title)
		if it.Title == "" {
			it.Title = firstCleanLine(prompt, 72)
		}
		if latestMtime > 0 && nowUnix >= latestMtime {
			it.LastActiveSec = nowUnix - latestMtime
		}
		out = append(out, it)
	}
	return out, nil
}

type SessionMemberDetail struct {
	SessionID      string  `json:"session_id"`
	RawID          string  `json:"raw_id"`
	Role           string  `json:"role"`
	IsCoordinator  bool    `json:"is_coordinator"`
	Model          string  `json:"model"`
	StartedAt      string  `json:"started_at"`
	EndedAt        string  `json:"ended_at"`
	AssistantSteps int     `json:"assistant_steps"`
	ToolCalls      int     `json:"tool_calls"`
	FileEdits      int     `json:"file_edits"`
	TestRuns       int     `json:"test_runs"`
	TokgonCalls    int     `json:"tokgon_calls"`
	RouterCalls    int     `json:"router_calls"`
	TokensSaved    int64   `json:"tokens_saved"`
	InputTokens    int64   `json:"input_tokens"`
	CacheRead      int64   `json:"cache_read_tokens"`
	OutputTokens   int64   `json:"output_tokens"`
	EstCostUSD     float64 `json:"est_api_cost_usd"`
	CacheHitPct    float64 `json:"cache_hit_pct"`
	LargeOutputs   int     `json:"large_outputs"`
	LargeTokens    int64   `json:"large_output_tokens"`
	DuplicateReads int     `json:"duplicate_file_reads"`
	ReworkEdits    int     `json:"rework_edits"`
	LastActiveSec  int64   `json:"last_active_sec"`
	LastPrompt     string  `json:"last_prompt"`
	FullPrompt     string  `json:"full_prompt"`
	StopSummary    string  `json:"stop_summary,omitempty"`
}

type InspectedConversation struct {
	Found                       bool                  `json:"found"`
	Query                       string                `json:"query"`
	MatchedSessionID            string                `json:"matched_session_id,omitempty"`
	ParentSessionID             string                `json:"parent_session_id,omitempty"`
	ParentRawID                 string                `json:"parent_raw_id,omitempty"`
	RootSessionID               string                `json:"root_session_id"`
	RawID                       string                `json:"raw_id"`
	Agent                       string                `json:"agent"`
	Title                       string                `json:"title"`
	RootPrompt                  string                `json:"root_prompt,omitempty"`
	RootOutput                  string                `json:"root_output,omitempty"`
	RepoName                    string                `json:"repo_name"`
	RepoPath                    string                `json:"repo_path"`
	Model                       string                `json:"model"`
	StartedAt                   string                `json:"started_at"`
	EndedAt                     string                `json:"ended_at"`
	LastActiveSec               int64                 `json:"last_active_sec"`
	MemberCount                 int                   `json:"member_count"`
	IsUsingTokgon               bool                  `json:"is_using_tokgon"`
	TranscriptTokgonCalls       int                   `json:"transcript_tokgon_calls"`
	LiveRouterCalls             int                   `json:"live_router_calls"`
	GateCalls                   int                   `json:"gate_calls"`
	SessionRawTokens            int64                 `json:"session_raw_tokens"`
	SessionKeptTokens           int64                 `json:"session_kept_tokens"`
	TokensSavedByTokgon         int64                 `json:"tokens_saved_by_tokgon"`
	SessionCompressionPct       float64               `json:"session_compression_pct"`
	LogInterceptPct             float64               `json:"log_intercept_pct"`
	ToolCallAdoptPct            float64               `json:"tool_call_adopt_pct"`
	SessionModelSplit           []ModelShareItem      `json:"session_model_split"`
	UserTurns                   int                   `json:"user_turns"`
	AssistantSteps              int                   `json:"assistant_steps"`
	ToolCalls                   int                   `json:"tool_calls"`
	InputTokens                 int64                 `json:"input_tokens"`
	CacheReadTokens             int64                 `json:"cache_read_tokens"`
	OutputTokens                int64                 `json:"output_tokens"`
	CacheHitPct                 float64               `json:"cache_hit_pct"`
	EstAPICostUSD               float64               `json:"est_api_cost_usd"`
	UnfilteredLargeOutputs      int                   `json:"unfiltered_large_outputs"`
	UnfilteredLargeTokens       int64                 `json:"unfiltered_large_tokens"`
	DuplicateFileReads          int                   `json:"duplicate_file_reads"`
	ReworkEdits                 int                   `json:"rework_edits"`
	PotentialExtraSavingsTokens int64                 `json:"potential_extra_savings_tokens"`
	Members                     []SessionMemberDetail `json:"members"`
	RecentCalls                 []DecisionLogRecord   `json:"recent_calls"`
}

func firstCleanLine(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "<") || strings.HasPrefix(line, "---") {
			continue
		}
		if len(line) > maxLen {
			runes := []rune(line)
			if len(runes) > maxLen {
				return string(runes[:maxLen]) + "…"
			}
		}
		return line
	}
	return ""
}

func (s *Store) InspectConversation(query string) (InspectedConversation, error) {
	q := strings.TrimSpace(query)
	res := InspectedConversation{Query: q}
	if q == "" {
		return res, nil
	}

	raw := stripSessionPrefix(q)
	var matchedID, parentID string
	err := s.db.QueryRow(`
SELECT session_id, parent_session_id
FROM sessions
WHERE session_id = ?
   OR session_id = 'agy:' || ?
   OR session_id = 'claude:' || ?
   OR session_id = 'codex:' || ?
   OR LOWER(session_id) LIKE '%' || LOWER(?) || '%'
ORDER BY CASE WHEN session_id IN (?, 'agy:' || ?, 'claude:' || ?, 'codex:' || ?) THEN 0 ELSE 1 END,
         file_mtime_unix DESC
LIMIT 1`, q, raw, raw, raw, raw, q, raw, raw, raw).Scan(&matchedID, &parentID)
	if err != nil || matchedID == "" {
		return res, nil
	}

	res.Found = true
	res.MatchedSessionID = matchedID
	rootID := matchedID
	if parentID != "" {
		res.ParentSessionID = parentID
		res.ParentRawID = stripSessionPrefix(parentID)
	}
	res.RootSessionID = rootID
	res.RawID = stripSessionPrefix(rootID)

	rows, err := s.db.Query(`
SELECT session_id, agent, is_subagent, parent_session_id, worker_role, session_title, tokgon_calls, tokgon_tokens_saved,
       repo_path, repo_name, model, started_at, ended_at, user_turns, assistant_steps,
       input_tokens, cache_read_tokens, output_tokens, est_api_cost_usd, tool_calls, file_edits, test_runs,
       duplicate_file_reads, rework_edits, large_outputs, large_output_tokens,
       last_user_prompt, stop_summary, file_mtime_unix
FROM sessions
WHERE session_id = ? OR parent_session_id = ?
ORDER BY CASE WHEN session_id = ? THEN 0 ELSE 1 END, worker_role ASC, started_at ASC`, rootID, rootID, rootID)
	if err != nil {
		return res, err
	}
	defer rows.Close()

	nowUnix := time.Now().Unix()
	var latestMtime int64
	var memberIDs []string
	routerCountByMember := make(map[string]int)
	savedByMember := make(map[string]int64)

	var rawMembers []SessionRecord
	for rows.Next() {
		var r SessionRecord
		var sub int
		if err := rows.Scan(&r.SessionID, &r.Agent, &sub, &r.ParentSessionID, &r.WorkerRole, &r.SessionTitle, &r.TokgonCalls, &r.TokgonTokensSaved,
			&r.RepoPath, &r.RepoName, &r.Model, &r.StartedAt, &r.EndedAt, &r.UserTurns, &r.AssistantSteps,
			&r.InputTokens, &r.CacheReadTokens, &r.OutputTokens, &r.EstAPICostUSD, &r.ToolCalls, &r.FileEdits, &r.TestRuns,
			&r.DuplicateFileReads, &r.ReworkEdits, &r.LargeOutputs, &r.LargeOutputTokens,
			&r.LastUserPrompt, &r.StopSummary, &r.FileMtimeUnix); err == nil {
			r.IsSubagent = sub == 1
			rawMembers = append(rawMembers, r)
			memberIDs = append(memberIDs, r.SessionID)
		}
	}
	if len(rawMembers) == 0 {
		res.Found = false
		return res, nil
	}

	// Query router logs & gate events across all member IDs (plus raw UUID fallback)
	placeholders := make([]string, 0, len(memberIDs)*2)
	args := make([]any, 0, len(memberIDs)*2)
	for _, mid := range memberIDs {
		placeholders = append(placeholders, "?", "?")
		args = append(args, mid, stripSessionPrefix(mid))
	}
	inClause := strings.Join(placeholders, ",")

	dRows, err := s.db.Query(fmt.Sprintf(`
SELECT id, created_at, session_id, caller, provider, endpoint_name, model,
       question_summary, answer_summary, human_summary,
       raw_tokens, kept_tokens, tokens_saved,
       input_tokens, neurons_used, latency_ms, cache_hit, status,
       request_payload, response_payload
FROM decision_logs
WHERE is_synthetic = 0 AND session_id IN (%s)
ORDER BY id DESC`, inClause), args...)
	sessionFilterCalls := 0
	modelBucketMap := make(map[string]*ModelShareItem)
	var modelBucketOrder []string
	if err == nil {
		defer dRows.Close()
		for dRows.Next() {
			var d DecisionLogRecord
			var hit int
			if dRows.Scan(&d.ID, &d.CreatedAt, &d.SessionID, &d.Caller, &d.Provider, &d.EndpointName, &d.Model,
				&d.QuestionSummary, &d.AnswerSummary, &d.HumanSummary,
				&d.RawTokens, &d.KeptTokens, &d.TokensSaved,
				&d.InputTokens, &d.NeuronsUsed, &d.LatencyMs, &hit, &d.Status, &d.RequestPayload, &d.ResponsePayload) == nil {
				d.CacheHit = hit == 1
				d.HasPayload = d.RequestPayload != "" || d.ResponsePayload != ""
				populateHumanIO(&d)
				if len(d.RequestPayload)+len(d.ResponsePayload) > 20000 {
					d.RequestPayload = ""
					d.ResponsePayload = ""
				}
				res.LiveRouterCalls++
				res.SessionRawTokens += int64(d.RawTokens)
				res.SessionKeptTokens += int64(d.KeptTokens)
				res.TokensSavedByTokgon += int64(d.TokensSaved)
				if d.Caller == "filter_log" {
					sessionFilterCalls++
				}

				tk := classifyTierKind(d.CacheHit, d.Provider)
				shortM := strings.TrimPrefix(d.Model, "@cf/cloudflare/")
				bKey := firstNonEmptyStr(shortM, d.Provider)
				if d.CacheHit {
					bKey = fmt.Sprintf("SQLite Cache 0ms (%s)", firstNonEmptyStr(d.EndpointName, shortM))
				} else if tk == "local" {
					bKey = fmt.Sprintf("Local Go (%s)", firstNonEmptyStr(d.Provider, "deterministic"))
				} else if d.EndpointName != "" {
					bKey = fmt.Sprintf("%s [%s]", firstNonEmptyStr(shortM, d.Provider), d.EndpointName)
				}
				mb, exists := modelBucketMap[bKey]
				if !exists {
					mb = &ModelShareItem{
						BucketKey:    bKey,
						TierKind:     tk,
						Provider:     d.Provider,
						EndpointName: d.EndpointName,
						Model:        d.Model,
					}
					modelBucketMap[bKey] = mb
					modelBucketOrder = append(modelBucketOrder, bKey)
				}
				mb.Calls++
				mb.InputTokens += int64(d.InputTokens)
				mb.RawTokens += int64(d.RawTokens)
				mb.KeptTokens += int64(d.KeptTokens)
				mb.TokensSaved += int64(d.TokensSaved)
				mb.NeuronsUsed += d.NeuronsUsed

				key := d.SessionID
				if !strings.Contains(key, ":") {
					key = rawMembers[0].Agent + ":" + key
				}
				routerCountByMember[key]++
				savedByMember[key] += int64(d.TokensSaved)
				if len(res.RecentCalls) < 25 {
					res.RecentCalls = append(res.RecentCalls, d)
				}
			}
		}
	}

	if res.LiveRouterCalls > 0 {
		for _, k := range modelBucketOrder {
			mb := modelBucketMap[k]
			mb.SharePct = float64(mb.Calls) * 100.0 / float64(res.LiveRouterCalls)
			if mb.RawTokens > 0 && mb.TokensSaved > 0 {
				mb.CompressionPct = float64(mb.TokensSaved) * 100.0 / float64(mb.RawTokens)
			}
			res.SessionModelSplit = append(res.SessionModelSplit, *mb)
		}
	}

	_ = s.db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM gate_events WHERE session_id IN (%s)`, inClause), args...).Scan(&res.GateCalls)

	var transcriptSavedTotal int64
	for i, r := range rawMembers {
		if i == 0 {
			res.Agent = r.Agent
			res.Title = strings.TrimSpace(r.SessionTitle)
			if res.Title == "" {
				res.Title = firstCleanLine(r.LastUserPrompt, 80)
			}
			res.RootPrompt = r.LastUserPrompt
			res.RootOutput = r.StopSummary
			res.RepoName = r.RepoName
			res.RepoPath = r.RepoPath
			res.Model = r.Model
			res.StartedAt = r.StartedAt
			res.EndedAt = r.EndedAt
		} else {
			if res.RepoName == "" && r.RepoName != "" {
				res.RepoName = r.RepoName
				res.RepoPath = r.RepoPath
			}
			if r.EndedAt > res.EndedAt {
				res.EndedAt = r.EndedAt
			}
		}
		if r.FileMtimeUnix > latestMtime {
			latestMtime = r.FileMtimeUnix
		}

		res.TranscriptTokgonCalls += r.TokgonCalls
		transcriptSavedTotal += r.TokgonTokensSaved
		res.UserTurns += r.UserTurns
		res.AssistantSteps += r.AssistantSteps
		res.ToolCalls += r.ToolCalls
		res.InputTokens += r.InputTokens
		res.CacheReadTokens += r.CacheReadTokens
		res.OutputTokens += r.OutputTokens
		res.EstAPICostUSD += r.EstAPICostUSD
		res.UnfilteredLargeOutputs += r.LargeOutputs
		res.UnfilteredLargeTokens += r.LargeOutputTokens
		res.DuplicateFileReads += r.DuplicateFileReads
		res.ReworkEdits += r.ReworkEdits

		role := r.WorkerRole
		if role == "" {
			if i == 0 {
				if len(rawMembers) > 1 {
					role = "coordinator"
				} else {
					role = "main"
				}
			} else {
				role = "subagent"
			}
		}
		memHit := 0.0
		if r.InputTokens+r.CacheReadTokens > 0 {
			memHit = float64(r.CacheReadTokens) * 100.0 / float64(r.InputTokens+r.CacheReadTokens)
		}
		activeSec := int64(0)
		if r.FileMtimeUnix > 0 && nowUnix >= r.FileMtimeUnix {
			activeSec = nowUnix - r.FileMtimeUnix
		}
		memSaved := savedByMember[r.SessionID]
		if r.TokgonTokensSaved > memSaved {
			memSaved = r.TokgonTokensSaved
		}
		res.Members = append(res.Members, SessionMemberDetail{
			SessionID:      r.SessionID,
			RawID:          stripSessionPrefix(r.SessionID),
			Role:           role,
			IsCoordinator:  i == 0,
			Model:          r.Model,
			StartedAt:      r.StartedAt,
			EndedAt:        r.EndedAt,
			AssistantSteps: r.AssistantSteps,
			ToolCalls:      r.ToolCalls,
			FileEdits:      r.FileEdits,
			TestRuns:       r.TestRuns,
			TokgonCalls:    r.TokgonCalls,
			RouterCalls:    routerCountByMember[r.SessionID],
			TokensSaved:    memSaved,
			InputTokens:    r.InputTokens,
			CacheRead:      r.CacheReadTokens,
			OutputTokens:   r.OutputTokens,
			EstCostUSD:     r.EstAPICostUSD,
			CacheHitPct:    memHit,
			LargeOutputs:   r.LargeOutputs,
			LargeTokens:    r.LargeOutputTokens,
			DuplicateReads: r.DuplicateFileReads,
			ReworkEdits:    r.ReworkEdits,
			LastActiveSec:  activeSec,
			LastPrompt:     firstCleanLine(r.LastUserPrompt, 90),
			FullPrompt:     r.LastUserPrompt,
			StopSummary:    r.StopSummary,
		})
	}
	if transcriptSavedTotal > res.TokensSavedByTokgon {
		res.TokensSavedByTokgon = transcriptSavedTotal
	}

	res.MemberCount = len(rawMembers)
	if latestMtime > 0 && nowUnix >= latestMtime {
		res.LastActiveSec = nowUnix - latestMtime
	}
	if res.InputTokens+res.CacheReadTokens > 0 {
		res.CacheHitPct = float64(res.CacheReadTokens) * 100.0 / float64(res.InputTokens+res.CacheReadTokens)
	}
	res.IsUsingTokgon = res.TranscriptTokgonCalls > 0 || res.LiveRouterCalls > 0 || res.GateCalls > 0
	if res.SessionRawTokens > 0 && res.TokensSavedByTokgon > 0 {
		res.SessionCompressionPct = float64(res.TokensSavedByTokgon) * 100.0 / float64(res.SessionRawTokens)
	}
	if sessionFilterCalls+res.UnfilteredLargeOutputs > 0 {
		res.LogInterceptPct = float64(sessionFilterCalls) * 100.0 / float64(sessionFilterCalls+res.UnfilteredLargeOutputs)
	}
	effCalls := res.TranscriptTokgonCalls
	if res.LiveRouterCalls > effCalls {
		effCalls = res.LiveRouterCalls
	}
	if res.ToolCalls > 0 && effCalls > 0 {
		res.ToolCallAdoptPct = float64(effCalls) * 100.0 / float64(res.ToolCalls)
	}
	res.PotentialExtraSavingsTokens = int64(float64(res.UnfilteredLargeTokens)*0.75) + int64(res.DuplicateFileReads)*900 + int64(res.ReworkEdits)*1200

	return res, nil
}

type TranscriptTokgonEvent struct {
	SessionID    string
	CreatedAt    string
	Caller       string
	InputCommand string
	OutputText   string
	TokensSaved  int
}

var (
	cliQueryFlagRe = regexp.MustCompile(`--query\s+(?:"([^"]+)"|'([^']+)'|(\S+))`)
	cliRepoFlagRe  = regexp.MustCompile(`--repo\s+(?:"([^"]+)"|'([^']+)'|(\S+))`)
	cliFileFlagRe  = regexp.MustCompile(`--file\s+(?:"([^"]+)"|'([^']+)'|(\S+))`)
	rankHeaderRe   = regexp.MustCompile(`\|\s*(\d+)\s+candidates\s*->\s*top\s+(\d+)`)
	rankedLineRe   = regexp.MustCompile(`(?m)^\s*\d+\.\s+(\S+)\s+\(score=([0-9.]+)(?:,\s*prob=([0-9.]+)%?)?,\s*(\d+)\s+bytes\)`)
	filterHdrRe    = regexp.MustCompile(`(\d+)\s*->\s*(\d+)\s+lines`)
	storeXMLTagRe  = regexp.MustCompile(`(?is)<(CONTEXT_SUMMARY|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|EPHEMERAL_MESSAGE|TASK_NOTIFICATION)\b[^>]*>.*?</(CONTEXT_SUMMARY|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|EPHEMERAL_MESSAGE|TASK_NOTIFICATION)>`)
)

func firstFlagMatch(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	for i := 1; i < len(m); i++ {
		if m[i] != "" {
			return m[i]
		}
	}
	return ""
}

func cleanPromptTags(raw string) string {
	s := storeXMLTagRe.ReplaceAllString(raw, "")
	if idx := strings.LastIndex(s, "<USER_REQUEST>"); idx >= 0 {
		s = s[idx+len("<USER_REQUEST>"):]
		if end := strings.Index(s, "</USER_REQUEST>"); end >= 0 {
			s = s[:end]
		}
	}
	s = strings.ReplaceAll(s, "<USER_REQUEST>", "")
	s = strings.ReplaceAll(s, "</USER_REQUEST>", "")
	return strings.TrimSpace(s)
}

func (s *Store) BackfillTranscriptTokgonEvents(evs []TranscriptTokgonEvent) error {
	for _, ev := range evs {
		if ev.CreatedAt == "" || ev.OutputText == "" {
			continue
		}
		var rowID int64
		err := s.db.QueryRow(`
SELECT id FROM decision_logs
WHERE is_synthetic = 0
  AND request_payload = ''
  AND caller = ?
  AND ABS(CAST(strftime('%s', created_at) AS INTEGER) - CAST(strftime('%s', ?) AS INTEGER)) <= 30
ORDER BY ABS(CAST(strftime('%s', created_at) AS INTEGER) - CAST(strftime('%s', ?) AS INTEGER)) ASC
LIMIT 1`, ev.Caller, ev.CreatedAt, ev.CreatedAt).Scan(&rowID)
		if err != nil || rowID <= 0 {
			continue
		}

		q := firstFlagMatch(cliQueryFlagRe, ev.InputCommand)
		repo := firstFlagMatch(cliRepoFlagRe, ev.InputCommand)
		fp := firstFlagMatch(cliFileFlagRe, ev.InputCommand)

		reqMap := map[string]any{
			"workflow": ev.Caller,
			"command":  ev.InputCommand,
		}
		respMap := map[string]any{
			"filtered_output": ev.OutputText,
		}
		var rawTok, keptTok int
		var human string

		if ev.Caller == "rank_context" {
			reqMap["query"] = q
			reqMap["repo_root"] = repo
			var totalCands, topK int
			if hm := rankHeaderRe.FindStringSubmatch(ev.OutputText); len(hm) == 3 {
				totalCands, _ = strconv.Atoi(hm[1])
				topK, _ = strconv.Atoi(hm[2])
			}
			reqMap["total_candidates"] = totalCands
			matches := rankedLineRe.FindAllStringSubmatch(ev.OutputText, -1)
			var rankedList []map[string]any
			var keptBytes int
			for _, rm := range matches {
				sc, _ := strconv.ParseFloat(rm[2], 64)
				fb, _ := strconv.Atoi(rm[4])
				keptBytes += fb
				item := map[string]any{
					"path":       rm[1],
					"score":      sc,
					"file_bytes": fb,
				}
				if rm[3] != "" {
					if pr, err := strconv.ParseFloat(rm[3], 64); err == nil {
						item["semantic_prob"] = pr / 100.0
					}
				}
				rankedList = append(rankedList, item)
			}
			keptTok = keptBytes / 4
			rawTok = keptTok + ev.TokensSaved
			savPct := 0.0
			if rawTok > 0 && ev.TokensSaved > 0 {
				savPct = float64(ev.TokensSaved) * 100.0 / float64(rawTok)
			}
			respMap["ranking_result"] = map[string]any{
				"total_candidates":   totalCands,
				"selected_top_k":     topK,
				"raw_pool_tokens":    rawTok,
				"kept_top_k_tokens":  keptTok,
				"est_tokens_avoided": ev.TokensSaved,
				"savings_pct":        savPct,
				"ranked_files":       rankedList,
			}
			human = fmt.Sprintf("%d -> top %d files (-%d tok)", totalCands, topK, ev.TokensSaved)
		} else if ev.Caller == "filter_log" {
			reqMap["source"] = fp
			reqMap["query"] = q
			var rawL, keptL int
			if fm := filterHdrRe.FindStringSubmatch(ev.OutputText); len(fm) == 3 {
				rawL, _ = strconv.Atoi(fm[1])
				keptL, _ = strconv.Atoi(fm[2])
			}
			keptTok = len(ev.OutputText) / 4
			rawTok = keptTok + ev.TokensSaved
			respMap["compression_result"] = map[string]any{
				"raw_lines":        rawL,
				"kept_lines":       keptL,
				"raw_tokens":       rawTok,
				"kept_tokens":      keptTok,
				"tokens_saved":     ev.TokensSaved,
				"filtered_preview": ev.OutputText,
			}
			human = fmt.Sprintf("%d -> %d lines (-%d tok)", rawL, keptL, ev.TokensSaved)
		}

		reqBytes, _ := json.MarshalIndent(reqMap, "", "  ")
		respBytes, _ := json.MarshalIndent(respMap, "", "  ")
		_, _ = s.db.Exec(`
UPDATE decision_logs
SET session_id = CASE WHEN session_id = '' THEN ? ELSE session_id END,
    human_summary = CASE WHEN human_summary = '' AND ? != '' THEN ? ELSE human_summary END,
    raw_tokens = CASE WHEN raw_tokens = 0 THEN ? ELSE raw_tokens END,
    kept_tokens = CASE WHEN kept_tokens = 0 THEN ? ELSE kept_tokens END,
    tokens_saved = CASE WHEN tokens_saved = 0 THEN ? ELSE tokens_saved END,
    request_payload = ?,
    response_payload = ?
WHERE id = ?`,
			ev.SessionID, human, human, rawTok, keptTok, ev.TokensSaved, string(reqBytes), string(respBytes), rowID)
	}
	return nil
}

func shortRunes(s string, max int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

func formatModelAnswersSummary(ansMap map[string]any, caller string) string {
	if len(ansMap) == 0 {
		return ""
	}
	if caller == "stop_gate" {
		extractPct := func(k string) string {
			m, ok := ansMap[k].(map[string]any)
			if !ok {
				return ""
			}
			p, _ := m["prob"].(float64)
			return fmt.Sprintf("%.1f%%", p*100)
		}
		var parts []string
		if v := extractPct("unfinished_tasks"); v != "" {
			parts = append(parts, "unfinished="+v)
		}
		if v := extractPct("unverified_code_edits"); v != "" {
			parts = append(parts, "unverified="+v)
		}
		if v := extractPct("stopped_on_error"); v != "" {
			parts = append(parts, "error="+v)
		}
		if len(parts) > 0 {
			return strings.Join(parts, " · ")
		}
	}

	type kv struct {
		k    string
		prob float64
		txt  string
	}
	var items []kv
	for k, rawV := range ansMap {
		m, ok := rawV.(map[string]any)
		if !ok {
			continue
		}
		if ch, _ := m["choice"].(string); ch != "" {
			conf, _ := m["confidence"].(float64)
			items = append(items, kv{k: k, prob: conf, txt: fmt.Sprintf("%s=%s (%.0f%%)", k, ch, conf*100)})
		} else if sc, _ := m["score"].(float64); sc > 0 {
			items = append(items, kv{k: k, prob: sc, txt: fmt.Sprintf("%s=%.2f", k, sc)})
		} else {
			p, _ := m["prob"].(float64)
			items = append(items, kv{k: k, prob: p, txt: fmt.Sprintf("%s=%.1f%%", k, p*100)})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].prob != items[j].prob {
			return items[i].prob > items[j].prob
		}
		return items[i].k < items[j].k
	})
	maxShow := 2
	if len(items) == 3 {
		maxShow = 3
	}
	var out []string
	for i := 0; i < len(items) && i < maxShow; i++ {
		out = append(out, items[i].txt)
	}
	if len(items) > maxShow {
		out = append(out, fmt.Sprintf("+%d", len(items)-maxShow))
	}
	return strings.Join(out, " · ")
}

func populateHumanIO(r *DecisionLogRecord) {
	if r == nil {
		return
	}
	var req map[string]any
	var resp map[string]any
	if r.RequestPayload != "" {
		_ = json.Unmarshal([]byte(r.RequestPayload), &req)
	}
	if r.ResponsePayload != "" {
		_ = json.Unmarshal([]byte(r.ResponsePayload), &resp)
	}

	if strings.HasPrefix(strings.ToLower(r.Provider), "local") {
		r.InputPreview = "Không gọi Clef/Jev (lọc nội bộ trên máy)"
		r.OutputPreview = firstNonEmptyStr(r.HumanSummary, r.AnswerSummary)
		return
	}

	var sentQuestions map[string]any
	var stateObj map[string]any
	if wr, ok := req["wire_request"].(map[string]any); ok {
		sentQuestions, _ = wr["questions"].(map[string]any)
		stateObj, _ = wr["state"].(map[string]any)
	}
	if sm, ok := req["sent_to_model"].(map[string]any); ok {
		if len(sentQuestions) == 0 {
			sentQuestions, _ = sm["questions"].(map[string]any)
		}
		if stateObj == nil {
			stateObj, _ = sm["state_obj"].(map[string]any)
		}
	}
	if len(sentQuestions) == 0 {
		sentQuestions, _ = req["questions"].(map[string]any)
	}
	if stateObj == nil {
		stateObj, _ = req["state_obj"].(map[string]any)
	}

	qCnt := len(sentQuestions)
	qType := "noul"
	firstInstr := ""
	if qCnt > 0 {
		var keys []string
		for k := range sentQuestions {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if qm, ok := sentQuestions[keys[0]].(map[string]any); ok {
			if tp, _ := qm["type"].(string); tp != "" {
				qType = tp
			}
			firstInstr, _ = qm["instructions"].(string)
		}
	}

	ansMap, _ := resp["model_answers"].(map[string]any)
	ansSummary := formatModelAnswersSummary(ansMap, r.Caller)

	switch r.Caller {
	case "rank_context":
		q, _ := req["query"].(string)
		if q == "" && stateObj != nil {
			q, _ = stateObj["task_query"].(string)
		}
		if qCnt > 0 {
			r.InputPreview = fmt.Sprintf("[%dx %s] state: %d file + query \"%s\"", qCnt, qType, qCnt, shortRunes(q, 38))
		} else if q != "" {
			r.InputPreview = fmt.Sprintf("state: query \"%s\"", shortRunes(q, 48))
		} else {
			r.InputPreview = r.QuestionSummary
		}
		r.OutputPreview = firstNonEmptyStr(ansSummary, r.AnswerSummary, r.HumanSummary)

	case "filter_log":
		src, _ := req["source"].(string)
		srcBase := filepath.Base(src)
		if srcBase == "." || srcBase == "" {
			srcBase = "stdin"
		}
		if qCnt > 0 {
			r.InputPreview = fmt.Sprintf("[%dx %s] state: %d đoạn log (%s)", qCnt, qType, qCnt, srcBase)
		} else {
			r.InputPreview = firstNonEmptyStr(r.QuestionSummary, srcBase)
		}
		r.OutputPreview = firstNonEmptyStr(ansSummary, r.AnswerSummary, r.HumanSummary)

	case "stop_gate":
		edCnt := 0
		verCnt := 0
		if stateObj != nil {
			if ef, ok := stateObj["edited_code_files"].([]any); ok {
				edCnt = len(ef)
			}
			if vc, ok := stateObj["verify_commands_run"].(float64); ok {
				verCnt = int(vc)
			}
		}
		if qCnt > 0 {
			r.InputPreview = fmt.Sprintf("[%dx %s] state: user_request + assistant_reply (%d file, %d test)", qCnt, qType, edCnt, verCnt)
		} else {
			r.InputPreview = fmt.Sprintf("[3x noul] state: %s", r.QuestionSummary)
		}
		r.OutputPreview = firstNonEmptyStr(ansSummary, r.AnswerSummary, r.HumanSummary)

	default:
		if qCnt > 0 && firstInstr != "" {
			r.InputPreview = fmt.Sprintf("[%dx %s] \"%s\"", qCnt, qType, shortRunes(firstInstr, 52))
		} else {
			stTxt, _ := req["state"].(string)
			r.InputPreview = firstNonEmptyStr(shortRunes(stTxt, 56), r.QuestionSummary)
		}
		r.OutputPreview = firstNonEmptyStr(ansSummary, r.AnswerSummary, r.HumanSummary)
	}
}
