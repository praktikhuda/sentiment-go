package main

import (
	"context"
	"time"
)

// Struktur dan query baca-saja untuk API. Tidak ada INSERT/UPDATE/DELETE di berkas ini.

func ptrF(x float64) *float64 { return &x }

func dstr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.Format("2006-01-02")
	return &s
}

// ---------- ringkasan ----------

type SummaryOut struct {
	SignalDay      *string                   `json:"signal_day"`
	PriceDay       *string                   `json:"price_day"`
	PriceSymbols   int                       `json:"price_symbols"`
	News24h        int                       `json:"news_24h"`
	Tickers24h     int                       `json:"tickers_24h"`
	LLM24h         map[string]int            `json:"llm_24h"`
	SignalsByModel map[string]map[string]int `json:"signals_by_model"`
	Feedback14d    map[string]int            `json:"feedback_14d"`
	LastNewsFetch  *time.Time                `json:"last_news_fetch"`
	LastReportDay  *string                   `json:"last_report_day"`
	PromptVersion  string                    `json:"prompt_version"`
	Mode           string                    `json:"mode"`
}

func (s *Store) APISummary(ctx context.Context, mode string) (*SummaryOut, error) {
	o := &SummaryOut{LLM24h: map[string]int{}, SignalsByModel: map[string]map[string]int{}, Feedback14d: map[string]int{}, PromptVersion: promptVersion, Mode: mode}
	var sd, pd, rd *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT max(day) FROM signal), (SELECT max(day) FROM price_daily),
		(SELECT max(day) FROM report_log), (SELECT max(fetched_at) FROM news)`).Scan(&sd, &pd, &rd, &o.LastNewsFetch); err != nil {
		return nil, err
	}
	o.SignalDay, o.PriceDay, o.LastReportDay = dstr(sd), dstr(pd), dstr(rd)
	if pd != nil {
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM price_daily WHERE day=$1::date`, *pd).Scan(&o.PriceSymbols); err != nil {
			return nil, err
		}
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT n.id), count(DISTINCT t.ticker) FROM news n JOIN news_ticker t ON t.news_id=n.id
		WHERE COALESCE(n.published_at, n.fetched_at) > now() - interval '24 hours'`).Scan(&o.News24h, &o.Tickers24h); err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `SELECT model, count(*) FROM llm_output WHERE prompt_version=$1 AND created_at > now() - interval '24 hours' GROUP BY 1`, promptVersion)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var m string
		var n int
		if err := rows.Scan(&m, &n); err != nil {
			rows.Close()
			return nil, err
		}
		o.LLM24h[m] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if sd != nil {
		rows, err = s.pool.Query(ctx, `SELECT COALESCE(model,''), action, count(*) FROM signal WHERE day=$1::date GROUP BY 1,2`, *sd)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var m, a string
			var n int
			if err := rows.Scan(&m, &a, &n); err != nil {
				rows.Close()
				return nil, err
			}
			if o.SignalsByModel[m] == nil {
				o.SignalsByModel[m] = map[string]int{}
			}
			o.SignalsByModel[m][a] = n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	rows, err = s.pool.Query(ctx, `SELECT feedback, count(*) FROM signal WHERE feedback IS NOT NULL AND feedback_at > now() - interval '14 days' GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f string
		var n int
		if err := rows.Scan(&f, &n); err != nil {
			rows.Close()
			return nil, err
		}
		o.Feedback14d[f] = n
	}
	rows.Close()
	return o, rows.Err()
}

// ---------- sinyal ----------

type SignalOut struct {
	ID        int64    `json:"id"`
	Ticker    string   `json:"ticker"`
	Model     string   `json:"model"`
	Config    string   `json:"config"`
	Action    string   `json:"action"`
	Reason    string   `json:"reason"`
	Day       string   `json:"day"`
	Score     float64  `json:"score"`
	ScoreH4   float64  `json:"score_h4"`
	EffWeight float64  `json:"eff_weight"`
	Events    int      `json:"events"`
	Price     *float64 `json:"price"`
	Ret1D     *float64 `json:"ret_1d"`
	Ret3D     *float64 `json:"ret_3d"`
	Ret5D     *float64 `json:"ret_5d"`
	Feedback  string   `json:"feedback"`
}

