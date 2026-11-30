package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &FleetResource{}
	_ resource.ResourceWithConfigure   = &FleetResource{}
	_ resource.ResourceWithImportState = &FleetResource{}
)

const (
	// fleetDefaultID is the id, and the name, of the fleet every org has.
	fleetDefaultID = "default"
	// fleetMaxNameLen is the width of the folders.name column a fleet's
	// name is stored in.
	fleetMaxNameLen = 256
)

// fleetSettingBound is one setting with the bounds the server enforces
// (FleetSettings::validate in src/config/src/meta/fleet.rs) and its built-in
// default.
type fleetSettingBound struct {
	name        string
	min, max    int64
	builtin     int64
	description string
}

var fleetSettingBounds = []fleetSettingBound{
	{"heartbeat_interval_secs", 5, 3600, 30, "How often collectors send a heartbeat, in seconds"},
	{"offline_heartbeats", 1, 100, 3, "How many missed heartbeats make a collector offline"},
	{"retention_days", 0, 3650, 30, "Days after which offline collectors are removed; `0` keeps them forever"},
	{"offline_ratio_percent", 1, 100, 20,
		"Share of a rollout phase's collectors, in percent, that may be offline before the rollout halts"},
	{"phase_timeout_secs", 60, 86400, 1800, "How long a rollout phase may take to converge, in seconds"},
}

var fleetGateBounds = []fleetSettingBound{
	{"observe_secs", 0, 86400, 600, "How long to wait after a phase before measuring, in seconds"},
	{"window_secs", 30, 86400, 300, "How long to measure for, in seconds"},
	{"pass_percent", 1, 100, 95,
		"Share of the expected heartbeats, in percent, the phase's collectors must send during the window to pass"},
}

var (
	fleetGateAttrTypes = map[string]attr.Type{
		"observe_secs": types.Int64Type,
		"window_secs":  types.Int64Type,
		"pass_percent": types.Int64Type,
	}
	fleetSettingsAttrTypes = map[string]attr.Type{
		"heartbeat_interval_secs": types.Int64Type,
		"offline_heartbeats":      types.Int64Type,
		"retention_days":          types.Int64Type,
		"offline_ratio_percent":   types.Int64Type,
		"phase_timeout_secs":      types.Int64Type,
		"gate":                    types.ObjectType{AttrTypes: fleetGateAttrTypes},
	}
)

// FleetGateModel is the verification gate of a rollout phase.
type FleetGateModel struct {
	ObserveSecs types.Int64 `tfsdk:"observe_secs"`
	WindowSecs  types.Int64 `tfsdk:"window_secs"`
	PassPercent types.Int64 `tfsdk:"pass_percent"`
}

// FleetSettingsModel is a fleet's overrides, or the org's fleet defaults.
type FleetSettingsModel struct {
	HeartbeatIntervalSecs types.Int64     `tfsdk:"heartbeat_interval_secs"`
	OfflineHeartbeats     types.Int64     `tfsdk:"offline_heartbeats"`
	RetentionDays         types.Int64     `tfsdk:"retention_days"`
	OfflineRatioPercent   types.Int64     `tfsdk:"offline_ratio_percent"`
	PhaseTimeoutSecs      types.Int64     `tfsdk:"phase_timeout_secs"`
	Gate                  *FleetGateModel `tfsdk:"gate"`
}

// fleetSettingsAttributes builds the settings attributes. With defaults, an
// omitted setting is the server's built-in default (the org's fleet
// defaults); without, an omitted setting is null and inherits the org default
// (a fleet's overrides).
func fleetSettingsAttributes(withDefaults bool) map[string]schema.Attribute {
	attrs := map[string]schema.Attribute{}
	for _, b := range fleetSettingBounds {
		attrs[b.name] = fleetInt64Attribute(b, withDefaults, false)
	}
	gateAttrs := map[string]schema.Attribute{}
	for _, b := range fleetGateBounds {
		gateAttrs[b.name] = fleetInt64Attribute(b, false, true)
	}
	gate := schema.SingleNestedAttribute{
		Optional:   true,
		Attributes: gateAttrs,
	}
	if withDefaults {
		gate.Computed = true
		gate.Default = objectdefault.StaticValue(types.ObjectValueMust(fleetGateAttrTypes, map[string]attr.Value{
			"observe_secs": types.Int64Value(fleetGateBounds[0].builtin),
			"window_secs":  types.Int64Value(fleetGateBounds[1].builtin),
			"pass_percent": types.Int64Value(fleetGateBounds[2].builtin),
		}))
		gate.Description = "The health gate a rollout with `verify` runs after each phase: wait `observe_secs`, " +
			"then measure over `window_secs`. Defaults to 600, 300 and 95."
	} else {
		gate.Description = "The health gate a rollout with `verify` runs after each phase: wait `observe_secs`, " +
			"then measure over `window_secs`. Omit it to inherit the organization default."
	}
	attrs["gate"] = gate
	return attrs
}

