package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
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
	_ resource.Resource                   = &OncallTeamChannelResource{}
	_ resource.ResourceWithConfigure      = &OncallTeamChannelResource{}
	_ resource.ResourceWithImportState    = &OncallTeamChannelResource{}
	_ resource.ResourceWithValidateConfig = &OncallTeamChannelResource{}
)

// NewOncallTeamChannelResource returns a factory for the openobserve_oncall_team_channel resource.
func NewOncallTeamChannelResource() resource.Resource {
	return &OncallTeamChannelResource{}
}

// OncallTeamChannelResource manages the room an on-call team is talked to in.
type OncallTeamChannelResource struct {
	client *Client
}

// OncallTeamChannelResourceModel holds the Terraform state for a team channel.
type OncallTeamChannelResourceModel struct {
	ID                       types.String `tfsdk:"id"`
	OrgID                    types.String `tfsdk:"org_id"`
	TeamID                   types.String `tfsdk:"team_id"`
	Destinations             types.Set    `tfsdk:"destinations"`
	SlackSameRoomDestination types.String `tfsdk:"slack_same_room_destination"`
}

func (r *OncallTeamChannelResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_team_channel"
}

func (r *OncallTeamChannelResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an on-call team's own channel: the alert destinations a page's record is posted " +
			"to (the room), as opposed to the people the escalation ladder wakes. Declare at most one per team.\n\n" +
			oncallEnterpriseNote + "\n\n" +
			"A team that never set a channel falls back to its escalation policy's destinations. This resource " +
			"gives the team a channel of its own: creating it overwrites whatever channel the team had, " +
			"`destinations = []` means deliberately no channel, and destroying it puts the team back on its " +
			"policy's destinations (and unticks the same-room destination). A channel reset to the policy outside " +
			"Terraform is planned for creation again.\n\n" +
			"The team's native Slack room, set from Slack with `/o2 oncall here`, is not managed here and is " +
			"left as it is.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The team ID.",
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
				Description:   "ID of the team, from `openobserve_oncall_team.x.id`. Changing it replaces the resource.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"destinations": schema.SetAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "Names of the alert destinations (`openobserve_alert_destination`) the team's channel " +
					"posts to. An empty set means the team deliberately has no channel. The server does not check " +
					"that a name exists, so reference the destination resource rather than typing the name. Slack " +
					"app and Jira destinations are refused by the server, since neither is paged.",
				Validators: []validator.Set{
					setvalidator.ValueStringsAre(trimmedStringValidator{}),
				},
			},
			"slack_same_room_destination": schema.StringAttribute{
				Optional: true,
				Description: "One of `destinations`: the team's webhook destination that posts to the same Slack " +
					"room as the team's native Slack channel, used when the room cannot be posted to directly. " +
					"Leave it out for none.",
				Validators: []validator.String{trimmedStringValidator{}},
			},
		},
	}
}

func (r *OncallTeamChannelResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *OncallTeamChannelResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg OncallTeamChannelResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !knownAndSet(cfg.SlackSameRoomDestination) || cfg.Destinations.IsUnknown() || cfg.Destinations.IsNull() {
		return
	}
	want := cfg.SlackSameRoomDestination.ValueString()
	for _, v := range cfg.Destinations.Elements() {
		s, ok := v.(types.String)
		if !ok || s.IsUnknown() {
			return
		}
		if s.ValueString() == want {
			return
		}
	}
	resp.Diagnostics.AddAttributeError(path.Root("slack_same_room_destination"), "Not one of the team's destinations",
		fmt.Sprintf("%q must also be listed in `destinations`: the server only accepts one of the team's own "+
			"channel destinations as its same-room destination.", want))
}

func (r *OncallTeamChannelResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OncallTeamChannelResourceModel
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

func (r *OncallTeamChannelResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OncallTeamChannelResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	ch, err := r.client.GetOncallTeamChannel(ctx, org, state.TeamID.ValueString())
	if err != nil {
		summary, detail := oncallCoreErrorDiag("reading", "on-call team channel", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	// A team that is gone, or back on its policy's destinations, has no
	// channel of its own left to manage.
	if ch == nil || ch.Source != "team" {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	applyOncallTeamChannel(ctx, ch, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OncallTeamChannelResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan OncallTeamChannelResourceModel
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

func (r *OncallTeamChannelResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OncallTeamChannelResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// Destinations left out put the team back on its policy's list; the blank
	// same-room destination unticks the one this resource may have set.
	untick := ""
	_, err := r.client.SetOncallTeamChannel(ctx, org, state.TeamID.ValueString(),
		oncallTeamChannelWriteAPI{SlackSameRoomDestination: &untick})
	if err != nil && !oncallCoreMissing(err) {
		summary, detail := oncallCoreErrorDiag("resetting", "on-call team channel", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *OncallTeamChannelResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, teamID, ok := oncallCoreSplitImportID(r.client, req.ID)
	if !ok {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{team_id}`, or a bare `{team_id}` for the provider's organization.")
		return
	}
	ch, err := r.client.GetOncallTeamChannel(ctx, org, teamID)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("importing", "on-call team channel", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if ch == nil {
		resp.Diagnostics.AddError("On-call team not found", fmt.Sprintf("On-call team %q not found in org %q.", teamID, org))
		return
	}
	if ch.Source != "team" {
		resp.Diagnostics.AddError("Team has no channel of its own",
			fmt.Sprintf("On-call team %q falls back to its escalation policy's destinations, so there is no "+
				"channel to import. Create the resource instead; creating it sets the team's channel.", teamID))
		return
	}
	state := OncallTeamChannelResourceModel{
		OrgID:  types.StringValue(org),
		TeamID: types.StringValue(teamID),
	}
	applyOncallTeamChannel(ctx, ch, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// write sends the planned channel and records the answer in m.
func (r *OncallTeamChannelResource) write(ctx context.Context, m *OncallTeamChannelResourceModel, diags *diag.Diagnostics) {
	org := requireOrg(r.client, m.OrgID, diags)
	dests := stringsFromSet(ctx, m.Destinations, diags)
	if diags.HasError() {
		return
	}
	if dests == nil {
		dests = []string{}
	}
	sameRoom := m.SlackSameRoomDestination.ValueString() // "" unticks it
	ch, err := r.client.SetOncallTeamChannel(ctx, org, m.TeamID.ValueString(), oncallTeamChannelWriteAPI{
		Destinations:             &dests,
		SlackSameRoomDestination: &sameRoom,
	})
	if err != nil {
		summary, detail := oncallCoreErrorDiag("setting", "on-call team channel", err)
		diags.AddError(summary, detail)
		return
	}
	m.OrgID = types.StringValue(org)
	applyOncallTeamChannel(ctx, ch, m, diags)
}

// applyOncallTeamChannel copies a team's own channel into m.
func applyOncallTeamChannel(ctx context.Context, ch *OncallTeamChannelAPI, m *OncallTeamChannelResourceModel, diags *diag.Diagnostics) {
	m.ID = types.StringValue(ch.TeamID)
	m.TeamID = types.StringValue(ch.TeamID)
	dests := make([]string, 0, len(ch.Destinations))
	for _, d := range ch.Destinations {
		if d = strings.TrimSpace(d); d != "" {
			dests = append(dests, d)
		}
	}
	m.Destinations = setFromStrings(ctx, dests, diags)
	m.SlackSameRoomDestination = types.StringNull()
	if ch.SlackSameRoomDestination != nil && *ch.SlackSameRoomDestination != "" {
		m.SlackSameRoomDestination = types.StringValue(*ch.SlackSameRoomDestination)
	}
}
