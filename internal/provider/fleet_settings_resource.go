package provider

import (
	"context"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                   = &FleetSettingsResource{}
	_ resource.ResourceWithConfigure      = &FleetSettingsResource{}
	_ resource.ResourceWithImportState    = &FleetSettingsResource{}
	_ resource.ResourceWithValidateConfig = &FleetSettingsResource{}
	_ resource.ResourceWithModifyPlan     = &FleetSettingsResource{}
)

var (
	// fleetCollectorVersionRE is MAJOR.MINOR.PATCH as the server accepts it,
	// without the "v" it strips.
	fleetCollectorVersionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	// fleetComponentTypeRE is the collector's component-type grammar.
	fleetComponentTypeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,62}$`)
)

// NewFleetSettingsResource returns a factory for the openobserve_fleet_settings resource.
func NewFleetSettingsResource() resource.Resource {
	return &FleetSettingsResource{}
}

// FleetSettingsResource manages an org's fleet settings, a singleton.
type FleetSettingsResource struct {
	client *Client
}

// FleetSettingsResourceModel is the openobserve_fleet_settings state.
type FleetSettingsResourceModel struct {
	ID                     types.String        `tfsdk:"id"`
	OrgID                  types.String        `tfsdk:"org_id"`
	TargetCollectorVersion types.String        `tfsdk:"target_collector_version"`
	RestrictedComponents   types.Set           `tfsdk:"restricted_components"`
	FleetDefaults          *FleetSettingsModel `tfsdk:"fleet_defaults"`
	ResetOnDestroy         types.Bool          `tfsdk:"reset_on_destroy"`
}

func (r *FleetSettingsResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_fleet_settings"
}

func fleetBuiltinDefaultsObject() types.Object {
	settings := map[string]attr.Value{}
	for _, b := range fleetSettingBounds {
		settings[b.name] = types.Int64Value(b.builtin)
	}
	gate := map[string]attr.Value{}
	for _, b := range fleetGateBounds {
		gate[b.name] = types.Int64Value(b.builtin)
	}
	settings["gate"] = types.ObjectValueMust(fleetGateAttrTypes, gate)
	return types.ObjectValueMust(fleetSettingsAttrTypes, settings)
}

func (r *FleetSettingsResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an organization's fleet management settings: the collector version fleets " +
			"should run, the components configurations may not use, and the defaults every fleet inherits.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later with fleet management enabled, " +
			"which is on by default (`O2_FLEET_ENABLED=false` turns it off).** An open-source or older server is refused with a diagnostic saying so.\n\n" +
			"There is one set of fleet settings per organization, so declare this resource at most once per " +
			"organization. Creating it overwrites the settings the organization has; every argument left " +
			"out is set to the server's default.\n\n" +
			"Destroying the resource only removes it from state and leaves the organization's settings as " +
			"they are. Set `reset_on_destroy = true` to have destroy restore the server's defaults instead, " +
			"which clears the target collector version and the restricted components and resets the fleet " +
			"defaults.",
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
			"target_collector_version": schema.StringAttribute{
				Optional: true,
				Description: "The OpenTelemetry collector version fleets should run, as `MAJOR.MINOR.PATCH` " +
					"such as `0.163.1`; collectors on another version are marked outdated. Omit it for the " +
					"server's built-in target.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(fleetCollectorVersionRE,
						"must be MAJOR.MINOR.PATCH, such as 0.163.1, with no leading `v` and no leading zeros"),
				},
			},
			"restricted_components": schema.SetAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Component types, such as `file` or `exec`, that configurations may not use: " +
					"publishing a configuration with one is refused. Each is letters, digits and `_`, " +
					"starting with a letter, at most 63 characters. The server matches them ignoring case " +
					"and `_`, so `otlp_http` and `otlphttp` are the same type and only one may be listed.",
				Validators: []validator.Set{
					setvalidator.ValueStringsAre(stringvalidator.RegexMatches(fleetComponentTypeRE,
						"must be letters, digits and _, starting with a letter, at most 63 characters")),
				},
			},
			"fleet_defaults": schema.SingleNestedAttribute{
				Optional: true,
				Computed: true,
				Default:  objectdefault.StaticValue(fleetBuiltinDefaultsObject()),
				Description: "The settings every fleet inherits unless its `openobserve_fleet.settings` " +
					"overrides them. A setting left out is the server's built-in default.",
				Attributes: fleetSettingsAttributes(true),
			},
			"reset_on_destroy": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default: booldefault.StaticBool(false),
				Description: "Whether destroying the resource writes the server's default fleet settings. " +
					"Defaults to `false`, which only removes the resource from state and leaves the " +
					"organization's settings as they are. Not sent to the server; apply a change to it before " +
					"destroying for it to take effect.",
			},
		},
	}
}

func (r *FleetSettingsResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

// ValidateConfig refuses restricted components that the server would merge,
// since it keeps only the first of the types it matches as the same.
func (r *FleetSettingsResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var set types.Set
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("restricted_components"), &set)...)
	if resp.Diagnostics.HasError() || set.IsNull() || set.IsUnknown() {
		return
	}
	seen := map[string]string{}
	for _, v := range set.Elements() {
		s, ok := v.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() {
			continue
		}
		key := fleetComponentTypeKey(s.ValueString())
		if prev, dup := seen[key]; dup {
			resp.Diagnostics.AddAttributeError(path.Root("restricted_components"), "Duplicate restricted component",
				"\""+prev+"\" and \""+s.ValueString()+"\" are the same component type to the server, which "+
					"ignores case and `_`. List only one of them.")
			continue
		}
		seen[key] = s.ValueString()
	}
}

// fleetComponentTypeKey is the server's alias-normalized component type.
func fleetComponentTypeKey(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "")
}

func (r *FleetSettingsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan FleetSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.put(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FleetSettingsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state FleetSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	s, err := r.client.GetFleetOrgSettings(ctx, org)
	if err != nil {
		summary, detail := fleetErrorDiag("reading", "fleet settings", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	state.OrgID = types.StringValue(org)
	state.ID = types.StringValue(org)
	applyFleetOrgSettingsToModel(ctx, s, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *FleetSettingsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state FleetSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A change to reset_on_destroy alone is not sent to the server.
	if plan.OrgID.Equal(state.OrgID) &&
		reflect.DeepEqual(fleetOrgSettingsBody(ctx, &plan, &resp.Diagnostics), fleetOrgSettingsBody(ctx, &state, &resp.Diagnostics)) {
		if !resp.Diagnostics.HasError() {
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		}
		return
	}
	r.put(ctx, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// ModifyPlan warns, on a destroy with reset_on_destroy, that the
// organization's fleet settings go back to the server's defaults.
func (r *FleetSettingsResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var state FleetSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.ResetOnDestroy.ValueBool() {
		return
	}
	resp.Diagnostics.AddWarning("Destroying the fleet settings resets them to the defaults",
		"With reset_on_destroy set, destroying openobserve_fleet_settings clears the organization's target "+
			"collector version and restricted components and resets the fleet defaults every fleet inherits.")
}

// Delete leaves the settings as they are, unless reset_on_destroy asks for
// the server's defaults: PUT replaces every field, and an empty body is the
// defaults.
func (r *FleetSettingsResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state FleetSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.ResetOnDestroy.ValueBool() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if _, err := r.client.PutFleetOrgSettings(ctx, org, FleetOrgSettingsAPI{RestrictedComponents: []string{}}); err != nil {
		summary, detail := fleetErrorDiag("resetting", "fleet settings", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *FleetSettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org := req.ID
	if org == "" {
		org = r.client.DefaultOrgID()
	}
	if org == "" || strings.Contains(org, "/") {
		resp.Diagnostics.AddError("Invalid import ID", "Import ID must be the organization identifier `{org_id}`.")
		return
	}
	s, err := r.client.GetFleetOrgSettings(ctx, org)
	if err != nil {
		summary, detail := fleetErrorDiag("importing", "fleet settings", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	state := FleetSettingsResourceModel{
		ID:                   types.StringValue(org),
		OrgID:                types.StringValue(org),
		RestrictedComponents: types.SetNull(types.StringType),
		ResetOnDestroy:       types.BoolValue(false),
	}
	applyFleetOrgSettingsToModel(ctx, s, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// put writes the planned settings and reads back what the server stored.
func (r *FleetSettingsResource) put(ctx context.Context, plan *FleetSettingsResourceModel, diags *diag.Diagnostics) {
	org := requireOrg(r.client, plan.OrgID, diags)
	if diags.HasError() {
		return
	}
	body := fleetOrgSettingsBody(ctx, plan, diags)
	if diags.HasError() {
		return
	}
	stored, err := r.client.PutFleetOrgSettings(ctx, org, body)
	if err != nil {
		summary, detail := fleetErrorDiag("writing", "fleet settings", err)
		diags.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ID = types.StringValue(org)
	applyFleetOrgSettingsToModel(ctx, stored, plan, diags)
}

// fleetOrgSettingsBody is the PUT body for m.
func fleetOrgSettingsBody(ctx context.Context, m *FleetSettingsResourceModel, diags *diag.Diagnostics) FleetOrgSettingsAPI {
	body := FleetOrgSettingsAPI{
		TargetCollectorVersion: optString(m.TargetCollectorVersion),
		RestrictedComponents:   stringsFromSet(ctx, m.RestrictedComponents, diags),
		FleetDefaults:          fleetSettingsToAPI(m.FleetDefaults),
	}
	if body.RestrictedComponents == nil {
		body.RestrictedComponents = []string{}
	}
	// A set has no order; sorting makes equal sets equal bodies.
	sort.Strings(body.RestrictedComponents)
	return body
}

// applyFleetOrgSettingsToModel maps the stored settings onto m. An empty
// restricted list reads back as m had it, null or empty.
func applyFleetOrgSettingsToModel(ctx context.Context, s *FleetOrgSettingsAPI, m *FleetSettingsResourceModel, diags *diag.Diagnostics) {
	m.TargetCollectorVersion = stringFromPtr(s.TargetCollectorVersion)
	if len(s.RestrictedComponents) == 0 && (m.RestrictedComponents.IsNull() || m.RestrictedComponents.IsUnknown()) {
		m.RestrictedComponents = types.SetNull(types.StringType)
	} else {
		m.RestrictedComponents = setFromStrings(ctx, s.RestrictedComponents, diags)
	}
	m.FleetDefaults = fleetSettingsFromAPI(s.FleetDefaults, nil)
	if m.FleetDefaults == nil {
		m.FleetDefaults = &FleetSettingsModel{}
	}
}
