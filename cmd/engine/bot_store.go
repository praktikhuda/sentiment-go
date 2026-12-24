package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const sigCols = `id, ticker, model, action, COALESCE(rejected_reason,''), COALESCE(score,0), COALESCE(score_h4,0),
	COALESCE(eff_weight,0), COALESCE(events,0), COALESCE(tech::text,'{}'), day`

func scanSigs(rows pgx.Rows) ([]SigView, error) {
	defer rows.Close()
	var out []SigView
	for rows.Next() {
		var v SigView
		var tech string
		if err := rows.Scan(&v.ID, &v.Ticker, &v.Model, &v.Action, &v.Reason, &v.Score, &v.ScoreH4, &v.EffWeight, &v.Events, &tech, &v.Day); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(tech), &v.Tech)
		out = append(out, v)
	}
	return out, rows.Err()
}

// LatestSignals: sinyal terbaru (per ticker dan model) pada hari sinyal terakhir.
func (s *Store) LatestSignals(ctx context.Context) (time.Time, []SigView, error) {
	var d *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT max(day) FROM signal`).Scan(&d); err != nil {
		return time.Time{}, nil, err
	}
	if d == nil {
		return time.Time{}, nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (ticker, model) `+sigCols+` FROM signal WHERE day=$1::date ORDER BY ticker, model, id DESC`, *d)
	if err != nil {
		return time.Time{}, nil, err
	}
	v, err := scanSigs(rows)
	return *d, v, err
}

// SignalsByTicker: sinyal terbaru per model untuk satu ticker.
func (s *Store) SignalsByTicker(ctx context.Context, ticker string) ([]SigView, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT ON (model) `+sigCols+` FROM signal WHERE ticker=$1 AND day IS NOT NULL ORDER BY model, day DESC, id DESC`, ticker)
	if err != nil {
		return nil, err
	}
	return scanSigs(rows)
}

func (s *Store) SetFeedback(ctx context.Context, id int64, label string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE signal SET feedback=$2, feedback_at=now() WHERE id=$1`, id, label)
	return tag.RowsAffected(), err
}

func (s *Store) ReportSent(ctx context.Context, day time.Time) (bool, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM report_log WHERE day=$1::date`, day).Scan(&n)
	return n > 0, err
}

func (s *Store) MarkReportSent(ctx context.Context, day time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO report_log(day) VALUES($1::date) ON CONFLICT DO NOTHING`, day)
	return err
}

// Rekap = ringkasan data dan label feedback untuk perintah /rekap.
func (s *Store) Rekap(ctx context.Context) (string, error) {
	var b strings.Builder
	var nNews, nTick int
	if err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT n.id), count(DISTINCT t.ticker) FROM news n JOIN news_ticker t ON t.news_id=n.id
		WHERE COALESCE(n.published_at, n.fetched_at) > now() - interval '24 hours'`).Scan(&nNews, &nTick); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "📈 Rekap\nBerita 24 jam: %d (%d ticker)\n", nNews, nTick)

	rows, err := s.pool.Query(ctx, `SELECT model, count(*) FROM llm_output WHERE prompt_version=$1 AND created_at > now() - interval '24 hours' GROUP BY 1 ORDER BY 1`, promptVersion)
	if err != nil {
		return "", err
	}
	var parts []string
	for rows.Next() {
		var m string
		var n int
		if err := rows.Scan(&m, &n); err != nil {
			rows.Close()
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%s %d", shortModel(m), n))
	}
	rows.Close()
	fmt.Fprintf(&b, "Penilaian LLM 24 jam (prompt %s): %s\n", promptVersion, orDash(parts))

	var pd time.Time
	var pn int
	if err := s.pool.QueryRow(ctx, `SELECT day, count(*) FROM price_daily GROUP BY day ORDER BY day DESC LIMIT 1`).Scan(&pd, &pn); err == nil {
		fmt.Fprintf(&b, "Harga terakhir: %s (%d simbol)\n", idDate(pd), pn)
	}

	rows, err = s.pool.Query(ctx, `SELECT model, action, count(*) FROM signal WHERE day=(SELECT max(day) FROM signal) GROUP BY 1,2 ORDER BY 1,2`)
	if err != nil {
		return "", err
	}
	byModel := map[string][]string{}
	var order []string
	for rows.Next() {
		var m, a string
		var n int
		if err := rows.Scan(&m, &a, &n); err != nil {
			rows.Close()
			return "", err
		}
		if _, ok := byModel[m]; !ok {
			order = append(order, m)
		}
		byModel[m] = append(byModel[m], fmt.Sprintf("%s %d", a, n))
	}
	rows.Close()
	for _, m := range order {
		fmt.Fprintf(&b, "Sinyal terakhir %s: %s\n", shortModel(m), strings.Join(byModel[m], ", "))
	}

	rows, err = s.pool.Query(ctx, `SELECT feedback, count(*) FROM signal WHERE feedback IS NOT NULL AND feedback_at > now() - interval '14 days' GROUP BY 1 ORDER BY 1`)
	if err != nil {
		return "", err
	}
	parts = nil
	for rows.Next() {
		var f string
		var n int
		if err := rows.Scan(&f, &n); err != nil {
			rows.Close()
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%s %d", f, n))
	}
	rows.Close()
	fmt.Fprintf(&b, "Label feedback 14 hari: %s", orDash(parts))
	return b.String(), nil
}

func orDash(p []string) string {
	if len(p) == 0 {
		return "belum ada"
	}
	return strings.Join(p, ", ")
}
