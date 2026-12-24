package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testSecret = "0123456789abcdef0123456789abcdef-secret"

func newTestAuth(t *testing.T) *Auth {
	t.Helper()
	h, err := HashPassword("kata-sandi-panjang-123")
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAuth("samsul", h, testSecret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// st=nil aman untuk jalur yang ditolak sebelum menyentuh database.
func newTestServer(t *testing.T) (*httptest.Server, *Auth) {
	a := newTestAuth(t)
	api := &API{auth: a, origin: "https://web.example", mode: "log-only"}
	ts := httptest.NewServer(api.routes())
	t.Cleanup(ts.Close)
	return ts, a
}

func TestPublicLandingAndRouteIsolation(t *testing.T) {
	ts, _ := newTestServer(t)
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("landing harus publik HTML, status=%d content-type=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := string(b)
	if !strings.Contains(body, "Baca konteks pasar") || !strings.Contains(body, "bukan penasihat keuangan") {
		t.Fatal("landing harus memuat informasi produk dan batasan risiko")
	}
	resp, err = http.Get(ts.URL + "/unknown")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("rute tidak dikenal harus 404, dapat %d", resp.StatusCode)
	}
}

func TestPasswordHash(t *testing.T) {
	h, _ := HashPassword("rahasia-panjang-1")
	if strings.Contains(h, "rahasia") || strings.ContainsAny(h, "$ ") {
		t.Fatalf("format hash tidak aman: %s", h)
	}
	if !VerifyPassword("rahasia-panjang-1", h) || VerifyPassword("salah", h) || VerifyPassword("x", "sampah") {
		t.Fatal("verifikasi salah")
	}
}

func TestNewAuthValidation(t *testing.T) {
	h, _ := HashPassword("kata-sandi-panjang-123")
	if _, err := NewAuth("", h, testSecret, 0); err == nil {
		t.Fatal("user kosong harus ditolak")
	}
	if _, err := NewAuth("u", h, "pendek", 0); err == nil {
		t.Fatal("secret pendek harus ditolak")
	}
	if _, err := NewAuth("u", "bukan-hash", testSecret, 0); err == nil {
		t.Fatal("hash tidak valid harus ditolak")
	}
}

func TestTokenLifecycle(t *testing.T) {
	a := newTestAuth(t)
	tok, _ := a.issue()
	if !a.valid(tok) {
		t.Fatal("token baru harus valid")
	}
	if a.valid(tok+"x") || a.valid("a.b") || a.valid("") {
		t.Fatal("token rusak harus ditolak")
	}
	parts := strings.Split(tok, ".")
	forged := b64.EncodeToString([]byte("samsul|99999999999")) + "." + parts[1]
	if a.valid(forged) {
		t.Fatal("payload dipalsukan harus ditolak")
	}
	other := newTestAuth(t)
	other.secret = []byte("secret-lain-yang-juga-panjang-sekali")
	if other.valid(tok) {
		t.Fatal("token beda secret harus ditolak")
	}
	a.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if a.valid(tok) {
		t.Fatal("token kedaluwarsa harus ditolak")
	}
}

func TestProtectedEndpointsNeedToken(t *testing.T) {
	ts, _ := newTestServer(t)
	for _, p := range []string{"/api/v1/summary", "/api/v1/signals", "/api/v1/evaluation", "/api/v1/tickers/BREN"} {
		r, err := http.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s tanpa token harus 401, dapat %d", p, r.StatusCode)
		}
		req, _ := http.NewRequest("GET", ts.URL+p, nil)
		req.Header.Set("Authorization", "Bearer palsu.palsu")
		r, _ = http.DefaultClient.Do(req)
		r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s token palsu harus 401, dapat %d", p, r.StatusCode)
		}
	}
}

func TestHealthOpenAndHeaders(t *testing.T) {
	ts, _ := newTestServer(t)
	r, _ := http.Get(ts.URL + "/api/v1/health")
	r.Body.Close()
	if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("health/header salah: %d %v", r.StatusCode, r.Header)
	}
}

func post(t *testing.T, url, body string) *http.Response {
	r, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r
}

