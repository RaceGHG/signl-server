package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Einstellungen des Servers. Sie liegen in settings.json im Datenordner und lassen sich in der
// Weboberfläche ändern; Umgebungsvariablen geben beim ersten Start die Werte vor.
type Einstellungen struct {
	// Ablage: "mediaserver" (Ordner und Namen, die Jellyfin, Plex und Emby direkt erkennen)
	// oder "einfach" (wie bis 1.2: Filme/Titel.mp4, Serien/…).
	Ablage string `json:"ablage"`
	// Zeitfenster für Downloads, z. B. 01:00–07:00. Leer = immer. Aufnahmen halten sich nicht daran.
	FensterVon string `json:"fensterVon"`
	FensterBis string `json:"fensterBis"`
	// Bandbreite für alle Downloads zusammen in MB/s (0 = ohne Grenze). Gilt für normale Dateien,
	// nicht für Streams über ffmpeg.
	LimitMBs float64 `json:"limitMBs"`
	// Aufräumen: fertige Downloads nach so vielen Tagen löschen (0 = nie) …
	LoeschenNachTagen int `json:"loeschenNachTagen"`
	// … gesehene nach so vielen Tagen (-1 = nie, 0 = sofort) …
	GesehenLoeschenNachTagen int `json:"gesehenLoeschenNachTagen"`
	// … und bei mehr als so vielen GB die ältesten (gesehene zuerst). 0 = ohne Grenze.
	SpeicherGrenzeGB float64 `json:"speicherGrenzeGB"`
	// Mitteilung, wenn etwas fertig ist oder scheitert: Adresse für ntfy, Discord, Slack oder
	// einen eigenen Webhook (bekommt JSON, wenn MitteilungJSON gesetzt ist).
	MitteilungURL  string `json:"mitteilungUrl"`
	MitteilungJSON bool   `json:"mitteilungJson"`
	// Einmal am Tag bei GitHub nachsehen, ob es eine neue Server-Version gibt.
	UpdatePruefen bool `json:"updatePruefen"`
}

func standardEinstellungen() Einstellungen {
	e := Einstellungen{Ablage: "mediaserver", GesehenLoeschenNachTagen: -1, UpdatePruefen: true}
	if v := os.Getenv("SIGNL_ABLAGE"); v == "einfach" || v == "mediaserver" {
		e.Ablage = v
	}
	if v := os.Getenv("SIGNL_ZEITFENSTER"); v != "" {
		if von, bis, ok := strings.Cut(v, "-"); ok {
			e.FensterVon, e.FensterBis = strings.TrimSpace(von), strings.TrimSpace(bis)
		}
	}
	if v, err := strconv.ParseFloat(os.Getenv("SIGNL_LIMIT"), 64); err == nil && v > 0 {
		e.LimitMBs = v
	}
	e.MitteilungURL = strings.TrimSpace(os.Getenv("SIGNL_MITTEILUNG"))
	if os.Getenv("SIGNL_UPDATECHECK") == "0" {
		e.UpdatePruefen = false
	}
	return e
}

// minuten liest „HH:MM“.
func minuten(s string) (int, bool) {
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return 0, false
	}
	hh, e1 := strconv.Atoi(h)
	mm, e2 := strconv.Atoi(m)
	if e1 != nil || e2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, false
	}
	return hh*60 + mm, true
}

func (e Einstellungen) pruefen() error {
	if e.Ablage != "mediaserver" && e.Ablage != "einfach" {
		return errors.New("Ablage: „mediaserver“ oder „einfach“")
	}
	if (e.FensterVon == "") != (e.FensterBis == "") {
		return errors.New("Zeitfenster: Beginn und Ende angeben (oder beide leer)")
	}
	if e.FensterVon != "" {
		if _, ok := minuten(e.FensterVon); !ok {
			return errors.New("Zeitfenster: Beginn als HH:MM")
		}
		if _, ok := minuten(e.FensterBis); !ok {
			return errors.New("Zeitfenster: Ende als HH:MM")
		}
	}
	if e.LimitMBs < 0 || e.LoeschenNachTagen < 0 || e.GesehenLoeschenNachTagen < -1 || e.SpeicherGrenzeGB < 0 {
		return errors.New("Werte dürfen nicht negativ sein")
	}
	if u := e.MitteilungURL; u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return errors.New("Mitteilung: Adresse mit http:// oder https://")
	}
	return nil
}

// imFenster: Dürfen Downloads jetzt laufen?
func (e Einstellungen) imFenster(t time.Time) bool {
	von, ok1 := minuten(e.FensterVon)
	bis, ok2 := minuten(e.FensterBis)
	if !ok1 || !ok2 || von == bis {
		return true
	}
	jetzt := t.Hour()*60 + t.Minute()
	if von < bis {
		return jetzt >= von && jetzt < bis
	}
	return jetzt >= von || jetzt < bis // über Mitternacht
}

func (e Einstellungen) fensterText() string {
	return fmt.Sprintf("Wartet auf das Zeitfenster (%s–%s)", e.FensterVon, e.FensterBis)
}

type konfig struct {
	mu   sync.Mutex
	pfad string
	wert Einstellungen
}

func ladeKonfig(pfad string) *konfig {
	k := &konfig{pfad: pfad, wert: standardEinstellungen()}
	if pfad == "" {
		return k
	}
	if b, err := os.ReadFile(pfad); err == nil {
		w := k.wert
		if json.Unmarshal(b, &w) == nil && w.pruefen() == nil {
			k.wert = w
		}
	}
	return k
}

func (k *konfig) get() Einstellungen {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.wert
}

func (k *konfig) set(e Einstellungen) error {
	if err := e.pruefen(); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.wert = e
	if k.pfad == "" {
		return nil
	}
	b, _ := json.MarshalIndent(e, "", "  ")
	tmp := k.pfad + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, k.pfad)
}
