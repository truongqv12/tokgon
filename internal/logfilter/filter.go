package logfilter

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"tokgon/internal/decision"
	"tokgon/internal/redact"
	"tokgon/internal/store"
)

var (
	ansiRegex      = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	normDigitsRe   = regexp.MustCompile(`\b(0x[0-9a-fA-F]+|\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?Z?|\d{2}:\d{2}:\d{2}(?:\.\d+)?)\b`)
	highSignalLine = regexp.MustCompile(`(?i)\b(error|fatal|panic|fail|failed|exception|traceback|syntaxerror|typeerror|referenceerror|undefined|cannot\s+find|exit\s+status|exit\s+code|segfault|denied|timeout|unreachable|broken)\b`)
)

type Options struct {
	Text        string
	FilePath    string
	Query       string
	MaxLines    int
	Source      string
	SessionID   string
	IsSynthetic bool
}

type Result struct {
	FilteredText   string  `json:"filtered_text"`
	Provider       string  `json:"provider"`
	RawLines       int     `json:"raw_lines"`
	KeptLines      int     `json:"kept_lines"`
	RawBytes       int     `json:"raw_bytes"`
	FilteredBytes  int     `json:"filtered_bytes"`
	RawTokens      int     `json:"raw_tokens"`
	FilteredTokens int     `json:"filtered_tokens"`
	TokensSaved    int     `json:"tokens_saved"`
	LatencyMs      int64   `json:"latency_ms"`
	NeuronsUsed    float64 `json:"neurons_used"`
}

type logChunk struct {
	Index      int
	StartLine  int
	EndLine    int
	Lines      []string
	LocalScore float64
}

