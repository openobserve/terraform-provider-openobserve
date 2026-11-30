package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// ---------------------------------------------------------------------------
// On-call teams, members, ownership rules and the routing config
// ---------------------------------------------------------------------------
//
// On-call is an OpenObserve Enterprise feature served under
// /api/{org_id}/oncall, first shipped in v1.2.0. The routes exist only on an
// enterprise build running with O2_ONCALL_ENABLED (the default); anywhere else
// the router has no such path and answers a bare 404, which is told apart from
// a missing object by the JSON error body the on-call handlers always send.

// OncallTeamAPI is a team as the server returns it.
type OncallTeamAPI struct {
	ID          string  `json:"id"`
	OrgID       string  `json:"org_id"`
	Name        string  `json:"name"`
	Timezone    string  `json:"timezone"`
	Description *string `json:"description,omitempty"`
	// ChannelDestinations is null while the team falls back to its escalation
	// policy's destinations, and [] when it deliberately has no channel.
	ChannelDestinations *[]string `json:"channel_destinations,omitempty"`
	CreatedAt           int64     `json:"created_at"`
	UpdatedAt           int64     `json:"updated_at"`
}

// oncallTeamCreateAPI is the body of a team create.
type oncallTeamCreateAPI struct {
	Name        string  `json:"name"`
	Timezone    string  `json:"timezone"`
	Description *string `json:"description,omitempty"`
}

// oncallTeamUpdateAPI is the body of a team update. The server patches: an
// absent field is left alone, so every field is sent, and description is
// sent as null to clear it.
type oncallTeamUpdateAPI struct {
	Name        string  `json:"name"`
	Timezone    string  `json:"timezone"`
	Description *string `json:"description"`
}

// OncallTeamMemberAPI is one membership row.
type OncallTeamMemberAPI struct {
	ID        string `json:"id"`
	TeamID    string `json:"team_id"`
	UserEmail string `json:"user_email"`
}

// OncallRoutingConfigAPI is the org's routing configuration.
type OncallRoutingConfigAPI struct {
	OrgID           string  `json:"org_id"`
	DefaultTeamID   *string `json:"default_team_id"`
	DefaultTeamName *string `json:"default_team_name"`
	UpdatedAt       int64   `json:"updated_at"`
}

// OncallOwnershipRuleAPI is a team's claim on a dimension path.
type OncallOwnershipRuleAPI struct {
	ID         string            `json:"id"`
	OrgID      string            `json:"org_id"`
	TeamID     string            `json:"team_id"`
	Dimensions map[string]string `json:"dimensions"`
	CreatedAt  int64             `json:"created_at"`
	UpdatedAt  int64             `json:"updated_at"`
}

type oncallOwnershipRuleWriteAPI struct {
	TeamID     string            `json:"team_id"`
	Dimensions map[string]string `json:"dimensions"`
}

// OncallTeamChannelAPI is a team's channel as GET/PUT .../channel answer it.
// Destinations is the effective list: the policy's when Source is "policy".
type OncallTeamChannelAPI struct {
	TeamID                   string   `json:"team_id"`
	Destinations             []string `json:"destinations"`
	Source                   string   `json:"source"`
	SlackChannelSet          bool     `json:"slack_channel_set"`
	SlackChannelName         *string  `json:"slack_channel_name"`
	SlackSameRoomDestination *string  `json:"slack_same_room_destination"`
}

// oncallTeamChannelWriteAPI is the body of a channel PUT. A nil Destinations
// is left out, which puts the team back on its policy's destinations; an
// empty, non-nil slice means no channel at all.
type oncallTeamChannelWriteAPI struct {
	Destinations             *[]string `json:"destinations,omitempty"`
	SlackSameRoomDestination *string   `json:"slack_same_room_destination,omitempty"`
}

// errOncallCoreUnavailable marks a server without the on-call API.
var errOncallCoreUnavailable = errors.New("on-call is not available on this server")

// oncallCoreMessage returns the message of an on-call JSON error body, or ""
// when the body is not one (a router 404 for a path it does not serve).
func oncallCoreMessage(body string) string {
	var out struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &out) != nil {
		return ""
	}
	return out.Message
}

// oncallCoreUnavailableOr wraps err as errOncallCoreUnavailable when it is the
// answer of a server that has no on-call routes: a 404 without the JSON body
// every on-call handler sends, or 403 "Not Supported".
func oncallCoreUnavailableOr(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.StatusCode == http.StatusNotFound && oncallCoreMessage(apiErr.Body) == "",
		apiErr.StatusCode == http.StatusForbidden && strings.Contains(apiErr.Body, "Not Supported"):
		return fmt.Errorf("%w: %v", errOncallCoreUnavailable, err)
	}
	return err
}

