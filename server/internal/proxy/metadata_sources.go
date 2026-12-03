package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Metadata search.
//
// The provider is configurable because reachability differs by deployment: a
// server in one region cannot reach Open Library at all (the request times out),
// while Google Books answers fine. Hard-coding one source made the feature look
// broken rather than misconfigured.
//
//	METADATA_PROVIDER = auto | google | openlibrary   (default: auto)
//
// `auto` tries the configured primary and falls back to the other, so a
// deployment works without the operator knowing which is reachable.
type MetadataConfig struct {
	Provider     string
	GoogleAPIKey string
}

// metadataService is the search implementation behind the handler.
type metadataService struct {
	cfg    MetadataConfig
	client *http.Client
}

func newMetadataService(cfg MetadataConfig) *metadataService {
	return &metadataService{
		cfg:    cfg,
		client: &http.Client{Timeout: 12 * time.Second},
	}
}

// metadataProvider is one upstream catalogue.
type metadataProvider struct {
	name  string
	query func(context.Context, SearchRequest) ([]MetadataResult, error)
}

func (s *metadataService) providers() []metadataProvider {
	google := metadataProvider{name: "google", query: s.queryGoogle}
	openLib := metadataProvider{name: "openlibrary", query: s.queryOpenLibrary}
	switch strings.ToLower(strings.TrimSpace(s.cfg.Provider)) {
	case "google":
		return []metadataProvider{google}
	case "openlibrary":
		return []metadataProvider{openLib}
	default: // auto
		return []metadataProvider{google, openLib}
	}
}

// search runs the providers in order and returns the first non-empty answer.
func (s *metadataService) search(ctx context.Context, req SearchRequest) ([]MetadataResult, string, error) {
	var lastErr error
	for _, p := range s.providers() {
		results, err := p.query(ctx, req)
		if err != nil {
			lastErr = err
			continue
		}
		if len(results) > 0 {
			return results, p.name, nil
		}
	}
	if lastErr != nil {
		return nil, "", lastErr
	}
	return []MetadataResult{}, "", nil
}

