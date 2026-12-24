package main

import (
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 16, 10, 0, 0, 0, time.UTC)

func it(id int64, src, title string, at time.Time, sent, conf, rel float64) Item {
	return Item{NewsID: id, Ticker: "BREN", Source: src, Title: title, At: at,
		Out: map[string]Out{"m": {Relevance: rel, Sentiment: sent, Confidence: conf}}}
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestClusterEvents(t *testing.T) {
	items := []Item{
		it(1, "cnbc_market", "OJK Denda DSSA BREN CUAN Rp 2,1 Triliun", t0, -0.5, 1, 1),
		it(2, "kontan_investasi", "OJK Denda DSSA, BREN, dan CUAN, Totalnya Tembus Rp 2,1 Triliun", t0.Add(2*time.Hour), -0.5, 1, 1),
		it(3, "detik_finance", "Harga Emas Antam Naik Hari Ini", t0.Add(time.Hour), 0.2, 1, 1),
		it(4, "cnbc_market", "OJK Denda DSSA BREN CUAN Rp 2,1 Triliun", t0.Add(30*time.Hour), -0.5, 1, 1),
	}
	g := ClusterEvents(items)
	if len(g) != 3 {
		t.Fatalf("harus 3 peristiwa (A+B, C, D), dapat %d: %v", len(g), g)
	}
	if len(g[0]) != 2 {
		t.Errorf("berita 1 dan 2 harus satu peristiwa: %v", g)
	}
}

func TestScoreSingleItem(t *testing.T) {
	// S = 0.8*0.5*1.0 = 0.4; bobot habis dibagi, jadi skor = S
	s, ok := ScoreTicker([]Item{it(1, "cnbc_market", "judul satu", t0, 0.8, 0.5, 1)}, t0, "m", decayProfiles[0])
	if !ok || !approx(s.Score, 0.4) || s.Events != 1 || s.Items != 1 {
		t.Fatalf("%+v ok=%v", s, ok)
	}
}

func TestScoreTimeDecay(t *testing.T) {
	// profil h4: berita 4 jam lebih tua berbobot 0.5. num = 0.7*0.4 + 0.7*0.5*(-0.4)=0.14, den=1.05
	items := []Item{
		it(1, "cnbc_market", "alpha bravo charlie", t0, 0.8, 0.5, 1),
		it(2, "cnbc_market", "delta echo foxtrot", t0.Add(-4*time.Hour), -0.8, 0.5, 1),
	}
	s, ok := ScoreTicker(items, t0, "m", decayProfiles[0])
	if !ok || math.Abs(s.Score-0.14/1.05) > 1e-9 {
		t.Fatalf("score=%v want %v", s.Score, 0.14/1.05)
	}
	if math.Abs(s.EffWeight-1.05) > 1e-9 {
		t.Errorf("effweight=%v want 1.05", s.EffWeight)
	}
	// berita lama saja: bobot menyusut, skor tetap S_i, tetapi EffWeight kecil
	old, _ := ScoreTicker(items[1:], t0, "m", decayProfiles[0])
	if !approx(old.Score, -0.4) || old.EffWeight >= 0.7 {
		t.Errorf("berita lama: %+v", old)
	}
}

func TestDuplicatesCountOnce(t *testing.T) {
	var items []Item
	for i := 0; i < 5; i++ {
		items = append(items, it(int64(i), "cnbc_market", "OJK denda DSSA BREN CUAN triliun rupiah", t0, -0.5, 1, 1))
	}
	items = append(items, it(9, "cnbc_market", "Harga emas Antam naik hari ini", t0, 0.5, 1, 1))
	s, ok := ScoreTicker(items, t0, "m", decayProfiles[0])
	if !ok || s.Events != 2 || s.Items != 6 {
		t.Fatalf("%+v", s)
	}
	if !approx(s.Score, 0) {
		t.Errorf("5 duplikat harus dihitung satu: skor=%v, want 0", s.Score)
	}
}

func TestModelMissingAndWeights(t *testing.T) {
	items := []Item{it(1, "antara_ekonomi", "alpha bravo charlie", t0, 0.5, 1, 1)}
	if _, ok := ScoreTicker(items, t0, "model-lain", decayProfiles[0]); ok {
		t.Error("model tanpa penilaian harus dilewati")
	}
	s, _ := ScoreTicker(items, t0, "m", decayProfiles[0])
	if !approx(s.EffWeight, 0.4) {
		t.Errorf("bobot Antara = %v, want 0.4", s.EffWeight)
	}
	// peristiwa yang dilaporkan juga oleh CNBC memakai bobot tertinggi (0.7)
	items = append(items, it(2, "cnbc_market", "alpha bravo charlie delta", t0, 0.5, 1, 1))
	s, _ = ScoreTicker(items, t0, "m", decayProfiles[0])
	if !approx(s.EffWeight, 0.7) || s.Events != 1 {
		t.Errorf("%+v", s)
	}
}
