package main

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Daftar berita yang tersimpan (hanya berita yang cocok dengan ticker pantauan) beserta penilaian LLM.
// Judul, lead, dan URL berasal dari RSS pihak luar: API hanya meneruskan teks, penyajian aman ada di web.

const (
	newsDefaultPer = 20
	newsMaxPer     = 50
	newsMaxPage    = 1000
	newsMaxQ       = 80
)

var sourceRe = regexp.MustCompile(`^[a-z0-9_]{0,40}$`)

type NewsAssess struct {
	Ticker     string   `json:"ticker"`
	Model      string   `json:"model"`
	Relevance  *float64 `json:"relevance"`
	Sentiment  *float64 `json:"sentiment"`
	Confidence *float64 `json:"confidence"`
	Catalyst   string   `json:"catalyst_type"`
	Horizon    string   `json:"time_horizon"`
	Reasoning  string   `json:"reasoning"`
}

type NewsItem struct {
	ID          int64        `json:"id"`
	Source      string       `json:"source"`
	Title       string       `json:"title"`
	Lead        string       `json:"lead"`
	URL         string       `json:"url"`
	PublishedAt *time.Time   `json:"published_at"`
	FetchedAt   time.Time    `json:"fetched_at"`
	Tickers     []string     `json:"tickers"`
	Assessments []NewsAssess `json:"assessments"`
}

type NewsListOut struct {
	Total   int        `json:"total"`
	Page    int        `json:"page"`
	Per     int        `json:"per"`
	Sources []string   `json:"sources"`
	Items   []NewsItem `json:"items"`
}

type NewsQuery struct {
	Page, Per      int
	Source, Ticker string
	Q              string
	From, To       *time.Time
}

// escapeLike menetralkan karakter khusus LIKE agar pencarian selalu literal.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ParseNewsQuery memvalidasi seluruh parameter sebelum menyentuh database.
func ParseNewsQuery(v map[string][]string) (NewsQuery, string) {
	get := func(k string) string {
		if x := v[k]; len(x) > 0 {
			return strings.TrimSpace(x[0])
		}
		return ""
	}
	q := NewsQuery{Page: 1, Per: newsDefaultPer}
	if s := get("page"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > newsMaxPage {
			return q, "page harus 1-1000"
		}
		q.Page = n
	}
	if s := get("per"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > newsMaxPer {
			return q, "per harus 1-50"
		}
		q.Per = n
	}
	q.Source = get("source")
	if !sourceRe.MatchString(q.Source) {
		return q, "source tidak valid"
	}
	q.Ticker = strings.ToUpper(get("ticker"))
	if q.Ticker != "" && !tickerRe.MatchString(q.Ticker) {
		return q, "ticker tidak valid"
	}
	q.Q = get("q")
	if utf8.RuneCountInString(q.Q) > newsMaxQ || !utf8.ValidString(q.Q) {
		return q, "q terlalu panjang"
	}
	for _, c := range q.Q {
		if c < 0x20 || c == 0x7f {
			return q, "q mengandung karakter kontrol"
		}
	}
	for _, p := range []struct {
		k string
		d **time.Time
	}{{"from", &q.From}, {"to", &q.To}} {
		if s := get(p.k); s != "" {
			t, err := time.Parse("2006-01-02", s)
			if err != nil {
				return q, p.k + " harus berformat YYYY-MM-DD"
			}
			*p.d = &t
		}
	}
	if q.From != nil && q.To != nil && q.To.Before(*q.From) {
		return q, "to tidak boleh sebelum from"
	}
	return q, ""
}

const newsWhere = `WHERE ($1::text = '' OR n.source = $1::text)
	AND ($2::text = '' OR EXISTS (SELECT 1 FROM news_ticker t WHERE t.news_id = n.id AND t.ticker = $2::text))
	AND ($3::text = '' OR n.title ILIKE '%' || $3::text || '%' ESCAPE '\')
	AND ($4::date IS NULL OR COALESCE(n.published_at, n.fetched_at) >= $4::date)
	AND ($5::date IS NULL OR COALESCE(n.published_at, n.fetched_at) < $5::date + 1)`

func (s *Store) APINews(ctx context.Context, q NewsQuery) (*NewsListOut, error) {
	out := &NewsListOut{Page: q.Page, Per: q.Per, Sources: []string{}, Items: []NewsItem{}}
	like := escapeLike(q.Q)

	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM news n `+newsWhere, q.Source, q.Ticker, like, q.From, q.To).Scan(&out.Total); err != nil {
		return nil, err
	}

	srows, err := s.pool.Query(ctx, `SELECT DISTINCT source FROM news ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var x string
		if err := srows.Scan(&x); err != nil {
			srows.Close()
			return nil, err
		}
		out.Sources = append(out.Sources, x)
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `SELECT n.id, n.source, n.title, n.lead, n.url, n.published_at, n.fetched_at FROM news n `+newsWhere+`
		ORDER BY COALESCE(n.published_at, n.fetched_at) DESC, n.id DESC LIMIT $6 OFFSET $7`,
		q.Source, q.Ticker, like, q.From, q.To, q.Per, (q.Page-1)*q.Per)
	if err != nil {
		return nil, err
	}
	idx := map[int64]int{}
	var ids []int64
	for rows.Next() {
		var it NewsItem
		if err := rows.Scan(&it.ID, &it.Source, &it.Title, &it.Lead, &it.URL, &it.PublishedAt, &it.FetchedAt); err != nil {
			rows.Close()
			return nil, err
		}
		it.Tickers, it.Assessments = []string{}, []NewsAssess{}
		idx[it.ID] = len(out.Items)
		ids = append(ids, it.ID)
		out.Items = append(out.Items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return out, nil
	}

	trows, err := s.pool.Query(ctx, `SELECT news_id, ticker FROM news_ticker WHERE news_id = ANY($1) ORDER BY ticker`, ids)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var id int64
		var t string
		if err := trows.Scan(&id, &t); err != nil {
			trows.Close()
			return nil, err
		}
		if i, ok := idx[id]; ok {
			out.Items[i].Tickers = append(out.Items[i].Tickers, t)
		}
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return nil, err
	}

	arows, err := s.pool.Query(ctx, `SELECT news_id, ticker, model, relevance, sentiment, confidence,
		COALESCE(catalyst_type,''), COALESCE(time_horizon,''), COALESCE(reasoning,'')
		FROM llm_output WHERE prompt_version = $1 AND news_id = ANY($2) ORDER BY news_id, ticker, model`, promptVersion, ids)
	if err != nil {
		return nil, err
	}
	defer arows.Close()
	for arows.Next() {
		var id int64
		var a NewsAssess
		if err := arows.Scan(&id, &a.Ticker, &a.Model, &a.Relevance, &a.Sentiment, &a.Confidence, &a.Catalyst, &a.Horizon, &a.Reasoning); err != nil {
			return nil, err
		}
		if i, ok := idx[id]; ok {
			out.Items[i].Assessments = append(out.Items[i].Assessments, a)
		}
	}
	return out, arows.Err()
}

func (s *API) news(w http.ResponseWriter, r *http.Request) {
	q, msg := ParseNewsQuery(r.URL.Query())
	if msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	out, err := s.st.APINews(ctx, q)
	if err != nil {
		s.serverErr(w, "news", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
