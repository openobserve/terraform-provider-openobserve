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
// Incident integrations
// ---------------------------------------------------------------------------
//
// An incident integration is an inbound alert source: a token-bearing URL
// that Grafana, Alertmanager or any other sender posts alerts to, which then
// open or join incidents. It is served by /api/v2/{org_id}/incidents/integrations,
// an OpenObserve Enterprise feature that also needs O2_INCIDENTS_ENABLED=true.
// An open-source server answers every route with 403 "Not Supported", and an
// Enterprise server with incidents switched off answers 403 "External alert
// sources not enabled".
//
// There is no GET by id: the list is the only read. The list also creates the
// org's built-in integration, named "default", which cannot be deleted.
//
// PATCH /{id} changes only the name and the destinations, PATCH /{id}/enable
// switches it on or off, and POST /{id}/rotate issues a new token. A PATCH on
// a missing id succeeds without changing anything.

// incidentIntegrationDefaultName is the built-in integration every org gets.
const incidentIntegrationDefaultName = "default"

// IncidentIntegrationAPI is an integration as the list and the create return it.
type IncidentIntegrationAPI struct {
	ID           string          `json:"id"`
	OrgID        string          `json:"org_id"`
	Name         string          `json:"name"`
	SourceType   string          `json:"source_type"`
	Token        *string         `json:"token,omitempty"` // withheld from a caller who may not rotate it
	Enabled      bool            `json:"enabled"`
	Config       json.RawMessage `json:"config"`
	Destinations []string        `json:"destinations"`
	CreatedBy    string          `json:"created_by"`
	CreatedAt    int64           `json:"created_at"`
	UpdatedAt    int64           `json:"updated_at"`
	URL          *string         `json:"url,omitempty"` // carries the token, so withheld with it
}

// incidentIntegrationCreateAPI is the body of a create.
type incidentIntegrationCreateAPI struct {
	Name         string          `json:"name"`
	SourceType   string          `json:"source_type"`
	Config       json.RawMessage `json:"config,omitempty"`
	Destinations []string        `json:"destinations"`
}

// incidentIntegrationUpdateAPI is the body of a PATCH. An absent field is
// kept; an empty destinations list clears them.
type incidentIntegrationUpdateAPI struct {
	Name         *string   `json:"name,omitempty"`
	Destinations *[]string `json:"destinations,omitempty"`
}

// errIncidentIntegrationsUnsupported marks a server without the API.
var errIncidentIntegrationsUnsupported = errors.New("incident integrations are not available on this server")

// incidentIntegrationUnsupportedOr wraps err as errIncidentIntegrationsUnsupported
// when it is the answer of a server that has no incident integrations: 403
// "Not Supported" from an open-source build, or a 404 for the route itself
// from a release that predates it. A 404 naming the integration is a missing
// object on a server that has the API.
func incidentIntegrationUnsupportedOr(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	body := strings.ToLower(apiErr.Body)
	switch {
	case apiErr.StatusCode == http.StatusForbidden && strings.Contains(body, "not supported"),
		apiErr.StatusCode == http.StatusNotFound && !strings.Contains(body, "integration not found"):
		return fmt.Errorf("%w: %v", errIncidentIntegrationsUnsupported, err)
	}
	return err
}

// incidentIntegrationErrorDiag turns an API error into a diagnostic that says
// what is actually wrong.
func incidentIntegrationErrorDiag(action string, err error) (string, string) {
	if errors.Is(err, errIncidentIntegrationsUnsupported) {
		return "Incident integrations require OpenObserve Enterprise v1.2.0 or later",
			"The server has no incident integrations API. They are an OpenObserve Enterprise feature that " +
				"first shipped in v1.2.0, so this resource cannot be used against an open-source deployment " +
				"or an older release.\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden &&
		strings.Contains(apiErr.Body, "External alert sources not enabled") {
		return "Incidents are disabled on this server",
			"OpenObserve answered 403 \"External alert sources not enabled\". The server runs with incidents " +
				"switched off; set O2_INCIDENTS_ENABLED=true on it to use incident integrations.\n\n" + err.Error()
	}
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		return "Error " + action + " incident integration: permission denied",
			"OpenObserve answered 403. The provider's user needs a role that grants the " +
				"`incident_integrations` resource.\n\n" + err.Error()
	}
	// A create answers 400 "... already exists in org"; a rename onto a taken
	// name fails the unique index and answers 500 with the database's message
	// ("UNIQUE constraint failed", "violates unique constraint", "Duplicate entry").
	if errors.As(err, &apiErr) && incidentIntegrationBodyHas(apiErr.Body, "already exists", "unique", "duplicate") {
		return "Error " + action + " incident integration: name taken",
			"Another incident integration in this organization already has this name; names are unique " +
				"per organization. Choose another name, or import the existing one with `terraform import`.\n\n" +
				err.Error()
	}
	return "Error " + action + " incident integration", err.Error()
}

