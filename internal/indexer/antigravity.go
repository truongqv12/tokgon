package indexer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tokgon/internal/redact"
	"tokgon/internal/store"
)

type agyToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type agyStep struct {
	StepIndex        int             `json:"step_index"`
	Source           string          `json:"source"`
	Type             string          `json:"type"`
	Status           string          `json:"status"`
	CreatedAt        string          `json:"created_at"`
	Model            string          `json:"model"`
	InputTokens      int64           `json:"input_tokens"`
	CacheReadTokens  int64           `json:"cache_read_tokens"`
	OutputTokens     int64           `json:"output_tokens"`
	Thinking         string          `json:"thinking"`
	Content          json.RawMessage `json:"content"`
	ToolCalls        []agyToolCall   `json:"tool_calls"`
	TruncatedFields  []string        `json:"truncated_fields"`
}

func ParseAntigravitySession(convID, path string, fi os.FileInfo) (store.SessionRecord, bool) {
	rec, _, ok := ParseAntigravitySessionWithEvents(convID, path, fi)
	return rec, ok
}

func ParseAntigravitySessionWithEvents(convID, path string, fi os.FileInfo) (store.SessionRecord, []store.TranscriptTokgonEvent, bool) {
	rec := store.SessionRecord{
		SessionID:     "agy:" + convID,
		Agent:         "antigravity",
		SourceFile:    path,
		FileMtimeUnix: fi.ModTime().Unix(),
		FileSizeBytes: fi.Size(),
	}

	modelCounts := make(map[string]int)
	repoVotes := make(map[string]int)
	repoNames := make(map[string]string)
	readCounts := make(map[string]int)
	editCounts := make(map[string]int)
	var editedFilesList []string
	var firstTS, lastTS time.Time
	var lastAssistantText string
	var swarmAssignPrompt string
	var lastPendingTokgonCmd string
	var tokgonEvents []store.TranscriptTokgonEvent

	votePath := func(candidate string) {
		rp, rn := normalizeRepo(candidate)
		if rp != "" {
			repoVotes[rp]++
			repoNames[rp] = rn
		}
	}

	_ = readJSONLLines(path, func(raw []byte) {
		var st agyStep
		if err := json.Unmarshal(raw, &st); err != nil {
			return
		}
		if st.CreatedAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, st.CreatedAt); err == nil {
				if firstTS.IsZero() || t.Before(firstTS) {
					firstTS = t
				}
				if lastTS.IsZero() || t.After(lastTS) {
					lastTS = t
				}
			}
		}

		switch st.Type {
		case "SYSTEM_MESSAGE":
			if swarmAssignPrompt == "" && len(st.Content) > 0 {
				var sysTxt string
				if json.Unmarshal(st.Content, &sysTxt) == nil {
					if brief := extractSwarmAssignmentBrief(sysTxt); brief != "" {
						swarmAssignPrompt = redact.CleanAndTruncate(brief, 1200)
					}
				}
			}

		case "USER_INPUT":
			var txt string
			if err := json.Unmarshal(st.Content, &txt); err == nil {
				hadSummaryOnly := strings.Contains(txt, "<CONTEXT_SUMMARY>") && !strings.Contains(txt, "<USER_REQUEST>")
				txt = stripAntigravityPromptXML(txt)
				if txt != "" && !hadSummaryOnly {
					rec.UserTurns++
					if rec.LastUserPrompt == "" || len([]rune(txt)) >= 10 {
						rec.LastUserPrompt = redact.CleanAndTruncate(txt, 800)
					}
				}
			}

		case "PLANNER_RESPONSE":
			rec.AssistantSteps++
			if st.Model != "" {
				modelCounts[st.Model]++
			}
			// Note: In Antigravity transcript.jsonl, input_tokens includes total prompt or uncached depending on version;
			// if input_tokens > cache_read_tokens, uncached is (input_tokens - cache_read_tokens).
			uncached := st.InputTokens
			if st.CacheReadTokens > 0 && st.InputTokens >= st.CacheReadTokens {
				uncached = st.InputTokens - st.CacheReadTokens
			}
			rec.InputTokens += uncached
			rec.CacheReadTokens += st.CacheReadTokens
			rec.OutputTokens += st.OutputTokens
			if st.Thinking != "" {
				rec.ThinkingTokens += int64(len(st.Thinking) / 4)
			}

			var txt string
			if len(st.Content) > 0 && json.Unmarshal(st.Content, &txt) == nil && strings.TrimSpace(txt) != "" {
				lastAssistantText = txt
			}

			for _, tc := range st.ToolCalls {
				rec.ToolCalls++
				if cmdOrCall := classifyAgyToolWithCmd(tc.Name, tc.Args, &rec, readCounts, editCounts, &editedFilesList, votePath, &lastAssistantText); cmdOrCall != "" {
					lastPendingTokgonCmd = cmdOrCall
				}
			}

		case "GENERIC":
			// Parse verified token savings & full input/output reported by [Tokgon ...] CLI/MCP tool outputs
			if len(st.Content) > 0 {
				var outTxt string
				if json.Unmarshal(st.Content, &outTxt) != nil {
					outTxt = string(st.Content)
				}
				if idx := strings.Index(outTxt, "[Tokgon "); idx >= 0 {
					cleanOut := strings.TrimSpace(outTxt[idx:])
					var saved int64
					if m := tokgonOutputSavedRegex.FindStringSubmatch(cleanOut); len(m) == 2 {
						saved, _ = strconv.ParseInt(m[1], 10, 64)
						if saved > 0 {
							rec.TokgonTokensSaved += saved
						}
					}
					caller := "decide"
					lowOut := strings.ToLower(cleanOut)
					if strings.HasPrefix(lowOut, "[tokgon context ranker") {
						caller = "rank_context"
					} else if strings.HasPrefix(lowOut, "[tokgon log filter") {
						caller = "filter_log"
					}
					tokgonEvents = append(tokgonEvents, store.TranscriptTokgonEvent{
						SessionID:    rec.SessionID,
						CreatedAt:    st.CreatedAt,
						Caller:       caller,
						InputCommand: lastPendingTokgonCmd,
						OutputText:   redact.CleanAndTruncate(cleanOut, 8000),
						TokensSaved:  int(saved),
					})
				}
			}
			// Tool outputs in transcript.jsonl (notice truncated_fields marks >4KB outputs!)
			if len(st.TruncatedFields) > 0 || len(st.Content) >= LargeOutputBytesThreshold {
				rec.LargeOutputs++
				est := int64(len(st.Content) / 4)
				if len(st.TruncatedFields) > 0 && est < 3000 {
					est = 3000
				}
				rec.LargeOutputTokens += est
			}
		}
	})

	if rec.AssistantSteps == 0 && rec.UserTurns == 0 {
		return rec, nil, false
	}
	if rec.LastUserPrompt == "" && swarmAssignPrompt != "" {
		rec.LastUserPrompt = swarmAssignPrompt
	}

	bestModel, bestCnt := "", 0
	for m, c := range modelCounts {
		if c > bestCnt {
			bestCnt = c
			bestModel = m
		}
	}
	rec.Model = bestModel

	bestRepo, bestVote := "", 0
	for rp, v := range repoVotes {
		if v > bestVote {
			bestVote = v
			bestRepo = rp
		}
	}
	rec.RepoPath = bestRepo
	rec.RepoName = repoNames[bestRepo]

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

	rec.EstAPICostUSD = estimateCostUSD("antigravity", rec.Model, rec.InputTokens, rec.CacheReadTokens, 0, rec.OutputTokens)
	rec.StopSummary = buildStopSummary(editedFilesList, rec.TestRuns, rec.CommandRuns, lastAssistantText)
	return rec, tokgonEvents, true
}

