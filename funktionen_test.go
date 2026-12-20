package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const tok = "geheim123456789012"

func einstellen(t *testing.T, srv *httptest.Server, aenderung map[string]any) {
	t.Helper()
	code, b := call(t, "PUT", srv.URL+"/api/v1/settings", tok, aenderung)
	if code != 200 {
		t.Fatalf("Einstellungen: %d %s", code, b)
	}
}

func liste(t *testing.T, srv *httptest.Server, id string) Download {
	t.Helper()
	_, b := call(t, "GET", srv.URL+"/api/v1/downloads", tok, nil)
	var l struct{ Downloads []Download }
	_ = json.Unmarshal(b, &l)
	for _, d := range l.Downloads {
		if d.ID == id {
			return d
		}
	}
	return Download{}
}

// quelleMit liefert Videos, Bilder und auf Wunsch gedrosselt (…?langsam).
func quelleMit(t *testing.T, inhalt []byte) *httptest.Server {
	t.Helper()
	q := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".jpg"):
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("\xff\xd8\xff bild " + r.URL.Path))
		case r.URL.Query().Has("langsam"):
			w.Header().Set("Content-Type", "video/mp4")
			start := 0
			if rg := r.Header.Get("Range"); strings.HasPrefix(rg, "bytes=") {
				var n int
				_, _ = fmtSscanf(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"), &n)
				start = n
				w.Header().Set("Content-Range", "bytes "+itoa(start)+"-"+itoa(len(inhalt)-1)+"/"+itoa(len(inhalt)))
				w.Header().Set("Content-Length", itoa(len(inhalt)-start))
				w.WriteHeader(206)
			} else {
				w.Header().Set("Content-Length", itoa(len(inhalt)))
			}
			for i := start; i < len(inhalt); i += 20_000 {
				end := min(i+20_000, len(inhalt))
				if _, err := w.Write(inhalt[i:end]); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				time.Sleep(20 * time.Millisecond)
			}
		default:
			w.Header().Set("Content-Type", "video/mp4")
			http.ServeContent(w, r, "x.mp4", time.Now(), bytes.NewReader(inhalt))
		}
	}))
	t.Cleanup(q.Close)
	return q
}

func TestAblageWieJellyfinMitPlakatUndNFO(t *testing.T) {
	q := quelleMit(t, bytes.Repeat([]byte("x"), 1000))
	srv, _, dir := testServer(t)
	media := filepath.Join(dir, "media")
	for _, nr := range []int{1, 2} {
		call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{
			"id": "ep" + itoa(nr), "title": "Folge " + itoa(nr), "kind": "episode", "url": q.URL + "/v.mp4",
			"series": "Meine Serie", "season": 2, "episode": nr, "poster": q.URL + "/ep.jpg",
			"seriesPoster": q.URL + "/serie.jpg", "overview": "Inhalt & mehr",
		})
	}
	d := warte(t, srv, "ep1", stateCompleted)
	warte(t, srv, "ep2", stateCompleted)
	if d.File != "Serien/Meine Serie/Season 02/Meine Serie - S02E01 - Folge 1.mp4" {
		t.Fatalf("Pfad: %q", d.File)
	}
	nfoText, _ := os.ReadFile(filepath.Join(media, "Serien/Meine Serie/Season 02/Meine Serie - S02E01 - Folge 1.nfo"))
	if !strings.Contains(string(nfoText), "<episode>1</episode>") || !strings.Contains(string(nfoText), "Inhalt &amp; mehr") {
		t.Fatalf("NFO: %s", nfoText)
	}
	for _, p := range []string{"Serien/Meine Serie/Season 02/Meine Serie - S02E01 - Folge 1-thumb.jpg", "Serien/Meine Serie/tvshow.nfo", "Serien/Meine Serie/poster.jpg"} {
		if _, err := os.Stat(filepath.Join(media, p)); err != nil {
			t.Fatalf("fehlt: %s", p)
		}
	}
	// Film mit Jahr: eigener Ordner, poster.jpg, NFO.
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{
		"id": "m", "title": "Der Film", "year": 2021, "kind": "movie", "url": q.URL + "/v.mp4", "poster": q.URL + "/p.jpg",
	})
	m := warte(t, srv, "m", stateCompleted)
	if m.File != "Filme/Der Film (2021)/Der Film (2021).mp4" || len(m.Extras) != 2 {
		t.Fatalf("Film: %q %v", m.File, m.Extras)
	}
	// Löschen räumt Nebendateien und leere Ordner mit auf – auch den Serienordner nach der letzten Folge.
	for _, id := range []string{"ep1", "ep2", "m"} {
		call(t, "DELETE", srv.URL+"/api/v1/downloads/"+id, tok, nil)
	}
	for _, p := range []string{"Serien", "Filme"} {
		if _, err := os.Stat(filepath.Join(media, p)); !os.IsNotExist(err) {
			t.Fatalf("%s bleibt liegen", p)
		}
	}
}

