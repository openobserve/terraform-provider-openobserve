package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &OncallTeamResource{}
	_ resource.ResourceWithConfigure   = &OncallTeamResource{}
	_ resource.ResourceWithImportState = &OncallTeamResource{}
)

// oncallTeamMaxNameLen is the server's limit on a team name, in characters.
const oncallTeamMaxNameLen = 200

// oncallEnterpriseNote is the edition line every on-call schema description
// carries.
const oncallEnterpriseNote = "**Requires OpenObserve Enterprise v1.2.0 or later with on-call enabled** " +
	"(`O2_ONCALL_ENABLED`, on by default). An open-source or older server is refused with a diagnostic saying so."

// NewOncallTeamResource returns a factory for the openobserve_oncall_team resource.
func NewOncallTeamResource() resource.Resource {
	return &OncallTeamResource{}
}

// OncallTeamResource manages an on-call team.
type OncallTeamResource struct {
	client *Client
}

// OncallTeamResourceModel holds the Terraform state for an on-call team.
type OncallTeamResourceModel struct {
	ID          types.String `tfsdk:"id"`
	OrgID       types.String `tfsdk:"org_id"`
	Name        types.String `tfsdk:"name"`
	Timezone    types.String `tfsdk:"timezone"`
	Description types.String `tfsdk:"description"`
}

func (r *OncallTeamResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_team"
}

func (r *OncallTeamResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an OpenObserve on-call team: a group of people paged together, with its own " +
			"schedule, escalation policy and channel.\n\n" + oncallEnterpriseNote + "\n\n" +
			"Creating a team also creates its default escalation policy on the server. Changing `timezone` also " +
			"moves the team's schedule to the new zone when the schedule was in the old one. Destroying a team " +
			"deletes its members, schedule, escalation policy, overrides and ownership rules with it; the server " +
			"refuses (409) while the team is the organization's default team (`openobserve_oncall_routing_config`) " +
			"or while alerts name it in `oncall_team`. Replacing a team (a change of `org_id`, or `-replace`) " +
			"destroys it before the new one exists, so it fails the same way while the team is the default or " +
			"named by alerts: point those at another team first.\n\n" +
			"Point an alert at the team with `oncall_team = openobserve_oncall_team.x.id` on `openobserve_alert`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned team ID. This is the value `team_id` attributes and `openobserve_alert.oncall_team` take.",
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
			"name": schema.StringAttribute{
				Required: true,
				Description: "Team name, unique in the organization, at most 200 characters, with no leading or " +
					"trailing spaces.",
				Validators: []validator.String{
					stringvalidator.UTF8LengthBetween(1, oncallTeamMaxNameLen),
					trimmedStringValidator{},
				},
			},
			"timezone": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("UTC"),
				Description: "IANA timezone the team's schedule and restriction windows are read in, such as " +
					"`Europe/Berlin`. Defaults to `UTC`. The server refuses a name it does not know.",
				Validators: []validator.String{trimmedStringValidator{}},
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Description: "Free-text description of the team. Removing it clears it on the server.",
			},
		},
	}
}

func (r *OncallTeamResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *OncallTeamResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OncallTeamResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	team, err := r.client.CreateOncallTeam(ctx, org, oncallTeamCreateAPI{
		Name:        plan.Name.ValueString(),
		Timezone:    plan.Timezone.ValueString(),
		Description: optString(plan.Description),
	})
	if err != nil {
		summary, detail := oncallCoreErrorDiag("creating", "on-call team", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	applyOncallTeamToModel(team, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallTeamResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OncallTeamResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	team, err := r.client.GetOncallTeam(ctx, org, state.ID.ValueString())
	if err != nil {
		summary, detail := oncallCoreErrorDiag("reading", "on-call team", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if team == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	applyOncallTeamToModel(team, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OncallTeamResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state OncallTeamResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// The server patches, so description goes as null to clear it.
	team, err := r.client.UpdateOncallTeam(ctx, org, state.ID.ValueString(), oncallTeamUpdateAPI{
		Name:        plan.Name.ValueString(),
		Timezone:    plan.Timezone.ValueString(),
		Description: optString(plan.Description),
	})
	if err != nil {
		summary, detail := oncallCoreErrorDiag("updating", "on-call team", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.ID = state.ID
	plan.OrgID = types.StringValue(org)
	applyOncallTeamToModel(team, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallTeamResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OncallTeamResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteOncallTeam(ctx, org, state.ID.ValueString()); err != nil {
		summary, detail := oncallCoreErrorDiag("deleting", "on-call team", err)
		var apiErr *apiError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			detail += "\n\nNominate another default team or remove `openobserve_oncall_routing_config`, and " +
				"point every alert that names this team in `oncall_team` at another team, then destroy it again."
		}
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *OncallTeamResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, ok := oncallCoreSplitImportID(r.client, req.ID)
	if !ok {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{team_id}`, or a bare `{team_id}` for the provider's organization.")
		return
	}
	team, err := r.client.GetOncallTeam(ctx, org, id)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("importing", "on-call team", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if team == nil {
		resp.Diagnostics.AddError("On-call team not found", fmt.Sprintf("On-call team %q not found in org %q.", id, org))
		return
	}
	state := OncallTeamResourceModel{OrgID: types.StringValue(org)}
	applyOncallTeamToModel(team, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// applyOncallTeamToModel copies a team as the server holds it into m.
func applyOncallTeamToModel(t *OncallTeamAPI, m *OncallTeamResourceModel) {
	m.ID = types.StringValue(t.ID)
	m.Name = types.StringValue(t.Name)
	m.Timezone = types.StringValue(t.Timezone)
	m.Description = stringFromPtr(t.Description)
}

// oncallCoreSplitImportID splits `{org_id}/{id}` or a bare `{id}` for the
// provider's organization.
func oncallCoreSplitImportID(client *Client, raw string) (string, string, bool) {
	org, id, found := strings.Cut(raw, "/")
	if !found {
		org, id = client.DefaultOrgID(), raw
	}
	if org == "" || id == "" || strings.Contains(id, "/") {
		return "", "", false
	}
	return org, id, true
}
