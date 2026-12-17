package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	modeMu  sync.Mutex
	modeCur = "auto"
)

func modePath() string {
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		return filepath.Join(d, "OpenDisplaySender", "mode.txt")
	}
	return ""
}

func validMode(m string) bool {
	return m == "auto" || m == "tcp" || m == "aoa" || m == "wifi"
}

// loadMode lit le mode choisi dans le menu (sinon celui de la ligne de commande).
func loadMode(def string) {
	modeMu.Lock()
	defer modeMu.Unlock()
	modeCur = def
	if p := modePath(); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			if m := strings.TrimSpace(string(b)); validMode(m) {
				modeCur = m
			}
		}
	}
}

func getMode() string { modeMu.Lock(); defer modeMu.Unlock(); return modeCur }

func setMode(m string) {
	if !validMode(m) {
		return
	}
	modeMu.Lock()
	modeCur = m
	modeMu.Unlock()
	if p := modePath(); p != "" {
		os.WriteFile(p, []byte(m), 0o644)
	}
	logf("mode de connexion : %s", m)
}
