package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var (
	_ resource.Resource                   = &PasswordPolicyResource{}
	_ resource.ResourceWithConfigure      = &PasswordPolicyResource{}
	_ resource.ResourceWithImportState    = &PasswordPolicyResource{}
	_ resource.ResourceWithValidateConfig = &PasswordPolicyResource{}
	_ resource.ResourceWithModifyPlan     = &PasswordPolicyResource{}
)

var passwordPolicyLockoutAttrTypes = map[string]attr.Type{
	"threshold":   types.Int64Type,
	"bucket_size": types.Int64Type,
	"start_secs":  types.Int64Type,
	"max_secs":    types.Int64Type,
	"backoff":     types.StringType,
}

// NewPasswordPolicyResource returns a factory for openobserve_password_policy.
func NewPasswordPolicyResource() resource.Resource {
	return &PasswordPolicyResource{}
}

// PasswordPolicyResource manages the instance-wide password policy.
type PasswordPolicyResource struct {
	client *Client
}

// PasswordPolicyResourceModel holds the Terraform state of the policy.
type PasswordPolicyResourceModel struct {
	ID                  types.String `tfsdk:"id"`
	OrgID               types.String `tfsdk:"org_id"`
	MinLength           types.Int64  `tfsdk:"min_length"`
	MaxLength           types.Int64  `tfsdk:"max_length"`
	RequireUppercase    types.Bool   `tfsdk:"require_uppercase"`
	RequireLowercase    types.Bool   `tfsdk:"require_lowercase"`
	RequireDigit        types.Bool   `tfsdk:"require_digit"`
	RequireSpecial      types.Bool   `tfsdk:"require_special"`
	SpecialCharSet      types.String `tfsdk:"special_char_set"`
	RotationDays        types.Int64  `tfsdk:"rotation_days"`
	RotationWarningDays types.Int64  `tfsdk:"rotation_warning_days"`
	HistoryCount        types.Int64  `tfsdk:"history_count"`
	HistoryMaxRetained  types.Int64  `tfsdk:"history_max_retained"`
	Lockout             types.Object `tfsdk:"lockout"`
	CookieMaxAgeSecs    types.Int64  `tfsdk:"cookie_max_age_secs"`
	ApplyToRoot         types.Bool   `tfsdk:"apply_to_root"`
	ResetOnDestroy      types.Bool   `tfsdk:"reset_on_destroy"`
}

// PasswordPolicyLockoutModel is the lockout attribute.
type PasswordPolicyLockoutModel struct {
	Threshold  types.Int64  `tfsdk:"threshold"`
	BucketSize types.Int64  `tfsdk:"bucket_size"`
	StartSecs  types.Int64  `tfsdk:"start_secs"`
	MaxSecs    types.Int64  `tfsdk:"max_secs"`
	Backoff    types.String `tfsdk:"backoff"`
}

func (r *PasswordPolicyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_password_policy"
}

func passwordPolicyU32() []validator.Int64 {
	return []validator.Int64{int64validator.Between(0, passwordPolicyMaxU32)}
}

func passwordPolicyLockoutDefault() types.Object {
	d := defaultPasswordPolicy().Lockout
	return types.ObjectValueMust(passwordPolicyLockoutAttrTypes, map[string]attr.Value{
		"threshold":   types.Int64Value(d.Threshold),
		"bucket_size": types.Int64Value(d.BucketSize),
		"start_secs":  types.Int64Value(d.StartSecs),
		"max_secs":    types.Int64Value(d.MaxSecs),
		"backoff":     types.StringValue(d.Backoff),
	})
}