func Compress(ctx context.Context, opts Options, eng *decision.Engine, st *store.Store) (Result, error) {
	start := time.Now()
	raw := opts.Text
	source := opts.Source
	if opts.FilePath != "" {
		b, err := os.ReadFile(opts.FilePath)
		if err != nil {
			return Result{}, err
		}
		raw = string(b)
		if source == "" {
			source = opts.FilePath
		}
	}
	if source == "" {
		source = "inline"
	}
	sessionID := strings.TrimSpace(opts.SessionID)
	if !opts.IsSynthetic && sessionID == "" && st != nil {
		probeDir := ""
		if opts.FilePath != "" {
			probeDir = filepath.Dir(opts.FilePath)
		} else if cwd, err := os.Getwd(); err == nil {
			probeDir = cwd
		}
		if probeDir != "" {
			sessionID = st.ResolveActiveSessionForPath(probeDir)
		}
	}
	maxLines := opts.MaxLines
	if maxLines <= 0 {
		maxLines = 80
	}

	cleanRaw := ansiRegex.ReplaceAllString(strings.ReplaceAll(raw, "\r\n", "\n"), "")
	lines := strings.Split(cleanRaw, "\n")
	rawBytes := len(cleanRaw)
	rawTokens := (rawBytes + 3) / 4

	// Fast path: already short — return untouched in 0ms!
	if len(lines) <= maxLines && rawBytes <= 6000 {
		return Result{
			FilteredText:   redact.Scrub(cleanRaw),
			Provider:       "passthrough",
			RawLines:       len(lines),
			KeptLines:      len(lines),
			RawBytes:       rawBytes,
			FilteredBytes:  rawBytes,
			RawTokens:      rawTokens,
			FilteredTokens: rawTokens,
			TokensSaved:    0,
			LatencyMs:      0,
		}, nil
	}

	// Stage 1: Deterministic Go deduplication of consecutive/repetitive noisy lines
	deduped := deduplicateLines(lines)
	if len(deduped) <= maxLines {
		outText := redact.Scrub(strings.Join(deduped, "\n"))
		fBytes := len(outText)
		fTok := (fBytes + 3) / 4
		saved := maxInt(0, rawTokens-fTok)
		res := Result{
			FilteredText:   outText,
			Provider:       "local-dedup",
			RawLines:       len(lines),
			KeptLines:      len(deduped),
			RawBytes:       rawBytes,
			FilteredBytes:  fBytes,
			RawTokens:      rawTokens,
			FilteredTokens: fTok,
			TokensSaved:    saved,
			LatencyMs:      time.Since(start).Milliseconds(),
		}
		if !opts.IsSynthetic {
			reqP := toPrettyJSON(map[string]any{
				"workflow":    "filter_log",
				"source":      source,
				"query":       opts.Query,
				"raw_lines":   len(lines),
				"raw_tokens":  rawTokens,
				"raw_preview": redact.CleanAndTruncate(cleanRaw, 2200),
				"note":        "Deduplicated locally under max_lines without needing a cloud decision call.",
			})
			respP := toPrettyJSON(map[string]any{
				"routed_provider": "local-dedup",
				"compression_result": map[string]any{
					"raw_lines":        len(lines),
					"kept_lines":       len(deduped),
					"raw_tokens":       rawTokens,
					"kept_tokens":      fTok,
					"tokens_saved":     saved,
					"savings_pct":      pctFloat(saved, rawTokens),
					"filtered_preview": redact.CleanAndTruncate(outText, 3000),
				},
			})
			recordFilter(st, sessionID, source, res, "deterministic", res.RawTokens, false, reqP, respP)
		}
		return res, nil
	}

	// Stage 2: Chunk into 25-line windows and score locally
	const chunkSize = 25
	var chunks []logChunk
	qLower := strings.ToLower(strings.TrimSpace(opts.Query))
	qTerms := strings.Fields(qLower)

	for i := 0; i < len(deduped); i += chunkSize {
		end := i + chunkSize
		if end > len(deduped) {
			end = len(deduped)
		}
		slice := deduped[i:end]
		score := 0.0
		// Slight bonus for very first and very last chunk (command header & final exit code)
		if i == 0 {
			score += 1.2
		}
		if end == len(deduped) {
			score += 2.5
		}
		matchedQ := map[string]bool{}
		for _, ln := range slice {
			if highSignalLine.MatchString(ln) {
				score += 12.0
			}
			if len(qTerms) > 0 {
				ll := strings.ToLower(ln)
				for _, qt := range qTerms {
					if len(qt) >= 4 && qt != "build" && qt != "test" && !matchedQ[qt] && strings.Contains(ll, qt) {
						matchedQ[qt] = true
						score += 3.5
					}
				}
			}
		}
		chunks = append(chunks, logChunk{
			Index:      len(chunks),
			StartLine:  i + 1,
			EndLine:    end,
			Lines:      slice,
			LocalScore: score,
		})
	}

	providerUsed := "local-filter"
	modelUsed := "deterministic"
	inTokUsed := rawTokens
	cacheHitUsed := false
	var neuronsUsed float64
	var sentStateObj map[string]any
	var sentQuestions map[string]decision.Question
	var recvAnswers map[string]decision.Answer
	var wireURL string
	var wireStatus int
	var wireReq, wireResp json.RawMessage

	// Stage 3: Optional Clef Flash semantic re-scoring on top candidate chunks (up to 12 chunks, <10KB)
	if eng != nil && len(chunks) > 4 {
		// Pick top 12 local candidates to verify with Clef Flash
		candIdx := make([]int, len(chunks))
		for i := range chunks {
			candIdx[i] = i
		}
		sort.Slice(candIdx, func(a, b int) bool {
			return chunks[candIdx[a]].LocalScore > chunks[candIdx[b]].LocalScore
		})
		if len(candIdx) > 12 {
			candIdx = candIdx[:12]
		}

		var stateBuilder strings.Builder
		stateObjChunks := make(map[string]any, len(candIdx))
		if opts.Query != "" {
			stateBuilder.WriteString("Goal/Query: " + opts.Query + "\n\n")
		}
		questions := make(map[string]decision.Question, len(candIdx))
		for _, idx := range candIdx {
			c := chunks[idx]
			key := fmt.Sprintf("chunk_%d", c.Index)
			snippet := strings.Join(c.Lines, "\n")
			if len(snippet) > 700 {
				snippet = snippet[:700] + "…"
			}
			stateBuilder.WriteString(fmt.Sprintf("=== %s (lines %d-%d) ===\n%s\n\n", key, c.StartLine, c.EndLine, snippet))
			stateObjChunks[key] = map[string]any{
				"lines":   fmt.Sprintf("%d-%d", c.StartLine, c.EndLine),
				"content": snippet,
			}
			// Per TypeSafe SKILL.md: question IDs are not sent to the model — always name the exact path in backticks!
			questions[key] = decision.Question{
				Type:         decision.QuestionNoul,
				Instructions: fmt.Sprintf("Does `chunks.%s` (lines %d-%d) contain a root-cause error, stack trace, or failure diagnostic?", key, c.StartLine, c.EndLine),
			}
		}

		stateObj := map[string]any{"chunks": stateObjChunks}
		if opts.Query != "" {
			stateObj["goal_query"] = opts.Query
		}
		sentStateObj = stateObj
		sentQuestions = questions

		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		resp, err := eng.Decide(cctx, decision.Request{
			Caller:      "filter_log",
			SessionID:   sessionID,
			State:       stateBuilder.String(),
			StateObj:    stateObj,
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
			for _, idx := range candIdx {
				key := fmt.Sprintf("chunk_%d", chunks[idx].Index)
				if ans, ok := resp.Answers[key]; ok {
					chunks[idx].LocalScore += ans.Prob * 10.0
				}
			}
		}
	}

	// Select top chunks that fit within maxLines, then restore chronological order!
	targetChunks := maxInt(2, maxLines/chunkSize)
	ranked := make([]logChunk, len(chunks))
	copy(ranked, chunks)
	sort.Slice(ranked, func(a, b int) bool {
		if ranked[a].LocalScore == ranked[b].LocalScore {
			return ranked[a].Index < ranked[b].Index
		}
		return ranked[a].LocalScore > ranked[b].LocalScore
	})
	if len(ranked) > targetChunks {
		ranked = ranked[:targetChunks]
	}
	sort.Slice(ranked, func(a, b int) bool {
		return ranked[a].Index < ranked[b].Index
	})

	var outLines []string
	lastEnd := 0
	for _, c := range ranked {
		if lastEnd > 0 && c.StartLine > lastEnd+1 {
			outLines = append(outLines, fmt.Sprintf("... [omitted %d repetitive/low-signal lines] ...", c.StartLine-lastEnd-1))
		}
		outLines = append(outLines, c.Lines...)
		lastEnd = c.EndLine
	}
	if len(outLines) > maxLines+10 {
		outLines = outLines[:maxLines+10]
	}

	outText := redact.Scrub(strings.Join(outLines, "\n"))
	fBytes := len(outText)
	fTok := (fBytes + 3) / 4
	saved := maxInt(0, rawTokens-fTok)

	res := Result{
		FilteredText:   outText,
		Provider:       providerUsed,
		RawLines:       len(lines),
		KeptLines:      len(outLines),
		RawBytes:       rawBytes,
		FilteredBytes:  fBytes,
		RawTokens:      rawTokens,
		FilteredTokens: fTok,
		TokensSaved:    saved,
		LatencyMs:      time.Since(start).Milliseconds(),
		NeuronsUsed:    neuronsUsed,
	}
	if !opts.IsSynthetic {
		reqMap := map[string]any{
			"workflow":   "filter_log",
			"source":     source,
			"query":      opts.Query,
			"raw_lines":  len(lines),
			"raw_tokens": rawTokens,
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
		} else {
			reqMap["raw_preview"] = redact.CleanAndTruncate(cleanRaw, 2200)
		}
		respMap := map[string]any{
			"routed_provider":   providerUsed,
			"model":             modelUsed,
			"cache_hit":         cacheHitUsed,
			"input_tokens_sent": inTokUsed,
			"output_tokens":     0,
			"neurons_used":      neuronsUsed,
			"compression_result": map[string]any{
				"raw_lines":        len(lines),
				"kept_lines":       len(outLines),
				"raw_tokens":       rawTokens,
				"kept_tokens":      fTok,
				"tokens_saved":     saved,
				"savings_pct":      pctFloat(saved, rawTokens),
				"filtered_preview": redact.CleanAndTruncate(outText, 3000),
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
		recordFilter(st, sessionID, source, res, modelUsed, inTokUsed, cacheHitUsed, toPrettyJSON(reqMap), toPrettyJSON(respMap))
	}
	return res, nil
}

func deduplicateLines(lines []string) []string {
	var out []string
	seen := make(map[string]int, len(lines)/2+1)
	var prevNorm string
	repeatRun := 0

	flushRun := func() {
		if repeatRun > 1 {
			out = append(out, fmt.Sprintf("  ... [previous line repeated %dx] ...", repeatRun))
		}
		repeatRun = 0
	}

	for _, rawLn := range lines {
		ln := strings.TrimRight(rawLn, " \t\r")
		if ln == "" {
			continue
		}
		norm := normDigitsRe.ReplaceAllString(strings.TrimSpace(ln), "#")
		if norm == prevNorm {
			repeatRun++
			continue
		}
		flushRun()
		prevNorm = norm
		seen[norm]++
		// Drop identical non-error log spam appearing > 4 times across the file
		if seen[norm] > 4 && !highSignalLine.MatchString(ln) {
			continue
		}
		out = append(out, ln)
	}
	flushRun()
	return out
}

func recordFilter(st *store.Store, sessionID, source string, r Result, model string, inputTok int, cacheHit bool, reqJSON, respJSON string) {
	if st == nil {
		return
	}
	_ = st.RecordLogFilterEvent(store.LogFilterEvent{
		SessionID:      sessionID,
		Source:         source,
		Provider:       r.Provider,
		RawBytes:       r.RawBytes,
		FilteredBytes:  r.FilteredBytes,
		RawTokens:      r.RawTokens,
		FilteredTokens: r.FilteredTokens,
		TokensSaved:    r.TokensSaved,
		LatencyMs:      r.LatencyMs,
		NeuronsUsed:    r.NeuronsUsed,
	})
	epName := decision.ExtractEndpointTag(r.Provider)
	if strings.HasPrefix(r.Provider, "local-") {
		epName = "local-go"
	}
	savPct := pctFloat(r.TokensSaved, r.RawTokens)
	human := fmt.Sprintf("%d -> %d lines (-%d tok, -%.1f%%)", r.RawLines, r.KeptLines, r.TokensSaved, savPct)
	st.RecordDecisionLog(store.DecisionLogRecord{
		SessionID:       sessionID,
		Caller:          "filter_log",
		Provider:        r.Provider,
		EndpointName:    epName,
		Model:           model,
		QuestionSummary: fmt.Sprintf("%d -> %d lines", r.RawLines, r.KeptLines),
		AnswerSummary:   fmt.Sprintf("-%d tok (-%.1f%%)", r.TokensSaved, savPct),
		HumanSummary:    human,
		RawTokens:       r.RawTokens,
		KeptTokens:      r.FilteredTokens,
		TokensSaved:     r.TokensSaved,
		InputTokens:     inputTok,
		NeuronsUsed:     r.NeuronsUsed,
		LatencyMs:       r.LatencyMs,
		CacheHit:        cacheHit,
		Status:          "ok",
		RequestPayload:  reqJSON,
		ResponsePayload: respJSON,
	})
}

func toPrettyJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	return redact.Scrub(string(b))
}

func pctFloat(saved, raw int) float64 {
	if raw <= 0 || saved <= 0 {
		return 0
	}
	return float64(saved) * 100.0 / float64(raw)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
