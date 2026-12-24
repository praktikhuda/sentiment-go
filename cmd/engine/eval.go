package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// EvalRow = satu sinyal beserta hasil return dan label feedback.
type EvalRow struct {
	Model, Config, Action, Feedback string
	Ret                             [3]*float64 // hari ke-1/3/5
	Bench                           [3]*float64 // IHSG, periode sama
}

type evalKey struct{ Model, Config, Action string }

type evalAgg struct {
	N        int
	Hits     [3]int
	Ns       [3]int
	Sum      [3]float64
	Excess   [3]float64
	BeatIHSG [3]int
	Rets     [3][]float64
	Feedback map[string]int
}

// dirOf: +1 untuk sinyal beli, -1 untuk sinyal keluar (benar kalau harga turun), 0 untuk sisanya (hanya pembanding).
func dirOf(action string) float64 {
	switch action {
	case "BUY":
		return 1
	case "SELL_EXIT":
		return -1
	}
	return 0
}

func median(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	c := append([]float64(nil), x...)
	sort.Float64s(c)
	if len(c)%2 == 1 {
		return c[len(c)/2]
	}
	return (c[len(c)/2-1] + c[len(c)/2]) / 2
}

// Aggregate mengelompokkan per (model, config, action).
func Aggregate(rows []EvalRow) map[evalKey]*evalAgg {
	out := map[evalKey]*evalAgg{}
	for _, r := range rows {
		k := evalKey{r.Model, r.Config, r.Action}
		a := out[k]
		if a == nil {
			a = &evalAgg{Feedback: map[string]int{}}
			out[k] = a
		}
		a.N++
		if r.Feedback != "" {
			a.Feedback[r.Feedback]++
		}
		d := dirOf(r.Action)
		for i := 0; i < 3; i++ {
			if r.Ret[i] == nil {
				continue
			}
			ret := *r.Ret[i]
			a.Ns[i]++
			a.Sum[i] += ret
			a.Rets[i] = append(a.Rets[i], ret)
			if d != 0 && ret*d > 0 {
				a.Hits[i]++
			}
			if r.Bench[i] != nil {
				a.Excess[i] += ret - *r.Bench[i]
				if d != 0 && (ret-*r.Bench[i])*d > 0 {
					a.BeatIHSG[i]++
				}
			}
		}
	}
	return out
}

func sortedEvalKeys(agg map[evalKey]*evalAgg) []evalKey {
	keys := make([]evalKey, 0, len(agg))
	for k := range agg {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, c := keys[i], keys[j]
		if a.Model != c.Model {
			return a.Model < c.Model
		}
		if a.Config != c.Config {
			return a.Config < c.Config
		}
		return a.Action < c.Action
	})
	return keys
}

func pct(f float64) string { return fmt.Sprintf("%+.2f%%", f*100) }

func FormatEval(rows []EvalRow, since time.Time, days int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Evaluasi sinyal sejak %s (%d hari). Total baris: %d\n", since.Format("2006-01-02"), days, len(rows))
	if len(rows) == 0 {
		b.WriteString("Belum ada sinyal pada rentang ini.\n")
		return b.String()
	}
	agg := Aggregate(rows)
	keys := sortedEvalKeys(agg)
	hor := [3]int{1, 3, 5}
	for _, k := range keys {
		a := agg[k]
		role := "pembanding (bukan sinyal tindakan)"
		if dirOf(k.Action) != 0 {
			role = "sinyal tindakan"
		}
		fmt.Fprintf(&b, "\n[%s | cfg %s | %s] n=%d, %s\n", k.Model, k.Config, k.Action, a.N, role)
		for i := 0; i < 3; i++ {
			if a.Ns[i] == 0 {
				fmt.Fprintf(&b, "  H+%d: belum ada return terisi\n", hor[i])
				continue
			}
			n := float64(a.Ns[i])
			line := fmt.Sprintf("  H+%d: n=%d rata2=%s median=%s excess-IHSG=%s", hor[i], a.Ns[i], pct(a.Sum[i]/n), pct(median(a.Rets[i])), pct(a.Excess[i]/n))
			if dirOf(k.Action) != 0 {
				line += fmt.Sprintf(" hit=%.0f%% (%d/%d) kalahkan-IHSG=%.0f%%", float64(a.Hits[i])/n*100, a.Hits[i], a.Ns[i], float64(a.BeatIHSG[i])/n*100)
			}
			if a.Ns[i] < 30 {
				line += " [sampel kecil, jangan disimpulkan]"
			}
			b.WriteString(line + "\n")
		}
		if len(a.Feedback) > 0 {
			var fb []string
			for l, c := range a.Feedback {
				fb = append(fb, fmt.Sprintf("%s %d", l, c))
			}
			sort.Strings(fb)
			fmt.Fprintf(&b, "  Feedback: %s\n", strings.Join(fb, ", "))
		}
	}
	b.WriteString("\nCatatan: hit rate dihitung dari return close sinyal ke close hari bursa ke-N. Sharpe dan drawdown belum dihitung (sampel awal terlalu kecil).\n")
	return b.String()
}

// LoadEvalRows membaca sinyal N hari terakhir beserta return dan feedback.
func LoadEvalRows(ctx context.Context, st *Store, days int) ([]EvalRow, time.Time, error) {
	return LoadEvalRowsSince(ctx, st, time.Now().AddDate(0, 0, -days))
}

// LoadEvalRowsSince membaca sinyal sejak tanggal tertentu (baca-saja).
func LoadEvalRowsSince(ctx context.Context, st *Store, since time.Time) ([]EvalRow, time.Time, error) {
	rows, err := st.pool.Query(ctx, `SELECT COALESCE(model,''), COALESCE(config_version,''), action, COALESCE(feedback,''),
		ret_1d, ret_3d, ret_5d, ihsg_ret_1d, ihsg_ret_3d, ihsg_ret_5d
		FROM signal WHERE day IS NOT NULL AND day >= $1::date ORDER BY day, id`, since)
	if err != nil {
		return nil, since, err
	}
	defer rows.Close()
	var out []EvalRow
	for rows.Next() {
		var r EvalRow
		if err := rows.Scan(&r.Model, &r.Config, &r.Action, &r.Feedback,
			&r.Ret[0], &r.Ret[1], &r.Ret[2], &r.Bench[0], &r.Bench[1], &r.Bench[2]); err != nil {
			return nil, since, err
		}
		out = append(out, r)
	}
	return out, since, rows.Err()
}

// RunEval mencetak ringkasan teks (--eval).
func RunEval(ctx context.Context, st *Store, days int) (string, error) {
	rows, since, err := LoadEvalRows(ctx, st, days)
	if err != nil {
		return "", err
	}
	return FormatEval(rows, since, days), nil
}

// evalWindowStart = awal jendela evaluasi resmi (Selasa 20 Okt 2026); sinyal sebelumnya diabaikan.
var evalWindowStart = time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)

// EvalSinceWindow = ringkasan evaluasi sejak jendela resmi, dipakai perintah /eval.
func EvalSinceWindow(ctx context.Context, st *Store) (string, error) {
	rows, since, err := LoadEvalRowsSince(ctx, st, evalWindowStart)
	if err != nil {
		return "", err
	}
	days := int(time.Since(since).Hours()/24) + 1
	return FormatEval(rows, since, days), nil
}
