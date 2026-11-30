package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ---------------------------------------------------------------------------
// Alert calibration config
// ---------------------------------------------------------------------------
//
// Alert calibration periodically reviews an org's alerts for noise, silence
// and delivery failures. Its one-per-org config is served by
// /api/v2/{org_id}/alert_calibration/config, an OpenObserve Enterprise
// feature: an open-source server has no such route (404), and an Enterprise
// server with O2_ALERT_CALIBRATION_ENABLED=false answers 404 "Alert
// calibration is disabled".
//
// A GET of an org nobody configured creates the row with the defaults. A PUT
// is a partial update: an absent field keeps its stored value. Unknown fields
// are refused.

// The server's defaults and bounds (infra/table/alert_calibration.rs,
// o2_enterprise alert_calibration_service/org_config.rs).
const (
	alertCalibrationDefaultEnabled   = true
	alertCalibrationDefaultFrequency = 1440
	alertCalibrationDefaultWindow    = 43200
	alertCalibrationMinFrequency     = 60
	alertCalibrationMaxFrequency     = 43200
	alertCalibrationMinWindow        = 1
	alertCalibrationMaxWindow        = 129600
)

// AlertCalibrationConfigAPI is the org's config, as read and as written.
type AlertCalibrationConfigAPI struct {
	Enabled          bool  `json:"enabled"`
	FrequencyMinutes int64 `json:"frequency_minutes"`
	WindowMinutes    int64 `json:"window_minutes"`
}

// errAlertCalibrationUnsupported marks a server without the API.
var errAlertCalibrationUnsupported = errors.New("alert calibration is not available on this server")

// errAlertCalibrationDisabled marks a server with alert calibration switched off.
var errAlertCalibrationDisabled = errors.New("alert calibration is disabled on this server")

func alertCalibrationErrorOr(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		return err
	}
	if strings.Contains(strings.ToLower(apiErr.Body), "alert calibration is disabled") {
		return fmt.Errorf("%w: %v", errAlertCalibrationDisabled, err)
	}
	return fmt.Errorf("%w: %v", errAlertCalibrationUnsupported, err)
}

// alertCalibrationErrorDiag turns an API error into a diagnostic that says
// what is actually wrong.
func alertCalibrationErrorDiag(action string, err error) (string, string) {
	switch {
	case errors.Is(err, errAlertCalibrationDisabled):
		return "Alert calibration is disabled on this server",
			"OpenObserve answered 404 \"Alert calibration is disabled\". The server runs with alert calibration " +
				"switched off; set O2_ALERT_CALIBRATION_ENABLED=true on it to manage its config.\n\n" + err.Error()
	case errors.Is(err, errAlertCalibrationUnsupported):
		return "Alert calibration requires OpenObserve Enterprise v1.2.0 or later",
			"The server has no alert calibration API. It is an OpenObserve Enterprise feature that first " +
				"shipped in v1.2.0, so this resource cannot be used against an open-source deployment or an " +
				"older release.\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		return "Error " + action + " alert calibration config: permission denied",
			"OpenObserve answered 403. The provider's user needs permission to read and update the " +
				"organization's alert calibration.\n\n" + err.Error()
	}
	return "Error " + action + " alert calibration config", err.Error()
}

func alertCalibrationConfigPath(orgID string) string {
	return fmt.Sprintf("/api/v2/%s/alert_calibration/config", pathEscape(orgID))
}

// GetAlertCalibrationConfig reads an org's config, which the server creates
// with the defaults on the first read.
func (c *Client) GetAlertCalibrationConfig(ctx context.Context, orgID string) (*AlertCalibrationConfigAPI, error) {
	var out AlertCalibrationConfigAPI
	if err := c.doJSON(ctx, http.MethodGet, alertCalibrationConfigPath(orgID), nil, &out); err != nil {
		return nil, alertCalibrationErrorOr(err)
	}
	return &out, nil
}

// PutAlertCalibrationConfig writes every field of an org's config and returns
// what the server stored.
func (c *Client) PutAlertCalibrationConfig(ctx context.Context, orgID string, in AlertCalibrationConfigAPI) (*AlertCalibrationConfigAPI, error) {
	var out AlertCalibrationConfigAPI
	if err := c.doJSON(ctx, http.MethodPut, alertCalibrationConfigPath(orgID), in, &out); err != nil {
		return nil, alertCalibrationErrorOr(err)
	}
	return &out, nil
}