func incidentIntegrationsPath(orgID string) string {
	return fmt.Sprintf("/api/v2/%s/incidents/integrations", pathEscape(orgID))
}

func incidentIntegrationPath(orgID, id string) string {
	return incidentIntegrationsPath(orgID) + "/" + pathEscape(id)
}

// CreateIncidentIntegration creates an integration and returns it, token included.
func (c *Client) CreateIncidentIntegration(ctx context.Context, orgID string, req incidentIntegrationCreateAPI) (*IncidentIntegrationAPI, error) {
	var out IncidentIntegrationAPI
	if err := c.doJSON(ctx, http.MethodPost, incidentIntegrationsPath(orgID), req, &out); err != nil {
		return nil, incidentIntegrationUnsupportedOr(err)
	}
	if out.ID == "" {
		return nil, fmt.Errorf("OpenObserve created the incident integration but returned no id")
	}
	return &out, nil
}

// ListIncidentIntegrations lists every integration of an org.
func (c *Client) ListIncidentIntegrations(ctx context.Context, orgID string) ([]IncidentIntegrationAPI, error) {
	var out struct {
		Integrations []IncidentIntegrationAPI `json:"integrations"`
	}
	if err := c.doJSON(ctx, http.MethodGet, incidentIntegrationsPath(orgID), nil, &out); err != nil {
		return nil, incidentIntegrationUnsupportedOr(err)
	}
	return out.Integrations, nil
}

// GetIncidentIntegration finds an integration in the list. It returns
// (nil, nil) when absent.
func (c *Client) GetIncidentIntegration(ctx context.Context, orgID, id string) (*IncidentIntegrationAPI, error) {
	all, err := c.ListIncidentIntegrations(ctx, orgID)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, nil
}

// UpdateIncidentIntegration changes the name and/or the destinations.
func (c *Client) UpdateIncidentIntegration(ctx context.Context, orgID, id string, req incidentIntegrationUpdateAPI) error {
	return incidentIntegrationUnsupportedOr(c.do(ctx, http.MethodPatch, incidentIntegrationPath(orgID, id), req))
}

// SetIncidentIntegrationEnabled switches an integration on or off.
func (c *Client) SetIncidentIntegrationEnabled(ctx context.Context, orgID, id string, enabled bool) error {
	body := map[string]bool{"enabled": enabled}
	return incidentIntegrationUnsupportedOr(c.do(ctx, http.MethodPatch, incidentIntegrationPath(orgID, id)+"/enable", body))
}

// RotateIncidentIntegrationToken issues a new token and returns it. The old
// one stops working at once.
func (c *Client) RotateIncidentIntegrationToken(ctx context.Context, orgID, id string) (string, error) {
	var out struct {
		Token string `json:"token"`
	}
	if err := c.doJSON(ctx, http.MethodPost, incidentIntegrationPath(orgID, id)+"/rotate", nil, &out); err != nil {
		return "", incidentIntegrationUnsupportedOr(err)
	}
	if out.Token == "" {
		return "", fmt.Errorf("OpenObserve rotated the incident integration token but returned none")
	}
	return out.Token, nil
}

// DeleteIncidentIntegration deletes an integration. A missing one is not an error.
func (c *Client) DeleteIncidentIntegration(ctx context.Context, orgID, id string) error {
	if err := c.do(ctx, http.MethodDelete, incidentIntegrationPath(orgID, id), nil); err != nil {
		if isNotFound(err) && strings.Contains(strings.ToLower(err.Error()), "integration not found") {
			return nil
		}
		return incidentIntegrationUnsupportedOr(err)
	}
	return nil
}

// incidentIntegrationBodyHas reports whether an error body contains any of
// the lowercase subs, ignoring case.
func incidentIntegrationBodyHas(body string, subs ...string) bool {
	lower := strings.ToLower(body)
	for _, sub := range subs {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

// isIncidentsDisabled reports whether err is the answer of a server that has
// incidents switched off.
func isIncidentsDisabled(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden &&
		strings.Contains(apiErr.Body, "External alert sources not enabled")
}
