package main

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	// Naikkan versi bila rumus, jendela, atau ambang pengelompokan berubah (evaluasi mingguan butuh ini).
	scoreConfigVersion = "s1"
	eventWindow        = 24 * time.Hour // berita satu peristiwa harus terbit dalam jarak ini
	eventSimilarity    = 0.35           // ambang kemiripan judul (Jaccard) untuk satu peristiwa
	scoreLookback      = 7 * 24 * time.Hour
	minEffWeight       = 1e-6
)

// DecayProfile: laju penyusutan lambda per jam.
type DecayProfile struct {
	Name   string
	Lambda float64
}

var decayProfiles = []DecayProfile{
	{"h4", math.Ln2 / 4},   // half-life 4 jam (dokumen konsep: lambda 0.173)
	{"h48", math.Ln2 / 48}, // half-life 48 jam: bertahan melewati malam dan akhir pekan
}

// Out = satu penilaian LLM untuk satu pasangan berita-ticker.
type Out struct{ Relevance, Sentiment, Confidence float64 }

// Item = satu pasangan berita-ticker beserta penilaian tiap model.
type Item struct {
	NewsID                int64
	Ticker, Source, Title string
	At                    time.Time
	Out                   map[string]Out
}

func sourceWeight(name string) float64 {
	for _, f := range feeds {
		if f.Name == name {
			return f.Weight
		}
	}
	return 0.4
}

var stopwords = map[string]bool{"yang": true, "dan": true, "dengan": true, "untuk": true, "dari": true, "ini": true,
	"itu": true, "ada": true, "jadi": true, "atau": true, "pada": true, "the": true, "ke": true, "di": true}

func tokens(title string) map[string]struct{} {
	f := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !(unicode.IsLetter(r) || unicode.IsDigit(r)) })
	out := make(map[string]struct{}, len(f))
	for _, w := range f {
		if len([]rune(w)) >= 3 && !stopwords[w] {
			out[w] = struct{}{}
		}
	}
	return out
}

func jaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// ClusterEvents mengelompokkan berita satu ticker menjadi peristiwa: terbit berdekatan (eventWindow)
// dan judulnya mirip. Tidak bergantung pada model, supaya skor antar model sebanding.
func ClusterEvents(items []Item) [][]int {
	n := len(items)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	find := func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	tk := make([]map[string]struct{}, n)
	for i, it := range items {
		tk[i] = tokens(it.Title)
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			dt := items[i].At.Sub(items[j].At)
			if dt < 0 {
				dt = -dt
			}
			if dt <= eventWindow && jaccard(tk[i], tk[j]) >= eventSimilarity {
				parent[find(i)] = find(j)
			}
		}
	}
	groups := map[int][]int{}
	for i := range items {
		r := find(i)
		groups[r] = append(groups[r], i)
	}
	out := make([][]int, 0, len(groups))
	for _, g := range groups {
		out = append(out, g)
	}
	sort.Slice(out, func(a, b int) bool { return out[a][0] < out[b][0] })
	return out
}

// Score = skor sentimen berbobot-waktu satu ticker untuk satu model dan satu profil decay.
type Score struct {
	Ticker, Model, Profile string
	Score, EffWeight       float64
	Events, Items          int
}

// ScoreTicker menerapkan rumus dokumen konsep, dengan satu perubahan: berita satu peristiwa dihitung sekali.
//
//	S_i      = sentiment * confidence * relevance
//	S_event  = rata-rata S_i anggota peristiwa; waktu = terbit paling awal; bobot = bobot sumber tertinggi
//	S_t      = sum(w * exp(-lambda*dt) * S_event) / sum(w * exp(-lambda*dt))
func ScoreTicker(items []Item, asof time.Time, model string, p DecayProfile) (Score, bool) {
	var num, den float64
	events, count := 0, 0
	for _, g := range ClusterEvents(items) {
		var sum, w float64
		var earliest time.Time
		k := 0
		for _, idx := range g {
			it := items[idx]
			o, ok := it.Out[model]
			if !ok {
				continue
			}
			sum += o.Sentiment * o.Confidence * o.Relevance
			if k == 0 || it.At.Before(earliest) {
				earliest = it.At
			}
			w = math.Max(w, sourceWeight(it.Source))
			k++
		}
		if k == 0 {
			continue
		}
		h := asof.Sub(earliest).Hours()
		if h < 0 {
			h = 0
		}
		wd := w * math.Exp(-p.Lambda*h)
		num += wd * sum / float64(k)
		den += wd
		events++
		count += k
	}
	if den < minEffWeight || len(items) == 0 {
		return Score{}, false
	}
	return Score{Ticker: items[0].Ticker, Model: model, Profile: p.Name, Score: num / den, EffWeight: den, Events: events, Items: count}, true
}

func shortModel(m string) string {
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return m
}

// PrintScores mencetak skor semua ticker yang punya berita dalam 7 hari, lengkap dengan kondisi teknikal terakhir.
func PrintScores(ctx context.Context, st *Store, models []string) error {
	asof := time.Now()
	items, err := st.RecentItems(ctx, promptVersion, asof.Add(-scoreLookback))
	if err != nil {
		return err
	}
	byT := map[string][]Item{}
	for _, it := range items {
		byT[it.Ticker] = append(byT[it.Ticker], it)
	}
	type row struct {
		tk     string
		key    float64
		line   string
		events int
	}
	var rows []row
	for tk, its := range byT {
		var parts []string
		key := 0.0
		for mi, m := range models {
			var seg []string
			for _, p := range decayProfiles {
				if s, ok := ScoreTicker(its, asof, m, p); ok {
					seg = append(seg, fmt.Sprintf("%s=%+.2f", p.Name, s.Score))
					if mi == 0 && p.Name == "h48" {
						key = math.Abs(s.Score)
					}
				}
			}
			if len(seg) > 0 {
				parts = append(parts, shortModel(m)+" "+strings.Join(seg, " "))
			}
		}
		tech := "(harga kurang)"
		if cs, err := st.Candles(ctx, tk, 260); err == nil {
			if t, err := ComputeTech(cs); err == nil {
				tech = fmt.Sprintf("%s close=%.0f ema20=%.0f ema50=%.0f rsi=%.1f vol/avg20=%.2f",
					t.Day.Format("02-01"), t.Close, t.EMA20, t.EMA50, t.RSI14, float64(t.Volume)/t.AvgVol20)
			}
		}
		nEv := len(ClusterEvents(its))
		rows = append(rows, row{tk, key, fmt.Sprintf("%-5s berita=%-2d peristiwa=%-2d | %s | %s", tk, len(its), nEv, strings.Join(parts, " | "), tech), nEv})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].key != rows[j].key {
			return rows[i].key > rows[j].key
		}
		return rows[i].tk < rows[j].tk
	})
	fmt.Printf("skor sentimen config=%s prompt=%s asof=%s WIB | jendela peristiwa=%s kemiripan>=%.2f\n",
		scoreConfigVersion, promptVersion, asof.In(wib).Format("2006-01-02 15:04"), eventWindow, eventSimilarity)
	for _, r := range rows {
		fmt.Println(r.line)
	}
	fmt.Printf("total: %d ticker, %d pasangan berita-ticker\n", len(rows), len(items))
	return nil
}
