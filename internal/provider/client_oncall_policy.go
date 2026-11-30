package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ---------------------------------------------------------------------------
// On-call escalation policies
// ---------------------------------------------------------------------------
//
// Every on-call team has exactly one escalation policy. The server creates it
// with the team (and on the first read of a team that has none), so there is
// no create or delete: GET and PUT /api/{org_id}/oncall/teams/{team_id}/policy
// read and replace it. On-call is an OpenObserve Enterprise feature that first
// shipped in v1.2.0. The routes exist only on an enterprise build with on-call
// enabled; any other server answers 404 for them.
//
// A PUT replaces `rungs` wholesale. `destinations` and `l0` are left as they
// are when absent, so the provider always sends both.

// OncallPolicyTargetAPI is one thing a step pages: a rotation (`rotation_id`,
// with `mode` "all" for everyone on it, absent for whoever is on call), a
// team member (`email`), or the whole team.
type OncallPolicyTargetAPI struct {
	Kind       string `json:"kind"`
	RotationID string `json:"rotation_id,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Email      string `json:"email,omitempty"`
}

// OncallPolicyStepAPI is one step of a ladder: when it fires, measured from
// when the page opened, and everyone it pages at once.
type OncallPolicyStepAPI struct {
	AfterMicros int64                   `json:"after_micros"`
	Targets     []OncallPolicyTargetAPI `json:"targets"`
}

// OncallPolicyRungAPI is one priority's ladder and the channels it pages on.
type OncallPolicyRungAPI struct {
	Priority int64                 `json:"priority"`
	Steps    []OncallPolicyStepAPI `json:"steps"`
	Channels []string              `json:"channels"`
}

// OncallPolicyL0ModesAPI is the L0 mode per priority; P4 also covers P5.
type OncallPolicyL0ModesAPI struct {
	P1 string `json:"P1"`
	P2 string `json:"P2"`
	P3 string `json:"P3"`
	P4 string `json:"P4"`
}

// OncallPolicyL0API is how the AI SRE agent relates to the team's paging.
type OncallPolicyL0API struct {
	Mode                OncallPolicyL0ModesAPI `json:"mode"`
	TriageBudgetSeconds int64                  `json:"triage_budget_seconds"`
	AllowPromotion      bool                   `json:"allow_promotion"`
	MaxPromotionSteps   int64                  `json:"max_promotion_steps"`
	AllowDowngrade      bool                   `json:"allow_downgrade"`
	AllowSuppress       bool                   `json:"allow_suppress"`
}

// OncallPolicyAPI is a team's escalation policy as the server returns it.
type OncallPolicyAPI struct {
	ID           string                `json:"id"`
	OrgID        string                `json:"org_id"`
	TeamID       string                `json:"team_id"`
	Rungs        []OncallPolicyRungAPI `json:"rungs"`
	Destinations []string              `json:"destinations"`
	L0           OncallPolicyL0API     `json:"l0"`
}

// oncallPolicyWriteAPI is the body of a PUT.
type oncallPolicyWriteAPI struct {
	Rungs        []OncallPolicyRungAPI `json:"rungs"`
	Destinations []string              `json:"destinations"`
	L0           OncallPolicyL0API     `json:"l0"`
}

// oncallPolicyL0Defaults is the L0 block the server gives every new policy
// (L0Policy::defaults in src/config/src/meta/oncall/agent.rs).
func oncallPolicyL0Defaults() OncallPolicyL0API {
	return OncallPolicyL0API{
		Mode:                OncallPolicyL0ModesAPI{P1: "parallel", P2: "gate", P3: "gate", P4: "only"},
		TriageBudgetSeconds: 90,
		AllowPromotion:      true,
		MaxPromotionSteps:   2,
		AllowDowngrade:      true,
		AllowSuppress:       false,
	}
}

// oncallPolicyResetBody is what deleting the resource writes: the server's
// whole-team ladder (EscalationPolicy::whole_team_fallback), which is also
// what a team without rotations starts with, no destinations, and the
// default L0 block. The server treats that ladder as untouched, so the next
// schedule change regenerates the team's rotation-based default.
func oncallPolicyResetBody() oncallPolicyWriteAPI {
	const minute = int64(60_000_000)
	wholeTeam := func(delays ...int64) []OncallPolicyStepAPI {
		steps := make([]OncallPolicyStepAPI, 0, len(delays))
		for _, d := range delays {
			steps = append(steps, OncallPolicyStepAPI{
				AfterMicros: d,
				Targets:     []OncallPolicyTargetAPI{{Kind: "whole_team"}},
			})
		}
		return steps
	}
	return oncallPolicyWriteAPI{
		Rungs: []OncallPolicyRungAPI{
			{Priority: 1, Steps: wholeTeam(0, 5*minute, 15*minute), Channels: []string{"email"}},
			{Priority: 2, Steps: wholeTeam(0, 15*minute), Channels: []string{"email"}},
			{Priority: 3, Steps: wholeTeam(0, 30*minute), Channels: []string{"email"}},
			{Priority: 4, Steps: []OncallPolicyStepAPI{}, Channels: []string{}},
			{Priority: 5, Steps: []OncallPolicyStepAPI{}, Channels: []string{}},
		},
		Destinations: []string{},
		L0:           oncallPolicyL0Defaults(),
	}
}

// errOncallPolicyUnsupported marks a server without on-call.
var errOncallPolicyUnsupported = errors.New("on-call is not available on this server")

// oncallPolicyUnsupportedOr wraps err as errOncallPolicyUnsupported when it is
// the answer of a server that has no on-call: a 404 for the route itself from
// an open-source build, an older release or a server with on-call switched
// off, or the 403 "Not Supported" the handlers keep for a non-enterprise
// build. A 404 naming the team ("on-call team `x` not found") is a missing
// team on a server that has the API.
func oncallPolicyUnsupportedOr(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(apiErr.Body), "not supported"),
		apiErr.StatusCode == http.StatusNotFound && !isOncallTeamNotFound(err):
		return fmt.Errorf("%w: %v", errOncallPolicyUnsupported, err)
	}
	return err
}

// isOncallTeamNotFound reports whether err is the server's 404 for a team
// that does not exist.
func isOncallTeamNotFound(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound &&
		strings.Contains(apiErr.Body, "on-call team") && strings.Contains(apiErr.Body, "not found")
}

// oncallPolicyErrorDiag turns an escalation policy API error into a
// diagnostic that says what is wrong and how to fix it.
func oncallPolicyErrorDiag(action string, err error) (string, string) {
	if errors.Is(err, errOncallPolicyUnsupported) {
		detail := "The server has no on-call API. On-call is an OpenObserve Enterprise feature that first shipped " +
			"in v1.2.0 and must be enabled on the server, so this resource cannot be used against an open-source " +
			"deployment, an older release, or a server with on-call switched off."
		if strings.Contains(err.Error(), "Organization not found") {
			// The server gives the same answer for an organization it does not have.
			detail += " The server answers the same \"Organization not found\" for an organization that does " +
				"not exist, so check `org_id` too."
		}
		return "On-call requires OpenObserve Enterprise v1.2.0 or later", detail + "\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusForbidden:
			return "Error " + action + " on-call escalation policy: permission denied",
				"OpenObserve answered 403. The provider's user needs on-call configuration access (GET to read, " +
					"PUT to change a policy).\n\n" + err.Error()
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			return "Error " + action + " on-call escalation policy: the server refused it",
				"OpenObserve refused the policy; its message below says why. The usual causes: a `user_emails` " +
					"entry that is not a member of the team (add it with `openobserve_oncall_team_member` and " +
					"reference that resource, so the membership is created before the policy), or a `destinations` " +
					"entry that is not an existing alert destination, or is a Slack app or Jira destination.\n\n" +
					err.Error()
		case http.StatusConflict:
			return "Error " + action + " on-call escalation policy: conflict",
				"OpenObserve answered 409. A policy that pages on `slack` is refused while the cluster's nodes run " +
					"different versions; retry once every node is upgraded.\n\n" + err.Error()
		}
	}
	return "Error " + action + " on-call escalation policy", err.Error()
}

func oncallPolicyPath(orgID, teamID string) string {
	return fmt.Sprintf("/api/%s/oncall/teams/%s/policy", pathEscape(orgID), pathEscape(teamID))
}

// GetOncallPolicy reads a team's escalation policy. It returns (nil, nil)
// when the team does not exist.
func (c *Client) GetOncallPolicy(ctx context.Context, orgID, teamID string) (*OncallPolicyAPI, error) {
	var out OncallPolicyAPI
	if err := c.doJSON(ctx, http.MethodGet, oncallPolicyPath(orgID, teamID), nil, &out); err != nil {
		if isOncallTeamNotFound(err) {
			return nil, nil
		}
		return nil, oncallPolicyUnsupportedOr(err)
	}
	return &out, nil
}

// SetOncallPolicy replaces a team's escalation policy and returns what the
// server stored. A missing team is reported as an error isOncallTeamNotFound
// recognizes.
func (c *Client) SetOncallPolicy(ctx context.Context, orgID, teamID string, body oncallPolicyWriteAPI) (*OncallPolicyAPI, error) {
	var out OncallPolicyAPI
	if err := c.doJSON(ctx, http.MethodPut, oncallPolicyPath(orgID, teamID), body, &out); err != nil {
		return nil, oncallPolicyUnsupportedOr(err)
	}
	return &out, nil
}
