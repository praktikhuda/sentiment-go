package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // zona Asia/Jakarta tetap tersedia walau image tanpa tzdata

	"github.com/jackc/pgx/v5"
)

const (
	priceRange   = "1y"
	minCandlesOK = 150 // di bawah ini dianggap data tidak lengkap
	closeHour    = 16  // candle hari ini dianggap final setelah 16:30 WIB
	closeMin     = 30
	indexTicker  = "IHSG"
	indexSymbol  = "^JKSE"
)

var wib = func() *time.Location {
	if l, err := time.LoadLocation("Asia/Jakarta"); err == nil {
		return l
	}
	return time.FixedZone("WIB", 7*3600)
}()

// Candle = satu hari bursa. Day berjam 00:00 UTC dan merepresentasikan tanggal WIB.
type Candle struct {
	Day                    time.Time
	Open, High, Low, Close float64
	Volume                 int64
}

type chartResp struct {
	Chart struct {
		Result []struct {
			Timestamp  []int64 `json:"timestamp"`
			Indicators struct {
				Quote []struct {
					Open   []*float64 `json:"open"`
					High   []*float64 `json:"high"`
					Low    []*float64 `json:"low"`
					Close  []*float64 `json:"close"`
					Volume []*int64   `json:"volume"`
				} `json:"quote"`
			} `json:"indicators"`
		} `json:"result"`
		Error *struct {
			Code        string `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
	} `json:"chart"`
}

// parseChart mengubah respons Yahoo menjadi candle terurut. Baris dengan nilai kosong dilewati.
// Candle hari ini sebelum bursa final (16:30 WIB) dilewati karena masih berjalan.
func parseChart(raw []byte, now time.Time) ([]Candle, error) {
	var r chartResp
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	if e := r.Chart.Error; e != nil {
		return nil, fmt.Errorf("%s: %s", e.Code, e.Description)
	}
	if len(r.Chart.Result) == 0 || len(r.Chart.Result[0].Indicators.Quote) == 0 {
		return nil, errors.New("respons kosong")
	}
	res := r.Chart.Result[0]
	q := res.Indicators.Quote[0]
	n := len(res.Timestamp)
	if len(q.Open) != n || len(q.High) != n || len(q.Low) != n || len(q.Close) != n || len(q.Volume) != n {
		return nil, errors.New("panjang array tidak sama")
	}
	nw := now.In(wib)
	today := time.Date(nw.Year(), nw.Month(), nw.Day(), 0, 0, 0, 0, time.UTC)
	final := nw.Hour() > closeHour || (nw.Hour() == closeHour && nw.Minute() >= closeMin)
	byDay := map[time.Time]Candle{}
	for i, ts := range res.Timestamp {
		if q.Open[i] == nil || q.High[i] == nil || q.Low[i] == nil || q.Close[i] == nil {
			continue
		}
		o, h, l, c := *q.Open[i], *q.High[i], *q.Low[i], *q.Close[i]
		if o <= 0 || h <= 0 || l <= 0 || c <= 0 || h < l {
			continue
		}
		t := time.Unix(ts, 0).In(wib)
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
		if day.Equal(today) && !final {
			continue
		}
		var v int64
		if q.Volume[i] != nil {
			v = *q.Volume[i]
		}
		byDay[day] = Candle{Day: day, Open: o, High: h, Low: l, Close: c, Volume: v}
	}
	out := make([]Candle, 0, len(byDay))
	for _, c := range byDay {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day.Before(out[j].Day) })
	return out, nil
}

func fetchCandles(ctx context.Context, cl *http.Client, symbol string, now time.Time) ([]Candle, error) {
	u := fmt.Sprintf("https://query1.finance.yahoo.com/v8/finance/chart/%s?range=%s&interval=1d", url.PathEscape(symbol), priceRange)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseChart(body, now)
}

// lastCloseCut = batas terakhir (hari bursa terakhir pukul 16:30 WIB) yang harus sudah terlewati oleh pengambilan data.
func lastCloseCut(nw time.Time) time.Time {
	nw = nw.In(wib)
	d := time.Date(nw.Year(), nw.Month(), nw.Day(), closeHour, closeMin, 0, 0, wib)
	if nw.Before(d) || nw.Weekday() == time.Saturday || nw.Weekday() == time.Sunday {
		d = d.AddDate(0, 0, -1)
	}
	for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// priceFetchDue: true bila pengambilan terlama untuk satu ticker terjadi sebelum penutupan bursa terakhir.
func priceFetchDue(oldestFetch, now time.Time) bool {
	return oldestFetch.Before(lastCloseCut(now))
}

// FetchPrices mengambil 1 tahun candle harian untuk semua ticker + IHSG, lalu upsert (idempoten).
func FetchPrices(ctx context.Context, st *Store, m Matcher) {
	syms := map[string]string{indexTicker: indexSymbol}
	for tk := range m {
		syms[tk] = tk + ".JK"
	}
	keys := make([]string, 0, len(syms))
	for k := range syms {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	cl := &http.Client{Timeout: 30 * time.Second}
	jobs := make(chan string)
	var (
		mu                 sync.Mutex
		okN, saved         int
		failed, incomplete []string
		wg                 sync.WaitGroup
	)
	for w := 0; w < 3; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tk := range jobs {
				var (
					cs  []Candle
					err error
				)
				for try := 1; try <= 2; try++ {
					cs, err = fetchCandles(ctx, cl, syms[tk], time.Now())
					if err == nil || ctx.Err() != nil {
						break
					}
					time.Sleep(2 * time.Second)
				}
				if err == nil {
					err = st.UpsertCandles(ctx, tk, cs)
				}
				mu.Lock()
				if err != nil {
					msg := err.Error()
					if len(msg) > 80 {
						msg = msg[:80]
					}
					failed = append(failed, tk+" ("+msg+")")
				} else {
					okN++
					saved += len(cs)
					if len(cs) < minCandlesOK {
						incomplete = append(incomplete, fmt.Sprintf("%s=%d", tk, len(cs)))
					}
				}
				mu.Unlock()
				time.Sleep(250 * time.Millisecond)
			}
		}()
	}
	for _, k := range keys {
		select {
		case jobs <- k:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()
	log.Printf("harga: ok=%d/%d candle=%d", okN, len(keys), saved)
	sort.Strings(failed)
	sort.Strings(incomplete)
	if len(failed) > 0 {
		log.Printf("[warn] harga gagal: %s", strings.Join(failed, "; "))
	}
	if len(incomplete) > 0 {
		log.Printf("[warn] data harga tidak lengkap (<%d candle): %s", minCandlesOK, strings.Join(incomplete, ", "))
	}
}

var lastPriceAttempt time.Time

// MaybeFetchPrices dipanggil tiap putaran; mengambil harga bila belum ada atau sudah lewat penutupan bursa terakhir.
// Percobaan dibatasi satu kali per 30 menit supaya kegagalan tidak membombardir Yahoo.
func MaybeFetchPrices(ctx context.Context, st *Store, m Matcher) {
	now := time.Now()
	if now.Sub(lastPriceAttempt) < 30*time.Minute {
		return
	}
	n, oldest, err := st.PriceStatus(ctx)
	if err != nil {
		log.Printf("[warn] status harga: %v", err)
		return
	}
	if n > 0 && !priceFetchDue(oldest, now) {
		return
	}
	lastPriceAttempt = now
	FetchPrices(ctx, st, m)
}

func (s *Store) UpsertCandles(ctx context.Context, ticker string, cs []Candle) error {
	if len(cs) == 0 {
		return errors.New("tidak ada candle")
	}
	b := &pgx.Batch{}
	for _, c := range cs {
		b.Queue(`INSERT INTO price_daily(ticker,day,open,high,low,close,volume) VALUES($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (ticker,day) DO UPDATE SET open=EXCLUDED.open, high=EXCLUDED.high, low=EXCLUDED.low,
			close=EXCLUDED.close, volume=EXCLUDED.volume, fetched_at=now()`,
			ticker, c.Day, c.Open, c.High, c.Low, c.Close, c.Volume)
	}
	br := s.pool.SendBatch(ctx, b)
	defer br.Close()
	for range cs {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return nil
}

// Candles mengambil N candle terbaru, diurutkan naik menurut tanggal.
func (s *Store) Candles(ctx context.Context, ticker string, limit int) ([]Candle, error) {
	rows, err := s.pool.Query(ctx, `SELECT day,open,high,low,close,volume FROM
		(SELECT day,open,high,low,close,volume FROM price_daily WHERE ticker=$1 ORDER BY day DESC LIMIT $2) x ORDER BY day`, ticker, limit)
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

// PriceStatus: jumlah ticker yang punya data dan waktu pengambilan terlama di antara mereka.
func (s *Store) PriceStatus(ctx context.Context) (int, time.Time, error) {
	var n int
	var oldest time.Time
	err := s.pool.QueryRow(ctx, `SELECT count(*), COALESCE(min(m), 'epoch'::timestamptz)
		FROM (SELECT max(fetched_at) m FROM price_daily GROUP BY ticker) x`).Scan(&n, &oldest)
	return n, oldest, err
}
