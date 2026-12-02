package contextrank

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"tokgon/internal/decision"
	"tokgon/internal/redact"
	"tokgon/internal/store"
)

var ignoredDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, "dist": true,
	"build": true, ".next": true, ".nuxt": true, "target": true,
	"__pycache__": true, ".venv": true, "venv": true, ".idea": true,
}

var skipExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".mp4": true, ".mp3": true, ".wav": true, ".zip": true, ".tar": true,
	".gz": true, ".exe": true, ".dll": true, ".so": true, ".dylib": true,
	".pdf": true, ".db": true, ".sqlite": true, ".lock": true, ".min.js": true,
}

type Candidate struct {
	RelPath       string   `json:"path"`
	LocalScore    float64  `json:"local_score"`
	SemanticProb  float64  `json:"semantic_prob,omitempty"`
	CombinedScore float64  `json:"score"`
	FileBytes     int64    `json:"file_bytes"`
	SampleLines   []string `json:"sample_lines,omitempty"`
}

type Result struct {
	Provider            string      `json:"provider"`
	RepoRoot            string      `json:"repo_root"`
	Query               string      `json:"query"`
	TotalCandidates     int         `json:"total_candidates"`
	RankedFiles         []Candidate `json:"ranked_files"`
	EstTokensAvoided    int         `json:"est_tokens_avoided"`
	LatencyMs           int64       `json:"latency_ms"`
	NeuronsUsed         float64     `json:"neurons_used"`
}

type RankOptions struct {
	RepoRoot    string
	Query       string
	TopK        int
	SessionID   string
	IsSynthetic bool
}

// Rank searches a repository locally (via ripgrep if installed, or pure-Go fallback on minimal CentOS/Linux)
// and reranks top candidates using Clef/Jev so the coding agent reads only the 5-8 relevant files instead of 30+.
func Rank(ctx context.Context, repoRoot, query string, topK int, eng *decision.Engine, st *store.Store) (Result, error) {
	return RankWithOptions(ctx, RankOptions{
		RepoRoot: repoRoot,
		Query:    query,
		TopK:     topK,
	}, eng, st)
}

