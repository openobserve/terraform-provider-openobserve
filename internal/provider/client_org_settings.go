package provider

import (
	"context"
	"fmt"
	"net/http"
)

// ---------------------------------------------------------------------------
// Organization settings
// ---------------------------------------------------------------------------
//
// An org's settings are served by /api/{org_id}/settings in every edition.
// A GET of an org that has none returns the defaults without storing them, so
// those that come from the server's environment (the scrape interval, the
// theme colors) follow it until something is written. Each node serves the
// settings from its own cache, which learns of a write made through another
// node shortly after. A POST is a
// merge: each field present in the body replaces the stored value and an
// absent one is kept; a body with no field the server applies is refused with
// 400 "No valid field found".
//
// On v1.2.0 the POST accepts but ignores streaming_aggregation_enabled and
// min_auto_refresh_interval, so they are read-only here. The theme colors and
// max_series_per_query can be set but never unset again.

// OrgSettingsCrossLinkFieldAPI is a field a cross link applies to.
type OrgSettingsCrossLinkFieldAPI struct {
	Name string `json:"name"`
	// Alias is filled in by the server when it resolves a query's schema; a
	// write never sets it.
	Alias *string `json:"alias,omitempty"`
}

// OrgSettingsCrossLinkAPI is a link shown next to log records.
type OrgSettingsCrossLinkAPI struct {
	Name   string                         `json:"name"`
	URL    string                         `json:"url"`
	Fields []OrgSettingsCrossLinkFieldAPI `json:"fields"`
}

// OrgSettingsAPI is the org settings as read, and the body of a write, where
// a nil field is left out and so kept.
type OrgSettingsAPI struct {
	ScrapeInterval        *int64                     `json:"scrape_interval,omitempty"`
	TraceIDFieldName      *string                    `json:"trace_id_field_name,omitempty"`
	SpanIDFieldName       *string                    `json:"span_id_field_name,omitempty"`
	ToggleIngestionLogs   *bool                      `json:"toggle_ingestion_logs,omitempty"`
	EnableStreamingSearch *bool                      `json:"enable_streaming_search,omitempty"`
	LightModeThemeColor   *string                    `json:"light_mode_theme_color,omitempty"`
	DarkModeThemeColor    *string                    `json:"dark_mode_theme_color,omitempty"`
	MaxSeriesPerQuery     *int64                     `json:"max_series_per_query,omitempty"`
	UsageStreamEnabled    *bool                      `json:"usage_stream_enabled,omitempty"`
	RedInsightsEnabled    *bool                      `json:"red_insights_enabled,omitempty"`
	AIRCAThreadToolOutput *bool                      `json:"ai_rca_thread_tool_output,omitempty"`
	ClaimParserFunction   *string                    `json:"claim_parser_function,omitempty"` // Enterprise only
	CrossLinks            *[]OrgSettingsCrossLinkAPI `json:"cross_links,omitempty"`

	// Read only: the v1.2.0 POST ignores them.
	StreamingAggregationEnabled *bool  `json:"streaming_aggregation_enabled,omitempty"`
	MinAutoRefreshInterval      *int64 `json:"min_auto_refresh_interval,omitempty"`
}

func orgSettingsPath(orgID string) string {
	return fmt.Sprintf("/api/%s/settings", pathEscape(orgID))
}

// GetOrgSettings reads an org's settings, or the defaults when none were
// ever written.
func (c *Client) GetOrgSettings(ctx context.Context, orgID string) (*OrgSettingsAPI, error) {
	var out struct {
		Data OrgSettingsAPI `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, orgSettingsPath(orgID), nil, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// UpdateOrgSettings merges the non-nil fields of in into an org's settings.
func (c *Client) UpdateOrgSettings(ctx context.Context, orgID string, in OrgSettingsAPI) error {
	return c.do(ctx, http.MethodPost, orgSettingsPath(orgID), in)
}
