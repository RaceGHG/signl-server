package main

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

type api struct {
	store  *store
	eng    *engine
	token  string
	name   string
	data   string
	keys   *schluesselBund
	bib    *bibliothek
	update *updatePruefer
	mux    *http.ServeMux
}

// Funktionen, die diese Version kann — die Apps blenden danach Knöpfe ein.
var funktionen = []string{"pause", "aufnahmen", "mediathek", "schluessel", "gesehen", "einstellungen", "ablage"}

func newAPI(s *store, e *engine, token, name, data string) http.Handler {
	return newAPIMit(s, e, token, name, data, &updatePruefer{})
}

func newAPIMit(s *store, e *engine, token, name, data string, u *updatePruefer) http.Handler {
	a := &api{store: s, eng: e, token: token, name: name, data: data, mux: http.NewServeMux(),
		keys: ladeSchluessel(filepath.Join(data, "keys.json")), bib: &bibliothek{}, update: u}
	m := a.mux
	m.HandleFunc("GET /{$}", a.index)
	m.HandleFunc("GET /api/v1/info", a.auth(a.info))
	m.HandleFunc("GET /api/v1/downloads", a.auth(a.list))
	m.HandleFunc("POST /api/v1/downloads", a.auth(a.add))
	m.HandleFunc("POST /api/v1/downloads/{id}/cancel", a.auth(a.cancel))
	m.HandleFunc("POST /api/v1/downloads/{id}/retry", a.auth(a.retry))
	m.HandleFunc("POST /api/v1/downloads/{id}/pause", a.auth(a.pause))
	m.HandleFunc("POST /api/v1/downloads/{id}/resume", a.auth(a.resume))
	m.HandleFunc("POST /api/v1/downloads/{id}/stop", a.auth(a.stop))
	m.HandleFunc("POST /api/v1/downloads/{id}/watched", a.auth(a.watched))
	m.HandleFunc("DELETE /api/v1/downloads/{id}", a.auth(a.remove))
	m.HandleFunc("GET /api/v1/files/{id}", a.auth(a.file))
	m.HandleFunc("POST /api/v1/recordings", a.auth(a.record))
	m.HandleFunc("GET /api/v1/library", a.auth(a.library))
	m.HandleFunc("GET /api/v1/library/{id}/file", a.auth(a.libraryFile))
	m.HandleFunc("GET /api/v1/library/{id}/poster", a.auth(a.libraryPoster))
	m.HandleFunc("GET /api/v1/settings", a.admin(a.getSettings))
	m.HandleFunc("PUT /api/v1/settings", a.admin(a.putSettings))
	m.HandleFunc("POST /api/v1/settings/test-notification", a.admin(a.testNotification))
	m.HandleFunc("GET /api/v1/keys", a.admin(a.listKeys))
	m.HandleFunc("POST /api/v1/keys", a.admin(a.addKey))
	m.HandleFunc("DELETE /api/v1/keys/{id}", a.admin(a.removeKey))
	return cors(m)
}

// Webadressen, die den Server aus dem Browser ansprechen dürfen (SIGNL Web). Zusätzlich localhost zum Entwickeln
// und was in SIGNL_ORIGINS steht (durch Kommas getrennt, z. B. eine eigene Adresse der Web-App).
var erlaubteHerkunft = []string{"https://app.signlplus.delta-code.de"}

func herkunftErlaubt(o string) bool {
	if o == "" {
		return false
	}
	for _, e := range erlaubteHerkunft {
		if o == e {
			return true
		}
	}
	for _, e := range strings.Split(os.Getenv("SIGNL_ORIGINS"), ",") {
		if e = strings.TrimSpace(e); e != "" && o == e {
			return true
		}
	}
	u, err := url.Parse(o)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
}

// cors erlaubt SIGNL Web den Zugriff aus dem Browser. Der Zugangsschlüssel bleibt Pflicht — CORS sagt nur, welche Webseite fragen darf.
// Chrome fragt bei Adressen im Heimnetz zusätzlich nach (Private Network Access); auch das wird nur für erlaubte Herkunft bejaht.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o := r.Header.Get("Origin")
		if herkunftErlaubt(o) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", o)
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range")
			h.Set("Access-Control-Max-Age", "600")
			if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
				h.Set("Access-Control-Allow-Private-Network", "true")
			}
		}
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type rolleSchluessel struct{}

// rolle: „admin“ (Hauptschlüssel) oder „geraet“ (eigener Geräteschlüssel).
func rolle(r *http.Request) string {
	if v, ok := r.Context().Value(rolleSchluessel{}).(string); ok {
		return v
	}
	return ""
}

