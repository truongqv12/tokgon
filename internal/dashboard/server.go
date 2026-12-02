package dashboard

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"tokgon/internal/audit"
	"tokgon/internal/bench"
	"tokgon/internal/config"
	"tokgon/internal/creds"
	"tokgon/internal/decision"
	"tokgon/internal/indexer"
	"tokgon/internal/store"
)

//go:embed ui/index.html
var embeddedHTML []byte

type PoolEndpointView struct {
	Name                 string  `json:"name"`
	Kind                 string  `json:"kind"`
	Tier                 string  `json:"tier"`
	Model                string  `json:"model"`
	AccountIDMask        string  `json:"account_id_mask,omitempty"`
	SecretMask           string  `json:"secret_mask"`
	Source               string  `json:"source"`
	Enabled              bool    `json:"enabled"`
	Status               string  `json:"status"` // "ready" | "cooldown" | "quota_cap" | "disabled"
	CooldownRemainingSec int64   `json:"cooldown_remaining_sec"`
	TodayRequests        int     `json:"today_requests"`
	TodayTokens          int     `json:"today_tokens"`
	TodayNeurons         float64 `json:"today_neurons"`
	DailyNeuronLimit     int     `json:"daily_neuron_limit"`
	AllTimeRequests      int     `json:"all_time_requests"`
	AllTimeTokens        int     `json:"all_time_tokens"`
	AllTimeNeurons       float64 `json:"all_time_neurons"`
	CacheHitsSaved       int     `json:"cache_hits_saved"`
	Errors               int     `json:"errors"`
	LastLatencyMs        int64   `json:"last_latency_ms"`
	LastError            string  `json:"last_error,omitempty"`
}

func buildPoolViews(cfg config.Settings, st *store.Store) []PoolEndpointView {
	pool, err := creds.LoadPool()
	if err != nil || len(pool) == 0 {
		return []PoolEndpointView{}
	}
	todayMap, _ := st.GetTodayEndpointStats()
	allMap, _ := st.GetAllTimeEndpointStats()
	cacheHits := st.GetEndpointCacheHits()
	nowUnix := time.Now().Unix()

	out := make([]PoolEndpointView, 0, len(pool))
	for _, ep := range pool {
		td := todayMap[ep.Name]
		al := allMap[ep.Name]
		model := ep.Model
		limit := 0
		if ep.Kind == "cloudflare" {
			if model == "" {
				model = cfg.CloudflareModel
			}
			if strings.EqualFold(ep.Tier, "free") {
				limit = cfg.DailyNeuronLimit
			}
		} else {
			if model == "" {
				model = cfg.JevModel
			}
		}

		status := "ready"
		var remSec int64
		if !ep.Enabled {
			status = "disabled"
		} else if td.CooldownUntilUnix > nowUnix {
			status = "cooldown"
			remSec = td.CooldownUntilUnix - nowUnix
		} else if limit > 0 && td.NeuronsUsed >= float64(limit) {
			status = "quota_cap"
		}

		lat := td.LastLatencyMs
		if lat == 0 {
			lat = al.LastLatencyMs
		}
		lastErr := td.LastError
		if lastErr == "" {
			lastErr = al.LastError
		}
		accMask := ""
		if ep.AccountID != "" {
			accMask = creds.Mask(ep.AccountID)
		}

		out = append(out, PoolEndpointView{
			Name:                 ep.Name,
			Kind:                 ep.Kind,
			Tier:                 ep.Tier,
			Model:                model,
			AccountIDMask:        accMask,
			SecretMask:           creds.Mask(ep.Secret),
			Source:               ep.Source,
			Enabled:              ep.Enabled,
			Status:               status,
			CooldownRemainingSec: remSec,
			TodayRequests:        td.Requests,
			TodayTokens:          td.InputTokens,
			TodayNeurons:         td.NeuronsUsed,
			DailyNeuronLimit:     limit,
			AllTimeRequests:      al.Requests,
			AllTimeTokens:        al.InputTokens,
			AllTimeNeurons:       al.NeuronsUsed,
			CacheHitsSaved:       cacheHits[ep.Name],
			Errors:               al.Errors,
			LastLatencyMs:        lat,
			LastError:            lastErr,
		})
	}
	return out
}

