package main

import (
	"strings"
	"testing"
)

func tc(closeP, e20, e50, rsiV, vol, avg, atrV float64) Tech {
	return Tech{Close: closeP, EMA20: e20, EMA50: e50, RSI14: rsiV, Volume: int64(vol), AvgVol20: avg, ATR14: atrV}
}

func TestDecide(t *testing.T) {
	th := defaultThresholds
	good := tc(105, 100, 98, 60, 1500, 1000, 2)
	cases := []struct {
		name      string
		score, w  float64
		tech      Tech
		want      string
		reasonHas string
	}{
		{"buy", 0.6, 0.7, good, "BUY", ""},
		{"overbought", 0.8, 0.7, tc(105, 100, 98, 80, 1500, 1000, 2), "NO_TRADE_OVERBOUGHT", "priced-in"},
		{"zona abu RSI 70-75", 0.8, 0.7, tc(105, 100, 98, 72, 1500, 1000, 2), "HOLD", "RSI"},
		{"volume lemah", 0.6, 0.7, tc(105, 100, 98, 60, 800, 1000, 2), "HOLD", "volume"},
		{"di bawah EMA20", 0.6, 0.7, tc(95, 100, 98, 60, 1500, 1000, 2), "HOLD", "EMA20"},
		{"tanpa ATR", 0.6, 0.7, tc(105, 100, 98, 60, 1500, 1000, 0), "HOLD", "ATR"},
		{"batas tepat 0.5", 0.5, 0.7, good, "HOLD", "netral"},
		{"sell", -0.5, 0.7, tc(90, 100, 100, 30, 1500, 1000, 2), "SELL_EXIT", ""},
		{"negatif tapi di atas EMA50", -0.5, 0.7, tc(105, 100, 98, 40, 1500, 1000, 2), "HOLD", "EMA50"},
		{"netral", 0.1, 0.7, good, "HOLD", "netral"},
		{"basi", 0.9, 0.1, good, "STALE", "segar"},
	}
	for _, c := range cases {
		d := Decide(c.score, c.tech, c.w, th)
		if d.Action != c.want {
			t.Errorf("%s: action=%s want %s (%s)", c.name, d.Action, c.want, d.Reason)
		}
		if c.reasonHas != "" && !strings.Contains(d.Reason, c.reasonHas) {
			t.Errorf("%s: alasan %q tidak memuat %q", c.name, d.Reason, c.reasonHas)
		}
	}
}

func TestBuyRiskLevels(t *testing.T) {
	d := Decide(0.6, tc(105, 100, 98, 60, 1500, 1000, 2), 0.7, defaultThresholds)
	if d.Action != "BUY" || d.Stop != 101 || d.Take != 113 || d.MaxHold != 5 {
		t.Fatalf("%+v", d)
	}
}

func TestATR(t *testing.T) {
	cs := make([]Candle, 30)
	for i := range cs {
		cs[i] = Candle{High: 102, Low: 100, Close: 101}
	}
	a, ok := atr(cs, 14)
	if !ok || !near(a, 2, 1e-9) {
		t.Fatalf("atr=%v ok=%v, want 2", a, ok)
	}
	// gap naik: TR memakai close sebelumnya
	cs[29] = Candle{High: 112, Low: 110, Close: 111}
	a2, _ := atr(cs, 14)
	if a2 <= a {
		t.Errorf("gap harus menaikkan ATR: %v <= %v", a2, a)
	}
	if _, ok := atr(cs[:14], 14); ok {
		t.Error("butuh n+1 candle")
	}
}
