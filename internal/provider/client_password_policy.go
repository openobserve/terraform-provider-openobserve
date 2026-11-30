package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ---------------------------------------------------------------------------
// Password policy
// ---------------------------------------------------------------------------
//
// The password policy is one instance-wide setting for native users:
// complexity, rotation, reuse prevention, lockout and cookie lifetime. It is
// served by /api/_meta/settings/password_policy, an OpenObserve Enterprise
// route (an open-source server has no such route and answers 404), readable
// and writable only on the meta org `_meta`, by root or an admin of `_meta`;
// any other org is refused with 403.
//
// A GET of an instance that never set a policy returns the built-in defaults.
// A PUT replaces the whole policy: an absent field takes its default, not its
// current value. When the complexity requirements grow, the PUT flags every
// native user except root for a forced password reset.

// passwordPolicyMetaOrg is the only org the policy can be read or written on
// (config::META_ORG_ID).
const passwordPolicyMetaOrg = "_meta"

// The server's built-in policy (o2_enterprise password_policy/meta.rs).
const (
	passwordPolicyDefaultMinLength         = 15
	passwordPolicyDefaultMaxLength         = 128
	passwordPolicyMaxPasswordLength        = 128
	passwordPolicyDefaultRotationWarning   = 7
	passwordPolicyDefaultHistoryRetained   = 30
	passwordPolicyDefaultLockoutThreshold  = 5
	passwordPolicyDefaultLockoutStartSecs  = 60
	passwordPolicyDefaultLockoutMaxSecs    = 3600
	passwordPolicyDefaultLockoutBackoff    = "exponential"
	passwordPolicyMaxU32                   = 4294967295
	passwordPolicyDefaultRequireCharacters = true
)

// PasswordPolicyLockoutAPI is the lockout part of the policy.
type PasswordPolicyLockoutAPI struct {
	Threshold  int64  `json:"threshold"`
	BucketSize int64  `json:"bucket_size"`
	StartSecs  int64  `json:"start_secs"`
	MaxSecs    int64  `json:"max_secs"`
	Backoff    string `json:"backoff"`
}

// PasswordPolicyAPI is the whole policy, as read and as written.
type PasswordPolicyAPI struct {
	MinLength           int64                    `json:"min_length"`
	MaxLength           int64                    `json:"max_length"`
	RequireUppercase    bool                     `json:"require_uppercase"`
	RequireLowercase    bool                     `json:"require_lowercase"`
	RequireDigit        bool                     `json:"require_digit"`
	RequireSpecial      bool                     `json:"require_special"`
	SpecialCharSet      string                   `json:"special_char_set"`
	RotationDays        int64                    `json:"rotation_days"`
	RotationWarningDays int64                    `json:"rotation_warning_days"`
	HistoryCount        int64                    `json:"history_count"`
	HistoryMaxRetained  int64                    `json:"history_max_retained"`
	Lockout             PasswordPolicyLockoutAPI `json:"lockout"`
	CookieMaxAgeSecs    int64                    `json:"cookie_max_age_secs"`
	ApplyToRoot         bool                     `json:"apply_to_root"`
}

// defaultPasswordPolicy is what an instance enforces before anyone sets a policy.
func defaultPasswordPolicy() PasswordPolicyAPI {
	return PasswordPolicyAPI{
		MinLength:           passwordPolicyDefaultMinLength,
		MaxLength:           passwordPolicyDefaultMaxLength,
		RequireUppercase:    passwordPolicyDefaultRequireCharacters,
		RequireLowercase:    passwordPolicyDefaultRequireCharacters,
		RequireDigit:        passwordPolicyDefaultRequireCharacters,
		RequireSpecial:      passwordPolicyDefaultRequireCharacters,
		RotationWarningDays: passwordPolicyDefaultRotationWarning,
		HistoryMaxRetained:  passwordPolicyDefaultHistoryRetained,
		Lockout: PasswordPolicyLockoutAPI{
			Threshold: passwordPolicyDefaultLockoutThreshold,
			StartSecs: passwordPolicyDefaultLockoutStartSecs,
			MaxSecs:   passwordPolicyDefaultLockoutMaxSecs,
			Backoff:   passwordPolicyDefaultLockoutBackoff,
		},
	}
}

