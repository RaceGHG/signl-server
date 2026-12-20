package main

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// engine lädt Dateien herunter: normale Adressen per HTTP mit Fortsetzen,
// HLS-Listen (.m3u8) über ffmpeg, falls installiert, und nimmt Live-Sendungen auf.
type engine struct {
	store    *store
	mediaDir string
	sem      chan struct{}
	client   *http.Client
	cfg      *konfig
	bremse   drossel

	mu    sync.Mutex
	laufe map[string]*lauf
	wg    sync.WaitGroup
}

// lauf: ein gestarteter Download samt Abbruch und Fertig-Signal.
type lauf struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	fertig chan struct{}
}

// Gründe für einen Abbruch (context.Cause).
var (
	errFatal   = errors.New("fatal")               // Wiederholen hilft nicht (falsche Adresse, 4xx, kein ffmpeg)
	errPause   = errors.New("angehalten")          // Teildatei bleibt
	errAbbruch = errors.New("abgebrochen")         // Teildatei weg
	errStopp   = errors.New("aufnahme beendet")    // Aufnahme vorzeitig beenden und behalten
	errFenster = errors.New("zeitfenster zu")      // später weiter
	errEnde    = errors.New("server wird beendet") // nach dem Neustart weiter
)

// Prüfabstände (in Tests kürzer).
var (
	fensterPruefen = 20 * time.Second
	wiederholWarte = 3 * time.Second
)

func newEngine(s *store, mediaDir string, parallel int) *engine {
	if parallel < 1 {
		parallel = 2
	}
	return &engine{
		store:    s,
		mediaDir: mediaDir,
		sem:      make(chan struct{}, parallel),
		laufe:    map[string]*lauf{},
		cfg:      ladeKonfig(""),
		client: &http.Client{
			// Kein Gesamt-Timeout: Filme dauern. Nur das Warten auf Antwort ist begrenzt.
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				ResponseHeaderTimeout: 30 * time.Second,
				TLSHandshakeTimeout:   15 * time.Second,
				IdleConnTimeout:       30 * time.Second,
			},
		},
	}
}

var (
	ffmpegPath, _  = exec.LookPath("ffmpeg")
	ffprobePath, _ = exec.LookPath("ffprobe")
)

func hasFFmpeg() bool { return ffmpegPath != "" }

// resume setzt nach einem Neustart unterbrochene Downloads und geplante Aufnahmen fort.
func (e *engine) resume() {
	for _, d := range e.store.snapshot() {
		switch d.State {
		case stateDownloading, stateQueued, stateScheduled:
			e.start(d.ID)
		}
	}
}

func (e *engine) stopAll() {
	e.mu.Lock()
	for _, l := range e.laufe {
		l.cancel(errEnde)
	}
	e.mu.Unlock()
	e.wg.Wait()
}

// start reiht einen Download ein (oder plant eine Aufnahme). Läuft der Eintrag noch von einem
// gerade abgebrochenen Versuch, wird kurz auf dessen Ende gewartet.
func (e *engine) start(id string) {
	var l *lauf
	for versuch := 0; ; versuch++ {
		e.mu.Lock()
		alt := e.laufe[id]
		if alt == nil {
			ctx, cancel := context.WithCancelCause(context.Background())
			l = &lauf{ctx: ctx, cancel: cancel, fertig: make(chan struct{})}
			e.laufe[id] = l
			e.mu.Unlock()
			break
		}
		e.mu.Unlock()
		if alt.ctx.Err() == nil || versuch > 0 {
			return // läuft schon
		}
		select {
		case <-alt.fertig:
		case <-time.After(5 * time.Second):
		}
	}

	d, ok := e.store.get(id)
	if !ok {
		e.loesen(id, l)
		return
	}
	aufnahme := d.Kind == kindRecording
	e.store.update(id, true, func(d *Download) {
		if aufnahme {
			d.State = stateScheduled
		} else {
			d.State = stateQueued
		}
		d.Error, d.Speed, d.Waiting = "", 0, ""
	})
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer e.loesen(id, l)
		if aufnahme {
			e.aufnehmen(l.ctx, id)
			return
		}
		select {
		case e.sem <- struct{}{}:
			defer func() { <-e.sem }()
		case <-l.ctx.Done():
			return
		}
		e.run(l.ctx, id)
	}()
}

func (e *engine) loesen(id string, l *lauf) {
	e.mu.Lock()
	if e.laufe[id] == l {
		delete(e.laufe, id)
	}
	e.mu.Unlock()
	l.cancel(nil)
	close(l.fertig)
}

func (e *engine) abbrechenMit(id string, grund error) {
	e.mu.Lock()
	l := e.laufe[id]
	e.mu.Unlock()
	if l != nil {
		l.cancel(grund)
	}
}

