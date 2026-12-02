package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"tokgon/internal/config"
	"tokgon/internal/contextrank"
	"tokgon/internal/decision"
	"tokgon/internal/indexer"
	"tokgon/internal/logfilter"
	"tokgon/internal/store"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeStdio runs a zero-dependency MCP JSON-RPC 2.0 server over stdin/stdout (newline-delimited JSON).
func ServeStdio(cfg config.Settings, st *store.Store, eng *decision.Engine) error {
	reader := bufio.NewReaderSize(os.Stdin, 1024*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" && strings.HasPrefix(trimmed, "{") {
				if resp := handleRPC([]byte(trimmed), cfg, st, eng); resp != nil {
					b, _ := json.Marshal(resp)
					_, _ = os.Stdout.Write(append(b, '\n'))
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func handleRPC(raw []byte, cfg config.Settings, st *store.Store, eng *decision.Engine) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return nil
	}

	switch req.Method {
	case "initialize":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "tokgon",
					"version": config.Version,
				},
			},
		}

	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": []map[string]any{
					{
						"name":        "tokgon_filter_log",
						"description": "Compress huge noisy build/test/crash logs (>300 lines) down to root-cause error lines using Go deduplication + Clef/Jev decision scoring, saving uncached tokens.",
						"inputSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"file_path": map[string]any{"type": "string", "description": "Path to large log file on disk."},
								"text":      map[string]any{"type": "string", "description": "Inline log text if not in a file."},
								"query":     map[string]any{"type": "string", "description": "Optional symptom/error focus query."},
								"max_lines": map[string]any{"type": "integer", "description": "Max lines to keep (default 80)."},
							},
						},
					},
					{
						"name":        "tokgon_rank_context",
						"description": "Search and semantically rank the most relevant source files in a repository for a task/bug query using fast local scanning + Clef/Jev scoring so you read only top relevant files instead of 20+ files.",
						"inputSchema": map[string]any{
							"type":     "object",
							"required": []string{"query"},
							"properties": map[string]any{
								"query":     map[string]any{"type": "string", "description": "Bug symptom, feature description, or module question."},
								"repo_path": map[string]any{"type": "string", "description": "Repository root path (defaults to current working directory)."},
								"top_k":     map[string]any{"type": "integer", "description": "Number of top ranked files to return (default 8)."},
							},
						},
					},
					{
						"name":        "tokgon_decide",
						"description": "Offload a fast structured System-1 decision (yes/no noul, multi-option choice, or rubric score) to Cloudflare Clef or TypeSafe Jev (0 output tokens, SQLite cached).",
						"inputSchema": map[string]any{
							"type":     "object",
							"required": []string{"state", "question"},
							"properties": map[string]any{
								"state":    map[string]any{"type": "string", "description": "Context/evidence to evaluate (<12KB, auto-redacted)."},
								"question": map[string]any{"type": "string", "description": "Question or rubric instruction."},
								"options": map[string]any{
									"type":        "array",
									"items":       map[string]any{"type": "string"},
									"description": "Optional discrete choices; omit for binary yes/no probability (noul).",
								},
							},
						},
					},
				},
			},
		}

	case "tools/call":
		var call struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &call); err != nil {
			return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params"}}
		}
		text, isErr := executeMCPTool(call.Name, call.Arguments, cfg, st, eng)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": text},
				},
				"isError": isErr,
			},
		}

	default:
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		}
	}
}

