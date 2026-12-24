package main

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// API baca-saja untuk dashboard. Hanya SELECT, semua endpoint wajib token kecuali /health dan /login.

const (
	pbkdf2Iter   = 210000
	maxLoginFail = 8                // gagal login berturut-turut (global) sebelum dikunci
	failWindow   = 10 * time.Minute // jendela hitung gagal login
)

var (
	b64      = base64.RawURLEncoding // tanpa '$' dan '=' supaya aman di env file yang di-source shell
	tickerRe = regexp.MustCompile(`^[A-Z0-9]{2,10}$`)
	tokenRe  = regexp.MustCompile(`^[A-Za-z0-9._/+-]{0,60}$`)
)

// ---------- kata sandi ----------

// HashPassword menghasilkan "pbkdf2-sha256:iter:salt:hash".
func HashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	k, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256:%d:%s:%s", pbkdf2Iter, b64.EncodeToString(salt), b64.EncodeToString(k)), nil
}

func parseHash(enc string) (iter int, salt, want []byte, ok bool) {
	p := strings.Split(enc, ":")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return
	}
	n, err := strconv.Atoi(p[1])
	if err != nil || n < 10000 || n > 5000000 {
		return
	}
	s, err1 := b64.DecodeString(p[2])
	w, err2 := b64.DecodeString(p[3])
	if err1 != nil || err2 != nil || len(s) < 8 || len(w) < 16 {
		return
	}
	return n, s, w, true
}

func VerifyPassword(pw, enc string) bool {
	iter, salt, want, ok := parseHash(enc)
	if !ok {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// runHashPassword: baca satu baris dari stdin, cetak hash. Kata sandi tidak pernah lewat argumen atau chat.
func runHashPassword() error {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return errors.New("stdin kosong")
	}
	pw := strings.TrimRight(line, "\r\n")
	if len(pw) < 12 {
		return errors.New("kata sandi minimal 12 karakter")
	}
	h, err := HashPassword(pw)
	if err != nil {
		return err
	}
	fmt.Println(h)
	return nil
}

// ---------- auth & token ----------

type Auth struct {
	user, passHash string
	secret         []byte
	ttl            time.Duration
	now            func() time.Time
	mu             sync.Mutex
	fails          []time.Time
}

func NewAuth(user, passHash, secret string, ttl time.Duration) (*Auth, error) {
	if user == "" {
		return nil, errors.New("SE_API_USER kosong")
	}
	if len(secret) < 32 {
		return nil, errors.New("SE_API_SECRET minimal 32 karakter")
	}
	if _, _, _, ok := parseHash(passHash); !ok {
		return nil, errors.New("SE_API_PASS_HASH tidak valid (buat dengan --hash-password)")
	}
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return &Auth{user: user, passHash: passHash, secret: []byte(secret), ttl: ttl, now: time.Now}, nil
}

func (a *Auth) mac(payload string) []byte {
	h := hmac.New(sha256.New, a.secret)
	h.Write([]byte(payload))
	return h.Sum(nil)
}

func (a *Auth) issue() (string, time.Time) {
	exp := a.now().Add(a.ttl)
	payload := fmt.Sprintf("%s|%d", a.user, exp.Unix())
	return b64.EncodeToString([]byte(payload)) + "." + b64.EncodeToString(a.mac(payload)), exp
}

func (a *Auth) valid(tok string) bool {
	p := strings.Split(tok, ".")
	if len(p) != 2 {
		return false
	}
	pl, err1 := b64.DecodeString(p[0])
	sig, err2 := b64.DecodeString(p[1])
	if err1 != nil || err2 != nil {
		return false
	}
	payload := string(pl)
	if !hmac.Equal(sig, a.mac(payload)) {
		return false
	}
	i := strings.LastIndex(payload, "|")
	if i < 0 {
		return false
	}
	exp, err := strconv.ParseInt(payload[i+1:], 10, 64)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(payload[:i]), []byte(a.user)) == 1 && a.now().Unix() < exp
}

// check selalu menghitung kedua pemeriksaan agar waktu respons tidak membocorkan nama user yang benar.
func (a *Auth) check(user, pw string) bool {
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(a.user)) == 1
	pwOK := VerifyPassword(pw, a.passHash)
	return userOK && pwOK
}

func (a *Auth) prune() {
	cut := a.now().Add(-failWindow)
	k := a.fails[:0]
	for _, t := range a.fails {
		if t.After(cut) {
			k = append(k, t)
		}
	}
	a.fails = k
}

func (a *Auth) locked() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prune()
	return len(a.fails) >= maxLoginFail
}

func (a *Auth) fail() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prune()
	a.fails = append(a.fails, a.now())
}

func (a *Auth) require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !a.valid(tok) {
			writeErr(w, http.StatusUnauthorized, "tidak terautentikasi")
			return
		}
		next(w, r)
	}
}

// ---------- server ----------

