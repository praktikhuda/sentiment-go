package main

import (
	"context"
	"fmt"
	"time"
)

// SignalRow = satu baris jurnal sinyal (per ticker, hari, model, versi konfigurasi).
type SignalRow struct {
	Ticker, Model, Action, Reason, Mode, Config, TechJSON string
	Day, TS                                               time.Time
	Score, ScoreH4, EffWeight, Price                      float64
	Events                                                int
}

// SaveSignal: false berarti baris yang sama sudah ada. Alasan hanya disimpan untuk sinyal yang tidak ditindaklanjuti.
func (s *Store) SaveSignal(ctx context.Context, r SignalRow) (bool, error) {
	reason := r.Reason
	if r.Action == "BUY" || r.Action == "SELL_EXIT" {
		reason = ""
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO signal(ticker,ts,score,action,tech,price,config_version,rejected_reason,day,model,mode,eff_weight,events,score_h4)
		VALUES($1,$2,$3,$4,$5::jsonb,NULLIF($6::float8,0),$7,NULLIF($8::text,''),$9::date,$10,$11,$12,$13,$14)
		ON CONFLICT DO NOTHING`,
		r.Ticker, r.TS, r.Score, r.Action, r.TechJSON, r.Price, r.Config, reason, r.Day, r.Model, r.Mode, r.EffWeight, r.Events, r.ScoreH4)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// FillOutcomes mengisi return hari bursa ke-1/3/5 (dan IHSG sebagai pembanding) begitu candle-nya tersedia.
func (s *Store) FillOutcomes(ctx context.Context) (int64, error) {
	var total int64
	for _, n := range []int{1, 3, 5} {
		q := fmt.Sprintf(`UPDATE signal s SET
			ret_%[1]dd = (SELECT p.close FROM price_daily p WHERE p.ticker=s.ticker AND p.day > s.day ORDER BY p.day OFFSET %[2]d LIMIT 1) / s.price - 1,
			ihsg_ret_%[1]dd = (SELECT p.close FROM price_daily p WHERE p.ticker='IHSG' AND p.day > s.day ORDER BY p.day OFFSET %[2]d LIMIT 1)
				/ (SELECT p0.close FROM price_daily p0 WHERE p0.ticker='IHSG' AND p0.day = s.day) - 1
			WHERE s.ret_%[1]dd IS NULL AND s.day IS NOT NULL AND s.price IS NOT NULL AND s.price > 0
			AND EXISTS (SELECT 1 FROM price_daily p WHERE p.ticker=s.ticker AND p.day > s.day ORDER BY p.day OFFSET %[2]d LIMIT 1)
			AND EXISTS (SELECT 1 FROM price_daily p WHERE p.ticker='IHSG' AND p.day > s.day ORDER BY p.day OFFSET %[2]d LIMIT 1)`, n, n-1)
		tag, err := s.pool.Exec(ctx, q)
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
	}
	return total, nil
}

func (s *Store) LatestDay(ctx context.Context, ticker string) (time.Time, error) {
	var d *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT max(day) FROM price_daily WHERE ticker=$1`, ticker).Scan(&d); err != nil {
		return time.Time{}, err
	}
	if d == nil {
		return time.Time{}, nil
	}
	return *d, nil
}

func (s *Store) SignalCount(ctx context.Context, day time.Time, cfg string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM signal WHERE day=$1::date AND config_version=$2`, day, cfg).Scan(&n)
	return n, err
}

// CandlesUntil: N candle terbaru dengan tanggal <= day, urut naik.
func (s *Store) CandlesUntil(ctx context.Context, ticker string, day time.Time, limit int) ([]Candle, error) {
	rows, err := s.pool.Query(ctx, `SELECT day,open,high,low,close,volume FROM
		(SELECT day,open,high,low,close,volume FROM price_daily WHERE ticker=$1 AND day <= $2::date ORDER BY day DESC LIMIT $3) x ORDER BY day`, ticker, day, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Candle
	for rows.Next() {
		var c Candle
		if err := rows.Scan(&c.Day, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
