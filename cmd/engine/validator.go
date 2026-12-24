package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

const (
	// Naikkan versi bila aturan keputusan atau ambang berubah (evaluasi mingguan butuh ini).
	validatorVersion = "a1"
	minFreshWeight   = 0.3 // bobot efektif minimum: sinyal dari berita basi ditandai STALE
	atrStopMult      = 2.0 // stop-loss = harga - 2 x ATR14
	takeProfitR      = 2.0 // take-profit = 2 x jarak stop
	maxHoldDays      = 5   // keluar paksa di hari bursa ke-5
	deferGrace       = 3 * time.Hour
)

var (
	primaryProfile = decayProfiles[1] // h48: dasar keputusan
	fastProfile    = decayProfiles[0] // h4: hanya dicatat sebagai pembanding
)

// Thresholds mengikuti dokumen konsep. Skala skor tiap model berbeda, jadi nanti dikalibrasi per model.
type Thresholds struct {
	Buy, Sell, OverboughtScore, RSIBuyMax, RSIOverbought float64
}

var defaultThresholds = Thresholds{Buy: 0.50, Sell: -0.40, OverboughtScore: 0.70, RSIBuyMax: 70, RSIOverbought: 75}

func thresholdsFor(_ string) Thresholds { return defaultThresholds }

type Decision struct {
	Action, Reason string
	Stop, Take     float64
	MaxHold        int
}

func volRatio(t Tech) float64 {
	if t.AvgVol20 <= 0 {
		return 0
	}
	return float64(t.Volume) / t.AvgVol20
}

// Decide = matriks keputusan dokumen konsep, dilengkapi zona abu-abu dan gerbang kesegaran.
// SELL_EXIT berarti keluar dari posisi (tidak ada short selling untuk retail IDX).
func Decide(score float64, t Tech, effWeight float64, th Thresholds) Decision {
	if effWeight < minFreshWeight {
		return Decision{Action: "STALE", Reason: fmt.Sprintf("bobot efektif %.2f < %.2f: berita kurang segar", effWeight, minFreshWeight)}
	}
	vr := volRatio(t)
	switch {
	case score > th.OverboughtScore && t.RSI14 > th.RSIOverbought:
		return Decision{Action: "NO_TRADE_OVERBOUGHT",
			Reason: fmt.Sprintf("sentimen %.2f tinggi tetapi RSI %.1f > %.0f: kemungkinan sudah priced-in", score, t.RSI14, th.RSIOverbought)}
	case score > th.Buy:
		var fail []string
		if t.Close <= t.EMA20 {
			fail = append(fail, fmt.Sprintf("harga %.0f <= EMA20 %.0f", t.Close, t.EMA20))
		}
		if t.RSI14 >= th.RSIBuyMax {
			fail = append(fail, fmt.Sprintf("RSI %.1f >= %.0f", t.RSI14, th.RSIBuyMax))
		}
		if vr <= 1 {
			fail = append(fail, fmt.Sprintf("volume %.2fx rata-rata 20 hari", vr))
		}
		if t.ATR14 <= 0 {
			fail = append(fail, "ATR tidak tersedia")
		}
		if len(fail) > 0 {
			return Decision{Action: "HOLD", Reason: "sentimen positif tetapi teknikal tidak konfirmasi: " + strings.Join(fail, "; ")}
		}
		stop := t.Close - atrStopMult*t.ATR14
		return Decision{Action: "BUY", Reason: "sentimen positif, harga > EMA20, RSI < 70, volume di atas rata-rata",
			Stop: stop, Take: t.Close + takeProfitR*(t.Close-stop), MaxHold: maxHoldDays}
	case score < th.Sell:
		if t.Close < t.EMA50 {
			return Decision{Action: "SELL_EXIT", Reason: fmt.Sprintf("sentimen %.2f negatif dan harga %.0f < EMA50 %.0f", score, t.Close, t.EMA50)}
		}
		return Decision{Action: "HOLD", Reason: fmt.Sprintf("sentimen negatif tetapi harga %.0f masih di atas EMA50 %.0f", t.Close, t.EMA50)}
	}
	return Decision{Action: "HOLD", Reason: "sentimen netral"}
}

func signalConfigVersion() string {
	return validatorVersion + "+" + scoreConfigVersion + "+" + promptVersion
}