// cancel bricht einen Download ab (Teildatei bleibt nicht liegen).
func (e *engine) cancel(id string) {
	e.abbrechenMit(id, errAbbruch)
	e.store.update(id, true, func(d *Download) {
		if d.State != stateCompleted {
			d.State = stateCancelled
		}
		d.Speed, d.Waiting = 0, ""
	})
	e.removePartial(id)
}

// anhalten hält einen Download an; die Teildatei bleibt, „fortsetzen“ macht dort weiter.
func (e *engine) anhalten(id string) bool {
	d, ok := e.store.get(id)
	if !ok || d.Kind == kindRecording || (d.State != stateQueued && d.State != stateDownloading) {
		return false
	}
	e.abbrechenMit(id, errPause)
	e.store.update(id, true, func(d *Download) {
		d.State, d.Speed, d.Waiting = statePaused, 0, ""
	})
	return true
}

// stoppen beendet eine laufende Aufnahme vorzeitig und behält, was aufgenommen ist.
func (e *engine) stoppen(id string) bool {
	d, ok := e.store.get(id)
	if !ok || d.Kind != kindRecording || d.State != stateDownloading {
		return false
	}
	e.abbrechenMit(id, errStopp)
	return true
}

func (e *engine) partPath(id string) string {
	return filepath.Join(e.mediaDir, ".partial", safeFile(id)+".part")
}

func (e *engine) removePartial(id string) {
	treffer, _ := filepath.Glob(globEscape(e.partPath(id)) + "*")
	for _, p := range treffer {
		_ = os.Remove(p)
	}
}

func globEscape(s string) string {
	return strings.NewReplacer("[", `\[`, "]", `\]`, "*", `\*`, "?", `\?`).Replace(s)
}

func dateiGroesse(p string) int64 {
	if st, err := os.Stat(p); err == nil {
		return st.Size()
	}
	return 0
}

func (e *engine) melden(ereignis, id string) {
	d, ok := e.store.get(id)
	if !ok {
		return
	}
	cfg := e.cfg.get()
	go func() {
		if err := mitteilungSenden(cfg, ereignis, d); err != nil {
			log.Printf("Mitteilung nicht gesendet: %v", err)
		}
	}()
}

// MARK: Downloads

func (e *engine) run(ctx context.Context, id string) {
	for {
		if !e.warteAufFenster(ctx, id) {
			return
		}
		laden := false
		e.store.update(id, true, func(d *Download) {
			if ctx.Err() == nil {
				d.State, d.Waiting = stateDownloading, ""
				laden = true
			}
		})
		d, ok := e.store.get(id)
		if !laden || !ok {
			return
		}
		fctx, fstop := context.WithCancelCause(ctx)
		go e.fensterWache(fctx, fstop)
		err := e.versuche(fctx, d)
		zu := errors.Is(context.Cause(fctx), errFenster) && ctx.Err() == nil
		fstop(nil)
		if zu {
			e.store.update(id, false, func(d *Download) { d.Speed = 0 })
			continue // Teildatei bleibt, später weiter
		}
		if ctx.Err() != nil {
			return // abgebrochen/angehalten: Zustand setzt cancel()/anhalten()
		}
		if err != nil {
			msg := err.Error()
			e.store.update(id, true, func(d *Download) {
				d.State, d.Error, d.Speed = stateFailed, msg, 0
			})
			e.melden("failed", id)
		}
		return
	}
}

func (e *engine) warteAufFenster(ctx context.Context, id string) bool {
	for erst := true; ; erst = false {
		c := e.cfg.get()
		if c.imFenster(time.Now()) {
			return true
		}
		text := c.fensterText()
		e.store.update(id, erst, func(d *Download) {
			if ctx.Err() == nil {
				d.State, d.Waiting, d.Speed = stateQueued, text, 0
			}
		})
		select {
		case <-ctx.Done():
			return false
		case <-time.After(fensterPruefen):
		}
	}
}

func (e *engine) fensterWache(ctx context.Context, stop context.CancelCauseFunc) {
	t := time.NewTicker(fensterPruefen)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !e.cfg.get().imFenster(time.Now()) {
				stop(errFenster)
				return
			}
		}
	}
}

func (e *engine) versuche(ctx context.Context, d Download) error {
	var err error
	for versuch := 0; versuch < 4; versuch++ {
		if versuch > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(versuch*versuch) * wiederholWarte):
			}
		}
		if isHLS(d.SourceURL) {
			err = e.runHLS(ctx, d)
		} else {
			err = e.runHTTP(ctx, d)
		}
		if err == nil || ctx.Err() != nil || errors.Is(err, errFatal) {
			break
		}
	}
	return err
}

// fatalFehler trägt nur die Meldung für die Apps; die Markierung „fatal“ steckt in Is, nicht im Text.
type fatalFehler struct{ msg string }

