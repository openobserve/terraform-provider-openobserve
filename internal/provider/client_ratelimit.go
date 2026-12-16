package provider

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Defaults for the retry of a rate-limited request.
const (
	// defaultMaxRetries is how many times a request answered 429 is sent
	// again before the error is returned.
	defaultMaxRetries = 5
	// retryBaseDelay is the first wait when the server gives no Retry-After.
	// OpenObserve counts requests per second by default, so a second is
	// usually enough.
	retryBaseDelay = time.Second
	// retryMaxDelay caps the doubling wait between attempts.
	retryMaxDelay = 30 * time.Second
	// maxRetryAfter is the longest Retry-After the client waits out.
	maxRetryAfter = time.Minute
)

// rateLimited reports whether a 429 came from OpenObserve's rate limiter,
// which refuses a request before any handler runs. Only those are retried. A
// 429 from a login lockout asks for at least a minute and growing, and wrong
// credentials sent again lock the account at the next level once it expires.
func rateLimited(status int, err error) bool {
	if status != http.StatusTooManyRequests {
		return false
	}
	var apiErr *apiError
	return errors.As(err, &apiErr) && strings.Contains(apiErr.Body, "rate_limit_exceeded")
}

// requestPacer spaces requests so that no more than a set number start per
// second. The zero value, or a rate of 0, does not wait.
type requestPacer struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newRequestPacer(perSecond int64) *requestPacer {
	p := &requestPacer{}
	if perSecond > 0 {
		p.interval = time.Second / time.Duration(perSecond)
	}
	return p
}

// wait blocks until the next request may start, or ctx ends.
func (p *requestPacer) wait(ctx context.Context) error {
	if p == nil || p.interval <= 0 {
		return nil
	}
	p.mu.Lock()
	now := time.Now()
	start := p.next
	if start.Before(now) {
		start = now
	}
	p.next = start.Add(p.interval)
	p.mu.Unlock()
	return sleepCtx(ctx, time.Until(start))
}

// sleepCtx waits for d, returning early with ctx's error if it ends first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryDelay returns how long to wait before attempt+1 of a request answered
// 429, and false when it should not be retried: Retry-After asks for longer
// than maxRetryAfter.
func retryDelay(header http.Header, attempt int) (time.Duration, bool) {
	if v := header.Get("Retry-After"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
			d := time.Duration(secs) * time.Second
			return d, d <= maxRetryAfter
		}
		if at, err := http.ParseTime(v); err == nil {
			d := time.Until(at)
			if d < 0 {
				d = 0
			}
			return d, d <= maxRetryAfter
		}
	}
	d := retryBaseDelay << attempt
	if d <= 0 || d > retryMaxDelay {
		d = retryMaxDelay
	}
	// Spread concurrent retries over the second half of the wait, so the
	// requests refused together are not sent again together.
	return d/2 + time.Duration(rand.Int64N(int64(d/2)+1)), true
}

// roleListTTL bounds how long one provider process reuses an organization's
// role list. A plan refreshes every role within a few seconds, so N roles list
// once instead of N times, while a long-lived process still sees roles made
// elsewhere. A role made outside this provider process (the UI, SSO, another
// provider alias) can be missed for that long.
const roleListTTL = 30 * time.Second

// roleListCache shares the role list RoleExists reads. Concurrent misses for
// one organization share one request, a failure is not kept, and a role write
// through this client drops the organization's entry.
type roleListCache struct {
	mu      sync.Mutex
	entries map[string]*roleListEntry
}

type roleListEntry struct {
	ready   chan struct{}
	expires time.Time
	roles   []string
	err     error
}

// get returns the organization's roles, calling fetch when no fresh list is
// held. Callers must not modify the returned slice.
func (c *roleListCache) get(ctx context.Context, org string, fetch func(context.Context) ([]string, error)) ([]string, error) {
	for {
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[string]*roleListEntry{}
		}
		e, ok := c.entries[org]
		if ok {
			c.mu.Unlock()
			select {
			case <-e.ready:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if e.err == nil && time.Now().Before(e.expires) {
				return e.roles, nil
			}
			c.mu.Lock()
			if c.entries[org] == e {
				delete(c.entries, org)
			}
			c.mu.Unlock()
			if e.err != nil && ctx.Err() == nil &&
				!errors.Is(e.err, context.Canceled) && !errors.Is(e.err, context.DeadlineExceeded) {
				// Another caller's request failed; share its failure.
				return nil, e.err
			}
			continue
		}
		e = &roleListEntry{ready: make(chan struct{})}
		c.entries[org] = e
		c.mu.Unlock()

		func() {
			defer close(e.ready)
			e.err = errRoleListIncomplete
			e.roles, e.err = fetch(ctx)
			e.expires = time.Now().Add(roleListTTL)
		}()
		if e.err != nil {
			c.mu.Lock()
			if c.entries[org] == e {
				delete(c.entries, org)
			}
			c.mu.Unlock()
		}
		return e.roles, e.err
	}
}

// errRoleListIncomplete marks a role list request that never returned.
var errRoleListIncomplete = errors.New("role list request did not complete")

// invalidate drops the organization's role list.
func (c *roleListCache) invalidate(org string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, org)
}
