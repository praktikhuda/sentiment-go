package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxAlerts   = 8
	reportFrom  = 8 * 60  // 08:00 WIB
	reportUntil = 11 * 60 // lewat 11:00 WIB tidak dikirim lagi
)

var (
	idDays       = [...]string{"Min", "Sen", "Sel", "Rab", "Kam", "Jum", "Sab"}
	idMonths     = [...]string{"Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"}
	fbCodes      = map[string]string{"u": "berguna", "x": "tidak_relevan", "l": "telat"}
	actionOrder  = []string{"BUY", "SELL_EXIT", "NO_TRADE_OVERBOUGHT", "HOLD", "STALE", "NO_DATA"}
	alertActions = map[string]bool{"BUY": true, "SELL_EXIT": true, "NO_TRADE_OVERBOUGHT": true}
)

func idDate(t time.Time) string {
	return fmt.Sprintf("%s %d %s %d", idDays[t.Weekday()], t.Day(), idMonths[t.Month()-1], t.Year())
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// SigView = satu baris jurnal sinyal untuk ditampilkan.
type SigView struct {
	ID                            int64
	Ticker, Model, Action, Reason string
	Score, ScoreH4, EffWeight     float64
	Events                        int
	Tech                          map[string]any
	Day                           time.Time
}

func (v SigView) num(k string) float64 { f, _ := v.Tech[k].(float64); return f }

type Alert struct {
	SignalID int64
	Text     string
}

func fbData(id int64, code string) string { return fmt.Sprintf("fb:%d:%s", id, code) }

func parseFB(data string) (int64, string, bool) {
	p := strings.Split(data, ":")
	if len(p) != 3 || p[0] != "fb" {
		return 0, "", false
	}
	id, err := strconv.ParseInt(p[1], 10, 64)
	if err != nil {
		return 0, "", false
	}
	label, ok := fbCodes[p[2]]
	return id, label, ok
}

func feedbackKB(id int64) [][]Button {
	return [][]Button{{
		{"👍 Berguna", fbData(id, "u")},
		{"🚫 Tidak relevan", fbData(id, "x")},
		{"⏰ Telat", fbData(id, "l")},
	}}
}

func alertText(v SigView, others []SigView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", v.Action, v.Ticker)
	fmt.Fprintf(&b, "Skor %+.2f (h4 %+.2f) | %d peristiwa | bobot %.2f\n", v.Score, v.ScoreH4, v.Events, v.EffWeight)
	if c := v.num("close"); c > 0 {
		fmt.Fprintf(&b, "Harga %.0f | EMA20 %.0f | EMA50 %.0f | RSI %.1f | volume %.2fx\n",
			c, v.num("ema20"), v.num("ema50"), v.num("rsi14"), v.num("vol_ratio"))
	}
	if v.Action == "BUY" {
		fmt.Fprintf(&b, "Stop %.0f | Target %.0f | maks %d hari bursa\n", v.num("stop"), v.num("take"), int(v.num("max_hold_days")))
	}
	if v.Reason != "" {
		fmt.Fprintf(&b, "Alasan: %s\n", v.Reason)
	}
	for _, o := range others {
		fmt.Fprintf(&b, "Pembanding %s: %s (%+.2f)\n", shortModel(o.Model), o.Action, o.Score)
	}
	b.WriteString("Mode uji: catatan sinyal, bukan rekomendasi.")
	return b.String()
}

// BuildReport menyusun ringkasan pagi dan daftar alert (satu pesan per sinyal yang bisa ditindaklanjuti).
func BuildReport(reportDay, sigDay time.Time, rows []SigView, primary, mode, cfg string, overnight []string) (string, []Alert) {
	var b strings.Builder
	fmt.Fprintf(&b, "📊 Laporan pagi %s\n", idDate(reportDay))
	var prim []SigView
	others := map[string][]SigView{}
	otherNames := map[string]bool{}
	for _, r := range rows {
		if r.Model == primary {
			prim = append(prim, r)
		} else {
			others[r.Ticker] = append(others[r.Ticker], r)
			otherNames[shortModel(r.Model)] = true
		}
	}
	var alerts []Alert
	if len(rows) == 0 {
		b.WriteString("Belum ada sinyal tersimpan.\n")
	} else {
		fmt.Fprintf(&b, "Sinyal penutupan %s | mode %s | config %s\n", idDate(sigDay), mode, cfg)
		var cmp []string
		for n := range otherNames {
			cmp = append(cmp, n)
		}
		sort.Strings(cmp)
		fmt.Fprintf(&b, "Model utama: %s", shortModel(primary))
		if len(cmp) > 0 {
			fmt.Fprintf(&b, " | pembanding: %s", strings.Join(cmp, ", "))
		}
		b.WriteString("\n")
		if gap := int(reportDay.Sub(sigDay).Hours() / 24); gap > 4 {
			fmt.Fprintf(&b, "⚠️ Sinyal terakhir sudah %d hari lalu. Cek pengambilan harga atau libur bursa.\n", gap)
		}
		cnt := map[string]int{}
		for _, r := range prim {
			cnt[r.Action]++
		}
		var parts []string
		for _, a := range actionOrder {
			if cnt[a] > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", a, cnt[a]))
			}
		}
		fmt.Fprintf(&b, "Ringkasan (%d ticker): %s\n", len(prim), orDash(parts))

		var act []SigView
		for _, r := range prim {
			if alertActions[r.Action] {
				act = append(act, r)
			}
		}
		sort.Slice(act, func(i, j int) bool {
			if ai, aj := math.Abs(act[i].Score), math.Abs(act[j].Score); ai != aj {
				return ai > aj
			}
			return act[i].Ticker < act[j].Ticker
		})
		if len(act) > maxAlerts {
			fmt.Fprintf(&b, "Sinyal aktif: %d (dikirim %d teratas, %d lainnya tidak dikirim)\n", len(act), maxAlerts, len(act)-maxAlerts)
			act = act[:maxAlerts]
		} else if len(act) > 0 {
			fmt.Fprintf(&b, "Sinyal aktif: %d (rincian dikirim di bawah)\n", len(act))
		}
		for _, v := range act {
			alerts = append(alerts, Alert{SignalID: v.ID, Text: alertText(v, others[v.Ticker])})
		}
	}
	if len(overnight) > 0 {
		b.WriteString("\nBerita sejak penutupan terakhir (skor model utama, belum divalidasi teknikal):\n")
		b.WriteString(strings.Join(overnight, "\n"))
		b.WriteString("\n")
	} else {
		b.WriteString("\nTidak ada berita baru yang menyebut emiten sejak penutupan terakhir.\n")
	}
	b.WriteString("\nMode uji: ini catatan sinyal, bukan rekomendasi beli atau jual.")
	return b.String(), alerts
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// OvernightLines: ticker yang punya berita baru sejak penutupan bursa terakhir, diurutkan menurut |skor| model utama.
func OvernightLines(ctx context.Context, st *Store, primary string, asof time.Time, limit int) ([]string, error) {
	cut := lastCloseCut(asof)
	items, err := st.RecentItems(ctx, promptVersion, asof.Add(-scoreLookback))
	if err != nil {
		return nil, err
	}
	byT := map[string][]Item{}
	for _, it := range items {
		byT[it.Ticker] = append(byT[it.Ticker], it)
	}
	type cand struct {
		tk, head string
		score    float64
		n, ev    int
	}
	var cs []cand
	for tk, its := range byT {
		n := 0
		var head string
		var headAt time.Time
		for _, it := range its {
			if it.At.After(cut) {
				n++
				if it.At.After(headAt) {
					headAt, head = it.At, it.Title
				}
			}
		}
		if n == 0 {
			continue
		}
		s, ok := ScoreTicker(its, asof, primary, primaryProfile)
		if !ok {
			continue
		}
		cs = append(cs, cand{tk, head, s.Score, n, s.Events})
	}
	sort.Slice(cs, func(i, j int) bool {
		if a, c := math.Abs(cs[i].score), math.Abs(cs[j].score); a != c {
			return a > c
		}
		return cs[i].tk < cs[j].tk
	})
	if len(cs) > limit {
		cs = cs[:limit]
	}
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = fmt.Sprintf("• %s %+.2f (%d berita baru, %d peristiwa): %s", c.tk, c.score, c.n, c.ev, trunc(c.head, 70))
	}
	return out, nil
}

