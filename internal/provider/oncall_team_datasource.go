package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ datasource.DataSourceWithConfigure        = &OncallTeamDataSource{}
	_ datasource.DataSourceWithConfigValidators = &OncallTeamDataSource{}
	_ datasource.DataSourceWithConfigure        = &OncallTeamsDataSource{}
)

// oncallTeamAttrTypes describes one team in the openobserve_oncall_teams list.
var oncallTeamAttrTypes = map[string]attr.Type{
	"id":                   types.StringType,
	"name":                 types.StringType,
	"timezone":             types.StringType,
	"description":          types.StringType,
	"channel_destinations": types.ListType{ElemType: types.StringType},
}

// oncallTeamChannelValue is a team's own channel list: null while it falls
// back to its escalation policy's destinations.
func oncallTeamChannelValue(ctx context.Context, t *OncallTeamAPI, diags *diag.Diagnostics) types.List {
	if t.ChannelDestinations == nil {
		return types.ListNull(types.StringType)
	}
	return listFromStrings(ctx, append([]string{}, (*t.ChannelDestinations)...), diags)
}

// ---------------------------------------------------------------------------
// Single team
// ---------------------------------------------------------------------------

// NewOncallTeamDataSource returns a factory for the openobserve_oncall_team data source.
func NewOncallTeamDataSource() datasource.DataSource { return &OncallTeamDataSource{} }

// OncallTeamDataSource reads one on-call team by ID or by name.
type OncallTeamDataSource struct{ client *Client }

// OncallTeamDataSourceModel holds the state for an on-call team lookup.
type OncallTeamDataSourceModel struct {
	ID                  types.String `tfsdk:"id"`
	OrgID               types.String `tfsdk:"org_id"`
	Name                types.String `tfsdk:"name"`
	Timezone            types.String `tfsdk:"timezone"`
	Description         types.String `tfsdk:"description"`
	ChannelDestinations types.List   `tfsdk:"channel_destinations"`
}

func (d *OncallTeamDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_team"
}

func (d *OncallTeamDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads an existing on-call team, looked up either by `id` or by `name`.\n\n" + oncallEnterpriseNote,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Team ID. Supply this or `name`.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"org_id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Organization identifier. Defaults to the provider's `org_id`.",
			},
			"name": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Team name, matched exactly. Supply this or `id`.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"timezone":    schema.StringAttribute{Computed: true, Description: "IANA timezone of the team."},
			"description": schema.StringAttribute{Computed: true, Description: "Description of the team."},
			"channel_destinations": schema.ListAttribute{
				ElementType: types.StringType,
				Computed:    true,
				Description: "Alert destinations the team's own channel posts to. Null while the team falls back to " +
					"its escalation policy's destinations; empty when it deliberately has no channel.",
			},
		},
	}
}

func (d *OncallTeamDataSource) ConfigValidators(_ context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *OncallTeamDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := configureDataSourceClient(req, resp); c != nil {
		d.client = c
	}
}

func (d *OncallTeamDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg OncallTeamDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(d.client, cfg.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	var team *OncallTeamAPI
	if !cfg.ID.IsNull() {
		t, err := d.client.GetOncallTeam(ctx, org, cfg.ID.ValueString())
		if err != nil {
			summary, detail := oncallCoreErrorDiag("reading", "on-call team", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
		if t == nil {
			resp.Diagnostics.AddError("On-call team not found",
				fmt.Sprintf("No on-call team with ID %q exists in org %q.", cfg.ID.ValueString(), org))
			return
		}
		team = t
	} else {
		teams, err := d.client.ListOncallTeams(ctx, org)
		if err != nil {
			summary, detail := oncallCoreErrorDiag("listing", "on-call teams", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
		for i := range teams {
			if teams[i].Name == cfg.Name.ValueString() {
				team = &teams[i]
				break
			}
		}
		if team == nil {
			resp.Diagnostics.AddError("On-call team not found",
				fmt.Sprintf("No on-call team named %q exists in org %q.", cfg.Name.ValueString(), org))
			return
		}
	}

	state := OncallTeamDataSourceModel{
		ID:                  types.StringValue(team.ID),
		OrgID:               types.StringValue(org),
		Name:                types.StringValue(team.Name),
		Timezone:            types.StringValue(team.Timezone),
		Description:         stringFromPtr(team.Description),
		ChannelDestinations: oncallTeamChannelValue(ctx, team, &resp.Diagnostics),
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// ---------------------------------------------------------------------------
// Team list
// ---------------------------------------------------------------------------

// NewOncallTeamsDataSource returns a factory for the openobserve_oncall_teams data source.
func NewOncallTeamsDataSource() datasource.DataSource { return &OncallTeamsDataSource{} }

// OncallTeamsDataSource lists the on-call teams of an organization.
type OncallTeamsDataSource struct{ client *Client }

// OncallTeamsDataSourceModel holds the state for the team list.
type OncallTeamsDataSourceModel struct {
	ID    types.String `tfsdk:"id"`
	OrgID types.String `tfsdk:"org_id"`
	Teams types.List   `tfsdk:"teams"`
}

func (d *OncallTeamsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_teams"
}

func (d *OncallTeamsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Lists the on-call teams of an organization, in the server's order (by ID, roughly creation " +
			"order).\n\n" + oncallEnterpriseNote,
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "The organization identifier."},
			"org_id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Organization identifier. Defaults to the provider's `org_id`.",
			},
			"teams": schema.ListNestedAttribute{
				Computed:    true,
				Description: "The teams.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id":          schema.StringAttribute{Computed: true, Description: "Team ID."},
						"name":        schema.StringAttribute{Computed: true, Description: "Team name."},
						"timezone":    schema.StringAttribute{Computed: true, Description: "IANA timezone of the team."},
						"description": schema.StringAttribute{Computed: true, Description: "Description of the team."},
						"channel_destinations": schema.ListAttribute{
							ElementType: types.StringType,
							Computed:    true,
							Description: "Alert destinations of the team's own channel; null while it falls back to " +
								"its escalation policy's destinations.",
						},
					},
				},
			},
		},
	}
}

func (d *OncallTeamsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := configureDataSourceClient(req, resp); c != nil {
		d.client = c
	}
}

func (d *OncallTeamsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg OncallTeamsDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(d.client, cfg.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	teams, err := d.client.ListOncallTeams(ctx, org)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("listing", "on-call teams", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	items := make([]attr.Value, 0, len(teams))
	for i := range teams {
		t := &teams[i]
		items = append(items, objectValue(oncallTeamAttrTypes, map[string]attr.Value{
			"id":                   types.StringValue(t.ID),
			"name":                 types.StringValue(t.Name),
			"timezone":             types.StringValue(t.Timezone),
			"description":          stringFromPtr(t.Description),
			"channel_destinations": oncallTeamChannelValue(ctx, t, &resp.Diagnostics),
		}, &resp.Diagnostics))
	}
	list, diags := types.ListValue(types.ObjectType{AttrTypes: oncallTeamAttrTypes}, items)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	state := OncallTeamsDataSourceModel{
		ID:    types.StringValue(org),
		OrgID: types.StringValue(org),
		Teams: list,
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
