package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// limitedServer answers 429 to the first `refuse` requests, then 200, and
// records every request body.
func limitedServer(t *testing.T, refuse int, header map[string]string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		n := len(bodies)
		mu.Unlock()
		if n <= refuse {
			for k, v := range header {
				w.Header().Set(k, v)
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate_limit_exceeded","message":"Request limit reached"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

func recordingSleep(c *Client) *[]time.Duration {
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return &waits
}

// A 429 is sent again with the same body until the server accepts it.
func TestClientRetriesRateLimited(t *testing.T) {
	t.Parallel()
	srv, bodies := limitedServer(t, 2, nil)
	c := newClient(srv.URL, "u", "p", "default")
	waits := recordingSleep(c)

	var out map[string]bool
	if err := c.doJSON(context.Background(), http.MethodPost, "/api/default/roles", map[string]string{"role": "r"}, &out); err != nil {
		t.Fatalf("doJSON: %v", err)
	}
	if !out["ok"] {
		t.Errorf("response not decoded: %v", out)
	}
	if len(*bodies) != 3 {
		t.Fatalf("requests: got %d, want 3", len(*bodies))
	}
	for i, b := range *bodies {
		if b != `{"role":"r"}` {
			t.Errorf("request %d body: got %q", i, b)
		}
	}
	if len(*waits) != 2 {
		t.Fatalf("waits: got %v, want 2", *waits)
	}
	// Doubling from a second, each spread over the second half of its wait.
	if w := (*waits)[0]; w < 500*time.Millisecond || w > time.Second {
		t.Errorf("first wait %v, want 0.5s to 1s", w)
	}
	if w := (*waits)[1]; w < time.Second || w > 2*time.Second {
		t.Errorf("second wait %v, want 1s to 2s", w)
	}
}

// After max_retries the 429 is returned, with advice on lowering the rate.
func TestClientGivesUpAfterMaxRetries(t *testing.T) {
	t.Parallel()
	for _, retries := range []int64{0, 2} {
		srv, bodies := limitedServer(t, 100, nil)
		c := newClient(srv.URL, "u", "p", "default")
		c.maxRetries = retries
		recordingSleep(c)
		_, err := c.GetRolePermissions(context.Background(), "default", "r")
		if err == nil {
			t.Fatalf("retries=%d: want an error", retries)
		}
		if int64(len(*bodies)) != retries+1 {
			t.Errorf("retries=%d: requests %d, want %d", retries, len(*bodies), retries+1)
		}
		if !strings.Contains(err.Error(), "max_requests_per_second") {
			t.Errorf("retries=%d: error lacks the advice: %v", retries, err)
		}
	}
}

// Retry-After is honoured, and one longer than a minute is not waited out.
func TestClientRetryAfter(t *testing.T) {
	t.Parallel()
	srv, bodies := limitedServer(t, 1, map[string]string{"Retry-After": "3"})
	c := newClient(srv.URL, "u", "p", "default")
	waits := recordingSleep(c)
	if err := c.do(context.Background(), http.MethodGet, "/x", nil); err != nil {
		t.Fatalf("do: %v", err)
	}
	if len(*waits) != 1 || (*waits)[0] != 3*time.Second {
		t.Errorf("waits: got %v, want [3s]", *waits)
	}
	if len(*bodies) != 2 {
		t.Errorf("requests: got %d, want 2", len(*bodies))
	}

	long, lockBodies := limitedServer(t, 1, map[string]string{"Retry-After": "900"})
	c = newClient(long.URL, "u", "p", "default")
	waits = recordingSleep(c)
	if err := c.do(context.Background(), http.MethodGet, "/x", nil); err == nil {
		t.Fatal("want the lockout returned")
	}
	if len(*waits) != 0 || len(*lockBodies) != 1 {
		t.Errorf("a 15 minute Retry-After was waited out: waits %v, requests %d", *waits, len(*lockBodies))
	}
	// A login lockout is a 429 too, with a Retry-After of a minute the first
	// time. It is not the rate limiter, so it is not retried.
	var lockCalls atomic.Int32
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		lockCalls.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte("Too many failed login attempts, please try again in 60 seconds"))
	}))
	t.Cleanup(locked.Close)
	c = newClient(locked.URL, "u", "p", "default")
	waits = recordingSleep(c)
	if err := c.do(context.Background(), http.MethodGet, "/x", nil); err == nil {
		t.Fatal("want the lockout returned")
	}
	if len(*waits) != 0 || lockCalls.Load() != 1 {
		t.Errorf("a lockout was retried: waits %v, requests %d", *waits, lockCalls.Load())
	}
	lockout := (&apiError{StatusCode: http.StatusTooManyRequests, Body: "account locked, try again in 900 seconds"}).Error()
	if strings.Contains(lockout, "max_requests_per_second") {
		t.Errorf("a lockout must not get rate limit advice: %s", lockout)
	}
}

// Other errors are not retried.
func TestClientDoesNotRetryOtherErrors(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, "u", "p", "default")
	recordingSleep(c)
	if err := c.do(context.Background(), http.MethodGet, "/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if calls.Load() != 1 {
		t.Errorf("requests: got %d, want 1", calls.Load())
	}
}