type API struct {
	st     *Store
	auth   *Auth
	origin string // satu-satunya Origin yang diizinkan CORS (kosong = tanpa CORS, same-origin lewat proxy)
	mode   string
	sso    *SSO // nil = SSO mati (hanya login lokal)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *API) serverErr(w http.ResponseWriter, what string, err error) {
	log.Printf("[warn] api %s: %v", what, err)
	writeErr(w, http.StatusInternalServerError, "kesalahan server")
}

var publicLanding = template.Must(template.New("landing").Parse(`<!doctype html>
<html lang="id"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="theme-color" content="#0b1020"><meta name="description" content="Pantau ringkasan sentimen berita saham Indonesia dengan analisis berbasis data. Informasi untuk riset, bukan rekomendasi investasi.">
<title>Sentimen IDX — Baca konteks pasar, bukan sekadar angka</title>
<style>
:root{color-scheme:dark;--bg:#0b1020;--surface:#111a2e;--line:#26334d;--text:#f2f5fb;--muted:#a8b3c8;--accent:#84e1bc;--blue:#9fb9ff}*{box-sizing:border-box}body{margin:0;background:radial-gradient(ellipse at 75% -20%,#1d3153 0,transparent 48%),var(--bg);color:var(--text);font:16px/1.65 system-ui,-apple-system,"Segoe UI",sans-serif}a{color:inherit}.wrap{width:min(1120px,calc(100% - 40px));margin:auto}.nav{height:76px;display:flex;align-items:center;justify-content:space-between;border-bottom:1px solid #ffffff12}.brand{font-weight:750;letter-spacing:.02em}.brand i{font-style:normal;color:var(--accent)}.nav a{color:var(--muted);text-decoration:none}.hero{padding:92px 0 78px;max-width:810px}.eyebrow{color:var(--accent);font-size:.8rem;font-weight:700;letter-spacing:.14em;text-transform:uppercase}.hero h1{font-size:clamp(2.5rem,6vw,4.6rem);line-height:1.06;letter-spacing:-.05em;margin:18px 0}.hero p{color:var(--muted);font-size:1.12rem;max-width:680px}.actions{display:flex;gap:14px;align-items:center;margin-top:30px;flex-wrap:wrap}.button{display:inline-block;background:var(--accent);color:#0b1620;padding:12px 19px;border-radius:10px;text-decoration:none;font-weight:750}.quiet{color:var(--muted);text-decoration:none}.grid{display:grid;grid-template-columns:repeat(3,1fr);gap:16px;margin:20px 0 74px}.card{background:linear-gradient(145deg,#141f35,var(--surface));border:1px solid var(--line);border-radius:16px;padding:23px}.card b{display:block;margin-bottom:7px}.card p,.section p{color:var(--muted);margin:0}.icon{font-size:1.3rem;color:var(--blue);margin-bottom:12px}.section{border-top:1px solid #ffffff14;padding:52px 0}.section h2{font-size:1.8rem;letter-spacing:-.03em;margin:0 0 12px}.note{border-left:3px solid var(--accent);padding:16px 20px;background:#ffffff08;border-radius:0 10px 10px 0;color:var(--muted)}footer{border-top:1px solid #ffffff14;padding:24px 0 38px;color:var(--muted);font-size:.88rem}@media(max-width:720px){.hero{padding:66px 0 54px}.grid{grid-template-columns:1fr;margin-bottom:48px}.wrap{width:min(100% - 32px,1120px)}}
</style></head><body><div class="wrap"><nav class="nav"><div class="brand">SENTIMEN <i>IDX</i></div><a href="/dashboard/">Masuk dashboard →</a></nav>
<main><section class="hero"><div class="eyebrow">Riset pasar berbasis berita</div><h1>Baca konteks pasar.<br>Jangan cuma angka.</h1><p>Sentimen IDX merangkum berita dan pergerakan pasar saham Indonesia untuk membantu Anda meninjau konteks dengan lebih terstruktur—sebagai alat bantu riset, bukan mesin keputusan.</p><div class="actions"><a class="button" href="/dashboard/">Buka dashboard</a><a class="quiet" href="#cara-kerja">Kenali pendekatannya ↓</a></div></section>
<section class="grid" aria-label="Cara kerja"><article class="card"><div class="icon">◉</div><b>Pantau berita relevan</b><p>Berita dari berbagai sumber dipilah berdasarkan emiten dan konteks pemberitaan.</p></article><article class="card"><div class="icon">⌁</div><b>Ringkas sentimen</b><p>Indikasi sentimen membantu membaca kumpulan informasi—bukan sinyal transaksi.</p></article><article class="card"><div class="icon">▤</div><b>Tinjau dengan disiplin</b><p>Evaluasi historis mendukung proses riset dan pembelajaran paper trading.</p></article></section>
<section class="section" id="cara-kerja"><h2>Informasi untuk riset, keputusan tetap milik Anda.</h2><p>Data berita dan indikator disajikan sebagai konteks tambahan. Periksa sumber, kondisi pasar, dan toleransi risiko Anda sebelum mengambil keputusan.</p></section><div class="note"><b>Catatan risiko:</b> Sentimen IDX bukan penasihat keuangan, tidak memberikan rekomendasi beli/jual, dan tidak mengeksekusi transaksi otomatis. Informasi dapat terlambat atau tidak lengkap.</div></main>
<footer>© Sentimen IDX · Alat bantu pemantauan dan evaluasi pasar saham Indonesia.</footer></div></body></html>`))