func TestAblageEinfachWieFrueher(t *testing.T) {
	q := quelleMit(t, []byte("abc"))
	srv, _, _ := testServer(t)
	einstellen(t, srv, map[string]any{"ablage": "einfach"})
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "f", "title": "Film", "year": 2020, "kind": "movie", "url": q.URL + "/v.mp4"})
	if d := warte(t, srv, "f", stateCompleted); d.File != "Filme/Film.mp4" || len(d.Extras) != 0 {
		t.Fatalf("%q %v", d.File, d.Extras)
	}
}

func TestSpurwahlNimmtBestesBildUndAlleSprachen(t *testing.T) {
	probe := `{"streams":[
	 {"index":0,"codec_type":"video","codec_name":"h264","width":640,"height":360,"tags":{"variant_bitrate":"800000"}},
	 {"index":1,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"variant_bitrate":"800000","language":"deu"}},
	 {"index":2,"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"tags":{"variant_bitrate":"6000000"}},
	 {"index":3,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"variant_bitrate":"6000000","language":"deu"}},
	 {"index":4,"codec_type":"audio","codec_name":"aac","channels":2,"tags":{"language":"eng"}},
	 {"index":5,"codec_type":"subtitle","codec_name":"webvtt","tags":{"language":"deu"}},
	 {"index":6,"codec_type":"subtitle","codec_name":"webvtt","tags":{"language":"deu"}},
	 {"index":7,"codec_type":"video","codec_name":"mjpeg","width":4000,"height":4000}
	],"format":{"duration":"120.5"}}`
	w := spurenAus([]byte(probe))
	if got := strings.Join(w.maps, " "); got != "0:2 0:3 0:4 0:5" || !w.mkv || w.dauer != 120.5 {
		t.Fatalf("Spuren: %q mkv=%v dauer=%v", got, w.mkv, w.dauer)
	}
	if w := spurenAus([]byte(`{"streams":[{"index":0,"codec_type":"video","width":1,"height":1},{"index":1,"codec_type":"audio","channels":2}]}`)); w.mkv {
		t.Fatal("ohne Untertitel bleibt es MP4")
	}
}

