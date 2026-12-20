package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Mediathek: alle Videodateien im Medienordner – auch solche, die nicht über SIGNL geladen wurden.
// Kennung = Anfang des SHA-256 des relativen Pfads (bleibt gleich, solange die Datei liegen bleibt).
type bibEintrag struct {
	ID       string    `json:"id"`
	Path     string    `json:"path"` // relativ zu media/
	Title    string    `json:"title"`
	Kind     string    `json:"kind"` // movie, episode, recording, other
	Series   string    `json:"series,omitempty"`
	Season   int       `json:"season,omitempty"`
	Episode  int       `json:"episode,omitempty"`
	Year     int       `json:"year,omitempty"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	Poster   bool      `json:"poster"`
	Download string    `json:"download,omitempty"` // Kennung des Downloads, falls SIGNL ihn geladen hat
}

type bibliothek struct {
	mu      sync.Mutex
	stand   time.Time
	liste   []bibEintrag
	pfade   map[string]string // ID → relativer Pfad
	plakate map[string]string // ID → relativer Pfad des Plakats
}

var (
	sxxexx   = regexp.MustCompile(`(?i)\bS(\d{1,2})\s*E(\d{1,3})\b`)
	jahrRe   = regexp.MustCompile(`\((19\d\d|20\d\d)\)`)
	saisonRe = regexp.MustCompile(`(?i)^(?:season|staffel)\s*(\d{1,2})$`)
)

func bibKennung(rel string) string {
	h := sha256.Sum256([]byte(rel))
	return hex.EncodeToString(h[:8])
}

// einlesen durchsucht den Medienordner (höchstens alle 15 Sekunden neu).
func (b *bibliothek) einlesen(mediaDir string, downloads []Download) []bibEintrag {
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Since(b.stand) < 15*time.Second && b.liste != nil {
		return b.liste
	}
	nachDatei := map[string]string{}
	for _, d := range downloads {
		if d.State == stateCompleted && d.File != "" {
			nachDatei[d.File] = d.ID
		}
	}
	var liste []bibEintrag
	pfade, plakate := map[string]string{}, map[string]string{}
	_ = filepath.WalkDir(mediaDir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if de.IsDir() {
			if strings.HasPrefix(de.Name(), ".") && p != mediaDir {
				return filepath.SkipDir // .partial und versteckte Ordner
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(de.Name()))
		if !knownExt[ext] || strings.HasPrefix(de.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(mediaDir, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		info, err := de.Info()
		if err != nil {
			return nil
		}
		e := bibEintrag{ID: bibKennung(rel), Path: rel, Size: info.Size(), Modified: info.ModTime(), Download: nachDatei[rel]}
		e.Title = strings.TrimSuffix(de.Name(), filepath.Ext(de.Name()))
		teile := strings.Split(rel, "/")
		oben := ""
		if len(teile) > 1 {
			oben = strings.ToLower(teile[0])
		}
		switch {
		case oben == "aufnahmen":
			e.Kind = kindRecording
		case sxxexx.MatchString(e.Title) || oben == "serien" || oben == "series" || oben == "tv":
			e.Kind = "episode"
			if m := sxxexx.FindStringSubmatch(e.Title); m != nil {
				e.Season, _ = strconv.Atoi(m[1])
				e.Episode, _ = strconv.Atoi(m[2])
			}
			// Serienname: Ordner unter „Serien“ (oder vor „Season NN“), sonst Teil vor „ - SxxExx“.
			if len(teile) >= 3 {
				e.Series = teile[1]
			}
			if len(teile) >= 2 && saisonRe.MatchString(teile[len(teile)-2]) && len(teile) >= 3 {
				e.Series = teile[len(teile)-3]
			}
			if e.Series == "" {
				if i := sxxexx.FindStringIndex(e.Title); i != nil {
					e.Series = strings.Trim(e.Title[:i[0]], " -._")
				}
			}
		case oben == "filme" || oben == "movies" || jahrRe.MatchString(e.Title):
			e.Kind = "movie"
		default:
			e.Kind = "other"
		}
		if m := jahrRe.FindStringSubmatch(e.Title); m != nil && e.Kind == "movie" {
			e.Year, _ = strconv.Atoi(m[1])
		}
		if pl := plakatZu(mediaDir, p); pl != "" {
			e.Poster = true
			plakate[e.ID] = pl
		}
		pfade[e.ID] = rel
		liste = append(liste, e)
		return nil
	})
	sort.Slice(liste, func(i, j int) bool { return liste[i].Modified.After(liste[j].Modified) })
	if liste == nil {
		liste = []bibEintrag{}
	}
	b.liste, b.pfade, b.plakate, b.stand = liste, pfade, plakate, time.Now()
	return liste
}

// plakatZu sucht ein Bild zur Datei: „<Name>-thumb“/„<Name>“ daneben, sonst poster/folder im
// Ordner oder (bei Staffelordnern) im Serienordner.
func plakatZu(mediaDir, datei string) string {
	dir := filepath.Dir(datei)
	base := strings.TrimSuffix(filepath.Base(datei), filepath.Ext(datei))
	kandidaten := []string{}
	for _, ext := range []string{".jpg", ".png", ".webp"} {
		kandidaten = append(kandidaten, filepath.Join(dir, base+"-thumb"+ext), filepath.Join(dir, base+ext))
	}
	for _, d := range []string{dir, filepath.Dir(dir)} {
		if !within(mediaDir, d) || filepath.Clean(d) == filepath.Clean(mediaDir) {
			continue
		}
		for _, n := range []string{"poster", "folder", "cover"} {
			for _, ext := range []string{".jpg", ".png", ".webp"} {
				kandidaten = append(kandidaten, filepath.Join(d, n+ext))
			}
		}
	}
	for _, k := range kandidaten {
		if st, err := os.Stat(k); err == nil && !st.IsDir() {
			if rel, err := filepath.Rel(mediaDir, k); err == nil {
				return filepath.ToSlash(rel)
			}
		}
	}
	return ""
}

func (b *bibliothek) pfad(id string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.pfade[id]
	return p, ok
}

func (b *bibliothek) plakat(id string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.plakate[id]
	return p, ok
}

func (b *bibliothek) veraltet() {
	b.mu.Lock()
	b.stand = time.Time{}
	b.mu.Unlock()
}
