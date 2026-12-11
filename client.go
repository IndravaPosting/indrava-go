package indrava

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is the production API origin (without /api/v1).
const DefaultBaseURL = "https://api.indrava.net"

// Version is the version of this module.
const Version = "0.2.3"

type operation struct {
	method, path string
	query        []string
}

// Error is what the API answered when it refused or failed.
type Error struct {
	Status     int
	Code       string // the API's own: FORBIDDEN, PLAN_LIMIT_REACHED, ...
	Message    string
	Data       any
	Body       []byte
	RetryAfter time.Duration // set on a 429 that said how long to wait
}

func (e *Error) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("indrava: %d %s", e.Status, e.Message)
	}
	return fmt.Sprintf("indrava: the API answered %d", e.Status)
}

// Client talks to the API. It is safe for concurrent use.
type Client struct {
	apiKey     string
	tokenFunc  func() (string, error)
	baseURL    string
	http       *http.Client
	maxRetries int
	sleep      func(context.Context, time.Duration) error
}

// Option configures a Client.
type Option func(*Client)

// WithBaseURL sets the API origin, without /api/v1. Default: INDRAVA_BASE_URL or DefaultBaseURL.
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = strings.TrimRight(u, "/") } }

// WithHTTPClient replaces the http.Client (timeouts, proxies, tests).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.http = h } }

// WithMaxRetries sets how many times a 429 is retried, waiting for Retry-After. Default 2.
func WithMaxRetries(n int) Option { return func(c *Client) { c.maxRetries = n } }

// WithTokenFunc supplies the bearer token per request, for OAuth tokens that rotate.
func WithTokenFunc(f func() (string, error)) Option { return func(c *Client) { c.tokenFunc = f } }

// NewClient makes a client. An empty apiKey means $INDRAVA_API_KEY; a missing key is reported by the first call.
func NewClient(apiKey string, opts ...Option) *Client {
	if apiKey == "" {
		apiKey = os.Getenv("INDRAVA_API_KEY")
	}
	c := &Client{apiKey: apiKey, baseURL: DefaultBaseURL, http: &http.Client{Timeout: 30 * time.Second}, maxRetries: 2, sleep: sleepCtx}
	if u := os.Getenv("INDRAVA_BASE_URL"); u != "" {
		c.baseURL = strings.TrimRight(u, "/")
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// CallOption changes one request.
type CallOption func(http.Header)

// WithHeader sets a request header.
func WithHeader(k, v string) CallOption { return func(h http.Header) { h.Set(k, v) } }

// WithIdempotencyKey makes a retry of a POST return the first answer instead of acting twice.
func WithIdempotencyKey(k string) CallOption { return WithHeader("Idempotency-Key", k) }

// Ptr returns a pointer to v, for the optional fields of an input struct.
func Ptr[T any](v T) *T { return &v }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func addQuery(v url.Values, name string, value any) {
	switch x := value.(type) {
	case nil:
	case []any:
		for _, i := range x {
			addQuery(v, name+"[]", i)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			addQuery(v, name+"["+k+"]", x[k])
		}
	case json.Number:
		v.Add(name, x.String())
	case string:
		v.Add(name, x)
	default:
		v.Add(name, fmt.Sprint(x))
	}
}

var pathParam = regexp.MustCompile(`\{(\w+)\}`)

// buildRequest returns the method, the path under /api/v1 with its query, and the JSON body.
func buildRequest(id string, in any) (method, path string, body []byte, err error) {
	op, ok := operations[id]
	if !ok {
		return "", "", nil, fmt.Errorf("indrava: unknown operation %q", id)
	}
	fields := map[string]any{}
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return "", "", nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&fields); err != nil && !errors.Is(err, io.EOF) {
			return "", "", nil, fmt.Errorf("indrava: the input of %s must be a struct or a map: %w", id, err)
		}
		if fields == nil { // a nil pointer marshals as null
			fields = map[string]any{}
		}
	}
	var missing string
	path = pathParam.ReplaceAllStringFunc(op.path, func(m string) string {
		name := m[1 : len(m)-1]
		v := fmt.Sprint(fields[name])
		if fields[name] == nil || v == "" {
			missing = name
		}
		delete(fields, name)
		return url.PathEscape(v)
	})
	if missing != "" {
		return "", "", nil, fmt.Errorf("indrava: %s needs %s", id, missing)
	}
	q := url.Values{}
	for _, name := range op.query {
		if v, ok := fields[name]; ok {
			addQuery(q, name, v)
			delete(fields, name)
		}
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	if op.method != http.MethodGet && len(fields) > 0 {
		if body, err = json.Marshal(fields); err != nil {
			return "", "", nil, err
		}
	}
	return op.method, path, body, nil
}

// Call runs an operation by its id (`posts.get`) with a struct or map as input and decodes the
// JSON answer into out (a pointer; nil to discard). Text answers (exports) decode into *string or *any.
func (c *Client) Call(ctx context.Context, id string, in any, out any, opts ...CallOption) error {
	method, path, body, err := buildRequest(id, in)
	if err != nil {
		return err
	}
	h := http.Header{}
	if body != nil {
		h.Set("Content-Type", "application/json")
	}
	for _, o := range opts {
		o(h)
	}
	_, err = c.send(ctx, method, c.baseURL+"/api/v1"+path, h, body, out)
	return err
}

func (c *Client) token() (string, error) {
	if c.tokenFunc != nil {
		return c.tokenFunc()
	}
	if c.apiKey == "" {
		return "", errors.New("indrava: no API key: pass one to NewClient or set INDRAVA_API_KEY")
	}
	return c.apiKey, nil
}

// send answers the response headers too (X-Next-Cursor).
func (c *Client) send(ctx context.Context, method, target string, h http.Header, body []byte, out any) (http.Header, error) {
	for attempt := 0; ; attempt++ {
		hdr, err := c.sendOnce(ctx, method, target, h, body, out)
		var apiErr *Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || attempt >= c.maxRetries {
			return hdr, err
		}
		wait := apiErr.RetryAfter
		if wait == 0 {
			wait = time.Duration(1<<attempt) * time.Second
		}
		// a 429 was not processed, so repeating even a POST is safe
		if err := c.sleep(ctx, min(wait, time.Minute)); err != nil {
			return nil, err
		}
	}
}

func (c *Client) sendOnce(ctx context.Context, method, target string, h http.Header, body []byte, out any) (http.Header, error) {
	tok, err := c.token()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "indrava-go/"+Version)
	for k, v := range h {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 400 {
		e := &Error{Status: res.StatusCode, Body: raw}
		var parsed struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Data    any    `json:"data"`
		}
		if json.Unmarshal(raw, &parsed) == nil {
			e.Code, e.Message, e.Data = parsed.Code, parsed.Message, parsed.Data
		} else if len(raw) > 0 {
			e.Message = string(raw[:min(len(raw), 500)])
		}
		if s, err := strconv.ParseFloat(res.Header.Get("Retry-After"), 64); err == nil && res.StatusCode == 429 {
			e.RetryAfter = time.Duration(s * float64(time.Second))
		}
		return res.Header, e
	}
	if out == nil || len(raw) == 0 {
		return res.Header, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		switch o := out.(type) {
		case *string:
			*o = string(raw)
		case *any:
			*o = string(raw) // exports answer CSV or Markdown
		default:
			return res.Header, fmt.Errorf("indrava: decoding the answer: %w", err)
		}
	}
	return res.Header, nil
}

