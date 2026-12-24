package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sentiment-engine/cmd/ssoclient"
)

type fakeIdP struct {
	srv  *httptest.Server
	priv ed25519.PrivateKey
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f := &fakeIdP{priv: priv}
	mux := http.NewServeMux()
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "OKP", "crv": "Ed25519", "kid": "k1", "x": base64.RawURLEncoding.EncodeToString(pub)}}})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) token(use, aud, sub string, exp time.Time) string {
	e := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	in := e(map[string]string{"alg": "EdDSA", "typ": "JWT", "kid": "k1"}) + "." +
		e(map[string]any{"iss": f.srv.URL, "sub": sub, "aud": aud, "token_use": use, "exp": exp.Unix()})
	return in + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(f.priv, []byte(in)))
}

func newSSOServer(t *testing.T, allowed []string) (*httptest.Server, *fakeIdP, *Auth) {
	t.Helper()
	idp := newFakeIdP(t)
	if allowed == nil {
		allowed = []string{"u1"} // allowlist wajib; sub "u1" dipakai token uji
	}
	sso, err := NewSSO(SSOConfig{
		Issuer: idp.srv.URL, ClientID: "sentiment-web", ClientSecret: "rahasia",
		RedirectURI: "https://web.example/api/v1/auth/sso/callback", AppURL: "https://web.example",
		Secret: []byte(testSecret), AllowedSubs: allowed,
	})
	if err != nil {
		t.Fatal(err)
	}
	a := newTestAuth(t)
	api := &API{auth: a, sso: sso, mode: "log-only"}
	ts := httptest.NewServer(api.routes())
	t.Cleanup(ts.Close)
	return ts, idp, a
}

func get(t *testing.T, ts *httptest.Server, path string, mod func(*http.Request)) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
	if mod != nil {
		mod(req)
	}
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func withCookie(v string) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: cookieAccess, Value: v}) }
}

func TestSSOCookieValidDiterima(t *testing.T) {
	ts, idp, _ := newSSOServer(t, nil)
	tok := idp.token("access", "sentiment-web", "u1", time.Now().Add(time.Minute))
	if res := get(t, ts, "/api/v1/me", withCookie(tok)); res.StatusCode != 200 {
		t.Fatalf("cookie SSO valid harus 200, dapat %d", res.StatusCode)
	}
}

func TestSSOCookieDitolak(t *testing.T) {
	ts, idp, _ := newSSOServer(t, nil)
	future := time.Now().Add(time.Minute)
	cases := map[string]string{
		"aud salah":          idp.token("access", "app-lain", "u1", future),
		"token_use id":       idp.token("id", "sentiment-web", "u1", future),
		"kedaluwarsa":        idp.token("access", "sentiment-web", "u1", time.Now().Add(-time.Hour)),
		"sampah":             "bukan.jwt.sama-sekali",
		"tanpa tanda tangan": strings.Join(strings.Split(idp.token("access", "sentiment-web", "u1", future), ".")[:2], ".") + ".",
	}
	for name, tok := range cases {
		if res := get(t, ts, "/api/v1/summary", withCookie(tok)); res.StatusCode != 401 {
			t.Errorf("%s harus 401, dapat %d", name, res.StatusCode)
		}
	}
	if res := get(t, ts, "/api/v1/summary", nil); res.StatusCode != 401 {
		t.Errorf("tanpa kredensial harus 401, dapat %d", res.StatusCode)
	}
}

func TestSSODaftarIzin(t *testing.T) {
	ts, idp, _ := newSSOServer(t, []string{"u-diizinkan"})
	future := time.Now().Add(time.Minute)
	if res := get(t, ts, "/api/v1/me", withCookie(idp.token("access", "sentiment-web", "u-lain", future))); res.StatusCode != 401 {
		t.Fatalf("sub di luar daftar izin harus 401, dapat %d", res.StatusCode)
	}
	if res := get(t, ts, "/api/v1/me", withCookie(idp.token("access", "sentiment-web", "u-diizinkan", future))); res.StatusCode != 200 {
		t.Fatalf("sub dalam daftar izin harus 200, dapat %d", res.StatusCode)
	}
}

func TestBearerLokalTetapJalan(t *testing.T) {
	ts, _, a := newSSOServer(t, nil)
	tok, _ := a.issue()
	res := get(t, ts, "/api/v1/me", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) })
	if res.StatusCode != 200 {
		t.Fatalf("Bearer lokal harus tetap 200, dapat %d", res.StatusCode)
	}
	var out map[string]string
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out["via"] != "local" {
		t.Fatalf("via harus local, dapat %q", out["via"])
	}
}

