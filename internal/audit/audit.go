package audit

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"tokgon/internal/decision"
	"tokgon/internal/store"
)

type DimensionScore struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Score   int    `json:"score"` // 0..100
	Metric  string `json:"metric"`
	Finding string `json:"finding"`
}

type SessionFinding struct {
	SessionID          string `json:"session_id"`
	Agent              string `json:"agent"`
	RepoName           string `json:"repo_name"`
	StartedAt          string `json:"started_at"`
	UncachedTokens     int64  `json:"uncached_tokens"`
	DuplicateReads     int    `json:"duplicate_reads"`
	ReworkEdits        int    `json:"rework_edits"`
	LargeOutputs       int    `json:"large_outputs"`
	UnverifiedCodeEdit bool   `json:"unverified_code_edit"`
	Diagnosis          string `json:"diagnosis"`
}

type SavingsROI struct {
	LiveCalls              int     `json:"live_calls"`
	LiveNetTokensSaved     int64   `json:"live_net_tokens_saved"`
	LiveSavedUSD           float64 `json:"live_saved_usd"`
	RecoverableLogTokens   int64   `json:"recoverable_log_tokens"`
	RecoverableReadTokens  int64   `json:"recoverable_read_tokens"`
	RecoverableTotalTokens int64   `json:"recoverable_total_tokens"`
	RecoverableEstUSD      float64 `json:"recoverable_est_usd"`
}

type Report struct {
	GeneratedAt       string           `json:"generated_at"`
	WindowDays        int              `json:"window_days"`
	RepoFilter        string           `json:"repo_filter,omitempty"`
	OverallScore      int              `json:"overall_score"`
	Grade             string           `json:"grade"`
	SessionsAnalyzed  int              `json:"sessions_analyzed"`
	Dimensions        []DimensionScore `json:"dimensions"`
	Savings           SavingsROI       `json:"savings"`
	Recommendations   []string         `json:"recommendations"`
	WorstSessions     []SessionFinding `json:"worst_sessions"`
	ClefAuditVerdict  string           `json:"clef_audit_verdict,omitempty"`
}

