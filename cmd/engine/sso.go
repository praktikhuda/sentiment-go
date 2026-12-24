package main

// Integrasi SSO (OIDC Authorization Code + PKCE) untuk dashboard sentimen.
// Pola BFF seperti clip-hub: browser tidak pernah memegang secret, sesi berupa cookie HttpOnly
// yang dipasang API. Login lokal (SE_API_USER) tetap hidup selama masa transisi.

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"sentiment-engine/cmd/ssoclient"
)

const (
	ssoBase       = "/api/v1/auth/sso"
	cookieAccess  = "se_access"
	cookieRefresh = "se_refresh"
	cookieIDT     = "se_idt"
	cookieFlow    = "se_flow"
	cookieWho     = "se_who"
	ssoSessionTTL = 7 * 24 * time.Hour
	ssoFlowTTL    = 10 * time.Minute
)

type SSOConfig struct {
	Issuer       string
	InternalURL  string
	ClientID     string
	ClientSecret string
	RedirectURI  string
	AppURL       string
	Secret       []byte   // penanda tangan cookie alur login (HMAC)
	AllowedSubs  []string // WAJIB diisi: hanya sub di daftar ini yang boleh masuk (fail-closed)
}

type SSO struct {
	cl      *ssoclient.Client
	appURL  string
	secret  []byte
	secure  bool
	allowed map[string]bool
}

func NewSSO(cfg SSOConfig) (*SSO, error) {
	if len(cfg.Secret) < 32 {
		return nil, errors.New("SE_API_SECRET minimal 32 karakter untuk menandatangani state login SSO")
	}
	app := strings.TrimRight(cfg.AppURL, "/")
	local := strings.HasPrefix(app, "http://localhost") || strings.HasPrefix(app, "http://127.0.0.1")
	if !strings.HasPrefix(app, "https://") && !local {
		return nil, errors.New("SE_SSO_APP_URL harus https")
	}
	cl, err := ssoclient.New(ssoclient.Config{
		Issuer: cfg.Issuer, BaseURL: cfg.InternalURL, ClientID: cfg.ClientID,
		ClientSecret: cfg.ClientSecret, RedirectURI: cfg.RedirectURI,
	})
	if err != nil {
		return nil, errors.New("konfigurasi SSO tidak lengkap (cek SE_SSO_ISSUER, SE_SSO_CLIENT_ID, SE_SSO_CLIENT_SECRET, SE_SSO_REDIRECT_URI)")
	}
	s := &SSO{cl: cl, appURL: app, secret: cfg.Secret, secure: strings.HasPrefix(app, "https://"), allowed: map[string]bool{}}
	for _, sub := range cfg.AllowedSubs {
		if sub = strings.TrimSpace(sub); sub != "" {
			s.allowed[sub] = true
		}
	}
	if len(s.allowed) == 0 {
		return nil, errors.New("SE_SSO_ALLOWED_SUBS wajib diisi (minimal satu sub) saat SSO aktif")
	}
	return s, nil
}

// SSOFromEnv mengembalikan nil bila SE_SSO_ENABLED bukan "true" (perilaku lama utuh).
func SSOFromEnv(apiSecret string) (*SSO, error) {
	if os.Getenv("SE_SSO_ENABLED") != "true" {
		return nil, nil
	}
	return NewSSO(SSOConfig{
		Issuer:       getenv("SE_SSO_ISSUER", "https://sso.praktik.web.id"),
		InternalURL:  os.Getenv("SE_SSO_INTERNAL_URL"),
		ClientID:     getenv("SE_SSO_CLIENT_ID", "sentiment-web"),
		ClientSecret: os.Getenv("SE_SSO_CLIENT_SECRET"),
		RedirectURI:  getenv("SE_SSO_REDIRECT_URI", "https://sentimen.praktik.web.id/api/v1/auth/sso/callback"),
		AppURL:       getenv("SE_SSO_APP_URL", "https://sentimen.praktik.web.id"),
		Secret:       []byte(apiSecret),
		AllowedSubs:  strings.Split(os.Getenv("SE_SSO_ALLOWED_SUBS"), ","),
	})
}

func (s *SSO) allow(sub string) bool {
	return sub != "" && s.allowed[sub]
}

func (s *SSO) set(w http.ResponseWriter, name, val, path string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: val, Path: path, MaxAge: int(ttl.Seconds()),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
}

func (s *SSO) clear(w http.ResponseWriter, name, path string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: path, MaxAge: -1,
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode})
}

func (s *SSO) setSession(w http.ResponseWriter, t *ssoclient.Tokens, email string) {
	s.set(w, cookieAccess, t.AccessToken, "/api/v1/", ssoSessionTTL)
	s.set(w, cookieRefresh, t.RefreshToken, ssoBase+"/refresh", ssoSessionTTL)
	if t.IDToken != "" {
		s.set(w, cookieIDT, t.IDToken, ssoBase+"/logout", ssoSessionTTL)
	}
	if email != "" && len(email) <= 254 && !strings.ContainsAny(email, "\r\n;,\" ") {
		s.set(w, cookieWho, email, "/api/v1/me", ssoSessionTTL) // hanya label tampilan, bukan dasar otorisasi
	}
}

func (s *SSO) clearSession(w http.ResponseWriter) {
	s.clear(w, cookieAccess, "/api/v1/")
	s.clear(w, cookieRefresh, ssoBase+"/refresh")
	s.clear(w, cookieIDT, ssoBase+"/logout")
	s.clear(w, cookieWho, "/api/v1/me")
	s.clear(w, cookieFlow, ssoBase)
}

