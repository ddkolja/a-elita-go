package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// BotAPIBase — адрес Bot API; в тестах подменяется на httptest-сервер.
var BotAPIBase = "https://api.telegram.org"

var tgClient = &http.Client{Timeout: 10 * time.Second}

func tgGet(ctx context.Context, token, method string, params url.Values, out any) error {
	u := BotAPIBase + "/bot" + token + "/" + method
	if len(params) > 0 {
		u += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := tgClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram %s: http %d: %s", method, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.Unmarshal(body, out)
}

// SendMessage шлёт текст владельцу (замена services.bot.send_message в _notify_login).
// Без библиотеки: один GET, ошибки возвращаются, вызывающий их глушит.
func SendMessage(ctx context.Context, token string, chatID int64, text string) error {
	var out struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	q := url.Values{"chat_id": {strconv.FormatInt(chatID, 10)}, "text": {text}}
	if err := tgGet(ctx, token, "sendMessage", q, &out); err != nil {
		return err
	}
	if !out.OK {
		return fmt.Errorf("telegram sendMessage: %s", out.Description)
	}
	return nil
}
