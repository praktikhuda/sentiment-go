package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	llmTimeout     = 60 * time.Second
	llmConcurrency = 2
)

func getenv(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(getenv(k, "")); err == nil && n > 0 {
		return n
	}
	return def
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// analyzeOne: panggil model, validasi, simpan. Error jaringan tidak disimpan (dicoba lagi di putaran berikut).
// Keluaran yang bukan JSON valid disimpan sebagai INVALID_OUTPUT supaya tidak diulang tanpa batas.
func analyzeOne(ctx context.Context, st *Store, c *LLMClient, model string, p Pending, ok, bad, fail *atomic.Int32, tin, tout *atomic.Int64) {
	user := fmt.Sprintf("Ticker: %s\nTitle: %s\nLead: %s", p.Ticker, p.Title, p.Lead)
	var (
		text   string
		pt, ct int
		err    error
	)
	for try := 1; try <= 2; try++ {
		cctx, cancel := context.WithTimeout(ctx, llmTimeout)
		text, pt, ct, err = c.Complete(cctx, model, user)
		cancel()
		if err == nil || ctx.Err() != nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		log.Printf("[warn] llm %s %s: %v", model, p.Ticker, err)
		fail.Add(1)
		return
	}
	tin.Add(int64(pt))
	tout.Add(int64(ct))
	v, perr := parseVerdict(text)
	if perr != nil {
		log.Printf("[warn] llm %s %s: output tidak valid: %v", model, p.Ticker, perr)
		bad.Add(1)
		v = nil
	}
	if err := st.SaveLLM(ctx, p, model, promptVersion, text, v); err != nil {
		log.Printf("[warn] simpan llm_output: %v", err)
		fail.Add(1)
		return
	}
	if v != nil {
		ok.Add(1)
	}
}

// AnalyzeOnce menilai pasangan berita-ticker yang belum punya hasil untuk tiap model (maks `max` per model).
func AnalyzeOnce(ctx context.Context, st *Store, c *LLMClient, models []string, max int) {
	for _, model := range models {
		if ctx.Err() != nil {
			return
		}
		items, err := st.Pending(ctx, model, promptVersion, max)
		if err != nil {
			log.Printf("[warn] pending %s: %v", model, err)
			continue
		}
		if len(items) == 0 {
			continue
		}
		var ok, bad, fail atomic.Int32
		var tin, tout atomic.Int64
		sem := make(chan struct{}, llmConcurrency)
		var wg sync.WaitGroup
		t0 := time.Now()
		for _, p := range items {
			wg.Add(1)
			sem <- struct{}{}
			go func(p Pending) {
				defer func() { <-sem; wg.Done() }()
				analyzeOne(ctx, st, c, model, p, &ok, &bad, &fail, &tin, &tout)
			}(p)
		}
		wg.Wait()
		log.Printf("llm[%s]: diproses=%d ok=%d invalid=%d error=%d token=%d/%d durasi=%s",
			model, len(items), ok.Load(), bad.Load(), fail.Load(), tin.Load(), tout.Load(), time.Since(t0).Round(time.Second))
	}
}