// Echter Stream mit zwei Tonspuren und Untertiteln – nur, wenn ffmpeg da ist.
func TestHLSBehaeltAlleSpuren(t *testing.T) {
	if ffmpegPath == "" || ffprobePath == "" {
		t.Skip("ffmpeg fehlt")
	}
	hls := t.TempDir()
	srt := filepath.Join(hls, "u.srt")
	_ = os.WriteFile(srt, []byte("1\n00:00:00,000 --> 00:00:02,000\nHallo\n"), 0o644)
	cmd := exec.Command(ffmpegPath, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=10", "-f", "lavfi", "-i", "sine=frequency=440",
		"-f", "lavfi", "-i", "sine=frequency=880", "-i", srt, "-t", "4", "-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-c:s", "mov_text",
		"-metadata:s:a:0", "language=deu", "-metadata:s:a:1", "language=eng", "-metadata:s:s:0", "language=deu",
		filepath.Join(hls, "quelle.mp4"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("Testvideo: %v %s", err, out)
	}
	if out, err := exec.Command(ffmpegPath, "-loglevel", "error", "-i", filepath.Join(hls, "quelle.mp4"), "-map", "0:v", "-map", "0:a",
		"-c", "copy", "-f", "mpegts", filepath.Join(hls, "s.ts")).CombinedOutput(); err != nil {
		t.Skipf("TS: %v %s", err, out)
	}
	// Eine einfache Liste mit einem Segment (beide Tonspuren im TS).
	_ = os.WriteFile(filepath.Join(hls, "index.m3u8"), []byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:5\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXTINF:4.0,\ns.ts\n#EXT-X-ENDLIST\n"), 0o644)
	q := httptest.NewServer(http.FileServer(http.Dir(hls)))
	defer q.Close()
	srv, e, _ := testServer(t)
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "h", "title": "Stream", "kind": "movie", "url": q.URL + "/index.m3u8"})
	var d Download
	for i := 0; i < 300; i++ {
		if d = liste(t, srv, "h"); d.State == stateCompleted || d.State == stateFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if d.State != stateCompleted {
		t.Fatalf("Zustand %s: %s", d.State, d.Error)
	}
	out, _ := exec.Command(ffprobePath, "-v", "error", "-show_entries", "stream=codec_type", "-of", "csv=p=0",
		filepath.Join(e.mediaDir, filepath.FromSlash(d.File))).Output()
	if strings.Count(string(out), "audio") != 2 {
		t.Fatalf("Tonspuren: %s", out)
	}
}

func TestAnhaltenUndFortsetzen(t *testing.T) {
	inhalt := bytes.Repeat([]byte("0123456789"), 60_000) // 600 KB, ~0,6 s gedrosselt
	q := quelleMit(t, inhalt)
	srv, e, _ := testServer(t)
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "p", "title": "P", "kind": "movie", "url": q.URL + "/v.mp4?langsam=1"})
	warte(t, srv, "p", stateDownloading)
	time.Sleep(250 * time.Millisecond)
	if code, b := call(t, "POST", srv.URL+"/api/v1/downloads/p/pause", tok, nil); code != 200 {
		t.Fatalf("pause: %d %s", code, b)
	}
	time.Sleep(100 * time.Millisecond)
	if d := liste(t, srv, "p"); d.State != statePaused {
		t.Fatalf("Zustand %s", d.State)
	}
	if dateiGroesse(e.partPath("p")) == 0 {
		t.Fatal("Teildatei fehlt nach dem Anhalten")
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/downloads/p/resume", tok, nil); code != 202 {
		t.Fatalf("resume: %d", code)
	}
	d := warte(t, srv, "p", stateCompleted)
	b, _ := os.ReadFile(filepath.Join(e.mediaDir, filepath.FromSlash(d.File)))
	if !bytes.Equal(b, inhalt) {
		t.Fatal("Datei nach dem Fortsetzen nicht identisch")
	}
}

func TestTempoWirdGemeldet(t *testing.T) {
	q := quelleMit(t, bytes.Repeat([]byte("x"), 600_000))
	srv, _, _ := testServer(t)
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "s", "title": "S", "url": q.URL + "/v.mp4?langsam=1"})
	var tempo float64
	for i := 0; i < 60 && tempo == 0; i++ {
		tempo = liste(t, srv, "s").Speed
		time.Sleep(30 * time.Millisecond)
	}
	if tempo <= 0 {
		t.Fatal("kein Tempo gemeldet")
	}
}

func TestZeitfensterWartetUndStartetDann(t *testing.T) {
	alt := fensterPruefen
	fensterPruefen = 30 * time.Millisecond
	defer func() { fensterPruefen = alt }()
	q := quelleMit(t, []byte("inhalt"))
	srv, _, _ := testServer(t)
	zu := time.Now().Add(2 * time.Hour)
	einstellen(t, srv, map[string]any{"fensterVon": zu.Format("15:04"), "fensterBis": zu.Add(time.Hour).Format("15:04")})
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "z", "title": "Z", "url": q.URL + "/v.mp4"})
	time.Sleep(150 * time.Millisecond)
	if d := liste(t, srv, "z"); d.State != stateQueued || !strings.Contains(d.Waiting, "Zeitfenster") {
		t.Fatalf("sollte warten: %s %q", d.State, d.Waiting)
	}
	einstellen(t, srv, map[string]any{"fensterVon": "", "fensterBis": ""})
	warte(t, srv, "z", stateCompleted)
}