// queryGoogle uses the Google Books API, which needs no key for light use and is
// reachable from regions where Open Library is not.
func (s *metadataService) queryGoogle(ctx context.Context, req SearchRequest) ([]MetadataResult, error) {
	q := strings.TrimSpace(req.ISBN)
	if q == "" {
		parts := []string{}
		if t := strings.TrimSpace(req.Title); t != "" {
			parts = append(parts, "intitle:"+t)
		}
		if a := strings.TrimSpace(req.Author); a != "" {
			parts = append(parts, "inauthor:"+a)
		}
		q = strings.Join(parts, "+")
	}
	if q == "" {
		return nil, nil
	}
	params := url.Values{}
	params.Set("q", q)
	params.Set("maxResults", "20")
	params.Set("printType", "books")
	if k := strings.TrimSpace(s.cfg.GoogleAPIKey); k != "" {
		params.Set("key", k)
	}
	target := "https://www.googleapis.com/books/v1/volumes?" + params.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &metadataUpstreamError{provider: "google", status: resp.StatusCode}
	}
	var doc struct {
		Items []struct {
			VolumeInfo struct {
				Title         string   `json:"title"`
				Subtitle      string   `json:"subtitle"`
				Authors       []string `json:"authors"`
				Publisher     string   `json:"publisher"`
				PublishedDate string   `json:"publishedDate"`
				Description   string   `json:"description"`
				Language      string   `json:"language"`
				PageCount     int64    `json:"pageCount"`
				IndustryId    []struct {
					Type       string `json:"type"`
					Identifier string `json:"identifier"`
				} `json:"industryIdentifiers"`
				ImageLinks struct {
					Thumbnail string `json:"thumbnail"`
				} `json:"imageLinks"`
			} `json:"volumeInfo"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, err
	}
	out := make([]MetadataResult, 0, len(doc.Items))
	for _, item := range doc.Items {
		v := item.VolumeInfo
		title := v.Title
		if v.Subtitle != "" {
			title += ": " + v.Subtitle
		}
		r := MetadataResult{
			Title:       title,
			Authors:     v.Authors,
			Description: v.Description,
			Cover:       strings.Replace(v.ImageLinks.Thumbnail, "http://", "https://", 1),
			Publisher:   v.Publisher,
			Language:    v.Language,
			Source:      "google",
		}
		if v.PageCount > 0 {
			r.PageCount = v.PageCount
		}
		if y := yearFromDate(v.PublishedDate); y > 0 {
			r.PublishYear = y
		}
		for _, id := range v.IndustryId {
			if strings.EqualFold(id.Type, "ISBN_13") || strings.EqualFold(id.Type, "ISBN_10") {
				if r.Identifiers == nil {
					r.Identifiers = map[string]interface{}{}
				}
				r.Identifiers["isbn"] = append(asStrings(r.Identifiers["isbn"]), id.Identifier)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *metadataService) queryOpenLibrary(ctx context.Context, req SearchRequest) ([]MetadataResult, error) {
	params := url.Values{}
	switch {
	case strings.TrimSpace(req.ISBN) != "":
		params.Set("isbn", strings.TrimSpace(req.ISBN))
	case strings.TrimSpace(req.Title) != "":
		params.Set("title", strings.TrimSpace(req.Title))
		if a := strings.TrimSpace(req.Author); a != "" {
			params.Set("author", a)
		}
	}
	if l := strings.TrimSpace(req.Language); l != "" {
		params.Set("language", l)
	}
	params.Set("limit", "20")
	params.Set("fields", "title,author_name,cover_i,first_publish_year,isbn,publisher,language")

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://openlibrary.org/search.json?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, &metadataUpstreamError{provider: "openlibrary", status: resp.StatusCode}
	}
	var ol struct {
		Docs []struct {
			Title      string   `json:"title"`
			AuthorName []string `json:"author_name"`
			CoverI     int64    `json:"cover_i"`
			FirstYear  int64    `json:"first_publish_year"`
			ISBN       []string `json:"isbn"`
			Publisher  []string `json:"publisher"`
			Language   []string `json:"language"`
		} `json:"docs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ol); err != nil {
		return nil, err
	}
	out := make([]MetadataResult, 0, len(ol.Docs))
	for _, d := range ol.Docs {
		r := MetadataResult{
			Title:       d.Title,
			Authors:     d.AuthorName,
			PublishYear: d.FirstYear,
			Language:    firstOrEmpty(d.Language),
			Source:      "openlibrary",
		}
		if d.CoverI != 0 {
			r.Cover = "https://covers.openlibrary.org/b/id/" + strconv.FormatInt(d.CoverI, 10) + "-L.jpg"
		}
		if len(d.Publisher) > 0 {
			r.Publisher = d.Publisher[0]
		}
		if len(d.ISBN) > 0 {
			r.Identifiers = map[string]interface{}{"isbn": d.ISBN}
		}
		out = append(out, r)
	}
	return out, nil
}

// metadataUpstreamError names the provider that failed, so the message can say
// which one is unreachable instead of a generic failure.
type metadataUpstreamError struct {
	provider string
	status   int
}

func (e *metadataUpstreamError) Error() string {
	return e.provider + " returned " + strconv.Itoa(e.status)
}

// yearFromDate extracts a year from the ISO-ish dates Google returns.
func yearFromDate(date string) int64 {
	date = strings.TrimSpace(date)
	if len(date) < 4 {
		return 0
	}
	year, err := strconv.ParseInt(date[:4], 10, 64)
	if err != nil {
		return 0
	}
	return year
}

func asStrings(v interface{}) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	return nil
}

// metadataServiceFor is set by main so the handler has no global state.
var metadataServiceFor = func() *metadataService { return newMetadataService(MetadataConfig{}) }

// testSeam: handlers resolve their service through this indirection so a test
// can point them at a stub without a package-level variable.
var currentMetadata = &sync.RWMutex{}
var activeMetadataService *metadataService

// SetMetadataService installs the configured service.
func SetMetadataService(cfg MetadataConfig) {
	currentMetadata.Lock()
	activeMetadataService = newMetadataService(cfg)
	currentMetadata.Unlock()
}

func metadataServiceNow() *metadataService {
	currentMetadata.RLock()
	defer currentMetadata.RUnlock()
	if activeMetadataService != nil {
		return activeMetadataService
	}
	return metadataServiceFor()
}
