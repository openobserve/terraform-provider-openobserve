package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &OncallTeamMemberResource{}
	_ resource.ResourceWithConfigure   = &OncallTeamMemberResource{}
	_ resource.ResourceWithImportState = &OncallTeamMemberResource{}
)

// NewOncallTeamMemberResource returns a factory for the openobserve_oncall_team_member resource.
func NewOncallTeamMemberResource() resource.Resource {
	return &OncallTeamMemberResource{}
}

// OncallTeamMemberResource manages one person's membership of an on-call team.
type OncallTeamMemberResource struct {
	client *Client
}

// OncallTeamMemberResourceModel holds the Terraform state for a membership.
type OncallTeamMemberResourceModel struct {
	ID        types.String `tfsdk:"id"`
	OrgID     types.String `tfsdk:"org_id"`
	TeamID    types.String `tfsdk:"team_id"`
	UserEmail types.String `tfsdk:"user_email"`
}

func (r *OncallTeamMemberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_team_member"
}

func (r *OncallTeamMemberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Adds one person to an on-call team. Use one resource per person (for example with " +
			"`for_each`); people added to the team outside Terraform are left alone.\n\n" + oncallEnterpriseNote + "\n\n" +
			"The person must be a user of the organization (the root user is always accepted). The server stores " +
			"the email lowercased; the configured spelling is kept when it differs only by case.\n\n" +
			"Membership is not only a list: the server keeps the team's rotations in step with it. Adding a " +
			"member to a team with no rotation creates the default weekly rotation (and a secondary one from two " +
			"members on); adding one to a team still on a single unrestricted rotation appends them to its " +
			"handover order; a team with several or restricted rotations is left alone. Removing a member takes " +
			"them off every rotation (a rotation they were the last person on then staffs nobody), drops their " +
			"future overrides, and hands pages they had acknowledged back to the team. When the rotations " +
			"change this way, a team whose escalation policy is still the generated default ladder gets that " +
			"ladder regenerated for the new rotations. When the team's schedule " +
			"is managed with `openobserve_oncall_schedule`, list the same people there and make the schedule " +
			"depend on the members, so the two agree.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{team_id}/{user_email}`, with the email lowercased.",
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
				Description:   "ID of the team, from `openobserve_oncall_team.x.id`. Changing it replaces the membership.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"user_email": schema.StringAttribute{
				Required: true,
				Description: "Email of the member, a user of the organization. Matched case-insensitively. " +
					"Changing it replaces the membership.",
				PlanModifiers: []planmodifier.String{oncallMemberEmailReplace{}},
				Validators: []validator.String{
					trimmedStringValidator{},
					stringvalidator.RegexMatches(oncallEmailRE, "must be an email address"),
				},
			},
		},
	}
}

func (r *OncallTeamMemberResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *OncallTeamMemberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan OncallTeamMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	teamID, email := plan.TeamID.ValueString(), plan.UserEmail.ValueString()
	roster, err := r.client.AddOncallTeamMember(ctx, org, teamID, email)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("adding", "on-call team member", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if oncallFindMember(roster, email) == nil {
		resp.Diagnostics.AddError("On-call team member not added",
			fmt.Sprintf("OpenObserve accepted %q but the roster of team %q it returned does not list them.", email, teamID))
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ID = oncallMemberID(teamID, email)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallTeamMemberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OncallTeamMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	roster, found, err := r.client.ListOncallTeamMembers(ctx, org, state.TeamID.ValueString())
	if err != nil {
		summary, detail := oncallCoreErrorDiag("reading", "on-call team members", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	m := oncallFindMember(roster, state.UserEmail.ValueString())
	if !found || m == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	state.UserEmail = keepEmailSpelling(state.UserEmail, m.UserEmail)
	state.ID = oncallMemberID(state.TeamID.ValueString(), state.UserEmail.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only runs for a change of email spelling that differs by case, which
// the server already treats as the same person.
func (r *OncallTeamMemberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state OncallTeamMemberResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.OrgID = state.OrgID
	plan.ID = oncallMemberID(plan.TeamID.ValueString(), plan.UserEmail.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OncallTeamMemberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state OncallTeamMemberResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.RemoveOncallTeamMember(ctx, org, state.TeamID.ValueString(), state.UserEmail.ValueString()); err != nil {
		summary, detail := oncallCoreErrorDiag("removing", "on-call team member", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *OncallTeamMemberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	var org, teamID, email string
	switch len(parts) {
	case 2:
		org, teamID, email = r.client.DefaultOrgID(), parts[0], parts[1]
	case 3:
		org, teamID, email = parts[0], parts[1], parts[2]
	}
	if org == "" || teamID == "" || email == "" {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{team_id}/{user_email}`, or `{team_id}/{user_email}` for the provider's "+
				"organization.")
		return
	}
	roster, found, err := r.client.ListOncallTeamMembers(ctx, org, teamID)
	if err != nil {
		summary, detail := oncallCoreErrorDiag("importing", "on-call team member", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if !found {
		resp.Diagnostics.AddError("On-call team not found", fmt.Sprintf("On-call team %q not found in org %q.", teamID, org))
		return
	}
	m := oncallFindMember(roster, email)
	if m == nil {
		resp.Diagnostics.AddError("On-call team member not found",
			fmt.Sprintf("%q is not a member of on-call team %q in org %q.", email, teamID, org))
		return
	}
	userEmail := keepEmailSpelling(types.StringValue(email), m.UserEmail)
	state := OncallTeamMemberResourceModel{
		ID:        oncallMemberID(teamID, userEmail.ValueString()),
		OrgID:     types.StringValue(org),
		TeamID:    types.StringValue(teamID),
		UserEmail: userEmail,
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// oncallEmailRE is a loose email shape; the server checks the address is a
// user of the organization. A `/` is refused because it would split the ID.
var oncallEmailRE = regexp.MustCompile(`^[^\s/@]+@[^\s/@]+$`)

// oncallMemberID is the resource ID of a membership. The email is lowercased,
// as the server stores it, so a change of its case alone keeps the ID.
func oncallMemberID(teamID, email string) types.String {
	return types.StringValue(teamID + "/" + oncallASCIILower(email))
}

// oncallASCIILower lowercases ASCII letters only, as the server does
// (Rust's to_ascii_lowercase), leaving any other character as written.
func oncallASCIILower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// oncallFindMember finds a member by email, ignoring case as the server does.
func oncallFindMember(roster []OncallTeamMemberAPI, email string) *OncallTeamMemberAPI {
	for i := range roster {
		if oncallASCIILower(roster[i].UserEmail) == oncallASCIILower(email) {
			return &roster[i]
		}
	}
	return nil
}

// oncallMemberEmailReplace replaces the membership when the email changes,
// but not when only its case does: the server stores it lowercased and treats
// both spellings as the same person.
type oncallMemberEmailReplace struct{}

func (oncallMemberEmailReplace) Description(context.Context) string {
	return "Requires replacement when the email changes other than by case."
}

func (m oncallMemberEmailReplace) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (oncallMemberEmailReplace) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	if req.StateValue.IsNull() {
		return
	}
	if req.PlanValue.IsUnknown() || oncallASCIILower(req.StateValue.ValueString()) != oncallASCIILower(req.PlanValue.ValueString()) {
		resp.RequiresReplace = true
	}
}