// Generate analyzes real coding sessions to audit HOW the developer & AI agents are working and where tokens leak.
func Generate(ctx context.Context, st *store.Store, eng *decision.Engine, days int, agent, repo string) (Report, error) {
	ov, err := st.GetOverview(days, agent, repo)
	if err != nil {
		return Report{}, err
	}
	sessions, err := st.GetTopSessions(days, agent, repo, "waste", 80)
	if err != nil {
		return Report{}, err
	}

	rep := Report{
		GeneratedAt:      time.Now().UTC().Format(time.RFC3339),
		WindowDays:       days,
		RepoFilter:       repo,
		SessionsAnalyzed: ov.TotalSessions,
	}
	if ov.TotalSessions == 0 {
		rep.OverallScore = 100
		rep.Grade = "A"
		return rep, nil
	}

	// 1. Prompt Cache Efficiency (0..100)
	cacheScore := clampScore(int(math.Round(ov.CacheHitRatioPct * 1.05)))
	cacheFinding := "Strong Prompt Cache reuse — keeping a stable model per session is paying off."
	if ov.CacheHitRatioPct < 80 {
		cacheFinding = "Low Prompt Cache hit rate (<80%) — avoid fragmented micro-sessions or mid-session model switching."
		rep.Recommendations = append(rep.Recommendations, "Batch related tasks within the same module into one session before `/compact` instead of switching models mid-session.")
	}

	// 2. Context Reading Efficiency (Duplicate File Reads)
	readScore := clampScore(100 - int(math.Round(ov.DuplicateReadPct*1.1)))
	readFinding := fmt.Sprintf("%.1f%% of file reads were duplicate re-reads (%d/%d reads).", ov.DuplicateReadPct, ov.DuplicateFileReads, ov.TotalFileReads)
	if ov.DuplicateReadPct > 35 {
		rep.Recommendations = append(rep.Recommendations, fmt.Sprintf("High duplicate file read ratio (%.1f%%): call MCP `tokgon_rank_context` when exploring unfamiliar modules and maintain concise architecture pointers in `AGENTS.md`/`CLAUDE.md`.", ov.DuplicateReadPct))
	}

	// 3. Edit Precision / Rework Loops
	reworkRatio := 0.0
	if ov.TotalFileEdits > 0 {
		reworkRatio = float64(ov.ReworkEdits) * 100.0 / float64(ov.TotalFileEdits)
	}
	reworkScore := clampScore(100 - int(math.Round(reworkRatio*1.15)))
	reworkFinding := fmt.Sprintf("%.1f%% of file edits were repeated rework loops on the same file (%d edits).", reworkRatio, ov.ReworkEdits)
	if reworkRatio > 30 {
		rep.Recommendations = append(rep.Recommendations, "High single-file rework ratio: for complex tasks, confirm root cause and design upfront before applying bulk edits.")
	}

	// 4. Terminal Output / Log Hygiene
	avgHugePerSess := float64(ov.LargeOutputs) / float64(ov.TotalSessions)
	logScore := clampScore(100 - int(math.Round(avgHugePerSess*6.0)))
	logFinding := fmt.Sprintf("%d oversized terminal outputs (>10KB), consuming ~%s raw tokens.", ov.LargeOutputs, fmtCompact(ov.LargeOutputTokens))
	if avgHugePerSess > 3 {
		rep.Recommendations = append(rep.Recommendations, "Heavy terminal/build log bloat detected: route logs >300 lines through MCP `tokgon_filter_log` before feeding them into context.")
	}

	// 5. Verification Discipline (Edited code WITH build/test check)
	codingSess := 0
	verifiedSess := 0
	for _, s := range sessions {
		if !s.IsSubagent && s.FileEdits > 0 {
			codingSess++
			if s.TestRuns > 0 || s.CommandRuns > 0 {
				verifiedSess++
			}
		}
	}
	verifyPct := 100.0
	if codingSess > 0 {
		verifyPct = float64(verifiedSess) * 100.0 / float64(codingSess)
	}
	verifyScore := clampScore(int(math.Round(verifyPct)))
	verifyFinding := fmt.Sprintf("%.0f%% of file-editing sessions included verification commands.", verifyPct)
	if verifyPct < 80 {
		rep.Recommendations = append(rep.Recommendations, "Some coding sessions ended without running build/test checks: consider `tokgon mode active` for a gentle 1-retry Stop Gate reminder.")
	}

	rep.Dimensions = []DimensionScore{
		{Key: "cache", Name: "Prompt Cache Preservation", Score: cacheScore, Metric: fmt.Sprintf("%.1f%% hit", ov.CacheHitRatioPct), Finding: cacheFinding},
		{Key: "read", Name: "File Read Efficiency", Score: readScore, Metric: fmt.Sprintf("%.1f%% dup reads", ov.DuplicateReadPct), Finding: readFinding},
		{Key: "rework", Name: "Edit Precision (Low Rework)", Score: reworkScore, Metric: fmt.Sprintf("%.1f%% rework", reworkRatio), Finding: reworkFinding},
		{Key: "logs", Name: "Terminal & Log Hygiene", Score: logScore, Metric: fmt.Sprintf("%.1f huge/sess", avgHugePerSess), Finding: logFinding},
		{Key: "verify", Name: "Verification Discipline", Score: verifyScore, Metric: fmt.Sprintf("%.0f%% verified", verifyPct), Finding: verifyFinding},
	}

	rep.OverallScore = (cacheScore*25 + readScore*25 + reworkScore*20 + logScore*15 + verifyScore*15) / 100
	switch {
	case rep.OverallScore >= 85:
		rep.Grade = "A"
	case rep.OverallScore >= 72:
		rep.Grade = "B"
	case rep.OverallScore >= 58:
		rep.Grade = "C"
	default:
		rep.Grade = "D"
	}

	// Calculate Live Net Savings (after 220-token MCP call overhead) + Router Decision Logs + Empirical Recoverable Pool
	rtSum := st.GetRouterTrafficSummary()
	liveCalls := ov.LogFilterRuns
	if rtSum.TotalCalls > liveCalls {
		liveCalls = rtSum.TotalCalls
	}
	liveNet := ov.LogTokensSaved - int64(ov.LogFilterRuns*220)
	if rtSum.TotalTokensSaved > liveNet {
		liveNet = rtSum.TotalTokensSaved
	}
	if liveNet < 0 {
		liveNet = 0
	}
	recLog := int64(float64(ov.LargeOutputTokens) * 0.78 * 0.65) // ~78% measured compression on 65% of huge dumps
	recRead := int64(ov.DuplicateFileReads/2) * 900              // Avoiding 50% of duplicate file reads (~900 tok avg)
	recTot := recLog + recRead
	rep.Savings = SavingsROI{
		LiveCalls:              liveCalls,
		LiveNetTokensSaved:     liveNet,
		LiveSavedUSD:           float64(liveNet) * 4.50 / 1_000_000.0,
		RecoverableLogTokens:   recLog,
		RecoverableReadTokens:  recRead,
		RecoverableTotalTokens: recTot,
		RecoverableEstUSD:      float64(recTot) * 4.50 / 1_000_000.0,
	}

	// Pinpoint top 8 most wasteful sessions for concrete self-review
	for _, s := range sessions {
		if s.IsSubagent {
			continue
		}
		var issues []string
		unver := s.FileEdits >= 2 && s.TestRuns == 0 && s.CommandRuns == 0
		if s.DuplicateFileReads >= 15 {
			issues = append(issues, fmt.Sprintf("duplicate reads %dx", s.DuplicateFileReads))
		}
		if s.ReworkEdits >= 15 {
			issues = append(issues, fmt.Sprintf("rework edits %dx", s.ReworkEdits))
		}
		if s.LargeOutputs >= 10 {
			issues = append(issues, fmt.Sprintf("%d oversized outputs", s.LargeOutputs))
		}
		if unver {
			issues = append(issues, "edited files without build/test check")
		}
		if len(issues) == 0 {
			continue
		}
		rep.WorstSessions = append(rep.WorstSessions, SessionFinding{
			SessionID:          s.SessionID,
			Agent:              s.Agent,
			RepoName:           s.RepoName,
			StartedAt:          s.StartedAt,
			UncachedTokens:     s.InputTokens,
			DuplicateReads:     s.DuplicateFileReads,
			ReworkEdits:        s.ReworkEdits,
			LargeOutputs:       s.LargeOutputs,
			UnverifiedCodeEdit: unver,
			Diagnosis:          strings.Join(issues, " · "),
		})
		if len(rep.WorstSessions) >= 8 {
			break
		}
	}

	// Optional System-1 priority bottleneck selection via Clef / Jev
	if eng != nil {
		state := fmt.Sprintf("Sessions=%d, CacheHit=%.1f%%, DuplicateFileReadPct=%.1f%%, ReworkRatio=%.1f%%, HugeOutputsPerSession=%.1f, VerifiedSessionsPct=%.1f%%",
			ov.TotalSessions, ov.CacheHitRatioPct, ov.DuplicateReadPct, reworkRatio, avgHugePerSess, verifyPct)
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		resp, err := eng.Decide(cctx, decision.Request{
			Caller:           "audit",
			SuppressCacheLog: true,
			SuppressLog:      true,
			IsSynthetic:      true,
			State:            state,
			Questions: map[string]decision.Question{
				"top_bottleneck": {
					Type:         decision.QuestionChoice,
					Instructions: "Which workflow inefficiency is currently the #1 token and productivity drain to fix first?",
					Options: []string{
						"duplicate_file_exploration",
						"repetitive_edit_rework_loops",
						"unfiltered_terminal_log_bloat",
						"prompt_cache_fragmentation",
						"missing_test_verification",
					},
				},
			},
		})
		cancel()
		if err == nil {
			ans := resp.Answers["top_bottleneck"]
			if ans.Choice != "" {
				rep.ClefAuditVerdict = fmt.Sprintf("%s identified primary bottleneck: %s (confidence %.0f%%)", resp.Provider, ans.Choice, ans.Confidence*100)
			}
		}
	}

	if len(rep.Recommendations) == 0 {
		rep.Recommendations = append(rep.Recommendations, "Workflow hygiene and Prompt Cache utilization look solid — keep tracking periodically with `tokgon audit`.")
	}
	return rep, nil
}

func clampScore(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func fmtCompact(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.2fB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}
