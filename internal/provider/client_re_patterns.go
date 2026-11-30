package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Regex patterns (sensitive data redaction)
// ---------------------------------------------------------------------------
//
// A regex pattern is served by /api/{org_id}/re_patterns, an OpenObserve
// Enterprise feature. An open-source build has no such routes and answers
// 404 without a body naming a pattern; an enterprise build without
// vectorscan answers 403 "not supported".
//
// Facts the provider relies on (v1.2.0):
//   - The create answers {"code":200,"message":"Pattern created successfully"}
//     without the generated id, so the pattern is found again by name, which
//     is unique within an org.
//   - The update reads name and description but stores only the pattern; a
//     rename or a new description needs a new pattern.
//   - A pattern still associated with a stream field cannot be deleted (400
//     "Cannot delete pattern, associated with [...]").
//   - The create writes the database only. Every handler that takes an id
//     (get, update, delete, and the stream association check) consults the
//     server's in-memory pattern registry, which learns about a new pattern
//     from a watcher a moment later. Until then they answer "Pattern with id
//     X not found" (404) or "pattern with id X not found" (400) for a pattern
//     the list endpoint, which reads the database, already shows.
//
// A pattern is associated with a stream field through the stream settings
// endpoint, which takes {add, remove} deltas, and the associations are read
// back from the stream's schema endpoint.

