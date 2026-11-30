package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var (
	_ resource.Resource                   = &OncallEscalationPolicyResource{}
	_ resource.ResourceWithConfigure      = &OncallEscalationPolicyResource{}
	_ resource.ResourceWithImportState    = &OncallEscalationPolicyResource{}
	_ resource.ResourceWithValidateConfig = &OncallEscalationPolicyResource{}
)

// The server's limits on an escalation policy.
const (
	oncallPolicyMinBudgetSecs = 30
	oncallPolicyMaxBudgetSecs = 600
	oncallPolicyMaxPriority   = 5

	oncallPolicyMicrosPerSecond = int64(1_000_000)
	// The largest delay whose microseconds fit the server's i64.
	oncallPolicyMaxAfterSeconds = int64(9_223_372_036_854)
)

var (
	oncallPolicyChannels = []string{"email", "sms", "voice", "slack", "webhook"}

	oncallPolicyStepAttrTypes = map[string]attr.Type{
		"after_seconds":            types.Int64Type,
		"rotation_ids":             types.SetType{ElemType: types.StringType},
		"everyone_in_rotation_ids": types.SetType{ElemType: types.StringType},
		"user_emails":              types.SetType{ElemType: types.StringType},
		"whole_team":               types.BoolType,
	}
	oncallPolicyStepObjType   = types.ObjectType{AttrTypes: oncallPolicyStepAttrTypes}
	oncallPolicyRungAttrTypes = map[string]attr.Type{
		"priority": types.Int64Type,
		"channels": types.SetType{ElemType: types.StringType},
		"step":     types.ListType{ElemType: oncallPolicyStepObjType},
	}
	oncallPolicyRungObjType     = types.ObjectType{AttrTypes: oncallPolicyRungAttrTypes}
	oncallPolicyL0ModeAttrTypes = map[string]attr.Type{
		"p1": types.StringType,
		"p2": types.StringType,
		"p3": types.StringType,
		"p4": types.StringType,
	}
	oncallPolicyL0AttrTypes = map[string]attr.Type{
		"mode":                  types.ObjectType{AttrTypes: oncallPolicyL0ModeAttrTypes},
		"triage_budget_seconds": types.Int64Type,
		"allow_promotion":       types.BoolType,
		"max_promotion_steps":   types.Int64Type,
		"allow_downgrade":       types.BoolType,
		"allow_suppress":        types.BoolType,
	}
)

// NewOncallEscalationPolicyResource returns a factory for the
// openobserve_oncall_escalation_policy resource.
func NewOncallEscalationPolicyResource() resource.Resource {
	return &OncallEscalationPolicyResource{}
}

// OncallEscalationPolicyResource manages an on-call team's escalation policy.
type OncallEscalationPolicyResource struct {
	client *Client
}

// OncallEscalationPolicyModel holds the Terraform state of a policy.
type OncallEscalationPolicyModel struct {
	ID           types.String `tfsdk:"id"`
	OrgID        types.String `tfsdk:"org_id"`
	TeamID       types.String `tfsdk:"team_id"`
	Destinations types.Set    `tfsdk:"destinations"`
	L0           types.Object `tfsdk:"l0"`
	Rungs        types.List   `tfsdk:"rung"`
}

// OncallPolicyRungModel is one rung block.
type OncallPolicyRungModel struct {
	Priority types.Int64 `tfsdk:"priority"`
	Channels types.Set   `tfsdk:"channels"`
	Steps    types.List  `tfsdk:"step"`
}

// OncallPolicyStepModel is one step block.
type OncallPolicyStepModel struct {
	AfterSeconds          types.Int64 `tfsdk:"after_seconds"`
	RotationIDs           types.Set   `tfsdk:"rotation_ids"`
	EveryoneInRotationIDs types.Set   `tfsdk:"everyone_in_rotation_ids"`
	UserEmails            types.Set   `tfsdk:"user_emails"`
	WholeTeam             types.Bool  `tfsdk:"whole_team"`
}

