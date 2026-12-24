package main

import (
	"fmt"
	"math"
	"time"
)

func mean(v []float64) float64 {
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

// ema: seed SMA n periode pertama, lalu rekursif dengan k = 2/(n+1).
func ema(vals []float64, n int) (float64, bool) {
	if n <= 0 || len(vals) < n {
		return 0, false
	}
	k := 2.0 / float64(n+1)
	e := mean(vals[:n])
	for _, v := range vals[n:] {
		e = v*k + e*(1-k)
	}
	return e, true
}

// rsi: Wilder. Butuh minimal n+1 harga. Tanpa gerak sama sekali = 50.
func rsi(closes []float64, n int) (float64, bool) {
	if n <= 0 || len(closes) < n+1 {
		return 0, false
	}
	var g, l float64
	for i := 1; i <= n; i++ {
		d := closes[i] - closes[i-1]
		if d > 0 {
			g += d
		} else {
			l -= d
		}
	}
	g /= float64(n)
	l /= float64(n)
	for i := n + 1; i < len(closes); i++ {
		d := closes[i] - closes[i-1]
		var up, dn float64
		if d > 0 {
			up = d
		} else {
			dn = -d
		}
		g = (g*float64(n-1) + up) / float64(n)
		l = (l*float64(n-1) + dn) / float64(n)
	}
	switch {
	case g == 0 && l == 0:
		return 50, true
	case l == 0:
		return 100, true
	}
	return 100 - 100/(1+g/l), true
}

// Tech = kondisi teknikal pada candle terakhir.
type Tech struct {
	Day          time.Time
	Close        float64
	EMA20, EMA50 float64
	RSI14        float64
	Volume       int64
	AvgVol20     float64 // rata-rata 20 hari SEBELUM hari terakhir (pembanding volume hari ini)
	Candles      int
	ATR14        float64
}

func (t Tech) String() string {
	return fmt.Sprintf("%s close=%.2f ema20=%.2f ema50=%.2f rsi14=%.1f vol=%d avgvol20=%.0f candle=%d",
		t.Day.Format("2006-01-02"), t.Close, t.EMA20, t.EMA50, t.RSI14, t.Volume, t.AvgVol20, t.Candles)
}

// ComputeTech butuh >= 51 candle (EMA50 + satu langkah rekursif) dan 21 untuk volume.
func ComputeTech(cs []Candle) (Tech, error) {
	if len(cs) < 51 {
		return Tech{}, fmt.Errorf("candle kurang: %d (butuh >= 51)", len(cs))
	}
	closes := make([]float64, len(cs))
	for i, c := range cs {
		closes[i] = c.Close
	}
	e20, _ := ema(closes, 20)
	e50, _ := ema(closes, 50)
	r, _ := rsi(closes, 14)
	vols := make([]float64, 20)
	for i, c := range cs[len(cs)-21 : len(cs)-1] {
		vols[i] = float64(c.Volume)
	}
	a14, _ := atr(cs, 14)
	last := cs[len(cs)-1]
	return Tech{Day: last.Day, Close: last.Close, EMA20: e20, EMA50: e50, RSI14: r,
		Volume: last.Volume, AvgVol20: mean(vols), Candles: len(cs), ATR14: a14}, nil
}

// atr: Average True Range metode Wilder. Butuh minimal n+1 candle.
func atr(cs []Candle, n int) (float64, bool) {
	if n <= 0 || len(cs) < n+1 {
		return 0, false
	}
	tr := func(i int) float64 {
		hl := cs[i].High - cs[i].Low
		hc := math.Abs(cs[i].High - cs[i-1].Close)
		lc := math.Abs(cs[i].Low - cs[i-1].Close)
		return math.Max(hl, math.Max(hc, lc))
	}
	var sum float64
	for i := 1; i <= n; i++ {
		sum += tr(i)
	}
	a := sum / float64(n)
	for i := n + 1; i < len(cs); i++ {
		a = (a*float64(n-1) + tr(i)) / float64(n)
	}
	return a, true
}
