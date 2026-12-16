package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/66Ronghua99/Hydra/internal/hub/store"
)

const (
	defaultHTTPTimeout = 8 * time.Second
	maxDiscardBytes    = 4096
)

var headerSanitizer = strings.NewReplacer("\r", "", "\n", "")

// Dispatcher delivers transient push notifications to configured providers
// without persisting notification payloads to Hub storage.
type Dispatcher struct {
	store  *store.Store
	client *http.Client
}

// NewDispatcher creates a Dispatcher backed by st and an optional HTTP client.
func NewDispatcher(st *store.Store, client *http.Client) *Dispatcher {
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	return &Dispatcher{store: st, client: client}
}

type ntfyConfig struct {
	Endpoint string `json:"endpoint"`
	Token    string `json:"token,omitempty"`
}

type barkConfig struct {
	Endpoint string `json:"endpoint"`
}

type webhookConfig struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

type notificationPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
}

// Send fans out a transient notification to all enabled notifiers.
// Notification title, body, and URL stay strictly in memory and are never persisted.
func (d *Dispatcher) Send(ctx context.Context, title, body, clickURL string) {
	if d == nil || d.store == nil || d.client == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	notifiers, err := d.store.ListEnabledNotifiers()
	if err != nil {
		return
	}
	for _, n := range notifiers {
		switch n.Kind {
		case "ntfy":
			d.sendNtfy(ctx, n.ConfigJSON, title, body, clickURL)
		case "bark":
			d.sendBark(ctx, n.ConfigJSON, title, body, clickURL)
		case "webhook":
			d.sendWebhook(ctx, n.ConfigJSON, title, body, clickURL)
		}
	}
}

func (d *Dispatcher) sendNtfy(ctx context.Context, cfgJSON, title, body, clickURL string) {
	var cfg ntfyConfig
	if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
		return
	}
	endpoint, ok := validateTargetURL(cfg.Endpoint)
	if !ok {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Title", sanitizeHeaderValue(title))
	if cleanClick := sanitizeHeaderValue(clickURL); cleanClick != "" {
		req.Header.Set("Click", cleanClick)
	}
	if cleanToken := sanitizeHeaderValue(strings.TrimSpace(cfg.Token)); cleanToken != "" {
		req.Header.Set("Authorization", "Bearer "+cleanToken)
	}
	d.do(req)
}

func (d *Dispatcher) sendBark(ctx context.Context, cfgJSON, title, body, clickURL string) {
	var cfg barkConfig
	if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
		return
	}
	endpoint, ok := validateTargetURL(cfg.Endpoint)
	if !ok {
		return
	}
	payload, err := json.Marshal(notificationPayload{
		Title: title,
		Body:  body,
		URL:   clickURL,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	d.do(req)
}

func (d *Dispatcher) sendWebhook(ctx context.Context, cfgJSON, title, body, clickURL string) {
	var cfg webhookConfig
	if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
		return
	}
	targetURL, ok := validateTargetURL(cfg.URL)
	if !ok {
		return
	}
	payload, err := json.Marshal(notificationPayload{
		Title: title,
		Body:  body,
		URL:   clickURL,
	})
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range cfg.Headers {
		key := strings.TrimSpace(k)
		if key == "" || strings.ContainsAny(key, "\r\n") {
			continue
		}
		req.Header.Set(key, sanitizeHeaderValue(v))
	}
	d.do(req)
}

func (d *Dispatcher) do(req *http.Request) {
	resp, err := d.client.Do(req)
	if err != nil {
		return
	}
	if resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDiscardBytes))
		_ = resp.Body.Close()
	}
}

func validateTargetURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return "", false
	}
	return trimmed, true
}

func sanitizeHeaderValue(v string) string {
	return headerSanitizer.Replace(v)
}