// reportDue: hari kerja, 08:00 sampai sebelum 11:00 WIB. Kalender libur bursa belum ada.
func reportDue(now time.Time) bool {
	n := now.In(wib)
	if n.Weekday() == time.Saturday || n.Weekday() == time.Sunday {
		return false
	}
	m := n.Hour()*60 + n.Minute()
	return m >= reportFrom && m < reportUntil
}

type Bot struct {
	tg      *TG
	st      *Store
	m       Matcher
	models  []string
	mode    string
	primary string
}

func NewBot(tg *TG, st *Store, m Matcher, models []string, mode string) *Bot {
	b := &Bot{tg: tg, st: st, m: m, models: models, mode: mode}
	if len(models) > 0 {
		b.primary = models[0]
	}
	return b
}

// SendReport mengirim ringkasan lalu alert. Error hanya bila ringkasan gagal terkirim.
func (b *Bot) SendReport(ctx context.Context, now time.Time) error {
	sigDay, rows, err := b.st.LatestSignals(ctx)
	if err != nil {
		return err
	}
	over, err := OvernightLines(ctx, b.st, b.primary, now, 5)
	if err != nil {
		log.Printf("[warn] berita semalam: %v", err)
	}
	summary, alerts := BuildReport(dateOnly(now.In(wib)), sigDay, rows, b.primary, b.mode, signalConfigVersion(), over)
	if _, err := b.tg.Send(ctx, summary, nil); err != nil {
		return err
	}
	for _, a := range alerts {
		time.Sleep(500 * time.Millisecond)
		if _, err := b.tg.Send(ctx, a.Text, feedbackKB(a.SignalID)); err != nil {
			log.Printf("[warn] kirim alert sinyal %d: %v", a.SignalID, err)
		}
	}
	log.Printf("laporan terkirim: ringkasan + %d alert", len(alerts))
	return nil
}