func Serve(port int, autoOpen bool, st *store.Store) error {
	if port <= 0 {
		port = 19460
	}
	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(embeddedHTML)
	})

	mux.HandleFunc("/api/summary", func(w http.ResponseWriter, r *http.Request) {
		days, _ := strconv.Atoi(r.URL.Query().Get("days"))
		agent := r.URL.Query().Get("agent")
		repo := r.URL.Query().Get("repo")
		sortBy := r.URL.Query().Get("sort")
		if sortBy == "" {
			sortBy = "tokens"
		}

		cfg, _ := config.Load()
		_, cfErr := creds.GetCloudflare()
		_, jevErr := creds.GetJev()
		var eng *decision.Engine
		if prov, err := decision.ResolveProvider(cfg, st); err == nil {
			eng = decision.NewEngine(cfg, st, prov)
		}

		ov, _ := st.GetOverview(days, agent, repo)
		agents, _ := st.GetAgentBreakdowns(days, repo)
		repos, _ := st.GetRepoBreakdowns(days, agent, 25)
		daily, _ := st.GetDailySeries(days, agent, repo)
		topSess, _ := st.GetTopSessions(days, agent, repo, sortBy, 30)
		gatesList, _ := st.GetRecentGateEvents(40)
		auditRep, _ := audit.Generate(r.Context(), st, eng, days, agent, repo)
		routerSum := st.GetRouterTrafficSummary()
		poolViews := buildPoolViews(cfg, st)
		decLogs, _ := st.GetRecentDecisionLogs(60)

		writeJSON(w, map[string]any{
			"ok":                    true,
			"version":               config.Version,
			"settings":              cfg,
			"cloudflare_configured": cfErr == nil,
			"jev_configured":        jevErr == nil,
			"router":                routerSum,
			"pool_endpoints":        poolViews,
			"decision_logs":         decLogs,
			"overview":              ov,
			"agents":                agents,
			"repos":                 repos,
			"daily":                 daily,
			"top_sessions":          topSess,
			"gate_events":           gatesList,
			"audit":                 auditRep,
		})
	})

	mux.HandleFunc("/api/sync", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		sum, err := indexer.SyncAll(st, false)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "sync": sum})
	})

	mux.HandleFunc("/api/mode", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Mode string `json:"mode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if body.Mode != config.ModeShadow && body.Mode != config.ModeActive && body.Mode != config.ModeOff {
			writeJSON(w, map[string]any{"ok": false, "error": "invalid mode"})
			return
		}
		cfg, _ := config.Load()
		cfg.Mode = body.Mode
		cfg.Enabled = body.Mode != config.ModeOff
		if err := config.Save(cfg); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "settings": cfg})
	})

	mux.HandleFunc("/api/pool/strategy", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Strategy string `json:"strategy"`
			Provider string `json:"provider"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		cfg, _ := config.Load()
		if body.Strategy != "" {
			s := strings.ToLower(strings.TrimSpace(body.Strategy))
			if s == config.StrategyFreeFirst || s == config.StrategyRoundRobin || s == config.StrategyFastest {
				cfg.RotationStrategy = s
			}
		}
		if body.Provider != "" {
			p := strings.ToLower(strings.TrimSpace(body.Provider))
			if p == "auto" || p == "cloudflare" || p == "jev" || p == "local" {
				cfg.Provider = p
			}
		}
		if err := config.Save(cfg); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "settings": cfg})
	})

	mux.HandleFunc("/api/pool/add", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Name      string `json:"name"`
			Kind      string `json:"kind"`
			AccountID string `json:"account_id"`
			Secret    string `json:"secret"`
			Tier      string `json:"tier"`
			Model     string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		kind := strings.ToLower(strings.TrimSpace(body.Kind))
		if kind != "cloudflare" && kind != "jev" {
			writeJSON(w, map[string]any{"ok": false, "error": "kind must be cloudflare or jev"})
			return
		}
		cfg, _ := config.Load()
		name := strings.TrimSpace(body.Name)
		if name == "" {
			pool, _ := creds.LoadPool()
			if kind == "cloudflare" {
				name = fmt.Sprintf("cf-free-%d", len(pool)+1)
			} else {
				name = fmt.Sprintf("jev-%d", len(pool)+1)
			}
		}
		var single decision.Provider
		model := strings.TrimSpace(body.Model)
		if kind == "cloudflare" {
			if model == "" {
				model = cfg.CloudflareModel
			}
			single = decision.NewCloudflare(body.AccountID, body.Secret)
		} else {
			if model == "" {
				model = cfg.JevModel
			}
			single = decision.NewJev(body.Secret, model)
		}

		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		start := time.Now()
		resp, err := single.Decide(ctx, decision.Request{
			Model: model,
			State: "All build and unit test checks exited with status 0.",
			Questions: map[string]decision.Question{
				"ok": {Type: decision.QuestionNoul, Instructions: "Did checks succeed?"},
			},
		})
		cancel()
		lat := time.Since(start).Milliseconds()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}

		ep := creds.Endpoint{
			Name:      name,
			Kind:      kind,
			AccountID: body.AccountID,
			Secret:    body.Secret,
			Model:     body.Model,
			Tier:      body.Tier,
			Enabled:   true,
		}
		if err := creds.SavePoolEndpoint(ep); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}

		inTok := resp.InputTokens
		if inTok <= 0 {
			inTok = 42
		}
		var nUsed float64
		if kind == "cloudflare" {
			nUsed = decision.EstimateNeurons(resp.Model, inTok)
		}
		st.RecordEndpointSuccess(name, inTok, nUsed, lat)
		st.RecordDecisionLog(store.DecisionLogRecord{
			Caller:          "health_ping",
			Provider:        fmt.Sprintf("%s[%s]", resp.Provider, name),
			EndpointName:    name,
			Model:           resp.Model,
			QuestionSummary: "1x noul",
			AnswerSummary:   fmt.Sprintf("ok=%.2f", resp.Answers["ok"].Prob),
			InputTokens:     inTok,
			NeuronsUsed:     nUsed,
			LatencyMs:       lat,
			Status:          "ok",
		})
		writeJSON(w, map[string]any{"ok": true, "name": name, "latency_ms": lat})
	})

	mux.HandleFunc("/api/pool/remove", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		removed, err := creds.RemovePoolEndpoint(body.Name)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "removed": removed})
	})

	mux.HandleFunc("/api/pool/ping", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)

		cfg, _ := config.Load()
		pool, err := creds.LoadPool()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "no endpoints configured"})
			return
		}
		var target *creds.Endpoint
		for i := range pool {
			if strings.EqualFold(pool[i].Name, body.Name) || body.Name == "" {
				target = &pool[i]
				break
			}
		}
		if target == nil {
			writeJSON(w, map[string]any{"ok": false, "error": "endpoint not found"})
			return
		}

		var single decision.Provider
		model := target.Model
		if target.Kind == "cloudflare" {
			if model == "" {
				model = cfg.CloudflareModel
			}
			single = decision.NewCloudflare(target.AccountID, target.Secret)
		} else {
			if model == "" {
				model = cfg.JevModel
			}
			single = decision.NewJev(target.Secret, model)
		}

		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		start := time.Now()
		resp, pingErr := single.Decide(ctx, decision.Request{
			Model: model,
			State: "Build exited 0 and all test suites passed.",
			Questions: map[string]decision.Question{
				"ok": {Type: decision.QuestionNoul, Instructions: "Did build and tests pass?"},
			},
		})
		cancel()
		lat := time.Since(start).Milliseconds()

		if pingErr != nil {
			st.RecordEndpointCooldown(target.Name, time.Now().Unix()+120, pingErr.Error())
			st.RecordDecisionLog(store.DecisionLogRecord{
				Caller:          "health_ping",
				Provider:        target.Kind + "[" + target.Name + "]",
				EndpointName:    target.Name,
				Model:           model,
				QuestionSummary: "1x noul",
				AnswerSummary:   pingErr.Error(),
				LatencyMs:       lat,
				Status:          "error",
			})
			writeJSON(w, map[string]any{"ok": false, "error": pingErr.Error(), "latency_ms": lat})
			return
		}

		inTok := resp.InputTokens
		if inTok <= 0 {
			inTok = 40
		}
		var nUsed float64
		if target.Kind == "cloudflare" {
			nUsed = decision.EstimateNeurons(resp.Model, inTok)
		}
		st.RecordEndpointSuccess(target.Name, inTok, nUsed, lat)
		st.RecordDecisionLog(store.DecisionLogRecord{
			Caller:          "health_ping",
			Provider:        fmt.Sprintf("%s[%s]", resp.Provider, target.Name),
			EndpointName:    target.Name,
			Model:           resp.Model,
			QuestionSummary: "1x noul",
			AnswerSummary:   fmt.Sprintf("ok=%.2f", resp.Answers["ok"].Prob),
			InputTokens:     inTok,
			NeuronsUsed:     nUsed,
			LatencyMs:       lat,
			Status:          "ok",
		})
		writeJSON(w, map[string]any{
			"ok":         true,
			"name":       target.Name,
			"provider":   resp.Provider,
			"model":      resp.Model,
			"latency_ms": lat,
			"prob":       resp.Answers["ok"].Prob,
		})
	})

	mux.HandleFunc("/api/decide-test", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			State       string   `json:"state"`
			Question    string   `json:"question"`
			Options     []string `json:"options"`
			BypassCache bool     `json:"bypass_cache"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if strings.TrimSpace(body.State) == "" || strings.TrimSpace(body.Question) == "" {
			writeJSON(w, map[string]any{"ok": false, "error": "state and question are required"})
			return
		}

		cfg, _ := config.Load()
		prov, err := decision.ResolveProvider(cfg, st)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "no Clef/Jev provider configured in pool"})
			return
		}
		eng := decision.NewEngine(cfg, st, prov)

		q := decision.Question{
			Type:         decision.QuestionNoul,
			Instructions: body.Question,
		}
		if len(body.Options) >= 2 {
			q.Type = decision.QuestionChoice
			q.Options = body.Options
		}

		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		resp, err := eng.Decide(ctx, decision.Request{
			Caller:      "playground",
			State:       body.State,
			Questions:   map[string]decision.Question{"result": q},
			BypassCache: body.BypassCache,
		})
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "response": resp})
	})

	mux.HandleFunc("/api/bench-savings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		cfg, _ := config.Load()
		var eng *decision.Engine
		if prov, err := decision.ResolveProvider(cfg, st); err == nil {
			eng = decision.NewEngine(cfg, st, prov)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		sav, err := bench.RunSavingsBenchmark(ctx, cfg, st, eng, 14)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "savings": sav})
	})

	mux.HandleFunc("/api/replay", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		cfg, _ := config.Load()
		var eng *decision.Engine
		if prov, err := decision.ResolveProvider(cfg, st); err == nil {
			eng = decision.NewEngine(cfg, st, prov)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		res, err := bench.RunReplay(ctx, cfg, st, eng, 20)
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "replay": res})
	})

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	url := "http://" + addr
	fmt.Printf("Tokgon Dashboard listening at %s (Ctrl+C to stop)\n", url)
	if config.IsHeadlessOrSSH() {
		fmt.Printf("  [Headless / SSH Server detected] Forward port to your laptop browser with:\n")
		fmt.Printf("  ssh -N -L %d:127.0.0.1:%d <user>@<server-ip>\n", port, port)
	} else if autoOpen {
		openBrowser(url)
	}
	return http.Serve(ln, mux)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func openBrowser(url string) {
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		_ = exec.Command("open", url).Start()
	default:
		_ = exec.Command("xdg-open", url).Start()
	}
}
