// Package ssoclient adalah klien OIDC kecil untuk SSO (sso.praktik.web.id):
// PKCE, tukar code, refresh (dengan dedupe), dan verifikasi JWT EdDSA lewat JWKS.
// Hanya memakai stdlib.
package ssoclient

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	keyTTL   = 10 * time.Minute
	fetchGap = 30 * time.Second
	graceTTL = 10 * time.Second
	skew     = 5 * time.Second
	maxBody  = 64 << 10
	maxToken = 8192
	scope    = "openid profile email offline_access"
)

var (
	ErrInvalidToken = errors.New("token SSO tidak valid")
	ErrUpstream     = errors.New("SSO tidak dapat dihubungi")
	ErrFlow         = errors.New("state alur login tidak valid")
)

// OAuthError adalah balasan error dari endpoint token SSO.
type OAuthError struct {
	Code   string
	Status int
}

func (e *OAuthError) Error() string {
	return fmt.Sprintf("sso menolak permintaan: %s (%d)", e.Code, e.Status)
}

func IsInvalidGrant(err error) bool {
	var oe *OAuthError
	return errors.As(err, &oe) && oe.Code == "invalid_grant"
}

type Config struct {
	Issuer       string // nilai klaim iss, juga alamat publik untuk redirect browser
	BaseURL      string // alamat server-ke-server (mis. http://sso:3000); default = Issuer
	ClientID     string
	ClientSecret string
	RedirectURI  string
	HTTP         *http.Client
	Now          func() time.Time
}

