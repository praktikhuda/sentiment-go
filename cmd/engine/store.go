package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schemaSQL string

type Store struct{ pool *pgxpool.Pool }

func NewStore(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = 4 // hemat RAM di STB
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := p.Ping(ctx); err != nil {
		return nil, err
	}
	return &Store{p}, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Migrate(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, schemaSQL)
	return err
}

// SaveArticle menyimpan berita + ticker dalam satu transaksi. false = duplikat (url atau hash judul).
func (s *Store) SaveArticle(ctx context.Context, a Article) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO news(url,content_hash,source,title,lead,published_at)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING RETURNING id`,
		a.URL, a.Hash, a.Source, a.Title, a.Lead, a.Published).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, t := range a.Tickers {
		if _, err := tx.Exec(ctx, `INSERT INTO news_ticker(news_id,ticker) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, t); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

// Pending = pasangan berita-ticker yang belum dinilai oleh model + versi prompt tertentu.
type Pending struct {
	NewsID              int64
	Ticker, Title, Lead string
}

func (s *Store) Pending(ctx context.Context, model, promptVer string, limit int) ([]Pending, error) {
	rows, err := s.pool.Query(ctx, `SELECT n.id, t.ticker, n.title, n.lead
		FROM news n JOIN news_ticker t ON t.news_id = n.id
		WHERE NOT EXISTS (SELECT 1 FROM llm_output o
			WHERE o.news_id = n.id AND o.ticker = t.ticker AND o.model = $1 AND o.prompt_version = $2)
		ORDER BY n.published_at DESC NULLS LAST, n.id DESC LIMIT $3`, model, promptVer, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Pending
	for rows.Next() {
		var p Pending
		if err := rows.Scan(&p.NewsID, &p.Ticker, &p.Title, &p.Lead); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SaveLLM menyimpan output mentah. v == nil berarti output tidak valid: ditandai INVALID_OUTPUT.
func (s *Store) SaveLLM(ctx context.Context, p Pending, model, promptVer, raw string, v *Verdict) error {
	if v == nil {
		_, err := s.pool.Exec(ctx, `INSERT INTO llm_output(news_id,ticker,model,prompt_version,raw,catalyst_type)
			VALUES($1,$2,$3,$4,$5,'INVALID_OUTPUT') ON CONFLICT DO NOTHING`, p.NewsID, p.Ticker, model, promptVer, raw)
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO llm_output(news_id,ticker,model,prompt_version,raw,relevance,sentiment,confidence,catalyst_type,time_horizon,reasoning)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT DO NOTHING`,
		p.NewsID, p.Ticker, model, promptVer, raw, v.Relevance, v.Sentiment, v.Confidence, v.Catalyst, v.Horizon, v.Reasoning)
	return err
}

// Rematch mencocokkan ulang semua berita tersimpan dengan daftar ticker saat ini (idempoten).
func (s *Store) Rematch(ctx context.Context, m Matcher) (int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, title, lead FROM news`)
	if err != nil {
		return 0, err
	}
	type item struct {
		id          int64
		title, lead string
	}
	var all []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.title, &it.lead); err != nil {
			rows.Close()
			return 0, err
		}
		all = append(all, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var added int64
	for _, it := range all {
		for _, tk := range m.Match(it.title + " " + it.lead) {
			tag, err := s.pool.Exec(ctx, `INSERT INTO news_ticker(news_id,ticker) VALUES($1,$2) ON CONFLICT DO NOTHING`, it.id, tk)
			if err != nil {
				return added, err
			}
			added += tag.RowsAffected()
		}
	}
	return added, nil
}

// RecentItems mengambil pasangan berita-ticker sejak `since` beserta penilaian LLM yang valid untuk versi prompt tertentu.
func (s *Store) RecentItems(ctx context.Context, promptVer string, since time.Time) ([]Item, error) {
	rows, err := s.pool.Query(ctx, `SELECT n.id, o.ticker, n.source, n.title, COALESCE(n.published_at, n.fetched_at),
			o.model, o.relevance, o.sentiment, o.confidence
		FROM llm_output o JOIN news n ON n.id = o.news_id
		WHERE o.prompt_version = $1 AND o.catalyst_type <> 'INVALID_OUTPUT' AND o.sentiment IS NOT NULL
		  AND COALESCE(n.published_at, n.fetched_at) >= $2
		ORDER BY n.id, o.ticker`, promptVer, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := map[string]int{}
	var out []Item
	for rows.Next() {
		var (
			id                  int64
			tk, src, title, mdl string
			at                  time.Time
			rel, sent, conf     float64
		)
		if err := rows.Scan(&id, &tk, &src, &title, &at, &mdl, &rel, &sent, &conf); err != nil {
			return nil, err
		}
		k := fmt.Sprintf("%d|%s", id, tk)
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, Item{NewsID: id, Ticker: tk, Source: src, Title: title, At: at, Out: map[string]Out{}})
		}
		out[i].Out[mdl] = Out{Relevance: rel, Sentiment: sent, Confidence: conf}
	}
	return out, rows.Err()
}
