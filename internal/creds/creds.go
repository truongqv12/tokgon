package creds

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	TargetCFAccountID  = "Tokgon/CF_ACCOUNT_ID"
	TargetCFAPIToken   = "Tokgon/CF_API_TOKEN"
	TargetJevAPIKey    = "Tokgon/JEV_API_KEY"
	TargetProviderPool = "Tokgon/PROVIDER_POOL"
)

var ErrNotFound = errors.New("credential not found")

// Endpoint represents one account/key in the Multi-Provider Rotation Pool.
type Endpoint struct {
	Name      string `json:"name"`                 // Unique label, e.g. "cf-free-1", "cf-free-2", "jev-backup"
	Kind      string `json:"kind"`                 // "cloudflare" | "jev"
	AccountID string `json:"account_id,omitempty"` // Required for cloudflare
	Secret    string `json:"secret"`               // API Token / API Key (stored in OS Credential Store)
	Model     string `json:"model,omitempty"`      // Optional override
	Tier      string `json:"tier"`                 // "free" (default — used first) | "backup" (used only after all free quotas hit)
	Enabled   bool   `json:"enabled"`
	Source    string `json:"source,omitempty"`     // "pool_store" | "legacy_store" | "env"
}

type CloudflareCreds struct {
	AccountID string
	APIToken  string
	Source    string
}

type JevCreds struct {
	APIKey string
	Source string
}