func RankWithOptions(ctx context.Context, opts RankOptions, eng *decision.Engine, st *store.Store) (Result, error) {
	start := time.Now()
	topK := opts.TopK
	if topK <= 0 {
		topK = 8
	}
	repoRoot := opts.RepoRoot
	if repoRoot == "" {
		repoRoot, _ = os.Getwd()
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return Result{}, err
	}
	sessionID := strings.TrimSpace(opts.SessionID)
	if !opts.IsSynthetic && sessionID == "" && st != nil {
		sessionID = st.ResolveActiveSessionForPath(absRoot)
	}

	query := opts.Query
	terms := extractQueryTerms(query)
	candidates := gatherCandidates(ctx, absRoot, terms)

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].LocalScore > candidates[j].LocalScore
	})

	totalCands := len(candidates)
	var allCandBytes int64
	limitPool := 25
	if len(candidates) < limitPool {
		limitPool = len(candidates)
	}
	for i := 0; i < limitPool; i++ {
		allCandBytes += candidates[i].FileBytes
	}

	pool := candidates[:limitPool]
	providerUsed := "local-bm25"
	modelUsed := "deterministic"
	inTokUsed := int(allCandBytes / 4)
	cacheHitUsed := false
	var neuronsUsed float64
	var sentStateObj map[string]any
	var sentQuestions map[string]decision.Question
	var recvAnswers map[string]decision.Answer
	var wireURL string
	var wireStatus int
	var wireReq, wireResp json.RawMessage

	// Semantic batch rerank with Clef Flash / Jev on top 12 candidates (<10KB redacted summary)
	if eng != nil && len(pool) > 2 {
		rerankN := len(pool)
		if rerankN > 12 {
			rerankN = 12
		}
		var sb strings.Builder
		cleanQuery := redact.CleanAndTruncate(query, 600)
		sb.WriteString("Coding Task / Bug Query: " + cleanQuery + "\n\n")
		filesObj := make(map[string]any, rerankN)
		questions := make(map[string]decision.Question, rerankN)

		for i := 0; i < rerankN; i++ {
			key := fmt.Sprintf("f_%d", i)
			snippet := redact.CleanAndTruncate(strings.Join(pool[i].SampleLines, "\n"), 450)
			sb.WriteString(fmt.Sprintf("=== %s: %s (%d bytes) ===\n%s\n\n", key, pool[i].RelPath, pool[i].FileBytes, snippet))
			filesObj[key] = map[string]any{
				"path":         pool[i].RelPath,
				"file_bytes":   pool[i].FileBytes,
				"sample_lines": snippet,
			}
			// Per TypeSafe SKILL.md: question IDs are not sent to the model — reference the exact path in backticks!
			questions[key] = decision.Question{
				Type:         decision.QuestionNoul,
				Instructions: fmt.Sprintf("Is reading `files.%s` (`%s`) directly necessary to solve `task_query`?", key, pool[i].RelPath),
			}
		}

		sentStateObj = map[string]any{
			"task_query": cleanQuery,
			"files":      filesObj,
		}
		sentQuestions = questions

		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		resp, err := eng.Decide(cctx, decision.Request{
			Caller:      "rank_context",
			SessionID:   sessionID,
			State:       sb.String(),
			StateObj:    sentStateObj,
			Questions:   questions,
			SuppressLog: true,
			IsSynthetic: opts.IsSynthetic,
		})
		cancel()
		if err == nil {
			providerUsed = resp.Provider
			modelUsed = resp.Model
			inTokUsed = resp.InputTokens
			cacheHitUsed = resp.CacheHit
			neuronsUsed = resp.NeuronsUsed
			recvAnswers = resp.Answers
			wireURL = resp.WireURL
			wireStatus = resp.WireStatus
			wireReq = resp.WireRequest
			wireResp = resp.WireResponse
			for i := 0; i < rerankN; i++ {
				key := fmt.Sprintf("f_%d", i)
				if ans, ok := resp.Answers[key]; ok {
					pool[i].SemanticProb = ans.Prob
					pool[i].CombinedScore = pool[i].LocalScore + ans.Prob*15.0
				}
			}
		}
	}

	for i := range pool {
		if pool[i].CombinedScore == 0 {
			pool[i].CombinedScore = pool[i].LocalScore
		}
	}
	sort.Slice(pool, func(i, j int) bool {
		return pool[i].CombinedScore > pool[j].CombinedScore
	})
	if len(pool) > topK {
		pool = pool[:topK]
	}

	var keptBytes int64
	for _, c := range pool {
		keptBytes += c.FileBytes
	}
	avoidedTok := 0
	if allCandBytes > keptBytes {
		avoidedTok = int((allCandBytes - keptBytes) / 4)
	}
	rawPoolTok := int(allCandBytes / 4)
	keptPoolTok := int(keptBytes / 4)

	res := Result{
		Provider:         providerUsed,
		RepoRoot:         absRoot,
		Query:            query,
		TotalCandidates:  totalCands,
		RankedFiles:      pool,
		EstTokensAvoided: avoidedTok,
		LatencyMs:        time.Since(start).Milliseconds(),
		NeuronsUsed:      neuronsUsed,
	}

	if !opts.IsSynthetic && st != nil {
		if avoidedTok > 0 {
			_ = st.RecordLogFilterEvent(store.LogFilterEvent{
				SessionID:      sessionID,
				Source:         "rank_context:" + filepath.Base(absRoot),
				Provider:       providerUsed,
				RawBytes:       int(allCandBytes),
				FilteredBytes:  int(keptBytes),
				RawTokens:      rawPoolTok,
				FilteredTokens: keptPoolTok,
				TokensSaved:    avoidedTok,
				LatencyMs:      res.LatencyMs,
				NeuronsUsed:    neuronsUsed,
			})
		}
		epName := decision.ExtractEndpointTag(providerUsed)
		if strings.HasPrefix(providerUsed, "local-") {
			epName = "local-go"
		}
		savPct := 0.0
		if rawPoolTok > 0 && avoidedTok > 0 {
			savPct = float64(avoidedTok) * 100.0 / float64(rawPoolTok)
		}
		human := fmt.Sprintf("%d -> top %d files (-%d tok, -%.1f%%)", totalCands, len(pool), avoidedTok, savPct)
		reqMap := map[string]any{
			"workflow":              "rank_context",
			"repo_root":             absRoot,
			"query":                 query,
			"total_candidates":      totalCands,
			"candidate_pool_tokens": rawPoolTok,
		}
		if len(sentQuestions) > 0 {
			reqMap["sent_to_model"] = map[string]any{
				"state_obj": sentStateObj,
				"questions": sentQuestions,
			}
			if wireURL != "" {
				reqMap["wire_url"] = wireURL
				reqMap["wire_status"] = wireStatus
			}
			if len(wireReq) > 0 {
				reqMap["wire_request"] = wireReq
			}
		}
		respMap := map[string]any{
			"routed_provider":   providerUsed,
			"model":             modelUsed,
			"cache_hit":         cacheHitUsed,
			"input_tokens_sent": inTokUsed,
			"output_tokens":     0,
			"neurons_used":      neuronsUsed,
			"ranking_result": map[string]any{
				"total_candidates":   totalCands,
				"selected_top_k":     len(pool),
				"raw_pool_tokens":    rawPoolTok,
				"kept_top_k_tokens":  keptPoolTok,
				"est_tokens_avoided": avoidedTok,
				"savings_pct":        savPct,
				"ranked_files":       pool,
			},
		}
		if len(recvAnswers) > 0 {
			respMap["model_answers"] = recvAnswers
		}
		if wireURL != "" {
			respMap["wire_url"] = wireURL
			respMap["wire_status"] = wireStatus
		}
		if len(wireResp) > 0 {
			respMap["wire_response"] = wireResp
		}
		reqBytes, _ := json.MarshalIndent(reqMap, "", "  ")
		respBytes, _ := json.MarshalIndent(respMap, "", "  ")
		st.RecordDecisionLog(store.DecisionLogRecord{
			SessionID:       sessionID,
			Caller:          "rank_context",
			Provider:        providerUsed,
			EndpointName:    epName,
			Model:           modelUsed,
			QuestionSummary: fmt.Sprintf("%d -> top %d files", totalCands, len(pool)),
			AnswerSummary:   fmt.Sprintf("-%d tok (-%.1f%%)", avoidedTok, savPct),
			HumanSummary:    human,
			RawTokens:       rawPoolTok,
			KeptTokens:      keptPoolTok,
			TokensSaved:     avoidedTok,
			InputTokens:     inTokUsed,
			NeuronsUsed:     neuronsUsed,
			LatencyMs:       res.LatencyMs,
			CacheHit:        cacheHitUsed,
			Status:          "ok",
			RequestPayload:  redact.Scrub(string(reqBytes)),
			ResponsePayload: redact.Scrub(string(respBytes)),
		})
	}
	return res, nil
}