// oncallCoreMissing reports whether err is a 404 an on-call handler sent for
// a missing object (a team, a member, a rule), as opposed to a missing route.
func oncallCoreMissing(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound &&
		oncallCoreMessage(apiErr.Body) != ""
}

// oncallCoreErrorDiag turns an on-call API error into a diagnostic that says
// what to do about it.
func oncallCoreErrorDiag(action, what string, err error) (string, string) {
	if errors.Is(err, errOncallCoreUnavailable) {
		detail := "The server has no on-call API. On-call is an OpenObserve Enterprise feature that first shipped " +
			"in v1.2.0, and it is switched off when the server runs with O2_ONCALL_ENABLED=false. It cannot be " +
			"used against an open-source deployment or an older release."
		if strings.Contains(err.Error(), "Organization not found") {
			// The server gives the same answer for an organization it does not have.
			detail += " The server answers the same \"Organization not found\" for an organization that does " +
				"not exist, so also check `org_id`."
		}
		return "On-call requires OpenObserve Enterprise v1.2.0 or later with on-call enabled", detail + "\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		msg := oncallCoreMessage(apiErr.Body)
		if msg == "" {
			msg = apiErr.Body
		}
		switch apiErr.StatusCode {
		case http.StatusForbidden:
			return "Error " + action + " " + what + ": permission denied",
				"OpenObserve answered 403. The provider's user needs a role that grants the `oncall` resource " +
					"(on-call configuration is an administrative permission).\n\n" + err.Error()
		case http.StatusBadRequest, http.StatusConflict, http.StatusNotFound:
			return "Error " + action + " " + what, msg
		}
	}
	return "Error " + action + " " + what, err.Error()
}

func oncallCorePath(orgID string) string {
	return fmt.Sprintf("/api/%s/oncall", pathEscape(orgID))
}

func oncallTeamPath(orgID, teamID string) string {
	return oncallCorePath(orgID) + "/teams/" + pathEscape(teamID)
}

// CreateOncallTeam creates a team. The server also creates the team's default
// escalation policy.
func (c *Client) CreateOncallTeam(ctx context.Context, orgID string, req oncallTeamCreateAPI) (*OncallTeamAPI, error) {
	var out OncallTeamAPI
	if err := c.doJSON(ctx, http.MethodPost, oncallCorePath(orgID)+"/teams", req, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	if out.ID == "" {
		return nil, fmt.Errorf("OpenObserve created the on-call team but returned no id")
	}
	return &out, nil
}

// GetOncallTeam reads a team. It returns (nil, nil) when absent.
func (c *Client) GetOncallTeam(ctx context.Context, orgID, teamID string) (*OncallTeamAPI, error) {
	var out OncallTeamAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallTeamPath(orgID, teamID), nil, &out); err != nil {
		if oncallCoreMissing(err) {
			return nil, nil
		}
		return nil, oncallCoreUnavailableOr(err)
	}
	if out.ID == "" {
		return nil, nil
	}
	return &out, nil
}

// ListOncallTeams lists the org's teams, ordered by id.
func (c *Client) ListOncallTeams(ctx context.Context, orgID string) ([]OncallTeamAPI, error) {
	var out []OncallTeamAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallCorePath(orgID)+"/teams", nil, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	return out, nil
}

// UpdateOncallTeam patches a team and returns it as stored.
func (c *Client) UpdateOncallTeam(ctx context.Context, orgID, teamID string, req oncallTeamUpdateAPI) (*OncallTeamAPI, error) {
	var out OncallTeamAPI
	if err := c.doJSON(ctx, http.MethodPut, oncallTeamPath(orgID, teamID), req, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	return &out, nil
}

// DeleteOncallTeam deletes a team with its members, schedule, policy and
// ownership rules. A missing team is not an error.
func (c *Client) DeleteOncallTeam(ctx context.Context, orgID, teamID string) error {
	if err := c.do(ctx, http.MethodDelete, oncallTeamPath(orgID, teamID), nil); err != nil {
		if oncallCoreMissing(err) {
			return nil
		}
		return oncallCoreUnavailableOr(err)
	}
	return nil
}

// ListOncallTeamMembers lists a team's members. It returns (nil, false, nil)
// when the team does not exist.
func (c *Client) ListOncallTeamMembers(ctx context.Context, orgID, teamID string) ([]OncallTeamMemberAPI, bool, error) {
	var out []OncallTeamMemberAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallTeamPath(orgID, teamID)+"/members", nil, &out); err != nil {
		if oncallCoreMissing(err) {
			return nil, false, nil
		}
		return nil, false, oncallCoreUnavailableOr(err)
	}
	return out, true, nil
}

