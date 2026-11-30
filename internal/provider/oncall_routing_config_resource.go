package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &OncallRoutingConfigResource{}
	_ resource.ResourceWithConfigure   = &OncallRoutingConfigResource{}
	_ resource.ResourceWithImportState = &OncallRoutingConfigResource{}
)

// NewOncallRoutingConfigResource returns a factory for the openobserve_oncall_routing_config resource.
func NewOncallRoutingConfigResource() resource.Resource {
	return &OncallRoutingConfigResource{}
}

// OncallRoutingConfigResource manages the organization's on-call routing
// configuration, a singleton.
type OncallRoutingConfigResource struct {
	client *Client
}

// OncallRoutingConfigResourceModel holds the Terraform state for the routing config.
type OncallRoutingConfigResourceModel struct {
	ID              types.String `tfsdk:"id"`
	OrgID           types.String `tfsdk:"org_id"`
	DefaultTeamID   types.String `tfsdk:"default_team_id"`
	DefaultTeamName types.String `tfsdk:"default_team_name"`
}

func (r *OncallRoutingConfigResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_routing_config"
}

func (r *OncallRoutingConfigResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages the organization's on-call routing configuration: the default team that is paged " +
			"for whatever no alert's `oncall_team` and no ownership rule claims. Declare at most one per " +
			"organization.\n\n" + oncallEnterpriseNote + "\n\n" +
			"Creating it overwrites any default team already set. Destroying it clears the setting, so signals " +
			"that nothing routes go to the unrouted queue again. While a team is the default, the server " +
			"refuses to delete that team; Terraform destroys this resource first because it references the team.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The organization identifier.",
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
			"default_team_id": schema.StringAttribute{
				Required:    true,
				Description: "ID of the default team, from `openobserve_oncall_team.x.id`. It must be a team of this organization.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1), trimmedStringValidator{}},
			},
			"default_team_name": schema.StringAttribute{
				Computed:    true,
				Description: "Name of the default team.",
			},
		},
	}
}

func (r *OncallRoutingConfigResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *OncallRoutingConfigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OncallRoutingConfigResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallRoutingConfigResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OncallRoutingConfigResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	cfg, err := r.client.GetOncallRoutingConfig(ctx, org)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("reading", "on-call routing config", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	// Cleared outside Terraform: there is nothing left to manage.
	if cfg.DefaultTeamID == nil || *cfg.DefaultTeamID == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	applyOncallRoutingConfig(org, cfg, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OncallRoutingConfigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan OncallRoutingConfigResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallRoutingConfigResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OncallRoutingConfigResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, err := r.client.SetOncallRoutingConfig(ctx, org, nil); err != nil {
		summary, detail := oncallCoreErrorDiag("clearing", "on-call routing config", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *OncallRoutingConfigResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org := req.ID
	if org == "" || strings.Contains(org, "/") {
		resp.Diagnostics.AddError("Invalid import ID", "Import ID must be the organization identifier, such as `default`.")
		return
	}
	cfg, err := r.client.GetOncallRoutingConfig(ctx, org)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("importing", "on-call routing config", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if cfg.DefaultTeamID == nil || *cfg.DefaultTeamID == "" {
		resp.Diagnostics.AddError("No default on-call team set",
			fmt.Sprintf("Org %q has no default on-call team, so there is nothing to import. Create the resource instead.", org))
		return
	}
	var state OncallRoutingConfigResourceModel
	applyOncallRoutingConfig(org, cfg, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// write nominates the planned default team and records the answer in m.
func (r *OncallRoutingConfigResource) write(ctx context.Context, m *OncallRoutingConfigResourceModel, diags *diag.Diagnostics) {
	org := requireOrg(r.client, m.OrgID, diags)
	if diags.HasError() {
		return
	}
	team := m.DefaultTeamID.ValueString()
	cfg, err := r.client.SetOncallRoutingConfig(ctx, org, &team)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("setting", "on-call routing config", err)
		diags.AddError(summary, detail)
		return
	}
	applyOncallRoutingConfig(org, cfg, m)
	// The answer is the planned team; keep the planned spelling.
	m.DefaultTeamID = types.StringValue(team)
}

func applyOncallRoutingConfig(org string, cfg *OncallRoutingConfigAPI, m *OncallRoutingConfigResourceModel) {
	m.ID = types.StringValue(org)
	m.OrgID = types.StringValue(org)
	m.DefaultTeamID = stringFromPtr(cfg.DefaultTeamID)
	m.DefaultTeamName = stringFromPtr(cfg.DefaultTeamName)
}
