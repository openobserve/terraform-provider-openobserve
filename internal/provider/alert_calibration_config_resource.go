package provider

import (
	"context"
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &AlertCalibrationConfigResource{}
	_ resource.ResourceWithConfigure   = &AlertCalibrationConfigResource{}
	_ resource.ResourceWithImportState = &AlertCalibrationConfigResource{}
	_ resource.ResourceWithModifyPlan  = &AlertCalibrationConfigResource{}
)

// NewAlertCalibrationConfigResource returns a factory for openobserve_alert_calibration_config.
func NewAlertCalibrationConfigResource() resource.Resource {
	return &AlertCalibrationConfigResource{}
}

// AlertCalibrationConfigResource manages the one alert calibration config of an org.
type AlertCalibrationConfigResource struct {
	client *Client
}

// AlertCalibrationConfigResourceModel holds the Terraform state of the config.
type AlertCalibrationConfigResourceModel struct {
	ID               types.String `tfsdk:"id"`
	OrgID            types.String `tfsdk:"org_id"`
	Enabled          types.Bool   `tfsdk:"enabled"`
	FrequencyMinutes types.Int64  `tfsdk:"frequency_minutes"`
	WindowMinutes    types.Int64  `tfsdk:"window_minutes"`
	ResetOnDestroy   types.Bool   `tfsdk:"reset_on_destroy"`
}

func (r *AlertCalibrationConfigResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_alert_calibration_config"
}

func (r *AlertCalibrationConfigResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an organization's alert calibration config: whether OpenObserve periodically " +
			"reviews the organization's alerts for noise, silence and delivery failures, how often, and how " +
			"much history each run reads.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later, with alert calibration enabled " +
			"(`O2_ALERT_CALIBRATION_ENABLED`, on by default).** An open-source or older server, or one with " +
			"alert calibration switched off, is refused with a diagnostic saying so.\n\n" +
			"Every organization has exactly one config, which the server creates with its defaults, so " +
			"this resource adopts it: creating the resource overwrites the current values, and an " +
			"attribute left out of the configuration is set to its default.\n\n" +
			"Destroying the resource only removes it from state and leaves the config as it is. Set " +
			"`reset_on_destroy = true` to have destroy restore the server's defaults instead (enabled, " +
			"every 1440 minutes, over 43200 minutes).",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The organization identifier, as there is one config per organization.",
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
			"enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(alertCalibrationDefaultEnabled),
				Description: "Whether alert calibration runs for the organization. Defaults to `true`.",
			},
			"frequency_minutes": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(alertCalibrationDefaultFrequency),
				Description: "How often a run starts, in minutes, from 60 (hourly) to 43200 (30 days). " +
					"Defaults to `1440` (daily).",
				Validators: []validator.Int64{
					int64validator.Between(alertCalibrationMinFrequency, alertCalibrationMaxFrequency),
				},
			},
			"window_minutes": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(alertCalibrationDefaultWindow),
				Description: "How much alert history each run reads, in minutes, from 1 to 129600 (90 days). " +
					"Defaults to `43200` (30 days).",
				Validators: []validator.Int64{
					int64validator.Between(alertCalibrationMinWindow, alertCalibrationMaxWindow),
				},
			},
			"reset_on_destroy": schema.BoolAttribute{
				Optional: true, Computed: true,
				Default: booldefault.StaticBool(false),
				Description: "Whether destroying the resource writes the server's default config. Defaults to " +
					"`false`, which only removes the resource from state and leaves the config as it is. Not " +
					"sent to the server; apply a change to it before destroying for it to take effect.",
			},
		},
	}
}