// errPasswordPolicyUnsupported marks a server without the API.
var errPasswordPolicyUnsupported = errors.New("the password policy is not available on this server")

func passwordPolicyUnsupportedOr(err error) error {
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%w: %v", errPasswordPolicyUnsupported, err)
	}
	return err
}

// passwordPolicyErrorDiag turns an API error into a diagnostic that says what
// is actually wrong.
func passwordPolicyErrorDiag(action string, err error) (string, string) {
	if errors.Is(err, errPasswordPolicyUnsupported) {
		return "The password policy requires OpenObserve Enterprise v1.2.0 or later",
			"The server has no password policy API. It is an OpenObserve Enterprise feature that first " +
				"shipped in v1.2.0, so this resource cannot be used against an open-source deployment or an " +
				"older release.\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden &&
		strings.Contains(apiErr.Body, "password_reset_required") {
		return "The provider's user must reset its password",
			"OpenObserve refuses every request from the provider's user until it sets a new password: the " +
				"password policy flagged it for a reset (a tightened policy, or an expired password under " +
				"rotation_days). Sign in as that user and change the password, then update the provider's " +
				"credentials. Root is never flagged, which is why the policy is best managed as root.\n\n" +
				err.Error()
	}
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		return "Error " + action + " password policy: permission denied",
			"OpenObserve answered 403. The password policy can only be managed on the meta organization " +
				"`_meta`, by root or an admin of `_meta`; configure the provider with such a user.\n\n" + err.Error()
	}
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
		return "Error " + action + " password policy: refused by the server",
			"OpenObserve refused the policy as inconsistent. Fix the field the message names.\n\n" + err.Error()
	}
	return "Error " + action + " password policy", err.Error()
}

func passwordPolicyPath() string {
	return "/api/" + passwordPolicyMetaOrg + "/settings/password_policy"
}

// GetPasswordPolicy reads the effective policy: the stored one, or the
// defaults when none was ever set.
func (c *Client) GetPasswordPolicy(ctx context.Context) (*PasswordPolicyAPI, error) {
	var out PasswordPolicyAPI
	if err := c.doJSON(ctx, http.MethodGet, passwordPolicyPath(), nil, &out); err != nil {
		return nil, passwordPolicyUnsupportedOr(err)
	}
	return &out, nil
}

// PutPasswordPolicy replaces the policy. It returns the stored policy and the
// number of users flagged for a password reset because complexity grew.
func (c *Client) PutPasswordPolicy(ctx context.Context, in PasswordPolicyAPI) (*PasswordPolicyAPI, int64, error) {
	var out struct {
		Policy       PasswordPolicyAPI `json:"policy"`
		UsersFlagged int64             `json:"users_flagged"`
	}
	if err := c.doJSON(ctx, http.MethodPut, passwordPolicyPath(), in, &out); err != nil {
		return nil, 0, passwordPolicyUnsupportedOr(err)
	}
	return &out.Policy, out.UsersFlagged, nil
}

// passwordPolicyStricter mirrors the server's PasswordPolicy::is_stricter_than:
// whether a password that satisfied prev may not satisfy next, which makes a
// write flag every native user but root for a password reset.
func passwordPolicyStricter(next, prev PasswordPolicyAPI) bool {
	newlyBoundedMax := next.MaxLength != 0 && (prev.MaxLength == 0 || next.MaxLength < prev.MaxLength)
	return next.MinLength > prev.MinLength || newlyBoundedMax ||
		(next.RequireUppercase && !prev.RequireUppercase) ||
		(next.RequireLowercase && !prev.RequireLowercase) ||
		(next.RequireDigit && !prev.RequireDigit) ||
		(next.RequireSpecial && !prev.RequireSpecial)
}

// passwordPolicyBackoffs are the lockout backoffs the server accepts.
var passwordPolicyBackoffs = []string{"linear", "exponential"}
