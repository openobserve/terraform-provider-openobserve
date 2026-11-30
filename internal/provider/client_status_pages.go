package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ---------------------------------------------------------------------------
// Status pages
// ---------------------------------------------------------------------------
//
// A status page publishes the health of synthetics checks. It is served by
// /api/{org_id}/status_pages, first shipped in OpenObserve v1.2.0, and is part
// of synthetics: the routes are only registered when the server runs with
// ZO_SYNTHETICS_ENABLED (the default). Pages and components are open source;
// custom domains (and notices, logo and favicon) need Enterprise.
//
// A create takes only the name and description and makes a draft page with
// the server's defaults. Every other setting is changed by a PUT that patches
// the fields it carries. The components of a page are replaced as a whole by
// PUT /{id}/components.

// StatusPageAPI is a status page as the admin API returns it. The password is
// never returned, only whether one is set.
type StatusPageAPI struct {
	ID                string                   `json:"id"`
	Name              string                   `json:"name"`
	Slug              string                   `json:"slug"`
	Description       *string                  `json:"description"`
	Visibility        int64                    `json:"visibility"`
	PasswordSet       bool                     `json:"password_set"`
	Noindex           bool                     `json:"noindex"`
	ShowUptimePercent bool                     `json:"show_uptime_percent"`
	ShowTimelineBars  bool                     `json:"show_timeline_bars"`
	ShowResponseTime  bool                     `json:"show_response_time"`
	ConfirmFailures   int64                    `json:"confirm_failures"`
	ConfirmRecovery   int64                    `json:"confirm_recovery"`
	ConfirmAfterSecs  *int64                   `json:"confirm_after_secs"`
	BrandName         *string                  `json:"brand_name"`
	AccentColor       *string                  `json:"accent_color"`
	LogoImg           *string                  `json:"logo_img"`
	FaviconImg        *string                  `json:"favicon_img"`
	Components        []StatusPageComponentAPI `json:"components"`
}