func classifyAgyTool(name string, rawArgs json.RawMessage, rec *store.SessionRecord, reads, edits map[string]int, editedList *[]string, votePath func(string)) {
	var unused string
	_ = classifyAgyToolWithCmd(name, rawArgs, rec, reads, edits, editedList, votePath, &unused)
}

func classifyAgyToolWithCmd(name string, rawArgs json.RawMessage, rec *store.SessionRecord, reads, edits map[string]int, editedList *[]string, votePath func(string), lastAssistant *string) string {
	var args map[string]any
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		var nested string
		if json.Unmarshal(rawArgs, &nested) == nil {
			_ = json.Unmarshal([]byte(nested), &args)
		}
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && v != "" {
				var unq string
				if strings.HasPrefix(v, "\"") && json.Unmarshal([]byte(v), &unq) == nil {
					return unq
				}
				return v
			}
		}
		return ""
	}

	var matchedTokgonCmd string
	switch name {
	case "call_mcp_tool":
		srv := strings.ToLower(getStr("ServerName", "server_name"))
		tname := strings.ToLower(getStr("ToolName", "tool_name"))
		if srv == "tokgon" || strings.HasPrefix(tname, "tokgon_") {
			rec.TokgonCalls++
			if subArgs, ok := args["Arguments"]; ok {
				b, _ := json.Marshal(subArgs)
				matchedTokgonCmd = tname + " " + string(b)
			} else {
				matchedTokgonCmd = tname
			}
		}
	case "post_message", "send_message":
		if msg := getStr("text", "Message", "message", "content"); strings.TrimSpace(msg) != "" && lastAssistant != nil {
			*lastAssistant = msg
		}
	case "read_file", "view_file", "view_file_outline", "view_code_item":
		rec.FileReads++
		if fp := getStr("Path", "AbsolutePath", "File"); fp != "" {
			votePath(fp)
			key := strings.ToLower(filepath.Clean(fp))
			reads[key]++
		}
	case "edit_file", "write_file", "replace_file_content", "multi_replace_file_content":
		rec.FileEdits++
		if fp := getStr("Path", "TargetFile"); fp != "" {
			votePath(fp)
			key := strings.ToLower(filepath.Clean(fp))
			if edits[key] == 0 && len(*editedList) < 15 {
				*editedList = append(*editedList, filepath.Base(fp))
			}
			edits[key]++
		}
	case "grep_search", "find_by_name", "list_dir":
		if sp := getStr("SearchPath", "SearchDirectory", "DirectoryPath"); sp != "" {
			votePath(sp)
		}
	case "run_command":
		rec.CommandRuns++
		if cwd := getStr("Cwd"); cwd != "" {
			votePath(cwd)
		}
		cmd := getStr("CommandLine")
		if testCmdRegex.MatchString(cmd) {
			rec.TestRuns++
		}
		if tokgonCmdRegex.MatchString(cmd) {
			rec.TokgonCalls++
			matchedTokgonCmd = cmd
		}
	default:
		lowName := strings.ToLower(name)
		if strings.HasPrefix(lowName, "tokgon_") || strings.HasPrefix(lowName, "mcp_tokgon") || strings.HasPrefix(lowName, "mcp__tokgon") {
			rec.TokgonCalls++
			matchedTokgonCmd = lowName + " " + string(rawArgs)
		}
	}
	return matchedTokgonCmd
}

