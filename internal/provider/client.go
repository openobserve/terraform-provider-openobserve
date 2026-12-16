package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Client is the OpenObserve API client used by all resources and data sources.
type Client struct {
	baseURL    string
	username   string
	password   string
	orgID      string
	httpClient *http.Client

	// maxRetries is how many times a request answered 429 is sent again.
	maxRetries int64
	// pacer spaces requests when a request rate is configured.
	pacer *requestPacer
	// sleep waits between retries; tests replace it.
	sleep func(context.Context, time.Duration) error

	// roleLists caches the organization's role list for RoleExists.
	roleLists roleListCache

	// alertLists caches the listings the alert folder lookup reads.
	alertLists alertListCache
}

func newClient(baseURL, username, password, orgID string) *Client {
	return &Client{
		baseURL:  strings.TrimRight(baseURL, "/"),
		username: username,
		password: password,
		orgID:    orgID,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
		maxRetries: defaultMaxRetries,
		pacer:      newRequestPacer(0),
		sleep:      sleepCtx,
	}
}

// DefaultOrgID returns the provider-level organization identifier.
func (c *Client) DefaultOrgID() string {
	return c.orgID
}

// apiError is returned when the API responds with a non-2xx status.
type apiError struct {
	StatusCode int
	Body       string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("OpenObserve API error (HTTP %d): %s", e.StatusCode, e.Body)
	if e.StatusCode == http.StatusTooManyRequests && strings.Contains(e.Body, "rate_limit_exceeded") {
		msg += "\n\nThe organization's API rate limit refused this request, and the provider's retries " +
			"(`max_retries`) did not get past it. Lower the request rate with the provider's `max_requests_per_second` (or OPENOBSERVE_MAX_REQUESTS_PER_SECOND), " +
			"or run Terraform with a lower `-parallelism`."
	}
	return msg
}

// isNotFound reports whether err is an API error carrying HTTP 404.
func isNotFound(err error) bool {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusNotFound
	}
	return false
}

// isAlreadyExists reports whether err is a 4xx complaining the object exists.
// OpenObserve returns HTTP 400 with a "already exists" message rather than 409.
func isAlreadyExists(err error) bool {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusConflict {
			return true
		}
		return apiErr.StatusCode == http.StatusBadRequest &&
			strings.Contains(strings.ToLower(apiErr.Body), "already exists")
	}
	return false
}

// isNotSupported reports whether err is the 403 OpenObserve returns for an
// endpoint that only exists in the Enterprise edition.
func isNotSupported(err error) bool {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusForbidden &&
			strings.Contains(apiErr.Body, "Not Supported")
	}
	return false
}

// enterpriseFeatureError turns the bare "Not Supported" 403 into a diagnostic
// that says what is actually missing.
func enterpriseFeatureError(feature string, err error) (string, string) {
	if isNotSupported(err) {
		return feature + " requires OpenObserve Enterprise",
			"The server answered 403 Not Supported. " + feature + " is an Enterprise feature and also needs " +
				"OpenFGA enabled (ZO_OPENFGA_ENABLED=true). This provider resource cannot be used against an " +
				"open-source deployment."
	}
	return "Error managing " + feature, err.Error()
}

// doRequest sends a request, sending it again when OpenObserve's rate limiter
// refuses it (429 rate_limit_exceeded).
//
// The rate limiter refuses a request before any handler runs, so a retried
// write is not applied twice. The wait honours Retry-After, and
// otherwise doubles from a second; see retryDelay.
func (c *Client) doRequest(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("marshaling request body: %w", err)
		}
		payload = b
	}

	for attempt := 0; ; attempt++ {
		if err := c.pacer.wait(ctx); err != nil {
			return nil, 0, err
		}
		respBody, status, header, err := c.send(ctx, method, path, payload)
		if !rateLimited(status, err) || int64(attempt) >= c.maxRetries {
			return respBody, status, err
		}
		delay, ok := retryDelay(header, attempt)
		if !ok {
			return respBody, status, err
		}
		tflog.Debug(ctx, "OpenObserve rate limited the request, retrying", map[string]any{
			"method": method, "path": path, "attempt": attempt + 1, "delay": delay.String(),
		})
		sleep := c.sleep
		if sleep == nil {
			sleep = sleepCtx
		}
		if err := sleep(ctx, delay); err != nil {
			return nil, 0, err
		}
	}
}

// send issues one request and returns the body, status and headers.
func (c *Client) send(ctx context.Context, method, path string, payload []byte) ([]byte, int, http.Header, error) {
	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("creating request: %w", err)
	}

	req.SetBasicAuth(c.username, c.password)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("executing request %s %s: %w", method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // response body close error is not actionable

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, resp.Header, fmt.Errorf("reading response body: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, resp.Header, &apiError{StatusCode: resp.StatusCode, Body: string(respBody)}
	}

	return respBody, resp.StatusCode, resp.Header, nil
}

// do issues a request and discards the response body.
func (c *Client) do(ctx context.Context, method, path string, body any) error {
	_, _, err := c.doRequest(ctx, method, path, body)
	return err
}

// doJSON issues a request and decodes a JSON response into out.
func (c *Client) doJSON(ctx context.Context, method, path string, body, out any) error {
	respBody, _, err := c.doRequest(ctx, method, path, body)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if len(bytes.TrimSpace(respBody)) == 0 {
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("parsing response from %s %s: %w (body: %s)", method, path, err, truncate(string(respBody), 512))
	}
	return nil
}

// doJSONOptional behaves like doJSON but maps HTTP 404 to (false, nil).
func (c *Client) doJSONOptional(ctx context.Context, method, path string, body, out any) (bool, error) {
	if err := c.doJSON(ctx, method, path, body, out); err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// deleteIgnoreMissing issues a DELETE and swallows a 404 so deletes are idempotent.
func (c *Client) deleteIgnoreMissing(ctx context.Context, path string) error {
	if err := c.do(ctx, http.MethodDelete, path, nil); err != nil {
		if isNotFound(err) {
			return nil
		}
		return err
	}
	return nil
}

// pathEscape escapes a single URL path segment.
func pathEscape(s string) string {
	return url.PathEscape(s)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary so the excerpt stays valid UTF-8.
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// MessageResponse is the generic {code, message, id, name} envelope OpenObserve
// returns from many write endpoints.
type MessageResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	ID      string `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
}