func (b *Bot) ReportLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.maybeReport(ctx)
		}
	}
}

func (b *Bot) maybeReport(ctx context.Context) {
	now := time.Now()
	if !reportDue(now) {
		return
	}
	day := dateOnly(now.In(wib))
	sent, err := b.st.ReportSent(ctx, day)
	if err != nil {
		log.Printf("[warn] cek laporan: %v", err)
		return
	}
	if sent {
		return
	}
	if err := b.SendReport(ctx, now); err != nil {
		log.Printf("[warn] laporan pagi gagal: %v", err)
		return
	}
	if err := b.st.MarkReportSent(ctx, day); err != nil {
		log.Printf("[warn] tandai laporan: %v", err)
	}
}

// Run = long polling update. Hanya satu proses boleh memakai token ini (kalau tidak: error 409).
func (b *Bot) Run(ctx context.Context) {
	var offset int64
	fails := 0
	for ctx.Err() == nil {
		var ups []Update
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		err := b.tg.call(cctx, "getUpdates", map[string]any{
			"offset": offset, "timeout": 30, "allowed_updates": []string{"message", "callback_query"},
		}, &ups)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			fails++
			if fails == 1 || fails%20 == 0 {
				log.Printf("[warn] bot getUpdates (gagal %dx): %v", fails, err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
			continue
		}
		fails = 0
		for _, u := range ups {
			offset = u.UpdateID + 1
			b.handle(ctx, u)
		}
	}
}

func (b *Bot) handle(ctx context.Context, u Update) {
	if !b.tg.authorized(u) {
		if u.Message != nil || u.Callback != nil {
			log.Print("bot: update dari pengirim tidak dikenal diabaikan")
		}
		return
	}
	if u.Callback != nil {
		b.onCallback(ctx, u.Callback)
		return
	}
	b.onMessage(ctx, u.Message)
}

func (b *Bot) onCallback(ctx context.Context, cb *tgCallback) {
	if cb.Data == "noop" {
		_ = b.tg.AnswerCallback(ctx, cb.ID, "")
		return
	}
	id, label, ok := parseFB(cb.Data)
	if !ok {
		_ = b.tg.AnswerCallback(ctx, cb.ID, "Tombol tidak dikenal")
		return
	}
	n, err := b.st.SetFeedback(ctx, id, label)
	if err != nil {
		log.Printf("[warn] simpan feedback: %v", err)
		_ = b.tg.AnswerCallback(ctx, cb.ID, "Gagal menyimpan, coba lagi")
		return
	}
	if n == 0 {
		_ = b.tg.AnswerCallback(ctx, cb.ID, "Sinyal tidak ditemukan")
		return
	}
	_ = b.tg.AnswerCallback(ctx, cb.ID, "Tercatat: "+label)
	if cb.Message != nil {
		_ = b.tg.SetKeyboard(ctx, cb.Message.MessageID, [][]Button{{{"✓ " + label, "noop"}}})
	}
	log.Printf("feedback: sinyal %d = %s", id, label)
}

const helpText = `Perintah:
/skor BBCA - skor sentimen dan kondisi teknikal satu emiten
/rekap - ringkasan data dan label feedback
/eval - evaluasi sinyal sejak jendela uji (20 Okt 2026), baca-saja
/help - bantuan

Laporan pagi dikirim 08.00 WIB (hari kerja). Tombol di bawah tiap sinyal dipakai untuk memberi label: berguna, tidak relevan, atau telat.`

func (b *Bot) onMessage(ctx context.Context, m *tgMessage) {
	f := strings.Fields(m.Text)
	if len(f) == 0 {
		return
	}
	cmd := strings.ToLower(f[0])
	if i := strings.Index(cmd, "@"); i > 0 {
		cmd = cmd[:i]
	}
	arg := ""
	if len(f) > 1 {
		arg = f[1]
	}
	var reply string
	switch cmd {
	case "/start", "/help":
		reply = helpText
	case "/skor":
		reply = b.cmdSkor(ctx, arg)
	case "/rekap":
		var err error
		if reply, err = b.st.Rekap(ctx); err != nil {
			log.Printf("[warn] rekap: %v", err)
			reply = "Gagal membuat rekap."
		}
	case "/eval":
		var err error
		if reply, err = EvalSinceWindow(ctx, b.st); err != nil {
			log.Printf("[warn] eval: %v", err)
			reply = "Gagal membuat evaluasi."
		}
	default:
		reply = "Perintah tidak dikenal. Ketik /help."
	}
	if _, err := b.tg.Send(ctx, reply, nil); err != nil {
		log.Printf("[warn] balas: %v", err)
	}
}

func (b *Bot) cmdSkor(ctx context.Context, arg string) string {
	tk := strings.ToUpper(strings.TrimSpace(arg))
	if tk == "" {
		return "Pakai: /skor BBCA"
	}
	if _, ok := b.m[tk]; !ok {
		return "Ticker " + tk + " tidak ada di daftar pantauan."
	}
	asof := time.Now()
	items, err := b.st.RecentItems(ctx, promptVersion, asof.Add(-scoreLookback))
	if err != nil {
		log.Printf("[warn] skor: %v", err)
		return "Gagal membaca data."
	}
	var its []Item
	for _, it := range items {
		if it.Ticker == tk {
			its = append(its, it)
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s | %d berita dalam 7 hari\n", tk, len(its))
	for _, m := range b.models {
		var seg []string
		for _, p := range decayProfiles {
			if s, ok := ScoreTicker(its, asof, m, p); ok {
				seg = append(seg, fmt.Sprintf("%s %+.2f", p.Name, s.Score))
			}
		}
		if len(seg) > 0 {
			fmt.Fprintf(&sb, "%s: %s\n", shortModel(m), strings.Join(seg, " | "))
		}
	}
	if cs, err := b.st.Candles(ctx, tk, 260); err == nil {
		if t, err := ComputeTech(cs); err == nil {
			fmt.Fprintf(&sb, "Harga %s: close %.0f | EMA20 %.0f | EMA50 %.0f | RSI %.1f | volume %.2fx\n",
				idDate(t.Day), t.Close, t.EMA20, t.EMA50, t.RSI14, float64(t.Volume)/t.AvgVol20)
		}
	}
	if sigs, err := b.st.SignalsByTicker(ctx, tk); err == nil {
		for _, v := range sigs {
			fmt.Fprintf(&sb, "Sinyal %s %s: %s (%+.2f)\n", idDate(v.Day), shortModel(v.Model), v.Action, v.Score)
		}
	}
	sort.Slice(its, func(i, j int) bool { return its[i].At.After(its[j].At) })
	for i, it := range its {
		if i == 3 {
			break
		}
		fmt.Fprintf(&sb, "• [%s] %s\n", it.Source, trunc(it.Title, 80))
	}
	return strings.TrimRight(sb.String(), "\n")
}