// StatusPageComponentAPI is one component of a page: a named group of checks.
// ID is absent on a new component in a write.
type StatusPageComponentAPI struct {
	ID          *string  `json:"id,omitempty"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	CheckIDs    []string `json:"check_ids"`
}

// statusPageCreateAPI is the body of a create.
type statusPageCreateAPI struct {
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
}

// statusPageUpdateAPI is the body of a PUT. The server changes only the
// fields present, so a field is cleared by sending its empty value: an empty
// string unsets logo_img, favicon_img and password, and is stored as "" for
// description, brand_name and accent_color, which reads back as unset.
// confirm_after_secs cannot be cleared at all.
type statusPageUpdateAPI struct {
	Name              *string `json:"name,omitempty"`
	Description       *string `json:"description,omitempty"`
	Visibility        *int64  `json:"visibility,omitempty"`
	Password          *string `json:"password,omitempty"`
	Noindex           *bool   `json:"noindex,omitempty"`
	ShowUptimePercent *bool   `json:"show_uptime_percent,omitempty"`
	ShowTimelineBars  *bool   `json:"show_timeline_bars,omitempty"`
	ShowResponseTime  *bool   `json:"show_response_time,omitempty"`
	ConfirmFailures   *int64  `json:"confirm_failures,omitempty"`
	ConfirmRecovery   *int64  `json:"confirm_recovery,omitempty"`
	ConfirmAfterSecs  *int64  `json:"confirm_after_secs,omitempty"`
	BrandName         *string `json:"brand_name,omitempty"`
	AccentColor       *string `json:"accent_color,omitempty"`
	LogoImg           *string `json:"logo_img,omitempty"`
	FaviconImg        *string `json:"favicon_img,omitempty"`
}

// StatusPageDomainAPI is a custom domain as the list returns it. The TXT
// record is only returned while the domain is not verified.
type StatusPageDomainAPI struct {
	ID                        string  `json:"id"`
	Domain                    string  `json:"domain"`
	VerificationState         int64   `json:"verification_state"`
	VerificationFailureReason *int64  `json:"verification_failure_reason"`
	VerifiedAt                *int64  `json:"verified_at"`
	LastCheckedAt             *int64  `json:"last_checked_at"`
	CreatedAt                 int64   `json:"created_at"`
	TxtName                   *string `json:"txt_name"`
	VerificationToken         *string `json:"verification_token"`
}

// StatusPageDomainCreatedAPI is the answer to a domain create.
type StatusPageDomainCreatedAPI struct {
	ID       string `json:"id"`
	Domain   string `json:"domain"`
	TxtName  string `json:"txt_name"`
	TxtValue string `json:"txt_value"`
}

// errStatusPagesUnsupported marks a server without the status page routes.
var errStatusPagesUnsupported = errors.New("status pages are not available on this server")

// errStatusPageDomainsEnterprise marks an open-source server refusing a
// custom domain call.
var errStatusPageDomainsEnterprise = errors.New("custom domains require OpenObserve Enterprise")

// statusPageObjectMissing reports whether err is the server's own 404 for a
// missing page or domain. A 404 without that JSON body is the route itself
// missing (an older server, or synthetics switched off).
func statusPageObjectMissing(err error) bool {
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Body), `"not found"`)
}

// statusPageUnsupportedOr classifies err: the route missing becomes
// errStatusPagesUnsupported, the open-source licence refusal
// errStatusPageDomainsEnterprise.
func statusPageUnsupportedOr(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.StatusCode == http.StatusNotFound && !statusPageObjectMissing(err):
		return fmt.Errorf("%w: %v", errStatusPagesUnsupported, err)
	case apiErr.StatusCode == http.StatusForbidden &&
		strings.Contains(strings.ToLower(apiErr.Body), "require an enterprise license"):
		return fmt.Errorf("%w: %v", errStatusPageDomainsEnterprise, err)
	}
	return err
}

// statusPageErrorDiag turns a status page API error into a diagnostic that
// says what is wrong.
func statusPageErrorDiag(action, object string, err error) (string, string) {
	if errors.Is(err, errStatusPagesUnsupported) {
		return "Status pages are not available on this server",
			"The server has no status page API. Status pages need OpenObserve v1.2.0 or later, and are part " +
				"of synthetics: the server must run with ZO_SYNTHETICS_ENABLED=true (the default).\n\n" + err.Error()
	}
	if errors.Is(err, errStatusPageDomainsEnterprise) {
		return "Status page custom domains require OpenObserve Enterprise",
			"The server answered that custom domains need an Enterprise licence. Status pages themselves " +
				"work on an open-source server; their custom domains do not.\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden &&
		strings.Contains(apiErr.Body, "read access to check") {
		return "Error " + action + " " + object + ": check not readable",
			"OpenObserve refused a component's check. Every `check_ids` entry must be the `synthetic_id` " +
				"of an existing synthetic check in this organization that the provider's user can read. The " +
				"server gives the same answer for a check that does not exist.\n\n" + err.Error()
	}
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		return "Error " + action + " " + object + ": permission denied",
			"OpenObserve answered 403. The provider's user needs permission on the `status_page` resource.\n\n" +
				err.Error()
	}
	return "Error " + action + " " + object, err.Error()
}

func statusPagesPath(orgID string) string {
	return fmt.Sprintf("/api/%s/status_pages", pathEscape(orgID))
}

func statusPagePath(orgID, id string) string {
	return statusPagesPath(orgID) + "/" + pathEscape(id)
}

// CreateStatusPage creates a draft page and returns it.
func (c *Client) CreateStatusPage(ctx context.Context, orgID string, req statusPageCreateAPI) (*StatusPageAPI, error) {
	var out StatusPageAPI
	if err := c.doJSON(ctx, http.MethodPost, statusPagesPath(orgID), req, &out); err != nil {
		return nil, statusPageUnsupportedOr(err)
	}
	if out.ID == "" {
		return nil, fmt.Errorf("OpenObserve created the status page but returned no id")
	}
	return &out, nil
}

// GetStatusPage reads a page with its components. It returns (nil, nil) when
// the page does not exist.
func (c *Client) GetStatusPage(ctx context.Context, orgID, id string) (*StatusPageAPI, error) {
	var out StatusPageAPI
	if err := c.doJSON(ctx, http.MethodGet, statusPagePath(orgID, id), nil, &out); err != nil {
		if statusPageObjectMissing(err) {
			return nil, nil
		}
		return nil, statusPageUnsupportedOr(err)
	}
	if out.ID == "" {
		return nil, nil
	}
	return &out, nil
}

// UpdateStatusPage patches the fields present in req.
func (c *Client) UpdateStatusPage(ctx context.Context, orgID, id string, req statusPageUpdateAPI) error {
	return statusPageUnsupportedOr(c.do(ctx, http.MethodPut, statusPagePath(orgID, id), req))
}

// SetStatusPageComponents replaces the components of a page. A component
// with an id updates that component in place; one without is created; the
// ones left out are deleted.
func (c *Client) SetStatusPageComponents(ctx context.Context, orgID, id string, components []StatusPageComponentAPI) error {
	if components == nil {
		components = []StatusPageComponentAPI{}
	}
	body := map[string]any{"components": components}
	return statusPageUnsupportedOr(c.do(ctx, http.MethodPut, statusPagePath(orgID, id)+"/components", body))
}

// DeleteStatusPage deletes a page with its components. A missing page is not
// an error.
func (c *Client) DeleteStatusPage(ctx context.Context, orgID, id string) error {
	if err := c.do(ctx, http.MethodDelete, statusPagePath(orgID, id), nil); err != nil {
		if statusPageObjectMissing(err) {
			return nil
		}
		return statusPageUnsupportedOr(err)
	}
	return nil
}

// CreateStatusPageDomain claims a custom domain for a page.
func (c *Client) CreateStatusPageDomain(ctx context.Context, orgID, pageID, domain string) (*StatusPageDomainCreatedAPI, error) {
	var out StatusPageDomainCreatedAPI
	body := map[string]string{"domain": domain}
	if err := c.doJSON(ctx, http.MethodPost, statusPagePath(orgID, pageID)+"/domains", body, &out); err != nil {
		return nil, statusPageUnsupportedOr(err)
	}
	if out.ID == "" {
		return nil, fmt.Errorf("OpenObserve created the custom domain but returned no id")
	}
	return &out, nil
}

// GetStatusPageDomain finds a page's custom domain by id. The API has no
// read of one domain, so it lists the page's. It returns (nil, nil) when the
// domain is not (or no longer) claimed by the page.
func (c *Client) GetStatusPageDomain(ctx context.Context, orgID, pageID, id string) (*StatusPageDomainAPI, error) {
	var out []StatusPageDomainAPI
	raw, _, err := c.doRequest(ctx, http.MethodGet, statusPagePath(orgID, pageID)+"/domains", nil)
	if err != nil {
		if statusPageObjectMissing(err) {
			return nil, nil
		}
		return nil, statusPageUnsupportedOr(err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parsing custom domains of status page %q: %w (body: %s)", pageID, err, truncate(string(raw), 512))
	}
	for i := range out {
		if out[i].ID == id {
			return &out[i], nil
		}
	}
	return nil, nil
}

// DeleteStatusPageDomain releases a custom domain. A missing one is not an
// error.
func (c *Client) DeleteStatusPageDomain(ctx context.Context, orgID, id string) error {
	path := statusPagesPath(orgID) + "/domains/" + pathEscape(id)
	if err := c.do(ctx, http.MethodDelete, path, nil); err != nil {
		if statusPageObjectMissing(err) {
			return nil
		}
		return statusPageUnsupportedOr(err)
	}
	return nil
}
