package gates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tokgon/internal/config"
	"tokgon/internal/decision"
	"tokgon/internal/indexer"
	"tokgon/internal/redact"
	"tokgon/internal/store"
)

var (
	codeExtRegex     = regexp.MustCompile(`(?i)\.(go|ts|tsx|js|jsx|py|rs|cs|java|cpp|c|h|svelte|vue)$`)
	checklistRegex   = regexp.MustCompile(`(?m)^\s*(?:[-*•]|\d+[.)])\s+\S+`)
	deferralWordsRe  = regexp.MustCompile(`(?i)\b(todo|fixme|not\s+yet\s+implemented|left\s+for\s+later|deferred\s+for\s+later|remaining\s+items\s+later|skipped\s+for\s+now)\b`)
	testCommandMatch = regexp.MustCompile(`(?i)\b(go\s+(?:test|build|vet)|npm\s+(?:test|run\s+build|run\s+check)|pnpm\s+(?:test|build|check)|yarn\s+(?:test|build)|vitest|jest|pytest|cargo\s+(?:test|check|build)|tsc\b|dotnet\s+(?:test|build))`)
	promptXMLBlockRe = regexp.MustCompile(`(?is)<(CONTEXT_SUMMARY|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|EPHEMERAL_MESSAGE|TASK_NOTIFICATION)\b[^>]*>.*?</(CONTEXT_SUMMARY|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|EPHEMERAL_MESSAGE|TASK_NOTIFICATION)>`)
)

