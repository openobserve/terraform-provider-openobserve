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
// Saved views
// ---------------------------------------------------------------------------
//
// A saved view is a named snapshot of the logs, traces or metrics explorer
// page: the query, time range and layout, as an opaque document the UI
// writes. It is served by /api/{org_id}/savedviews in the open-source and
// Enterprise editions.
//
// A missing view is answered with 400 "... does not exist", not 404, and a
// delete of a missing view succeeds.

// SavedViewAPI is a saved view as the server returns it.
type SavedViewAPI struct {
	OrgID    string          `json:"org_id"`
	Data     json.RawMessage `json:"data"`
	ViewID   string          `json:"view_id"`
	ViewName string          `json:"view_name"`
	ViewType *string         `json:"view_type,omitempty"`
}

// savedViewCreateAPI is the body of a create. The type cannot change later.
type savedViewCreateAPI struct {
	Data     json.RawMessage `json:"data"`
	ViewName string          `json:"view_name"`
	ViewType string          `json:"view_type"`
}

// savedViewUpdateAPI is the body of an update, which replaces the data and
// the name and keeps the type.
type savedViewUpdateAPI struct {
	Data     json.RawMessage `json:"data"`
	ViewName string          `json:"view_name"`
}

func savedViewsPath(orgID string) string {
	return fmt.Sprintf("/api/%s/savedviews", pathEscape(orgID))
}

func savedViewPath(orgID, id string) string {
	return savedViewsPath(orgID) + "/" + pathEscape(id)
}

// isSavedViewMissing reports the answer to a read or an update of a view that
// does not exist: 400 with the store's "does not exist".
func isSavedViewMissing(err error) bool {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusNotFound ||
		(apiErr.StatusCode == http.StatusBadRequest && strings.Contains(apiErr.Body, "does not exist"))
}

// CreateSavedView creates a view and returns its ID.
func (c *Client) CreateSavedView(ctx context.Context, orgID string, req savedViewCreateAPI) (string, error) {
	var out struct {
		ViewID string `json:"view_id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, savedViewsPath(orgID), req, &out); err != nil {
		return "", err
	}
	if out.ViewID == "" {
		return "", fmt.Errorf("OpenObserve created the saved view but returned no view_id")
	}
	return out.ViewID, nil
}

// GetSavedView reads a view. It returns (nil, nil) when absent.
func (c *Client) GetSavedView(ctx context.Context, orgID, id string) (*SavedViewAPI, error) {
	var out SavedViewAPI
	if err := c.doJSON(ctx, http.MethodGet, savedViewPath(orgID, id), nil, &out); err != nil {
		if isSavedViewMissing(err) {
			return nil, nil
		}
		return nil, err
	}
	if out.ViewID == "" {
		return nil, nil
	}
	return &out, nil
}

// UpdateSavedView replaces a view's data and name.
func (c *Client) UpdateSavedView(ctx context.Context, orgID, id string, req savedViewUpdateAPI) error {
	return c.do(ctx, http.MethodPut, savedViewPath(orgID, id), req)
}

// DeleteSavedView removes a view. The server answers a missing one with success.
func (c *Client) DeleteSavedView(ctx context.Context, orgID, id string) error {
	return c.deleteIgnoreMissing(ctx, savedViewPath(orgID, id))
}