// GenerateSignals menghitung sinyal per ticker dan model pada titik waktu penutupan hari `day`
// (hanya berita yang terbit sampai 16:30 WIB). Idempoten lewat unique index.
func GenerateSignals(ctx context.Context, st *Store, models []string, day time.Time, mode string) (int, error) {
	asof := time.Date(day.Year(), day.Month(), day.Day(), closeHour, closeMin, 0, 0, wib)
	items, err := st.RecentItems(ctx, promptVersion, asof.Add(-scoreLookback))
	if err != nil {
		return 0, err
	}
	byT := map[string][]Item{}
	for _, it := range items {
		if !it.At.After(asof) {
			byT[it.Ticker] = append(byT[it.Ticker], it)
		}
	}
	tickers := make([]string, 0, len(byT))
	for tk := range byT {
		tickers = append(tickers, tk)
	}
	sort.Strings(tickers)

	cfg := signalConfigVersion()
	saved := 0
	for _, tk := range tickers {
		var (
			tech Tech
			terr error
		)
		cs, err := st.CandlesUntil(ctx, tk, day, 260)
		switch {
		case err != nil:
			terr = err
		case len(cs) == 0 || !cs[len(cs)-1].Day.Equal(day):
			terr = fmt.Errorf("tidak ada candle %s", day.Format("2006-01-02"))
		default:
			tech, terr = ComputeTech(cs)
		}
		for _, m := range models {
			s, ok := ScoreTicker(byT[tk], asof, m, primaryProfile)
			if !ok {
				continue
			}
			s4, _ := ScoreTicker(byT[tk], asof, m, fastProfile)
			row := SignalRow{Ticker: tk, Model: m, Day: day, TS: asof, Mode: mode, Config: cfg,
				Score: s.Score, ScoreH4: s4.Score, EffWeight: s.EffWeight, Events: s.Events}
			var d Decision
			info := map[string]any{"items": s.Items}
			if terr != nil {
				d = Decision{Action: "NO_DATA", Reason: terr.Error()}
			} else {
				d = Decide(s.Score, tech, s.EffWeight, thresholdsFor(m))
				row.Price = tech.Close
				info["close"], info["ema20"], info["ema50"] = tech.Close, tech.EMA20, tech.EMA50
				info["rsi14"], info["atr14"], info["vol_ratio"], info["candles"] = tech.RSI14, tech.ATR14, volRatio(tech), tech.Candles
				if d.Action == "BUY" {
					info["stop"], info["take"], info["max_hold_days"] = d.Stop, d.Take, d.MaxHold
				}
			}
			row.Action, row.Reason = d.Action, d.Reason
			b, _ := json.Marshal(info)
			row.TechJSON = string(b)
			ok, err := st.SaveSignal(ctx, row)
			if err != nil {
				return saved, err
			}
			if ok {
				saved++
			}
		}
	}
	return saved, nil
}

var deferredFor time.Time

// MaybeSignals membuat sinyal sekali untuk hari bursa terakhir yang candle-nya sudah final.
// Bila penilaian LLM masih tertunggak, ditunda (maksimal deferGrace setelah penutupan).
func MaybeSignals(ctx context.Context, st *Store, models []string, mode string, llmOn bool) {
	day, err := st.LatestDay(ctx, indexTicker)
	if err != nil || day.IsZero() {
		return
	}
	cfg := signalConfigVersion()
	if n, err := st.SignalCount(ctx, day, cfg); err != nil || n > 0 {
		return
	}
	cut := time.Date(day.Year(), day.Month(), day.Day(), closeHour, closeMin, 0, 0, wib)
	if llmOn && time.Now().Before(cut.Add(deferGrace)) {
		for _, m := range models {
			if p, err := st.Pending(ctx, m, promptVersion, 1); err == nil && len(p) > 0 {
				if !deferredFor.Equal(day) {
					deferredFor = day
					log.Printf("sinyal %s ditunda: penilaian LLM masih tertunggak (%s)", day.Format("2006-01-02"), m)
				}
				return
			}
		}
	}
	n, err := GenerateSignals(ctx, st, models, day, mode)
	if err != nil {
		log.Printf("[warn] sinyal %s: %v", day.Format("2006-01-02"), err)
		return
	}
	log.Printf("sinyal: hari=%s baris=%d mode=%s config=%s", day.Format("2006-01-02"), n, mode, cfg)
}