func TestSSOLoginRedirectDanCookieFlow(t *testing.T) {
	ts, idp, _ := newSSOServer(t, nil)
	res := get(t, ts, ssoBase+"/login", nil)
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("login harus 303, dapat %d", res.StatusCode)
	}
	loc := res.Header.Get("Location")
	for _, want := range []string{idp.srv.URL + "/authorize?", "client_id=sentiment-web", "code_challenge_method=S256", "state=", "nonce="} {
		if !strings.Contains(loc, want) {
			t.Errorf("Location tanpa %q: %s", want, loc)
		}
	}
	var flow *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == cookieFlow {
			flow = c
		}
	}
	if flow == nil || !flow.HttpOnly || !flow.Secure || flow.Path != ssoBase {
		t.Fatalf("cookie alur harus HttpOnly, Secure, Path %s: %+v", ssoBase, flow)
	}
}

func TestSSOCallbackStateSalah(t *testing.T) {
	ts, _, _ := newSSOServer(t, nil)
	f := ssoclient.Flow{State: "benar", Nonce: "n", Verifier: "v", Exp: time.Now().Add(time.Minute).Unix()}
	signed := ssoclient.SignFlow([]byte(testSecret), f)
	cases := map[string]func(*http.Request){
		"tanpa cookie": nil,
		"state beda": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: cookieFlow, Value: signed})
		},
		"cookie dipalsukan": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: cookieFlow, Value: signed + "x"})
		},
	}
	for name, mod := range cases {
		res := get(t, ts, ssoBase+"/callback?code=abc&state=salah", mod)
		if res.StatusCode != http.StatusSeeOther || !strings.Contains(res.Header.Get("Location"), "/login?error=state") {
			t.Errorf("%s harus redirect ke /login?error=state, dapat %d %s", name, res.StatusCode, res.Header.Get("Location"))
		}
	}
	if res := get(t, ts, ssoBase+"/callback?error=access_denied", nil); !strings.Contains(res.Header.Get("Location"), "error=no_access") {
		t.Errorf("access_denied harus no_access, dapat %s", res.Header.Get("Location"))
	}
}

func TestSSOLogoutLintasSitusDitolak(t *testing.T) {
	ts, _, _ := newSSOServer(t, nil)
	res := get(t, ts, ssoBase+"/logout", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") })
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("logout lintas situs harus 403, dapat %d", res.StatusCode)
	}
	res = get(t, ts, ssoBase+"/logout", nil)
	if res.StatusCode != http.StatusSeeOther || !strings.HasSuffix(res.Header.Get("Location"), "/login") {
		t.Fatalf("logout tanpa id token harus ke /login, dapat %d %s", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestSSOMatiRuteTidakAda(t *testing.T) {
	a := newTestAuth(t)
	ts := httptest.NewServer((&API{auth: a, mode: "log-only"}).routes())
	t.Cleanup(ts.Close)
	if res := get(t, ts, ssoBase+"/login", nil); res.StatusCode != 404 {
		t.Fatalf("SSO mati harus 404, dapat %d", res.StatusCode)
	}
	idp := newFakeIdP(t)
	tok := idp.token("access", "sentiment-web", "u1", time.Now().Add(time.Minute))
	if res := get(t, ts, "/api/v1/me", withCookie(tok)); res.StatusCode != 401 {
		t.Fatalf("cookie SSO tanpa SSO aktif harus 401, dapat %d", res.StatusCode)
	}
}

func TestNewSSOValidasi(t *testing.T) {
	base := SSOConfig{Issuer: "https://sso.example", ClientID: "a", ClientSecret: "b", RedirectURI: "https://x/cb", AppURL: "https://x", Secret: []byte(testSecret), AllowedSubs: []string{"u1"}}
	if _, err := NewSSO(base); err != nil {
		t.Fatalf("konfigurasi sah ditolak: %v", err)
	}
	bad := base
	bad.Secret = []byte("pendek")
	if _, err := NewSSO(bad); err == nil {
		t.Error("secret pendek harus ditolak")
	}
	bad = base
	bad.AppURL = "http://x.example"
	if _, err := NewSSO(bad); err == nil {
		t.Error("app url http non-localhost harus ditolak")
	}
	for name, subs := range map[string][]string{"nil": nil, "kosong": {}, "spasi dan koma": strings.Split(" , ,", ",")} {
		bad = base
		bad.AllowedSubs = subs
		if _, err := NewSSO(bad); err == nil {
			t.Errorf("allowlist %s harus ditolak (fail-closed)", name)
		}
	}
	bad = base
	bad.ClientSecret = ""
	if _, err := NewSSO(bad); err == nil {
		t.Error("tanpa client secret harus ditolak")
	}
}
