package decision

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"tokgon/internal/config"
	"tokgon/internal/creds"
	"tokgon/internal/store"
)

// EndpointTransport abstracts execution for a single Endpoint (makes deterministic unit testing of rotation & failover trivial).
type EndpointTransport func(ctx context.Context, ep creds.Endpoint, req Request) (Response, error)

// PoolProvider implements smart cost-saving rotation, per-account Neuron cap enforcement, and instant mid-flight failover across N Cloudflare Clef + TypeSafe Jev accounts.
type PoolProvider struct {
	cfg       config.Settings
	st        *store.Store
	endpoints []creds.Endpoint
	transport EndpointTransport
}

func NewPoolProvider(cfg config.Settings, st *store.Store, endpoints []creds.Endpoint) *PoolProvider {
	return &PoolProvider{
		cfg:       cfg,
		st:        st,
		endpoints: endpoints,
		transport: defaultEndpointTransport(cfg),
	}
}

func NewPoolWithTransport(cfg config.Settings, st *store.Store, endpoints []creds.Endpoint, tr EndpointTransport) *PoolProvider {
	return &PoolProvider{
		cfg:       cfg,
		st:        st,
		endpoints: endpoints,
		transport: tr,
	}
}

func defaultEndpointTransport(cfg config.Settings) EndpointTransport {
	return func(ctx context.Context, ep creds.Endpoint, req Request) (Response, error) {
		r := req
		if ep.Model != "" {
			r.Model = ep.Model
		}
		switch ep.Kind {
		case "cloudflare":
			if r.Model == "" {
				r.Model = cfg.CloudflareModel
			}
			return NewCloudflare(ep.AccountID, ep.Secret).Decide(ctx, r)
		case "jev":
			m := ep.Model
			if m == "" {
				m = cfg.JevModel
			}
			return NewJev(ep.Secret, m).Decide(ctx, r)
		default:
			return Response{}, fmt.Errorf("unsupported endpoint kind: %s", ep.Kind)
		}
	}
}

func (p *PoolProvider) Name() string { return "pool-router" }

func (p *PoolProvider) ManagesOwnQuota() bool { return true }

type rankedEndpoint struct {
	ep   creds.Endpoint
	stat store.EndpointLedgerStat
}

func (p *PoolProvider) Decide(ctx context.Context, req Request) (Response, error) {
	if len(p.endpoints) == 0 {
		return Response{}, ErrNoCredentials
	}

	var ledger map[string]store.EndpointLedgerStat
	if p.st != nil {
		ledger, _ = p.st.GetTodayEndpointStats()
	}
	nowUnix := time.Now().Unix()
	estTokens := len(req.State)/4 + 120

	providerFilter := strings.ToLower(p.cfg.Provider)
	var candidates []rankedEndpoint

	for _, ep := range p.endpoints {
		if !ep.Enabled {
			continue
		}
		if providerFilter == "cloudflare" && ep.Kind != "cloudflare" {
			continue
		}
		if providerFilter == "jev" && ep.Kind != "jev" {
			continue
		}

		st := ledger[ep.Name]
		// Skip accounts currently on circuit-breaker / daily quota cooldown
		if st.CooldownUntilUnix > nowUnix {
			continue
		}
		// Enforce per-account daily Free Neuron Cap (9,000 Neurons/day per Cloudflare Free account!)
		if ep.Kind == "cloudflare" && strings.EqualFold(ep.Tier, "free") && !req.BypassCap {
			estN := EstimateNeurons(firstModel(ep.Model, req.Model, p.cfg.CloudflareModel), estTokens)
			if st.NeuronsUsed+estN > float64(p.cfg.DailyNeuronLimit) {
				continue
			}
		}
		candidates = append(candidates, rankedEndpoint{ep: ep, stat: st})
	}

	if len(candidates) == 0 {
		return Response{}, ErrQuotaReached
	}

	strategy := strings.ToLower(p.cfg.RotationStrategy)
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		switch strategy {
		case config.StrategyRoundRobin:
			if a.stat.Requests != b.stat.Requests {
				return a.stat.Requests < b.stat.Requests
			}
			return a.stat.NeuronsUsed < b.stat.NeuronsUsed

		case config.StrategyFastest:
			// Untested endpoints (0ms) go first once so we discover their real RTT
			if (a.stat.LastLatencyMs == 0) != (b.stat.LastLatencyMs == 0) {
				return a.stat.LastLatencyMs == 0
			}
			if a.stat.LastLatencyMs != b.stat.LastLatencyMs {
				return a.stat.LastLatencyMs < b.stat.LastLatencyMs
			}
			return a.stat.Requests < b.stat.Requests

		default: // "free-first" (Default Cost-Saving Strategy!)
			aFree := strings.EqualFold(a.ep.Tier, "free")
			bFree := strings.EqualFold(b.ep.Tier, "free")
			if aFree != bFree {
				return aFree // Always exhaust ALL $0 free accounts before touching backup/paid keys!
			}
			// Within free tier, pick the account with lowest Neuron usage today (wear-leveling across accounts)
			if aFree && int(a.stat.NeuronsUsed) != int(b.stat.NeuronsUsed) {
				return a.stat.NeuronsUsed < b.stat.NeuronsUsed
			}
			return a.stat.Requests < b.stat.Requests
		}
	})

	var lastErr error
	for _, cand := range candidates {
		start := time.Now()
		resp, err := p.transport(ctx, cand.ep, req)
		latMs := time.Since(start).Milliseconds()

		if err == nil {
			inTok := resp.InputTokens
			if inTok <= 0 {
				inTok = estTokens
			}
			var neurons float64
			if cand.ep.Kind == "cloudflare" {
				neurons = EstimateNeurons(resp.Model, inTok)
			}
			resp.InputTokens = inTok
			resp.NeuronsUsed = neurons
			resp.LatencyMs = latMs
			resp.Provider = fmt.Sprintf("%s[%s]", resp.Provider, cand.ep.Name)

			if p.st != nil {
				if req.IsSynthetic {
					p.st.RecordEndpointPing(cand.ep.Name, latMs, "")
				} else {
					p.st.RecordEndpointSuccess(cand.ep.Name, inTok, neurons, latMs)
				}
			}
			return resp, nil
		}

		lastErr = err
		if p.st != nil {
			if errors.Is(err, ErrQuotaReached) {
				// Cooldown this account until 00:00 UTC reset, immediately failover to next account!
				p.st.RecordEndpointCooldown(cand.ep.Name, nextUTCMidnightUnix(), "daily quota reached (429)")
			} else {
				// Transient network / 5xx error: 120s circuit-breaker cooldown, immediately failover!
				p.st.RecordEndpointCooldown(cand.ep.Name, time.Now().Unix()+120, err.Error())
			}
		}
	}

	if lastErr != nil {
		return Response{}, lastErr
	}
	return Response{}, ErrQuotaReached
}

func nextUTCMidnightUnix() int64 {
	now := time.Now().UTC()
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 5, 0, time.UTC)
	return next.Unix()
}

func firstModel(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return config.DefaultModel
}
