package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &FleetTokenResource{}
	_ resource.ResourceWithConfigure   = &FleetTokenResource{}
	_ resource.ResourceWithImportState = &FleetTokenResource{}
	_ resource.ResourceWithModifyPlan  = &FleetTokenResource{}
)

// The server's limits on an enrollment token (o2_enterprise fleet/service.rs).
const (
	fleetTokenMaxNameLen       = 256
	fleetTokenMaxExpiresInDays = 3650
	fleetTokenDayMillis        = 86_400_000
)

// NewFleetTokenResource returns a factory for the openobserve_fleet_token resource.
func NewFleetTokenResource() resource.Resource {
	return &FleetTokenResource{}
}

// FleetTokenResource manages an enrollment token for fleet collectors.
type FleetTokenResource struct {
	client *Client
}

// FleetTokenResourceModel is the openobserve_fleet_token state.
type FleetTokenResourceModel struct {
	ID            types.String `tfsdk:"id"`
	TokenID       types.String `tfsdk:"token_id"`
	OrgID         types.String `tfsdk:"org_id"`
	Name          types.String `tfsdk:"name"`
	FleetID       types.String `tfsdk:"fleet_id"`
	ExpiresInDays types.Int64  `tfsdk:"expires_in_days"`
	MaxUses       types.Int64  `tfsdk:"max_uses"`
	Token         types.String `tfsdk:"token"`
	Prefix        types.String `tfsdk:"prefix"`
	ExpiresAt     types.String `tfsdk:"expires_at"`
	Uses          types.Int64  `tfsdk:"uses"`
}

func (r *FleetTokenResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_fleet_token"
}