var (
	tokgonOutputSavedRegex = regexp.MustCompile(`(?i)\[Tokgon [^\]]*?~(\d+)\s+(?:read\s+)?tokens\s+(?:saved|avoided)`)
	agySystemBlocksRegex   = regexp.MustCompile(`(?is)<(CONTEXT_SUMMARY|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|EPHEMERAL_MESSAGE|TASK_NOTIFICATION)\b[^>]*>.*?</(CONTEXT_SUMMARY|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|EPHEMERAL_MESSAGE|TASK_NOTIFICATION)>`)
)

func extractSwarmAssignmentBrief(raw string) string {
	s := raw
	if idx := strings.Index(s, "<SYSTEM_MESSAGE>"); idx >= 0 {
		s = s[idx+len("<SYSTEM_MESSAGE>"):]
		if end := strings.Index(s, "</SYSTEM_MESSAGE>"); end >= 0 {
			s = s[:end]
		}
	}
	s = strings.TrimSpace(s)
	if strings.Contains(s, "sender=system") && strings.Contains(s, "[swarm] new board message") {
		return ""
	}
	if idx := strings.Index(s, "content="); idx >= 0 {
		s = strings.TrimSpace(s[idx+len("content="):])
	}
	if len(s) < 20 {
		return ""
	}
	return s
}

func stripAntigravityPromptXML(raw string) string {
	s := agySystemBlocksRegex.ReplaceAllString(raw, "")
	if openIdx := strings.LastIndex(s, "<USER_REQUEST>"); openIdx >= 0 {
		inner := s[openIdx+len("<USER_REQUEST>"):]
		if closeIdx := strings.Index(inner, "</USER_REQUEST>"); closeIdx >= 0 {
			inner = inner[:closeIdx]
		}
		s = inner
	}
	s = strings.ReplaceAll(s, "<USER_REQUEST>", "")
	s = strings.ReplaceAll(s, "</USER_REQUEST>", "")
	return strings.TrimSpace(s)
}
