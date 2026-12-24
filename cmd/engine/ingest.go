package main

import (
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed tickers.json
var tickersJSON []byte

// Feed = satu sumber RSS beserta bobot kredibilitas w_i.
type Feed struct {
	Name    string
	URL     string
	Weight  float64
	Timeout time.Duration // 0 = defaultFeedTimeout
}

const defaultFeedTimeout = 25 * time.Second

var feeds = []Feed{
	{"cnbc_market", "https://www.cnbcindonesia.com/market/rss", 0.7, 0},
	{"cnbc_all", "https://www.cnbcindonesia.com/rss", 0.7, 0},
	{"kontan_investasi", "https://investasi.kontan.co.id/rss", 0.7, 0},
	{"idxchannel", "https://www.idxchannel.com/rss", 0.7, 0},
	{"detik_finance", "https://finance.detik.com/moneter/rss", 0.7, 40 * time.Second},
	{"cnn_ekonomi", "https://www.cnnindonesia.com/ekonomi/rss", 0.7, 0},
	{"antara_ekonomi", "https://www.antaranews.com/rss/ekonomi-bisnis.xml", 0.4, 0},
}

type rssDoc struct {
	Items []struct {
		Title   string `xml:"title"`
		Link    string `xml:"link"`
		Desc    string `xml:"description"`
		PubDate string `xml:"pubDate"`
	} `xml:"channel>item"`
}

type Article struct {
	Source, URL, Title, Lead, Hash string
	Published                      *time.Time
	Tickers                        []string
}

var (
	reTag     = regexp.MustCompile(`<[^>]+>`)
	reSpace   = regexp.MustCompile(`\s+`)
	reCtrl    = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f]`)
	reBadAmp  = regexp.MustCompile(`&([^a-zA-Z#]|[a-zA-Z]+[^a-zA-Z;]|#[^0-9x])`)
	reNonWord = regexp.MustCompile(`\W+`)
	dateFmts  = []string{time.RFC1123Z, time.RFC1123, "Mon, 02 Jan 2006 15:04:05 -0700", "2006-01-02T15:04:05Z07:00"}
)

func clean(s string) string {
	return strings.TrimSpace(reSpace.ReplaceAllString(reTag.ReplaceAllString(html.UnescapeString(s), " "), " "))
}

func sanitize(b []byte) []byte {
	s := reCtrl.ReplaceAllString(string(b), "")
	return []byte(reBadAmp.ReplaceAllString(s, "&amp;$1"))
}

func isAlnum(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// hasWord: kata utuh (tidak diapit huruf/angka).
func hasWord(text, word string) bool {
	for i := 0; i < len(text); {
		j := strings.Index(text[i:], word)
		if j < 0 {
			return false
		}
		s, e := i+j, i+j+len(word)
		if (s == 0 || !isAlnum(text[s-1])) && (e >= len(text) || !isAlnum(text[e])) {
			return true
		}
		i = s + 1
	}
	return false
}

// Matcher: kode ticker cocok hanya jika huruf kapital; nama perusahaan case-insensitive.
type Matcher map[string][]string

func (m Matcher) Match(text string) []string {
	low := strings.ToLower(text)
	var out []string
	for tk, al := range m {
		hit := hasWord(text, tk)
		for _, a := range al[1:] {
			if hit {
				break
			}
			hit = hasWord(low, a)
		}
		if hit {
			out = append(out, tk)
		}
	}
	return out
}

func loadMatcher() (Matcher, error) {
	m := Matcher{}
	return m, json.Unmarshal(tickersJSON, &m)
}

func fetchFeed(ctx context.Context, cl *http.Client, f Feed, m Matcher) ([]Article, int, error) {
	to := f.Timeout
	if to == 0 {
		to = defaultFeedTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := cl.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, 0, fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, 0, err
	}
	var doc rssDoc
	d := xml.NewDecoder(strings.NewReader(string(sanitize(body))))
	d.Strict, d.Entity = false, xml.HTMLEntity
	if err := d.Decode(&doc); err != nil {
		return nil, 0, fmt.Errorf("parse: %w", err)
	}
	var out []Article
	for _, it := range doc.Items {
		title, lead := clean(it.Title), clean(it.Desc)
		if r := []rune(lead); len(r) > 800 {
			lead = string(r[:800])
		}
		tks := m.Match(title + " " + lead)
		if len(tks) == 0 || strings.TrimSpace(it.Link) == "" {
			continue // filter: hanya berita yang menyebut emiten target
		}
		a := Article{Source: f.Name, URL: strings.TrimSpace(it.Link), Title: title, Lead: lead, Tickers: tks}
		sum := sha1.Sum([]byte(reNonWord.ReplaceAllString(strings.ToLower(title), "")))
		a.Hash = hex.EncodeToString(sum[:])
		for _, layout := range dateFmts {
			if t, err := time.Parse(layout, strings.TrimSpace(it.PubDate)); err == nil {
				u := t.UTC()
				a.Published = &u
				break
			}
		}
		out = append(out, a)
	}
	return out, len(doc.Items), nil
}

// IngestOnce menarik semua feed paralel lalu menyimpan ke Postgres (idempoten).
func IngestOnce(ctx context.Context, st *Store, m Matcher) {
	cl := &http.Client{} // batas waktu per feed lewat Feed.Timeout (context)
	type res struct {
		f    Feed
		arts []Article
		seen int
		err  error
	}
	ch := make(chan res, len(feeds))
	var wg sync.WaitGroup
	for _, f := range feeds {
		wg.Add(1)
		go func(f Feed) {
			defer wg.Done()
			var (
				a   []Article
				n   int
				err error
			)
			for try := 1; try <= 2; try++ { // koneksi kadang macet: coba ulang sekali
				if a, n, err = fetchFeed(ctx, cl, f, m); err == nil || ctx.Err() != nil {
					break
				}
				log.Printf("[retry] %s (percobaan %d): %v", f.Name, try, err)
				time.Sleep(2 * time.Second)
			}
			ch <- res{f, a, n, err}
		}(f)
	}
	wg.Wait()
	close(ch)
	seen, added, pairs := 0, 0, 0
	for r := range ch {
		if r.err != nil {
			log.Printf("[warn] %s: %v", r.f.Name, r.err)
			continue
		}
		seen += r.seen
		for _, a := range r.arts {
			ok, err := st.SaveArticle(ctx, a)
			if err != nil {
				log.Printf("[warn] simpan %s: %v", a.URL, err)
				continue
			}
			if ok {
				added++
				pairs += len(a.Tickers)
			}
		}
	}
	log.Printf("ingest: seen=%d new=%d pairs=%d", seen, added, pairs)
}