func (r *FleetTokenResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an enrollment token, with which OpenTelemetry collectors enroll into a fleet.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later with fleet management enabled, " +
			"which is on by default (`O2_FLEET_ENABLED=false` turns it off).** An open-source or older server is refused with a diagnostic saying so.\n\n" +
			"The server cannot change or delete a token, only revoke it, so every argument replaces the token " +
			"and destroying it revokes it, which also disconnects the collectors that enrolled with it.\n\n" +
			"A revoked token stays on the server, and keeps its name taken, until its fleet is deleted, " +
			"which for the built-in `default` fleet is never. A " +
			"replacement therefore needs a new `name`, which the plan checks. A token revoked outside " +
			"Terraform is removed from state, and creating it again also needs a new `name`, as does " +
			"`terraform apply -replace` or a tainted token, which the plan cannot check.\n\n" +
			"The secret is in `token`, which is stored in state.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{token_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"token_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned token ID.",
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
				Description: "Token name, 1 to 256 characters with no leading or trailing whitespace, unique in " +
					"the organization among all tokens, revoked ones included. Changing it replaces the token.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					trimmedStringValidator{},
					stringvalidator.UTF8LengthAtMost(fleetTokenMaxNameLen),
				},
			},
			"fleet_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(fleetDefaultID),
				Description: "ID of the fleet collectors enrolling with this token join: an " +
					"`openobserve_fleet`'s `fleet_id`. Defaults to the built-in `default` fleet. Changing it " +
					"replaces the token.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"expires_in_days": schema.Int64Attribute{
				Optional: true,
				Description: "Days, 1 to 3650, after which the token stops enrolling collectors, counted " +
					"from its creation. Omit it for a token that never expires. Changing it replaces the token.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
				Validators:    []validator.Int64{int64validator.Between(1, fleetTokenMaxExpiresInDays)},
			},
			"max_uses": schema.Int64Attribute{
				Optional: true,
				Description: "How many collectors may enroll with the token, at least 1. Omit it for no " +
					"limit. Changing it replaces the token.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
				Validators:    []validator.Int64{int64validator.AtLeast(1)},
			},
			"token": schema.StringAttribute{
				Computed:  true,
				Sensitive: true,
				Description: "The secret collectors enroll with, starting with `o2ft_`. Null after an import " +
					"by a user who may not change the token's fleet.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"prefix": schema.StringAttribute{
				Computed:      true,
				Description:   "The token's first characters, which the UI shows while the secret stays masked.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"expires_at": schema.StringAttribute{
				Computed:      true,
				Description:   "When the token expires, as an RFC 3339 timestamp in UTC. Null when it never expires.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"uses": schema.Int64Attribute{
				Computed:      true,
				Description:   "How many collectors have enrolled with the token, as of the last refresh.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

// ModifyPlan refuses a replacement that keeps the name. The replacement
// revokes the old token first, and a revoked token keeps its name taken, so
// creating the new one would fail after its collectors were already cut off.
// When the fleet is not known yet it only warns: deleting the old fleet in
// the same apply deletes its revoked tokens, which frees the name.
func (r *FleetTokenResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state FleetTokenResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.Name.Equal(state.Name) || !plan.OrgID.Equal(state.OrgID) {
		return
	}
	if plan.FleetID.IsUnknown() {
		// Only deleting the old fleet frees the name. The default fleet is
		// never deleted; whether another one is, is not known here.
		msg := fmt.Sprintf("Enrollment token %q is replaced because its new fleet is not known yet. The old "+
			"token is revoked first and keeps its name, so creating the new one fails unless its fleet %q "+
			"is deleted in this apply. Change `name` as well, for example by adding a version suffix.",
			state.Name.ValueString(), state.FleetID.ValueString())
		if state.FleetID.ValueString() == fleetDefaultID {
			resp.Diagnostics.AddAttributeError(path.Root("name"), "Replacing an enrollment token needs a new name", msg)
		} else {
			resp.Diagnostics.AddAttributeWarning(path.Root("name"), "Enrollment token may need a new name", msg)
		}
		return
	}
	var changed string
	switch {
	case !plan.FleetID.Equal(state.FleetID):
		changed = "fleet_id"
	case !plan.MaxUses.Equal(state.MaxUses):
		changed = "max_uses"
	case !plan.ExpiresInDays.Equal(state.ExpiresInDays):
		changed = "expires_in_days"
	default:
		return
	}
	resp.Diagnostics.AddAttributeError(path.Root("name"), "Replacing an enrollment token needs a new name",
		fmt.Sprintf("Changing `%s` replaces enrollment token %q: the old one is revoked and a new one is "+
			"created. A revoked token keeps its name until its fleet is deleted, so the new token cannot "+
			"reuse the name %q. Change `name` as well, for example by adding a version suffix.",
			changed, state.Name.ValueString(), state.Name.ValueString()))
}

func (r *FleetTokenResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

func (r *FleetTokenResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan FleetTokenResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	body := fleetTokenCreateAPI{
		Name:          plan.Name.ValueString(),
		ExpiresInDays: optInt64(plan.ExpiresInDays),
		MaxUses:       optInt64(plan.MaxUses),
		Fleet:         plan.FleetID.ValueString(),
	}
	created, err := r.client.CreateFleetToken(ctx, org, body)
	if err != nil {
		summary, detail := fleetErrorDiag("creating", "fleet enrollment token", err)
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			switch {
			case apiErr.StatusCode == http.StatusConflict:
				summary = "Enrollment token name already taken"
				detail = fmt.Sprintf("Organization %q already has an enrollment token named %q. A revoked "+
					"token keeps its name until its fleet is deleted, so a token replaced by Terraform needs "+
					"a new name.\n\n%s", org, body.Name, err.Error())
			case apiErr.StatusCode == http.StatusNotFound:
				summary = "Fleet not found"
				detail = fmt.Sprintf("Fleet %q does not exist in org %q. Set `fleet_id` to an "+
					"`openobserve_fleet`'s `fleet_id`.\n\n%s", body.Fleet, org, err.Error())
			}
		}
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.Token = stringFromPtr(created.Token)
	applyFleetTokenToModel(created, org, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FleetTokenResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state FleetTokenResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	t, err := r.client.GetFleetToken(ctx, org, state.TokenID.ValueString())
	if err != nil {
		summary, detail := fleetErrorDiag("reading", "fleet enrollment token", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if t == nil || t.Revoked {
		// A revoked token can never enroll a collector again, so it is as
		// good as gone.
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	// The secret comes back only to a caller who may change the fleet; the
	// one from the create stays.
	if state.Token.IsNull() && t.Token != nil {
		state.Token = types.StringValue(*t.Token)
	}
	applyFleetTokenToModel(t, org, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never planned: every argument replaces the token.
func (r *FleetTokenResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan FleetTokenResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FleetTokenResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state FleetTokenResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.RevokeFleetToken(ctx, org, state.TokenID.ValueString()); err != nil {
		summary, detail := fleetErrorDiag("revoking", "fleet enrollment token", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *FleetTokenResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, ok := fleetImportID(r.client, req.ID, "token_id", &resp.Diagnostics)
	if !ok {
		return
	}
	t, err := r.client.GetFleetToken(ctx, org, id)
	if err != nil {
		summary, detail := fleetErrorDiag("importing", "fleet enrollment token", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if t == nil {
		resp.Diagnostics.AddError("Enrollment token not found",
			fmt.Sprintf("Enrollment token %q not found in org %q.", id, org))
		return
	}
	if t.Revoked {
		resp.Diagnostics.AddError("Enrollment token is revoked",
			fmt.Sprintf("Enrollment token %q in org %q is revoked and cannot be managed.", id, org))
		return
	}
	state := FleetTokenResourceModel{
		OrgID: types.StringValue(org),
		Token: stringFromPtr(t.Token),
	}
	applyFleetTokenToModel(t, org, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func applyFleetTokenToModel(t *FleetTokenAPI, org string, m *FleetTokenResourceModel) {
	m.ID = types.StringValue(org + "/" + t.ID)
	m.TokenID = types.StringValue(t.ID)
	m.Name = types.StringValue(t.Name)
	m.FleetID = types.StringValue(t.Fleet.ID)
	m.MaxUses = int64FromPtr(t.MaxUses)
	m.Prefix = types.StringValue(t.Prefix)
	m.Uses = types.Int64Value(t.Uses)
	m.ExpiresAt, m.ExpiresInDays = types.StringNull(), types.Int64Null()
	if t.ExpiresAt != nil {
		m.ExpiresAt = types.StringValue(time.UnixMilli(*t.ExpiresAt).UTC().Format(time.RFC3339))
		// The server stores created_at + days, both in milliseconds, so the
		// days the token was created with come back exactly.
		m.ExpiresInDays = types.Int64Value((*t.ExpiresAt - t.CreatedAt) / fleetTokenDayMillis)
	}
	if m.Token.IsUnknown() {
		m.Token = types.StringNull()
	}
}
