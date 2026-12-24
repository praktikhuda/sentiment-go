package main

import (
	"strings"
	"testing"
	"time"
)

func f(x float64) *float64 { return &x }

func TestAggregateHitAndExcess(t *testing.T) {
	rows := []EvalRow{
		{Model: "m", Config: "c1", Action: "BUY", Ret: [3]*float64{f(0.02), nil, nil}, Bench: [3]*float64{f(0.01), nil, nil}, Feedback: "useful"},
		{Model: "m", Config: "c1", Action: "BUY", Ret: [3]*float64{f(-0.01), nil, nil}, Bench: [3]*float64{f(-0.02), nil, nil}},
		{Model: "m", Config: "c1", Action: "SELL_EXIT", Ret: [3]*float64{f(-0.03), nil, nil}, Bench: [3]*float64{f(0.0), nil, nil}},
		{Model: "m", Config: "c1", Action: "HOLD", Ret: [3]*float64{f(0.05), nil, nil}},
	}
	a := Aggregate(rows)
	buy := a[evalKey{"m", "c1", "BUY"}]
	if buy.N != 2 || buy.Ns[0] != 2 || buy.Hits[0] != 1 || buy.BeatIHSG[0] != 2 || buy.Feedback["useful"] != 1 {
		t.Fatalf("BUY salah: %+v", buy)
	}
	sell := a[evalKey{"m", "c1", "SELL_EXIT"}]
	if sell.Hits[0] != 1 || sell.BeatIHSG[0] != 1 {
		t.Fatalf("SELL_EXIT harus hit saat harga turun: %+v", sell)
	}
	if a[evalKey{"m", "c1", "HOLD"}].Hits[0] != 0 {
		t.Fatal("aksi non-tindakan tidak boleh dihitung hit")
	}
}

func TestFormatEvalEmptyAndPending(t *testing.T) {
	if !strings.Contains(FormatEval(nil, time.Now(), 7), "Belum ada sinyal") {
		t.Fatal("kosong harus dilaporkan")
	}
	out := FormatEval([]EvalRow{{Model: "m", Config: "c", Action: "BUY"}}, time.Now(), 7)
	if !strings.Contains(out, "belum ada return terisi") {
		t.Fatalf("return kosong harus ditandai: %s", out)
	}
}

func TestMedian(t *testing.T) {
	if median([]float64{3, 1, 2}) != 2 || median([]float64{1, 2, 3, 4}) != 2.5 || median(nil) != 0 {
		t.Fatal("median salah")
	}
}