func fleetInt64Attribute(b fleetSettingBound, withDefault, required bool) schema.Int64Attribute {
	a := schema.Int64Attribute{
		Validators: []validator.Int64{int64validator.Between(b.min, b.max)},
	}
	desc := fmt.Sprintf("%s, %d to %d.", b.description, b.min, b.max)
	switch {
	case required:
		a.Required = true
	case withDefault:
		a.Optional = true
		a.Computed = true
		a.Default = int64default.StaticInt64(b.builtin)
		desc += fmt.Sprintf(" Defaults to %d.", b.builtin)
	default:
		a.Optional = true
		desc += " Omit it to inherit the organization default."
	}
	a.Description = desc
	return a
}

// fleetSettingsToAPI converts settings to the API form; nil sends every field
// null.
func fleetSettingsToAPI(m *FleetSettingsModel) FleetSettingsAPI {
	if m == nil {
		return FleetSettingsAPI{}
	}
	out := FleetSettingsAPI{
		HeartbeatIntervalSecs: optInt64(m.HeartbeatIntervalSecs),
		OfflineHeartbeats:     optInt64(m.OfflineHeartbeats),
		RetentionDays:         optInt64(m.RetentionDays),
		OfflineRatioPercent:   optInt64(m.OfflineRatioPercent),
		PhaseTimeoutSecs:      optInt64(m.PhaseTimeoutSecs),
	}
	if m.Gate != nil {
		out.Gate = &FleetGateAPI{
			ObserveSecs: m.Gate.ObserveSecs.ValueInt64(),
			WindowSecs:  m.Gate.WindowSecs.ValueInt64(),
			PassPercent: m.Gate.PassPercent.ValueInt64(),
		}
	}
	return out
}

// fleetSettingsFromAPI converts settings from the API form. Overrides with
// every field null are the same as none; they read back as prior had them,
// null or an empty block, so neither shows a diff.
func fleetSettingsFromAPI(s FleetSettingsAPI, prior *FleetSettingsModel) *FleetSettingsModel {
	if reflect.DeepEqual(s, FleetSettingsAPI{}) {
		if prior != nil && reflect.DeepEqual(fleetSettingsToAPI(prior), FleetSettingsAPI{}) {
			return &FleetSettingsModel{}
		}
		return nil
	}
	out := &FleetSettingsModel{
		HeartbeatIntervalSecs: int64FromPtr(s.HeartbeatIntervalSecs),
		OfflineHeartbeats:     int64FromPtr(s.OfflineHeartbeats),
		RetentionDays:         int64FromPtr(s.RetentionDays),
		OfflineRatioPercent:   int64FromPtr(s.OfflineRatioPercent),
		PhaseTimeoutSecs:      int64FromPtr(s.PhaseTimeoutSecs),
	}
	if s.Gate != nil {
		out.Gate = &FleetGateModel{
			ObserveSecs: types.Int64Value(s.Gate.ObserveSecs),
			WindowSecs:  types.Int64Value(s.Gate.WindowSecs),
			PassPercent: types.Int64Value(s.Gate.PassPercent),
		}
	}
	return out
}

// NewFleetResource returns a factory for the openobserve_fleet resource.
func NewFleetResource() resource.Resource {
	return &FleetResource{}
}

// FleetResource manages a fleet of OpenTelemetry collectors.
type FleetResource struct {
	client *Client
}

