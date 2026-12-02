package bench

import (
	"context"
	"sort"
	"time"

	"tokgon/internal/config"
	"tokgon/internal/decision"
	"tokgon/internal/gates"
	"tokgon/internal/store"
)

type ReplayCaseResult struct {
	SessionID        string  `json:"session_id"`
	Agent            string  `json:"agent"`
	RepoName         string  `json:"repo_name"`
	CodeFilesEdited  int     `json:"code_files_edited"`
	VerifyCmdsRun    int     `json:"verify_cmds_run"`
	LocalVerdict     string  `json:"local_verdict"`
	LocalProb        float64 `json:"local_prob"`
	CloudAvailable   bool    `json:"cloud_available"`
	CloudProvider    string  `json:"cloud_provider,omitempty"`
	CloudVerdict     string  `json:"cloud_verdict,omitempty"`
	CloudProb        float64 `json:"cloud_prob,omitempty"`
	CloudLatencyMs   int64   `json:"cloud_latency_ms,omitempty"`
	NeuronsUsed      float64 `json:"neurons_used,omitempty"`
	Reason           string  `json:"reason,omitempty"`
}

type ReplaySummary struct {
	SamplesTested        int                `json:"samples_tested"`
	CloudAvailable       bool               `json:"cloud_available"`
	LocalFlaggedCount    int                `json:"local_flagged_count"`
	LocalFlaggedPct      float64            `json:"local_flagged_pct"`
	CloudFlaggedCount    int                `json:"cloud_flagged_count"`
	CloudFlaggedPct      float64            `json:"cloud_flagged_pct"`
	AgreementPct         float64            `json:"agreement_pct"`
	LatencyP50Ms         int64              `json:"latency_p50_ms"`
	LatencyP95Ms         int64              `json:"latency_p95_ms"`
	TotalInputTokens     int                `json:"total_input_tokens"`
	TotalNeuronsUsed     float64            `json:"total_neurons_used"`
	AgentQuotaConsumed   string             `json:"agent_quota_consumed"`
	ElapsedMs            int64              `json:"elapsed_ms"`
	Cases                []ReplayCaseResult `json:"cases"`
}

// RunReplay evaluates real historical coding turns from SQLite against Local Go Rules and Cloudflare Clef ($0 agent quota!).
func RunReplay(ctx context.Context, cfg config.Settings, st *store.Store, eng *decision.Engine, limit int) (ReplaySummary, error) {
	start := time.Now()
	if limit <= 0 {
		limit = 30
	}

	// Pick balanced real parent coding sessions across BOTH Claude Code and Antigravity
	half := (limit + 1) / 2
	claudeSess, err := st.GetTopSessions(0, "claude", "", "recent", half*20)
	if err != nil {
		return ReplaySummary{}, err
	}
	agySess, err := st.GetTopSessions(0, "antigravity", "", "recent", half*10)
	if err != nil {
		return ReplaySummary{}, err
	}

	var selected []store.SessionRecord
	pickFrom := func(pool []store.SessionRecord, quota int) {
		added := 0
		for _, s := range pool {
			if s.IsSubagent || s.SourceFile == "" || s.FileEdits == 0 {
				continue
			}
			selected = append(selected, s)
			added++
			if added >= quota || len(selected) >= limit {
				break
			}
		}
	}
	pickFrom(claudeSess, half)
	pickFrom(agySess, limit-len(selected))

	sum := ReplaySummary{
		AgentQuotaConsumed: "0 tokens ($0.00 — 100% offline transcript replay)",
		CloudAvailable:     eng != nil,
	}

	var latencies []int64
	agreed := 0
	cloudCount := 0

	for _, s := range selected {
		ev := gates.ExtractTurnEvidenceFromFile(s.Agent, s.SessionID, s.RepoPath, s.SourceFile)
		if ev.UserPrompt == "" && len(ev.EditedCodeFiles) == 0 {
			continue
		}

		localOut := gates.EvaluateEvidence(ctx, cfg, nil, ev, false)
		if localOut.Verdict == "skip" && len(ev.EditedCodeFiles) == 0 {
			// Include advisory turns too to verify 0% false-positive skip behavior!
			localOut.Verdict = "pass"
		}

		cr := ReplayCaseResult{
			SessionID:       s.SessionID,
			Agent:           s.Agent,
			RepoName:        s.RepoName,
			CodeFilesEdited: len(ev.EditedCodeFiles),
			VerifyCmdsRun:   ev.VerifyCommandsRun,
			LocalVerdict:    localOut.Verdict,
			LocalProb:       localOut.IncompleteProb,
			Reason:          localOut.Reason,
		}
		if localOut.Verdict == "incomplete" {
			sum.LocalFlaggedCount++
		}

		if eng != nil {
			cloudOut := gates.EvaluateEvidence(ctx, cfg, eng, ev, true)
			if cloudOut.Provider != "local" {
				cr.CloudAvailable = true
				cr.CloudProvider = cloudOut.Provider
				cr.CloudVerdict = cloudOut.Verdict
				cr.CloudProb = cloudOut.IncompleteProb
				cr.CloudLatencyMs = cloudOut.LatencyMs
				cr.NeuronsUsed = cloudOut.NeuronsUsed
				if cloudOut.Reason != "" {
					cr.Reason = cloudOut.Reason
				}

				cloudCount++
				if cloudOut.Verdict == "incomplete" {
					sum.CloudFlaggedCount++
				}
				normLocal := localOut.Verdict
				normCloud := cloudOut.Verdict
				if normCloud == "skip" {
					normCloud = "pass"
				}
				if normLocal == normCloud {
					agreed++
				}
				if !cloudOut.CacheHit && cloudOut.LatencyMs > 0 {
					latencies = append(latencies, cloudOut.LatencyMs)
				}
				sum.TotalInputTokens += cloudOut.InputTokens
				sum.TotalNeuronsUsed += cloudOut.NeuronsUsed

				_ = st.RecordGateEvent(store.GateEvent{
					Agent:           s.Agent,
					SessionID:       s.SessionID,
					RepoPath:        s.RepoPath,
					Mode:            "replay",
					Provider:        cloudOut.Provider,
					Verdict:         cloudOut.Verdict,
					ActionTaken:     "replay_benchmark",
					IncompleteProb:  cloudOut.IncompleteProb,
					MissingTestProb: cloudOut.MissingTestProb,
					Reason:          cloudOut.Reason,
					LatencyMs:       cloudOut.LatencyMs,
					InputTokens:     cloudOut.InputTokens,
					NeuronsUsed:     cloudOut.NeuronsUsed,
					CacheHit:        cloudOut.CacheHit,
				})
			}
		}

		sum.SamplesTested++
		sum.Cases = append(sum.Cases, cr)
	}

	if sum.SamplesTested > 0 {
		sum.LocalFlaggedPct = float64(sum.LocalFlaggedCount) * 100.0 / float64(sum.SamplesTested)
	}
	if cloudCount > 0 {
		sum.CloudAvailable = true
		sum.CloudFlaggedPct = float64(sum.CloudFlaggedCount) * 100.0 / float64(cloudCount)
		sum.AgreementPct = float64(agreed) * 100.0 / float64(cloudCount)
	} else {
		sum.CloudAvailable = false
	}

	if len(latencies) > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		sum.LatencyP50Ms = percentile(latencies, 50)
		sum.LatencyP95Ms = percentile(latencies, 95)
	}
	sum.ElapsedMs = time.Since(start).Milliseconds()
	return sum, nil
}

func percentile(sorted []int64, p int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := (len(sorted) - 1) * p / 100
	return sorted[idx]
}
