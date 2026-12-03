package proxy

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"
)

// Share landing page.
//
// The share URL handed to a recipient is `https://host/s/<token>`, which is a
// *page*, not an API route. Without this handler that URL 404s — the link is
// well formed and completely useless, which is exactly what happened before this
// existed.
//
// The page is deliberately plain: it is opened by someone with no account, often
// on a phone, and its only job is to say what the book is, offer the download,
// and get out of the way. No scripts, no external assets — a share link should
// not phone home or leak its token to a third party through a CDN.

// sharePage is the template for the landing page.
var sharePage = template.Must(template.New("share").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex">
<title>{{.Title}} — Shared book</title>
<style>
  :root { color-scheme: light dark; }
  body { font-family: system-ui, -apple-system, "Segoe UI", sans-serif;
         margin: 0; padding: 2rem 1rem; display: flex; justify-content: center; }
  main { max-width: 32rem; width: 100%; }
  .card { border: 1px solid color-mix(in srgb, currentColor 18%, transparent);
          border-radius: 12px; padding: 1.5rem; }
  h1 { font-size: 1.35rem; margin: 0 0 .35rem; line-height: 1.25; }
  .meta { opacity: .7; font-size: .9rem; margin-bottom: 1.25rem; }
  .btn { display: block; text-align: center; text-decoration: none;
         padding: .85rem 1rem; border-radius: 8px; font-weight: 600;
         background: #0d9488; color: #fff; }
  .btn:active { opacity: .85; }
  .note { font-size: .8rem; opacity: .65; margin-top: 1rem; line-height: 1.5; }
  .expired { color: #b91c1c; font-weight: 600; }
</style>
</head>
<body>
<main>
  <div class="card">
    <h1>{{.Title}}</h1>
    <div class="meta">{{.Meta}}</div>
    {{if .DownloadURL}}
      <a class="btn" href="{{.DownloadURL}}" rel="nofollow">Download</a>
      <div class="note">Link expires {{.Expires}}. Shared from a self-hosted Readest server.</div>
    {{else}}
      <div class="expired">{{.Error}}</div>
    {{end}}
  </div>
</main>
</body>
</html>
`))

// sharePageData feeds the template.
type sharePageData struct {
	Title       string
	Meta        string
	DownloadURL string
	Expires     string
	Error       string
}

// ShareLanding serves GET /s/<token>.
func (s *ShareStore) ShareLanding(w http.ResponseWriter, r *http.Request) {
	token := strings.Trim(strings.TrimPrefix(r.URL.Path, "/s/"), "/")
	if token == "" {
		http.NotFound(w, r)
		return
	}
	rec, ok := s.lookup(token)
	if !ok {
		// A revoked or expired share and a made-up token look identical on
		// purpose: distinguishing them would confirm that a token once existed.
		renderSharePage(w, http.StatusNotFound, sharePageData{
			Title: "Link unavailable",
			Error: "This share link has expired or was revoked.",
		})
		return
	}

	data := sharePageData{
		Title:   rec.Title,
		Expires: rec.ExpiresAt.Local().Format("2 Jan 2006 15:04"),
	}
	bits := []string{}
	if rec.Author != "" {
		bits = append(bits, rec.Author)
	}
	if rec.Format != "" {
		bits = append(bits, strings.ToUpper(rec.Format))
	}
	if rec.Size > 0 {
		bits = append(bits, humanSize(rec.Size))
	}
	data.Meta = strings.Join(bits, " · ")
	if data.Title == "" {
		data.Title = "Shared book"
	}

	// Resolve the real key rather than a guess: the client sends no filename, and
	// the naming rule depends on the backend that wrote the object.
	if s.signer != nil {
		if key, found := s.resolveKey(r.Context(), bookFileKeys(rec.UserID, rec.BookHash, rec.Title, rec.Format)); found {
			if url, ok := s.signer(rec.UserID, key, http.MethodGet); ok {
				data.DownloadURL = url
			}
		}
	}
	if data.DownloadURL == "" {
		data.Error = "The file for this share is no longer available."
	}
	// Count the visit, which is what the owner's list shows as "downloads".
	s.mu.Lock()
	rec.Downloads++
	s.mu.Unlock()

	renderSharePage(w, http.StatusOK, data)
}

// renderSharePage writes the page.
func renderSharePage(w http.ResponseWriter, status int, data sharePageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// A share link is private: never index it, never leak it via Referer when the
	// recipient downloads.
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	// The template escapes everything, so a title containing markup is inert.
	_ = sharePage.Execute(w, data)
}

// humanSize renders a byte count for the page.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	// One decimal is enough for a size hint.
	whole := n / div
	frac := (n % div) * 10 / div
	return strconv.FormatInt(whole, 10) + "." + strconv.FormatInt(frac, 10) + " " + string("KMGT"[exp]) + "B"
}