// OncallPolicyL0Model is the l0 attribute.
type OncallPolicyL0Model struct {
	Mode                types.Object `tfsdk:"mode"`
	TriageBudgetSeconds types.Int64  `tfsdk:"triage_budget_seconds"`
	AllowPromotion      types.Bool   `tfsdk:"allow_promotion"`
	MaxPromotionSteps   types.Int64  `tfsdk:"max_promotion_steps"`
	AllowDowngrade      types.Bool   `tfsdk:"allow_downgrade"`
	AllowSuppress       types.Bool   `tfsdk:"allow_suppress"`
}

// OncallPolicyL0ModeModel is l0.mode.
type OncallPolicyL0ModeModel struct {
	P1 types.String `tfsdk:"p1"`
	P2 types.String `tfsdk:"p2"`
	P3 types.String `tfsdk:"p3"`
	P4 types.String `tfsdk:"p4"`
}

func (r *OncallEscalationPolicyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_escalation_policy"
}

func oncallPolicyL0ModeValue(m OncallPolicyL0ModesAPI) types.Object {
	return types.ObjectValueMust(oncallPolicyL0ModeAttrTypes, map[string]attr.Value{
		"p1": types.StringValue(m.P1),
		"p2": types.StringValue(m.P2),
		"p3": types.StringValue(m.P3),
		"p4": types.StringValue(m.P4),
	})
}

func oncallPolicyL0Value(l OncallPolicyL0API) types.Object {
	return types.ObjectValueMust(oncallPolicyL0AttrTypes, map[string]attr.Value{
		"mode":                  oncallPolicyL0ModeValue(l.Mode),
		"triage_budget_seconds": types.Int64Value(l.TriageBudgetSeconds),
		"allow_promotion":       types.BoolValue(l.AllowPromotion),
		"max_promotion_steps":   types.Int64Value(l.MaxPromotionSteps),
		"allow_downgrade":       types.BoolValue(l.AllowDowngrade),
		"allow_suppress":        types.BoolValue(l.AllowSuppress),
	})
}