// RegexPatternAPI is a pattern as the server returns it.
type RegexPatternAPI struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Pattern     string `json:"pattern"`
	CreatedAt   int64  `json:"created_at,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
}

// regexPatternWriteAPI is the body of a create or an update. The server
// requires all three fields.
type regexPatternWriteAPI struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Pattern     string `json:"pattern"`
}

// errRegexPatternsUnsupported marks a server without regex patterns.
var errRegexPatternsUnsupported = errors.New("regex patterns are not available on this server")

// regexPatternUnsupportedOr wraps err as errRegexPatternsUnsupported when it
// is the answer of a server without regex patterns: 403 "not supported" from
// an enterprise build without vectorscan, or a 404 that names no pattern,
// which is an open-source build without the routes. Only for answers of the
// re_patterns endpoints.
func regexPatternUnsupportedOr(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(apiErr.Body), "not supported"),
		apiErr.StatusCode == http.StatusNotFound && !isRegexPatternNotFound(err):
		return fmt.Errorf("%w: %v", errRegexPatternsUnsupported, err)
	}
	return err
}

// regexPatternErrorDiag turns a regex pattern API error into a diagnostic.
func regexPatternErrorDiag(action, what string, err error) (string, string) {
	if errors.Is(err, errRegexPatternsUnsupported) {
		return "Regex patterns require OpenObserve Enterprise",
			"The server has no regex pattern API. Regex patterns and their stream associations " +
				"(sensitive data redaction) are an OpenObserve Enterprise feature, so this resource cannot be " +
				"used against an open-source deployment.\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		return "Error " + action + " " + what + ": permission denied",
			"OpenObserve answered 403. The provider's user needs permission on the `re_patterns` resource " +
				"(and on the stream, for an association).\n\n" + err.Error()
	}
	return "Error " + action + " " + what, err.Error()
}

func regexPatternsPath(orgID string) string {
	return fmt.Sprintf("/api/%s/re_patterns", pathEscape(orgID))
}

func regexPatternPath(orgID, id string) string {
	return regexPatternsPath(orgID) + "/" + pathEscape(id)
}

// isRegexPatternNotFound reports the 404 the server answers for a pattern id
// it does not know: absent, in another org, or not yet in its registry.
func isRegexPatternNotFound(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound &&
		strings.Contains(apiErr.Body, "Pattern with id")
}

// isAssociationPatternNotFound reports the 400 the stream settings endpoint
// answers for an association naming a pattern its registry does not know.
func isAssociationPatternNotFound(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest &&
		strings.Contains(apiErr.Body, "pattern with id")
}

// regexPatternSettle bounds the wait for a pattern in the database to reach
// the server's in-memory registry; regexPatternPoll is the retry interval.
// On a cluster each node keeps its own registry and association map, fed by
// watchers, so a node can also lag behind a write another node handled.
// regexPatternUsageSettle is the shorter wait for a delete refused because a
// lagging node still sees an association that was just removed.
var (
	regexPatternSettle      = 30 * time.Second
	regexPatternUsageSettle = 10 * time.Second
	regexPatternReadSettle  = 3 * time.Second
	regexPatternPoll        = 250 * time.Millisecond
)

// retryWhileRegexPatternSettles calls fn until it succeeds, fails with an
// error pending does not match, the pattern is not in the database, or the
// settle time runs out. A pending error is how the server answers while its
// registry has not caught up with a pattern the database already holds.
func (c *Client) retryWhileRegexPatternSettles(ctx context.Context, orgID, id string, pending func(error) bool, fn func() error) error {
	return c.retryRegexPatternFor(ctx, orgID, id, regexPatternSettle, pending, fn)
}

func (c *Client) retryRegexPatternFor(ctx context.Context, orgID, id string, settle time.Duration, pending func(error) bool, fn func() error) error {
	deadline := time.Now().Add(settle)
	for {
		err := fn()
		if err == nil || !pending(err) {
			return err
		}
		stored, lerr := c.StoredRegexPattern(ctx, orgID, id)
		if lerr != nil || stored == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(regexPatternPoll):
		}
	}
}

// CreateRegexPattern creates a pattern and returns it as stored, found by name
// because the create answer carries no id.
func (c *Client) CreateRegexPattern(ctx context.Context, orgID string, req regexPatternWriteAPI) (*RegexPatternAPI, error) {
	if err := c.do(ctx, http.MethodPost, regexPatternsPath(orgID), req); err != nil {
		return nil, regexPatternUnsupportedOr(err)
	}
	p, err := c.FindRegexPatternByName(ctx, orgID, req.Name)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("OpenObserve created regex pattern %q but it is not in the org's pattern list", req.Name)
	}
	return p, nil
}

// ListRegexPatterns lists the patterns of an org, from the database.
func (c *Client) ListRegexPatterns(ctx context.Context, orgID string) ([]RegexPatternAPI, error) {
	var out struct {
		Patterns []RegexPatternAPI `json:"patterns"`
	}
	if err := c.doJSON(ctx, http.MethodGet, regexPatternsPath(orgID), nil, &out); err != nil {
		return nil, regexPatternUnsupportedOr(err)
	}
	return out.Patterns, nil
}

// FindRegexPatternByName returns the pattern with the given name, or nil.
func (c *Client) FindRegexPatternByName(ctx context.Context, orgID, name string) (*RegexPatternAPI, error) {
	list, err := c.ListRegexPatterns(ctx, orgID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, nil
}

// StoredRegexPattern reads a pattern from the org's list, which comes from
// the database rather than the registry. It returns nil when absent.
func (c *Client) StoredRegexPattern(ctx context.Context, orgID, id string) (*RegexPatternAPI, error) {
	list, err := c.ListRegexPatterns(ctx, orgID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, nil
}

// GetRegexPattern reads a pattern. It returns (nil, nil) when absent. A
// pattern the registry does not know yet is read from the list instead.
func (c *Client) GetRegexPattern(ctx context.Context, orgID, id string) (*RegexPatternAPI, error) {
	var out RegexPatternAPI
	if err := c.doJSON(ctx, http.MethodGet, regexPatternPath(orgID, id), nil, &out); err != nil {
		if isRegexPatternNotFound(err) {
			return c.StoredRegexPattern(ctx, orgID, id)
		}
		return nil, regexPatternUnsupportedOr(err)
	}
	if out.ID == "" {
		return nil, nil
	}
	return &out, nil
}

// UpdateRegexPattern replaces a pattern's regular expression. The server
// ignores name and description on update.
func (c *Client) UpdateRegexPattern(ctx context.Context, orgID, id string, req regexPatternWriteAPI) error {
	err := c.retryWhileRegexPatternSettles(ctx, orgID, id, isRegexPatternNotFound, func() error {
		return c.do(ctx, http.MethodPut, regexPatternPath(orgID, id), req)
	})
	return regexPatternUnsupportedOr(err)
}

// DeleteRegexPattern deletes a pattern. A missing one is not an error.
func (c *Client) DeleteRegexPattern(ctx context.Context, orgID, id string) error {
	del := func() error { return c.do(ctx, http.MethodDelete, regexPatternPath(orgID, id), nil) }
	err := c.retryWhileRegexPatternSettles(ctx, orgID, id, isRegexPatternNotFound, del)
	if isRegexPatternInUse(err) {
		// The node may not have seen associations removed a moment ago, as
		// when Terraform removes them and then the pattern in one apply.
		err = c.retryRegexPatternFor(ctx, orgID, id, regexPatternUsageSettle, func(e error) bool {
			return isRegexPatternInUse(e) || isRegexPatternNotFound(e)
		}, del)
	}
	if err == nil {
		return nil
	}
	if isRegexPatternNotFound(err) {
		stored, lerr := c.StoredRegexPattern(ctx, orgID, id)
		if lerr == nil && stored == nil {
			return nil
		}
		return fmt.Errorf("the server's pattern registry does not know pattern %s although it is stored; "+
			"run the apply again in a moment: %w", id, err)
	}
	return regexPatternUnsupportedOr(err)
}

// isRegexPatternInUse reports the 400 the server answers when deleting a
// pattern that is still associated with a stream field.
func isRegexPatternInUse(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest &&
		strings.Contains(apiErr.Body, "Cannot delete pattern, associated with")
}

// ---------------------------------------------------------------------------
// Pattern associations
// ---------------------------------------------------------------------------

// PatternAssociationAPI is one pattern applied to one stream field. The
// server requires every field in a settings update, though it reads only
// field, pattern_id, policy and apply_at; pattern_name, description and
// pattern are filled in from the pattern when it answers.
type PatternAssociationAPI struct {
	Field       string `json:"field"`
	PatternName string `json:"pattern_name"`
	Description string `json:"description"`
	Pattern     string `json:"pattern"`
	PatternID   string `json:"pattern_id"`
	Policy      string `json:"policy"`
	ApplyAt     string `json:"apply_at"`
}

// patternAssociationSettingsAPI is a stream settings update that changes only
// pattern associations; every other setting is left alone by the server.
type patternAssociationSettingsAPI struct {
	PatternAssociations addRemove[PatternAssociationAPI] `json:"pattern_associations"`
}

func streamSettingsPath(orgID, streamType, stream string) string {
	return fmt.Sprintf("/api/%s/streams/%s/settings?type=%s", pathEscape(orgID), pathEscape(stream), pathEscape(streamType))
}

// GetStreamPatternAssociations reads the pattern associations of a stream. It
// returns found=false when the stream does not exist.
func (c *Client) GetStreamPatternAssociations(ctx context.Context, orgID, streamType, stream string) ([]PatternAssociationAPI, bool, error) {
	path := fmt.Sprintf("/api/%s/streams/%s/schema?type=%s", pathEscape(orgID), pathEscape(stream), pathEscape(streamType))
	var out struct {
		Name                string                  `json:"name"`
		PatternAssociations []PatternAssociationAPI `json:"pattern_associations"`
	}
	found, err := c.doJSONOptional(ctx, http.MethodGet, path, nil, &out)
	if err != nil {
		return nil, false, err
	}
	if !found || out.Name == "" {
		return nil, false, nil
	}
	return out.PatternAssociations, true, nil
}

// UpdateStreamPatternAssociations applies an association delta to a stream.
// An update of policy or apply_at is a remove of the old association plus an
// add of the new one, which is how the server tells an edit from a duplicate.
// Every entry names patternID; the update is retried while the server's
// registry has not caught up with that pattern.
func (c *Client) UpdateStreamPatternAssociations(ctx context.Context, orgID, streamType, stream, patternID string, add, remove []PatternAssociationAPI) error {
	body := patternAssociationSettingsAPI{PatternAssociations: newAddRemove(add, remove)}
	return c.retryWhileRegexPatternSettles(ctx, orgID, patternID, isAssociationPatternNotFound, func() error {
		return c.do(ctx, http.MethodPut, streamSettingsPath(orgID, streamType, stream), body)
	})
}
