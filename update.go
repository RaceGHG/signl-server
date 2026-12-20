package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Update-Hinweis: einmal am Tag die neueste Version auf GitHub abfragen (nur lesend, ohne Daten
// über den Server; abschaltbar in den Einstellungen oder mit SIGNL_UPDATECHECK=0).
const releaseAPI = "https://api.github.com/repos/RaceGHG/signl-server/releases/latest"

type updateInfo struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

type updatePruefer struct {
	mu     sync.Mutex
	neu    *updateInfo
	quelle string
}

func (u *updatePruefer) get() *updateInfo {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.neu
}

// neuer: ist a (z. B. „1.3.0“ oder „v1.3.0“) neuer als b?
func neuer(a, b string) bool {
	teile := func(v string) []int {
		v = strings.TrimPrefix(strings.TrimSpace(v), "v")
		v, _, _ = strings.Cut(v, "-")
		var out []int
		for _, p := range strings.Split(v, ".") {
			n, err := strconv.Atoi(p)
			if err != nil {
				return nil
			}
			out = append(out, n)
		}
		return out
	}
	x, y := teile(a), teile(b)
	if x == nil || y == nil {
		return false
	}
	for i := 0; i < len(x) || i < len(y); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			return p > q
		}
	}
	return false
}

func (u *updatePruefer) pruefen() {
	quelle := u.quelle
	if quelle == "" {
		quelle = releaseAPI
	}
	req, _ := http.NewRequest(http.MethodGet, quelle, nil)
	req.Header.Set("User-Agent", "SIGNL-Server/"+Version)
	req.Header.Set("Accept", "application/vnd.github+json")
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var r struct {
		Tag string `json:"tag_name"`
		URL string `json:"html_url"`
	}
	if json.NewDecoder(resp.Body).Decode(&r) != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if neuer(r.Tag, Version) {
		if u.neu == nil || u.neu.Version != strings.TrimPrefix(r.Tag, "v") {
			log.Printf("Neue Version des SIGNL Download-Servers: %s — %s", r.Tag, r.URL)
		}
		u.neu = &updateInfo{Version: strings.TrimPrefix(r.Tag, "v"), URL: r.URL}
	} else {
		u.neu = nil
	}
}

// laufen prüft beim Start und dann täglich, solange es in den Einstellungen an ist.
func (u *updatePruefer) laufen(k *konfig) {
	if Version == "dev" {
		return
	}
	for {
		if k.get().UpdatePruefen {
			u.pruefen()
		} else {
			u.mu.Lock()
			u.neu = nil
			u.mu.Unlock()
		}
		time.Sleep(24 * time.Hour)
	}
}
