package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Geräteschlüssel: Jedes Gerät kann einen eigenen Schlüssel bekommen, der sich einzeln sperren
// lässt. Der Hauptschlüssel (token-Datei / SIGNL_TOKEN) bleibt der Verwalter: Nur er darf
// Schlüssel und Einstellungen ändern. Gespeichert wird nur der SHA-256 der Geräteschlüssel.
type geraeteSchluessel struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Hash     string     `json:"hash"`
	Created  time.Time  `json:"created"`
	LastUsed *time.Time `json:"lastUsed,omitempty"`
}

type schluesselBund struct {
	mu        sync.Mutex
	pfad      string
	liste     []*geraeteSchluessel
	gesichert time.Time
}

func ladeSchluessel(pfad string) *schluesselBund {
	b := &schluesselBund{pfad: pfad}
	if pfad == "" {
		return b
	}
	if raw, err := os.ReadFile(pfad); err == nil {
		_ = json.Unmarshal(raw, &b.liste)
	}
	return b
}

func hashVon(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func zufall(n int) string {
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func (b *schluesselBund) sichernLocked() {
	if b.pfad == "" {
		return
	}
	raw, _ := json.MarshalIndent(b.liste, "", "  ")
	tmp := b.pfad + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, b.pfad)
	}
	b.gesichert = time.Now()
}

// pruefe sucht den Geräteschlüssel; merkt sich die letzte Nutzung (gespeichert höchstens alle 10 Minuten).
func (b *schluesselBund) pruefe(key string) *geraeteSchluessel {
	if !strings.HasPrefix(key, "sg_") {
		return nil
	}
	h := []byte(hashVon(key))
	b.mu.Lock()
	defer b.mu.Unlock()
	var treffer *geraeteSchluessel
	for _, s := range b.liste {
		if subtle.ConstantTimeCompare(h, []byte(s.Hash)) == 1 {
			treffer = s
		}
	}
	if treffer != nil {
		jetzt := time.Now()
		treffer.LastUsed = &jetzt
		if time.Since(b.gesichert) > 10*time.Minute {
			b.sichernLocked()
		}
		cp := *treffer
		return &cp
	}
	return nil
}

func (b *schluesselBund) anlegen(name string) (geraeteSchluessel, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Gerät"
	}
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	key := "sg_" + zufall(16)
	s := &geraeteSchluessel{ID: zufall(6), Name: name, Hash: hashVon(key), Created: time.Now()}
	b.mu.Lock()
	b.liste = append(b.liste, s)
	b.sichernLocked()
	b.mu.Unlock()
	return *s, key
}

func (b *schluesselBund) entfernen(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, s := range b.liste {
		if s.ID == id {
			b.liste = append(b.liste[:i], b.liste[i+1:]...)
			b.sichernLocked()
			return true
		}
	}
	return false
}

// alle: ohne Hash, neueste zuerst.
func (b *schluesselBund) alle() []geraeteSchluessel {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]geraeteSchluessel, 0, len(b.liste))
	for _, s := range b.liste {
		cp := *s
		cp.Hash = ""
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out
}