// auth prüft den Zugangsschlüssel: Kopfzeile `Authorization: Bearer …` oder,
// für Player, die keine Kopfzeilen setzen können, `?token=…`.
func (a *api) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if got == "" {
			got = r.URL.Query().Get("token")
		}
		var wer string
		switch {
		case got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) == 1:
			wer = "admin"
		case a.keys.pruefe(got) != nil:
			wer = "geraet"
		default:
			// Wer falsch rät, wartet kurz.
			time.Sleep(400 * time.Millisecond)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Zugangsschlüssel falsch"})
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), rolleSchluessel{}, wer)))
	}
}

// admin: nur mit dem Hauptschlüssel (Einstellungen, Geräteschlüssel).
func (a *api) admin(next http.HandlerFunc) http.HandlerFunc {
	return a.auth(func(w http.ResponseWriter, r *http.Request) {
		if rolle(r) != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Nur mit dem Hauptschlüssel des Servers"})
			return
		}
		next(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *api) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

func (a *api) info(w http.ResponseWriter, r *http.Request) {
	free, total := diskSpace(a.data)
	c := a.eng.cfg.get()
	antwort := map[string]any{
		"name":       a.name,
		"version":    Version,
		"api":        2,
		"funktionen": funktionen,
		"rolle":      rolle(r),
		"ffmpeg":     hasFFmpeg(),
		"freeBytes":  free,
		"totalBytes": total,
		"ablage":     c.Ablage,
		"limitMBs":   c.LimitMBs,
	}
	if c.FensterVon != "" {
		antwort["fenster"] = map[string]any{"von": c.FensterVon, "bis": c.FensterBis, "offen": c.imFenster(time.Now())}
	}
	if u := a.update.get(); u != nil {
		antwort["update"] = u
	}
	writeJSON(w, 200, antwort)
}

func (a *api) list(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"downloads": a.store.list()})
}

type addRequest struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Subtitle     string  `json:"subtitle"`
	URL          string  `json:"url"`
	Poster       string  `json:"poster"`
	Kind         string  `json:"kind"`
	Folder       string  `json:"folder"`
	Duration     float64 `json:"duration"`
	Series       string  `json:"series"`
	SeriesPoster string  `json:"seriesPoster"`
	Season       int     `json:"season"`
	Episode      int     `json:"episode"`
	Year         int     `json:"year"`
	Overview     string  `json:"overview"`
	// Aufnahmen
	Channel string     `json:"channel"`
	Start   *time.Time `json:"start"`
	End     *time.Time `json:"end"`
}