// FleetResourceModel is the openobserve_fleet state.
type FleetResourceModel struct {
	ID       types.String        `tfsdk:"id"`
	FleetID  types.String        `tfsdk:"fleet_id"`
	OrgID    types.String        `tfsdk:"org_id"`
	Name     types.String        `tfsdk:"name"`
	Settings *FleetSettingsModel `tfsdk:"settings"`
}

func (r *FleetResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_fleet"
}

func (r *FleetResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a fleet: a group of OpenTelemetry collectors that OpenObserve manages over OpAMP, " +
			"with its own settings overrides. Collectors join a fleet by enrolling with an " +
			"`openobserve_fleet_token` created for it.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later with fleet management enabled, " +
			"which is on by default (`O2_FLEET_ENABLED=false` turns it off).** An open-source or older server is refused with a diagnostic saying so.\n\n" +
			"Every organization has a built-in fleet with the id `default`, which cannot be renamed or " +
			"deleted, so it cannot be managed by this resource.\n\n" +
			"Which configuration version a fleet runs (its desired version) is changed by starting a rollout " +
			"in the UI or the API, and is not managed by this resource.\n\n" +
			"The server refuses to delete a fleet that still holds collectors or has enrollment tokens that " +
			"are not revoked; destroying the `openobserve_fleet_token` resources first revokes them. " +
			"Deleting a fleet also deletes its revoked tokens and its rollout history.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{fleet_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"fleet_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned fleet ID, which an `openobserve_fleet_token` names in `fleet_id`.",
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
				Description: "Fleet name, at most 256 characters with no leading or trailing whitespace, unique " +
					"in the organization. `default` is taken by the built-in fleet.",
				Validators: []validator.String{
					trimmedStringValidator{},
					stringvalidator.UTF8LengthAtMost(fleetMaxNameLen),
					stringvalidator.NoneOf(fleetDefaultID),
				},
			},
			"settings": schema.SingleNestedAttribute{
				Optional: true,
				Description: "The fleet's overrides of the organization's fleet defaults " +
					"(`openobserve_fleet_settings.fleet_defaults`). A setting left out inherits the organization " +
					"default; omit the block to inherit every one.",
				Attributes: fleetSettingsAttributes(false),
			},
		},
	}
}