func (s *API) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = publicLanding.Execute(w, nil)
	})
	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/login", s.login)
	mux.HandleFunc("GET /api/v1/summary", s.guard(s.summary))
	mux.HandleFunc("GET /api/v1/signals", s.guard(s.signals))
	mux.HandleFunc("GET /api/v1/evaluation", s.guard(s.evaluation))
	mux.HandleFunc("GET /api/v1/tickers/{t}", s.guard(s.ticker))
	mux.HandleFunc("GET /api/v1/news", s.guard(s.news))
	mux.HandleFunc("GET /api/v1/me", s.guard(s.me))
	if s.sso != nil {
		s.sso.mount(mux)
	}
	return s.wrap(mux)
}

func (s *API) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if o := r.Header.Get("Origin"); s.origin != "" && o == s.origin {
			h.Set("Access-Control-Allow-Origin", o)
			h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			h.Add("Vary", "Origin")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *API) login(w http.ResponseWriter, r *http.Request) {
	if s.auth.locked() {
		w.Header().Set("Retry-After", "600")
		writeErr(w, http.StatusTooManyRequests, "terlalu banyak percobaan, coba lagi nanti")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var in struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "permintaan tidak valid")
		return
	}
	if !s.auth.check(in.User, in.Password) {
		s.auth.fail()
		writeErr(w, http.StatusUnauthorized, "login gagal")
		return
	}
	tok, exp := s.auth.issue()
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "expires_at": exp.UTC()})
}

func (s *API) summary(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out, err := s.st.APISummary(ctx, s.mode)
	if err != nil {
		s.serverErr(w, "summary", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *API) signals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var day *time.Time
	if d := q.Get("day"); d != "" {
		t, err := time.Parse("2006-01-02", d)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "day harus berformat YYYY-MM-DD")
			return
		}
		day = &t
	}
	model, action := q.Get("model"), q.Get("action")
	if !tokenRe.MatchString(model) || !tokenRe.MatchString(action) {
		writeErr(w, http.StatusBadRequest, "model/action tidak valid")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	out, err := s.st.APISignals(ctx, day, model, action)
	if err != nil {
		s.serverErr(w, "signals", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *API) evaluation(w http.ResponseWriter, r *http.Request) {
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 365 {
			writeErr(w, http.StatusBadRequest, "days harus 1-365")
			return
		}
		days = n
	}
	var sinceFrom *time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse("2006-01-02", v)
		if err != nil || t.Before(evalWindowStart) || t.After(time.Now().AddDate(0, 0, 1)) {
			writeErr(w, http.StatusBadRequest, "since harus YYYY-MM-DD, mulai 2026-10-20")
			return
		}
		sinceFrom = &t
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var (
		rows  []EvalRow
		since time.Time
		err   error
	)
	if sinceFrom != nil {
		rows, since, err = LoadEvalRowsSince(ctx, s.st, *sinceFrom)
		days = int(time.Since(since).Hours()/24) + 1
	} else {
		rows, since, err = LoadEvalRows(ctx, s.st, days)
	}
	if err != nil {
		s.serverErr(w, "evaluation", err)
		return
	}
	writeJSON(w, http.StatusOK, EvalOut{Since: since.Format("2006-01-02"), Days: days, Total: len(rows), Groups: BuildEvalGroups(rows)})
}

func (s *API) ticker(w http.ResponseWriter, r *http.Request) {
	t := strings.ToUpper(r.PathValue("t"))
	if !tickerRe.MatchString(t) {
		writeErr(w, http.StatusBadRequest, "ticker tidak valid")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	out, err := s.st.APITicker(ctx, t)
	if err != nil {
		s.serverErr(w, "ticker", err)
		return
	}
	if len(out.Signals) == 0 && len(out.Candles) == 0 && len(out.News) == 0 {
		writeErr(w, http.StatusNotFound, "ticker tidak ditemukan")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// RunAPI menjalankan server sampai ctx selesai.
func RunAPI(ctx context.Context, st *Store, addr string) error {
	ttl := time.Duration(envInt("SE_API_TTL_HOURS", 12)) * time.Hour
	auth, err := NewAuth(os.Getenv("SE_API_USER"), os.Getenv("SE_API_PASS_HASH"), os.Getenv("SE_API_SECRET"), ttl)
	if err != nil {
		return err
	}
	sso, err := SSOFromEnv(os.Getenv("SE_API_SECRET"))
	if err != nil {
		return err
	}
	api := &API{st: st, auth: auth, sso: sso, origin: os.Getenv("SE_API_ORIGIN"), mode: getenv("SE_MODE", "log-only")}
	srv := &http.Server{
		Addr:              addr,
		Handler:           api.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 14,
	}
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = srv.Shutdown(sc)
	}()
	log.Printf("api aktif di %s (baca-saja, token wajib, cors=%q)", addr, api.origin)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
