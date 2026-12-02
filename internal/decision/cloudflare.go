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

	"tokgon/internal/creds"
)

type CloudflareProvider struct {
	accountID string
	apiToken  string
	baseURL   string
	client    *http.Client
}

func NewCloudflareFromCreds() (*CloudflareProvider, error) {
	c, err := creds.GetCloudflare()
	if err != nil {
		return nil, ErrNoCredentials
	}
	return NewCloudflare(c.AccountID, c.APIToken), nil
}

func NewCloudflare(accountID, apiToken string) *CloudflareProvider {
	return &CloudflareProvider{
		accountID: strings.TrimSpace(accountID),
		apiToken:  strings.TrimSpace(apiToken),
		baseURL:   "https://api.cloudflare.com/client/v4",
		client: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (c *CloudflareProvider) WithBaseURL(u string) *CloudflareProvider {
	c.baseURL = strings.TrimRight(u, "/")
	return c
}

func (c *CloudflareProvider) Name() string { return "cloudflare-clef" }

func (c *CloudflareProvider) Decide(ctx context.Context, req Request) (Response, error) {
	if c.accountID == "" || c.apiToken == "" {
		return Response{}, ErrNoCredentials
	}

	cfModelPath := req.Model
	if cfModelPath == "" {
		cfModelPath = "@cf/cloudflare/clef-flash"
	}
	if !strings.HasPrefix(cfModelPath, "@cf/") {
		cfModelPath = "@cf/cloudflare/" + cfModelPath
	}
	shortModel := strings.TrimPrefix(cfModelPath, "@cf/cloudflare/")

	qMap := make(map[string]any, len(req.Questions))
	for k, q := range req.Questions {
		entry := map[string]any{
			"type":         string(q.Type),
			"instructions": q.Instructions,
		}
		switch q.Type {
		case QuestionChoice:
			// Cloudflare Clef System One schema uses criteria: {"option": "description"}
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

	var statePayload any = req.State
	if len(req.StateObj) > 0 {
		statePayload = req.StateObj
	}

	payload := map[string]any{
		"model":     shortModel,
		"state":     statePayload,
		"questions": qMap,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return Response{}, err
	}

	endpoint := fmt.Sprintf("%s/accounts/%s/ai/run/%s", c.baseURL, c.accountID, cfModelPath)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return Response{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiToken)
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := c.client.Do(httpReq)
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
		return Response{}, fmt.Errorf("cloudflare HTTP %d: %s", httpResp.StatusCode, truncateErr(string(respBytes)))
	}

	var envelope struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		return Response{}, fmt.Errorf("invalid cloudflare JSON: %w", err)
	}
	if !envelope.Success {
		for _, e := range envelope.Errors {
			if e.Code == 3036 || e.Code == 3040 {
				return Response{}, ErrQuotaReached
			}
		}
		if len(envelope.Errors) > 0 {
			return Response{}, fmt.Errorf("cloudflare API error %d: %s", envelope.Errors[0].Code, envelope.Errors[0].Message)
		}
		return Response{}, fmt.Errorf("cloudflare returned success=false")
	}

	out := Response{
		Provider:     "clef-flash",
		Model:        cfModelPath,
		Answers:      make(map[string]Answer),
		WireURL:      fmt.Sprintf("%s/accounts/%s/ai/run/%s", c.baseURL, creds.Mask(c.accountID), cfModelPath),
		WireStatus:   httpResp.StatusCode,
		WireRequest:  ScrubRawJSON(bodyBytes),
		WireResponse: ScrubRawJSON(respBytes),
	}
	if shortModel != "clef-flash" {
		out.Provider = shortModel
	}

	var resObj struct {
		Answers map[string]json.RawMessage `json:"answers"`
		Usage   struct {
			InputTokens int `json:"input_tokens"`
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(envelope.Result, &resObj); err == nil && len(resObj.Answers) > 0 {
		out.InputTokens = resObj.Usage.InputTokens
		if out.InputTokens == 0 {
			out.InputTokens = resObj.Usage.PromptTokens
		}
		for k, rawAns := range resObj.Answers {
			out.Answers[k] = parseFlexibleAnswer(rawAns)
		}
		return out, nil
	}

	// Fallback if result directly maps question keys without nested "answers"
	var directMap map[string]json.RawMessage
	if err := json.Unmarshal(envelope.Result, &directMap); err == nil {
		for k, rawAns := range directMap {
			if k == "usage" {
				continue
			}
			out.Answers[k] = parseFlexibleAnswer(rawAns)
		}
	}
	return out, nil
}

func parseFlexibleAnswer(raw json.RawMessage) Answer {
	// Case 1: bare float (0..1)
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return Answer{Prob: f, Confidence: f}
	}
	// Case 2: structured answer object (supports both TypeSafe Jev OpenAPI v0.2.0 {"type":"noul","noul":0.98} and Cloudflare Clef {"p_null":0.94})
	var obj struct {
		Noul          *float64           `json:"noul"`
		PNull         *float64           `json:"p_null"`
		Probability   *float64           `json:"probability"`
		Yes           *float64           `json:"yes"`
		TrueProb      *float64           `json:"true"`
		Choice        string             `json:"choice"`
		Score         float64            `json:"score"`
		Confidence    float64            `json:"confidence"`
		Probabilities map[string]float64 `json:"probabilities"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		ans := Answer{
			Choice:        obj.Choice,
			Score:         obj.Score,
			Confidence:    obj.Confidence,
			Probabilities: obj.Probabilities,
		}
		switch {
		case obj.Noul != nil:
			ans.Prob = *obj.Noul
		case obj.Probability != nil:
			ans.Prob = *obj.Probability
		case obj.Yes != nil:
			ans.Prob = *obj.Yes
		case obj.TrueProb != nil:
			ans.Prob = *obj.TrueProb
		case obj.PNull != nil:
			// Note: in Clef docs, noul returns probability of proposition inside p_null
			ans.Prob = *obj.PNull
		case len(obj.Probabilities) > 0:
			if v, ok := obj.Probabilities["yes"]; ok {
				ans.Prob = v
			} else if v, ok := obj.Probabilities["true"]; ok {
				ans.Prob = v
			}
		}
		return ans
	}
	return Answer{}
}

func truncateErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 240 {
		return s[:240] + "…"
	}
	return s
}
