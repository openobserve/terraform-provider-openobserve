package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                   = &IncidentIntegrationResource{}
	_ resource.ResourceWithConfigure      = &IncidentIntegrationResource{}
	_ resource.ResourceWithImportState    = &IncidentIntegrationResource{}
	_ resource.ResourceWithValidateConfig = &IncidentIntegrationResource{}
	_ resource.ResourceWithModifyPlan     = &IncidentIntegrationResource{}
)

// incidentIntegrationMaxNameLen is the server's limit, in bytes.
const incidentIntegrationMaxNameLen = 100

var incidentIntegrationSourceTypes = []string{"auto", "grafana", "alertmanager", "generic"}

// NewIncidentIntegrationResource returns a factory for openobserve_incident_integration.
func NewIncidentIntegrationResource() resource.Resource {
	return &IncidentIntegrationResource{}
}

// IncidentIntegrationResource manages an inbound alert source for incidents.
type IncidentIntegrationResource struct {
	client *Client
}

// IncidentIntegrationResourceModel holds the Terraform state of an integration.
type IncidentIntegrationResourceModel struct {
	ID                   types.String `tfsdk:"id"`
	IntegrationID        types.String `tfsdk:"integration_id"`
	OrgID                types.String `tfsdk:"org_id"`
	Name                 types.String `tfsdk:"name"`
	SourceType           types.String `tfsdk:"source_type"`
	Config               types.String `tfsdk:"config"`
	Destinations         types.Set    `tfsdk:"destinations"`
	Enabled              types.Bool   `tfsdk:"enabled"`
	TokenRotationTrigger types.String `tfsdk:"token_rotation_trigger"`
	Token                types.String `tfsdk:"token"`
	URL                  types.String `tfsdk:"url"`
}

func (r *IncidentIntegrationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_incident_integration"
}

func (r *IncidentIntegrationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an OpenObserve incident integration: an inbound alert source that Grafana, " +
			"Alertmanager or any other sender posts alerts to, which then open or join incidents.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later, with incidents enabled " +
			"(`O2_INCIDENTS_ENABLED=true`).** An open-source or older server, or one with incidents " +
			"switched off, is refused with a diagnostic saying so.\n\n" +
			"The server generates the integration's `token` and the `url` senders post to. Both are " +
			"sensitive. Set `token_rotation_trigger` to a new value to issue a new token; the old one stops " +
			"working at once.\n\n" +
			"`name`, `destinations` and `enabled` are changed in place; a change to `source_type` or " +
			"`config` replaces the integration, which issues a new token, because the server cannot change " +
			"them.\n\n" +
			"Every organization has a built-in integration named `default`, which the server creates and " +
			"never deletes. It cannot be managed or imported by this resource.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{integration_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"integration_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned integration ID.",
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
				Description: "Name of the integration, unique in the organization, at most 100 bytes. It " +
					"cannot be `default`, the name of the built-in integration.",
				Validators: []validator.String{
					stringvalidator.LengthAtMost(incidentIntegrationMaxNameLen),
					incidentIntegrationNameValidator{},
				},
			},
			"source_type": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("auto"),
				Description: "What sends to the integration: `auto` (detect it from each payload, the " +
					"default), `grafana`, `alertmanager` or `generic`. Changing it replaces the integration.",
				Validators:    []validator.String{stringvalidator.OneOf(incidentIntegrationSourceTypes...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"config": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("{}"),
				Description: "Free-form settings of the integration, as a JSON object; build it with " +
					"`jsonencode()`. Defaults to `{}`. Changing it replaces the integration. Set notification " +
					"targets with `destinations`, not with a `destinations` key here.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"destinations": schema.SetAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, nil)),
				Description: "Names of `openobserve_alert_destination` resources notified when this source's " +
					"alerts open or join an incident. Empty, the default, uses the organization's default " +
					"incident destinations.",
			},
			"enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether the integration accepts alerts. Defaults to `true`.",
			},
			"token_rotation_trigger": schema.StringAttribute{
				Optional: true,
				Description: "Any value; changing it from one value to another rotates `token`, and the old " +
					"token stops working at once. A timestamp or a counter works well. Setting it where it had " +
					"no value (on create, after an import, or when first added) only records it, and removing " +
					"it does not rotate.",
			},
			"token": schema.StringAttribute{
				Computed:  true,
				Sensitive: true,
				Description: "Token that authenticates senders, generated by the server. Kept from state when " +
					"the server withholds it from a user without permission to rotate it.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"url": schema.StringAttribute{
				Computed:  true,
				Sensitive: true,
				Description: "Path senders post alerts to, relative to the OpenObserve base URL, such as " +
					"`/api/v2/default/incidents/events/o2iat_...`. It carries the token, so it is sensitive.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *IncidentIntegrationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *IncidentIntegrationResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("config"), &config)...)
	if resp.Diagnostics.HasError() || config.IsNull() || config.IsUnknown() {
		return
	}
	validateIncidentIntegrationConfig(config.ValueString(), &resp.Diagnostics)
}