func TestZeitfensterUeberMitternacht(t *testing.T) {
	e := Einstellungen{FensterVon: "23:00", FensterBis: "06:00"}
	tag := func(h, m int) time.Time { return time.Date(2026, 1, 1, h, m, 0, 0, time.Local) }
	if !e.imFenster(tag(23, 30)) || !e.imFenster(tag(2, 0)) || e.imFenster(tag(12, 0)) || e.imFenster(tag(6, 0)) {
		t.Fatal("Fenster über Mitternacht falsch")
	}
	if (Einstellungen{Ablage: "mediaserver", FensterVon: "25:00", FensterBis: "01:00", GesehenLoeschenNachTagen: -1}).pruefen() == nil {
		t.Fatal("ungültige Uhrzeit angenommen")
	}
}

func TestBandbreiteWirdBegrenzt(t *testing.T) {
	q := quelleMit(t, bytes.Repeat([]byte("x"), 700_000))
	srv, _, _ := testServer(t)
	einstellen(t, srv, map[string]any{"limitMBs": 1})
	start := time.Now()
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "b", "title": "B", "url": q.URL + "/v.mp4"})
	warte(t, srv, "b", stateCompleted)
	if d := time.Since(start); d < 400*time.Millisecond {
		t.Fatalf("zu schnell für 1 MB/s: %v", d)
	}
}

// Live-Stream ohne Ende; Aufnahme ohne ffmpeg (schreibt den Stream direkt mit).
func liveQuelle(t *testing.T) *httptest.Server {
	q := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		paket := bytes.Repeat([]byte{0x47}, 188*50)
		for {
			if _, err := w.Write(paket); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	t.Cleanup(q.Close)
	return q
}

func ohneFFmpeg(t *testing.T) {
	alt := ffmpegPath
	ffmpegPath = ""
	t.Cleanup(func() { ffmpegPath = alt })
}

func TestAufnahmeNimmtBisZumEndeAuf(t *testing.T) {
	ohneFFmpeg(t)
	q := liveQuelle(t)
	srv, e, _ := testServer(t)
	start, ende := time.Now().Add(300*time.Millisecond), time.Now().Add(2500*time.Millisecond)
	code, b := call(t, "POST", srv.URL+"/api/v1/recordings", tok, map[string]any{
		"title": "Nachrichten", "channel": "Erstes", "url": q.URL + "/live.ts", "start": start, "end": ende,
	})
	if code != 202 {
		t.Fatalf("Aufnahme: %d %s", code, b)
	}
	var d Download
	_ = json.Unmarshal(b, &d)
	if d.State != stateScheduled {
		t.Fatalf("sollte geplant sein: %s", d.State)
	}
	var fertig Download
	for i := 0; i < 100; i++ {
		if fertig = liste(t, srv, d.ID); fertig.State == stateCompleted || fertig.State == stateFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if fertig.State != stateCompleted || !strings.HasPrefix(fertig.File, "Aufnahmen/Erstes/Nachrichten (") || !strings.HasSuffix(fertig.File, ".ts") {
		t.Fatalf("%s %q %s", fertig.State, fertig.File, fertig.Error)
	}
	if dateiGroesse(filepath.Join(e.mediaDir, filepath.FromSlash(fertig.File))) == 0 {
		t.Fatal("Aufnahme leer")
	}
	// Vorbei: abgelehnt.
	if code, _ := call(t, "POST", srv.URL+"/api/v1/recordings", tok, map[string]any{
		"title": "Alt", "url": q.URL, "start": time.Now().Add(-2 * time.Hour), "end": time.Now().Add(-time.Hour),
	}); code != 400 {
		t.Fatalf("vergangene Sendung: %d", code)
	}
}

func TestAufnahmeVorzeitigBeenden(t *testing.T) {
	ohneFFmpeg(t)
	q := liveQuelle(t)
	srv, _, _ := testServer(t)
	_, b := call(t, "POST", srv.URL+"/api/v1/recordings", tok, map[string]any{
		"title": "Lang", "channel": "K", "url": q.URL, "start": time.Now(), "end": time.Now().Add(time.Hour),
	})
	var d Download
	_ = json.Unmarshal(b, &d)
	warte(t, srv, d.ID, stateDownloading)
	time.Sleep(400 * time.Millisecond)
	if code, b := call(t, "POST", srv.URL+"/api/v1/downloads/"+d.ID+"/stop", tok, nil); code != 200 {
		t.Fatalf("stop: %d %s", code, b)
	}
	if f := warte(t, srv, d.ID, stateCompleted); f.Total == 0 {
		t.Fatal("nichts behalten")
	}
}

func TestAufraeumenGesehenUndSpeichergrenze(t *testing.T) {
	q := quelleMit(t, bytes.Repeat([]byte("x"), 2000))
	srv, e, _ := testServer(t)
	for _, id := range []string{"a", "b", "c"} {
		call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": id, "title": "T" + id, "kind": "movie", "url": q.URL + "/" + id + ".mp4"})
		warte(t, srv, id, stateCompleted)
	}
	call(t, "POST", srv.URL+"/api/v1/downloads/b/watched", tok, map[string]any{"watched": true})
	einstellen(t, srv, map[string]any{"gesehenLoeschenNachTagen": 0})
	if weg := e.aufraeumen(); len(weg) != 1 || weg[0] != "b" {
		t.Fatalf("gesehen: %v", weg)
	}
	// Grenze knapp über einer Datei: die älteste geht.
	einstellen(t, srv, map[string]any{"speicherGrenzeGB": 3000.0 / (1 << 30)})
	if weg := e.aufraeumen(); len(weg) != 1 || weg[0] != "a" {
		t.Fatalf("Grenze: %v", weg)
	}
	if liste(t, srv, "c").State != stateCompleted {
		t.Fatal("c sollte bleiben")
	}
}

func TestMitteilungWennFertig(t *testing.T) {
	var mu sync.Mutex
	var bekommen []string
	empf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bekommen = append(bekommen, r.Header.Get("Title")+"|"+string(b))
		mu.Unlock()
	}))
	defer empf.Close()
	q := quelleMit(t, []byte("abc"))
	srv, _, _ := testServer(t)
	einstellen(t, srv, map[string]any{"mitteilungUrl": empf.URL + "/signl"})
	if code, _ := call(t, "POST", srv.URL+"/api/v1/settings/test-notification", tok, nil); code != 200 {
		t.Fatalf("Test-Mitteilung: %d", code)
	}
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "n", "title": "Neuer Film", "kind": "movie", "url": q.URL + "/v.mp4"})
	warte(t, srv, "n", stateCompleted)
	for i := 0; i < 50; i++ {
		mu.Lock()
		n := len(bekommen)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bekommen) < 2 || !strings.Contains(bekommen[1], "Download fertig: „Neuer Film“") || !strings.HasPrefix(bekommen[1], "SIGNL Download-Server|") {
		t.Fatalf("Mitteilungen: %q", bekommen)
	}
}