func (r *OncallEscalationPolicyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	defaults := oncallPolicyL0Defaults()
	idValidators := []validator.String{oncallPolicyNotBlankValidator{}}
	resp.Schema = schema.Schema{
		Description: "Manages an OpenObserve on-call team's escalation policy: for each alert priority, who is " +
			"paged, when, and on which channels, plus how the AI SRE agent (L0) relates to the paging.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later with on-call enabled.** An open-source or older " +
			"server is refused with a diagnostic saying so.\n\n" +
			"Every team has exactly one policy, which the server creates with the team. Creating this resource " +
			"adopts that policy and overwrites it with the configuration; there is no separate create. The " +
			"configuration owns the whole policy: rungs that are not configured are removed, `destinations` " +
			"defaults to none, and `l0` defaults to the server's defaults.\n\n" +
			"Destroying the resource does not delete anything. It resets the policy to the server's built-in " +
			"whole-team ladder (P1 at 0, 5 and 15 minutes, P2 at 0 and 15 minutes, P3 at 0 and 30 minutes, by " +
			"email; P4 and P5 page nobody), which is also what a team without rotations starts with, with no " +
			"destinations and the default L0 settings. The server treats that ladder as untouched, so the next " +
			"change to the team's schedule replaces it with the rotation-based default. When the team itself " +
			"is gone, the policy went with it and destroying only removes it from state.\n\n" +
			"A `user_emails` entry must already be a member of the team, so reference the " +
			"`openobserve_oncall_team_member` resources (or add `depends_on`) to create them first. Rotation " +
			"IDs come from `openobserve_oncall_schedule` and must match exactly. The server does not check " +
			"them when the policy is saved, so a mistyped ID pages nobody, and while this policy names a rotation " +
			"the team's schedule does not have, the server refuses every change to that schedule. For the same " +
			"reason, to remove a rotation the policy names, change the policy first, in its own apply.\n\n" +
			"The server rewrites a ladder it considers its own when the team's rotations change (a schedule " +
			"change, or a member added or removed): exactly the whole-team ladder above, or a ladder with the " +
			"same steps as its rotation-based default, whatever the channels. A policy configured that way can be changed " +
			"by the server and show as a diff on the next plan; any other ladder is left alone.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{team_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"org_id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Organization identifier. Defaults to the provider's `org_id`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"team_id": schema.StringAttribute{
				Required:      true,
				Description:   "ID of the on-call team, from `openobserve_oncall_team`. Changing it manages another team's policy.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    idValidators,
			},
			"destinations": schema.SetAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
				Description: "Names of alert destinations a rung with the `webhook` channel posts to, such as an " +
					"`openobserve_alert_destination`. Each must exist and must not be a Slack app or Jira " +
					"destination. Defaults to none. A channel set on the team itself (in the UI) takes precedence " +
					"over this list.",
				Validators: []validator.Set{setvalidator.ValueStringsAre(idValidators...)},
			},
			"l0": schema.SingleNestedAttribute{
				Optional: true,
				Computed: true,
				Default:  objectdefault.StaticValue(oncallPolicyL0Value(defaults)),
				Description: "How the AI SRE agent (L0) relates to this team's paging. Every field defaults to the " +
					"server's default, so omitting the attribute, or a field of it, sets that default.",
				Attributes: map[string]schema.Attribute{
					"mode": schema.SingleNestedAttribute{
						Optional: true,
						Computed: true,
						Default:  objectdefault.StaticValue(oncallPolicyL0ModeValue(defaults.Mode)),
						Description: "The agent's mode per priority: `parallel` (it investigates while the page " +
							"goes out), `gate` (the page is held for the triage budget or until the verdict), `only` " +
							"(it investigates; legal only for P4 and P5) or `off` (it does not run).",
						Attributes: map[string]schema.Attribute{
							"p1": schema.StringAttribute{
								Optional: true, Computed: true, Default: stringdefault.StaticString(defaults.Mode.P1),
								Description: "P1: `parallel` (the default) or `off`. A P1 page is never held.",
								Validators:  []validator.String{stringvalidator.OneOf("parallel", "off")},
							},
							"p2": schema.StringAttribute{
								Optional: true, Computed: true, Default: stringdefault.StaticString(defaults.Mode.P2),
								Description: "P2: `gate` (the default), `parallel` or `off`.",
								Validators:  []validator.String{stringvalidator.OneOf("parallel", "gate", "off")},
							},
							"p3": schema.StringAttribute{
								Optional: true, Computed: true, Default: stringdefault.StaticString(defaults.Mode.P3),
								Description: "P3: `gate` (the default), `parallel` or `off`.",
								Validators:  []validator.String{stringvalidator.OneOf("parallel", "gate", "off")},
							},
							"p4": schema.StringAttribute{
								Optional: true, Computed: true, Default: stringdefault.StaticString(defaults.Mode.P4),
								Description: "P4 and P5: `only` (the default) or `off`. These priorities cannot be held " +
									"for the agent, and a rung for them with steps still pages.",
								Validators: []validator.String{stringvalidator.OneOf("only", "off")},
							},
						},
					},
					"triage_budget_seconds": schema.Int64Attribute{
						Optional: true, Computed: true, Default: int64default.StaticInt64(defaults.TriageBudgetSeconds),
						Description: "How long a gated page is held for the agent's verdict, 30 to 600 seconds. " +
							"Defaults to 90.",
						Validators: []validator.Int64{int64validator.Between(oncallPolicyMinBudgetSecs, oncallPolicyMaxBudgetSecs)},
					},
					"allow_promotion": schema.BoolAttribute{
						Optional: true, Computed: true, Default: booldefault.StaticBool(defaults.AllowPromotion),
						Description: "Whether the agent may raise a page's priority. Defaults to `true`.",
					},
					"max_promotion_steps": schema.Int64Attribute{
						Optional: true, Computed: true, Default: int64default.StaticInt64(defaults.MaxPromotionSteps),
						Description: "How many priority levels one verdict may raise a page by. Defaults to 2.",
						Validators:  []validator.Int64{int64validator.Between(0, 255)},
					},
					"allow_downgrade": schema.BoolAttribute{
						Optional: true, Computed: true, Default: booldefault.StaticBool(defaults.AllowDowngrade),
						Description: "Whether a medium or high confidence verdict may send the page on quieter " +
							"channels. Defaults to `true`.",
					},
					"allow_suppress": schema.BoolAttribute{
						Optional: true, Computed: true, Default: booldefault.StaticBool(defaults.AllowSuppress),
						Description: "Whether a high confidence verdict may silence the page. Defaults to `false`.",
					},
				},
			},
		},
		Blocks: map[string]schema.Block{
			"rung": schema.ListNestedBlock{
				Description: "The ladder of one priority, at most one block per priority, in ascending order of " +
					"`priority`. A priority without a block pages nobody. With no blocks at all the team is never paged.",
				Validators: []validator.List{listvalidator.SizeAtMost(oncallPolicyMaxPriority)},
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"priority": schema.Int64Attribute{
							Required:    true,
							Description: "Alert priority, 1 (P1, the most urgent) to 5 (P5).",
							Validators:  []validator.Int64{int64validator.Between(1, oncallPolicyMaxPriority)},
						},
						"channels": schema.SetAttribute{
							Optional:    true,
							ElementType: types.StringType,
							Description: "How everyone paged at this priority is reached: `email`, `sms`, `voice`, " +
								"`slack` (a DM to the person's linked Slack account) or `webhook` (a post to " +
								"`destinations`). Required when the rung has a step. `sms`, `voice` and `slack` " +
								"need `email` as well.",
							Validators: []validator.Set{
								setvalidator.SizeAtLeast(1),
								setvalidator.ValueStringsAre(stringvalidator.OneOf(oncallPolicyChannels...)),
							},
						},
					},
					Blocks: map[string]schema.Block{
						"step": schema.ListNestedBlock{
							Description: "A step of the ladder: who is paged, and how long after the page opened. " +
								"Steps are in ascending order of `after_seconds`, each with its own delay. A rung " +
								"without steps pages nobody.",
							NestedObject: schema.NestedBlockObject{
								Attributes: map[string]schema.Attribute{
									"after_seconds": schema.Int64Attribute{
										Required: true,
										Description: "Delay from when the page opened, in seconds: `0` pages at once, " +
											"`300` after five minutes. The server stores microseconds; a delay set " +
											"outside Terraform to a fraction of a second reads back rounded down.",
										Validators: []validator.Int64{int64validator.Between(0, oncallPolicyMaxAfterSeconds)},
									},
									"rotation_ids": schema.SetAttribute{
										Optional:    true,
										ElementType: types.StringType,
										Description: "Rotations whose on-call person is paged.",
										Validators: []validator.Set{
											setvalidator.SizeAtLeast(1),
											setvalidator.ValueStringsAre(idValidators...),
										},
									},
									"everyone_in_rotation_ids": schema.SetAttribute{
										Optional:    true,
										ElementType: types.StringType,
										Description: "Rotations of which everyone is paged, on shift or not, " +
											"except those marked away who are not covering a shift.",
										Validators: []validator.Set{
											setvalidator.SizeAtLeast(1),
											setvalidator.ValueStringsAre(idValidators...),
										},
									},
									"user_emails": schema.SetAttribute{
										Optional:    true,
										ElementType: types.StringType,
										Description: "Team members paged by name; each must be a member of the team. " +
											"A member marked away is skipped.",
										Validators: []validator.Set{
											setvalidator.SizeAtLeast(1),
											setvalidator.ValueStringsAre(idValidators...),
										},
									},
									"whole_team": schema.BoolAttribute{
										Optional:    true,
										Computed:    true,
										Default:     booldefault.StaticBool(false),
										Description: "Whether every member of the team is paged. Defaults to `false`.",
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func (r *OncallEscalationPolicyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

func (r *OncallEscalationPolicyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config OncallEscalationPolicyModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateOncallPolicyRungs(ctx, config.Rungs, &resp.Diagnostics)
}

// validateOncallPolicyRungs refuses in plan what the server's
// EscalationPolicy::validate refuses, and rungs or steps out of order: the
// server keeps them in the order sent, and Read lists them sorted, so a
// configuration in another order would show a diff after an import or an
// edit in the UI. Unknown values are skipped.
func validateOncallPolicyRungs(ctx context.Context, list types.List, diags *diag.Diagnostics) {
	if list.IsNull() || list.IsUnknown() {
		return
	}
	var rungs []OncallPolicyRungModel
	diags.Append(list.ElementsAs(ctx, &rungs, false)...)
	if diags.HasError() {
		return
	}
	lastPriority := int64(0)
	for i, rung := range rungs {
		at := path.Root("rung").AtListIndex(i)
		if knownAndSet(rung.Priority) {
			p := rung.Priority.ValueInt64()
			switch {
			case p == lastPriority:
				diags.AddAttributeError(at.AtName("priority"), "Duplicate rung priority",
					fmt.Sprintf("Two rung blocks set priority %d. Each priority has one ladder: merge the two "+
						"rung blocks.", p))
			case p < lastPriority:
				diags.AddAttributeError(at.AtName("priority"), "Rungs out of order",
					fmt.Sprintf("The rung for priority %d follows the one for priority %d. List rung blocks in "+
						"ascending order of priority, P1 first, which is the order the provider reads them back in.",
						p, lastPriority))
			}
			if p > lastPriority {
				lastPriority = p
			}
		}
		if rung.Steps.IsUnknown() {
			continue
		}
		var steps []OncallPolicyStepModel
		if d := rung.Steps.ElementsAs(ctx, &steps, false); d.HasError() {
			diags.Append(d...)
			continue
		}
		validateOncallPolicyChannels(rung, len(steps) > 0, at, diags)
		lastAfter := int64(-1)
		for j, step := range steps {
			stepAt := at.AtName("step").AtListIndex(j)
			if knownAndSet(step.AfterSeconds) {
				after := step.AfterSeconds.ValueInt64()
				switch {
				case after == lastAfter:
					diags.AddAttributeError(stepAt.AtName("after_seconds"), "Duplicate step delay",
						fmt.Sprintf("Two steps of this rung fire after %d seconds. Steps that fire together are one "+
							"step: put both sets of targets in one step block.", after))
				case after < lastAfter:
					diags.AddAttributeError(stepAt.AtName("after_seconds"), "Steps out of order",
						fmt.Sprintf("A step at %d seconds follows one at %d seconds. List step blocks in ascending "+
							"order of after_seconds, which is the order the provider reads them back in.",
							after, lastAfter))
				}
				if after > lastAfter {
					lastAfter = after
				}
			}
			if oncallPolicyStepPagesNobody(step) {
				diags.AddAttributeError(stepAt, "Step pages nobody",
					"Each step needs at least one target: `rotation_ids`, `everyone_in_rotation_ids`, "+
						"`user_emails` or `whole_team = true`. Remove the step to page nobody at that time.")
			}
		}
	}
}

// validateOncallPolicyChannels refuses a paging rung without channels, and
// sms, voice or slack without email.
func validateOncallPolicyChannels(rung OncallPolicyRungModel, pages bool, at path.Path, diags *diag.Diagnostics) {
	if !pages || rung.Channels.IsUnknown() {
		return
	}
	if rung.Channels.IsNull() {
		diags.AddAttributeError(at.AtName("channels"), "Missing channels",
			"A rung with a step pages someone, so it needs `channels`, such as `[\"email\"]`.")
		return
	}
	var personal []string
	hasEmail := false
	for _, v := range rung.Channels.Elements() {
		s, ok := v.(types.String)
		if !ok || !knownAndSet(s) {
			return
		}
		switch s.ValueString() {
		case "email":
			hasEmail = true
		case "sms", "voice", "slack":
			personal = append(personal, s.ValueString())
		}
	}
	if len(personal) > 0 && !hasEmail {
		sort.Strings(personal)
		diags.AddAttributeError(at.AtName("channels"), "Channels need email",
			fmt.Sprintf("The server requires a rung that pages on %s to page on `email` as well. Add "+
				"\"email\" to `channels`.", strings.Join(personal, " and ")))
	}
}

// oncallPolicyStepPagesNobody reports whether a step's known targets are all
// absent. A step with an unknown target is given the benefit of the doubt.
func oncallPolicyStepPagesNobody(s OncallPolicyStepModel) bool {
	for _, set := range []types.Set{s.RotationIDs, s.EveryoneInRotationIDs, s.UserEmails} {
		if set.IsUnknown() || (!set.IsNull() && len(set.Elements()) > 0) {
			return false
		}
	}
	return !s.WholeTeam.IsUnknown() && !s.WholeTeam.ValueBool()
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *OncallEscalationPolicyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OncallEscalationPolicyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallEscalationPolicyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OncallEscalationPolicyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.client.GetOncallPolicy(ctx, org, state.TeamID.ValueString())
	if err != nil {
		summary, detail := oncallPolicyErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if p == nil {
		// The team is gone, and its policy with it.
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	state.ID = types.StringValue(oncallPolicyResourceID(org, state.TeamID.ValueString()))
	applyOncallPolicyToModel(ctx, p, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OncallEscalationPolicyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan OncallEscalationPolicyModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete resets the policy to the server's whole-team ladder; see the
// resource description.
func (r *OncallEscalationPolicyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OncallEscalationPolicyModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, err := r.client.SetOncallPolicy(ctx, org, state.TeamID.ValueString(), oncallPolicyResetBody()); err != nil {
		if isOncallTeamNotFound(err) {
			return
		}
		summary, detail := oncallPolicyErrorDiag("resetting", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *OncallEscalationPolicyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, teamID, found := strings.Cut(req.ID, "/")
	if !found {
		org, teamID = r.client.DefaultOrgID(), req.ID
	}
	if org == "" && !found {
		resp.Diagnostics.AddError("Missing organization",
			"The import ID is a bare team ID, and the provider has no `org_id`. Import as `{org_id}/{team_id}`, "+
				"or set `org_id` on the provider block (or the OPENOBSERVE_ORG_ID environment variable).")
		return
	}
	if org == "" || teamID == "" || strings.Contains(teamID, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{team_id}`, or a bare `{team_id}` for the provider's organization.")
		return
	}
	p, err := r.client.GetOncallPolicy(ctx, org, teamID)
	if err != nil {
		summary, detail := oncallPolicyErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if p == nil {
		resp.Diagnostics.AddError("On-call team not found",
			fmt.Sprintf("On-call team %q was not found in org %q, so it has no escalation policy to import.", teamID, org))
		return
	}
	state := OncallEscalationPolicyModel{
		ID:     types.StringValue(oncallPolicyResourceID(org, teamID)),
		OrgID:  types.StringValue(org),
		TeamID: types.StringValue(teamID),
		Rungs:  types.ListNull(oncallPolicyRungObjType),
	}
	applyOncallPolicyToModel(ctx, p, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// write PUTs the planned policy and maps what the server stored back onto
// the model.
func (r *OncallEscalationPolicyResource) write(ctx context.Context, org string, m *OncallEscalationPolicyModel, diags *diag.Diagnostics) {
	// Again, now that every value is known: a value unknown at validation
	// could still put rungs out of the order Read returns them in.
	validateOncallPolicyRungs(ctx, m.Rungs, diags)
	if diags.HasError() {
		return
	}
	body := oncallPolicyWriteFromModel(ctx, m, diags)
	if diags.HasError() {
		return
	}
	teamID := m.TeamID.ValueString()
	p, err := r.client.SetOncallPolicy(ctx, org, teamID, body)
	if err != nil {
		if isOncallTeamNotFound(err) {
			diags.AddError("On-call team not found",
				fmt.Sprintf("On-call team %q does not exist in org %q. Create it first, for example with "+
					"`openobserve_oncall_team`, and set `team_id` from its `id`.", teamID, org))
			return
		}
		summary, detail := oncallPolicyErrorDiag("writing", err)
		diags.AddError(summary, detail)
		return
	}
	m.OrgID = types.StringValue(org)
	m.ID = types.StringValue(oncallPolicyResourceID(org, teamID))
	applyOncallPolicyToModel(ctx, p, m, diags)
}

func oncallPolicyResourceID(orgID, teamID string) string {
	return orgID + "/" + teamID
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

func oncallPolicyWriteFromModel(ctx context.Context, m *OncallEscalationPolicyModel, diags *diag.Diagnostics) oncallPolicyWriteAPI {
	body := oncallPolicyWriteAPI{
		Rungs:        []OncallPolicyRungAPI{},
		Destinations: oncallPolicyUnique(stringsFromSet(ctx, m.Destinations, diags)),
		L0:           oncallPolicyL0Defaults(),
	}
	if !m.L0.IsNull() && !m.L0.IsUnknown() {
		var l0 OncallPolicyL0Model
		diags.Append(m.L0.As(ctx, &l0, basetypes.ObjectAsOptions{})...)
		var mode OncallPolicyL0ModeModel
		if !l0.Mode.IsNull() && !l0.Mode.IsUnknown() {
			diags.Append(l0.Mode.As(ctx, &mode, basetypes.ObjectAsOptions{})...)
		}
		d := oncallPolicyL0Defaults()
		body.L0 = OncallPolicyL0API{
			Mode: OncallPolicyL0ModesAPI{
				P1: oncallPolicyStringOr(mode.P1, d.Mode.P1),
				P2: oncallPolicyStringOr(mode.P2, d.Mode.P2),
				P3: oncallPolicyStringOr(mode.P3, d.Mode.P3),
				P4: oncallPolicyStringOr(mode.P4, d.Mode.P4),
			},
			TriageBudgetSeconds: oncallPolicyInt64Or(l0.TriageBudgetSeconds, d.TriageBudgetSeconds),
			AllowPromotion:      oncallPolicyBoolOr(l0.AllowPromotion, d.AllowPromotion),
			MaxPromotionSteps:   oncallPolicyInt64Or(l0.MaxPromotionSteps, d.MaxPromotionSteps),
			AllowDowngrade:      oncallPolicyBoolOr(l0.AllowDowngrade, d.AllowDowngrade),
			AllowSuppress:       oncallPolicyBoolOr(l0.AllowSuppress, d.AllowSuppress),
		}
	}
	var rungs []OncallPolicyRungModel
	if !m.Rungs.IsNull() && !m.Rungs.IsUnknown() {
		diags.Append(m.Rungs.ElementsAs(ctx, &rungs, false)...)
	}
	for _, rung := range rungs {
		out := OncallPolicyRungAPI{
			Priority: rung.Priority.ValueInt64(),
			Steps:    []OncallPolicyStepAPI{},
			Channels: oncallPolicyOrderChannels(stringsFromSet(ctx, rung.Channels, diags)),
		}
		var steps []OncallPolicyStepModel
		if !rung.Steps.IsNull() && !rung.Steps.IsUnknown() {
			diags.Append(rung.Steps.ElementsAs(ctx, &steps, false)...)
		}
		for _, step := range steps {
			out.Steps = append(out.Steps, OncallPolicyStepAPI{
				AfterMicros: step.AfterSeconds.ValueInt64() * oncallPolicyMicrosPerSecond,
				Targets:     oncallPolicyTargetsFromStep(ctx, step, diags),
			})
		}
		body.Rungs = append(body.Rungs, out)
	}
	return body
}

// oncallPolicyTargetsFromStep lists a step's targets in a fixed order:
// on-call rotations, whole rotations, people, then the whole team.
func oncallPolicyTargetsFromStep(ctx context.Context, s OncallPolicyStepModel, diags *diag.Diagnostics) []OncallPolicyTargetAPI {
	targets := []OncallPolicyTargetAPI{}
	for _, id := range stringsFromSet(ctx, s.RotationIDs, diags) {
		targets = append(targets, OncallPolicyTargetAPI{Kind: "rotation", RotationID: id})
	}
	for _, id := range stringsFromSet(ctx, s.EveryoneInRotationIDs, diags) {
		targets = append(targets, OncallPolicyTargetAPI{Kind: "rotation", RotationID: id, Mode: "all"})
	}
	for _, email := range stringsFromSet(ctx, s.UserEmails, diags) {
		targets = append(targets, OncallPolicyTargetAPI{Kind: "user", Email: email})
	}
	if s.WholeTeam.ValueBool() {
		targets = append(targets, OncallPolicyTargetAPI{Kind: "whole_team"})
	}
	return targets
}

// applyOncallPolicyToModel maps a stored policy onto m, with rungs sorted
// by priority and steps by delay, the order the configuration must use.
func applyOncallPolicyToModel(ctx context.Context, p *OncallPolicyAPI, m *OncallEscalationPolicyModel, diags *diag.Diagnostics) {
	m.Destinations = setFromStrings(ctx, oncallPolicyUnique(p.Destinations), diags)
	m.L0 = oncallPolicyL0Value(p.L0)

	rungs := append([]OncallPolicyRungAPI(nil), p.Rungs...)
	sort.SliceStable(rungs, func(a, b int) bool { return rungs[a].Priority < rungs[b].Priority })
	values := make([]attr.Value, 0, len(rungs))
	for _, rung := range rungs {
		values = append(values, oncallPolicyRungValue(ctx, rung, diags))
	}
	if diags.HasError() {
		return
	}
	list, d := types.ListValue(oncallPolicyRungObjType, values)
	diags.Append(d...)
	m.Rungs = list
}

func oncallPolicyRungValue(ctx context.Context, rung OncallPolicyRungAPI, diags *diag.Diagnostics) attr.Value {
	steps := append([]OncallPolicyStepAPI(nil), rung.Steps...)
	sort.SliceStable(steps, func(a, b int) bool { return steps[a].AfterMicros < steps[b].AfterMicros })
	stepValues := make([]attr.Value, 0, len(steps))
	for _, step := range steps {
		var onCall, everyone, users []string
		wholeTeam := false
		for _, t := range step.Targets {
			switch t.Kind {
			case "rotation":
				if t.Mode == "all" {
					everyone = append(everyone, t.RotationID)
				} else {
					onCall = append(onCall, t.RotationID)
				}
			case "user":
				users = append(users, t.Email)
			case "whole_team":
				wholeTeam = true
			}
		}
		stepValues = append(stepValues, objectValue(oncallPolicyStepAttrTypes, map[string]attr.Value{
			// The server stores microseconds; a delay set elsewhere to a fraction of a second reads back rounded down.
			"after_seconds":            types.Int64Value(step.AfterMicros / oncallPolicyMicrosPerSecond),
			"rotation_ids":             oncallPolicySetOrNull(ctx, onCall, diags),
			"everyone_in_rotation_ids": oncallPolicySetOrNull(ctx, everyone, diags),
			"user_emails":              oncallPolicySetOrNull(ctx, users, diags),
			"whole_team":               types.BoolValue(wholeTeam),
		}, diags))
	}
	stepList, d := types.ListValue(oncallPolicyStepObjType, stepValues)
	diags.Append(d...)
	return objectValue(oncallPolicyRungAttrTypes, map[string]attr.Value{
		"priority": types.Int64Value(rung.Priority),
		"channels": oncallPolicySetOrNull(ctx, rung.Channels, diags),
		"step":     stepList,
	}, diags)
}

// oncallPolicyOrderChannels lists channels in the order the server's own
// plan uses, so the stored order does not depend on set iteration.
func oncallPolicyOrderChannels(in []string) []string {
	out := []string{}
	for _, c := range oncallPolicyChannels {
		for _, have := range in {
			if have == c {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// oncallPolicySetOrNull is a set of the distinct strings in, or null when
// there are none.
func oncallPolicySetOrNull(ctx context.Context, in []string, diags *diag.Diagnostics) types.Set {
	in = oncallPolicyUnique(in)
	if len(in) == 0 {
		return types.SetNull(types.StringType)
	}
	return setFromStrings(ctx, in, diags)
}

// oncallPolicyUnique drops repeats, keeping the first of each.
func oncallPolicyUnique(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func oncallPolicyStringOr(v types.String, d string) string {
	if knownAndSet(v) {
		return v.ValueString()
	}
	return d
}

func oncallPolicyInt64Or(v types.Int64, d int64) int64 {
	if knownAndSet(v) {
		return v.ValueInt64()
	}
	return d
}

func oncallPolicyBoolOr(v types.Bool, d bool) bool {
	if knownAndSet(v) {
		return v.ValueBool()
	}
	return d
}

// oncallPolicyNotBlankValidator refuses an empty or all-whitespace string,
// which the server refuses for a rotation ID or an email; it stores any
// other value as sent.
type oncallPolicyNotBlankValidator struct{}

func (oncallPolicyNotBlankValidator) Description(context.Context) string {
	return "must not be empty or only whitespace"
}

func (v oncallPolicyNotBlankValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (oncallPolicyNotBlankValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if knownAndSet(req.ConfigValue) && strings.TrimSpace(req.ConfigValue.ValueString()) == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Blank value", "The value must not be empty or only whitespace.")
	}
}