// validateIncidentIntegrationConfig checks that config is a JSON object
// without the legacy destinations key.
func validateIncidentIntegrationConfig(raw string, diags *diag.Diagnostics) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil || obj == nil {
		diags.AddAttributeError(path.Root("config"), "Invalid config",
			"`config` must be a JSON object, such as `jsonencode({})`.")
		return
	}
	// The server reads config.destinations as the destinations of an
	// integration that has none of its own, so the attribute would read back
	// as something other than what was planned.
	if _, ok := obj["destinations"]; ok {
		diags.AddAttributeError(path.Root("config"), "Destinations in config",
			"`config` has a `destinations` key, an older spelling the server still reads. Set the "+
				"`destinations` attribute instead and remove the key from `config`.")
	}
}

// ModifyPlan marks the token unknown when the rotation trigger changes.
func (r *IncidentIntegrationResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var planTrigger, stateTrigger types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("token_rotation_trigger"), &planTrigger)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("token_rotation_trigger"), &stateTrigger)...)
	if resp.Diagnostics.HasError() || !incidentIntegrationRotates(planTrigger, stateTrigger) {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("token"), types.StringUnknown())...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("url"), types.StringUnknown())...)
}

// incidentIntegrationRotates reports whether an update must rotate the token:
// the trigger changed from one value to another.
//
// Setting it where it had no value only records it, so adding it to the
// configuration of an imported or older integration does not cut off the
// senders that hold the current token.
func incidentIntegrationRotates(plan, state types.String) bool {
	if plan.IsNull() || state.IsNull() {
		return false
	}
	return plan.IsUnknown() || !plan.Equal(state)
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *IncidentIntegrationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan IncidentIntegrationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	destinations := stringsFromSet(ctx, plan.Destinations, &resp.Diagnostics)
	config := rawJSONFromString(plan.Config, "config", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if destinations == nil {
		destinations = []string{}
	}

	created, err := r.client.CreateIncidentIntegration(ctx, org, incidentIntegrationCreateAPI{
		Name:         plan.Name.ValueString(),
		SourceType:   plan.SourceType.ValueString(),
		Config:       config,
		Destinations: destinations,
	})
	if err != nil {
		summary, detail := incidentIntegrationErrorDiag("creating", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	id := created.ID
	plan.OrgID = types.StringValue(org)
	plan.IntegrationID = types.StringValue(id)
	plan.ID = types.StringValue(incidentIntegrationResourceID(org, id))
	plan.Token = stringFromPtr(created.Token)
	plan.URL = stringFromPtr(created.URL)

	// A new integration is always enabled.
	if !plan.Enabled.ValueBool() {
		if err := r.client.SetIncidentIntegrationEnabled(ctx, org, id, false); err != nil {
			summary, detail := incidentIntegrationErrorDiag("disabling", err)
			resp.Diagnostics.AddError(summary, detail)
			keepCreatedIncidentIntegration(ctx, &plan, resp)
			return
		}
	}

	r.refresh(ctx, org, id, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		// The integration exists. Record it, so Terraform marks it tainted and
		// replaces it, rather than leaving it on the server untracked.
		keepCreatedIncidentIntegration(ctx, &plan, resp)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// keepCreatedIncidentIntegration writes a created integration to state when a
// later step failed, with the values that are still unknown set to null.
func keepCreatedIncidentIntegration(ctx context.Context, plan *IncidentIntegrationResourceModel, resp *resource.CreateResponse) {
	if plan.Token.IsUnknown() {
		plan.Token = types.StringNull()
	}
	if plan.URL.IsUnknown() {
		plan.URL = types.StringNull()
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *IncidentIntegrationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state IncidentIntegrationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	got, err := r.client.GetIncidentIntegration(ctx, org, state.IntegrationID.ValueString())
	if isIncidentsDisabled(err) {
		// Keep the last known state, so a destroy can still run once
		// incidents are switched back on, rather than failing every refresh.
		resp.Diagnostics.AddWarning("Incidents are disabled on this server",
			"OpenObserve answered 403 \"External alert sources not enabled\", so incident integration "+
				state.IntegrationID.ValueString()+" could not be refreshed and is kept as last read. Set "+
				"O2_INCIDENTS_ENABLED=true on the server to manage it.")
		return
	}
	if err != nil {
		summary, detail := incidentIntegrationErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if got == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	state.ID = types.StringValue(incidentIntegrationResourceID(org, got.ID))
	applyIncidentIntegrationToModel(ctx, got, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *IncidentIntegrationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state IncidentIntegrationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	id := state.IntegrationID.ValueString()
	destinations := stringsFromSet(ctx, plan.Destinations, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if destinations == nil {
		destinations = []string{}
	}

	// A PATCH on a missing integration succeeds without doing anything, so
	// check first rather than report a write that never happened.
	all, err := r.client.ListIncidentIntegrations(ctx, org)
	if err != nil {
		summary, detail := incidentIntegrationErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	var current, taken *IncidentIntegrationAPI
	for i := range all {
		switch {
		case all[i].ID == id:
			current = &all[i]
		case all[i].Name == plan.Name.ValueString():
			taken = &all[i]
		}
	}
	if current == nil {
		resp.Diagnostics.AddError("Incident integration not found",
			fmt.Sprintf("Incident integration %q was deleted from org %q outside Terraform. Run `terraform apply` "+
				"again to create it anew.", id, org))
		return
	}
	// A rename onto a taken name fails the server's unique index, which
	// answers 500 with the raw database error.
	if !plan.Name.Equal(state.Name) && taken != nil {
		resp.Diagnostics.AddAttributeError(path.Root("name"), "Incident integration name already used",
			fmt.Sprintf("The name %q is already used by integration %s in org %q; names are unique per "+
				"organization. Choose another name, or rename or delete that integration first.",
				plan.Name.ValueString(), taken.ID, org))
		return
	}

	if !plan.Name.Equal(state.Name) || !plan.Destinations.Equal(state.Destinations) {
		name := plan.Name.ValueString()
		body := incidentIntegrationUpdateAPI{Name: &name, Destinations: &destinations}
		if err := r.client.UpdateIncidentIntegration(ctx, org, id, body); err != nil {
			summary, detail := incidentIntegrationErrorDiag("updating", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
	}
	if !plan.Enabled.Equal(state.Enabled) {
		if err := r.client.SetIncidentIntegrationEnabled(ctx, org, id, plan.Enabled.ValueBool()); err != nil {
			summary, detail := incidentIntegrationErrorDiag("updating", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
	}
	plan.Token, plan.URL = state.Token, state.URL
	if incidentIntegrationRotates(plan.TokenRotationTrigger, state.TokenRotationTrigger) {
		token, err := r.client.RotateIncidentIntegrationToken(ctx, org, id)
		if err != nil {
			summary, detail := incidentIntegrationErrorDiag("rotating the token of", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
		plan.Token = types.StringValue(token)
		plan.URL = types.StringValue(incidentIntegrationEventsPath(org, token))
	}

	plan.OrgID = types.StringValue(org)
	plan.IntegrationID = types.StringValue(id)
	plan.ID = types.StringValue(incidentIntegrationResourceID(org, id))
	r.refresh(ctx, org, id, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *IncidentIntegrationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state IncidentIntegrationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteIncidentIntegration(ctx, org, state.IntegrationID.ValueString()); err != nil {
		summary, detail := incidentIntegrationErrorDiag("deleting", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *IncidentIntegrationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, found := strings.Cut(req.ID, "/")
	if !found {
		org, id = r.client.DefaultOrgID(), req.ID
	}
	if org == "" || id == "" || strings.Contains(id, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{integration_id}`, or a bare `{integration_id}` for the provider's "+
				"organization. The integration_id is the `id` in GET /api/v2/{org_id}/incidents/integrations.")
		return
	}
	got, err := r.client.GetIncidentIntegration(ctx, org, id)
	if err != nil {
		summary, detail := incidentIntegrationErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if got == nil {
		resp.Diagnostics.AddError("Incident integration not found",
			fmt.Sprintf("Incident integration %q not found in org %q.", id, org))
		return
	}
	if got.Name == incidentIntegrationDefaultName {
		resp.Diagnostics.AddError("Cannot import the default incident integration",
			fmt.Sprintf("Integration %q is the built-in `default` integration of org %q, which the server "+
				"creates and never deletes, so it cannot be managed by this resource.", id, org))
		return
	}
	var cfg map[string]any
	if json.Unmarshal(got.Config, &cfg) == nil {
		if _, legacy := cfg["destinations"]; legacy {
			// The server reads config.destinations as the destinations of an
			// integration without its own, and config cannot be changed, so
			// such an integration can never match a valid configuration.
			resp.Diagnostics.AddError("Cannot import an integration with destinations in its config",
				fmt.Sprintf("Integration %q keeps its destinations in `config.destinations`, an older spelling "+
					"that this resource cannot manage because the server cannot change `config`. Recreate it "+
					"with the destinations in the `destinations` attribute instead.", id))
			return
		}
	}
	state := IncidentIntegrationResourceModel{
		ID:                   types.StringValue(incidentIntegrationResourceID(org, id)),
		IntegrationID:        types.StringValue(id),
		OrgID:                types.StringValue(org),
		Config:               types.StringNull(),
		TokenRotationTrigger: types.StringNull(),
		Token:                types.StringNull(),
		URL:                  types.StringNull(),
	}
	applyIncidentIntegrationToModel(ctx, got, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *IncidentIntegrationResource) refresh(ctx context.Context, org, id string, model *IncidentIntegrationResourceModel, diags *diag.Diagnostics) {
	got, err := r.client.GetIncidentIntegration(ctx, org, id)
	if err != nil {
		summary, detail := incidentIntegrationErrorDiag("reading", err)
		diags.AddError(summary, detail)
		return
	}
	if got == nil {
		diags.AddError("Incident integration not found after write",
			fmt.Sprintf("Incident integration %q was not found in org %q after being written.", id, org))
		return
	}
	applyIncidentIntegrationToModel(ctx, got, model, diags)
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

func incidentIntegrationResourceID(org, id string) string {
	return org + "/" + id
}

// incidentIntegrationEventsPath is the URL path the server derives from a token.
func incidentIntegrationEventsPath(org, token string) string {
	return fmt.Sprintf("/api/v2/%s/incidents/events/%s", org, token)
}

// applyIncidentIntegrationToModel copies a server integration into the model.
// A withheld token and URL keep their state values.
func applyIncidentIntegrationToModel(ctx context.Context, in *IncidentIntegrationAPI, m *IncidentIntegrationResourceModel, diags *diag.Diagnostics) {
	m.IntegrationID = types.StringValue(in.ID)
	m.Name = types.StringValue(in.Name)
	m.SourceType = types.StringValue(in.SourceType)
	m.Enabled = types.BoolValue(in.Enabled)
	config := in.Config
	if len(config) == 0 || string(config) == "null" {
		config = json.RawMessage("{}")
	}
	m.Config = reconcileJSON(m.Config, config, diags)
	m.Destinations = setFromStrings(ctx, in.Destinations, diags)
	if in.Token != nil {
		m.Token = types.StringValue(*in.Token)
	} else if m.Token.IsUnknown() {
		m.Token = types.StringNull()
	}
	if in.URL != nil {
		m.URL = types.StringValue(*in.URL)
	} else if m.URL.IsUnknown() {
		m.URL = types.StringNull()
	}
	if m.TokenRotationTrigger.IsUnknown() {
		m.TokenRotationTrigger = types.StringNull()
	}
}

// incidentIntegrationNameValidator refuses a name that is only whitespace,
// which the server refuses as empty, and the built-in integration's name.
type incidentIntegrationNameValidator struct{}

func (incidentIntegrationNameValidator) Description(context.Context) string {
	return "must not be empty, only whitespace, or `default`"
}

func (v incidentIntegrationNameValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (incidentIntegrationNameValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	switch name := req.ConfigValue.ValueString(); {
	case strings.TrimSpace(name) == "":
		resp.Diagnostics.AddAttributeError(req.Path, "Empty name",
			"The name must not be empty or only whitespace; the server refuses it.")
	case name == incidentIntegrationDefaultName:
		resp.Diagnostics.AddAttributeError(req.Path, "Reserved name",
			"`default` is the name of the built-in integration every organization has, which this resource "+
				"cannot manage. Choose another name.")
	}
}