const apiSigCols = `id, ticker, COALESCE(model,''), COALESCE(config_version,''), action, COALESCE(rejected_reason,''), day,
	COALESCE(score,0), COALESCE(score_h4,0), COALESCE(eff_weight,0), COALESCE(events,0), price, ret_1d, ret_3d, ret_5d, COALESCE(feedback,'')`

type rowScanner interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close()
}

func scanSignalOut(rows rowScanner) ([]SignalOut, error) {
	defer rows.Close()
	out := make([]SignalOut, 0)
	for rows.Next() {
		var v SignalOut
		var d time.Time
		if err := rows.Scan(&v.ID, &v.Ticker, &v.Model, &v.Config, &v.Action, &v.Reason, &d,
			&v.Score, &v.ScoreH4, &v.EffWeight, &v.Events, &v.Price, &v.Ret1D, &v.Ret3D, &v.Ret5D, &v.Feedback); err != nil {
			return nil, err
		}
		v.Day = d.Format("2006-01-02")
		out = append(out, v)
	}
	return out, rows.Err()
}

// APISignals: sinyal pada satu hari (default hari sinyal terakhir), filter opsional model dan aksi.
func (s *Store) APISignals(ctx context.Context, day *time.Time, model, action string) ([]SignalOut, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+apiSigCols+` FROM signal
		WHERE day IS NOT NULL AND day = COALESCE($1::date, (SELECT max(day) FROM signal))
		AND ($2::text = '' OR model = $2::text) AND ($3::text = '' OR action = $3::text)
		ORDER BY ticker, model, id DESC LIMIT 500`, day, model, action)
	if err != nil {
		return nil, err
	}
	return scanSignalOut(rows)
}

// ---------- evaluasi ----------

type EvalHorizonOut struct {
	Hari        int      `json:"hari"`
	N           int      `json:"n"`
	Mean        *float64 `json:"mean"`
	Median      *float64 `json:"median"`
	ExcessMean  *float64 `json:"excess_ihsg_mean"`
	HitRate     *float64 `json:"hit_rate"`
	BeatIHSG    *float64 `json:"beat_ihsg_rate"`
	SampelKecil bool     `json:"sampel_kecil"`
}

type EvalGroupOut struct {
	Model    string           `json:"model"`
	Config   string           `json:"config"`
	Action   string           `json:"action"`
	Role     string           `json:"role"` // "tindakan" atau "pembanding"
	N        int              `json:"n"`
	Horizons []EvalHorizonOut `json:"horizons"`
	Feedback map[string]int   `json:"feedback"`
}

type EvalOut struct {
	Since  string         `json:"since"`
	Days   int            `json:"days"`
	Total  int            `json:"total"`
	Groups []EvalGroupOut `json:"groups"`
}

// BuildEvalGroups memakai Aggregate yang sama dengan FormatEval (--eval), jadi angkanya identik.
func BuildEvalGroups(rows []EvalRow) []EvalGroupOut {
	agg := Aggregate(rows)
	out := make([]EvalGroupOut, 0, len(agg))
	hor := [3]int{1, 3, 5}
	for _, k := range sortedEvalKeys(agg) {
		a := agg[k]
		act := dirOf(k.Action) != 0
		g := EvalGroupOut{Model: k.Model, Config: k.Config, Action: k.Action, Role: "pembanding", N: a.N, Feedback: a.Feedback, Horizons: make([]EvalHorizonOut, 0, 3)}
		if act {
			g.Role = "tindakan"
		}
		for i := 0; i < 3; i++ {
			h := EvalHorizonOut{Hari: hor[i], N: a.Ns[i], SampelKecil: a.Ns[i] < 30}
			if a.Ns[i] > 0 {
				n := float64(a.Ns[i])
				h.Mean, h.Median, h.ExcessMean = ptrF(a.Sum[i]/n), ptrF(median(a.Rets[i])), ptrF(a.Excess[i]/n)
				if act {
					h.HitRate, h.BeatIHSG = ptrF(float64(a.Hits[i])/n), ptrF(float64(a.BeatIHSG[i])/n)
				}
			}
			g.Horizons = append(g.Horizons, h)
		}
		out = append(out, g)
	}
	return out
}

