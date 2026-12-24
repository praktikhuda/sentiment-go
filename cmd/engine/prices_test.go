package main

import (
	"math"
	"testing"
	"time"
)

func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

func TestEMA(t *testing.T) {
	// n=3, seed SMA(1,2,3)=2, k=0.5 -> 4*0.5+2*0.5=3 -> 5*0.5+3*0.5=4
	e, ok := ema([]float64{1, 2, 3, 4, 5}, 3)
	if !ok || !near(e, 4, 1e-9) {
		t.Fatalf("ema=%v ok=%v, want 4", e, ok)
	}
	if _, ok := ema([]float64{1, 2}, 3); ok {
		t.Error("data kurang harus ditolak")
	}
}

func TestRSI(t *testing.T) {
	up := make([]float64, 30)
	for i := range up {
		up[i] = float64(100 + i)
	}
	if r, ok := rsi(up, 14); !ok || !near(r, 100, 1e-9) {
		t.Errorf("naik terus: rsi=%v ok=%v, want 100", r, ok)
	}
	down := make([]float64, 30)
	for i := range down {
		down[i] = float64(200 - i)
	}
	if r, ok := rsi(down, 14); !ok || !near(r, 0, 1e-9) {
		t.Errorf("turun terus: rsi=%v, want 0", r)
	}
	flat := make([]float64, 30)
	for i := range flat {
		flat[i] = 100
	}
	if r, _ := rsi(flat, 14); !near(r, 50, 1e-9) {
		t.Errorf("datar: rsi=%v, want 50", r)
	}
	// zig-zag simetris +1/-1 harus mendekati 50
	zz := make([]float64, 60)
	for i := range zz {
		zz[i] = 100 + float64(i%2)
	}
	if r, _ := rsi(zz, 14); r < 40 || r > 60 {
		t.Errorf("zig-zag: rsi=%v, harus dekat 50", r)
	}
	if _, ok := rsi(up[:14], 14); ok {
		t.Error("butuh n+1 harga")
	}
}

func mkCandles(n int) []Candle {
	cs := make([]Candle, n)
	d := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range cs {
		cs[i] = Candle{Day: d.AddDate(0, 0, i), Close: float64(1000 + i), Volume: 100}
	}
	cs[n-1].Volume = 300
	return cs
}

func TestComputeTech(t *testing.T) {
	if _, err := ComputeTech(mkCandles(50)); err == nil {
		t.Error("50 candle harus ditolak")
	}
	tc, err := ComputeTech(mkCandles(120))
	if err != nil {
		t.Fatal(err)
	}
	if tc.Close != 1119 || tc.Volume != 300 || tc.Candles != 120 {
		t.Errorf("tech salah: %+v", tc)
	}
	if !near(tc.AvgVol20, 100, 1e-9) {
		t.Errorf("avgvol20 harus mengabaikan candle terakhir: %v", tc.AvgVol20)
	}
	if !(tc.EMA20 > tc.EMA50) || tc.RSI14 != 100 {
		t.Errorf("tren naik: ema20=%v ema50=%v rsi=%v", tc.EMA20, tc.EMA50, tc.RSI14)
	}
}

const sampleChart = `{"chart":{"result":[{"timestamp":[1791860400,1791946800,1792033200],
"indicators":{"quote":[{"open":[100,null,102],"high":[101,102,103],"low":[99,100,101],"close":[100.5,101,102.5],"volume":[1000,2000,3000]}]}}],"error":null}}`

func TestParseChart(t *testing.T) {
	// tiga hari bursa 13-15 Okt 2026 (10:00 WIB); "sekarang" Sabtu 17 Okt 2026 14:00 WIB
	now := time.Date(2026, 10, 17, 14, 0, 0, 0, wib)
	cs, err := parseChart([]byte(sampleChart), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Fatalf("baris null harus dilewati: dapat %d candle", len(cs))
	}
	if !cs[0].Day.Before(cs[1].Day) {
		t.Error("harus terurut naik")
	}
	if _, err := parseChart([]byte(`{"chart":{"result":null,"error":{"code":"Not Found","description":"x"}}}`), now); err == nil {
		t.Error("error Yahoo harus diteruskan")
	}
	if _, err := parseChart([]byte(`bukan json`), now); err == nil {
		t.Error("json rusak harus error")
	}
}

func TestParseChartSkipsOpenCandleToday(t *testing.T) {
	ts := time.Date(2026, 10, 16, 10, 0, 0, 0, wib).Unix()
	body := []byte(`{"chart":{"result":[{"timestamp":[` + itoa(ts) + `],"indicators":{"quote":[{"open":[100],"high":[101],"low":[99],"close":[100.5],"volume":[1000]}]}}],"error":null}}`)
	during := time.Date(2026, 10, 16, 11, 0, 0, 0, wib)
	after := time.Date(2026, 10, 16, 17, 0, 0, 0, wib)
	if cs, _ := parseChart(body, during); len(cs) != 0 {
		t.Error("candle hari ini sebelum 16:30 WIB harus dilewati")
	}
	if cs, _ := parseChart(body, after); len(cs) != 1 {
		t.Error("candle hari ini setelah 16:30 WIB harus dipakai")
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func TestLastCloseCut(t *testing.T) {
	cases := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{"sabtu", time.Date(2026, 10, 17, 14, 0, 0, 0, wib), time.Date(2026, 10, 16, 16, 30, 0, 0, wib)},
		{"minggu", time.Date(2026, 10, 18, 9, 0, 0, 0, wib), time.Date(2026, 10, 16, 16, 30, 0, 0, wib)},
		{"senin pagi", time.Date(2026, 10, 19, 8, 0, 0, 0, wib), time.Date(2026, 10, 16, 16, 30, 0, 0, wib)},
		{"senin sesudah tutup", time.Date(2026, 10, 19, 17, 0, 0, 0, wib), time.Date(2026, 10, 19, 16, 30, 0, 0, wib)},
		{"selasa siang", time.Date(2026, 10, 20, 12, 0, 0, 0, wib), time.Date(2026, 10, 19, 16, 30, 0, 0, wib)},
	}
	for _, c := range cases {
		if got := lastCloseCut(c.now); !got.Equal(c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
	// diambil Jumat 17:00 -> Sabtu belum perlu ambil lagi; diambil Jumat 15:00 -> perlu
	sat := time.Date(2026, 10, 17, 14, 0, 0, 0, wib)
	if priceFetchDue(time.Date(2026, 10, 16, 17, 0, 0, 0, wib), sat) {
		t.Error("sudah diambil setelah penutupan, tidak perlu lagi")
	}
	if !priceFetchDue(time.Date(2026, 10, 16, 15, 0, 0, 0, wib), sat) {
		t.Error("diambil sebelum penutupan, harus diambil ulang")
	}
}