func TestMediathekZeigtAuchFremdeDateien(t *testing.T) {
	srv, _, dir := testServer(t)
	ordner := filepath.Join(dir, "media", "Filme", "Eigener Film (2019)")
	_ = os.MkdirAll(ordner, 0o755)
	_ = os.WriteFile(filepath.Join(ordner, "Eigener Film (2019).mkv"), []byte("video"), 0o644)
	_ = os.WriteFile(filepath.Join(ordner, "poster.jpg"), []byte("bild"), 0o644)
	serie := filepath.Join(dir, "media", "Serien", "Show", "Season 01")
	_ = os.MkdirAll(serie, 0o755)
	_ = os.WriteFile(filepath.Join(serie, "Show - S01E02.mp4"), []byte("folge"), 0o644)
	_ = os.MkdirAll(filepath.Join(dir, "media", ".partial"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "media", ".partial", "x.part.mp4"), []byte("halb"), 0o644)

	_, b := call(t, "GET", srv.URL+"/api/v1/library", tok, nil)
	var l struct{ Items []bibEintrag }
	_ = json.Unmarshal(b, &l)
	if len(l.Items) != 2 {
		t.Fatalf("Einträge: %s", b)
	}
	var film, folge bibEintrag
	for _, it := range l.Items {
		if it.Kind == "movie" {
			film = it
		} else {
			folge = it
		}
	}
	if film.Year != 2019 || !film.Poster || folge.Series != "Show" || folge.Season != 1 || folge.Episode != 2 {
		t.Fatalf("film %+v folge %+v", film, folge)
	}
	if code, b := call(t, "GET", srv.URL+"/api/v1/library/"+film.ID+"/file", tok, nil); code != 200 || string(b) != "video" {
		t.Fatalf("Datei: %d %q", code, b)
	}
	if code, b := call(t, "GET", srv.URL+"/api/v1/library/"+film.ID+"/poster", tok, nil); code != 200 || string(b) != "bild" {
		t.Fatalf("Plakat: %d %q", code, b)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/library/unbekannt/file", tok, nil); code != 404 {
		t.Fatalf("unbekannt: %d", code)
	}
}