// Pages yields every item of a list that pages with `cursor` (posts.list, media.list), page after page.
func (c *Client) Pages(ctx context.Context, id string, in map[string]any) iter.Seq2[map[string]any, error] {
	return func(yield func(map[string]any, error) bool) {
		q := map[string]any{"limit": 100}
		for k, v := range in {
			q[k] = v
		}
		limit := 100
		if f, ok := q["limit"].(int); ok {
			limit = f
		}
		for {
			var page []map[string]any
			method, path, body, err := buildRequest(id, q)
			var hdr http.Header
			if err == nil {
				hdr, err = c.send(ctx, method, c.baseURL+"/api/v1"+path, http.Header{}, body, &page)
			}
			if err != nil {
				yield(nil, err)
				return
			}
			for _, item := range page {
				if !yield(item, nil) {
					return
				}
			}
			// the server says where the next page starts; an older one only fills the page
			if next := hdr.Get("X-Next-Cursor"); next != "" {
				q["cursor"] = next
				continue
			}
			if len(page) < limit {
				return
			}
			last, _ := page[len(page)-1]["id"].(string)
			q["cursor"] = last
		}
	}
}

// Upload adds a file to the media library; the answer's id goes into a post part's mediaIds.
// clientID may be empty.
func (c *Client) Upload(ctx context.Context, name string, content io.Reader, contentType, clientID string) (map[string]any, error) {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	hdr := textproto.MIMEHeader{}
	hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, name))
	hdr.Set("Content-Type", contentType)
	part, err := w.CreatePart(hdr)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, content); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	target := c.baseURL + "/media/upload" // outside /api/v1: the one route that takes a file
	if clientID != "" {
		target += "?clientId=" + url.QueryEscape(clientID)
	}
	h := http.Header{"Content-Type": []string{w.FormDataContentType()}}
	var out map[string]any
	_, err = c.send(ctx, http.MethodPost, target, h, buf.Bytes(), &out)
	return out, err
}
