package main

import "testing"

func TestParseVerdict(t *testing.T) {
	good := `{"ticker":"BBCA","relevance_score":0.7,"sentiment_score":-0.1,"confidence":0.5,"catalyst_type":"corporate_action","time_horizon":"short_term","summary_reasoning":"x"}`
	cases := []struct {
		name, in string
		wantErr  bool
	}{
		{"murni", good, false},
		{"berpagar", "```json\n" + good + "\n```", false},
		{"ada prosa", "Berikut hasilnya: " + good + " semoga membantu", false},
		{"bukan json", "maaf saya tidak bisa", true},
		{"skor di luar rentang", `{"relevance_score":1.5,"sentiment_score":0,"confidence":0.5,"catalyst_type":"macro","time_horizon":"intraday"}`, true},
		{"skor hilang", `{"relevance_score":0.5,"confidence":0.5,"catalyst_type":"macro","time_horizon":"intraday"}`, true},
		{"enum salah", `{"relevance_score":0.5,"sentiment_score":0,"confidence":0.5,"catalyst_type":"gosip","time_horizon":"intraday"}`, true},
	}
	for _, c := range cases {
		v, err := parseVerdict(c.in)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err=%v wantErr=%v", c.name, err, c.wantErr)
		}
		if err == nil && (v.Relevance != 0.7 && c.name != "skor di luar rentang" && v.Relevance == 0) {
			t.Errorf("%s: nilai tidak terbaca", c.name)
		}
	}
}

func TestParseCompletion(t *testing.T) {
	plain := `{"choices":[{"message":{"content":"halo"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`
	sse := "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"ha\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n"
	for name, in := range map[string]string{"json": plain, "sse": sse} {
		txt, pt, ct, err := parseCompletion([]byte(in))
		if err != nil || txt != "halo" || pt != 10 || ct != 2 {
			t.Errorf("%s: txt=%q pt=%d ct=%d err=%v", name, txt, pt, ct, err)
		}
	}
}

func TestMatcher(t *testing.T) {
	m, err := loadMatcher()
	if err != nil {
		t.Fatal(err)
	}
	has := func(text, tk string) bool {
		for _, x := range m.Match(text) {
			if x == tk {
				return true
			}
		}
		return false
	}
	if !has("Saham BBCA naik", "BBCA") || !has("rumor akuisisi bank central asia", "BBCA") {
		t.Error("harus cocok: kode kapital dan nama perusahaan")
	}
	if has("bbca naik", "BBCA") {
		t.Error("kode huruf kecil tidak boleh cocok")
	}
	if has("BBCAX melonjak", "BBCA") {
		t.Error("kata menempel tidak boleh cocok")
	}
}
