package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// promptVersion naik setiap prompt diubah, supaya hasil tiap versi bisa dibandingkan.
const promptVersion = "v2"

const systemPrompt = `Role: Quantitative Financial Analyst for the Indonesian stock market (IDX).
Task: Evaluate the financial impact of the provided news on the given ticker ONLY.
Constraint: Strict JSON output only. No prose, no markdown fences.
Rules for relevance_score:
- 0.8 to 1.0: the news is directly about this company (its results, corporate action, legal case, operations).
- 0.4 to 0.7: the company is one of several main subjects of the news.
- At most 0.3: the ticker is only mentioned in passing or inside a list (market roundup, top losers, valuation table), or the news is about a commodity price or a whole sector rather than the company itself.
- At most 0.2: routine PR, CSR, or events with no financial effect.
Rules for sentiment_score: effect on THIS ticker's share price, -1.0 (strongly bearish) to +1.0 (strongly bullish). Use 0 when there is no clear effect.
confidence: 0.0 to 1.0, your certainty in sentiment_score.
summary_reasoning: write in Indonesian, maximum 2 sentences.
JSON schema:
{"ticker":"string","relevance_score":float,"sentiment_score":float,"confidence":float,"catalyst_type":"earnings|corporate_action|legal_regulatory|macro|operational","time_horizon":"intraday|short_term|long_term","summary_reasoning":"string"}`

var (
	catalysts = map[string]bool{"earnings": true, "corporate_action": true, "legal_regulatory": true, "macro": true, "operational": true}
	horizons  = map[string]bool{"intraday": true, "short_term": true, "long_term": true}
)

// Verdict = hasil Agent 2 yang sudah tervalidasi.
type Verdict struct {
	Relevance, Sentiment, Confidence float64
	Catalyst, Horizon, Reasoning     string
}

type verdictIn struct {
	Relevance  *float64 `json:"relevance_score"`
	Sentiment  *float64 `json:"sentiment_score"`
	Confidence *float64 `json:"confidence"`
	Catalyst   string   `json:"catalyst_type"`
	Horizon    string   `json:"time_horizon"`
	Reasoning  string   `json:"summary_reasoning"`
}

// parseVerdict mengambil objek JSON dari teks model lalu memvalidasi rentang dan enum.
func parseVerdict(text string) (*Verdict, error) {
	t := strings.TrimSpace(text)
	i, j := strings.Index(t, "{"), strings.LastIndex(t, "}")
	if i < 0 || j < i {
		return nil, errors.New("tidak ada objek JSON")
	}
	var in verdictIn
	if err := json.Unmarshal([]byte(t[i:j+1]), &in); err != nil {
		return nil, err
	}
	if in.Relevance == nil || in.Sentiment == nil || in.Confidence == nil {
		return nil, errors.New("skor wajib hilang")
	}
	if *in.Relevance < 0 || *in.Relevance > 1 || *in.Confidence < 0 || *in.Confidence > 1 || *in.Sentiment < -1 || *in.Sentiment > 1 {
		return nil, errors.New("skor di luar rentang")
	}
	if !catalysts[in.Catalyst] || !horizons[in.Horizon] {
		return nil, fmt.Errorf("enum tidak valid: %q / %q", in.Catalyst, in.Horizon)
	}
	r := []rune(in.Reasoning)
	if len(r) > 500 {
		in.Reasoning = string(r[:500])
	}
	return &Verdict{*in.Relevance, *in.Sentiment, *in.Confidence, in.Catalyst, in.Horizon, in.Reasoning}, nil
}

type chunk struct {
	Choices []struct {
		Message *struct {
			Content string `json:"content"`
		} `json:"message"`
		Delta *struct {
			Content string `json:"content"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	} `json:"usage"`
}

// parseCompletion menerima JSON biasa atau SSE ("data: {...}") karena router kadang membalas SSE.
func parseCompletion(raw []byte) (text string, pt, ct int, err error) {
	raw = bytes.TrimSpace(raw)
	add := func(b []byte) error {
		var c chunk
		if err := json.Unmarshal(b, &c); err != nil {
			return err
		}
		if c.Usage != nil {
			pt, ct = c.Usage.Prompt, c.Usage.Completion
		}
		for _, ch := range c.Choices {
			if ch.Message != nil {
				text += ch.Message.Content
			}
			if ch.Delta != nil {
				text += ch.Delta.Content
			}
		}
		return nil
	}
	if !bytes.HasPrefix(raw, []byte("data:")) {
		err = add(raw)
		return
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(line[5:])
		if len(payload) == 0 || string(payload) == "[DONE]" {
			continue
		}
		if err = add(payload); err != nil {
			return
		}
	}
	return
}

type LLMClient struct {
	base, key string
	http      *http.Client
}

func NewLLM(base, key string) *LLMClient {
	return &LLMClient{base: strings.TrimRight(base, "/"), key: key, http: &http.Client{}}
}

func (c *LLMClient) Complete(ctx context.Context, model, user string) (text string, pt, ct int, err error) {
	body, _ := json.Marshal(map[string]any{
		"model": model, "temperature": 0, "max_tokens": 1500, "stream": false,
		"messages": []map[string]string{{"role": "system", "content": systemPrompt}, {"role": "user", "content": user}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// User-Agent bawaan Go ditolak gateway (403, error code 1010).
	req.Header.Set("User-Agent", "curl/8.5.0")
	resp, err := c.http.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return
	}
	if resp.StatusCode != http.StatusOK {
		s := string(raw)
		if len(s) > 120 {
			s = s[:120]
		}
		err = fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(s))
		return
	}
	return parseCompletion(raw)
}