func gueltigeAdresse(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func kuerzen(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (a *api) lesen(w http.ResponseWriter, r *http.Request) (addRequest, bool) {
	var req addRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Ungültige Anfrage"})
		return req, false
	}
	if !gueltigeAdresse(req.URL) {
		writeJSON(w, 400, map[string]string{"error": "Die Adresse muss mit http:// oder https:// beginnen"})
		return req, false
	}
	req.ID = kuerzen(strings.TrimSpace(req.ID), 300)
	req.Overview = kuerzen(req.Overview, 4000)
	if req.Season < 0 || req.Season > 999 {
		req.Season = 0
	}
	if req.Episode < 0 || req.Episode > 9999 {
		req.Episode = 0
	}
	if req.Year < 1870 || req.Year > 2200 {
		req.Year = 0
	}
	return req, true
}

func (a *api) add(w http.ResponseWriter, r *http.Request) {
	req, ok := a.lesen(w, r)
	if !ok {
		return
	}
	if req.ID == "" {
		req.ID = kuerzen(req.URL, 300)
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = req.ID
	}
	switch req.Kind {
	case "movie", "series", "episode":
	default:
		req.Kind = "other"
	}

	if old, ok := a.store.get(req.ID); ok {
		switch old.State {
		case stateQueued, stateDownloading, stateCompleted, statePaused, stateScheduled:
			writeJSON(w, 200, old.public()) // schon da — nichts doppelt laden
			return
		}
	}
	d := Download{
		ID: req.ID, Title: req.Title, Subtitle: req.Subtitle, Poster: req.Poster,
		Kind: req.Kind, Folder: req.Folder, Duration: req.Duration,
		Series: req.Series, SeriesPoster: req.SeriesPoster, Season: req.Season, Episode: req.Episode,
		Year: req.Year, Overview: req.Overview,
		State: stateQueued, AddedAt: time.Now(), SourceURL: req.URL,
	}
	a.store.put(d)
	a.eng.start(d.ID)
	d, _ = a.store.get(d.ID)
	writeJSON(w, 202, d.public())
}

// record plant eine Aufnahme: url (Live-Stream), title, channel, start, end (RFC 3339).
func (a *api) record(w http.ResponseWriter, r *http.Request) {
	req, ok := a.lesen(w, r)
	if !ok {
		return
	}
	if req.Start == nil || req.End == nil || !req.End.After(*req.Start) {
		writeJSON(w, 400, map[string]string{"error": "Start und Ende fehlen oder passen nicht"})
		return
	}
	if req.End.Sub(*req.Start) > 12*time.Hour {
		writeJSON(w, 400, map[string]string{"error": "Höchstens 12 Stunden am Stück"})
		return
	}
	if !req.End.After(time.Now()) {
		writeJSON(w, 400, map[string]string{"error": "Die Sendung ist schon vorbei"})
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = "Aufnahme"
	}
	if req.ID == "" {
		req.ID = "rec_" + hashVon(req.URL + req.Start.UTC().Format(time.RFC3339))[:16]
	}
	if old, ok := a.store.get(req.ID); ok && (old.State == stateScheduled || old.State == stateDownloading || old.State == stateCompleted) {
		writeJSON(w, 200, old.public())
		return
	}
	start, ende := req.Start.UTC(), req.End.UTC()
	d := Download{
		ID: req.ID, Title: req.Title, Subtitle: req.Subtitle, Poster: req.Poster, Overview: req.Overview,
		Kind: kindRecording, Channel: req.Channel, Start: &start, End: &ende,
		Duration: ende.Sub(start).Seconds(), State: stateScheduled, AddedAt: time.Now(), SourceURL: req.URL,
	}
	a.store.put(d)
	a.eng.start(d.ID)
	d, _ = a.store.get(d.ID)
	writeJSON(w, 202, d.public())
}

func (a *api) eintrag(w http.ResponseWriter, r *http.Request) (Download, bool) {
	d, ok := a.store.get(r.PathValue("id"))
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "Unbekannter Download"})
	}
	return d, ok
}

func (a *api) cancel(w http.ResponseWriter, r *http.Request) {
	if d, ok := a.eintrag(w, r); ok {
		a.eng.cancel(d.ID)
		writeJSON(w, 200, map[string]string{"ok": "cancelled"})
	}
}

func (a *api) retry(w http.ResponseWriter, r *http.Request) {
	d, ok := a.eintrag(w, r)
	if !ok {
		return
	}
	if d.State == stateCompleted || d.State == stateDownloading || d.State == stateQueued || d.State == stateScheduled {
		writeJSON(w, 200, d.public())
		return
	}
	if d.Kind == kindRecording && d.End != nil && time.Now().After(*d.End) {
		writeJSON(w, 409, map[string]string{"error": "Die Sendung ist schon vorbei"})
		return
	}
	a.store.update(d.ID, true, func(x *Download) { x.Progress = 0; x.Bytes = 0 })
	a.eng.start(d.ID)
	d, _ = a.store.get(d.ID)
	writeJSON(w, 202, d.public())
}

func (a *api) pause(w http.ResponseWriter, r *http.Request) {
	d, ok := a.eintrag(w, r)
	if !ok {
		return
	}
	if !a.eng.anhalten(d.ID) {
		writeJSON(w, 409, map[string]string{"error": "Lässt sich gerade nicht anhalten"})
		return
	}
	d, _ = a.store.get(d.ID)
	writeJSON(w, 200, d.public())
}

func (a *api) resume(w http.ResponseWriter, r *http.Request) {
	d, ok := a.eintrag(w, r)
	if !ok {
		return
	}
	if d.State != statePaused {
		writeJSON(w, 409, map[string]string{"error": "Der Download ist nicht angehalten"})
		return
	}
	a.eng.start(d.ID)
	d, _ = a.store.get(d.ID)
	writeJSON(w, 202, d.public())
}

func (a *api) stop(w http.ResponseWriter, r *http.Request) {
	d, ok := a.eintrag(w, r)
	if !ok {
		return
	}
	if !a.eng.stoppen(d.ID) {
		writeJSON(w, 409, map[string]string{"error": "Nur laufende Aufnahmen lassen sich beenden"})
		return
	}
	writeJSON(w, 200, map[string]string{"ok": "stopping"})
}

