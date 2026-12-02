package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"tokgon/internal/config"
	"tokgon/internal/creds"
	"tokgon/internal/store"
)

// JevProvider implements TypeSafe AI's System One API (https://api.typesafe.ai/v1/systemone).
type JevProvider struct {
	apiKey       string
	defaultModel string
	baseURL      string
	client       *http.Client
}

func NewJevFromCreds(defaultModel string) (*JevProvider, error) {
	c, err := creds.GetJev()
	if err != nil {
		return nil, ErrNoCredentials
	}
	return NewJev(c.APIKey, defaultModel), nil
}

func NewJev(apiKey, defaultModel string) *JevProvider {
	if defaultModel == "" {
		defaultModel = config.DefaultJevModel
	}
	return &JevProvider{
		apiKey:       strings.TrimSpace(apiKey),
		defaultModel: defaultModel,
		baseURL:      "https://api.typesafe.ai",
		client:       &http.Client{Timeout: 15 * time.Second},
	}
}

func (j *JevProvider) WithBaseURL(u string) *JevProvider {
	j.baseURL = strings.TrimRight(u, "/")
	return j
}

func (j *JevProvider) Name() string { return "typesafe-jev" }

func (j *JevProvider) Decide(ctx context.Context, req Request) (Response, error) {
	if j.apiKey == "" {
		return Response{}, ErrNoCredentials
	}
	model := req.Model
	if model == "" || strings.HasPrefix(model, "@cf/") || strings.HasPrefix(model, "clef") {
		model = j.defaultModel
	}

	qMap := make(map[string]any, len(req.Questions))
	for k, q := range req.Questions {
		entry := map[string]any{
			"type":         string(q.Type),
			"instructions": q.Instructions,
		}
		switch q.Type {
		case QuestionChoice:
			// Jev System One schema uses criteria: {"opt": "description"}
			crit := make(map[string]string, len(q.Options))
			for _, opt := range q.Options {
				crit[opt] = opt
			}
			entry["criteria"] = crit
		case QuestionScore:
			lv := q.Levels
			if lv < 2 {
				lv = 5
			}
			rubric := make([]string, lv)
			for i := 0; i < lv; i++ {
				rubric[i] = fmt.Sprintf("Level %d of %d", i+1, lv)
			}
			entry["criteria"] = rubric
		}
		qMap[k] = entry
	}

	// Per TypeSafe SKILL.md: JSON objects with descriptive keys work better than serialized text strings!
	var statePayload any = req.State
	if len(req.StateObj) > 0 {
		statePayload = req.StateObj
	}

	bodyBytes, err := json.Marshal(map[string]any{
		"model":     model,
		"state":     statePayload,
		"questions": qMap,
	})
	if err != nil {
		return Response{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, j.baseURL+"/v1/systemone", bytes.NewReader(bodyBytes))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+j.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := j.client.Do(httpReq)
	if err != nil {
		return Response{}, err
	}
	defer httpResp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(httpResp.Body, 2*1024*1024))
	if err != nil {
		return Response{}, err
	}
	if httpResp.StatusCode == http.StatusTooManyRequests {
		return Response{}, ErrQuotaReached
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return Response{}, fmt.Errorf("jev HTTP %d: %s", httpResp.StatusCode, truncateErr(string(respBytes)))
	}

	out := Response{
		Provider:     "jev",
		Model:        model,
		Answers:      make(map[string]Answer),
		WireURL:      j.baseURL + "/v1/systemone",
		WireStatus:   httpResp.StatusCode,
		WireRequest:  ScrubRawJSON(bodyBytes),
		WireResponse: ScrubRawJSON(respBytes),
	}

	var parsed struct {
		Answers   map[string]json.RawMessage `json:"answers"`
		Decisions map[string]json.RawMessage `json:"decisions"`
		Results   map[string]json.RawMessage `json:"results"`
		Usage     struct {
			InputTokens int `json:"input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err == nil {
		out.InputTokens = parsed.Usage.InputTokens
		src := parsed.Answers
		if len(src) == 0 {
			src = parsed.Decisions
		}
		if len(src) == 0 {
			src = parsed.Results
		}
		if len(src) > 0 {
			for k, rawAns := range src {
				out.Answers[k] = parseFlexibleAnswer(rawAns)
			}
			return out, nil
		}
	}

	var direct map[string]json.RawMessage
	if err := json.Unmarshal(respBytes, &direct); err == nil {
		for k, rawAns := range direct {
			if k == "usage" || k == "model" || k == "id" {
				continue
			}
			out.Answers[k] = parseFlexibleAnswer(rawAns)
		}
	}
	return out, nil
}

// ResolveProvider builds a Multi-Account Smart Rotation Pool across all configured Cloudflare Clef & TypeSafe Jev accounts.
func ResolveProvider(cfg config.Settings, st ...*store.Store) (Provider, error) {
	if strings.EqualFold(cfg.Provider, "local") || strings.EqualFold(cfg.Provider, "off") {
		return nil, ErrNoCredentials
	}
	pool, err := creds.LoadPool()
	if err != nil || len(pool) == 0 {
		return nil, ErrNoCredentials
	}
	var stRef *store.Store
	if len(st) > 0 {
		stRef = st[0]
	}
	return NewPoolProvider(cfg, stRef, pool), nil
}
