package indexer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tokgon/internal/redact"
	"tokgon/internal/store"
)

type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func ParseCodexSession(path string, fi os.FileInfo) (store.SessionRecord, bool) {
	baseName := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	rec := store.SessionRecord{
		SessionID:     "codex:" + baseName,
		Agent:         "codex",
		SourceFile:    path,
		FileMtimeUnix: fi.ModTime().Unix(),
		FileSizeBytes: fi.Size(),
	}

	var firstTS, lastTS time.Time
	var maxTotalIn, maxCachedIn, maxCacheWrite, maxOut, maxReason int64
	readCounts := make(map[string]int)
	editCounts := make(map[string]int)
	var editedFiles []string
	var lastReply string

	_ = readJSONLLines(path, func(raw []byte) {
		var ln codexLine
		if json.Unmarshal(raw, &ln) != nil {
			return
		}
		if ln.Timestamp != "" {
			if t, err := time.Parse(time.RFC3339Nano, ln.Timestamp); err == nil {
				if firstTS.IsZero() || t.Before(firstTS) {
					firstTS = t
				}
				if lastTS.IsZero() || t.After(lastTS) {
					lastTS = t
				}
			}
		}

		switch ln.Type {
		case "session_meta":
			var meta struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(ln.Payload, &meta) == nil {
				if meta.ID != "" {
					rec.SessionID = "codex:" + meta.ID
				}
				if meta.Cwd != "" && rec.RepoPath == "" {
					rec.RepoPath, rec.RepoName = normalizeRepo(meta.Cwd)
				}
			}

		case "turn_context":
			var tc struct {
				Cwd   string `json:"cwd"`
				Model string `json:"model"`
			}
			if json.Unmarshal(ln.Payload, &tc) == nil {
				if tc.Model != "" {
					rec.Model = tc.Model
				}
				if tc.Cwd != "" && rec.RepoPath == "" {
					rec.RepoPath, rec.RepoName = normalizeRepo(tc.Cwd)
				}
			}

		case "event_msg":
			var ev struct {
				Type             string `json:"type"`
				Message          string `json:"message"`
				LastAgentMessage string `json:"last_agent_message"`
				Info             *struct {
					TotalTokenUsage *struct {
						InputTokens           int64 `json:"input_tokens"`
						CachedInputTokens     int64 `json:"cached_input_tokens"`
						CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
						OutputTokens          int64 `json:"output_tokens"`
						ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
					} `json:"total_token_usage"`
				} `json:"info"`
			}
			if json.Unmarshal(ln.Payload, &ev) != nil {
				return
			}
			switch ev.Type {
			case "task_started", "user_message":
				if ev.Type == "task_started" {
					rec.UserTurns++
				}
				if strings.TrimSpace(ev.Message) != "" {
					rec.LastUserPrompt = redact.CleanAndTruncate(ev.Message, 800)
				}
			case "task_complete":
				if strings.TrimSpace(ev.LastAgentMessage) != "" {
					lastReply = ev.LastAgentMessage
				}
			case "token_count":
				rec.AssistantSteps++
				if ev.Info != nil && ev.Info.TotalTokenUsage != nil {
					u := ev.Info.TotalTokenUsage
					if u.InputTokens > maxTotalIn {
						maxTotalIn = u.InputTokens
					}
					if u.CachedInputTokens > maxCachedIn {
						maxCachedIn = u.CachedInputTokens
					}
					if u.CacheWriteInputTokens > maxCacheWrite {
						maxCacheWrite = u.CacheWriteInputTokens
					}
					if u.OutputTokens > maxOut {
						maxOut = u.OutputTokens
					}
					if u.ReasoningOutputTokens > maxReason {
						maxReason = u.ReasoningOutputTokens
					}
				}
			}

		case "response_item":
			var ri struct {
				Type      string `json:"type"`
				Role      string `json:"role"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
				Output    string `json:"output"`
				Content   []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(ln.Payload, &ri) != nil {
				return
			}
			switch ri.Type {
			case "message":
				if ri.Role == "user" {
					for _, c := range ri.Content {
						if strings.TrimSpace(c.Text) != "" && !strings.HasPrefix(c.Text, "<environment_context>") {
							rec.LastUserPrompt = redact.CleanAndTruncate(c.Text, 800)
						}
					}
				}
			case "function_call":
				rec.ToolCalls++
				classifyCodexTool(ri.Name, ri.Arguments, &rec, readCounts, editCounts, &editedFiles)
			case "function_call_output":
				if len(ri.Output) >= LargeOutputBytesThreshold {
					rec.LargeOutputs++
					rec.LargeOutputTokens += int64(len(ri.Output) / 4)
				}
			}
		}
	})

	if maxTotalIn == 0 && rec.ToolCalls == 0 && rec.UserTurns == 0 {
		return rec, false
	}
	if rec.UserTurns == 0 && maxTotalIn > 0 {
		rec.UserTurns = 1
	}

	uncached := maxTotalIn
	if maxTotalIn >= maxCachedIn {
		uncached = maxTotalIn - maxCachedIn
	}
	rec.InputTokens = uncached
	rec.CacheReadTokens = maxCachedIn
	rec.CacheWriteTokens = maxCacheWrite
	rec.OutputTokens = maxOut
	rec.ThinkingTokens = maxReason

	rec.UniqueFilesRead = len(readCounts)
	for _, c := range readCounts {
		if c > 1 {
			rec.DuplicateFileReads += c - 1
		}
	}
	rec.UniqueFilesEdited = len(editCounts)
	for _, c := range editCounts {
		if c >= 3 {
			rec.ReworkEdits += c - 2
		}
	}

	if !firstTS.IsZero() {
		rec.StartedAt = firstTS.UTC().Format(time.RFC3339)
		rec.EndedAt = lastTS.UTC().Format(time.RFC3339)
		if lastTS.After(firstTS) {
			rec.DurationSec = int64(lastTS.Sub(firstTS).Seconds())
		}
	} else {
		rec.StartedAt = fi.ModTime().UTC().Format(time.RFC3339)
		rec.EndedAt = rec.StartedAt
	}
	if rec.Model == "" {
		rec.Model = "codex"
	}
	rec.EstAPICostUSD = estimateCostUSD("codex", rec.Model, rec.InputTokens, rec.CacheReadTokens, rec.CacheWriteTokens, rec.OutputTokens)
	rec.StopSummary = buildStopSummary(editedFiles, rec.TestRuns, rec.CommandRuns, lastReply)
	return rec, true
}

func classifyCodexTool(name, rawArgs string, rec *store.SessionRecord, reads, edits map[string]int, editedList *[]string) {
	var args map[string]any
	_ = json.Unmarshal([]byte(rawArgs), &args)

	switch name {
	case "shell", "exec_command", "container.exec":
		rec.CommandRuns++
		var cmdStr string
		if s, ok := args["command"].(string); ok {
			cmdStr = s
		} else if arr, ok := args["cmd"].([]any); ok {
			var parts []string
			for _, x := range arr {
				if sx, ok := x.(string); ok {
					parts = append(parts, sx)
				}
			}
			cmdStr = strings.Join(parts, " ")
		} else if s, ok := args["cmd"].(string); ok {
			cmdStr = s
		}
		if testCmdRegex.MatchString(cmdStr) {
			rec.TestRuns++
		}
		if tokgonCmdRegex.MatchString(cmdStr) {
			rec.TokgonCalls++
		}
	case "apply_patch":
		rec.FileEdits++
		patch, _ := args["patch"].(string)
		for _, ln := range strings.Split(patch, "\n") {
			if strings.HasPrefix(ln, "*** Update File: ") || strings.HasPrefix(ln, "*** Add File: ") {
				fp := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(ln, "*** Update File: "), "*** Add File: "))
				if fp != "" {
					k := strings.ToLower(fp)
					if edits[k] == 0 && len(*editedList) < 15 {
						*editedList = append(*editedList, filepath.Base(fp))
					}
					edits[k]++
				}
			}
		}
	case "read_file":
		rec.FileReads++
		if fp, ok := args["file_path"].(string); ok && fp != "" {
			reads[strings.ToLower(fp)]++
		}
	default:
		lowName := strings.ToLower(name)
		if strings.Contains(lowName, "tokgon") {
			rec.TokgonCalls++
		}
	}
}
