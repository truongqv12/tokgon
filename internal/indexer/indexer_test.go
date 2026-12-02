package indexer

import (
	"os"
	"path/filepath"
	"testing"

	"tokgon/internal/store"
)

func TestSwarmLinkingAndConversationInspection(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "tokgon.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	coordUUID := "ebd78a82-1afb-4edf-a1e2-50a0be0fba72"
	workerUUID := "5f5c107f-d811-47c5-8408-d2ae4795bbcc"

	convDir := filepath.Join(tmp, coordUUID)
	swarmDir := filepath.Join(convDir, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	membersJSON := `{
  "title": "Dual-Track Dubbing V2",
  "members": {
    "coordinator": {"conversation_id": "` + coordUUID + `", "role": "coordinator"},
    "dub-core": {"conversation_id": "` + workerUUID + `", "role": "worker"}
  }
}`
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(membersJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// Write a transcript for worker with 1 CLI tokgon call and 1 MCP tokgon call
	workerLogDir := filepath.Join(tmp, workerUUID, ".system_generated", "logs")
	_ = os.MkdirAll(workerLogDir, 0o755)
	workerTranscript := filepath.Join(workerLogDir, "transcript.jsonl")
	lines := `{"step_index":1,"type":"USER_INPUT","created_at":"2026-12-02T01:00:00Z","content":"\"Implement dubbing core\""}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-02T01:01:00Z","model":"gemini-4-neon-high","input_tokens":5000,"cache_read_tokens":4000,"output_tokens":300,"tool_calls":[{"name":"run_command","args":{"CommandLine":"pytest 2>&1 | tokgon filter-log --query \"AssertionError\""}},{"name":"call_mcp_tool","args":{"ServerName":"tokgon","ToolName":"tokgon_rank_context"}}]}` + "\n"
	if err := os.WriteFile(workerTranscript, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(workerTranscript)
	wRec, ok := ParseAntigravitySession(workerUUID, workerTranscript, fi)
	if !ok {
		t.Fatalf("expected ParseAntigravitySession ok")
	}
	if wRec.TokgonCalls != 2 {
		t.Fatalf("expected 2 TokgonCalls in worker transcript, got %d", wRec.TokgonCalls)
	}

	cRec := store.SessionRecord{
		SessionID:       "agy:" + coordUUID,
		Agent:           "antigravity",
		RepoPath:        `D:\workspace\ntdauto`,
		RepoName:        "ntdauto",
		Model:           "gemini-4-carbon-high",
		StartedAt:       "2026-12-02T00:55:00Z",
		EndedAt:         "2026-12-02T01:05:00Z",
		UserTurns:       3,
		AssistantSteps:  10,
		InputTokens:     12000,
		CacheReadTokens: 88000,
		OutputTokens:    1500,
		LargeOutputs:    4,
		FileMtimeUnix:   fi.ModTime().Unix(),
	}

	if err := st.UpsertSessionsBatch([]store.SessionRecord{cRec, wRec}); err != nil {
		t.Fatalf("upsert batch: %v", err)
	}
	links := CollectAntigravityLinks(coordUUID, convDir)
	if err := st.ApplySubagentLinks(links); err != nil {
		t.Fatalf("apply links: %v", err)
	}

	// Verify worktree path auto-resolves to the exact swarm worker session!
	resolved := st.ResolveActiveSessionForPath(`/C:/Users/truon/.gemini/antigravity/worktrees/` + coordUUID + `/swarm-dub-core-96b2a77f`)
	if resolved != "agy:"+workerUUID {
		t.Fatalf("expected worktree resolution agy:%s, got %s", workerUUID, resolved)
	}

	// Verify synthetic benchmark logs NEVER pollute live traffic or session inspection
	st.RecordDecisionLog(store.DecisionLogRecord{
		SessionID:    "agy:" + workerUUID,
		Caller:       "filter_log",
		Provider:     "cloudflare[cf-free-1]",
		EndpointName: "cf-free-1",
		HumanSummary: "500 -> 40 lines (-4200 tok)",
		TokensSaved:  4200,
		Status:       "ok",
		IsSynthetic:  false,
	})
	st.RecordDecisionLog(store.DecisionLogRecord{
		Caller:       "bench",
		Provider:     "cloudflare[cf-free-1]",
		EndpointName: "cf-free-1",
		TokensSaved:  99999,
		Status:       "ok",
		IsSynthetic:  true,
	})

	rt := st.GetRouterTrafficSummary()
	if rt.TotalCalls != 1 || rt.TotalTokensSaved != 4200 {
		t.Fatalf("synthetic leak detected: TotalCalls=%d TotalTokensSaved=%d", rt.TotalCalls, rt.TotalTokensSaved)
	}

	ins, err := st.InspectConversation(coordUUID)
	if err != nil || !ins.Found {
		t.Fatalf("inspect conversation failed: err=%v found=%v", err, ins.Found)
	}
	if ins.MemberCount != 2 {
		t.Fatalf("expected 2 swarm members, got %d", ins.MemberCount)
	}
	if ins.Title != "Dual-Track Dubbing V2" {
		t.Fatalf("expected swarm title, got %q", ins.Title)
	}
	if !ins.IsUsingTokgon || ins.TranscriptTokgonCalls != 2 || ins.LiveRouterCalls != 1 || ins.TokensSavedByTokgon != 4200 {
		t.Fatalf("unexpected usage telemetry: %+v", ins)
	}
}
