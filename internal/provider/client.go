package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Client is a tiny HTTP client over the PostStack API. It only covers the
// surface needed by the provider's resources — domains, api keys, and
// webhooks. Adding a new resource means adding a new file in this package.
type Client struct {
	apiKey    string
	baseURL   string
	userAgent string
	http      *http.Client

	// maxAttempts and maxBackoff bound the retry loop in do. Tests shrink
	// them so a retry test does not sleep for seconds.
	maxAttempts int
	maxBackoff  time.Duration
}

func NewClient(apiKey, baseURL, version string) *Client {
	return &Client{
		apiKey:      apiKey,
		baseURL:     strings.TrimRight(baseURL, "/"),
		userAgent:   "terraform-provider-poststack/" + version,
		http:        &http.Client{Timeout: 30 * time.Second},
		maxAttempts: 4,
		maxBackoff:  30 * time.Second,
	}
}

// APIError is a non-2xx response from the API. Code is the stable
// machine-readable `code` field when the API sends one.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("poststack api %d (%s): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("poststack api %d: %s", e.StatusCode, e.Message)
}

// IsNotFound reports whether err is a 404 from the API — the object was
// deleted outside Terraform.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// retryable reports whether a failed attempt may be repeated. A 429 means
// the request was rejected before it was processed, so it is safe for any
// method. A 5xx or a transport error may have happened after the write
// landed, so only idempotent methods are repeated.
func retryable(method string, status int, transportErr error) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	idempotent := method == http.MethodGet || method == http.MethodDelete
	if !idempotent {
		return false
	}
	if transportErr != nil {
		return true
	}
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func (c *Client) do(ctx context.Context, method, path string, body, out interface{}) error {
	var payload []byte
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		payload = buf
	}

	backoff := time.Second
	for attempt := 1; ; attempt++ {
		status, retryAfter, err := c.once(ctx, method, path, payload, out)
		if err == nil {
			return nil
		}
		var transportErr error
		if status == 0 {
			transportErr = err
		}
		if attempt >= c.maxAttempts || !retryable(method, status, transportErr) {
			return err
		}
		wait := backoff
		if retryAfter > 0 {
			wait = retryAfter
		}
		if wait > c.maxBackoff {
			wait = c.maxBackoff
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		backoff *= 2
	}
}

// once performs a single attempt. It returns the HTTP status (0 when the
// request never got a response) and the server's Retry-After, if any.
func (c *Client) once(ctx context.Context, method, path string, payload []byte, out interface{}) (int, time.Duration, error) {
	var reqBody io.Reader
	if payload != nil {
		reqBody = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reqBody)
	if err != nil {
		return 0, 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, 0, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 400 {
		var body struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(respBytes, &body)
		if body.Error == "" {
			body.Error = strings.TrimSpace(string(respBytes))
		}
		if body.Error == "" {
			body.Error = http.StatusText(resp.StatusCode)
		}
		var retryAfter time.Duration
		if secs, convErr := strconv.Atoi(resp.Header.Get("Retry-After")); convErr == nil && secs > 0 {
			retryAfter = time.Duration(secs) * time.Second
		}
		return resp.StatusCode, retryAfter, &APIError{StatusCode: resp.StatusCode, Code: body.Code, Message: body.Error}
	}

	if out != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return resp.StatusCode, 0, fmt.Errorf("decode response: %w", err)
		}
	}
	return resp.StatusCode, 0, nil
}

// legacyZeroIDError is the diagnostic for a state with id 0. Provider
// v0.1.0 failed to decode the create response of domains and webhooks, so
// it saved id 0 while the object was created in PostStack. Reading id 0
// would drop the resource from state and plan a duplicate; stop instead
// and say how to adopt the real object.
func legacyZeroIDError(kind string) (string, string) {
	return "State written by provider v0.1.0",
		fmt.Sprintf("This %s has id 0 in state. Provider v0.1.0 could not read the API's response, "+
			"so the state does not identify the %s that was created in PostStack. "+
			"Remove it from state and import the existing one: "+
			"`terraform state rm <address>` then `terraform import <address> <id>` "+
			"(the ID is in the PostStack dashboard or the API).", kind, kind)
}
