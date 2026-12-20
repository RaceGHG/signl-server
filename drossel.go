package main

import (
	"context"
	"sync"
	"time"
)

// drossel begrenzt die Bandbreite aller Downloads zusammen (Token-Eimer).
type drossel struct {
	mu      sync.Mutex
	frei    float64
	zuletzt time.Time
}

// warte verbraucht n Bytes bei rate Bytes/s und schläft, wenn der Eimer leer ist.
func (d *drossel) warte(ctx context.Context, n int, rate float64) error {
	if rate <= 0 {
		return nil
	}
	d.mu.Lock()
	jetzt := time.Now()
	if d.zuletzt.IsZero() {
		d.zuletzt = jetzt
	}
	d.frei += jetzt.Sub(d.zuletzt).Seconds() * rate
	if d.frei > rate/4 {
		d.frei = rate / 4 // höchstens eine Viertelsekunde Vorrat
	}
	d.zuletzt = jetzt
	d.frei -= float64(n)
	var w time.Duration
	if d.frei < 0 {
		w = time.Duration(-d.frei / rate * float64(time.Second))
	}
	d.mu.Unlock()
	if w <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(w):
		return nil
	}
}

// blockGroesse: bei kleinen Grenzen kleinere Häppchen, damit es gleichmäßig läuft.
func blockGroesse(rate float64) int {
	const gross = 256 << 10
	if rate <= 0 {
		return gross
	}
	n := int(rate / 10)
	if n < 16<<10 {
		n = 16 << 10
	}
	if n > gross {
		n = gross
	}
	return n
}
