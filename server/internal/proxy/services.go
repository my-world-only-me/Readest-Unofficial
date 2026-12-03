package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Optional external services: AI chat, Readest Voice TTS, Azure translate.
//
// None of these can work without a provider, and each needs a credential the
// operator may or may not have. The contract every handler in this file keeps:
//
//   - Unconfigured is a clear 503 with a reason, never a silent failure and never
//     a fake success. A user who sees "not configured" can ask the operator; a
//     user who sees an empty reply cannot tell what broke.
//   - When configured, the provider is reached with an OpenAI-compatible request,
//     so any gateway (official API, a local vLLM, an aggregator) works without
//     code changes.
//   - A key supplied by the caller wins over the server's own. That is what lets
//     one deployment serve several people who each bring their own account,
//     while still offering a shared key as the default.

// serviceConfig is the runtime configuration for the optional integrations.
type ServiceConfig struct {
	AIBaseURL string
	AIAPIKey  string
	AIModel   string
	// AIEmbedModel overrides the embedding model; empty uses
	// text-embedding-3-small.
	AIEmbedModel string
	TTSStreamURL string
	TTSJobsURL   string
	TTSAPIKey    string
	AzureKey     string
	AzureRegion  string
	// TranslationFixedQuota is the daily translation-character allowance applied to
	// every account. 0 falls back to the per-plan table.
	//
	// It reads the same variable upstream documents, but the value is enforced
	// HERE, not read by the client: the client's TRANSLATION_FIXED_QUOTA is a
	// value in its own process, so a server-side limit has to be counted
	// server-side to mean anything.
	TranslationFixedQuota int64
	RequestTimeout        time.Duration
}

var services = ServiceConfig{RequestTimeout: 120 * time.Second}

// ConfigureServices installs the configuration. Called once from main.
func ConfigureServices(c ServiceConfig) {
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = 120 * time.Second
	}
	services = c
}

// serviceClient is the shared outbound client. Streaming needs no overall
// timeout (a long answer would be cut off), so the deadline is per request.
var serviceClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	},
}

// errNotConfigured is returned when a provider has no address.
type notConfiguredError struct{ what string }

func (e *notConfiguredError) Error() string { return e.what + " is not configured on this server" }

// writeServiceError maps the sentinel errors to the status the client expects.
func writeServiceError(w http.ResponseWriter, err error) {
	var nc *notConfiguredError
	if errors.As(err, &nc) {
		writeAPIError(w, http.StatusServiceUnavailable, "SERVER", nc.Error())
		return
	}
	writeAPIError(w, http.StatusBadGateway, "SERVER", "the upstream service failed")
}

// chatRequest is the body both AI adapters send.
//
// `apiKey` is optional and per-request: the client lets a user store their own
// key, and the server's key is the fallback.
type chatRequest struct {
	Messages []chatMessage `json:"messages"`
	System   string        `json:"system"`
	APIKey   string        `json:"apiKey"`
	Model    string        `json:"model"`
	// Temperature and MaxTokens are passed through when present.
	Temperature *float64 `json:"temperature,omitempty"`
	MaxTokens   *int     `json:"max_tokens,omitempty"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// AIChat serves POST /api/ai/chat.
//
// The response is streamed as plain text chunks (the adapters read the body as a
// stream), so the client can start rendering before the model finishes.
func AIChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if strings.TrimSpace(services.AIBaseURL) == "" {
		writeServiceError(w, &notConfiguredError{"AI assistance"})
		return
	}
	var body chatRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	if len(body.Messages) == 0 {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "messages is required")
		return
	}

	model := strings.TrimSpace(body.Model)
	if model == "" {
		model = strings.TrimSpace(services.AIModel)
	}
	if model == "" {
		model = "gpt-4o-mini"
	}
	key := strings.TrimSpace(body.APIKey)
	if key == "" {
		key = strings.TrimSpace(services.AIAPIKey)
	}

	// A system prompt is a leading system message, which is what every
	// OpenAI-compatible endpoint expects.
	msgs := make([]chatMessage, 0, len(body.Messages)+1)
	if s := strings.TrimSpace(body.System); s != "" {
		msgs = append(msgs, chatMessage{Role: "system", Content: s})
	}
	msgs = append(msgs, body.Messages...)

	payload := map[string]interface{}{
		"model":    model,
		"messages": msgs,
		"stream":   true,
	}
	if body.Temperature != nil {
		payload["temperature"] = *body.Temperature
	}
	if body.MaxTokens != nil {
		payload["max_tokens"] = *body.MaxTokens
	}
	raw, _ := json.Marshal(payload)

	ctx, cancel := contextWithTimeout(r, services.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, aiEndpoint(services.AIBaseURL), strings.NewReader(string(raw)))
	if err != nil {
		writeServiceError(w, nil)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := serviceClient.Do(req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		// Surface the provider's status without echoing its body: it can contain
		// the account id or a quota message meant for the owner.
		writeAPIError(w, http.StatusBadGateway, "SERVER",
			"the AI provider rejected the request ("+http.StatusText(resp.StatusCode)+")")
		return
	}

	// The adapters consume the body as a token stream, so the SSE framing is
	// unwrapped here rather than in the client.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	streamOpenAIText(resp.Body, w, flusher)
}

// aiEndpoint normalises the base URL to the chat-completions path.
//
// Operators paste all of `https://api.openai.com`, `.../v1` and the full endpoint;
// accepting all three removes a class of setup mistakes.
func aiEndpoint(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(b, "/chat/completions") {
		return b
	}
	if !strings.HasSuffix(b, "/v1") {
		b += "/v1"
	}
	return b + "/chat/completions"
}

// streamOpenAIText reads the provider's SSE stream and writes the text deltas.
func streamOpenAIText(body io.Reader, w io.Writer, flusher http.Flusher) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			return
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				// Some gateways answer in the non-streaming shape even when asked
				// to stream; accepting both avoids silently empty replies.
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		for _, c := range chunk.Choices {
			text := c.Delta.Content
			if text == "" {
				text = c.Message.Content
			}
			if text == "" {
				continue
			}
			_, _ = io.WriteString(w, text)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

// contextWithTimeout bounds an outbound call without cutting a long stream: the
// deadline applies to the whole exchange, which is what a hung provider needs.
func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		d = 120 * time.Second
	}
	return context.WithTimeout(r.Context(), d)
}
