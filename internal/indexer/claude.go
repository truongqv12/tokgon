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

type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

type claudeContentBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	Content  json.RawMessage `json:"content"`
}

type claudeLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Message   *struct {
		ID      string          `json:"id"`
		Role    string          `json:"role"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *claudeUsage    `json:"usage"`
	} `json:"message"`
}

func ParseClaudeSession(path string, fi os.FileInfo) (store.SessionRecord, bool) {
	baseName := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	slashPath := filepath.ToSlash(path)
	lowSlash := strings.ToLower(slashPath)
	isSubagent := strings.Contains(lowSlash, "/subagents/") || strings.HasPrefix(baseName, "agent-")
	parentSessionID := ""
	workerRole := ""
	if idx := strings.Index(lowSlash, "/subagents/"); idx > 0 {
		parentDir := filepath.Base(slashPath[:idx])
		if parentDir != "" && parentDir != "." && parentDir != "/" {
			parentSessionID = "claude:" + parentDir
			workerRole = baseName
		}
	}

	rec := store.SessionRecord{
		SessionID:       "claude:" + baseName,
		Agent:           "claude",
		IsSubagent:      isSubagent,
		ParentSessionID: parentSessionID,
		WorkerRole:      workerRole,
		SourceFile:      path,
		FileMtimeUnix:   fi.ModTime().Unix(),
		FileSizeBytes:   fi.Size(),
	}

	// Deduplicate Claude streaming chunks that share the same message.id!
	msgUsages := make(map[string]claudeUsage)
	modelCounts := make(map[string]int)
	readCounts := make(map[string]int)
	editCounts := make(map[string]int)
	var firstTS, lastTS time.Time
	var lastAssistantText string
	var editedFilesList []string

	_ = readJSONLLines(path, func(raw []byte) {
		var ln claudeLine
		if err := json.Unmarshal(raw, &ln); err != nil {
			return
		}
		if ln.Cwd != "" && rec.RepoPath == "" {
			rp, rn := normalizeRepo(ln.Cwd)
			if rp != "" {
				rec.RepoPath = rp
				rec.RepoName = rn
			}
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

		if ln.Message == nil {
			return
		}

		switch ln.Message.Role {
		case "user":
			// Could be a real user text message or a tool_result array
			var plain string
			if err := json.Unmarshal(ln.Message.Content, &plain); err == nil {
				plain = strings.TrimSpace(plain)
				if plain != "" && !strings.HasPrefix(plain, "<local-command") {
					rec.UserTurns++
					rec.LastUserPrompt = redact.CleanAndTruncate(plain, 800)
				}
				return
			}
			var blocks []claudeContentBlock
			if err := json.Unmarshal(ln.Message.Content, &blocks); err == nil {
				hasUserText := false
				for _, b := range blocks {
					switch b.Type {
					case "text":
						txt := strings.TrimSpace(b.Text)
						if txt != "" && !strings.HasPrefix(txt, "<system-reminder>") {
							hasUserText = true
							rec.LastUserPrompt = redact.CleanAndTruncate(txt, 800)
						}
					case "tool_result":
						n := len(b.Content)
						if n >= LargeOutputBytesThreshold {
							rec.LargeOutputs++
							rec.LargeOutputTokens += int64(n / 4)
						}
					}
				}
				if hasUserText {
					rec.UserTurns++
				}
			}

		case "assistant":
			if ln.Message.Model != "" && !strings.HasPrefix(ln.Message.Model, "<") {
				modelCounts[ln.Message.Model]++
			}
			if ln.Message.Usage != nil {
				mid := ln.Message.ID
				if mid == "" {
					// Fallback if synthetic message without ID
					mid = ln.Timestamp
				}
				prev := msgUsages[mid]
				u := *ln.Message.Usage
				if u.InputTokens > prev.InputTokens {
					prev.InputTokens = u.InputTokens
				}
				if u.CacheCreationInputTokens > prev.CacheCreationInputTokens {
					prev.CacheCreationInputTokens = u.CacheCreationInputTokens
				}
				if u.CacheReadInputTokens > prev.CacheReadInputTokens {
					prev.CacheReadInputTokens = u.CacheReadInputTokens
				}
				if u.OutputTokens > prev.OutputTokens {
					prev.OutputTokens = u.OutputTokens
				}
				msgUsages[mid] = prev
			}

			var blocks []claudeContentBlock
			if err := json.Unmarshal(ln.Message.Content, &blocks); err == nil {
				for _, b := range blocks {
					switch b.Type {
					case "thinking":
						rec.ThinkingTokens += int64(len(b.Thinking) / 4)
					case "text":
						if strings.TrimSpace(b.Text) != "" {
							lastAssistantText = b.Text
						}
					case "tool_use":
						rec.ToolCalls++
						classifyClaudeTool(b.Name, b.Input, &rec, readCounts, editCounts, &editedFilesList)
					}
				}
			}
		}
	})

	if len(msgUsages) == 0 && rec.UserTurns == 0 && rec.ToolCalls == 0 {
		return rec, false
	}

	rec.AssistantSteps = len(msgUsages)
	for _, u := range msgUsages {
		rec.InputTokens += u.InputTokens
		rec.CacheWriteTokens += u.CacheCreationInputTokens
		rec.CacheReadTokens += u.CacheReadInputTokens
		rec.OutputTokens += u.OutputTokens
	}

	bestModel := ""
	bestCnt := 0
	for m, c := range modelCounts {
		if c > bestCnt {
			bestCnt = c
			bestModel = m
		}
	}
	rec.Model = bestModel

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

	rec.EstAPICostUSD = estimateCostUSD("claude", rec.Model, rec.InputTokens, rec.CacheReadTokens, rec.CacheWriteTokens, rec.OutputTokens)
	rec.StopSummary = buildStopSummary(editedFilesList, rec.TestRuns, rec.CommandRuns, lastAssistantText)
	return rec, true
}

func classifyClaudeTool(name string, rawInput json.RawMessage, rec *store.SessionRecord, reads, edits map[string]int, editedList *[]string) {
	var args map[string]any
	_ = json.Unmarshal(rawInput, &args)
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}

	switch name {
	case "Read", "View":
		rec.FileReads++
		if fp := getStr("file_path", "path"); fp != "" {
			key := strings.ToLower(filepath.Clean(fp))
			reads[key]++
		}
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		rec.FileEdits++
		if fp := getStr("file_path", "path", "notebook_path"); fp != "" {
			key := strings.ToLower(filepath.Clean(fp))
			if edits[key] == 0 && len(*editedList) < 15 {
				*editedList = append(*editedList, filepath.Base(fp))
			}
			edits[key]++
		}
	case "Bash", "PowerShell":
		rec.CommandRuns++
		cmd := getStr("command")
		if testCmdRegex.MatchString(cmd) {
			rec.TestRuns++
		}
		if tokgonCmdRegex.MatchString(cmd) {
			rec.TokgonCalls++
		}
	default:
		lowName := strings.ToLower(name)
		if strings.HasPrefix(lowName, "mcp__tokgon") || strings.HasPrefix(lowName, "tokgon_") {
			rec.TokgonCalls++
		}
	}
}

func buildStopSummary(editedFiles []string, testRuns, cmdRuns int, lastReply string) string {
	var b strings.Builder
	if len(editedFiles) > 0 {
		b.WriteString("Edited files: " + strings.Join(editedFiles, ", ") + "\n")
	} else {
		b.WriteString("Edited files: none\n")
	}
	b.WriteString("Commands run: ")
	if cmdRuns == 0 {
		b.WriteString("0 (tests: 0)\n")
	} else {
		b.WriteString(strings.Join([]string{itoa(cmdRuns), " (tests: ", itoa(testRuns), ")\n"}, ""))
	}
	if lastReply != "" {
		b.WriteString("Final reply: " + redact.CleanAndTruncate(lastReply, 500))
	}
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