func (s *SSO) subFromRequest(r *http.Request) (string, bool) {
	c, err := r.Cookie(cookieAccess)
	if err != nil || c.Value == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	cl, err := s.cl.VerifyAccess(ctx, c.Value)
	if err != nil {
		return "", false
	}
	sub := cl.Str("sub")
	return sub, s.allow(sub)
}

func (s *SSO) login(w http.ResponseWriter, r *http.Request) {
	verifier, challenge := ssoclient.NewPKCE()
	f := ssoclient.Flow{State: ssoclient.Rand(24), Nonce: ssoclient.Rand(24), Verifier: verifier, Exp: time.Now().Add(ssoFlowTTL).Unix()}
	s.set(w, cookieFlow, ssoclient.SignFlow(s.secret, f), ssoBase, ssoFlowTTL)
	http.Redirect(w, r, s.cl.AuthorizeURL(f.State, f.Nonce, challenge), http.StatusSeeOther)
}

func (s *SSO) callback(w http.ResponseWriter, r *http.Request) {
	fail := func(reason string) {
		s.clear(w, cookieFlow, ssoBase)
		http.Redirect(w, r, s.appURL+"/login?error="+reason, http.StatusSeeOther)
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			fail("no_access")
		} else {
			fail("sso")
		}
		return
	}
	fc, err := r.Cookie(cookieFlow)
	if err != nil {
		fail("state")
		return
	}
	flow, err := ssoclient.ParseFlow(s.secret, fc.Value, time.Now())
	state := q.Get("state")
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(flow.State)) != 1 {
		fail("state")
		return
	}
	if iss := q.Get("iss"); iss != "" && iss != s.cl.Issuer() {
		fail("state")
		return
	}
	code := q.Get("code")
	if code == "" {
		fail("sso")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tok, err := s.cl.Exchange(ctx, code, flow.Verifier)
	if err != nil {
		log.Printf("[warn] sso: tukar code gagal: %v", err)
		fail("sso")
		return
	}
	idc, err := s.cl.VerifyID(ctx, tok.IDToken, flow.Nonce)
	if err != nil || idc.Str("sub") == "" {
		log.Printf("[warn] sso: id_token tidak valid")
		fail("sso")
		return
	}
	if !s.allow(idc.Str("sub")) {
		log.Printf("[warn] sso: akun di luar daftar izin ditolak")
		fail("no_access")
		return
	}
	s.clear(w, cookieFlow, ssoBase)
	s.setSession(w, tok, idc.Str("email"))
	http.Redirect(w, r, s.appURL+"/dashboard", http.StatusSeeOther)
}

func (s *SSO) refresh(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(cookieRefresh)
	if err != nil || c.Value == "" {
		writeErr(w, http.StatusUnauthorized, "sesi telah berakhir")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tok, err := s.cl.Refresh(ctx, c.Value)
	if err != nil {
		if ssoclient.IsInvalidGrant(err) {
			s.clearSession(w)
			writeErr(w, http.StatusUnauthorized, "sesi telah berakhir")
			return
		}
		log.Printf("[warn] sso: refresh gagal: %v", err)
		writeErr(w, http.StatusBadGateway, "layanan SSO tidak dapat dihubungi")
		return
	}
	who := ""
	if wc, err := r.Cookie(cookieWho); err == nil {
		who = wc.Value
	}
	s.setSession(w, tok, who)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "expires_in": tok.ExpiresIn})
}

// logout menolak permintaan lintas situs agar tautan dari situs lain tidak bisa memaksa keluar.
func (s *SSO) logout(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		writeErr(w, http.StatusForbidden, "permintaan lintas situs ditolak")
		return
	}
	idt := ""
	if c, err := r.Cookie(cookieIDT); err == nil {
		idt = c.Value
	}
	s.clearSession(w)
	target := s.appURL + "/login"
	if idt != "" {
		target = s.cl.EndSessionURL(idt, s.appURL+"/", "")
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *SSO) mount(mux *http.ServeMux) {
	mux.HandleFunc("GET "+ssoBase+"/login", s.login)
	mux.HandleFunc("GET "+ssoBase+"/callback", s.callback)
	mux.HandleFunc("POST "+ssoBase+"/refresh", s.refresh)
	mux.HandleFunc("GET "+ssoBase+"/logout", s.logout)
}

// identify menerima token lokal (Bearer) atau sesi SSO (cookie HttpOnly).
func (s *API) identify(r *http.Request) (via, who string, ok bool) {
	if tok, has := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); has && s.auth.valid(tok) {
		return "local", s.auth.user, true
	}
	if s.sso != nil {
		if sub, good := s.sso.subFromRequest(r); good {
			return "sso", sub, true
		}
	}
	return "", "", false
}

func (s *API) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := s.identify(r); !ok {
			writeErr(w, http.StatusUnauthorized, "tidak terautentikasi")
			return
		}
		next(w, r)
	}
}

func (s *API) me(w http.ResponseWriter, r *http.Request) {
	via, who, _ := s.identify(r)
	out := map[string]string{"via": via, "user": who}
	if via == "sso" {
		out["user"] = ""
		if c, err := r.Cookie(cookieWho); err == nil {
			out["user"] = c.Value
		}
	}
	writeJSON(w, http.StatusOK, out)
}
