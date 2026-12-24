package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testToken = "123456789:ABCdefGHIjklMNOpqrSTUvwxYZ0123456789"

func newTestTG(base string) *TG {
	tg, _ := NewTG(testToken, "42")
	tg.base = base
	return tg
}

func TestParseFB(t *testing.T) {
	if id, l, ok := parseFB("fb:17:u"); !ok || id != 17 || l != "berguna" {
		t.Errorf("fb:17:u -> %d %q %v", id, l, ok)
	}
	if _, l, ok := parseFB("fb:5:x"); !ok || l != "tidak_relevan" {
		t.Error("kode x")
	}
	if _, l, ok := parseFB("fb:5:l"); !ok || l != "telat" {
		t.Error("kode l")
	}
	for _, bad := range []string{"", "noop", "fb:abc:u", "fb:1:z", "fb:1", "fb:1:u:extra", "xx:1:u"} {
		if _, _, ok := parseFB(bad); ok {
			t.Errorf("harus ditolak: %q", bad)
		}
	}
	if len(fbData(9223372036854775807, "u")) > 64 {
		t.Error("callback_data melebihi 64 byte")
	}
}

func TestAuthorized(t *testing.T) {
	tg := newTestTG("")
	own := &tgMessage{Chat: tgChat{42}, From: &tgUser{42}}
	if !tg.authorized(Update{Message: own}) {
		t.Error("chat sendiri harus lolos")
	}
	if tg.authorized(Update{Message: &tgMessage{Chat: tgChat{42}, From: &tgUser{7}}}) {
		t.Error("pengirim lain di chat yang sama harus ditolak")
	}
	if tg.authorized(Update{Message: &tgMessage{Chat: tgChat{-100}, From: &tgUser{42}}}) {
		t.Error("grup harus ditolak")
	}
	if tg.authorized(Update{Message: &tgMessage{Chat: tgChat{42}}}) {
		t.Error("tanpa pengirim harus ditolak")
	}
	if !tg.authorized(Update{Callback: &tgCallback{From: tgUser{42}, Message: own}}) {
		t.Error("callback sendiri harus lolos")
	}
	if tg.authorized(Update{Callback: &tgCallback{From: tgUser{7}, Message: own}}) {
		t.Error("callback orang lain harus ditolak")
	}
	if tg.authorized(Update{}) {
		t.Error("update kosong harus ditolak")
	}
}

