package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                   = &OncallOwnershipRuleResource{}
	_ resource.ResourceWithConfigure      = &OncallOwnershipRuleResource{}
	_ resource.ResourceWithImportState    = &OncallOwnershipRuleResource{}
	_ resource.ResourceWithValidateConfig = &OncallOwnershipRuleResource{}
)

// NewOncallOwnershipRuleResource returns a factory for the openobserve_oncall_ownership_rule resource.
func NewOncallOwnershipRuleResource() resource.Resource {
	return &OncallOwnershipRuleResource{}
}

// OncallOwnershipRuleResource manages a team's claim on a dimension path.
type OncallOwnershipRuleResource struct {
	client *Client
}

// OncallOwnershipRuleResourceModel holds the Terraform state for an ownership rule.
type OncallOwnershipRuleResourceModel struct {
	ID         types.String `tfsdk:"id"`
	OrgID      types.String `tfsdk:"org_id"`
	TeamID     types.String `tfsdk:"team_id"`
	Dimensions types.Map    `tfsdk:"dimensions"`
}

func (r *OncallOwnershipRuleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_ownership_rule"
}

func (r *OncallOwnershipRuleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an on-call ownership rule: a team's claim on a path of identity dimensions, such " +
			"as `{service = \"checkout\"}`. An alert that does not name its own `oncall_team` pages the team whose " +
			"rule matches its dimensions most specifically; what no rule claims goes to the default team of " +
			"`openobserve_oncall_routing_config`.\n\n" + oncallEnterpriseNote + "\n\n" +
			"Only one rule in the organization may claim a given path, whichever team it belongs to. The server " +
			"refuses a create or an update whose path equals another rule's with 409: \"<team> already owns " +
			"this path\" when that rule belongs to another team, and \"This team already owns this path\" " +
			"when it belongs to the same team. Paths are compared exactly after the server trims dimension " +
			"names and trims and lowercases values, ignoring order; a wildcard value is not compared by what " +
			"it matches, so `service = \"pay-*\"` and `service = \"pay\"` can be claimed by different rules. " +
			"Deleting a team deletes its rules with it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned rule ID.",
				PlanModifiers: []planmodifier.String{oncallRuleIDModifier{}},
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
				Required:    true,
				Description: "ID of the owning team, from `openobserve_oncall_team.x.id`. Changing it repoints the rule in place.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"dimensions": schema.MapAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "Dimension values that must all match, keyed by dimension name. Names are the " +
					"organization's correlation field group IDs (such as `service`, `k8s-cluster` or " +
					"`k8s-namespace`); `service` is always accepted, and the server refuses any other name that " +
					"is not a field group of the organization. A value may end in `*` to claim every value with " +
					"that prefix (`db-*`), but `*` may appear nowhere else and a bare `*` is refused. Values must " +
					"be lowercase, as the server stores and matches them. Changing it updates the rule in place.",
				Validators: []validator.Map{mapvalidator.SizeAtLeast(1)},
			},
		},
	}
}

func (r *OncallOwnershipRuleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *OncallOwnershipRuleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var dims types.Map
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("dimensions"), &dims)...)
	if resp.Diagnostics.HasError() || dims.IsNull() || dims.IsUnknown() {
		return
	}
	at := path.Root("dimensions")
	for k, v := range dims.Elements() {
		if k == "" || k != strings.TrimSpace(k) {
			resp.Diagnostics.AddAttributeError(at, "Invalid dimension name",
				fmt.Sprintf("Dimension name %q must not be blank or start or end with whitespace: the server trims it.", k))
			continue
		}
		s, ok := v.(types.String)
		if !ok || s.IsUnknown() || s.IsNull() {
			continue
		}
		if msg := oncallOwnershipValueProblem(s.ValueString()); msg != "" {
			resp.Diagnostics.AddAttributeError(at.AtMapKey(k), "Invalid dimension value",
				fmt.Sprintf("Dimension %q: %s", k, msg))
		}
	}
}

// oncallOwnershipValueProblem says why the server would refuse or rewrite a
// dimension value, or returns "".
func oncallOwnershipValueProblem(v string) string {
	switch {
	case strings.TrimSpace(v) == "":
		return "the value must not be blank."
	case v != strings.TrimSpace(v):
		return fmt.Sprintf("%q must not start or end with whitespace: the server trims it.", v)
	case v != strings.ToLower(v):
		return fmt.Sprintf("%q must be lowercase: the server stores and matches values lowercased, so write %q.",
			v, strings.ToLower(v))
	case v == "*":
		return "a bare `*` claims every value of the dimension and is refused by the server; nominate a " +
			"default team with `openobserve_oncall_routing_config` instead."
	case strings.Contains(strings.TrimSuffix(v, "*"), "*"):
		return fmt.Sprintf("%q may only use `*` as its last character, as a prefix claim like `db-*`.", v)
	}
	return ""
}