func (r *PasswordPolicyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	d := defaultPasswordPolicy()
	resp.Schema = schema.Schema{
		Description: "Manages OpenObserve's password policy for native users: password complexity, rotation, " +
			"reuse prevention, account lockout and sign-in cookie lifetime. The policy is instance-wide: it is " +
			"authored on the meta organization `_meta` and enforced in every organization.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later**, and a provider user who is root or an admin " +
			"of `_meta`. An open-source or older server is refused with a diagnostic saying so. Manage it as " +
			"root: any other native user, the provider's own included, can be flagged for a password reset " +
			"or expire under rotation, and is then refused every request until it sets a new password.\n\n" +
			"There is one policy per instance, which this resource adopts: the server replaces the whole " +
			"policy on every write, so an attribute left out of the configuration is set to the server's " +
			"default, not kept.\n\n" +
			"Destroying the resource only removes it from state and leaves the server's policy as it is. Set " +
			"`reset_on_destroy = true` to have destroy restore the server's defaults instead, which are strict " +
			"(15 to 128 characters with every character class required, lockout after 5 failures).\n\n" +
			"**Raising the complexity requirements flags every native user except root for a forced password " +
			"reset at their next sign-in.** That happens when `min_length` grows, `max_length` shrinks, or a " +
			"`require_*` attribute turns on, including when a destroy with `reset_on_destroy` restores the " +
			"defaults over a looser policy. The plan warns when a change will do this. Root is exempt from rotation " +
			"and lockout unless `apply_to_root` is set.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Always `_meta`, as there is one policy per instance.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"org_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(passwordPolicyMetaOrg),
				Description: "The meta organization, `_meta`, the only one the policy can be managed on. " +
					"Unlike other resources it does not default to the provider's `org_id`; any other value is " +
					"refused.",
				Validators: []validator.String{stringvalidator.OneOf(passwordPolicyMetaOrg)},
			},
			"min_length": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(d.MinLength),
				Description: "Minimum password length. Defaults to `15`.",
				Validators:  passwordPolicyU32(),
			},
			"max_length": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(d.MaxLength),
				Description: "Maximum password length, from `min_length` to 128. Defaults to `128`.",
				Validators:  []validator.Int64{int64validator.Between(0, passwordPolicyMaxPasswordLength)},
			},
			"require_uppercase": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default:     booldefault.StaticBool(d.RequireUppercase),
				Description: "Require an uppercase letter. Defaults to `true`.",
			},
			"require_lowercase": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default:     booldefault.StaticBool(d.RequireLowercase),
				Description: "Require a lowercase letter. Defaults to `true`.",
			},
			"require_digit": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default:     booldefault.StaticBool(d.RequireDigit),
				Description: "Require a digit. Defaults to `true`.",
			},
			"require_special": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default:     booldefault.StaticBool(d.RequireSpecial),
				Description: "Require a special character. Defaults to `true`.",
			},
			"special_char_set": schema.StringAttribute{
				Optional: true, Computed: true,
				Default: stringdefault.StaticString(d.SpecialCharSet),
				Description: "Characters that count as special. Empty, the default, counts any character " +
					"that is not a letter or a digit.",
			},
			"rotation_days": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(d.RotationDays),
				Description: "Days a password stays valid before it must be changed. `0`, the default, disables rotation.",
				Validators:  passwordPolicyU32(),
			},
			"rotation_warning_days": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default: int64default.StaticInt64(d.RotationWarningDays),
				Description: "Days before a password expires that users are warned, at most `rotation_days` " +
					"when rotation is on. `0` never warns. Defaults to `7`.",
				Validators: passwordPolicyU32(),
			},
			"history_count": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default: int64default.StaticInt64(d.HistoryCount),
				Description: "How many previous passwords a user cannot reuse. `0`, the default, disables " +
					"reuse prevention.",
				Validators: passwordPolicyU32(),
			},
			"history_max_retained": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default: int64default.StaticInt64(d.HistoryMaxRetained),
				Description: "How many password hashes are kept per user, at least `history_count`, so that a " +
					"later increase of `history_count` has history to check. Defaults to `30`.",
				Validators: passwordPolicyU32(),
			},
			"cookie_max_age_secs": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default: int64default.StaticInt64(d.CookieMaxAgeSecs),
				Description: "How long a sign-in cookie stays valid, in seconds, from the next sign-in. `0`, " +
					"the default, uses the server's `ZO_COOKIE_MAX_AGE`.",
				Validators: passwordPolicyU32(),
			},
			"apply_to_root": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default: booldefault.StaticBool(d.ApplyToRoot),
				Description: "Hold root to rotation and lockout like every other native user. Defaults to " +
					"`false`: root is the only account that can repair a misconfigured policy, and a locked-out " +
					"root has no remedy from inside the product.",
			},
			"reset_on_destroy": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default: booldefault.StaticBool(false),
				Description: "Whether destroying the resource writes the server's default policy. Defaults to " +
					"`false`, which only removes the resource from state and leaves the policy as it is. The " +
					"defaults are strict, so restoring them over a looser policy flags every native user except " +
					"root for a password reset; the plan warns when it will. Not sent to the server; apply a " +
					"change to it before destroying for it to take effect.",
			},
			"lockout": schema.SingleNestedAttribute{
				Optional: true, Computed: true,
				Default:     objectdefault.StaticValue(passwordPolicyLockoutDefault()),
				Description: "Account lockout after failed sign-ins. Omitted attributes take their defaults.",
				Attributes: map[string]schema.Attribute{
					"threshold": schema.Int64Attribute{
						Optional: true, Computed: true,
						Default: int64default.StaticInt64(d.Lockout.Threshold),
						Description: "Failed attempts before the first lockout. `0` disables lockout. " +
							"Defaults to `5`.",
						Validators: passwordPolicyU32(),
					},
					"bucket_size": schema.Int64Attribute{
						Optional: true, Computed: true,
						Default: int64default.StaticInt64(d.Lockout.BucketSize),
						Description: "Failed attempts before each later lockout. `0`, the default, reuses " +
							"`threshold`.",
						Validators: passwordPolicyU32(),
					},
					"start_secs": schema.Int64Attribute{
						Optional: true, Computed: true,
						Default:     int64default.StaticInt64(d.Lockout.StartSecs),
						Description: "Length of the first lockout, in seconds, at most `max_secs`. Defaults to `60`.",
						Validators:  passwordPolicyU32(),
					},
					"max_secs": schema.Int64Attribute{
						Optional: true, Computed: true,
						Default:     int64default.StaticInt64(d.Lockout.MaxSecs),
						Description: "Longest lockout, in seconds. Defaults to `3600`.",
						Validators:  passwordPolicyU32(),
					},
					"backoff": schema.StringAttribute{
						Optional: true, Computed: true,
						Default: stringdefault.StaticString(d.Lockout.Backoff),
						Description: "How each later lockout grows: `linear` (by `start_secs`) or `exponential` " +
							"(doubling, the default).",
						Validators: []validator.String{stringvalidator.OneOf(passwordPolicyBackoffs...)},
					},
				},
			},
		},
	}
}

