package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	edge "github.com/wujunwei928/edge-tts-go/edge_tts"
)

// wordBoundariesHeader carries per-word timing back to the client. The client
// reads this header to drive word highlighting while the audio plays; without
// it, highlighting falls back to time interpolation.
const wordBoundariesHeader = "X-TTS-Word-Boundaries"

// ttsRequest is the body the client posts (libs/edgeTTS.ts): OpenAI-style
// field names, `speed` as a multiplier.
type ttsRequest struct {
	Input string  `json:"input"`
	Voice string  `json:"voice"`
	Speed float64 `json:"speed"`
	Rate  float64 `json:"rate"`
	Lang  string  `json:"lang"`
	// The pre-alignment shape; still accepted so older builds keep working.
	Text   string `json:"text"`
	Pitch  string `json:"pitch"`
	Volume string `json:"volume"`
	SSML   string `json:"ssml"`
}

// EdgeTTS proxies Microsoft Edge's speech service.
//
// It mirrors the official route's contract: POST {input, voice, speed} → audio
// bytes, and GET → the voice catalogue. The previous shape ({text, voice,
// rate}) meant every request from a current client failed validation.
func EdgeTTS(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		voices, err := edge.ListVoices("")
		if err != nil {
			writeAPIError(w, http.StatusBadGateway, "SERVER", "voice catalogue unavailable")
			return
		}
		out := make([]map[string]interface{}, 0, len(voices))
		for _, v := range voices {
			out = append(out, map[string]interface{}{
				"id":           v.ShortName,
				"name":         v.ShortName,
				"display_name": v.FriendlyName,
				"locale":       v.Locale,
				"gender":       v.Gender,
			})
		}
		writeJSON(w, out)
	case http.MethodPost:
		synthesize(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func synthesize(w http.ResponseWriter, r *http.Request) {
	var body ttsRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", "invalid JSON body")
		return
	}
	text := strings.TrimSpace(body.Input)
	if text == "" {
		text = strings.TrimSpace(body.Text)
	}
	if text == "" && body.SSML == "" {
		writeAPIError(w, http.StatusBadRequest, "VALIDATION", `missing "input"`)
		return
	}
	voice := strings.TrimSpace(body.Voice)
	if voice == "" {
		voice = "en-US-AriaNeural"
	}
	lang := strings.TrimSpace(body.Lang)
	if lang == "" {
		lang = langFromVoice(voice)
	}

	opts := []edge.CommunicateOption{edge.SetVoice(voice)}
	// `speed` (0.25–4.0, OpenAI scale) maps onto Edge's 0.5–2.0 rate, exactly
	// as the official route does. `rate` is already an Edge multiplier.
	rate := body.Rate
	if rate == 0 && body.Speed != 0 {
		rate = mapSpeedToRate(body.Speed)
	}
	if rate != 0 {
		opts = append(opts, edge.SetRate(fmt.Sprintf("%+.0f%%", (rate-1)*100)))
	}
	if body.Pitch != "" {
		opts = append(opts, edge.SetPitch(body.Pitch))
	}
	if body.Volume != "" {
		opts = append(opts, edge.SetVolume(body.Volume))
	}

	var (
		c   *edge.Communicate
		err error
	)
	if body.SSML != "" {
		c, err = edge.NewCommunicate(body.SSML, append(opts, edge.SetOutputFormat("webm"))...)
	} else {
		c, err = edge.NewCommunicate(text, opts...)
	}
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "speech synthesiser unavailable")
		return
	}
	audio, err := c.Stream()
	if err != nil {
		writeAPIError(w, http.StatusBadGateway, "SERVER", "speech synthesis failed")
		return
	}

	ct := c.GetContentType()
	if ct == "" {
		ct = "audio/mpeg"
	}
	w.Header().Set("Content-Type", ct)
	// Length is known once the clip is buffered, so the client gets a proper
	// Content-Length instead of a chunked stream it cannot pre-size.
	w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
	if lang != "" {
		w.Header().Set("X-TTS-Lang", lang)
	}
	// No boundaries are emitted yet: the field stays absent rather than wrong,
	// and the client falls back to its interpolation.
	if b := serializeBoundaries(nil); b != "" {
		w.Header().Set(wordBoundariesHeader, b)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audio)
}

// mapSpeedToRate maps an OpenAI-style speed multiplier onto Edge's rate
// multiplier, matching the official route's two-segment linear mapping.
func mapSpeedToRate(speed float64) float64 {
	clamped := speed
	if clamped < 0.25 {
		clamped = 0.25
	}
	if clamped > 4.0 {
		clamped = 4.0
	}
	if clamped <= 1.0 {
		return 0.5 + ((clamped-0.25)/(1.0-0.25))*(1.0-0.5)
	}
	return 1.0 + ((clamped-1.0)/(4.0-1.0))*(2.0-1.0)
}

// langFromVoice derives "en-US" from a voice id such as "en-US-AriaNeural".
func langFromVoice(voice string) string {
	parts := strings.SplitN(voice, "-", 3)
	if len(parts) < 2 {
		return "en-US"
	}
	return parts[0] + "-" + parts[1]
}

// serializeBoundaries encodes word boundaries for the response header. Values
// must be ASCII, so the JSON is percent-encoded.
func serializeBoundaries(boundaries []map[string]interface{}) string {
	if len(boundaries) == 0 {
		return ""
	}
	raw, err := json.Marshal(boundaries)
	if err != nil {
		return ""
	}
	var sb strings.Builder
	for _, b := range raw {
		sb.WriteString(fmt.Sprintf("%%%02X", b))
	}
	return sb.String()
}