func TestGeraeteschluesselEinzelnSperrbar(t *testing.T) {
	srv, _, _ := testServer(t)
	code, b := call(t, "POST", srv.URL+"/api/v1/keys", tok, map[string]any{"name": "iPhone"})
	if code != 201 {
		t.Fatalf("anlegen: %d %s", code, b)
	}
	var k struct{ ID, Key string }
	_ = json.Unmarshal(b, &k)
	if !strings.HasPrefix(k.Key, "sg_") {
		t.Fatalf("Schlüssel: %q", k.Key)
	}
	if code, b := call(t, "GET", srv.URL+"/api/v1/info", k.Key, nil); code != 200 || !strings.Contains(string(b), `"rolle":"geraet"`) {
		t.Fatalf("Gerät info: %d %s", code, b)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/settings", k.Key, nil); code != 403 {
		t.Fatalf("Gerät darf Einstellungen nicht lesen: %d", code)
	}
	if code, _ := call(t, "POST", srv.URL+"/api/v1/keys", k.Key, map[string]any{"name": "x"}); code != 403 {
		t.Fatalf("Gerät darf keine Schlüssel anlegen: %d", code)
	}
	_, b = call(t, "GET", srv.URL+"/api/v1/keys", tok, nil)
	if strings.Contains(string(b), "hash\":\"") && strings.Contains(string(b), hashVon(k.Key)) {
		t.Fatal("Hash in der Liste")
	}
	if code, _ := call(t, "DELETE", srv.URL+"/api/v1/keys/"+k.ID, tok, nil); code != 200 {
		t.Fatalf("sperren: %d", code)
	}
	if code, _ := call(t, "GET", srv.URL+"/api/v1/info", k.Key, nil); code != 401 {
		t.Fatalf("gesperrter Schlüssel: %d", code)
	}
}

func TestUpdateHinweis(t *testing.T) {
	if !neuer("v1.3.0", "1.2.1") || neuer("v1.2.1", "1.2.1") || neuer("1.2.0", "1.2.1") || !neuer("2.0", "1.9.9") || neuer("x", "1.0") {
		t.Fatal("Versionsvergleich")
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v99.0.0","html_url":"https://github.com/RaceGHG/signl-server/releases/tag/v99.0.0"}`))
	}))
	defer gh.Close()
	u := &updatePruefer{quelle: gh.URL}
	u.pruefen()
	if n := u.get(); n == nil || n.Version != "99.0.0" {
		t.Fatalf("Update: %+v", n)
	}
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "media"), 0o755)
	s, _ := newStore(dir)
	srv := httptest.NewServer(newAPIMit(s, newEngine(s, filepath.Join(dir, "media"), 1), tok, "T", dir, u))
	defer srv.Close()
	if _, b := call(t, "GET", srv.URL+"/api/v1/info", tok, nil); !strings.Contains(string(b), `"update":{"version":"99.0.0"`) || !strings.Contains(string(b), `"api":2`) {
		t.Fatalf("info: %s", b)
	}
}

func TestAbbrechenUndSofortWiederholen(t *testing.T) {
	q := quelleMit(t, bytes.Repeat([]byte("x"), 600_000))
	srv, _, _ := testServer(t)
	call(t, "POST", srv.URL+"/api/v1/downloads", tok, map[string]any{"id": "w", "title": "W", "url": q.URL + "/v.mp4?langsam=1"})
	warte(t, srv, "w", stateDownloading)
	call(t, "POST", srv.URL+"/api/v1/downloads/w/cancel", tok, nil)
	call(t, "POST", srv.URL+"/api/v1/downloads/w/retry", tok, nil)
	warte(t, srv, "w", stateCompleted)
}

func itoa(n int) string { return strconvItoa(n) }