type Tokens struct {
	AccessToken  string `json:"access_token"`
	IDToken      string `json:"id_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
}

type Claims map[string]any

func (c Claims) Str(k string) string { s, _ := c[k].(string); return s }

type call struct {
	done chan struct{}
	tok  *Tokens
	err  error
}

type graceEntry struct {
	tok   *Tokens
	until time.Time
}

type Client struct {
	cfg Config

	kmu       sync.Mutex
	keys      map[string]ed25519.PublicKey
	keysAt    time.Time
	lastFetch time.Time

	rmu      sync.Mutex
	inflight map[string]*call
	grace    map[string]graceEntry
}

func New(cfg Config) (*Client, error) {
	cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.BaseURL == "" {
		cfg.BaseURL = cfg.Issuer
	}
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURI == "" {
		return nil, errors.New("konfigurasi SSO tidak lengkap")
	}
	if !strings.HasPrefix(cfg.Issuer, "https://") && !strings.HasPrefix(cfg.Issuer, "http://localhost") && !strings.HasPrefix(cfg.Issuer, "http://127.0.0.1") {
		return nil, errors.New("SSO_ISSUER harus https")
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Client{cfg: cfg, keys: map[string]ed25519.PublicKey{}, inflight: map[string]*call{}, grace: map[string]graceEntry{}}, nil
}

func (c *Client) Issuer() string { return c.cfg.Issuer }

func (c *Client) now() time.Time {
	if c.cfg.Now != nil {
		return c.cfg.Now()
	}
	return time.Now()
}

func b64e(b []byte) string          { return base64.RawURLEncoding.EncodeToString(b) }
func b64d(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

// Rand menghasilkan string acak url-safe dari n byte.
func Rand(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand gagal: " + err.Error())
	}
	return b64e(b)
}

// NewPKCE menghasilkan code_verifier dan code_challenge (S256).
func NewPKCE() (verifier, challenge string) {
	verifier = Rand(48)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, b64e(sum[:])
}

func (c *Client) AuthorizeURL(state, nonce, challenge string) string {
	q := url.Values{
		"response_type": {"code"}, "client_id": {c.cfg.ClientID}, "redirect_uri": {c.cfg.RedirectURI},
		"scope": {scope}, "state": {state}, "nonce": {nonce},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	return c.cfg.Issuer + "/authorize?" + q.Encode()
}

func (c *Client) EndSessionURL(idTokenHint, postLogout, state string) string {
	q := url.Values{"id_token_hint": {idTokenHint}, "post_logout_redirect_uri": {postLogout}}
	if state != "" {
		q.Set("state", state)
	}
	return c.cfg.Issuer + "/logout?" + q.Encode()
}

// ---------- token endpoint ----------

func (c *Client) tokenRequest(ctx context.Context, form url.Values) (*Tokens, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, ErrUpstream
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(c.cfg.ClientID), url.QueryEscape(c.cfg.ClientSecret))
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return nil, ErrUpstream
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error == "" {
			return nil, ErrUpstream
		}
		return nil, &OAuthError{Code: e.Error, Status: resp.StatusCode}
	}
	var t Tokens
	if json.Unmarshal(body, &t) != nil || t.AccessToken == "" {
		return nil, ErrUpstream
	}
	return &t, nil
}

func (c *Client) Exchange(ctx context.Context, code, verifier string) (*Tokens, error) {
	return c.tokenRequest(ctx, url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {c.cfg.RedirectURI},
	})
}

// Refresh menukar refresh token. Permintaan bersamaan dengan token yang sama digabung menjadi satu
// panggilan ke SSO, dan hasilnya disimpan singkat (graceTTL). Tanpa ini, dua tab/request paralel
// akan memakai token yang sama dua kali dan SSO menganggapnya pencurian (seluruh sesi dicabut).
func (c *Client) Refresh(ctx context.Context, rt string) (*Tokens, error) {
	sum := sha256.Sum256([]byte(rt))
	key := hex.EncodeToString(sum[:])

	c.rmu.Lock()
	now := c.now()
	for k, g := range c.grace {
		if now.After(g.until) {
			delete(c.grace, k)
		}
	}
	if g, ok := c.grace[key]; ok {
		c.rmu.Unlock()
		return g.tok, nil
	}
	if cl, ok := c.inflight[key]; ok {
		c.rmu.Unlock()
		select {
		case <-cl.done:
			return cl.tok, cl.err
		case <-ctx.Done():
			return nil, ErrUpstream
		}
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[key] = cl
	c.rmu.Unlock()

	// Konteks terpisah agar pembatalan request pertama tidak menggagalkan peminta lain.
	uctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tok, err := c.tokenRequest(uctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}})

	c.rmu.Lock()
	delete(c.inflight, key)
	if err == nil {
		c.grace[key] = graceEntry{tok: tok, until: c.now().Add(graceTTL)}
	}
	cl.tok, cl.err = tok, err
	c.rmu.Unlock()
	close(cl.done)
	return tok, err
}

// ---------- JWKS & verifikasi ----------

func (c *Client) fetchKeys(ctx context.Context) error {
	fctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(fctx, http.MethodGet, c.cfg.BaseURL+"/jwks", nil)
	if err != nil {
		return ErrUpstream
	}
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return ErrUpstream
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ErrUpstream
	}
	var set struct {
		Keys []struct {
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Kid string `json:"kid"`
		} `json:"keys"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&set) != nil {
		return ErrUpstream
	}
	fresh := map[string]ed25519.PublicKey{}
	for _, k := range set.Keys {
		raw, err := b64d(k.X)
		if k.Kty == "OKP" && k.Crv == "Ed25519" && k.Kid != "" && err == nil && len(raw) == ed25519.PublicKeySize {
			fresh[k.Kid] = ed25519.PublicKey(raw)
		}
	}
	c.keys, c.keysAt = fresh, c.now()
	return nil
}

// keyFor mengambil public key per kid. Key tak dikenal hanya memicu pengambilan ulang JWKS
// paling sering sekali per fetchGap. Jika SSO tidak bisa dihubungi, key lama tetap dipakai.
func (c *Client) keyFor(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	c.kmu.Lock()
	defer c.kmu.Unlock()
	now := c.now()
	if k, ok := c.keys[kid]; ok && now.Sub(c.keysAt) < keyTTL {
		return k, nil
	}
	if !c.lastFetch.IsZero() && now.Sub(c.lastFetch) < fetchGap {
		if k, ok := c.keys[kid]; ok {
			return k, nil
		}
		return nil, ErrInvalidToken
	}
	c.lastFetch = now
	if err := c.fetchKeys(ctx); err != nil {
		if k, ok := c.keys[kid]; ok {
			return k, nil
		}
		return nil, err
	}
	if k, ok := c.keys[kid]; ok {
		return k, nil
	}
	return nil, ErrInvalidToken
}

