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
// On-call schedules
// ---------------------------------------------------------------------------
//
// A team's schedule is a singleton: GET and PUT /api/{org_id}/oncall/teams/
// {team_id}/schedule, an OpenObserve Enterprise v1.2.0 feature that is on
// unless the server runs with O2_ONCALL_ENABLED=false. An open-source build,
// a server with on-call off, and a release before v1.2.0 do not register the
// routes at all and answer 404; a 403 "Not Supported" is handled the same way
// in case a build ever registers them without the enterprise handlers.
//
// The PUT replaces the whole schedule: rotations absent from the body are
// removed. The GET answers 200 with `null` when the team has no schedule,
// including when the team does not exist. Everything is in microseconds.

// OncallTimeWindowAPI is a restriction: when a shift rule applies, in the
// schedule's timezone. Days are 0 (Monday) to 6 (Sunday); empty means every
// day. The server refuses null for days.
type OncallTimeWindowAPI struct {
	Days        []int64 `json:"days"`
	StartMinute int64   `json:"start_minute"`
	EndMinute   int64   `json:"end_minute"`
}

// OncallShiftRuleAPI is one layer of a rotation. The server refuses null for
// members and restrictions, so both are always sent as arrays.
type OncallShiftRuleAPI struct {
	Name         string                `json:"name"`
	Members      []string              `json:"members"`
	ShiftMicros  int64                 `json:"shift_micros"`
	AnchorMicros int64                 `json:"anchor_micros"`
	Priority     int64                 `json:"priority"`
	Restrictions []OncallTimeWindowAPI `json:"restrictions"`
	StartsAt     *int64                `json:"starts_at,omitempty"`
	EndsAt       *int64                `json:"ends_at,omitempty"`
}

// OncallRotationAPI is one rotation. Its id is chosen by the client; the
// server stores it as sent and only generates ids for the rotations it seeds
// itself when members are added to a team without a schedule.
type OncallRotationAPI struct {
	ID         string               `json:"id"`
	Name       string               `json:"name"`
	ShiftRules []OncallShiftRuleAPI `json:"shift_rules"`
	// Source is "default" on a rotation the server seeded; a PUT clears it.
	Source *string `json:"source,omitempty"`
}

// OncallScheduleAPI is a team's schedule as the server returns it. The GET
// also carries the overrides and unavailability in force, which have their
// own endpoints and are ignored here.
type OncallScheduleAPI struct {
	ID        string              `json:"id"`
	OrgID     string              `json:"org_id"`
	TeamID    string              `json:"team_id"`
	Timezone  string              `json:"timezone"`
	Rotations []OncallRotationAPI `json:"rotations"`
	CreatedAt int64               `json:"created_at"`
	UpdatedAt int64               `json:"updated_at"`
}

// oncallScheduleWriteAPI is the body of a PUT. An absent timezone means the
// team's own timezone.
type oncallScheduleWriteAPI struct {
	Timezone  *string             `json:"timezone,omitempty"`
	Rotations []OncallRotationAPI `json:"rotations"`
}

// errOncallScheduleUnavailable marks a server without on-call schedules.
var errOncallScheduleUnavailable = errors.New("on-call schedules are not available on this server")

// errOncallTeamNotFound marks a PUT for a team that does not exist.
var errOncallTeamNotFound = errors.New("on-call team not found")

// oncallScheduleClassify wraps the answers that mean "no on-call here" and
// "no such team" in sentinel errors. A 404 naming the team is a missing team;
// any other 404 is the route itself missing (on-call disabled or a release
// older than v1.2.0).
func oncallScheduleClassify(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	body := strings.ToLower(apiErr.Body)
	switch {
	case apiErr.StatusCode == http.StatusNotFound && strings.Contains(body, "on-call team"):
		return fmt.Errorf("%w: %v", errOncallTeamNotFound, err)
	case apiErr.StatusCode == http.StatusNotFound,
		apiErr.StatusCode == http.StatusForbidden && strings.Contains(body, "not supported"):
		return fmt.Errorf("%w: %v", errOncallScheduleUnavailable, err)
	}
	return err
}

// oncallScheduleErrorDiag turns a schedule API error into a diagnostic.
func oncallScheduleErrorDiag(action string, err error) (string, string) {
	if errors.Is(err, errOncallScheduleUnavailable) {
		return "On-call schedules require OpenObserve Enterprise v1.2.0 or later with on-call enabled",
			"The server has no on-call schedule API. On-call is an OpenObserve Enterprise feature that first " +
				"shipped in v1.2.0 and is turned off by O2_ONCALL_ENABLED=false, so this resource cannot be used " +
				"against an open-source deployment, an older release, or a server with on-call disabled.\n\n" +
				err.Error()
	}
	if errors.Is(err, errOncallTeamNotFound) {
		return "On-call team not found",
			"The team named by `team_id` does not exist in this organization. Create it first, for example " +
				"with an `openobserve_oncall_team` resource, and pass its `id`.\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusForbidden:
			return "Error " + action + " on-call schedule: permission denied",
				"OpenObserve answered 403. The provider's user needs permission to read and update the " +
					"organization's on-call configuration.\n\n" + err.Error()
		case http.StatusBadRequest:
			return "OpenObserve refused the on-call schedule",
				oncallScheduleMessage(apiErr.Body) + oncallScheduleRefusalHint(apiErr.Body) +
					"\n\n" + err.Error()
		}
	}
	return "Error " + action + " on-call schedule", err.Error()
}

