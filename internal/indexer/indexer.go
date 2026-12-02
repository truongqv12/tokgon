package indexer

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tokgon/internal/store"
)

const LargeOutputBytesThreshold = 10000 // ~2,500+ tokens in a single tool output

var testCmdRegex = regexp.MustCompile(`(?i)\b(go\s+test|npm\s+test|pnpm\s+test|yarn\s+test|npx\s+(vitest|jest|playwright)|vitest|pytest|cargo\s+test|dotnet\s+test|gradle\s+test|mvn\s+test)\b`)

type SyncSummary struct {
	ClaudeScanned      int   `json:"claude_scanned"`
	ClaudeUpdated      int   `json:"claude_updated"`
	AntigravityScanned int   `json:"antigravity_scanned"`
	AntigravityUpdated int   `json:"antigravity_updated"`
	CodexScanned       int   `json:"codex_scanned"`
	CodexUpdated       int   `json:"codex_updated"`
	ElapsedMs          int64 `json:"elapsed_ms"`
}

func SyncAll(st *store.Store, force bool) (SyncSummary, error) {
	start := time.Now()
	var sum SyncSummary

	home, err := os.UserHomeDir()
	if err != nil {
		return sum, err
	}

	var pending []store.SessionRecord
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		err := st.UpsertSessionsBatch(pending)
		pending = pending[:0]
		return err
	}

	// 1. Scan Claude Code (~/.claude/projects/**/*.jsonl)
	claudeRoot := filepath.Join(home, ".claude", "projects")
	if info, err := os.Stat(claudeRoot); err == nil && info.IsDir() {
		_ = filepath.WalkDir(claudeRoot, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
				return nil
			}
			sum.ClaudeScanned++
			fi, err := d.Info()
			if err != nil || fi.Size() == 0 {
				return nil
			}
			if !force && !st.NeedsSync(path, fi.ModTime().Unix(), fi.Size()) {
				return nil
			}
			rec, ok := ParseClaudeSession(path, fi)
			if ok {
				pending = append(pending, rec)
				sum.ClaudeUpdated++
				if len(pending) >= 100 {
					_ = flush()
				}
			}
			return nil
		})
	}

	// 2. Scan Antigravity (~/.gemini/antigravity/brain/*/.system_generated/logs/transcript.jsonl)
	agyBrain := filepath.Join(home, ".gemini", "antigravity", "brain")
	if entries, err := os.ReadDir(agyBrain); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			tPath := filepath.Join(agyBrain, ent.Name(), ".system_generated", "logs", "transcript.jsonl")
			fi, err := os.Stat(tPath)
			if err != nil || fi.Size() == 0 {
				continue
			}
			sum.AntigravityScanned++
			if !force && !st.NeedsSync(tPath, fi.ModTime().Unix(), fi.Size()) {
				continue
			}
			rec, ok := ParseAntigravitySession(ent.Name(), tPath, fi)
			if ok {
				pending = append(pending, rec)
				sum.AntigravityUpdated++
				if len(pending) >= 100 {
					_ = flush()
				}
			}
		}
	}

	// 3. Scan Codex CLI (~/.codex/sessions/**/rollout-*.jsonl)
	codexSessions := filepath.Join(home, ".codex", "sessions")
	if info, err := os.Stat(codexSessions); err == nil && info.IsDir() {
		_ = filepath.WalkDir(codexSessions, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return nil
			}
			low := strings.ToLower(d.Name())
			if !strings.HasPrefix(low, "rollout-") || !strings.HasSuffix(low, ".jsonl") {
				return nil
			}
			sum.CodexScanned++
			fi, err := d.Info()
			if err != nil || fi.Size() == 0 {
				return nil
			}
			if !force && !st.NeedsSync(path, fi.ModTime().Unix(), fi.Size()) {
				return nil
			}
			rec, ok := ParseCodexSession(path, fi)
			if ok {
				pending = append(pending, rec)
				sum.CodexUpdated++
				if len(pending) >= 100 {
					_ = flush()
				}
			}
			return nil
		})
	}

	if err := flush(); err != nil {
		return sum, err
	}
	sum.ElapsedMs = time.Since(start).Milliseconds()
	return sum, nil
}

