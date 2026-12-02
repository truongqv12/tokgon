//go:build !windows

package creds

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"tokgon/internal/config"
)

func osSetSecret(target, secret string) error {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("/usr/bin/security", "delete-generic-password", "-a", "tokgon", "-s", target).Run()
		if err := exec.Command("/usr/bin/security", "add-generic-password", "-a", "tokgon", "-s", target, "-w", secret).Run(); err == nil {
			return nil
		}
	}
	// Headless Linux / CentOS / fallback: store inside 0600 XDG credentials.json
	storeMap, p, err := loadLinuxCredMap()
	if err != nil {
		return err
	}
	storeMap[target] = secret
	raw, err := json.MarshalIndent(storeMap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, raw, 0o600)
}

func osGetSecret(target string) (string, error) {
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("/usr/bin/security", "find-generic-password", "-a", "tokgon", "-s", target, "-w").Output()
		if err == nil && strings.TrimSpace(string(out)) != "" {
			return strings.TrimSpace(string(out)), nil
		}
	}
	storeMap, _, err := loadLinuxCredMap()
	if err != nil {
		return "", ErrNotFound
	}
	v, ok := storeMap[target]
	if !ok || strings.TrimSpace(v) == "" {
		return "", ErrNotFound
	}
	return strings.TrimSpace(v), nil
}

func osDeleteSecret(target string) error {
	if runtime.GOOS == "darwin" {
		_ = exec.Command("/usr/bin/security", "delete-generic-password", "-a", "tokgon", "-s", target).Run()
	}
	storeMap, p, err := loadLinuxCredMap()
	if err != nil {
		return nil
	}
	delete(storeMap, target)
	raw, _ := json.MarshalIndent(storeMap, "", "  ")
	_ = os.WriteFile(p, raw, 0o600)
	return nil
}

func loadLinuxCredMap() (map[string]string, string, error) {
	dir, err := config.DataDir()
	if err != nil {
		return nil, "", err
	}
	p := filepath.Join(dir, "credentials.json")
	m := make(map[string]string)
	raw, err := os.ReadFile(p)
	if err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m, p, nil
}