// LooksLikeSSO: true bila header JWT memakai alg EdDSA (token SSO). Token HS256 lama tidak.
func LooksLikeSSO(token string) bool {
	i := strings.IndexByte(token, '.')
	if i <= 0 || len(token) > maxToken {
		return false
	}
	hb, err := b64d(token[:i])
	if err != nil {
		return false
	}
	var h struct {
		Alg string `json:"alg"`
	}
	return json.Unmarshal(hb, &h) == nil && h.Alg == "EdDSA"
}

func (c *Client) verify(ctx context.Context, token, use string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(token) > maxToken || len(parts) != 3 {
		return nil, ErrInvalidToken
	}
	hb, err := b64d(parts[0])
	if err != nil {
		return nil, ErrInvalidToken
	}
	var h struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(hb, &h) != nil || h.Alg != "EdDSA" || h.Kid == "" {
		return nil, ErrInvalidToken
	}
	pub, err := c.keyFor(ctx, h.Kid)
	if err != nil {
		return nil, ErrInvalidToken
	}
	sig, err := b64d(parts[2])
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(parts[0]+"."+parts[1]), sig) {
		return nil, ErrInvalidToken
	}
	pb, err := b64d(parts[1])
	if err != nil {
		return nil, ErrInvalidToken
	}
	var cl Claims
	if json.Unmarshal(pb, &cl) != nil {
		return nil, ErrInvalidToken
	}
	if cl.Str("iss") != c.cfg.Issuer || cl.Str("token_use") != use || !audOK(cl["aud"], c.cfg.ClientID) {
		return nil, ErrInvalidToken
	}
	exp, ok := cl["exp"].(float64)
	if !ok || c.now().After(time.Unix(int64(exp), 0).Add(skew)) {
		return nil, ErrInvalidToken
	}
	return cl, nil
}

func audOK(v any, want string) bool {
	switch a := v.(type) {
	case string:
		return a == want
	case []any:
		for _, x := range a {
			if s, _ := x.(string); s == want {
				return true
			}
		}
	}
	return false
}

// VerifyAccess memeriksa access token (tanda tangan, iss, aud, exp, token_use=access).
func (c *Client) VerifyAccess(ctx context.Context, token string) (Claims, error) {
	return c.verify(ctx, token, "access")
}

// VerifyID memeriksa id_token dan mencocokkan nonce.
func (c *Client) VerifyID(ctx context.Context, token, nonce string) (Claims, error) {
	cl, err := c.verify(ctx, token, "id")
	if err != nil {
		return nil, err
	}
	if nonce == "" || !hmac.Equal([]byte(cl.Str("nonce")), []byte(nonce)) {
		return nil, ErrInvalidToken
	}
	return cl, nil
}

// ---------- state alur login (cookie sso_flow) ----------

type Flow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Exp      int64  `json:"e"`
}

func flowMAC(secret []byte, payload string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("sso_flow:" + payload))
	return b64e(m.Sum(nil))
}

func SignFlow(secret []byte, f Flow) string {
	b, _ := json.Marshal(f)
	p := b64e(b)
	return p + "." + flowMAC(secret, p)
}

func ParseFlow(secret []byte, s string, now time.Time) (Flow, error) {
	var f Flow
	i := strings.IndexByte(s, '.')
	if i <= 0 || len(s) > 1024 {
		return f, ErrFlow
	}
	p, mac := s[:i], s[i+1:]
	if !hmac.Equal([]byte(mac), []byte(flowMAC(secret, p))) {
		return f, ErrFlow
	}
	b, err := b64d(p)
	if err != nil || json.Unmarshal(b, &f) != nil || f.State == "" || f.Nonce == "" || f.Verifier == "" || now.Unix() > f.Exp {
		return Flow{}, ErrFlow
	}
	return f, nil
}