func TestLoginFlowAndLockout(t *testing.T) {
	ts, _ := newTestServer(t)
	if r := post(t, ts.URL+"/api/v1/login", `{"user":"samsul","password":"salah"}`); r.StatusCode != 401 {
		t.Fatalf("password salah harus 401: %d", r.StatusCode)
	}
	if r := post(t, ts.URL+"/api/v1/login", `{"user":"orang","password":"kata-sandi-panjang-123"}`); r.StatusCode != 401 {
		t.Fatalf("user salah harus 401: %d", r.StatusCode)
	}
	if r := post(t, ts.URL+"/api/v1/login", `bukan json`); r.StatusCode != 400 {
		t.Fatalf("body rusak harus 400: %d", r.StatusCode)
	}
	if r := post(t, ts.URL+"/api/v1/login", `{"user":"samsul","password":"kata-sandi-panjang-123"}`); r.StatusCode != 200 {
		t.Fatalf("kredensial benar harus 200: %d", r.StatusCode)
	}
	for i := 0; i < maxLoginFail; i++ {
		post(t, ts.URL+"/api/v1/login", `{"user":"samsul","password":"salah"}`)
	}
	if r := post(t, ts.URL+"/api/v1/login", `{"user":"samsul","password":"kata-sandi-panjang-123"}`); r.StatusCode != 429 {
		t.Fatalf("setelah banyak gagal harus 429, dapat %d", r.StatusCode)
	}
}

func TestInputValidationBeforeDB(t *testing.T) {
	ts, a := newTestServer(t)
	tok, _ := a.issue()
	get := func(p string) int {
		req, _ := http.NewRequest("GET", ts.URL+p, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	for _, p := range []string{
		"/api/v1/signals?day=bukan-tanggal",
		"/api/v1/signals?model=" + "x%27%3BDROP%20TABLE%20signal",
		"/api/v1/signals?action=BUY%20OR%201=1",
		"/api/v1/evaluation?days=0",
		"/api/v1/evaluation?days=9999",
		"/api/v1/evaluation?days=abc",
		"/api/v1/evaluation?since=bukan-tanggal",
		"/api/v1/evaluation?since=2026-10-19",
		"/api/v1/evaluation?since=2099-01-01",
		"/api/v1/tickers/bren%27--",
		"/api/v1/tickers/TERLALUPANJANGSEKALI",
	} {
		if c := get(p); c != 400 {
			t.Fatalf("%s harus 400, dapat %d", p, c)
		}
	}
}

func TestCORS(t *testing.T) {
	ts, _ := newTestServer(t)
	req, _ := http.NewRequest("OPTIONS", ts.URL+"/api/v1/summary", nil)
	req.Header.Set("Origin", "https://web.example")
	r, _ := http.DefaultClient.Do(req)
	r.Body.Close()
	if r.StatusCode != 204 || r.Header.Get("Access-Control-Allow-Origin") != "https://web.example" {
		t.Fatalf("origin yang diizinkan harus lolos: %d %v", r.StatusCode, r.Header)
	}
	req, _ = http.NewRequest("GET", ts.URL+"/api/v1/health", nil)
	req.Header.Set("Origin", "https://jahat.example")
	r, _ = http.DefaultClient.Do(req)
	r.Body.Close()
	if r.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("origin asing tidak boleh diberi header CORS")
	}
}

func TestBuildEvalGroupsMatchesAggregate(t *testing.T) {
	rows := []EvalRow{
		{Model: "m", Config: "c", Action: "BUY", Ret: [3]*float64{f(0.02), nil, nil}, Bench: [3]*float64{f(0.01), nil, nil}},
		{Model: "m", Config: "c", Action: "HOLD"},
	}
	g := BuildEvalGroups(rows)
	if len(g) != 2 || g[0].Action != "BUY" || g[0].Role != "tindakan" || g[1].Role != "pembanding" {
		t.Fatalf("grup salah: %+v", g)
	}
	h := g[0].Horizons[0]
	if h.N != 1 || h.HitRate == nil || *h.HitRate != 1 || !h.SampelKecil {
		t.Fatalf("horizon BUY salah: %+v", h)
	}
	if g[1].Horizons[0].Mean != nil || g[1].Horizons[0].N != 0 {
		t.Fatal("return kosong harus null, bukan 0")
	}
}