func executeMCPTool(name string, args map[string]any, _ config.Settings, st *store.Store, eng *decision.Engine) (string, bool) {
	sidArg, _ := args["session_id"].(string)
	if strings.TrimSpace(sidArg) == "" && st != nil {
		// Ensure brand-new first-turn conversations are indexed before resolving active session ID
		_, _ = indexer.SyncAll(st, false)
	}
	switch name {
	case "tokgon_filter_log":
		fp, _ := args["file_path"].(string)
		txt, _ := args["text"].(string)
		q, _ := args["query"].(string)
		sid, _ := args["session_id"].(string)
		maxL := 80
		if v, ok := args["max_lines"].(float64); ok && v > 0 {
			maxL = int(v)
		}
		if fp == "" && txt == "" {
			return "Error: provide either file_path or text.", true
		}
		res, err := logfilter.Compress(context.Background(), logfilter.Options{
			Text:      txt,
			FilePath:  fp,
			Query:     q,
			MaxLines:  maxL,
			Source:    "mcp",
			SessionID: sid,
		}, eng, st)
		if err != nil {
			return "Error reading/filtering log: " + err.Error(), true
		}
		header := fmt.Sprintf("[Tokgon Log Filter | %d -> %d lines | ~%d tokens saved | engine: %s | %dms]\n\n",
			res.RawLines, res.KeptLines, res.TokensSaved, res.Provider, res.LatencyMs)
		return header + res.FilteredText, false

	case "tokgon_rank_context":
		q, _ := args["query"].(string)
		rp, _ := args["repo_path"].(string)
		sid, _ := args["session_id"].(string)
		topK := 8
		if v, ok := args["top_k"].(float64); ok && v > 0 {
			topK = int(v)
		}
		if strings.TrimSpace(q) == "" {
			return "Error: query is required.", true
		}
		res, err := contextrank.RankWithOptions(context.Background(), contextrank.RankOptions{
			RepoRoot:  rp,
			Query:     q,
			TopK:      topK,
			SessionID: sid,
		}, eng, st)
		if err != nil {
			return "Context rank error: " + err.Error(), true
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "[Tokgon Context Ranker | %d candidates -> top %d | ~%d read tokens avoided | engine: %s | %dms]\n\n",
			res.TotalCandidates, len(res.RankedFiles), res.EstTokensAvoided, res.Provider, res.LatencyMs)
		for idx, c := range res.RankedFiles {
			fmt.Fprintf(&sb, "%d. %s (score=%.1f", idx+1, c.RelPath, c.CombinedScore)
			if c.SemanticProb > 0 {
				fmt.Fprintf(&sb, ", prob=%.0f%%", c.SemanticProb*100)
			}
			fmt.Fprintf(&sb, ", %d bytes)\n", c.FileBytes)
			for _, ln := range c.SampleLines {
				fmt.Fprintf(&sb, "   %s\n", ln)
			}
		}
		return sb.String(), false

	case "tokgon_decide":
		state, _ := args["state"].(string)
		question, _ := args["question"].(string)
		sid, _ := args["session_id"].(string)
		if strings.TrimSpace(state) == "" || strings.TrimSpace(question) == "" {
			return "Error: state and question are required.", true
		}
		if eng == nil {
			return "Decision provider not configured yet. Run `tokgon auth cloudflare` or `tokgon auth jev`.", true
		}
		if sid == "" && st != nil {
			if cwd, err := os.Getwd(); err == nil {
				sid = st.ResolveActiveSessionForPath(cwd)
			}
		}
		q := decision.Question{
			Type:         decision.QuestionNoul,
			Instructions: question,
		}
		if rawOpts, ok := args["options"].([]any); ok && len(rawOpts) >= 2 {
			q.Type = decision.QuestionChoice
			for _, o := range rawOpts {
				if s, ok := o.(string); ok && s != "" {
					q.Options = append(q.Options, s)
				}
			}
		}
		resp, err := eng.Decide(context.Background(), decision.Request{
			Caller:       "mcp_decide",
			SessionID:    sid,
			HumanSummary: question,
			State:        state,
			Questions:    map[string]decision.Question{"decision": q},
		})
		if err != nil {
			return "Decision error: " + err.Error(), true
		}
		b, _ := json.MarshalIndent(resp, "", "  ")
		return string(b), false

	default:
		return "Unknown tool: " + name, true
	}
}