func cleanUserPrompt(raw string) string {
	s := promptXMLBlockRe.ReplaceAllString(raw, "")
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

type TurnEvidence struct {
	Agent             string
	SessionID         string
	RepoPath          string
	UserPrompt        string
	EditedCodeFiles   []string
	EditedOtherFiles  []string
	CommandsRun       int
	VerifyCommandsRun int
	LastCommandError  string
	GitDiffStat       string
	AssistantReply    string
	IsReplay          bool
}

type EvalOutcome struct {
	Verdict         string  // "skip" | "pass" | "incomplete"
	Provider        string  // "local" | "clef-flash" | "clef"
	IncompleteProb  float64
	MissingTestProb float64
	Reason          string
	LatencyMs       int64
	InputTokens     int
	NeuronsUsed     float64
	CacheHit        bool
}

// EvaluateEvidence runs Tier-1 (<5ms Local Go Rules) and optionally Tier-2 (Cloudflare Clef Flash) on turn evidence.
func EvaluateEvidence(ctx context.Context, cfg config.Settings, eng *decision.Engine, ev TurnEvidence, allowCloud bool) EvalOutcome {
	start := time.Now()
	checklistItems := len(checklistRegex.FindAllString(ev.UserPrompt, -1))
	codeEdits := len(ev.EditedCodeFiles)
	totalEdits := codeEdits + len(ev.EditedOtherFiles)

	// Tier 1A: Fast skip for pure Q&A / advisory turns with zero file edits and short non-checklist prompt!
	if totalEdits == 0 && checklistItems < 3 {
		return EvalOutcome{
			Verdict:   "skip",
			Provider:  "local",
			Reason:    "Advisory / Q&A turn without code modifications.",
			LatencyMs: time.Since(start).Milliseconds(),
		}
	}

	// Tier 1B: Deterministic Local Rule Score
	localIncomplete := 0.10
	localMissingTest := 0.05
	var localReasons []string

	if codeEdits > 0 && ev.VerifyCommandsRun == 0 {
		localMissingTest = 0.78
		localIncomplete = 0.75
		localReasons = append(localReasons, fmt.Sprintf("Modified %d source file(s) (%s) without running a build or test verification command.", codeEdits, strings.Join(limitSlice(ev.EditedCodeFiles, 4), ", ")))
	}
	if ev.LastCommandError != "" {
		localIncomplete = 0.88
		localMissingTest = 0.85
		localReasons = append(localReasons, "Last executed command exited with an error ("+redact.CleanAndTruncate(ev.LastCommandError, 120)+").")
	}
	if checklistItems >= 3 && deferralWordsRe.MatchString(ev.AssistantReply) {
		if localIncomplete < 0.80 {
			localIncomplete = 0.80
		}
		localReasons = append(localReasons, "Multi-item request shows signs of deferred or unfinished work in the final response.")
	}

	// Tier 2: Clef Flash / Jev System-1 Semantic Evaluation (atomic Nouls + Go truth table per TypeSafe SKILL.md)
	if allowCloud && eng != nil {
		state := buildStateSummary(ev)
		stateObj := buildStateObject(ev)
		fullSID := strings.TrimSpace(ev.SessionID)
		if fullSID != "" && !strings.Contains(fullSID, ":") {
			if ev.Agent == "antigravity" {
				fullSID = "agy:" + fullSID
			} else if ev.Agent != "" {
				fullSID = ev.Agent + ":" + fullSID
			}
		}
		gateQuestions := map[string]decision.Question{
			"unfinished_tasks": {
				Type:         decision.QuestionNoul,
				Instructions: "Does `assistant_reply` leave any explicit task requested in `user_request` unfinished without asking the user?",
			},
			"unverified_code_edits": {
				Type:         decision.QuestionNoul,
				Instructions: "Were source code files in `edited_code_files` modified without a build or test verification command afterward?",
			},
			"stopped_on_error": {
				Type:         decision.QuestionNoul,
				Instructions: "Does `last_command_error` or `assistant_reply` show an unresolved build, test, or runtime error?",
			},
		}
		cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		resp, err := eng.Decide(cctx, decision.Request{
			Caller:      "stop_gate",
			SessionID:   fullSID,
			State:       state,
			StateObj:    stateObj,
			SuppressLog: true,
			IsSynthetic: ev.IsReplay,
			Questions:   gateQuestions,
		})
		cancel()

		if err == nil {
			missWork := resp.Answers["unfinished_tasks"].Prob
			missVer := resp.Answers["unverified_code_edits"].Prob
			errStop := resp.Answers["stopped_on_error"].Prob

			// Deterministic Go truth-table guards: model cannot claim unverified code edits when 0 code files were edited!
			if codeEdits == 0 {
				missVer = missVer * 0.20
			}
			if ev.LastCommandError == "" && ev.VerifyCommandsRun > 0 {
				errStop = errStop * 0.50
			}
			verifyRisk := maxFloat(missVer, errStop)
			combinedIncomplete := maxFloat(missWork, verifyRisk*0.95)
			// When all atomic Nouls sit below 0.30 ("settled no" band per TypeSafe SKILL.md), pass cleanly
			if missWork < 0.30 && verifyRisk < 0.30 && localIncomplete < 0.75 {
				combinedIncomplete = combinedIncomplete * 0.50
			}

			verdict := "pass"
			var reasons []string
			if combinedIncomplete >= cfg.StopConfidenceMin {
				verdict = "incomplete"
				if missWork >= cfg.StopConfidenceMin {
					reasons = append(reasons, fmt.Sprintf("%s detected potentially unfinished requested tasks (%.0f%%).", resp.Provider, missWork*100))
				}
				if verifyRisk >= cfg.StopConfidenceMin || len(localReasons) > 0 {
					if len(localReasons) > 0 {
						reasons = append(reasons, localReasons...)
					} else {
						reasons = append(reasons, fmt.Sprintf("%s detected unverified source modifications or unresolved failure (%.0f%%).", resp.Provider, verifyRisk*100))
					}
				}
				if len(reasons) == 0 {
					reasons = append(reasons, fmt.Sprintf("Below completion acceptance threshold (%.0f%%).", combinedIncomplete*100))
				}
			}

			if !ev.IsReplay {
				human := fmt.Sprintf("PASS (%d edited, %d verified)", codeEdits, ev.VerifyCommandsRun)
				if verdict == "incomplete" {
					human = fmt.Sprintf("INCOMPLETE (risk %.0f%%)", combinedIncomplete*100)
				}
				reqBytes, _ := json.MarshalIndent(map[string]any{
					"workflow":     "stop_gate",
					"agent":        ev.Agent,
					"repo_path":    ev.RepoPath,
					"wire_url":     resp.WireURL,
					"wire_status":  resp.WireStatus,
					"wire_request": resp.WireRequest,
					"sent_to_model": map[string]any{
						"state_obj": stateObj,
						"questions": gateQuestions,
					},
				}, "", "  ")
				respBytes, _ := json.MarshalIndent(map[string]any{
					"routed_provider":   resp.Provider,
					"model":             resp.Model,
					"cache_hit":         resp.CacheHit,
					"input_tokens_sent": resp.InputTokens,
					"output_tokens":     0,
					"neurons_used":      resp.NeuronsUsed,
					"wire_url":          resp.WireURL,
					"wire_status":       resp.WireStatus,
					"wire_response":     resp.WireResponse,
					"model_answers":     resp.Answers,
					"gate_verdict": map[string]any{
						"verdict":                  verdict,
						"combined_incomplete_prob": combinedIncomplete,
						"verify_risk_prob":         verifyRisk,
						"reason":                   strings.Join(reasons, " "),
					},
				}, "", "  ")
				eng.RecordLog(store.DecisionLogRecord{
					SessionID:       fullSID,
					Caller:          "stop_gate",
					Provider:        resp.Provider,
					Model:           resp.Model,
					QuestionSummary: fmt.Sprintf("%d files, %d checks", codeEdits, ev.VerifyCommandsRun),
					AnswerSummary:   strings.ToUpper(verdict),
					HumanSummary:    human,
					InputTokens:     resp.InputTokens,
					NeuronsUsed:     resp.NeuronsUsed,
					LatencyMs:       resp.LatencyMs,
					CacheHit:        resp.CacheHit,
					Status:          "ok",
					RequestPayload:  redact.Scrub(string(reqBytes)),
					ResponsePayload: redact.Scrub(string(respBytes)),
				})
			}

			return EvalOutcome{
				Verdict:         verdict,
				Provider:        resp.Provider,
				IncompleteProb:  combinedIncomplete,
				MissingTestProb: verifyRisk,
				Reason:          strings.Join(reasons, " "),
				LatencyMs:       time.Since(start).Milliseconds(),
				InputTokens:     resp.InputTokens,
				NeuronsUsed:     resp.NeuronsUsed,
				CacheHit:        resp.CacheHit,
			}
		}
	}

	verdict := "pass"
	if localIncomplete >= cfg.StopConfidenceMin {
		verdict = "incomplete"
	}
	return EvalOutcome{
		Verdict:         verdict,
		Provider:        "local",
		IncompleteProb:  localIncomplete,
		MissingTestProb: localMissingTest,
		Reason:          strings.Join(localReasons, " "),
		LatencyMs:       time.Since(start).Milliseconds(),
	}
}

func buildStateObject(ev TurnEvidence) map[string]any {
	obj := map[string]any{
		"user_request":         redact.CleanAndTruncate(cleanUserPrompt(ev.UserPrompt), 3200),
		"edited_code_files":    limitSlice(ev.EditedCodeFiles, 12),
		"edited_other_files":   limitSlice(ev.EditedOtherFiles, 12),
		"commands_run":         ev.CommandsRun,
		"verify_commands_run":  ev.VerifyCommandsRun,
		"assistant_reply":      redact.CleanAndTruncate(ev.AssistantReply, 3200),
	}
	if ev.LastCommandError != "" {
		obj["last_command_error"] = redact.CleanAndTruncate(ev.LastCommandError, 400)
	}
	if ev.GitDiffStat != "" {
		obj["git_status"] = redact.CleanAndTruncate(ev.GitDiffStat, 1800)
	}
	return obj
}

func buildStateSummary(ev TurnEvidence) string {
	var b strings.Builder
	b.WriteString("=== USER REQUEST ===\n")
	b.WriteString(redact.CleanAndTruncate(ev.UserPrompt, 3200) + "\n\n")

	b.WriteString("=== CONCRETE EXECUTION EVIDENCE ===\n")
	fmt.Fprintf(&b, "Source code files modified (%d): %s\n", len(ev.EditedCodeFiles), joinOrNone(ev.EditedCodeFiles))
	fmt.Fprintf(&b, "Other/doc/config files modified (%d): %s\n", len(ev.EditedOtherFiles), joinOrNone(ev.EditedOtherFiles))
	fmt.Fprintf(&b, "Shell commands executed in turn: %d\n", ev.CommandsRun)
	fmt.Fprintf(&b, "Build/Test verification commands executed: %d\n", ev.VerifyCommandsRun)
	if ev.LastCommandError != "" {
		b.WriteString("Last command error: " + redact.CleanAndTruncate(ev.LastCommandError, 400) + "\n")
	}
	if ev.GitDiffStat != "" {
		b.WriteString("Git status / diff stat:\n" + redact.CleanAndTruncate(ev.GitDiffStat, 1800) + "\n")
	}
	b.WriteString("\n=== ASSISTANT FINAL MESSAGE ===\n")
	b.WriteString(redact.CleanAndTruncate(ev.AssistantReply, 3200) + "\n")
	return b.String()
}

// HandleAntigravityStop handles stdin/stdout for Antigravity's Stop hook safely alongside continuity-hook.cjs.
func HandleAntigravityStop(rawStdin []byte, cfg config.Settings, st *store.Store, eng *decision.Engine) []byte {
	allowStop := []byte(`{"decision":""}`)
	if !cfg.Enabled || cfg.Mode == config.ModeOff {
		return allowStop
	}

	var payload struct {
		ConversationID     string   `json:"conversationId"`
		WorkspacePaths     []string `json:"workspacePaths"`
		TranscriptPath     string   `json:"transcriptPath"`
		LastUserInput      string   `json:"lastUserInput"`
		Cwd                string   `json:"cwd"`
		ExecutionNum       int      `json:"executionNum"`
		TerminationReason  string   `json:"terminationReason"`
		Error              string   `json:"error"`
		FullyIdle          bool     `json:"fullyIdle"`
		ContinuationActive bool     `json:"continuationActive"`
	}
	if err := json.Unmarshal(rawStdin, &payload); err != nil {
		return allowStop
	}

	// Coexistence guard: NEVER interfere with user cancel, errors (handled by continuity-hook.cjs), background tasks, or already-continuing turns!
	if payload.TerminationReason != "" && payload.TerminationReason != "NO_TOOL_CALL" {
		return allowStop
	}
	if !payload.FullyIdle || payload.ContinuationActive || payload.ExecutionNum > 0 || payload.Error != "" {
		return allowStop
	}

	repo := payload.Cwd
	if len(payload.WorkspacePaths) > 0 && payload.WorkspacePaths[0] != "" {
		repo = payload.WorkspacePaths[0]
	}

	// Real-time session sync for this conversation
	if st != nil && payload.TranscriptPath != "" {
		if fi, err := os.Stat(payload.TranscriptPath); err == nil {
			if rec, ok := indexer.ParseAntigravitySession(payload.ConversationID, payload.TranscriptPath, fi); ok {
				if rec.RepoPath == "" && repo != "" {
					rec.RepoPath = repo
					rec.RepoName = filepath.Base(repo)
				}
				_ = st.UpsertSessionsBatch([]store.SessionRecord{rec})
			}
		}
	}

	ev := extractAgyLastTurnEvidence(payload.ConversationID, repo, payload.LastUserInput, payload.TranscriptPath)
	ev.GitDiffStat = collectGitStat(repo)

	outcome := EvaluateEvidence(context.Background(), cfg, eng, ev, true)
	if outcome.Verdict == "skip" {
		return allowStop
	}

	actionTaken := "observed_only"
	var outJSON []byte = allowStop

	if cfg.Mode == config.ModeActive && outcome.Verdict == "incomplete" {
		turnKey := makeTurnKey("agy", payload.ConversationID, ev.UserPrompt)
		retryNum := 1
		if st != nil {
			retryNum = st.IncrementStopRetry(turnKey)
		}
		if retryNum <= cfg.MaxStopRetries {
			actionTaken = "nudged_continue_once"
			resp := map[string]string{
				"decision": "continue",
				"reason":   "[Tokgon Acceptance Check] " + outcome.Reason + " Please verify remaining items or run build/test checks before finishing.",
			}
			if b, err := json.Marshal(resp); err == nil {
				outJSON = b
			}
		} else {
			actionTaken = "max_retries_reached_stopped"
		}
	}

	if st != nil {
		_ = st.RecordGateEvent(store.GateEvent{
			Agent:           "antigravity",
			SessionID:       "agy:" + payload.ConversationID,
			RepoPath:        repo,
			Mode:            cfg.Mode,
			Provider:        outcome.Provider,
			Verdict:         outcome.Verdict,
			ActionTaken:     actionTaken,
			IncompleteProb:  outcome.IncompleteProb,
			MissingTestProb: outcome.MissingTestProb,
			Reason:          outcome.Reason,
			LatencyMs:       outcome.LatencyMs,
			InputTokens:     outcome.InputTokens,
			NeuronsUsed:     outcome.NeuronsUsed,
			CacheHit:        outcome.CacheHit,
		})
	}
	return outJSON
}

// HandleClaudeStop handles stdin/stdout for Claude Code's Stop hook.
func HandleClaudeStop(rawStdin []byte, cfg config.Settings, st *store.Store, eng *decision.Engine) []byte {
	allowStop := []byte(`{}`)
	if !cfg.Enabled || cfg.Mode == config.ModeOff {
		return allowStop
	}

	var payload struct {
		SessionID            string `json:"session_id"`
		TranscriptPath       string `json:"transcript_path"`
		Cwd                  string `json:"cwd"`
		StopHookActive       bool   `json:"stop_hook_active"`
		LastAssistantMessage string `json:"last_assistant_message"`
	}
	if err := json.Unmarshal(rawStdin, &payload); err != nil {
		return allowStop
	}
	if payload.StopHookActive {
		return allowStop
	}

	if st != nil && payload.TranscriptPath != "" {
		if fi, err := os.Stat(payload.TranscriptPath); err == nil {
			if rec, ok := indexer.ParseClaudeSession(payload.TranscriptPath, fi); ok {
				_ = st.UpsertSessionsBatch([]store.SessionRecord{rec})
			}
		}
	}

	ev := extractClaudeLastTurnEvidence(payload.SessionID, payload.Cwd, payload.TranscriptPath, payload.LastAssistantMessage)
	ev.GitDiffStat = collectGitStat(payload.Cwd)

	outcome := EvaluateEvidence(context.Background(), cfg, eng, ev, true)
	if outcome.Verdict == "skip" {
		return allowStop
	}

	actionTaken := "observed_only"
	outJSON := allowStop

	if cfg.Mode == config.ModeActive && outcome.Verdict == "incomplete" {
		turnKey := makeTurnKey("claude", payload.SessionID, ev.UserPrompt)
		retryNum := 1
		if st != nil {
			retryNum = st.IncrementStopRetry(turnKey)
		}
		if retryNum <= cfg.MaxStopRetries {
			actionTaken = "nudged_continue_once"
			resp := map[string]string{
				"decision": "block",
				"reason":   "[Tokgon Acceptance Check] " + outcome.Reason + " Please verify remaining items or run build/test checks before stopping.",
			}
			if b, err := json.Marshal(resp); err == nil {
				outJSON = b
			}
		} else {
			actionTaken = "max_retries_reached_stopped"
		}
	}

	if st != nil {
		_ = st.RecordGateEvent(store.GateEvent{
			Agent:           "claude",
			SessionID:       "claude:" + payload.SessionID,
			RepoPath:        payload.Cwd,
			Mode:            cfg.Mode,
			Provider:        outcome.Provider,
			Verdict:         outcome.Verdict,
			ActionTaken:     actionTaken,
			IncompleteProb:  outcome.IncompleteProb,
			MissingTestProb: outcome.MissingTestProb,
			Reason:          outcome.Reason,
			LatencyMs:       outcome.LatencyMs,
			InputTokens:     outcome.InputTokens,
			NeuronsUsed:     outcome.NeuronsUsed,
			CacheHit:        outcome.CacheHit,
		})
	}
	return outJSON
}

// ExtractTurnEvidenceFromFile reconstructs the final user turn's evidence from a Claude or Antigravity JSONL file (used by both hooks & replay benchmark).
func ExtractTurnEvidenceFromFile(agent, sessionID, repoPath, transcriptPath string) TurnEvidence {
	if agent == "antigravity" {
		return extractAgyLastTurnEvidence(sessionID, repoPath, "", transcriptPath)
	}
	return extractClaudeLastTurnEvidence(sessionID, repoPath, transcriptPath, "")
}

func extractAgyLastTurnEvidence(convID, repo, fallbackPrompt, path string) TurnEvidence {
	ev := TurnEvidence{
		Agent:      "antigravity",
		SessionID:  convID,
		RepoPath:   repo,
		UserPrompt: fallbackPrompt,
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ev
	}
	lines := strings.Split(string(raw), "\n")
	// Scan from the last USER_INPUT onward
	lastUserIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], `"USER_INPUT"`) {
			lastUserIdx = i
			break
		}
	}
	startIdx := 0
	if lastUserIdx >= 0 {
		startIdx = lastUserIdx
	}

	seenCode := make(map[string]bool)
	seenOther := make(map[string]bool)
	for i := startIdx; i < len(lines); i++ {
		ln := strings.TrimSpace(lines[i])
		if ln == "" {
			continue
		}
		var step struct {
			Type      string          `json:"type"`
			Status    string          `json:"status"`
			Content   json.RawMessage `json:"content"`
			ToolCalls []struct {
				Name string          `json:"name"`
				Args json.RawMessage `json:"args"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal([]byte(ln), &step) != nil {
			continue
		}
		switch step.Type {
		case "USER_INPUT":
			var s string
			if json.Unmarshal(step.Content, &s) == nil && strings.TrimSpace(s) != "" {
				ev.UserPrompt = s
			}
		case "PLANNER_RESPONSE":
			var s string
			if json.Unmarshal(step.Content, &s) == nil && strings.TrimSpace(s) != "" {
				ev.AssistantReply = s
			}
			for _, tc := range step.ToolCalls {
				var args map[string]any
				if json.Unmarshal(tc.Args, &args) != nil {
					var nested string
					if json.Unmarshal(tc.Args, &nested) == nil {
						_ = json.Unmarshal([]byte(nested), &args)
					}
				}
				switch tc.Name {
				case "edit_file", "write_file", "replace_file_content", "multi_replace_file_content":
					fp, _ := args["Path"].(string)
					if fp == "" {
						fp, _ = args["TargetFile"].(string)
					}
					fp = strings.Trim(fp, " \t\r\n\"'")
					addEditedFile(fp, seenCode, seenOther, &ev)
				case "run_command":
					ev.CommandsRun++
					cmd, _ := args["CommandLine"].(string)
					if testCommandMatch.MatchString(cmd) {
						ev.VerifyCommandsRun++
					}
					ev.LastCommandError = "" // reset until output checked
				}
			}
		case "GENERIC":
			var s string
			if json.Unmarshal(step.Content, &s) == nil {
				if strings.Contains(s, "Command exited with code ") && !strings.Contains(s, "Command exited with code 0") {
					ev.LastCommandError = firstLineMatching(s, "Command exited with code")
				}
			}
		}
	}
	return ev
}

func extractClaudeLastTurnEvidence(sessionID, repo, path, fallbackReply string) TurnEvidence {
	ev := TurnEvidence{
		Agent:          "claude",
		SessionID:      sessionID,
		RepoPath:       repo,
		AssistantReply: fallbackReply,
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ev
	}
	lines := strings.Split(string(raw), "\n")
	// Walk all lines, resetting per real user prompt so we end up with the final user turn's exact evidence!
	seenCode := make(map[string]bool)
	seenOther := make(map[string]bool)

	resetTurn := func(prompt string) {
		ev.UserPrompt = prompt
		ev.EditedCodeFiles = nil
		ev.EditedOtherFiles = nil
		ev.CommandsRun = 0
		ev.VerifyCommandsRun = 0
		ev.LastCommandError = ""
		seenCode = make(map[string]bool)
		seenOther = make(map[string]bool)
	}

	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		var item struct {
			Message *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(ln), &item) != nil || item.Message == nil {
			continue
		}
		switch item.Message.Role {
		case "user":
			var plain string
			if json.Unmarshal(item.Message.Content, &plain) == nil {
				plain = strings.TrimSpace(plain)
				if plain != "" && !strings.HasPrefix(plain, "<local-command") {
					resetTurn(plain)
				}
				continue
			}
			var blocks []struct {
				Type    string          `json:"type"`
				Text    string          `json:"text"`
				IsError bool            `json:"is_error"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(item.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "text" && strings.TrimSpace(b.Text) != "" && !strings.HasPrefix(strings.TrimSpace(b.Text), "<system-reminder>") {
						resetTurn(b.Text)
					} else if b.Type == "tool_result" && b.IsError {
						ev.LastCommandError = string(b.Content)
					}
				}
			}
		case "assistant":
			var blocks []struct {
				Type  string         `json:"type"`
				Text  string         `json:"text"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			}
			if json.Unmarshal(item.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
						ev.AssistantReply = b.Text
					} else if b.Type == "tool_use" {
						switch b.Name {
						case "Edit", "MultiEdit", "Write":
							fp, _ := b.Input["file_path"].(string)
							addEditedFile(fp, seenCode, seenOther, &ev)
						case "Bash", "PowerShell":
							ev.CommandsRun++
							cmd, _ := b.Input["command"].(string)
							if testCommandMatch.MatchString(cmd) {
								ev.VerifyCommandsRun++
							}
							ev.LastCommandError = ""
						}
					}
				}
			}
		}
	}
	return ev
}

func addEditedFile(fp string, seenCode, seenOther map[string]bool, ev *TurnEvidence) {
	if fp == "" {
		return
	}
	low := strings.ToLower(filepath.ToSlash(fp))
	if strings.Contains(low, "/.gemini/antigravity/brain/") {
		// Artifact markdown inside brain dir is documentation/artifact, not project source code
		base := filepath.Base(fp)
		if !seenOther[base] {
			seenOther[base] = true
			ev.EditedOtherFiles = append(ev.EditedOtherFiles, base)
		}
		return
	}
	base := filepath.Base(fp)
	if codeExtRegex.MatchString(base) {
		if !seenCode[base] {
			seenCode[base] = true
			ev.EditedCodeFiles = append(ev.EditedCodeFiles, base)
		}
	} else {
		if !seenOther[base] {
			seenOther[base] = true
			ev.EditedOtherFiles = append(ev.EditedOtherFiles, base)
		}
	}
}

func collectGitStat(repo string) string {
	if repo == "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", repo, "status", "--short").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func makeTurnKey(agent, sessID, prompt string) string {
	h := sha256.Sum256([]byte(agent + "|" + sessID + "|" + strings.TrimSpace(prompt)))
	return hex.EncodeToString(h[:16])
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(limitSlice(items, 12), ", ")
}

func limitSlice(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return items[:n]
}

func firstLineMatching(text, sub string) string {
	for _, ln := range strings.Split(text, "\n") {
		if strings.Contains(ln, sub) {
			return strings.TrimSpace(ln)
		}
	}
	return ""
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