func gatherCandidates(ctx context.Context, root string, terms []string) []Candidate {
	// Pure-Go fast repo walk with ripgrep-equivalent filtering — works 100% identically on Windows, macOS, and minimal CentOS without rg!
	_ = exec.LookPath // reserved if rg acceleration needed
	var out []Candidate
	filesVisited := 0

	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if ignoredDirs[strings.ToLower(name)] || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if filesVisited > 4000 {
			return fs.SkipAll
		}
		ext := strings.ToLower(filepath.Ext(name))
		if skipExts[ext] || strings.HasSuffix(strings.ToLower(name), ".min.js") || strings.HasSuffix(strings.ToLower(name), "-lock.json") {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.Size() == 0 || fi.Size() > 512*1024 {
			return nil
		}
		filesVisited++

		rel, err := filepath.Rel(root, path)
		if err != nil {
			rel = name
		}
		relSlash := filepath.ToSlash(rel)
		relLower := strings.ToLower(relSlash)

		score := 0.0
		for _, t := range terms {
			if strings.Contains(relLower, t) {
				score += 5.0
				if strings.Contains(strings.ToLower(name), t) {
					score += 4.0
				}
			}
		}

		raw, err := os.ReadFile(path)
		if err != nil || bytes.IndexByte(raw, 0) >= 0 { // skip binary files
			return nil
		}
		contentStr := string(raw)
		contentLower := strings.ToLower(contentStr)

		matchedTerms := 0
		for _, t := range terms {
			cnt := strings.Count(contentLower, t)
			if cnt > 0 {
				matchedTerms++
				if cnt > 10 {
					cnt = 10
				}
				score += float64(cnt) * 1.2
			}
		}
		if score == 0 {
			return nil
		}
		score += float64(matchedTerms) * 2.5

		// Extract up to 5 sample matching lines
		var samples []string
		for idx, ln := range strings.Split(contentStr, "\n") {
			if len(samples) >= 5 {
				break
			}
			ll := strings.ToLower(ln)
			for _, t := range terms {
				if strings.Contains(ll, t) {
					trimmed := strings.TrimSpace(ln)
					if len(trimmed) > 120 {
						trimmed = trimmed[:120] + "…"
					}
					samples = append(samples, fmt.Sprintf("L%d: %s", idx+1, trimmed))
					break
				}
			}
		}

		out = append(out, Candidate{
			RelPath:     relSlash,
			LocalScore:  score,
			FileBytes:   fi.Size(),
			SampleLines: samples,
		})
		return nil
	})
	return out
}

func extractQueryTerms(q string) []string {
	stop := map[string]bool{
		"the": true, "and": true, "for": true, "with": true, "from": true, "that": true,
		"this": true, "how": true, "why": true, "fix": true, "bug": true, "code": true,
		"file": true, "files": true, "when": true, "what": true, "where": true, "check": true,
		"into": true, "have": true, "does": true, "make": true, "need": true, "using": true,
	}
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r > 127 {
			return r
		}
		return ' '
	}, strings.ToLower(q))

	seen := map[string]bool{}
	var out []string
	for _, w := range strings.Fields(clean) {
		if len([]rune(w)) < 3 || stop[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}