// ---------- detail ticker ----------

type CandleOut struct {
	Day    string  `json:"day"`
	Open   float64 `json:"open"`
	High   float64 `json:"high"`
	Low    float64 `json:"low"`
	Close  float64 `json:"close"`
	Volume int64   `json:"volume"`
}

type AssessOut struct {
	Model      string   `json:"model"`
	Relevance  *float64 `json:"relevance"`
	Sentiment  *float64 `json:"sentiment"`
	Confidence *float64 `json:"confidence"`
	Catalyst   string   `json:"catalyst_type"`
	Reasoning  string   `json:"reasoning"`
}

type NewsOut struct {
	ID          int64       `json:"id"`
	Source      string      `json:"source"`
	Title       string      `json:"title"`
	URL         string      `json:"url"`
	PublishedAt *time.Time  `json:"published_at"`
	Assessments []AssessOut `json:"assessments"`
}

type TickerOut struct {
	Ticker  string      `json:"ticker"`
	Signals []SignalOut `json:"signals"`
	Candles []CandleOut `json:"candles"`
	News    []NewsOut   `json:"news"`
}

func (s *Store) APITicker(ctx context.Context, t string) (*TickerOut, error) {
	o := &TickerOut{Ticker: t, Candles: []CandleOut{}, News: []NewsOut{}}
	rows, err := s.pool.Query(ctx, `SELECT `+apiSigCols+` FROM signal WHERE ticker=$1 AND day IS NOT NULL ORDER BY day DESC, model, id DESC LIMIT 60`, t)
	if err != nil {
		return nil, err
	}
	if o.Signals, err = scanSignalOut(rows); err != nil {
		return nil, err
	}

	crow, err := s.pool.Query(ctx, `SELECT day,open,high,low,close,volume FROM
		(SELECT day,open,high,low,close,volume FROM price_daily WHERE ticker=$1 ORDER BY day DESC LIMIT 90) x ORDER BY day`, t)
	if err != nil {
		return nil, err
	}
	for crow.Next() {
		var c CandleOut
		var d time.Time
		if err := crow.Scan(&d, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume); err != nil {
			crow.Close()
			return nil, err
		}
		c.Day = d.Format("2006-01-02")
		o.Candles = append(o.Candles, c)
	}
	crow.Close()
	if err := crow.Err(); err != nil {
		return nil, err
	}

	nrow, err := s.pool.Query(ctx, `SELECT n.id, n.source, n.title, n.url, n.published_at FROM news n
		JOIN news_ticker t ON t.news_id=n.id WHERE t.ticker=$1 ORDER BY COALESCE(n.published_at, n.fetched_at) DESC LIMIT 20`, t)
	if err != nil {
		return nil, err
	}
	idx := map[int64]int{}
	var ids []int64
	for nrow.Next() {
		var n NewsOut
		if err := nrow.Scan(&n.ID, &n.Source, &n.Title, &n.URL, &n.PublishedAt); err != nil {
			nrow.Close()
			return nil, err
		}
		n.Assessments = []AssessOut{}
		idx[n.ID] = len(o.News)
		ids = append(ids, n.ID)
		o.News = append(o.News, n)
	}
	nrow.Close()
	if err := nrow.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return o, nil
	}
	arow, err := s.pool.Query(ctx, `SELECT news_id, model, relevance, sentiment, confidence, COALESCE(catalyst_type,''), COALESCE(reasoning,'')
		FROM llm_output WHERE ticker=$1 AND prompt_version=$2 AND news_id = ANY($3) ORDER BY news_id, model`, t, promptVersion, ids)
	if err != nil {
		return nil, err
	}
	defer arow.Close()
	for arow.Next() {
		var id int64
		var a AssessOut
		if err := arow.Scan(&id, &a.Model, &a.Relevance, &a.Sentiment, &a.Confidence, &a.Catalyst, &a.Reasoning); err != nil {
			return nil, err
		}
		if i, ok := idx[id]; ok {
			o.News[i].Assessments = append(o.News[i].Assessments, a)
		}
	}
	return o, arow.Err()
}