func (f fatalFehler) Error() string      { return f.msg }
func (f fatalFehler) Is(ziel error) bool { return ziel == errFatal }

func fatal(format string, a ...any) error {
	return fatalFehler{fmt.Sprintf(format, a...)}
}

func isHLS(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.Path), ".m3u8")
}

var knownExt = map[string]bool{
	".mp4": true, ".mkv": true, ".avi": true, ".ts": true, ".m4v": true,
	".mov": true, ".webm": true, ".mpg": true, ".mpeg": true, ".wmv": true, ".flv": true,
}

func extensionFor(rawURL, contentType string) string {
	if u, err := url.Parse(rawURL); err == nil {
		if ext := strings.ToLower(path.Ext(u.Path)); knownExt[ext] {
			return ext
		}
	}
	mt, _, _ := mime.ParseMediaType(contentType)
	switch mt {
	case "video/x-matroska":
		return ".mkv"
	case "video/mp2t":
		return ".ts"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	case "video/x-msvideo":
		return ".avi"
	}
	return ".mp4"
}

func (e *engine) runHTTP(ctx context.Context, d Download) error {
	part := e.partPath(d.ID)
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		return fatal("Ordner nicht beschreibbar: %v", err)
	}
	have := dateiGroesse(part)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.SourceURL, nil)
	if err != nil {
		return fatal("Ungültige Adresse")
	}
	req.Header.Set("User-Agent", "SIGNL-Server/"+Version)
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
		have = 0 // Server ignoriert Range → von vorn
	case resp.StatusCode == http.StatusPartialContent:
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		_ = os.Remove(part)
		return errors.New("Teildatei verworfen")
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return fatal("Der Anbieter antwortet mit %d", resp.StatusCode)
	default:
		return fmt.Errorf("Antwort %d", resp.StatusCode)
	}

	total := resp.ContentLength
	if total > 0 {
		total += have
	}
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/") || strings.Contains(ct, "mpegurl") {
		if strings.Contains(ct, "mpegurl") {
			return e.runHLS(ctx, d)
		}
		return fatal("Die Adresse liefert keine Videodatei (%s)", ct)
	}

	flags := os.O_CREATE | os.O_WRONLY
	if have == 0 {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return fatal("Datei nicht beschreibbar: %v", err)
	}

	e.store.update(d.ID, false, func(x *Download) { x.Total = total; x.Bytes = have })

	rate := e.cfg.get().LimitMBs * 1e6
	buf := make([]byte, 256<<10)
	written := have
	last, lastBytes, speed := time.Now(), have, 0.0
	for {
		n, rerr := resp.Body.Read(buf[:blockGroesse(rate)])
		if n > 0 {
			if werr := e.bremse.warte(ctx, n, rate); werr != nil {
				f.Close()
				return werr
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				return fatal("Schreiben fehlgeschlagen: %v", werr)
			}
			written += int64(n)
			if dt := time.Since(last); dt > 500*time.Millisecond {
				inst := float64(written-lastBytes) / dt.Seconds()
				if speed == 0 {
					speed = inst
				} else {
					speed = 0.6*speed + 0.4*inst
				}
				last, lastBytes = time.Now(), written
				rate = e.cfg.get().LimitMBs * 1e6
				w, s := written, speed
				e.store.update(d.ID, false, func(x *Download) {
					x.Bytes, x.Speed = w, s
					if total > 0 {
						x.Progress = float64(w) / float64(total)
					}
				})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if total > 0 && written < total {
		return io.ErrUnexpectedEOF
	}
	final, extras, err := e.finalize(d, part, extensionFor(d.SourceURL, resp.Header.Get("Content-Type")))
	if err != nil {
		return fatal("Ablegen fehlgeschlagen: %v", err)
	}
	e.complete(d.ID, final, extras, written)
	return nil
}

// MARK: Streams (ffmpeg)

// spurWahl: welche Spuren ffmpeg übernimmt. Ohne ffprobe bleibt es bei ffmpegs Standard (eine
// Bild- und eine Tonspur).
type spurWahl struct {
	maps  []string
	mkv   bool    // Untertitel passen nicht in MP4 → Matroska
	dauer float64 // Sekunden, falls bekannt
}

// spurenWaehlen: das beste Bild (höchste Auflösung, dann Bitrate), je Sprache und Kanalzahl die
// beste Tonspur und je Sprache einen Untertitel. So bleiben Zweitsprachen und Untertitel erhalten,
// ohne bei HLS-Listen mit mehreren Qualitäten alles doppelt zu laden.
func spurenWaehlen(ctx context.Context, quelle string) spurWahl {
	if ffprobePath == "" {
		return spurWahl{}
	}
	pctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	out, err := exec.CommandContext(pctx, ffprobePath, "-v", "error", "-print_format", "json",
		"-show_streams", "-show_format", quelle).Output()
	if err != nil {
		return spurWahl{}
	}
	return spurenAus(out)
}

func spurenAus(raw []byte) spurWahl {
	var r struct {
		Streams []struct {
			Index     int               `json:"index"`
			CodecType string            `json:"codec_type"`
			CodecName string            `json:"codec_name"`
			Width     int               `json:"width"`
			Height    int               `json:"height"`
			Channels  int               `json:"channels"`
			BitRate   string            `json:"bit_rate"`
			Tags      map[string]string `json:"tags"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return spurWahl{}
	}
	rate := func(br string, tags map[string]string) int {
		if v, err := strconv.Atoi(tags["variant_bitrate"]); err == nil && v > 0 {
			return v
		}
		v, _ := strconv.Atoi(br)
		return v
	}
	sprache := func(tags map[string]string) string {
		if l := strings.ToLower(tags["language"]); l != "" {
			return l
		}
		return "und"
	}
	bild, bildWert, bildRate := -1, -1, -1
	type kandidat struct{ index, rate int }
	ton := map[string]kandidat{}
	var tonReihe []string
	unter := map[string]int{}
	var unterReihe []string
	for _, s := range r.Streams {
		switch s.CodecType {
		case "video":
			if s.CodecName == "mjpeg" || s.CodecName == "png" {
				continue // eingebettete Bilder
			}
			w, b := s.Width*s.Height, rate(s.BitRate, s.Tags)
			if w > bildWert || (w == bildWert && b > bildRate) {
				bild, bildWert, bildRate = s.Index, w, b
			}
		case "audio":
			k := sprache(s.Tags) + "|" + strconv.Itoa(s.Channels)
			b := rate(s.BitRate, s.Tags)
			alt, da := ton[k]
			if !da {
				tonReihe = append(tonReihe, k)
			}
			if !da || b > alt.rate {
				ton[k] = kandidat{s.Index, b}
			}
		case "subtitle":
			k := sprache(s.Tags)
			if _, da := unter[k]; !da {
				unter[k] = s.Index
				unterReihe = append(unterReihe, k)
			}
		}
	}
	if bild < 0 && len(ton) == 0 {
		return spurWahl{}
	}
	var w spurWahl
	if bild >= 0 {
		w.maps = append(w.maps, "0:"+strconv.Itoa(bild))
	}
	for _, k := range tonReihe {
		w.maps = append(w.maps, "0:"+strconv.Itoa(ton[k].index))
	}
	for _, k := range unterReihe {
		w.maps = append(w.maps, "0:"+strconv.Itoa(unter[k]))
	}
	w.mkv = len(unterReihe) > 0
	w.dauer, _ = strconv.ParseFloat(r.Format.Duration, 64)
	return w
}

func (w spurWahl) args() []string {
	var a []string
	for _, m := range w.maps {
		a = append(a, "-map", m)
	}
	return a
}

var (
	outTime   = regexp.MustCompile(`^out_time_(?:us|ms)=(\d+)`)
	totalSize = regexp.MustCompile(`^total_size=(\d+)`)
)

func (e *engine) runHLS(ctx context.Context, d Download) error {
	if !hasFFmpeg() {
		return fatal("Für Streams (HLS) wird ffmpeg auf dem Server gebraucht. Das Docker-Image enthält es.")
	}
	wahl := spurenWaehlen(ctx, d.SourceURL)
	ext, format := ".mp4", "mp4"
	if wahl.mkv {
		ext, format = ".mkv", "matroska"
	}
	part := e.partPath(d.ID) + ext
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		return fatal("Ordner nicht beschreibbar: %v", err)
	}
	dauer := d.Duration
	if dauer <= 0 {
		dauer = wahl.dauer
	}
	args := []string{"-nostdin", "-y", "-loglevel", "error", "-progress", "pipe:1", "-i", d.SourceURL}
	args = append(args, wahl.args()...)
	args = append(args, "-c", "copy")
	if format == "mp4" {
		args = append(args, "-movflags", "+faststart")
	}
	args = append(args, "-f", format, part)
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return fatal("ffmpeg startet nicht: %v", err)
	}
	last, lastBytes, speed := time.Now(), int64(0), 0.0
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		zeile := sc.Text()
		if m := outTime.FindStringSubmatch(zeile); m != nil && dauer > 0 {
			us, _ := strconv.ParseFloat(m[1], 64)
			p := min(us/1e6/dauer, 0.99)
			e.store.update(d.ID, false, func(x *Download) { x.Progress = p })
		}
		if m := totalSize.FindStringSubmatch(zeile); m != nil {
			b, _ := strconv.ParseInt(m[1], 10, 64)
			if dt := time.Since(last); dt > 500*time.Millisecond && b >= lastBytes {
				inst := float64(b-lastBytes) / dt.Seconds()
				if speed == 0 {
					speed = inst
				} else {
					speed = 0.6*speed + 0.4*inst
				}
				last, lastBytes = time.Now(), b
				s := speed
				e.store.update(d.ID, false, func(x *Download) { x.Bytes, x.Speed = b, s })
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		_ = os.Remove(part)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fatal("ffmpeg: %s", strings.TrimSpace(errBuf.String()))
	}
	size := dateiGroesse(part)
	final, extras, err := e.finalize(d, part, ext)
	if err != nil {
		return fatal("Ablegen fehlgeschlagen: %v", err)
	}
	e.complete(d.ID, final, extras, size)
	return nil
}

// MARK: Aufnahmen

// aufnehmen wartet bis zum Start und nimmt bis zum Ende auf. Bricht der Stream ab, verbindet sie
// neu und hängt an (MPEG-TS lässt sich aneinanderreihen). Nach einem Neustart des Servers geht
// es an derselben Datei weiter.
func (e *engine) aufnehmen(ctx context.Context, id string) {
	d, ok := e.store.get(id)
	if !ok {
		return
	}
	if d.Start == nil || d.End == nil {
		e.store.update(id, true, func(x *Download) { x.State, x.Error = stateFailed, "Aufnahme ohne Start- oder Endzeit" })
		return
	}
	if w := time.Until(*d.Start); w > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(w):
		}
	}
	part := e.partPath(id) + ".ts"
	if err := os.MkdirAll(filepath.Dir(part), 0o755); err != nil {
		e.store.update(id, true, func(x *Download) { x.State, x.Error = stateFailed, "Ordner nicht beschreibbar" })
		return
	}
	if time.Now().After(*d.End) && dateiGroesse(part) == 0 {
		e.store.update(id, true, func(x *Download) { x.State, x.Error = stateFailed, "Die Sendung ist schon vorbei." })
		e.melden("failed", id)
		return
	}
	e.store.update(id, true, func(x *Download) {
		if ctx.Err() == nil {
			x.State = stateDownloading
		}
	})

	var letzter error
	for ctx.Err() == nil {
		rest := time.Until(*d.End)
		if rest < 2*time.Second {
			break
		}
		beginn := time.Now()
		letzter = e.aufnahmeStueck(ctx, d, part, rest)
		if ctx.Err() != nil || errors.Is(letzter, errFatal) {
			break
		}
		if letzter != nil || time.Since(beginn) < 10*time.Second {
			if letzter != nil {
				log.Printf("Aufnahme „%s“: %v – verbinde neu", d.Title, letzter)
			}
			select {
			case <-ctx.Done():
			case <-time.After(min(5*time.Second, max(time.Until(*d.End), 0))):
			}
		}
	}
	if ctx.Err() != nil && !errors.Is(context.Cause(ctx), errStopp) {
		return // abgebrochen (cancel räumt auf) oder Server endet (Neustart setzt fort)
	}
	size := dateiGroesse(part)
	if size == 0 {
		msg := "Der Sender lieferte keine Daten."
		if letzter != nil {
			msg = letzter.Error()
		}
		e.store.update(id, true, func(x *Download) { x.State, x.Error, x.Speed = stateFailed, msg, 0 })
		e.melden("failed", id)
		return
	}
	final, extras, err := e.finalize(d, part, ".ts")
	if err != nil {
		e.store.update(id, true, func(x *Download) { x.State, x.Error = stateFailed, "Ablegen fehlgeschlagen: "+err.Error() })
		e.melden("failed", id)
		return
	}
	e.complete(id, final, extras, size)
}

// aufnahmeStueck nimmt höchstens `rest` auf und hängt es an part an.
func (e *engine) aufnahmeStueck(ctx context.Context, d Download, part string, rest time.Duration) error {
	gesamt := d.End.Sub(*d.Start).Seconds()
	fortschritt := func(bytes int64) {
		p := min(time.Since(*d.Start).Seconds()/gesamt, 0.99)
		e.store.update(d.ID, false, func(x *Download) { x.Progress, x.Bytes = p, bytes })
	}
	if hasFFmpeg() {
		stueck := part + ".stueck"
		defer os.Remove(stueck)
		wahl := spurenWaehlen(ctx, d.SourceURL)
		args := []string{"-nostdin", "-y", "-loglevel", "error", "-progress", "pipe:1", "-i", d.SourceURL}
		args = append(args, wahl.args()...)
		args = append(args, "-c", "copy", "-t", strconv.Itoa(int(rest.Seconds())+1), "-f", "mpegts", stueck)
		cmd := exec.CommandContext(ctx, ffmpegPath, args...)
		out, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		var errBuf strings.Builder
		cmd.Stderr = &errBuf
		if err := cmd.Start(); err != nil {
			return fatal("ffmpeg startet nicht: %v", err)
		}
		vorher := dateiGroesse(part)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if m := totalSize.FindStringSubmatch(sc.Text()); m != nil {
				b, _ := strconv.ParseInt(m[1], 10, 64)
				fortschritt(vorher + b)
			}
		}
		werr := cmd.Wait()
		n, aerr := anhaengen(part, stueck)
		if aerr != nil {
			return fatal("Schreiben fehlgeschlagen: %v", aerr)
		}
		fortschritt(vorher + n)
		if werr != nil && ctx.Err() == nil {
			if n == 0 {
				return fmt.Errorf("ffmpeg: %s", strings.TrimSpace(errBuf.String()))
			}
			return errors.New("Stream unterbrochen")
		}
		return nil
	}
	if isHLS(d.SourceURL) {
		return fatal("Für Aufnahmen von HLS-Streams wird ffmpeg auf dem Server gebraucht.")
	}
	// Ohne ffmpeg: den Stream (meist MPEG-TS) bis zum Ende mitschreiben.
	rctx, cancel := context.WithTimeout(ctx, rest)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, d.SourceURL, nil)
	if err != nil {
		return fatal("Ungültige Adresse")
	}
	req.Header.Set("User-Agent", "SIGNL-Server/"+Version)
	resp, err := e.client.Do(req)
	if err != nil {
		if rctx.Err() != nil && ctx.Err() == nil {
			return nil
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("Der Sender antwortet mit %d", resp.StatusCode)
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fatal("Datei nicht beschreibbar: %v", err)
	}
	defer f.Close()
	geschrieben := dateiGroesse(part)
	buf := make([]byte, 128<<10)
	last := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return fatal("Schreiben fehlgeschlagen: %v", werr)
			}
			geschrieben += int64(n)
			if time.Since(last) > time.Second {
				last = time.Now()
				fortschritt(geschrieben)
			}
		}
		if rerr != nil {
			fortschritt(geschrieben)
			if rctx.Err() != nil && ctx.Err() == nil {
				return nil // Ende der Sendung erreicht
			}
			if rerr == io.EOF {
				return errors.New("Stream beendet")
			}
			return rerr
		}
	}
}

func anhaengen(ziel, quelle string) (int64, error) {
	q, err := os.Open(quelle)
	if err != nil {
		return 0, nil // nichts aufgenommen
	}
	defer q.Close()
	z, err := os.OpenFile(ziel, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(z, q)
	if cerr := z.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// MARK: Ablegen

func (e *engine) complete(id, rel string, extras []string, size int64) {
	now := time.Now()
	e.store.update(id, true, func(x *Download) {
		x.State = stateCompleted
		x.Progress = 1
		x.File = rel
		x.Extras = extras
		x.Bytes = size
		x.Total = size
		x.Error, x.Speed, x.Waiting = "", 0, ""
		x.FinishedAt = &now
	})
	e.melden("completed", id)
}

// zielOrt: Ordner (relativ zu media/) und Dateiname ohne Endung. „mediaserver“ legt so ab, wie
// Jellyfin, Plex und Emby es erwarten; mediaserver=false heißt: keine Nebendateien.
func zielOrt(d Download, ablage string) (dir, base string, mediaserver bool) {
	if ablage == "mediaserver" {
		switch {
		case d.Kind == kindRecording:
			sender := safeFile(d.Channel)
			if sender == "" {
				sender = "Sender"
			}
			zeit := time.Now()
			if d.Start != nil {
				zeit = d.Start.Local()
			}
			return filepath.Join("Aufnahmen", sender), safeFile(d.Title) + zeit.Format(" (2006-01-02 15.04)"), false
		case d.Kind == "episode" && safeFile(d.Series) != "" && d.Episode > 0:
			serie := safeFile(d.Series)
			staffel := d.Season
			if staffel <= 0 {
				staffel = 1
			}
			base := fmt.Sprintf("%s - S%02dE%02d", serie, staffel, d.Episode)
			if t := safeFile(d.Title); t != "" && !strings.EqualFold(t, serie) {
				base += " - " + t
			}
			return filepath.Join("Serien", serie, fmt.Sprintf("Season %02d", staffel)), base, true
		case d.Kind == "movie" && safeFile(d.Title) != "":
			name := safeFile(d.Title)
			if d.Year > 0 {
				name += fmt.Sprintf(" (%d)", d.Year)
			}
			return filepath.Join("Filme", name), name, true
		}
	}
	base = safeFile(d.Title)
	if base == "" {
		base = safeFile(d.ID)
	}
	if d.Subtitle != "" && d.Kind == "episode" {
		base += " - " + safeFile(d.Subtitle)
	}
	if d.Kind == kindRecording && d.Start != nil {
		base += d.Start.Local().Format(" (2006-01-02 15.04)")
	}
	return folderFor(d), base, false
}

// finalize verschiebt die Teildatei an ihren endgültigen Platz (mit „(2)" bei gleichem Namen)
// und legt bei der Mediaserver-Ablage Plakat und NFO daneben.
func (e *engine) finalize(d Download, part, ext string) (string, []string, error) {
	dirRel, base, mediaserver := zielOrt(d, e.cfg.get().Ablage)
	dir := filepath.Join(e.mediaDir, dirRel)
	if !within(e.mediaDir, dir) {
		return "", nil, errors.New("ungültiger Ordner")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, err
	}
	name := base + ext
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, name)); os.IsNotExist(err) {
			break
		}
		name = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	dst := filepath.Join(dir, name)
	if err := os.Rename(part, dst); err != nil {
		return "", nil, err
	}
	rel, _ := filepath.Rel(e.mediaDir, dst)
	var extras []string
	if mediaserver {
		extras = e.nebendateien(d, dir, strings.TrimSuffix(name, ext))
	}
	return filepath.ToSlash(rel), extras, nil
}

// nebendateien schreibt NFO und Plakat. Die Serie (tvshow.nfo, poster im Serienordner) gehört
// allen Folgen und wird erst mit dem leeren Ordner gelöscht.
func (e *engine) nebendateien(d Download, dir, base string) []string {
	var extras []string
	merke := func(p string) {
		if rel, err := filepath.Rel(e.mediaDir, p); err == nil {
			extras = append(extras, filepath.ToSlash(rel))
		}
	}
	schreibe := func(p string, daten []byte, merken bool) {
		if os.WriteFile(p, daten, 0o644) == nil && merken {
			merke(p)
		}
	}
	switch d.Kind {
	case "movie":
		schreibe(filepath.Join(dir, base+".nfo"), nfo("movie",
			[2]string{"title", d.Title}, [2]string{"year", zahl(d.Year)}, [2]string{"plot", d.Overview}), true)
		if bild, ext := e.bildLaden(d.Poster); bild != nil {
			schreibe(filepath.Join(dir, "poster"+ext), bild, true)
		}
	case "episode":
		schreibe(filepath.Join(dir, base+".nfo"), nfo("episodedetails",
			[2]string{"title", d.Title}, [2]string{"showtitle", d.Series},
			[2]string{"season", zahl(max(d.Season, 1))}, [2]string{"episode", zahl(d.Episode)},
			[2]string{"plot", d.Overview}), true)
		if bild, ext := e.bildLaden(d.Poster); bild != nil {
			schreibe(filepath.Join(dir, base+"-thumb"+ext), bild, true)
		}
		serie := filepath.Dir(dir)
		if _, err := os.Stat(filepath.Join(serie, "tvshow.nfo")); os.IsNotExist(err) {
			schreibe(filepath.Join(serie, "tvshow.nfo"), nfo("tvshow", [2]string{"title", d.Series}), false)
		}
		if treffer, _ := filepath.Glob(filepath.Join(globEscape(serie), "poster.*")); len(treffer) == 0 {
			if bild, ext := e.bildLaden(d.SeriesPoster); bild != nil {
				schreibe(filepath.Join(serie, "poster"+ext), bild, false)
			}
		}
	}
	return extras
}

func zahl(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// nfo baut eine kleine Kodi/Jellyfin-NFO; leere Felder fallen weg.
func nfo(wurzel string, felder ...[2]string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n<" + wurzel + ">\n")
	for _, f := range felder {
		if strings.TrimSpace(f[1]) == "" {
			continue
		}
		b.WriteString("  <" + f[0] + ">")
		_ = xml.EscapeText(&b, []byte(f[1]))
		b.WriteString("</" + f[0] + ">\n")
	}
	b.WriteString("</" + wurzel + ">\n")
	return []byte(b.String())
}

// bildLaden holt ein Plakat (höchstens 15 MB, nur Bilder).
func (e *engine) bildLaden(adresse string) ([]byte, string) {
	u, err := url.Parse(adresse)
	if adresse == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, ""
	}
	c := &http.Client{Timeout: 20 * time.Second}
	req, _ := http.NewRequest(http.MethodGet, adresse, nil)
	req.Header.Set("User-Agent", "SIGNL-Server/"+Version)
	resp, err := c.Do(req)
	if err != nil {
		return nil, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ""
	}
	ext := ""
	switch mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt {
	case "image/jpeg", "image/jpg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/webp":
		ext = ".webp"
	default:
		return nil, ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 15<<20+1))
	if err != nil || len(b) == 0 || len(b) > 15<<20 {
		return nil, ""
	}
	return b, ext
}

func folderFor(d Download) string {
	var parts []string
	if d.Folder != "" {
		for _, p := range strings.Split(d.Folder, "/") {
			if s := safeFile(p); s != "" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) > 0 {
		return filepath.Join(parts...)
	}
	switch d.Kind {
	case "movie":
		return "Filme"
	case "series", "episode":
		return "Serien"
	case kindRecording:
		return "Aufnahmen"
	}
	return "Sonstiges"
}

var unsafeChars = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)

// safeFile macht aus beliebigem Text einen Datei- bzw. Ordnernamen, der auf
// Windows, macOS und Linux gleich gültig ist.
func safeFile(s string) string {
	s = unsafeChars.ReplaceAllString(strings.TrimSpace(s), "_")
	s = strings.Trim(s, ". ")
	if s == ".." || s == "." {
		return ""
	}
	r := []rune(s)
	if len(r) > 120 {
		s = strings.TrimSpace(string(r[:120]))
	}
	return s
}

// MARK: Löschen und Aufräumen

// entfernen bricht ab, löscht Datei und Nebendateien und räumt leere Ordner auf.
func (e *engine) entfernen(id string) bool {
	d, ok := e.store.get(id)
	if !ok {
		return false
	}
	e.cancel(id)
	ordner := map[string]bool{}
	for _, rel := range append([]string{d.File}, d.Extras...) {
		if rel == "" {
			continue
		}
		full := filepath.Join(e.mediaDir, filepath.FromSlash(rel))
		if within(e.mediaDir, full) {
			_ = os.Remove(full)
			ordner[filepath.Dir(full)] = true
		}
	}
	for dir := range ordner {
		e.ordnerAufraeumen(dir)
	}
	e.store.remove(id)
	return true
}

// istNebendatei: Dateien, die einen sonst leeren Ordner nicht am Löschen hindern.
func istNebendatei(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".nfo":
		return true
	}
	return name == ".DS_Store" || name == "Thumbs.db"
}

// ordnerAufraeumen löscht von dir aufwärts Ordner, in denen nur noch Plakate/NFOs liegen.
func (e *engine) ordnerAufraeumen(dir string) {
	basis := filepath.Clean(e.mediaDir)
	for dir != basis && within(basis, dir) {
		eintraege, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, x := range eintraege {
			if x.IsDir() || !istNebendatei(x.Name()) {
				return
			}
		}
		for _, x := range eintraege {
			_ = os.Remove(filepath.Join(dir, x.Name()))
		}
		if os.Remove(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// aufraeumen löscht nach den Einstellungen: zu alte, gesehene und – über der Speichergrenze –
// die ältesten fertigen Downloads (gesehene zuerst). Gibt die gelöschten Kennungen zurück.
func (e *engine) aufraeumen() []string {
	c := e.cfg.get()
	jetzt := time.Now()
	tage := func(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }
	weg := map[string]bool{}
	var fertig []Download
	for _, d := range e.store.snapshot() {
		if d.State == stateCompleted {
			fertig = append(fertig, d)
		}
	}
	for _, d := range fertig {
		if c.LoeschenNachTagen > 0 && d.FinishedAt != nil && jetzt.Sub(*d.FinishedAt) >= tage(c.LoeschenNachTagen) {
			weg[d.ID] = true
		}
		if c.GesehenLoeschenNachTagen >= 0 && d.WatchedAt != nil && jetzt.Sub(*d.WatchedAt) >= tage(c.GesehenLoeschenNachTagen) {
			weg[d.ID] = true
		}
	}
	if c.SpeicherGrenzeGB > 0 {
		grenze := int64(c.SpeicherGrenzeGB * (1 << 30))
		var rest []Download
		var summe int64
		for _, d := range fertig {
			if !weg[d.ID] {
				rest = append(rest, d)
				summe += d.Total
			}
		}
		sort.SliceStable(rest, func(i, j int) bool {
			a, b := rest[i], rest[j]
			if (a.WatchedAt != nil) != (b.WatchedAt != nil) {
				return a.WatchedAt != nil
			}
			ta, tb := a.AddedAt, b.AddedAt
			if a.FinishedAt != nil {
				ta = *a.FinishedAt
			}
			if b.FinishedAt != nil {
				tb = *b.FinishedAt
			}
			return ta.Before(tb)
		})
		for i := 0; summe > grenze && i < len(rest); i++ {
			weg[rest[i].ID] = true
			summe -= rest[i].Total
		}
	}
	var ids []string
	for id := range weg {
		if d, ok := e.store.get(id); ok {
			log.Printf("Aufräumen: „%s“ gelöscht", anzeigeTitel(d))
		}
		e.entfernen(id)
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