func (r *PasswordPolicyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

// ValidateConfig refuses the combinations the server refuses as
// self-contradictory, with an omitted attribute standing for its default.
func (r *PasswordPolicyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m PasswordPolicyResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validatePasswordPolicyConfig(ctx, &m, &resp.Diagnostics)
}

// effectiveInt64 is the value an attribute will have: its default when null,
// and false when it is not known yet.
func effectiveInt64(v types.Int64, def int64) (int64, bool) {
	if v.IsUnknown() {
		return 0, false
	}
	if v.IsNull() {
		return def, true
	}
	return v.ValueInt64(), true
}

func validatePasswordPolicyConfig(ctx context.Context, m *PasswordPolicyResourceModel, diags *diag.Diagnostics) {
	d := defaultPasswordPolicy()
	minLen, minOK := effectiveInt64(m.MinLength, d.MinLength)
	maxLen, maxOK := effectiveInt64(m.MaxLength, d.MaxLength)
	if minOK && maxOK && maxLen < minLen {
		diags.AddAttributeError(path.Root("max_length"), "max_length below min_length",
			fmt.Sprintf("max_length (%d) must be at least min_length (%d), and at most %d. Raise max_length or "+
				"lower min_length.", maxLen, minLen, passwordPolicyMaxPasswordLength))
	}

	rot, rotOK := effectiveInt64(m.RotationDays, d.RotationDays)
	warn, warnOK := effectiveInt64(m.RotationWarningDays, d.RotationWarningDays)
	if rotOK && warnOK && rot != 0 && warn > rot {
		diags.AddAttributeError(path.Root("rotation_warning_days"), "Warning longer than rotation",
			fmt.Sprintf("rotation_warning_days (%d) must not exceed rotation_days (%d). The default warning is "+
				"7 days, so with rotation_days under 7 set rotation_warning_days too.", warn, rot))
	}

	count, countOK := effectiveInt64(m.HistoryCount, d.HistoryCount)
	kept, keptOK := effectiveInt64(m.HistoryMaxRetained, d.HistoryMaxRetained)
	if countOK && keptOK && kept < count {
		diags.AddAttributeError(path.Root("history_max_retained"), "Too little password history kept",
			fmt.Sprintf("history_max_retained (%d) must be at least history_count (%d). It defaults to 30, so "+
				"with history_count above 30 set history_max_retained too.", kept, count))
	}

	if m.Lockout.IsNull() || m.Lockout.IsUnknown() {
		return
	}
	var l PasswordPolicyLockoutModel
	if d := m.Lockout.As(ctx, &l, basetypes.ObjectAsOptions{}); d.HasError() {
		diags.Append(d...)
		return
	}
	start, startOK := effectiveInt64(l.StartSecs, d.Lockout.StartSecs)
	maxSecs, maxSecsOK := effectiveInt64(l.MaxSecs, d.Lockout.MaxSecs)
	if startOK && maxSecsOK && start > maxSecs {
		diags.AddAttributeError(path.Root("lockout").AtName("start_secs"), "Lockout starts above its maximum",
			fmt.Sprintf("lockout.start_secs (%d) must not exceed lockout.max_secs (%d). The maximum defaults to "+
				"3600, so with a longer first lockout set max_secs too.", start, maxSecs))
	}
}

// ModifyPlan warns when applying the plan raises the complexity requirements,
// which flags every native user but root for a password reset.
func (r *PasswordPolicyResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	var prev PasswordPolicyAPI
	switch {
	case req.Plan.Raw.IsNull():
		// Destroy: the defaults are written only with reset_on_destroy.
		var state PasswordPolicyResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() || !state.ResetOnDestroy.ValueBool() {
			return
		}
		prev = passwordPolicyFromModel(ctx, &state, &resp.Diagnostics)
		if !resp.Diagnostics.HasError() && passwordPolicyStricter(defaultPasswordPolicy(), prev) {
			resp.Diagnostics.AddWarning("Destroying the password policy raises its complexity requirements",
				"With reset_on_destroy set, destroying openobserve_password_policy restores the server's default policy, which is stricter "+
					"than the current one. Every native user except root will be flagged for a forced password "+
					"reset at their next sign-in.")
		}
		return
	case req.State.Raw.IsNull():
		if r.client == nil {
			return
		}
		// Create: the server compares against the policy in force now. A
		// failed read is reported by the apply, not here.
		current, err := r.client.GetPasswordPolicy(ctx)
		if err != nil {
			return
		}
		prev = *current
	default:
		var state PasswordPolicyResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		prev = passwordPolicyFromModel(ctx, &state, &resp.Diagnostics)
	}
	var plan PasswordPolicyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !passwordPolicyComplexityKnown(&plan) {
		return
	}
	next := passwordPolicyFromModel(ctx, &plan, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() && passwordPolicyStricter(next, prev) {
		resp.Diagnostics.AddWarning("This change raises the password complexity requirements",
			"The planned password policy is stricter than the one in force: min_length grows, max_length "+
				"shrinks, or a require_* attribute turns on. Applying it flags every native user except root for "+
				"a forced password reset at their next sign-in.")
	}
}

func passwordPolicyComplexityKnown(m *PasswordPolicyResourceModel) bool {
	for _, v := range []attr.Value{m.MinLength, m.MaxLength, m.RequireUppercase, m.RequireLowercase,
		m.RequireDigit, m.RequireSpecial} {
		if v.IsUnknown() || v.IsNull() {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *PasswordPolicyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan PasswordPolicyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &plan, "setting", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *PasswordPolicyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state PasswordPolicyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	got, err := r.client.GetPasswordPolicy(ctx)
	if err != nil {
		summary, detail := passwordPolicyErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	applyPasswordPolicyToModel(got, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *PasswordPolicyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state PasswordPolicyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A change to reset_on_destroy alone is not sent to the server.
	if passwordPolicyFromModel(ctx, &plan, &resp.Diagnostics) == passwordPolicyFromModel(ctx, &state, &resp.Diagnostics) {
		if !resp.Diagnostics.HasError() {
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		}
		return
	}
	r.write(ctx, &plan, "updating", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete leaves the server's policy as it is, unless reset_on_destroy asks
// for the server's default policy, which is what an instance enforces when
// nobody configured one.
func (r *PasswordPolicyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state PasswordPolicyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.ResetOnDestroy.ValueBool() {
		return
	}
	_, flagged, err := r.client.PutPasswordPolicy(ctx, defaultPasswordPolicy())
	if err != nil {
		summary, detail := passwordPolicyErrorDiag("resetting", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	warnPasswordPolicyFlagged(flagged, &resp.Diagnostics)
}

func (r *PasswordPolicyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if req.ID != passwordPolicyMetaOrg {
		resp.Diagnostics.AddError("Invalid import ID",
			fmt.Sprintf("The password policy belongs to the meta organization; import it with the ID `%s`, not %q.",
				passwordPolicyMetaOrg, req.ID))
		return
	}
	got, err := r.client.GetPasswordPolicy(ctx)
	if err != nil {
		summary, detail := passwordPolicyErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	state := PasswordPolicyResourceModel{ResetOnDestroy: types.BoolValue(false)}
	applyPasswordPolicyToModel(got, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *PasswordPolicyResource) write(ctx context.Context, plan *PasswordPolicyResourceModel, action string, diags *diag.Diagnostics) {
	body := passwordPolicyFromModel(ctx, plan, diags)
	if diags.HasError() {
		return
	}
	stored, flagged, err := r.client.PutPasswordPolicy(ctx, body)
	if err != nil {
		summary, detail := passwordPolicyErrorDiag(action, err)
		diags.AddError(summary, detail)
		return
	}
	warnPasswordPolicyFlagged(flagged, diags)
	// The PUT answers with the policy it stored. A GET straight after could be
	// served from another node's cache, which learns of the change later.
	applyPasswordPolicyToModel(stored, plan)
}

func warnPasswordPolicyFlagged(flagged int64, diags *diag.Diagnostics) {
	if flagged > 0 {
		diags.AddWarning("Users flagged for a password reset",
			fmt.Sprintf("The password policy's complexity requirements grew, so OpenObserve flagged %d native "+
				"user(s) for a forced password reset at their next sign-in.", flagged))
	}
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

func passwordPolicyFromModel(ctx context.Context, m *PasswordPolicyResourceModel, diags *diag.Diagnostics) PasswordPolicyAPI {
	out := PasswordPolicyAPI{
		MinLength:           m.MinLength.ValueInt64(),
		MaxLength:           m.MaxLength.ValueInt64(),
		RequireUppercase:    m.RequireUppercase.ValueBool(),
		RequireLowercase:    m.RequireLowercase.ValueBool(),
		RequireDigit:        m.RequireDigit.ValueBool(),
		RequireSpecial:      m.RequireSpecial.ValueBool(),
		SpecialCharSet:      m.SpecialCharSet.ValueString(),
		RotationDays:        m.RotationDays.ValueInt64(),
		RotationWarningDays: m.RotationWarningDays.ValueInt64(),
		HistoryCount:        m.HistoryCount.ValueInt64(),
		HistoryMaxRetained:  m.HistoryMaxRetained.ValueInt64(),
		CookieMaxAgeSecs:    m.CookieMaxAgeSecs.ValueInt64(),
		ApplyToRoot:         m.ApplyToRoot.ValueBool(),
		Lockout:             defaultPasswordPolicy().Lockout,
	}
	if !m.Lockout.IsNull() && !m.Lockout.IsUnknown() {
		var l PasswordPolicyLockoutModel
		diags.Append(m.Lockout.As(ctx, &l, basetypes.ObjectAsOptions{})...)
		out.Lockout = PasswordPolicyLockoutAPI{
			Threshold:  l.Threshold.ValueInt64(),
			BucketSize: l.BucketSize.ValueInt64(),
			StartSecs:  l.StartSecs.ValueInt64(),
			MaxSecs:    l.MaxSecs.ValueInt64(),
			Backoff:    l.Backoff.ValueString(),
		}
	}
	return out
}

func applyPasswordPolicyToModel(in *PasswordPolicyAPI, m *PasswordPolicyResourceModel) {
	m.ID = types.StringValue(passwordPolicyMetaOrg)
	m.OrgID = types.StringValue(passwordPolicyMetaOrg)
	m.MinLength = types.Int64Value(in.MinLength)
	m.MaxLength = types.Int64Value(in.MaxLength)
	m.RequireUppercase = types.BoolValue(in.RequireUppercase)
	m.RequireLowercase = types.BoolValue(in.RequireLowercase)
	m.RequireDigit = types.BoolValue(in.RequireDigit)
	m.RequireSpecial = types.BoolValue(in.RequireSpecial)
	m.SpecialCharSet = types.StringValue(in.SpecialCharSet)
	m.RotationDays = types.Int64Value(in.RotationDays)
	m.RotationWarningDays = types.Int64Value(in.RotationWarningDays)
	m.HistoryCount = types.Int64Value(in.HistoryCount)
	m.HistoryMaxRetained = types.Int64Value(in.HistoryMaxRetained)
	m.CookieMaxAgeSecs = types.Int64Value(in.CookieMaxAgeSecs)
	m.ApplyToRoot = types.BoolValue(in.ApplyToRoot)
	m.Lockout = types.ObjectValueMust(passwordPolicyLockoutAttrTypes, map[string]attr.Value{
		"threshold":   types.Int64Value(in.Lockout.Threshold),
		"bucket_size": types.Int64Value(in.Lockout.BucketSize),
		"start_secs":  types.Int64Value(in.Lockout.StartSecs),
		"max_secs":    types.Int64Value(in.Lockout.MaxSecs),
		"backoff":     types.StringValue(in.Lockout.Backoff),
	})
}