// A cancelled context stops the wait between retries.
func TestClientRetryStopsOnCancel(t *testing.T) {
	t.Parallel()
	srv, _ := limitedServer(t, 100, nil)
	c := newClient(srv.URL, "u", "p", "default")
	ctx, cancel := context.WithCancel(context.Background())
	c.sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	if err := c.do(ctx, http.MethodGet, "/x", nil); err != context.Canceled {
		t.Errorf("got %v, want context.Canceled", err)
	}
}

// max_requests_per_second spaces requests across concurrent callers.
func TestRequestPacerSpacesRequests(t *testing.T) {
	t.Parallel()
	p := newRequestPacer(20) // one every 50ms
	start := time.Now()
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := p.wait(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	// The first starts at once, the fifth 200ms later.
	if elapsed := time.Since(start); elapsed < 190*time.Millisecond {
		t.Errorf("5 requests at 20/s took %v, want at least 200ms", elapsed)
	}
	if err := newRequestPacer(0).wait(context.Background()); err != nil {
		t.Errorf("unpaced: %v", err)
	}
}

// Refreshing many roles lists the organization's roles once, and a role
// created through the client is seen at once.
func TestRoleExistsSharesOneList(t *testing.T) {
	t.Parallel()
	var lists atomic.Int32
	var mu sync.Mutex
	roles := `["a","b"]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/default/roles":
			lists.Add(1)
			mu.Lock()
			_, _ = w.Write([]byte(roles))
			mu.Unlock()
		case r.Method == http.MethodPost && r.URL.Path == "/api/default/roles":
			mu.Lock()
			roles = `["a","b","c"]`
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, "u", "p", "default")

	var wg sync.WaitGroup
	for _, role := range []string{"a", "b", "a", "b", "x", "a", "b", "x", "a"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := c.RoleExists(context.Background(), "default", role)
			if err != nil || ok != (role != "x") {
				t.Errorf("RoleExists(%s) = %v, %v", role, ok, err)
			}
		}()
	}
	wg.Wait()
	if n := lists.Load(); n != 1 {
		t.Errorf("role lists: got %d, want 1", n)
	}

	if err := c.CreateRole(context.Background(), "default", "c"); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.RoleExists(context.Background(), "default", "c"); err != nil || !ok {
		t.Errorf("a created role must be seen at once: %v, %v", ok, err)
	}
	if n := lists.Load(); n != 2 {
		t.Errorf("role lists after create: got %d, want 2", n)
	}
	c.roleLists.invalidate("other") // another organization's entry is separate
	if _, err := c.RoleExists(context.Background(), "default", "c"); err != nil {
		t.Fatal(err)
	}
	if n := lists.Load(); n != 2 {
		t.Errorf("an unrelated invalidation dropped the list: %d lists", n)
	}
	_ = c.UpdateRole(context.Background(), "default", "c", UpdateRoleAPI{})
	_, _ = c.RoleExists(context.Background(), "default", "a")
	if n := lists.Load(); n != 3 {
		t.Errorf("role lists after update: got %d, want 3", n)
	}
	_ = c.DeleteRole(context.Background(), "default", "c")
	_, _ = c.RoleExists(context.Background(), "default", "a")
	if n := lists.Load(); n != 4 {
		t.Errorf("role lists after delete: got %d, want 4", n)
	}
}

// A failed role list is not kept.
func TestRoleListFailureNotCached(t *testing.T) {
	t.Parallel()
	var lists atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if lists.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`["a"]`))
	}))
	t.Cleanup(srv.Close)
	c := newClient(srv.URL, "u", "p", "default")
	if _, err := c.RoleExists(context.Background(), "default", "a"); err == nil {
		t.Fatal("want the first list to fail")
	}
	if ok, err := c.RoleExists(context.Background(), "default", "a"); err != nil || !ok {
		t.Errorf("second call: %v, %v", ok, err)
	}
}

func TestInt64Setting(t *testing.T) {
	// Not parallel: it sets environment variables.
	const env = "OPENOBSERVE_TEST_INT_SETTING"
	cases := []struct {
		name   string
		attr   types.Int64
		env    string
		want   int64
		wantOK bool
	}{
		{"default", types.Int64Null(), "", 5, true},
		{"attribute", types.Int64Value(3), "9", 3, true},
		{"environment", types.Int64Null(), " 9 ", 9, true},
		{"unknown falls back to environment", types.Int64Unknown(), "7", 7, true},
		{"unknown without environment", types.Int64Unknown(), "", 5, true},
		{"negative environment", types.Int64Null(), "-1", 0, false},
		{"zero", types.Int64Value(0), "", 0, true},
		{"negative", types.Int64Value(-1), "", 0, false},
		{"too large", types.Int64Value(10001), "", 0, false},
		{"bad environment", types.Int64Null(), "ten", 0, false},
	}
	for _, tc := range cases {
		t.Setenv(env, tc.env)
		var diags diag.Diagnostics
		got, ok := int64Setting(tc.attr, env, "max_retries", 5, 10000, &diags)
		if ok != tc.wantOK || (ok && got != tc.want) || ok == diags.HasError() {
			t.Errorf("%s: got %d, %v, %v", tc.name, got, ok, diags)
		}
	}
}
