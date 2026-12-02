package decision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"tokgon/internal/config"
	"tokgon/internal/redact"
	"tokgon/internal/store"
)

var (
	ErrNoCredentials = errors.New("cloudflare credentials not configured")
	ErrQuotaReached  = errors.New("daily free neuron cap reached")
)

type QuestionType string

const (
	QuestionNoul   QuestionType = "noul"
	QuestionChoice QuestionType = "choice"
	QuestionScore  QuestionType = "score"
)

type Question struct {
	Type         QuestionType `json:"type"`
	Instructions string       `json:"instructions"`
	Options      []string     `json:"options,omitempty"` // For choice
	Levels       int          `json:"levels,omitempty"`  // For score (2..10)
}

type Answer struct {
	Prob          float64            `json:"prob,omitempty"`   // For noul (probability of YES, 0..1)
	Choice        string             `json:"choice,omitempty"` // For choice
	Score         float64            `json:"score,omitempty"`  // For score
	Confidence    float64            `json:"confidence,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

type Request struct {
	Caller           string              `json:"caller,omitempty"`
	SessionID        string              `json:"session_id,omitempty"`
	HumanSummary     string              `json:"human_summary,omitempty"`
	TokensSaved      int                 `json:"tokens_saved,omitempty"`
	Model            string              `json:"model,omitempty"`
	State            string              `json:"state"`
	StateObj         map[string]any      `json:"state_obj,omitempty"` // Native structured JSON state for Jev System One
	Questions        map[string]Question `json:"questions"`
	BypassCap        bool                `json:"-"`
	BypassCache      bool                `json:"-"`
	SuppressCacheLog bool                `json:"-"`
	SuppressLog      bool                `json:"-"`
	IsSynthetic      bool                `json:"-"`
}

type Response struct {
	Provider     string            `json:"provider"`
	Model        string            `json:"model"`
	Answers      map[string]Answer `json:"answers"`
	InputTokens  int               `json:"input_tokens"`
	NeuronsUsed  float64           `json:"neurons_used"`
	LatencyMs    int64             `json:"latency_ms"`
	CacheHit     bool              `json:"cache_hit"`
	WireURL      string            `json:"wire_url,omitempty"`
	WireStatus   int               `json:"wire_status,omitempty"`
	WireRequest  json.RawMessage   `json:"wire_request,omitempty"`
	WireResponse json.RawMessage   `json:"wire_response,omitempty"`
}

func ScrubRawJSON(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	clean := redact.Scrub(string(raw))
	var v any
	if json.Unmarshal([]byte(clean), &v) == nil {
		if pretty, err := json.Marshal(v); err == nil {
			return json.RawMessage(pretty)
		}
	}
	b, _ := json.Marshal(clean)
	return json.RawMessage(b)
}

// Provider is the clean interface shared by Cloudflare Clef, TypeSafe Jev, and PoolProvider.
type Provider interface {
	Name() string
	Decide(ctx context.Context, req Request) (Response, error)
}

type selfQuotaProvider interface {
	ManagesOwnQuota() bool
}

type Engine struct {
	cfg      config.Settings
	st       *store.Store
	provider Provider
}

func NewEngine(cfg config.Settings, st *store.Store, provider Provider) *Engine {
	return &Engine{cfg: cfg, st: st, provider: provider}
}

func (e *Engine) RecordLog(rec store.DecisionLogRecord) {
	if e != nil && e.st != nil {
		if rec.EndpointName == "" {
			rec.EndpointName = extractEndpointTag(rec.Provider)
		}
		e.st.RecordDecisionLog(rec)
	}
}

func ExtractEndpointTag(prov string) string {
	return extractEndpointTag(prov)
}

func marshalPrettyPayload(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	return redact.Scrub(string(b))
}

func (e *Engine) Decide(ctx context.Context, req Request) (Response, error) {
	if e.provider == nil {
		return Response{}, ErrNoCredentials
	}
	model := req.Model
	if model == "" {
		model = e.cfg.CloudflareModel
	}
	// Always scrub secrets and cap payload size (<12KB default) BEFORE caching or sending to cloud!
	cleanState := redact.CleanAndTruncate(req.State, e.cfg.MaxPayloadBytes)
	req.Model = model
	req.State = cleanState
	if len(req.StateObj) > 0 {
		req.StateObj = scrubStateObj(req.StateObj, e.cfg.MaxPayloadBytes)
		if req.State == "" {
			if rawObj, err := json.Marshal(req.StateObj); err == nil {
				req.State = redact.CleanAndTruncate(string(rawObj), e.cfg.MaxPayloadBytes)
				cleanState = req.State
			}
		}
	}

	cacheKey := computeCacheKey(e.provider.Name(), req)
	qSum := summarizeQuestions(req.Questions)
	caller := req.Caller
	if caller == "" {
		caller = "decide"
	}
	reqPayloadJSON := marshalPrettyPayload(map[string]any{
		"workflow":  caller,
		"model":     model,
		"state":     cleanState,
		"state_obj": req.StateObj,
		"questions": req.Questions,
	})

	if e.st != nil && e.cfg.CacheTTLHours > 0 && !req.BypassCache {
		if cachedJSON, ok := e.st.GetCache(cacheKey); ok {
			var cached Response
			if json.Unmarshal([]byte(cachedJSON), &cached) == nil {
				cached.CacheHit = true
				cached.LatencyMs = 0
				cached.NeuronsUsed = 0
				if !req.SuppressCacheLog && !req.SuppressLog && !req.IsSynthetic {
					reqCachedJSON := marshalPrettyPayload(map[string]any{
						"workflow":     caller,
						"model":        model,
						"state":        cleanState,
						"state_obj":    req.StateObj,
						"questions":    req.Questions,
						"wire_url":     cached.WireURL,
						"wire_request": cached.WireRequest,
					})
					respPayloadJSON := marshalPrettyPayload(map[string]any{
						"routed_provider": cached.Provider,
						"model":           cached.Model,
						"cache_hit":       true,
						"latency_ms":      0,
						"output_tokens":   0,
						"model_answers":   cached.Answers,
						"wire_url":        cached.WireURL,
						"wire_status":     cached.WireStatus,
						"wire_response":   cached.WireResponse,
					})
					e.st.RecordDecisionLog(store.DecisionLogRecord{
						SessionID:       req.SessionID,
						Caller:          caller,
						Provider:        cached.Provider,
						EndpointName:    extractEndpointTag(cached.Provider),
						Model:           cached.Model,
						QuestionSummary: qSum,
						AnswerSummary:   summarizeAnswers(cached.Answers),
						HumanSummary:    req.HumanSummary,
						TokensSaved:     req.TokensSaved,
						InputTokens:     0,
						NeuronsUsed:     0,
						LatencyMs:       0,
						CacheHit:        true,
						Status:          "ok",
						RequestPayload:  reqCachedJSON,
						ResponsePayload: respPayloadJSON,
						IsSynthetic:     req.IsSynthetic,
					})
				}
				return cached, nil
			}
		}
	}

	// Enforce daily Free Neuron Cap (unless PoolProvider manages per-account caps across N accounts!)
	estInputTokens := len(cleanState)/4 + 120
	estNeurons := EstimateNeurons(model, estInputTokens)
	_, poolManagesQuota := e.provider.(selfQuotaProvider)
	if e.st != nil && !req.BypassCap && !poolManagesQuota {
		usedToday, _, _, _ := e.st.GetTodayNeurons()
		if usedToday+estNeurons > float64(e.cfg.DailyNeuronLimit) {
			return Response{}, ErrQuotaReached
		}
	}

	start := time.Now()
	resp, err := e.provider.Decide(ctx, req)
	if err != nil {
		if e.st != nil && !req.SuppressLog && !req.IsSynthetic {
			e.st.RecordDecisionLog(store.DecisionLogRecord{
				SessionID:       req.SessionID,
				Caller:          caller,
				Provider:        e.provider.Name(),
				Model:           model,
				QuestionSummary: qSum,
				AnswerSummary:   err.Error(),
				HumanSummary:    req.HumanSummary,
				LatencyMs:       time.Since(start).Milliseconds(),
				Status:          "error",
				RequestPayload:  reqPayloadJSON,
				ResponsePayload: marshalPrettyPayload(map[string]any{"error": err.Error()}),
				IsSynthetic:     req.IsSynthetic,
			})
		}
		return Response{}, err
	}
	if resp.LatencyMs <= 0 {
		resp.LatencyMs = time.Since(start).Milliseconds()
	}
	if resp.InputTokens <= 0 {
		resp.InputTokens = estInputTokens
	}
	if !poolManagesQuota {
		resp.NeuronsUsed = EstimateNeurons(model, resp.InputTokens)
	}

	if e.st != nil {
		if !req.IsSynthetic {
			_ = e.st.AddNeuronUsage(resp.InputTokens, resp.NeuronsUsed)
		}
		if !req.SuppressLog && !req.IsSynthetic {
			reqLiveJSON := marshalPrettyPayload(map[string]any{
				"workflow":     caller,
				"model":        resp.Model,
				"state":        cleanState,
				"state_obj":    req.StateObj,
				"questions":    req.Questions,
				"wire_url":     resp.WireURL,
				"wire_status":  resp.WireStatus,
				"wire_request": resp.WireRequest,
			})
			respPayloadJSON := marshalPrettyPayload(map[string]any{
				"routed_provider":   resp.Provider,
				"model":             resp.Model,
				"cache_hit":         false,
				"latency_ms":        resp.LatencyMs,
				"input_tokens_sent": resp.InputTokens,
				"output_tokens":     0,
				"neurons_used":      resp.NeuronsUsed,
				"model_answers":     resp.Answers,
				"wire_url":          resp.WireURL,
				"wire_status":       resp.WireStatus,
				"wire_response":     resp.WireResponse,
			})
			e.st.RecordDecisionLog(store.DecisionLogRecord{
				SessionID:       req.SessionID,
				Caller:          caller,
				Provider:        resp.Provider,
				EndpointName:    extractEndpointTag(resp.Provider),
				Model:           resp.Model,
				QuestionSummary: qSum,
				AnswerSummary:   summarizeAnswers(resp.Answers),
				HumanSummary:    req.HumanSummary,
				TokensSaved:     req.TokensSaved,
				InputTokens:     resp.InputTokens,
				NeuronsUsed:     resp.NeuronsUsed,
				LatencyMs:       resp.LatencyMs,
				CacheHit:        false,
				Status:          "ok",
				RequestPayload:  reqLiveJSON,
				ResponsePayload: respPayloadJSON,
				IsSynthetic:     req.IsSynthetic,
			})
		}
		if e.cfg.CacheTTLHours > 0 {
			if raw, err := json.Marshal(resp); err == nil {
				e.st.PutCache(cacheKey, resp.Provider, resp.Model, string(raw), time.Duration(e.cfg.CacheTTLHours)*time.Hour)
			}
		}
	}
	return resp, nil
}

func EstimateNeurons(model string, inputTokens int) float64 {
	m := strings.ToLower(model)
	ratePerMillion := 3455.0 // Clef Flash ($0.038 / 1M input tokens)
	switch {
	case strings.Contains(m, "omni"):
		ratePerMillion = 13636.0
	case strings.HasSuffix(m, "/clef") || m == "clef":
		ratePerMillion = 21818.0
	}
	return float64(inputTokens) * ratePerMillion / 1_000_000.0
}

func extractEndpointTag(prov string) string {
	i := strings.IndexByte(prov, '[')
	j := strings.IndexByte(prov, ']')
	if i >= 0 && j > i+1 {
		return prov[i+1 : j]
	}
	return prov
}

func summarizeQuestions(qs map[string]Question) string {
	counts := map[string]int{}
	for _, q := range qs {
		counts[string(q.Type)]++
	}
	var keys []string
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%dx %s", counts[k], k))
	}
	return strings.Join(parts, ", ")
}

func summarizeAnswers(ans map[string]Answer) string {
	if len(ans) == 0 {
		return "-"
	}
	var keys []string
	for k := range ans {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 2 {
		keys = keys[:2]
	}
	var parts []string
	for _, k := range keys {
		a := ans[k]
		if a.Choice != "" {
			parts = append(parts, fmt.Sprintf("%s=%s (%.0f%%)", k, a.Choice, a.Confidence*100))
		} else if a.Score > 0 {
			parts = append(parts, fmt.Sprintf("%s=%.2f", k, a.Score))
		} else {
			parts = append(parts, fmt.Sprintf("%s=%.2f", k, a.Prob))
		}
	}
	if len(ans) > 2 {
		parts = append(parts, fmt.Sprintf("+%d more", len(ans)-2))
	}
	return strings.Join(parts, " · ")
}

func scrubStateObj(in map[string]any, maxBytes int) map[string]any {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	scrubbed := redact.Scrub(string(raw))
	if maxBytes > 0 && len(scrubbed) > maxBytes {
		return nil // Fall back to truncated string req.State if structured JSON exceeds cap
	}
	var out map[string]any
	if json.Unmarshal([]byte(scrubbed), &out) != nil {
		return nil
	}
	return out
}

func computeCacheKey(providerName string, req Request) string {
	b, _ := json.Marshal(struct {
		P  string              `json:"p"`
		M  string              `json:"m"`
		S  string              `json:"s"`
		SO map[string]any      `json:"so,omitempty"`
		Q  map[string]Question `json:"q"`
	}{
		P:  providerName,
		M:  req.Model,
		S:  req.State,
		SO: req.StateObj,
		Q:  req.Questions,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
