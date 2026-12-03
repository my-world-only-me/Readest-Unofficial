package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// AI embeddings.
//
// The client's semantic search embeds text through `/api/ai/embed` rather than
// calling a provider directly (services/ai/providers/ProxiedGatewayEmbedding.ts),
// so a self-hosted deployment needs this route for AI search to work at all.
//
// Same rules as /api/ai/chat: unconfigured is a clear 503, the caller's key wins
// over the server's, and the provider is reached over the OpenAI-compatible
// protocol so any gateway works without code changes.

// embedRequest is the body the client posts.
//
// `single` is a hint, not a different shape: with one text the client reads
// `embedding`, otherwise `embeddings`. Both are returned for one text so either
// branch works.
type embedRequest struct {
	Texts  []string `json:"texts"`
	Single bool     `json:"single"`
	APIKey string   `json:"apiKey"`
	Model  string   `json:"model"`
}

// AIEmbed serves POST /api/ai/embed.
func AIEmbed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if strings.TrimSpace(services.AIBaseURL) == "" {
		writeServiceError(w, &notConfiguredError{"AI search"})
		return
	}
	var body embedRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	texts := make([]string, 0, len(body.Texts))
	for _, t := range body.Texts {
		if strings.TrimSpace(t) != "" {
			texts = append(texts, t)
		}
	}
	if len(texts) == 0 {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "texts is required")
		return
	}

	key := strings.TrimSpace(body.APIKey)
	if key == "" {
		key = strings.TrimSpace(services.AIAPIKey)
	}
	model := strings.TrimSpace(body.Model)
	if model == "" {
		model = strings.TrimSpace(services.AIEmbedModel)
	}
	if model == "" {
		// A common default; the operator can override with AI_EMBED_MODEL.
		model = "text-embedding-3-small"
	}

	payload, _ := json.Marshal(map[string]interface{}{
		"model": model,
		"input": texts,
	})
	ctx, cancel := contextWithTimeout(r, services.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		embedEndpoint(services.AIBaseURL), bytes.NewReader(payload))
	if err != nil {
		writeServiceError(w, nil)
		return
	}
	req.Header.Set("Content-Type", "application/json")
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
		writeAPIError(w, http.StatusBadGateway, "SERVER",
			"the embedding provider rejected the request ("+http.StatusText(resp.StatusCode)+")")
		return
	}

	var doc struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
			// Some gateways answer in the older text-embedding shape.
			Index int `json:"index"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&doc); err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "the embedding provider returned an unreadable response")
		return
	}

	embeddings := make([][]float64, 0, len(doc.Data))
	for _, d := range doc.Data {
		embeddings = append(embeddings, d.Embedding)
	}
	out := map[string]interface{}{"embeddings": embeddings}
	// One text: also expose it under `embedding`, which is what the client reads
	// when `single` is set.
	if len(embeddings) == 1 {
		out["embedding"] = embeddings[0]
	}
	writeJSON(w, out)
}

// embedEndpoint normalises the base URL to the embeddings path, accepting the
// same three shapes as aiEndpoint.
func embedEndpoint(base string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(b, "/embeddings") {
		return b
	}
	if !strings.HasSuffix(b, "/v1") {
		b += "/v1"
	}
	return b + "/embeddings"
}