func (r *FleetResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

func (r *FleetResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan FleetResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.client.CreateFleet(ctx, org, plan.Name.ValueString())
	if err != nil {
		summary, detail := fleetErrorDiag("creating", "fleet", err)
		if isFleetNameConflict(err) {
			summary = "Fleet name already exists"
			detail = fmt.Sprintf("Organization %q already has a fleet named %q. Choose another name, or import "+
				"the existing fleet.\n\n%s", org, plan.Name.ValueString(), err.Error())
		}
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.FleetID = types.StringValue(created.ID)
	plan.ID = types.StringValue(org + "/" + created.ID)

	if s := fleetSettingsToAPI(plan.Settings); !reflect.DeepEqual(s, FleetSettingsAPI{}) {
		if err := r.client.PutFleetSettings(ctx, org, created.ID, s); err != nil {
			summary, detail := fleetErrorDiag("setting the overrides of", "fleet", err)
			resp.Diagnostics.AddError(summary, detail)
			// The fleet exists. Record it, so Terraform marks it tainted and
			// replaces it, rather than leaving it on the server untracked.
			// The overrides were not applied, so state has none.
			plan.Settings = nil
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			return
		}
	}
	r.refresh(ctx, org, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FleetResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state FleetResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	f, err := r.client.GetFleet(ctx, org, state.FleetID.ValueString())
	if err != nil {
		summary, detail := fleetErrorDiag("reading", "fleet", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if f == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	applyFleetToModel(f, org, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *FleetResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state FleetResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.FleetID.ValueString()
	if plan.Name.ValueString() != state.Name.ValueString() {
		if err := r.client.RenameFleet(ctx, org, id, plan.Name.ValueString()); err != nil {
			summary, detail := fleetErrorDiag("renaming", "fleet", err)
			if isFleetNameConflict(err) {
				summary = "Fleet name already exists"
				detail = fmt.Sprintf("Organization %q already has a fleet named %q. Choose another name.\n\n%s",
					org, plan.Name.ValueString(), err.Error())
			}
			resp.Diagnostics.AddError(summary, detail)
			return
		}
	}
	want := fleetSettingsToAPI(plan.Settings)
	if !reflect.DeepEqual(want, fleetSettingsToAPI(state.Settings)) {
		// PUT replaces every override, so a setting removed from the
		// configuration is cleared and inherits the org default again.
		if err := r.client.PutFleetSettings(ctx, org, id, want); err != nil {
			summary, detail := fleetErrorDiag("setting the overrides of", "fleet", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
	}
	plan.OrgID = types.StringValue(org)
	plan.FleetID = types.StringValue(id)
	plan.ID = types.StringValue(org + "/" + id)
	r.refresh(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FleetResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state FleetResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteFleet(ctx, org, state.FleetID.ValueString()); err != nil {
		summary, detail := fleetErrorDiag("deleting", "fleet", err)
		var apiErr *apiError
		// A 409 also answers a delete that raced a rollout ("is changing;
		// retry"), which the server's message explains on its own.
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict &&
			!strings.Contains(apiErr.Body, "is changing") {
			summary = "Fleet is still in use"
			detail = fmt.Sprintf("OpenObserve refused to delete fleet %q: %s\n\nA fleet can be deleted only "+
				"once it holds no collectors and every enrollment token placing collectors in it is revoked. "+
				"Destroy or revoke its `openobserve_fleet_token` resources, and remove or move its "+
				"collectors in the Fleet UI, then try again.", state.Name.ValueString(), fleetMessage(apiErr))
		}
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *FleetResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, ok := fleetImportID(r.client, req.ID, "fleet_id", &resp.Diagnostics)
	if !ok {
		return
	}
	if id == fleetDefaultID {
		resp.Diagnostics.AddError("The default fleet cannot be imported",
			"The built-in `default` fleet cannot be renamed or deleted, so it is not managed by "+
				"`openobserve_fleet`.")
		return
	}
	f, err := r.client.GetFleet(ctx, org, id)
	if err != nil {
		summary, detail := fleetErrorDiag("importing", "fleet", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if f == nil {
		resp.Diagnostics.AddError("Fleet not found", fmt.Sprintf("Fleet %q not found in org %q.", id, org))
		return
	}
	state := FleetResourceModel{OrgID: types.StringValue(org)}
	applyFleetToModel(f, org, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *FleetResource) refresh(ctx context.Context, org string, model *FleetResourceModel, diags *diag.Diagnostics) {
	f, err := r.client.GetFleet(ctx, org, model.FleetID.ValueString())
	if err != nil {
		summary, detail := fleetErrorDiag("reading", "fleet", err)
		diags.AddError(summary, detail)
		return
	}
	if f == nil {
		diags.AddError("Fleet not found after write",
			fmt.Sprintf("Fleet %q was not found in org %q after being written.", model.FleetID.ValueString(), org))
		return
	}
	applyFleetToModel(f, org, model)
}

func applyFleetToModel(f *FleetAPI, org string, m *FleetResourceModel) {
	m.ID = types.StringValue(org + "/" + f.ID)
	m.FleetID = types.StringValue(f.ID)
	m.Name = types.StringValue(f.Name)
	m.Settings = fleetSettingsFromAPI(f.Settings, m.Settings)
}

// fleetImportID splits an import ID of `{org_id}/{id}`, or a bare `{id}` in
// the provider's organization.
func fleetImportID(client *Client, importID, idName string, diags *diag.Diagnostics) (string, string, bool) {
	org, id, found := strings.Cut(importID, "/")
	if !found {
		org, id = client.DefaultOrgID(), importID
	}
	if org == "" || id == "" || strings.Contains(id, "/") {
		diags.AddError("Invalid import ID",
			fmt.Sprintf("Import ID must be `{org_id}/{%s}`, or a bare `{%s}` for the provider's organization.",
				idName, idName))
		return "", "", false
	}
	return org, id, true
}

// isFleetNameConflict reports the 409 of a fleet name already taken.
func isFleetNameConflict(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict &&
		strings.Contains(apiErr.Body, "already exists")
}