// watched merkt sich „gesehen“ (für das Aufräumen). Body: {"watched": true|false}.
func (a *api) watched(w http.ResponseWriter, r *http.Request) {
	d, ok := a.eintrag(w, r)
	if !ok {
		return
	}
	var body struct {
		Watched *bool `json:"watched"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	an := body.Watched == nil || *body.Watched
	a.store.update(d.ID, true, func(x *Download) {
		if an {
			if x.WatchedAt == nil {
				jetzt := time.Now()
				x.WatchedAt = &jetzt
			}
		} else {
			x.WatchedAt = nil
		}
	})
	if an {
		go a.eng.aufraeumen()
	}
	d, _ = a.store.get(d.ID)
	writeJSON(w, 200, d.public())
}

func (a *api) remove(w http.ResponseWriter, r *http.Request) {
	if d, ok := a.eintrag(w, r); ok {
		a.eng.entfernen(d.ID)
		a.bib.veraltet()
		writeJSON(w, 200, map[string]string{"ok": "removed"})
	}
}

func (a *api) dateiSenden(w http.ResponseWriter, r *http.Request, rel string) {
	full := filepath.Join(a.eng.mediaDir, filepath.FromSlash(rel))
	if rel == "" || !within(a.eng.mediaDir, full) {
		writeJSON(w, 404, map[string]string{"error": "Datei nicht vorhanden"})
		return
	}
	f, err := os.Open(full)
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "Datei nicht vorhanden"})
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		writeJSON(w, 404, map[string]string{"error": "Datei nicht vorhanden"})
		return
	}
	http.ServeContent(w, r, filepath.Base(full), st.ModTime(), f)
}

// file liefert die fertige Datei mit Range-Unterstützung — zum Abspielen und
// zum Herunterladen.
func (a *api) file(w http.ResponseWriter, r *http.Request) {
	d, ok := a.store.get(r.PathValue("id"))
	if !ok || d.State != stateCompleted || d.File == "" {
		writeJSON(w, 404, map[string]string{"error": "Datei nicht vorhanden"})
		return
	}
	a.dateiSenden(w, r, d.File)
}

func (a *api) library(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"items": a.bib.einlesen(a.eng.mediaDir, a.store.snapshot())})
}

func (a *api) libraryFile(w http.ResponseWriter, r *http.Request) {
	a.bib.einlesen(a.eng.mediaDir, a.store.snapshot())
	rel, ok := a.bib.pfad(r.PathValue("id"))
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "Datei nicht vorhanden"})
		return
	}
	a.dateiSenden(w, r, rel)
}

func (a *api) libraryPoster(w http.ResponseWriter, r *http.Request) {
	a.bib.einlesen(a.eng.mediaDir, a.store.snapshot())
	rel, ok := a.bib.plakat(r.PathValue("id"))
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "Kein Bild"})
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	a.dateiSenden(w, r, rel)
}

func (a *api) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.eng.cfg.get())
}

func (a *api) putSettings(w http.ResponseWriter, r *http.Request) {
	neu := a.eng.cfg.get()
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&neu); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Ungültige Anfrage"})
		return
	}
	neu.MitteilungURL = strings.TrimSpace(neu.MitteilungURL)
	if err := a.eng.cfg.set(neu); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	go a.eng.aufraeumen()
	if neu.UpdatePruefen {
		go a.update.pruefen()
	}
	writeJSON(w, 200, a.eng.cfg.get())
}

func (a *api) testNotification(w http.ResponseWriter, r *http.Request) {
	c := a.eng.cfg.get()
	if c.MitteilungURL == "" {
		writeJSON(w, 400, map[string]string{"error": "Keine Adresse für Mitteilungen eingetragen"})
		return
	}
	if err := mitteilungSenden(c, "test", Download{Title: "Test"}); err != nil {
		writeJSON(w, 502, map[string]string{"error": "Nicht angekommen: " + err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"ok": "sent"})
}

func (a *api) listKeys(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"keys": a.keys.alle()})
}

// addKey legt einen Geräteschlüssel an. Der Schlüssel steht nur in dieser Antwort.
func (a *api) addKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	s, key := a.keys.anlegen(body.Name)
	s.Hash = ""
	writeJSON(w, 201, map[string]any{"id": s.ID, "name": s.Name, "created": s.Created, "key": key})
}

func (a *api) removeKey(w http.ResponseWriter, r *http.Request) {
	if !a.keys.entfernen(r.PathValue("id")) {
		writeJSON(w, 404, map[string]string{"error": "Unbekannter Schlüssel"})
		return
	}
	writeJSON(w, 200, map[string]string{"ok": "removed"})
}

// within: liegt p innerhalb von base (gegen ../-Tricks)?
func within(base, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