// LoadPool loads all configured Cloudflare Clef & TypeSafe Jev endpoints from OS Credential Store + Environment Variables.
func LoadPool() ([]Endpoint, error) {
	var out []Endpoint
	seenNames := map[string]bool{}

	addUnique := func(ep Endpoint) {
		if ep.Name == "" || ep.Secret == "" || seenNames[ep.Name] {
			return
		}
		if ep.Tier == "" {
			ep.Tier = "free"
		}
		seenNames[ep.Name] = true
		out = append(out, ep)
	}

	// 1. Multi-account JSON pool stored in OS Credential Manager / Keychain / 0600 XDG store
	if rawPool, err := osGetSecret(TargetProviderPool); err == nil && strings.TrimSpace(rawPool) != "" {
		var saved []Endpoint
		if json.Unmarshal([]byte(rawPool), &saved) == nil {
			for _, ep := range saved {
				ep.Source = "pool_store"
				addUnique(ep)
			}
		}
	} else if legacyPool, lerr := osGetSecret("DevGate/PROVIDER_POOL"); lerr == nil && strings.TrimSpace(legacyPool) != "" {
		var saved []Endpoint
		if json.Unmarshal([]byte(legacyPool), &saved) == nil {
			for _, ep := range saved {
				ep.Source = "pool_store"
				addUnique(ep)
			}
			_ = osSetSecret(TargetProviderPool, legacyPool)
		}
	}

	// 2. Legacy single-account credentials (smooth backward compatibility)
	if acc, err1 := osGetSecret(TargetCFAccountID); err1 == nil {
		if tok, err2 := osGetSecret(TargetCFAPIToken); err2 == nil && strings.TrimSpace(acc) != "" && strings.TrimSpace(tok) != "" {
			// Avoid duplicating if same AccountID is already in pool
			dup := false
			for _, existing := range out {
				if existing.Kind == "cloudflare" && existing.AccountID == strings.TrimSpace(acc) {
					dup = true
					break
				}
			}
			if !dup {
				addUnique(Endpoint{
					Name:      "cf-default",
					Kind:      "cloudflare",
					AccountID: strings.TrimSpace(acc),
					Secret:    strings.TrimSpace(tok),
					Tier:      "free",
					Enabled:   true,
					Source:    "credential_store",
				})
			}
		}
	}
	if key, err := osGetSecret(TargetJevAPIKey); err == nil && strings.TrimSpace(key) != "" {
		dup := false
		for _, existing := range out {
			if existing.Kind == "jev" && existing.Secret == strings.TrimSpace(key) {
				dup = true
				break
			}
		}
		if !dup {
			addUnique(Endpoint{
				Name:    "jev-default",
				Kind:    "jev",
				Secret:  strings.TrimSpace(key),
				Tier:    "backup",
				Enabled: true,
				Source:  "credential_store",
			})
		}
	}

	// 3. Environment variable multi-account pool for headless CentOS/Linux servers & CI:
	// TOKGON_POOL="cf:acc1:tok1,cf:acc2:tok2,jev:jevkey1"
	if envPool := strings.TrimSpace(os.Getenv("TOKGON_POOL")); envPool != "" {
		for idx, item := range strings.Split(envPool, ",") {
			parts := strings.Split(strings.TrimSpace(item), ":")
			if len(parts) >= 3 && (parts[0] == "cf" || parts[0] == "cloudflare") {
				addUnique(Endpoint{
					Name:      fmt.Sprintf("env-cf-%d", idx+1),
					Kind:      "cloudflare",
					AccountID: parts[1],
					Secret:    strings.Join(parts[2:], ":"),
					Tier:      "free",
					Enabled:   true,
					Source:    "env:TOKGON_POOL",
				})
			} else if len(parts) >= 2 && parts[0] == "jev" {
				addUnique(Endpoint{
					Name:    fmt.Sprintf("env-jev-%d", idx+1),
					Kind:    "jev",
					Secret:  strings.Join(parts[1:], ":"),
					Tier:    "backup",
					Enabled: true,
					Source:  "env:TOKGON_POOL",
				})
			}
		}
	}

	// 4. Single environment variables fallback
	envAcc := firstNonEmpty(os.Getenv("CF_ACCOUNT_ID"), os.Getenv("CLOUDFLARE_ACCOUNT_ID"))
	envTok := firstNonEmpty(os.Getenv("CF_API_TOKEN"), os.Getenv("CLOUDFLARE_API_TOKEN"))
	if envAcc != "" && envTok != "" {
		addUnique(Endpoint{
			Name:      "env-cf",
			Kind:      "cloudflare",
			AccountID: envAcc,
			Secret:    envTok,
			Tier:      "free",
			Enabled:   true,
			Source:    "env",
		})
	}
	if envJev := firstNonEmpty(os.Getenv("JEV_API_KEY"), os.Getenv("TYPESAFE_API_KEY")); envJev != "" {
		addUnique(Endpoint{
			Name:    "env-jev",
			Kind:    "jev",
			Secret:  envJev,
			Tier:    "backup",
			Enabled: true,
			Source:  "env",
		})
	}

	if len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

func SavePoolEndpoint(ep Endpoint) error {
	ep.Name = strings.TrimSpace(ep.Name)
	ep.Secret = strings.TrimSpace(ep.Secret)
	ep.AccountID = strings.TrimSpace(ep.AccountID)
	if ep.Name == "" || ep.Secret == "" {
		return errors.New("endpoint name and token/key are required")
	}
	if ep.Kind == "cloudflare" && ep.AccountID == "" {
		return errors.New("cloudflare endpoint requires account ID")
	}
	if ep.Tier == "" {
		if ep.Kind == "cloudflare" {
			ep.Tier = "free"
		} else {
			ep.Tier = "backup"
		}
	}
	ep.Enabled = true

	var saved []Endpoint
	if rawPool, err := osGetSecret(TargetProviderPool); err == nil && strings.TrimSpace(rawPool) != "" {
		_ = json.Unmarshal([]byte(rawPool), &saved)
	}

	replaced := false
	for i := range saved {
		if strings.EqualFold(saved[i].Name, ep.Name) {
			saved[i] = ep
			replaced = true
			break
		}
	}
	if !replaced {
		saved = append(saved, ep)
	}

	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	return osSetSecret(TargetProviderPool, string(raw))
}

func RemovePoolEndpoint(name string) (bool, error) {
	name = strings.TrimSpace(name)
	var saved []Endpoint
	if rawPool, err := osGetSecret(TargetProviderPool); err == nil && strings.TrimSpace(rawPool) != "" {
		_ = json.Unmarshal([]byte(rawPool), &saved)
	}
	var kept []Endpoint
	removed := false
	for _, ep := range saved {
		if strings.EqualFold(ep.Name, name) {
			removed = true
			continue
		}
		kept = append(kept, ep)
	}
	if strings.EqualFold(name, "cf-default") {
		_ = osDeleteSecret(TargetCFAccountID)
		_ = osDeleteSecret(TargetCFAPIToken)
		removed = true
	}
	if strings.EqualFold(name, "jev-default") {
		_ = osDeleteSecret(TargetJevAPIKey)
		removed = true
	}
	raw, _ := json.Marshal(kept)
	if err := osSetSecret(TargetProviderPool, string(raw)); err != nil {
		return removed, err
	}
	return removed, nil
}

func GetCloudflare() (CloudflareCreds, error) {
	pool, err := LoadPool()
	if err != nil {
		return CloudflareCreds{}, ErrNotFound
	}
	for _, ep := range pool {
		if ep.Enabled && ep.Kind == "cloudflare" {
			return CloudflareCreds{AccountID: ep.AccountID, APIToken: ep.Secret, Source: ep.Source}, nil
		}
	}
	return CloudflareCreds{}, ErrNotFound
}

func SaveCloudflare(accountID, apiToken string) error {
	return SavePoolEndpoint(Endpoint{
		Name:      "cf-free-1",
		Kind:      "cloudflare",
		AccountID: accountID,
		Secret:    apiToken,
		Tier:      "free",
		Enabled:   true,
	})
}

func GetJev() (JevCreds, error) {
	pool, err := LoadPool()
	if err != nil {
		return JevCreds{}, ErrNotFound
	}
	for _, ep := range pool {
		if ep.Enabled && ep.Kind == "jev" {
			return JevCreds{APIKey: ep.Secret, Source: ep.Source}, nil
		}
	}
	return JevCreds{}, ErrNotFound
}

func SaveJev(apiKey string) error {
	return SavePoolEndpoint(Endpoint{
		Name:    "jev-1",
		Kind:    "jev",
		Secret:  apiKey,
		Tier:    "backup",
		Enabled: true,
	})
}

func DeleteAll() error {
	_ = osDeleteSecret(TargetProviderPool)
	_ = osDeleteSecret(TargetCFAccountID)
	_ = osDeleteSecret(TargetCFAPIToken)
	_ = osDeleteSecret(TargetJevAPIKey)
	return nil
}

func Mask(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 8 {
		return "****"
	}
	return s[:4] + "…" + s[len(s)-4:]
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