// readJSONLLines safely reads arbitrarily long JSONL lines (up to 64MB per line) without bufio.Scanner ErrTooLong.
func readJSONLLines(path string, fn func(line []byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			fn(line)
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
	}
	return nil
}

func normalizeRepo(rawPath string) (string, string) {
	p := strings.TrimSpace(rawPath)
	p = strings.TrimPrefix(p, `.\\"`)
	p = strings.TrimPrefix(p, `.\"`)
	p = strings.Trim(p, " \t\r\n\"'`")
	p = strings.TrimPrefix(p, "file:///")
	p = strings.TrimPrefix(p, "file://")
	if p == "" {
		return "", ""
	}
	p = filepath.Clean(filepath.FromSlash(p))

	// Require an absolute path (Windows drive C:\ or Unix /)
	isWinAbs := len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	isUnixAbs := strings.HasPrefix(p, "/")
	if !isWinAbs && !isUnixAbs {
		return "", ""
	}
	if isWinAbs && p[0] >= 'a' && p[0] <= 'z' {
		p = strings.ToUpper(p[:1]) + p[1:]
	}

	lower := strings.ToLower(filepath.ToSlash(p))
	// Ignore internal agent system directories when inferring workspace
	if strings.Contains(lower, "/.gemini/") || strings.Contains(lower, "/.claude/") ||
		strings.Contains(lower, "/.agents/") || strings.Contains(lower, "/appdata/") ||
		strings.Contains(lower, "/windows/system32") {
		return "", ""
	}

	// Walk up to find .git root if directory still exists on disk
	cur := p
	if fi, err := os.Stat(cur); err == nil {
		if !fi.IsDir() {
			cur = filepath.Dir(cur)
		}
	} else if filepath.Ext(cur) != "" {
		cur = filepath.Dir(cur)
	}

	probe := cur
	for i := 0; i < 8; i++ {
		gitPath := filepath.Join(probe, ".git")
		if _, err := os.Stat(gitPath); err == nil {
			return probe, strings.ToLower(filepath.Base(probe))
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}

	// Fallback if repo was moved/deleted or not a git repo: take meaningful top project dir (e.g. D:\workspace\web-app)
	parts := strings.Split(filepath.ToSlash(cur), "/")
	if len(parts) >= 3 && strings.HasSuffix(parts[0], ":") {
		root := filepath.FromSlash(strings.Join(parts[:3], "/"))
		return root, strings.ToLower(parts[2])
	}
	return cur, strings.ToLower(filepath.Base(cur))
}

func estimateCostUSD(agent, model string, inTok, cacheReadTok, cacheWriteTok, outTok int64) float64 {
	m := strings.ToLower(model)
	// API-equivalent reference pricing per 1M tokens so user can compare economic weight across sessions
	inRate, crRate, cwRate, outRate := 3.0, 0.30, 3.75, 15.0 // Sonnet-tier baseline
	switch {
	case strings.Contains(m, "opus"):
		inRate, crRate, cwRate, outRate = 15.0, 1.50, 18.75, 75.0
	case strings.Contains(m, "haiku"):
		inRate, crRate, cwRate, outRate = 0.80, 0.08, 1.00, 4.0
	case agent == "antigravity" || strings.Contains(m, "gemini") || strings.Contains(m, "carbon"):
		if strings.Contains(m, "flash") || strings.Contains(m, "lite") {
			inRate, crRate, cwRate, outRate = 0.30, 0.03, 0.30, 2.50
		} else {
			inRate, crRate, cwRate, outRate = 2.00, 0.20, 2.00, 12.00
		}
	}
	return (float64(inTok)*inRate + float64(cacheReadTok)*crRate + float64(cacheWriteTok)*cwRate + float64(outTok)*outRate) / 1_000_000.0
}

func truncateUTF8(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxChars {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	return string(runes[:maxChars]) + "…"
}