func TestSendPayloadAndTokenRedaction(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Write([]byte(`{"ok":true,"result":{"message_id":99}}`))
	}))
	tg := newTestTG(srv.URL)
	id, err := tg.Send(context.Background(), "halo", feedbackKB(5))
	if err != nil || id != 99 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	if gotPath != "/bot"+testToken+"/sendMessage" {
		t.Errorf("path=%s", gotPath)
	}
	if gotBody["chat_id"].(float64) != 42 || gotBody["text"] != "halo" || gotBody["reply_markup"] == nil {
		t.Errorf("payload=%v", gotBody)
	}
	srv.Close() // koneksi ditolak -> url.Error memuat URL berisi token

	_, err = tg.Send(context.Background(), "halo", nil)
	if err == nil {
		t.Fatal("harus error")
	}
	if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "ABCdefGHI") {
		t.Errorf("token bocor di error: %v", err)
	}

	// kegagalan di sisi API juga tidak boleh memuat token
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"ok":false,"description":"Unauthorized ` + testToken + `"}`))
	}))
	defer bad.Close()
	_, err = newTestTG(bad.URL).Send(context.Background(), "x", nil)
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("deskripsi API bocor: %v", err)
	}
}

func TestReportDue(t *testing.T) {
	at := func(d, h, m int) time.Time { return time.Date(2026, 10, d, h, m, 0, 0, wib) } // 19 Okt 2026 = Senin
	cases := []struct {
		name string
		t    time.Time
		want bool
	}{
		{"senin 08:00", at(19, 8, 0), true},
		{"senin 07:59", at(19, 7, 59), false},
		{"jumat 10:59", at(16, 10, 59), true},
		{"senin 11:00", at(19, 11, 0), false},
		{"sabtu 09:00", at(17, 9, 0), false},
		{"minggu 09:00", at(18, 9, 0), false},
	}
	for _, c := range cases {
		if got := reportDue(c.t); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	// UTC 01:00 senin = 08:00 WIB
	if !reportDue(time.Date(2026, 10, 19, 1, 0, 0, 0, time.UTC)) {
		t.Error("harus memakai zona WIB")
	}
}

func TestIDDate(t *testing.T) {
	if got := idDate(time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)); got != "Sen 19 Okt 2026" {
		t.Errorf("got %q", got)
	}
}

func sampleRows() []SigView {
	return []SigView{
		{ID: 1, Ticker: "BREN", Model: "ag/gemini-3.8-flash-low", Action: "SELL_EXIT", Score: -0.59, ScoreH4: -0.6, EffWeight: 2.06, Events: 3,
			Tech: map[string]any{"close": 1855.0, "ema20": 2669.0, "ema50": 3021.0, "rsi14": 16.1, "vol_ratio": 3.95}},
		{ID: 2, Ticker: "BREN", Model: "kr/claude-sonnet-5.5", Action: "HOLD", Score: -0.15},
		{ID: 3, Ticker: "ACES", Model: "ag/gemini-3.8-flash-low", Action: "HOLD", Score: 0.32},
	}
}

func TestBuildReport(t *testing.T) {
	rep := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	sig := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	sum, alerts := BuildReport(rep, sig, sampleRows(), "ag/gemini-3.8-flash-low", "log-only", "a1+s1+v2", nil)
	if len(alerts) != 1 || alerts[0].SignalID != 1 {
		t.Fatalf("alerts=%v", alerts)
	}
	for _, want := range []string{"Sen 19 Okt 2026", "Jum 16 Okt 2026", "log-only", "SELL_EXIT 1", "HOLD 1", "claude-sonnet-5.5", "Tidak ada berita baru", "bukan rekomendasi"} {
		if !strings.Contains(sum, want) {
			t.Errorf("ringkasan tidak memuat %q:\n%s", want, sum)
		}
	}
	for _, want := range []string{"SELL_EXIT BREN", "1855", "Pembanding claude-sonnet-5.5: HOLD", "bukan rekomendasi"} {
		if !strings.Contains(alerts[0].Text, want) {
			t.Errorf("alert tidak memuat %q:\n%s", want, alerts[0].Text)
		}
	}
	if strings.Contains(sum, "⚠️") {
		t.Error("jarak 3 hari (akhir pekan) tidak boleh memicu peringatan")
	}
	sum2, _ := BuildReport(rep, sig, sampleRows(), "ag/gemini-3.8-flash-low", "log-only", "c", []string{"• BBCA +0.10 (1 berita baru, 1 peristiwa): judul"})
	if !strings.Contains(sum2, "• BBCA +0.10") || strings.Contains(sum2, "Tidak ada berita baru") {
		t.Errorf("bagian berita semalam salah:\n%s", sum2)
	}
}

func TestBuildReportEmptyAndStale(t *testing.T) {
	rep := time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)
	sum, alerts := BuildReport(rep, time.Time{}, nil, "m", "log-only", "c", nil)
	if len(alerts) != 0 || !strings.Contains(sum, "Belum ada sinyal") {
		t.Errorf("kosong: %s", sum)
	}
	old := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	sum, _ = BuildReport(rep, old, sampleRows(), "ag/gemini-3.8-flash-low", "log-only", "c", nil)
	if !strings.Contains(sum, "10 hari lalu") {
		t.Errorf("harus memperingatkan sinyal basi:\n%s", sum)
	}
}

func TestBuildReportCapsAlerts(t *testing.T) {
	var rows []SigView
	for i := 0; i < 12; i++ {
		rows = append(rows, SigView{ID: int64(i + 1), Ticker: string(rune('A'+i)) + "XXX", Model: "m", Action: "SELL_EXIT", Score: -0.5 - float64(i)/100})
	}
	d := time.Date(2026, 10, 19, 0, 0, 0, 0, time.UTC)
	sum, alerts := BuildReport(d, d, rows, "m", "log-only", "c", nil)
	if len(alerts) != maxAlerts || !strings.Contains(sum, "4 lainnya") {
		t.Errorf("alerts=%d\n%s", len(alerts), sum)
	}
	if alerts[0].SignalID != 12 {
		t.Errorf("harus urut |skor| terbesar dulu: %d", alerts[0].SignalID)
	}
}

func TestClipText(t *testing.T) {
	long := strings.Repeat("é", tgMaxText+500)
	if got := clipText(long); len([]rune(got)) > tgMaxText+20 || !strings.Contains(got, "dipotong") {
		t.Error("teks panjang harus dipotong")
	}
	if clipText("pendek") != "pendek" {
		t.Error("teks pendek tidak boleh berubah")
	}
}

func TestHelpMentionsEval(t *testing.T) {
	if !strings.Contains(helpText, "/eval") {
		t.Error("helpText harus memuat /eval")
	}
}
