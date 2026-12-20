package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Mitteilung bei fertigen oder gescheiterten Downloads und Aufnahmen. Ohne Adresse passiert nichts.
// ntfy (und alles, was Text annimmt): Text mit Kopfzeilen Title/Tags. Discord/Slack: deren JSON.
// Eigener Webhook mit MitteilungJSON: {"event","id","title","message","file"}.
func mitteilungSenden(e Einstellungen, ereignis string, d Download) error {
	ziel := strings.TrimSpace(e.MitteilungURL)
	if ziel == "" {
		return nil
	}
	var text, tag string
	switch ereignis {
	case "completed":
		was := "Download"
		if d.Kind == kindRecording {
			was = "Aufnahme"
		}
		text = fmt.Sprintf("%s fertig: „%s“", was, anzeigeTitel(d))
		if d.Total > 0 {
			text += fmt.Sprintf(" (%s)", groesse(d.Total))
		}
		tag = "white_check_mark"
	case "failed":
		text = fmt.Sprintf("Fehlgeschlagen: „%s“ – %s", anzeigeTitel(d), d.Error)
		tag = "warning"
	case "test":
		text = "Test vom SIGNL Download-Server – Mitteilungen kommen an."
		tag = "bell"
	default:
		return nil
	}

	var body []byte
	typ := "text/plain; charset=utf-8"
	switch {
	case strings.Contains(ziel, "discord.com/api/webhooks") || strings.Contains(ziel, "discordapp.com/api/webhooks"):
		body, _ = json.Marshal(map[string]string{"content": text})
		typ = "application/json"
	case strings.Contains(ziel, "hooks.slack.com"):
		body, _ = json.Marshal(map[string]string{"text": text})
		typ = "application/json"
	case e.MitteilungJSON:
		body, _ = json.Marshal(map[string]string{"event": ereignis, "id": d.ID, "title": anzeigeTitel(d), "message": text, "file": d.File})
		typ = "application/json"
	default:
		body = []byte(text)
	}
	req, err := http.NewRequest(http.MethodPost, ziel, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", typ)
	if typ != "application/json" {
		req.Header.Set("Title", "SIGNL Download-Server")
		req.Header.Set("Tags", tag)
	}
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("Antwort %d", resp.StatusCode)
	}
	return nil
}

func anzeigeTitel(d Download) string {
	if d.Kind == "episode" && d.Series != "" && d.Episode > 0 {
		return fmt.Sprintf("%s S%02dE%02d", d.Series, max(d.Season, 1), d.Episode)
	}
	if d.Subtitle != "" {
		return d.Title + " · " + d.Subtitle
	}
	return d.Title
}

func groesse(b int64) string {
	switch {
	case b >= 1<<30:
		return strings.Replace(fmt.Sprintf("%.1f GB", float64(b)/(1<<30)), ".", ",", 1)
	case b >= 1<<20:
		return fmt.Sprintf("%d MB", b>>20)
	default:
		return fmt.Sprintf("%d KB", b>>10)
	}
}