// AddOncallTeamMember adds one person to a team; adding a member twice is a
// no-op on the server. It returns the team's roster afterwards.
func (c *Client) AddOncallTeamMember(ctx context.Context, orgID, teamID, email string) ([]OncallTeamMemberAPI, error) {
	var out []OncallTeamMemberAPI
	body := map[string]string{"user_email": email}
	if err := c.doJSON(ctx, http.MethodPost, oncallTeamPath(orgID, teamID)+"/members", body, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	return out, nil
}

// RemoveOncallTeamMember takes one person off a team. A missing team or
// member is not an error.
func (c *Client) RemoveOncallTeamMember(ctx context.Context, orgID, teamID, email string) error {
	p := oncallTeamPath(orgID, teamID) + "/members?user_email=" + url.QueryEscape(email)
	if err := c.do(ctx, http.MethodDelete, p, nil); err != nil {
		if oncallCoreMissing(err) {
			return nil
		}
		return oncallCoreUnavailableOr(err)
	}
	return nil
}

// GetOncallRoutingConfig reads the org's routing configuration. An org that
// never set it reads with a null default_team_id.
func (c *Client) GetOncallRoutingConfig(ctx context.Context, orgID string) (*OncallRoutingConfigAPI, error) {
	var out OncallRoutingConfigAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallCorePath(orgID)+"/routing/config", nil, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	return &out, nil
}

// SetOncallRoutingConfig nominates the org's default team, or clears it when
// teamID is nil.
func (c *Client) SetOncallRoutingConfig(ctx context.Context, orgID string, teamID *string) (*OncallRoutingConfigAPI, error) {
	body := map[string]any{}
	if teamID != nil {
		body["default_team_id"] = *teamID
	}
	var out OncallRoutingConfigAPI
	if err := c.doJSON(ctx, http.MethodPut, oncallCorePath(orgID)+"/routing/config", body, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	return &out, nil
}

// CreateOncallOwnershipRule claims a dimension path for a team.
func (c *Client) CreateOncallOwnershipRule(ctx context.Context, orgID string, req oncallOwnershipRuleWriteAPI) (*OncallOwnershipRuleAPI, error) {
	var out OncallOwnershipRuleAPI
	if err := c.doJSON(ctx, http.MethodPost, oncallCorePath(orgID)+"/ownership", req, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	if out.ID == "" {
		return nil, fmt.Errorf("OpenObserve created the ownership rule but returned no id")
	}
	return &out, nil
}

// GetOncallOwnershipRule finds one rule in the org's list; the server has no
// single-rule read. It returns (nil, nil) when absent.
func (c *Client) GetOncallOwnershipRule(ctx context.Context, orgID, ruleID string) (*OncallOwnershipRuleAPI, error) {
	var out []OncallOwnershipRuleAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallCorePath(orgID)+"/ownership", nil, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	for i := range out {
		if out[i].ID == ruleID {
			return &out[i], nil
		}
	}
	return nil, nil
}

// UpdateOncallOwnershipRule replaces a rule's team and dimensions.
func (c *Client) UpdateOncallOwnershipRule(ctx context.Context, orgID, ruleID string, req oncallOwnershipRuleWriteAPI) (*OncallOwnershipRuleAPI, error) {
	var out OncallOwnershipRuleAPI
	if err := c.doJSON(ctx, http.MethodPut, oncallCorePath(orgID)+"/ownership/"+pathEscape(ruleID), req, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	return &out, nil
}

// DeleteOncallOwnershipRule deletes a rule. A missing rule is not an error.
func (c *Client) DeleteOncallOwnershipRule(ctx context.Context, orgID, ruleID string) error {
	if err := c.do(ctx, http.MethodDelete, oncallCorePath(orgID)+"/ownership/"+pathEscape(ruleID), nil); err != nil {
		if oncallCoreMissing(err) {
			return nil
		}
		return oncallCoreUnavailableOr(err)
	}
	return nil
}

// GetOncallTeamChannel reads a team's channel. It returns (nil, nil) when the
// team does not exist.
func (c *Client) GetOncallTeamChannel(ctx context.Context, orgID, teamID string) (*OncallTeamChannelAPI, error) {
	var out OncallTeamChannelAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallTeamPath(orgID, teamID)+"/channel", nil, &out); err != nil {
		if oncallCoreMissing(err) {
			return nil, nil
		}
		return nil, oncallCoreUnavailableOr(err)
	}
	return &out, nil
}

// SetOncallTeamChannel writes a team's channel and returns it as now read.
func (c *Client) SetOncallTeamChannel(ctx context.Context, orgID, teamID string, req oncallTeamChannelWriteAPI) (*OncallTeamChannelAPI, error) {
	var out OncallTeamChannelAPI
	if err := c.doJSON(ctx, http.MethodPut, oncallTeamPath(orgID, teamID)+"/channel", req, &out); err != nil {
		return nil, oncallCoreUnavailableOr(err)
	}
	return &out, nil
}