func (r *OncallOwnershipRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OncallOwnershipRuleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	body := oncallOwnershipRuleWriteAPI{
		TeamID:     plan.TeamID.ValueString(),
		Dimensions: stringsFromMap(ctx, plan.Dimensions, &resp.Diagnostics),
	}
	if resp.Diagnostics.HasError() {
		return
	}
	rule, err := r.client.CreateOncallOwnershipRule(ctx, org, body)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("creating", "on-call ownership rule", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	applyOncallOwnershipRule(ctx, rule, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallOwnershipRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OncallOwnershipRuleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	rule, err := r.client.GetOncallOwnershipRule(ctx, org, state.ID.ValueString())
	if err != nil {
		summary, detail := oncallCoreErrorDiag("reading", "on-call ownership rule", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if rule == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	applyOncallOwnershipRule(ctx, rule, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OncallOwnershipRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state OncallOwnershipRuleResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	body := oncallOwnershipRuleWriteAPI{
		TeamID:     plan.TeamID.ValueString(),
		Dimensions: stringsFromMap(ctx, plan.Dimensions, &resp.Diagnostics),
	}
	if resp.Diagnostics.HasError() {
		return
	}
	rule, err := r.client.UpdateOncallOwnershipRule(ctx, org, state.ID.ValueString(), body)
	if oncallCoreMissing(err) && !plan.ID.Equal(state.ID) {
		// Repointed at a team that replaced the old one: deleting the old team
		// deleted this rule with it, so it is created anew. The planned ID is
		// unknown in exactly this case (oncallRuleIDModifier).
		rule, err = r.client.CreateOncallOwnershipRule(ctx, org, body)
	}
	if err != nil {
		summary, detail := oncallCoreErrorDiag("updating", "on-call ownership rule", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	applyOncallOwnershipRule(ctx, rule, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallOwnershipRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OncallOwnershipRuleResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteOncallOwnershipRule(ctx, org, state.ID.ValueString()); err != nil {
		summary, detail := oncallCoreErrorDiag("deleting", "on-call ownership rule", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *OncallOwnershipRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, ok := oncallCoreSplitImportID(r.client, req.ID)
	if !ok {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{rule_id}`, or a bare `{rule_id}` for the provider's organization.")
		return
	}
	rule, err := r.client.GetOncallOwnershipRule(ctx, org, id)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("importing", "on-call ownership rule", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if rule == nil {
		resp.Diagnostics.AddError("On-call ownership rule not found",
			fmt.Sprintf("Ownership rule %q not found in org %q.", id, org))
		return
	}
	state := OncallOwnershipRuleResourceModel{
		OrgID:      types.StringValue(org),
		Dimensions: types.MapNull(types.StringType),
	}
	applyOncallOwnershipRule(ctx, rule, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// oncallRuleIDModifier keeps the rule ID from state, except when team_id
// changes: the old team may be replaced in the same apply, and deleting a
// team deletes its rules, so the update may have to create the rule again
// under a new ID.
type oncallRuleIDModifier struct{}

func (oncallRuleIDModifier) Description(context.Context) string {
	return "Keeps the rule ID unless team_id changes."
}

func (m oncallRuleIDModifier) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (oncallRuleIDModifier) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.Plan.Raw.IsNull() || !req.PlanValue.IsUnknown() {
		return
	}
	var planTeam, stateTeam types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("team_id"), &planTeam)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("team_id"), &stateTeam)...)
	if planTeam.Equal(stateTeam) {
		resp.PlanValue = req.StateValue
	}
}

// applyOncallOwnershipRule copies a rule into m, keeping the prior
// dimensions when the server's differ only by case: Rust's lowercasing
// differs from Go's for a few characters the validator lets through.
func applyOncallOwnershipRule(ctx context.Context, rule *OncallOwnershipRuleAPI, m *OncallOwnershipRuleResourceModel, diags *diag.Diagnostics) {
	m.ID = types.StringValue(rule.ID)
	m.TeamID = types.StringValue(rule.TeamID)
	var prior map[string]string
	if !m.Dimensions.IsNull() && !m.Dimensions.IsUnknown() {
		prior = stringsFromMap(ctx, m.Dimensions, diags)
	}
	if oncallSameDimensions(prior, rule.Dimensions) {
		return
	}
	m.Dimensions = mapFromStrings(ctx, rule.Dimensions, diags)
}

// oncallSameDimensions reports whether two dimension maps name the same keys
// with values equal ignoring case.
func oncallSameDimensions(a, b map[string]string) bool {
	if a == nil || len(a) != len(b) {
		return false
	}
	for k, want := range a {
		got, ok := b[k]
		if !ok || !strings.EqualFold(want, got) {
			return false
		}
	}
	return true
}
