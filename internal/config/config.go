package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
)

var (
	// Version and DefaultGitHubRepo can be overridden at build time via -ldflags "-X tokgon/internal/config.Version=... -X tokgon/internal/config.DefaultGitHubRepo=..."
	Version           = "1.1.0"
	DefaultGitHubRepo = "truongqv12/tokgon"
)

const (
	DefaultModel       = "@cf/cloudflare/clef-flash"
	EscalationModel    = "@cf/cloudflare/clef"
	DefaultJevModel    = "jev-latest"
	DefaultNeuronCap   = 9000 // 90% of Cloudflare's 10,000 free Neurons/day -> $0 guaranteed
	DefaultMaxPayloadB = 12 * 1024
	DefaultMaxRetries  = 1
	ModeShadow         = "shadow"
	ModeActive         = "active"
	ModeOff            = "off"
	StrategyFreeFirst  = "free-first"  // Exhaust all $0 free-tier accounts (least-used first) before touching backup/paid keys
	StrategyRoundRobin = "round-robin" // Spread requests evenly across all healthy endpoints
	StrategyFastest    = "fastest"     // Route to lowest-latency healthy endpoint
)

type Settings struct {
	Mode              string  `json:"mode"`                // "shadow" (default), "active", "off"
	Enabled           bool    `json:"enabled"`             // Master switch
	Provider          string  `json:"provider"`            // "auto" (default), "cloudflare", "jev", "local"
	RotationStrategy  string  `json:"rotation_strategy"`   // "free-first" (default), "round-robin", "fastest"
	CloudflareModel   string  `json:"cloudflare_model"`    // Default: @cf/cloudflare/clef-flash
	EscalationModel   string  `json:"escalation_model"`    // Default: @cf/cloudflare/clef
	JevModel          string  `json:"jev_model"`           // Default: jev-latest
	DailyNeuronLimit  int     `json:"daily_neuron_limit"`  // Default: 9000 (Free tier cap)
	MaxPayloadBytes   int     `json:"max_payload_bytes"`   // Default: 12288 (<12KB redacted summary)
	MaxStopRetries    int     `json:"max_stop_retries"`    // Default: 1
	StopConfidenceMin float64 `json:"stop_confidence_min"` // Default: 0.72
	CacheTTLHours     int     `json:"cache_ttl_hours"`     // Default: 24
	DashboardPort     int     `json:"dashboard_port"`      // Default: 19460
	GitHubRepo        string  `json:"github_repo"`         // owner/repo for GitHub Releases self-update
}

func DefaultSettings() Settings {
	repo := DefaultGitHubRepo
	if envRepo := os.Getenv("TOKGON_GITHUB_REPO"); envRepo != "" {
		repo = envRepo
	}
	return Settings{
		Mode:              ModeShadow,
		Enabled:           true,
		Provider:          "auto",
		RotationStrategy:  StrategyFreeFirst,
		CloudflareModel:   DefaultModel,
		EscalationModel:   EscalationModel,
		JevModel:          DefaultJevModel,
		DailyNeuronLimit:  DefaultNeuronCap,
		MaxPayloadBytes:   DefaultMaxPayloadB,
		MaxStopRetries:    DefaultMaxRetries,
		StopConfidenceMin: 0.72,
		CacheTTLHours:     24,
		DashboardPort:     19460,
		GitHubRepo:        repo,
	}
}

// DataDir returns the OS-appropriate config & SQLite directory (Windows AppData, macOS/Linux/CentOS XDG ~/.config/tokgon).
func DataDir() (string, error) {
	if custom := os.Getenv("TOKGON_HOME"); custom != "" {
		if err := os.MkdirAll(custom, 0o700); err != nil {
			return "", err
		}
		return custom, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	var dir string
	switch runtime.GOOS {
	case "windows":
		if appData := os.Getenv("LOCALAPPDATA"); appData != "" {
			dir = filepath.Join(appData, "Tokgon")
		} else {
			dir = filepath.Join(home, ".tokgon")
		}
	default:
		// Standard XDG path across Linux, CentOS, RHEL, Ubuntu, and macOS CLI tools
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			dir = filepath.Join(xdg, "tokgon")
		} else {
			dir = filepath.Join(home, ".config", "tokgon")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// DefaultInstallBinDir returns the universal per-user binary install location for any OS without assuming custom folders.
func DefaultInstallBinDir() (string, error) {
	if custom := os.Getenv("TOKGON_BIN_DIR"); custom != "" {
		return custom, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		if appData := os.Getenv("LOCALAPPDATA"); appData != "" {
			return filepath.Join(appData, "Tokgon", "bin"), nil
		}
		return filepath.Join(home, ".tokgon", "bin"), nil
	}
	// On Linux / CentOS / RHEL: root installs to /usr/local/bin; non-root installs to ~/.local/bin
	if os.Geteuid() == 0 {
		return "/usr/local/bin", nil
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// IsHeadlessOrSSH detects SSH sessions or headless Linux/CentOS servers without a GUI display.
func IsHeadlessOrSSH() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CLIENT") != "" {
		return true
	}
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return true
	}
	return false
}

func DBPath() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tokgon.db"), nil
}

func SettingsPath() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "settings.json"), nil
}

func BackupsDir() (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	b := filepath.Join(dir, "backups")
	if err := os.MkdirAll(b, 0o700); err != nil {
		return "", err
	}
	return b, nil
}

func Load() (Settings, error) {
	cfg := DefaultSettings()
	p, err := SettingsPath()
	if err != nil {
		return cfg, err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return DefaultSettings(), err
	}
	if cfg.DailyNeuronLimit <= 0 {
		cfg.DailyNeuronLimit = DefaultNeuronCap
	}
	if cfg.MaxPayloadBytes <= 0 {
		cfg.MaxPayloadBytes = DefaultMaxPayloadB
	}
	if cfg.MaxStopRetries <= 0 {
		cfg.MaxStopRetries = DefaultMaxRetries
	}
	if cfg.CloudflareModel == "" {
		cfg.CloudflareModel = DefaultModel
	}
	if cfg.JevModel == "" {
		cfg.JevModel = DefaultJevModel
	}
	if cfg.Provider == "" {
		cfg.Provider = "auto"
	}
	if cfg.RotationStrategy == "" {
		cfg.RotationStrategy = StrategyFreeFirst
	}
	if cfg.Mode == "" {
		cfg.Mode = ModeShadow
	}
	if cfg.DashboardPort <= 0 {
		cfg.DashboardPort = 19460
	}
	if envRepo := os.Getenv("TOKGON_GITHUB_REPO"); envRepo != "" {
		cfg.GitHubRepo = envRepo
	} else if cfg.GitHubRepo == "" {
		cfg.GitHubRepo = DefaultGitHubRepo
	}
	return cfg, nil
}

func Save(cfg Settings) error {
	p, err := SettingsPath()
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o600)
}
