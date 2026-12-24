package ssoclient

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSSO struct {
	srv        *httptest.Server
	pub        ed25519.PublicKey
	priv       ed25519.PrivateKey
	jwksHits   atomic.Int32
	refreshHit atomic.Int32
	refreshErr string
	delay      time.Duration
}

func newFake(t *testing.T) *fakeSSO {
	t.Helper()
	f := &fakeSSO{}
	f.pub, f.priv, _ = ed25519.GenerateKey(rand.Reader)
	mux := http.NewServeMux()
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		f.jwksHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "OKP", "crv": "Ed25519", "kid": "k1", "x": base64.RawURLEncoding.EncodeToString(f.pub)}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if u, p, ok := r.BasicAuth(); !ok || u != "app" || p != "rahasia" {
			w.WriteHeader(401)
			return
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			f.refreshHit.Add(1)
			time.Sleep(f.delay)
			if f.refreshErr != "" {
				w.WriteHeader(400)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": f.refreshErr})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(Tokens{AccessToken: "at-" + Rand(4), RefreshToken: "rt-" + Rand(4), ExpiresIn: 900})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSSO) client(t *testing.T) *Client {
	t.Helper()
	c, err := New(Config{Issuer: f.srv.URL, ClientID: "app", ClientSecret: "rahasia", RedirectURI: "https://app.example/cb"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fakeSSO) sign(kid, alg string, claims map[string]any) string {
	e := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	in := e(map[string]string{"alg": alg, "typ": "JWT", "kid": kid}) + "." + e(claims)
	return in + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(f.priv, []byte(in)))
}

func (f *fakeSSO) claims(use string, mod func(map[string]any)) map[string]any {
	m := map[string]any{"iss": f.srv.URL, "sub": "u1", "aud": "app", "token_use": use, "exp": time.Now().Add(10 * time.Minute).Unix(), "nonce": "n1"}
	if mod != nil {
		mod(m)
	}
	return m
}

func TestPKCE(t *testing.T) {
	v, ch := NewPKCE()
	sum := sha256.Sum256([]byte(v))
	if ch != base64.RawURLEncoding.EncodeToString(sum[:]) || len(v) < 43 || len(v) > 128 {
		t.Fatalf("PKCE tidak sesuai RFC 7636: %d", len(v))
	}
}

func TestAuthorizeURL(t *testing.T) {
	f := newFake(t)
	u := f.client(t).AuthorizeURL("st", "no", "ch")
	for _, want := range []string{"/authorize?", "client_id=app", "code_challenge_method=S256", "state=st", "nonce=no", "response_type=code"} {
		if !strings.Contains(u, want) {
			t.Errorf("URL tanpa %q: %s", want, u)
		}
	}
}

func TestNewTolakKonfigurasi(t *testing.T) {
	if _, err := New(Config{Issuer: "http://sso.example", ClientID: "a", ClientSecret: "b", RedirectURI: "c"}); err == nil {
		t.Fatal("issuer http non-localhost harus ditolak")
	}
	if _, err := New(Config{Issuer: "https://sso.example", ClientID: "a", RedirectURI: "c"}); err == nil {
		t.Fatal("tanpa secret harus ditolak")
	}
}

func TestFlow(t *testing.T) {
	sec := []byte("rahasia-flow-rahasia-flow")
	now := time.Now()
	f := Flow{State: "s", Nonce: "n", Verifier: "v", Exp: now.Add(time.Minute).Unix()}
	s := SignFlow(sec, f)
	got, err := ParseFlow(sec, s, now)
	if err != nil || got != f {
		t.Fatalf("roundtrip: %v %v", got, err)
	}
	if _, err := ParseFlow([]byte("secret-lain-secret-lain"), s, now); err == nil {
		t.Fatal("secret lain harus ditolak")
	}
	if _, err := ParseFlow(sec, "x"+s, now); err == nil {
		t.Fatal("payload diubah harus ditolak")
	}
	if _, err := ParseFlow(sec, s, now.Add(2*time.Minute)); err == nil {
		t.Fatal("kedaluwarsa harus ditolak")
	}
	for _, bad := range []string{"", "tanpa-titik", ".", strings.Repeat("a", 2000)} {
		if _, err := ParseFlow(sec, bad, now); err == nil {
			t.Errorf("%q harus ditolak", bad)
		}
	}
}

func TestVerifyAccess(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	ctx := context.Background()
	ok := f.sign("k1", "EdDSA", f.claims("access", nil))
	if cl, err := c.VerifyAccess(ctx, ok); err != nil || cl.Str("sub") != "u1" {
		t.Fatalf("token sah harus lolos: %v", err)
	}
	cases := map[string]string{
		"iss lain":        f.sign("k1", "EdDSA", f.claims("access", func(m map[string]any) { m["iss"] = "https://evil.example" })),
		"aud lain":        f.sign("k1", "EdDSA", f.claims("access", func(m map[string]any) { m["aud"] = "app-lain" })),
		"kedaluwarsa":     f.sign("k1", "EdDSA", f.claims("access", func(m map[string]any) { m["exp"] = time.Now().Add(-time.Hour).Unix() })),
		"tanpa exp":       f.sign("k1", "EdDSA", f.claims("access", func(m map[string]any) { delete(m, "exp") })),
		"id_token":        f.sign("k1", "EdDSA", f.claims("id", nil)),
		"kid asing":       f.sign("k9", "EdDSA", f.claims("access", nil)),
		"alg none":        f.sign("k1", "none", f.claims("access", nil)),
		"alg HS256":       f.sign("k1", "HS256", f.claims("access", nil)),
		"payload diubah":  strings.SplitN(ok, ".", 2)[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"admin"}`)) + "." + strings.Split(ok, ".")[2],
		"sampah":          "a.b.c",
		"kosong":          "",
		"terlalu panjang": strings.Repeat("a", maxToken+1),
	}
	for name, tok := range cases {
		if _, err := c.VerifyAccess(ctx, tok); err == nil {
			t.Errorf("%s: seharusnya ditolak", name)
		}
	}
}

func TestVerifyAudArray(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	tok := f.sign("k1", "EdDSA", f.claims("access", func(m map[string]any) { m["aud"] = []string{"lain", "app"} }))
	if _, err := c.VerifyAccess(context.Background(), tok); err != nil {
		t.Fatalf("aud array berisi client harus lolos: %v", err)
	}
}

func TestVerifyIDNonce(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	tok := f.sign("k1", "EdDSA", f.claims("id", nil))
	if _, err := c.VerifyID(context.Background(), tok, "n1"); err != nil {
		t.Fatalf("nonce cocok harus lolos: %v", err)
	}
	for _, n := range []string{"salah", ""} {
		if _, err := c.VerifyID(context.Background(), tok, n); err == nil {
			t.Errorf("nonce %q harus ditolak", n)
		}
	}
	if _, err := c.VerifyID(context.Background(), f.sign("k1", "EdDSA", f.claims("access", nil)), "n1"); err == nil {
		t.Fatal("access token tidak boleh diterima sebagai id_token")
	}
}

func TestLooksLikeSSO(t *testing.T) {
	f := newFake(t)
	if !LooksLikeSSO(f.sign("k1", "EdDSA", f.claims("access", nil))) {
		t.Fatal("EdDSA harus dikenali")
	}
	if LooksLikeSSO(f.sign("k1", "HS256", f.claims("access", nil))) || LooksLikeSSO("bukan-jwt") || LooksLikeSSO("") {
		t.Fatal("HS256/sampah bukan token SSO")
	}
}

func TestJWKSTidakDibanjiri(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	ctx := context.Background()
	_, _ = c.VerifyAccess(ctx, f.sign("k1", "EdDSA", f.claims("access", nil)))
	for i := 0; i < 20; i++ {
		_, _ = c.VerifyAccess(ctx, f.sign("kid-asing-"+Rand(3), "EdDSA", f.claims("access", nil)))
	}
	if n := f.jwksHits.Load(); n != 1 {
		t.Fatalf("JWKS hanya boleh diambil sekali dalam jendela, dapat %d", n)
	}
}

func TestRefreshSingleFlight(t *testing.T) {
	f := newFake(t)
	f.delay = 150 * time.Millisecond
	c := f.client(t)
	var wg sync.WaitGroup
	res := make([]*Tokens, 6)
	for i := range res {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tk, err := c.Refresh(context.Background(), "rt-lama")
			if err != nil {
				t.Errorf("refresh %d: %v", i, err)
				return
			}
			res[i] = tk
		}(i)
	}
	wg.Wait()
	if n := f.refreshHit.Load(); n != 1 {
		t.Fatalf("6 permintaan paralel harus jadi 1 panggilan ke SSO, dapat %d", n)
	}
	for i := range res {
		if res[i] == nil || res[i].RefreshToken != res[0].RefreshToken {
			t.Fatal("semua peminta harus menerima hasil yang sama")
		}
	}
	if _, err := c.Refresh(context.Background(), "rt-lama"); err != nil || f.refreshHit.Load() != 1 {
		t.Fatalf("pemakaian ulang dalam masa tenggang tidak boleh memanggil SSO lagi: hit=%d err=%v", f.refreshHit.Load(), err)
	}
	if _, err := c.Refresh(context.Background(), "rt-lain"); err != nil || f.refreshHit.Load() != 2 {
		t.Fatalf("token berbeda harus panggilan terpisah: hit=%d", f.refreshHit.Load())
	}
}

func TestRefreshGraceKedaluwarsa(t *testing.T) {
	f := newFake(t)
	c := f.client(t)
	base := time.Now()
	c.cfg.Now = func() time.Time { return base }
	_, _ = c.Refresh(context.Background(), "rt-x")
	c.cfg.Now = func() time.Time { return base.Add(graceTTL + time.Second) }
	_, _ = c.Refresh(context.Background(), "rt-x")
	if f.refreshHit.Load() != 2 {
		t.Fatalf("setelah masa tenggang harus memanggil SSO lagi, hit=%d", f.refreshHit.Load())
	}
}

func TestRefreshInvalidGrant(t *testing.T) {
	f := newFake(t)
	f.refreshErr = "invalid_grant"
	_, err := f.client(t).Refresh(context.Background(), "rt-x")
	if !IsInvalidGrant(err) {
		t.Fatalf("harus invalid_grant: %v", err)
	}
	if IsInvalidGrant(ErrUpstream) {
		t.Fatal("gangguan jaringan bukan invalid_grant")
	}
}

func TestExchangeClientSalah(t *testing.T) {
	f := newFake(t)
	c, _ := New(Config{Issuer: f.srv.URL, ClientID: "app", ClientSecret: "salah", RedirectURI: "https://app.example/cb"})
	if _, err := c.Exchange(context.Background(), "code", "ver"); err == nil {
		t.Fatal("secret salah harus gagal")
	}
	if tk, err := f.client(t).Exchange(context.Background(), "code", "ver"); err != nil || tk.AccessToken == "" {
		t.Fatalf("secret benar harus lolos: %v", err)
	}
}
