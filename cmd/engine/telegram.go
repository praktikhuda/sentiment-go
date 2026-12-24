package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	tgBase    = "https://api.telegram.org"
	tgMaxText = 3900 // batas Telegram 4096; sisakan ruang
)

// TG = klien Bot API minimal. Token tidak pernah boleh muncul di log (lihat redact).
type TG struct {
	token string
	chat  int64
	base  string
	http  *http.Client
}

func NewTG(token, chat string) (*TG, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(chat), 10, 64)
	if err != nil {
		return nil, errors.New("SE_TELEGRAM_CHAT_ID bukan angka")
	}
	return &TG{token: strings.TrimSpace(token), chat: id, base: tgBase, http: &http.Client{Timeout: 50 * time.Second}}, nil
}

// redact membuang URL (yang memuat token) dari error jaringan Go, lalu menyensor sisa kemunculan token.
func (t *TG) redact(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return errors.New(strings.ReplaceAll(err.Error(), t.token, "***"))
}

type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

type tgChat struct {
	ID int64 `json:"id"`
}
type tgUser struct {
	ID int64 `json:"id"`
}
type tgMessage struct {
	MessageID int64   `json:"message_id"`
	Text      string  `json:"text"`
	Chat      tgChat  `json:"chat"`
	From      *tgUser `json:"from"`
}
type tgCallback struct {
	ID      string     `json:"id"`
	Data    string     `json:"data"`
	From    tgUser     `json:"from"`
	Message *tgMessage `json:"message"`
}

type Update struct {
	UpdateID int64       `json:"update_id"`
	Message  *tgMessage  `json:"message"`
	Callback *tgCallback `json:"callback_query"`
}

// authorized: hanya chat pribadi yang ID-nya sama dengan SE_TELEGRAM_CHAT_ID. Selain itu diabaikan.
func (t *TG) authorized(u Update) bool {
	switch {
	case u.Message != nil:
		return u.Message.Chat.ID == t.chat && u.Message.From != nil && u.Message.From.ID == t.chat
	case u.Callback != nil:
		return u.Callback.From.ID == t.chat && u.Callback.Message != nil && u.Callback.Message.Chat.ID == t.chat
	}
	return false
}

func clipText(s string) string {
	r := []rune(s)
	if len(r) <= tgMaxText {
		return s
	}
	return string(r[:tgMaxText]) + "\n…(dipotong)"
}

func (t *TG) call(ctx context.Context, method string, payload, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+"/bot"+t.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return t.redact(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.http.Do(req)
	if err != nil {
		return t.redact(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return t.redact(err)
	}
	var env struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("telegram %s: status %d, respons bukan JSON", method, resp.StatusCode)
	}
	if !env.OK {
		return fmt.Errorf("telegram %s: %s", method, strings.ReplaceAll(env.Description, t.token, "***"))
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

func (t *TG) Send(ctx context.Context, text string, kb [][]Button) (int64, error) {
	p := map[string]any{"chat_id": t.chat, "text": clipText(text), "disable_web_page_preview": true}
	if kb != nil {
		p["reply_markup"] = map[string]any{"inline_keyboard": kb}
	}
	var m tgMessage
	if err := t.call(ctx, "sendMessage", p, &m); err != nil {
		return 0, err
	}
	return m.MessageID, nil
}

func (t *TG) AnswerCallback(ctx context.Context, id, text string) error {
	return t.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}

// SetKeyboard mengganti tombol pada pesan (dipakai untuk menandai label yang sudah dipilih).
func (t *TG) SetKeyboard(ctx context.Context, messageID int64, kb [][]Button) error {
	return t.call(ctx, "editMessageReplyMarkup", map[string]any{
		"chat_id": t.chat, "message_id": messageID, "reply_markup": map[string]any{"inline_keyboard": kb},
	}, nil)
}
