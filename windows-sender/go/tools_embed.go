//go:build embedtools

package main

import (
	"embed"
	"os"
	"path/filepath"
)

//go:embed assets/*
var toolsFS embed.FS

// extractTools writes the embedded ffmpeg and adb next to the log, once per version.
func extractTools() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base, _ = os.UserHomeDir()
	}
	dir := filepath.Join(base, "OpenDisplaySender", "tools")
	if os.MkdirAll(dir, 0o755) != nil {
		return ""
	}
	entries, _ := toolsFS.ReadDir("assets")
	for _, e := range entries {
		data, err := toolsFS.ReadFile("assets/" + e.Name())
		if err != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if st, err := os.Stat(p); err == nil && st.Size() == int64(len(data)) {
			continue
		}
		os.WriteFile(p, data, 0o755)
	}
	return dir
}