func (r *AlertCalibrationConfigResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *AlertCalibrationConfigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan AlertCalibrationConfigResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, org, &plan, "creating", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *AlertCalibrationConfigResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state AlertCalibrationConfigResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	got, err := r.client.GetAlertCalibrationConfig(ctx, org)
	if errors.Is(err, errAlertCalibrationDisabled) {
		// Keep the last known state, so a refresh, and the destroy that
		// follows it, do not fail while the feature is off.
		resp.Diagnostics.AddWarning("Alert calibration is disabled on this server",
			"OpenObserve answered 404 \"Alert calibration is disabled\", so the config of org "+org+" could not "+
				"be refreshed and is kept as last read. Set O2_ALERT_CALIBRATION_ENABLED=true on the server to "+
				"manage it.")
		return
	}
	if err != nil {
		summary, detail := alertCalibrationErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	applyAlertCalibrationConfig(org, got, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *AlertCalibrationConfigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state AlertCalibrationConfigResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// A change to reset_on_destroy alone is not sent to the server.
	if plan.OrgID.Equal(state.OrgID) && alertCalibrationBody(&plan) == alertCalibrationBody(&state) {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, org, &plan, "updating", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// ModifyPlan warns, on a destroy with reset_on_destroy, that the config goes
// back to the server's defaults.
func (r *AlertCalibrationConfigResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if !req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var state AlertCalibrationConfigResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.ResetOnDestroy.ValueBool() {
		return
	}
	resp.Diagnostics.AddWarning("Destroying the alert calibration config resets it to the defaults",
		"With reset_on_destroy set, destroying openobserve_alert_calibration_config restores the server's "+
			"defaults for the organization: enabled, every 1440 minutes, over 43200 minutes.")
}

// Delete leaves the config as it is, unless reset_on_destroy asks for the
// server's defaults: the org keeps a config whatever happens, so the defaults
// are what an unmanaged org runs on.
func (r *AlertCalibrationConfigResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state AlertCalibrationConfigResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || !state.ResetOnDestroy.ValueBool() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	_, err := r.client.PutAlertCalibrationConfig(ctx, org, AlertCalibrationConfigAPI{
		Enabled:          alertCalibrationDefaultEnabled,
		FrequencyMinutes: alertCalibrationDefaultFrequency,
		WindowMinutes:    alertCalibrationDefaultWindow,
	})
	if errors.Is(err, errAlertCalibrationDisabled) {
		// Nothing can be reset while the feature is off, and refusing would
		// leave the resource stuck in state.
		resp.Diagnostics.AddWarning("Alert calibration config not reset",
			"Alert calibration is disabled on the server (O2_ALERT_CALIBRATION_ENABLED=false), so its config "+
				"could not be reset to the defaults. It was removed from state and keeps its last values.")
		return
	}
	if err != nil {
		summary, detail := alertCalibrationErrorDiag("resetting", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *AlertCalibrationConfigResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org := req.ID
	if org == "" || strings.Contains(org, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be the organization identifier, such as `default`.")
		return
	}
	got, err := r.client.GetAlertCalibrationConfig(ctx, org)
	if err != nil {
		summary, detail := alertCalibrationErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	state := AlertCalibrationConfigResourceModel{ResetOnDestroy: types.BoolValue(false)}
	applyAlertCalibrationConfig(org, got, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// write sends every attribute, so the stored config is exactly the plan, and
// records what the server answered.
func (r *AlertCalibrationConfigResource) write(ctx context.Context, org string, plan *AlertCalibrationConfigResourceModel, action string, diags *diag.Diagnostics) {
	got, err := r.client.PutAlertCalibrationConfig(ctx, org, alertCalibrationBody(plan))
	if err != nil {
		summary, detail := alertCalibrationErrorDiag(action, err)
		diags.AddError(summary, detail)
		return
	}
	applyAlertCalibrationConfig(org, got, plan)
}

// alertCalibrationBody is the PUT body for m.
func alertCalibrationBody(m *AlertCalibrationConfigResourceModel) AlertCalibrationConfigAPI {
	return AlertCalibrationConfigAPI{
		Enabled:          m.Enabled.ValueBool(),
		FrequencyMinutes: m.FrequencyMinutes.ValueInt64(),
		WindowMinutes:    m.WindowMinutes.ValueInt64(),
	}
}

func applyAlertCalibrationConfig(org string, in *AlertCalibrationConfigAPI, m *AlertCalibrationConfigResourceModel) {
	m.ID = types.StringValue(org)
	m.OrgID = types.StringValue(org)
	m.Enabled = types.BoolValue(in.Enabled)
	m.FrequencyMinutes = types.Int64Value(in.FrequencyMinutes)
	m.WindowMinutes = types.Int64Value(in.WindowMinutes)
}
