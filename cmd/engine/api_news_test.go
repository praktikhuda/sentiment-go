package main

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestEscapeLike(t *testing.T) {
	if got := escapeLike(`100%_a\b`); got != `100\%\_a\\b` {
		t.Fatalf("escapeLike salah: %q", got)
	}
}

func TestParseNewsQueryDefaultsAndValid(t *testing.T) {
	q, msg := ParseNewsQuery(url.Values{})
	_ = q
	if msg != "" {
		t.Fatalf("default harus valid: %s", msg)
	}
	v := url.Values{"page": {"3"}, "per": {"50"}, "source": {"cnbc_all"}, "ticker": {"bren"}, "q": {"laba bersih"}, "from": {"2026-10-01"}, "to": {"2026-10-17"}}
	q, msg = ParseNewsQuery(v)
	if msg != "" || q.Page != 3 || q.Per != 50 || q.Source != "cnbc_all" || q.Ticker != "BREN" || q.From == nil || q.To == nil {
		t.Fatalf("parse valid salah: %+v %q", q, msg)
	}
	q, _ = ParseNewsQuery(url.Values{})
	if q.Page != 1 || q.Per != newsDefaultPer {
		t.Fatalf("default salah: %+v", q)
	}
}

func TestParseNewsQueryRejects(t *testing.T) {
	bad := []url.Values{
		{"page": {"0"}}, {"page": {"1001"}}, {"page": {"x"}},
		{"per": {"0"}}, {"per": {"51"}},
		{"source": {"a b"}}, {"source": {"x';DROP"}}, {"source": {"BESAR"}},
		{"ticker": {"bren'--"}}, {"ticker": {"TERLALUPANJANGSEKALI"}},
		{"q": {strings.Repeat("a", newsMaxQ+1)}}, {"q": {"ab\x00c"}}, {"q": {"ab\nc"}},
		{"from": {"kemarin"}}, {"to": {"2026-13-40"}},
		{"from": {"2026-10-17"}, "to": {"2026-10-01"}},
	}
	for _, v := range bad {
		if _, msg := ParseNewsQuery(v); msg == "" {
			t.Fatalf("harus ditolak: %v", v)
		}
	}
}

func TestNewsEndpointAuthAndValidation(t *testing.T) {
	ts, a := newTestServer(t)
	r, err := http.Get(ts.URL + "/api/v1/news")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("/news tanpa token harus 401, dapat %d", r.StatusCode)
	}
	tok, _ := a.issue()
	for _, p := range []string{"?page=0", "?per=999", "?source=a%20b", "?ticker=x%27--", "?q=%00", "?from=bukan"} {
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/news"+p, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s harus 400, dapat %d", p, resp.StatusCode)
		}
	}
}
