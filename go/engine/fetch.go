package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultFetchTimeout  = 30 * time.Second
	maxFetchTimeout      = 120 * time.Second
	defaultFetchMaxBytes = 4 << 20  // 4 MiB
	maxFetchMaxBytes     = 16 << 20 // 16 MiB
)

// FetchRequest configures a direct non-invasive HTTP/HTTPS request routed
// through Engine.Dial (tsnet or direct) without touching global app proxy settings.
type FetchRequest struct {
	Method       string            `json:"method,omitempty"`
	URL          string            `json:"url"`
	Headers      map[string]string `json:"headers,omitempty"`
	BodyBase64   string            `json:"bodyBase64,omitempty"`
	BodyText     string            `json:"bodyText,omitempty"`
	TimeoutMs    int               `json:"timeoutMs,omitempty"`
	MaxBodyBytes int               `json:"maxBodyBytes,omitempty"`
}

// FetchResponse is the JSON-serializable HTTP response returned by Engine.Fetch.
type FetchResponse struct {
	StatusCode int               `json:"statusCode"`
	Status     string            `json:"status"`
	FinalURL   string            `json:"finalUrl"`
	Headers    map[string]string `json:"headers"`
	BodyBase64 string            `json:"bodyBase64,omitempty"`
	BodyText   string            `json:"bodyText,omitempty"`
	Truncated  bool              `json:"truncated,omitempty"`
}

// Fetch executes an HTTP/HTTPS request directly over Engine.httpTransport
// (bypassing HarmonyOS connection.setAppHttpProxy completely).
func (e *Engine) Fetch(ctx context.Context, req FetchRequest) (FetchResponse, error) {
	e.mu.Lock()
	closed := e.closed
	paused := e.paused
	e.mu.Unlock()
	if closed {
		return FetchResponse{}, ErrEngineClosed
	}
	if paused {
		return FetchResponse{}, ErrEnginePaused
	}

	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		return FetchResponse{}, errors.New("fetch url is required")
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return FetchResponse{}, fmt.Errorf("invalid fetch url %q", rawURL)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return FetchResponse{}, fmt.Errorf("unsupported fetch url scheme %q", parsed.Scheme)
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}

	var bodyReader io.Reader
	if req.BodyBase64 != "" {
		decoded, decErr := base64.StdEncoding.DecodeString(req.BodyBase64)
		if decErr != nil {
			return FetchResponse{}, fmt.Errorf("invalid bodyBase64: %w", decErr)
		}
		bodyReader = bytes.NewReader(decoded)
	} else if req.BodyText != "" {
		bodyReader = strings.NewReader(req.BodyText)
	}

	timeout := defaultFetchTimeout
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
		if timeout > maxFetchTimeout {
			timeout = maxFetchTimeout
		}
	}
	maxBytes := defaultFetchMaxBytes
	if req.MaxBodyBytes > 0 {
		maxBytes = req.MaxBodyBytes
		if maxBytes > maxFetchMaxBytes {
			maxBytes = maxFetchMaxBytes
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, method, rawURL, bodyReader)
	if err != nil {
		return FetchResponse{}, err
	}
	for k, v := range req.Headers {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		// Never allow callers to inject proxy control headers.
		if strings.EqualFold(key, "Proxy-Authorization") || strings.EqualFold(key, "Proxy-Connection") {
			continue
		}
		httpReq.Header.Set(key, v)
	}

	client := &http.Client{
		Transport: e.httpTransport,
		Timeout:   timeout,
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return FetchResponse{}, err
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, int64(maxBytes)+1)
	rawBody, err := io.ReadAll(limited)
	if err != nil {
		return FetchResponse{}, err
	}
	truncated := false
	if len(rawBody) > maxBytes {
		rawBody = rawBody[:maxBytes]
		truncated = true
	}

	hdrs := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		hdrs[k] = strings.Join(vals, ", ")
	}

	finalURL := rawURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	out := FetchResponse{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		FinalURL:   finalURL,
		Headers:    hdrs,
		Truncated:  truncated,
	}
	if len(rawBody) > 0 {
		out.BodyBase64 = base64.StdEncoding.EncodeToString(rawBody)
		if utf8.Valid(rawBody) {
			out.BodyText = string(rawBody)
		}
	}
	return out, nil
}