// oncallScheduleMessage extracts the server's message from an error body.
func oncallScheduleMessage(body string) string {
	var env struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &env) == nil && env.Message != "" {
		return env.Message
	}
	return body
}

// oncallScheduleRefusalHint adds what to do in Terraform for the refusals
// that name state held elsewhere.
func oncallScheduleRefusalHint(body string) string {
	lower := strings.ToLower(body)
	switch {
	case strings.Contains(lower, "escalation policy pages"):
		return "\n\nThe team's escalation policy names a rotation this schedule no longer has. Keep the rotation " +
			"until the policy (for example the `openobserve_oncall_escalation_policy` resource) no longer " +
			"targets it: a policy that references this schedule is updated after it, so drop the rotation from " +
			"the policy in one apply and from the schedule in the next."
	case strings.Contains(lower, "delete the cover"):
		return "\n\nSomebody is covering a rotation this schedule no longer has. Delete that override in the " +
			"OpenObserve UI (or via DELETE /api/{org_id}/oncall/teams/{team_id}/overrides/{id}) first, or keep " +
			"the rotation."
	case strings.Contains(lower, "add them to the team first"):
		return "\n\nEvery member of a shift rule must already be on the team. Add them with " +
			"`openobserve_oncall_team_member` resources and reference those resources from the schedule, so " +
			"Terraform adds the members first."
	}
	return ""
}

func oncallSchedulePath(orgID, teamID string) string {
	return fmt.Sprintf("/api/%s/oncall/teams/%s/schedule", pathEscape(orgID), pathEscape(teamID))
}

// GetOncallSchedule reads a team's schedule. It returns (nil, nil) when the
// team has none, which is also the answer for a team that does not exist.
func (c *Client) GetOncallSchedule(ctx context.Context, orgID, teamID string) (*OncallScheduleAPI, error) {
	var out *OncallScheduleAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallSchedulePath(orgID, teamID), nil, &out); err != nil {
		return nil, oncallScheduleClassify(err)
	}
	return out, nil
}

// PutOncallSchedule replaces a team's schedule and returns it as stored.
func (c *Client) PutOncallSchedule(ctx context.Context, orgID, teamID string, body oncallScheduleWriteAPI) (*OncallScheduleAPI, error) {
	if body.Rotations == nil {
		body.Rotations = []OncallRotationAPI{}
	}
	var out *OncallScheduleAPI
	if err := c.doJSON(ctx, http.MethodPut, oncallSchedulePath(orgID, teamID), body, &out); err != nil {
		return nil, oncallScheduleClassify(err)
	}
	if out == nil {
		return nil, fmt.Errorf("OpenObserve saved the schedule of team %q but returned no schedule", teamID)
	}
	return out, nil
}

// OncallSchedulePresetAPI is one entry of the preset catalogue. Inputs is a
// recursive form description, kept as raw JSON.
type OncallSchedulePresetAPI struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Layers      []string        `json:"layers"`
	Inputs      json.RawMessage `json:"inputs"`
}

// ListOncallSchedulePresets reads the catalogue of schedule presets, which
// is compiled into the server.
func (c *Client) ListOncallSchedulePresets(ctx context.Context, orgID string) ([]OncallSchedulePresetAPI, error) {
	var out []OncallSchedulePresetAPI
	path := fmt.Sprintf("/api/%s/oncall/schedule-presets", pathEscape(orgID))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, oncallScheduleClassify(err)
	}
	return out, nil
}

// oncallScheduleTeamTimezone reads the timezone of an on-call team, the one
// a schedule saved without a timezone takes. It returns "" when the team
// does not exist.
func (c *Client) oncallScheduleTeamTimezone(ctx context.Context, orgID, teamID string) (string, error) {
	var out struct {
		Timezone string `json:"timezone"`
	}
	path := fmt.Sprintf("/api/%s/oncall/teams/%s", pathEscape(orgID), pathEscape(teamID))
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		err = oncallScheduleClassify(err)
		if errors.Is(err, errOncallTeamNotFound) {
			return "", nil
		}
		return "", err
	}
	return out.Timezone, nil
}
