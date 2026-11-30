package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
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
	_ resource.Resource                = &FleetConfigResource{}
	_ resource.ResourceWithConfigure   = &FleetConfigResource{}
	_ resource.ResourceWithImportState = &FleetConfigResource{}
	_ resource.ResourceWithModifyPlan  = &FleetConfigResource{}
)

// The server's limits on a configuration (o2_enterprise fleet/configs.rs).
const fleetConfigMaxTextLen = 1024

// fleetConfigIDRE is the configuration id grammar: 1 to 63 of a-z 0-9 and -,
// starting with a letter or digit.
var fleetConfigIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// NewFleetConfigResource returns a factory for the openobserve_fleet_config resource.
func NewFleetConfigResource() resource.Resource {
	return &FleetConfigResource{}
}

// FleetConfigResource manages a collector configuration and publishes its
// versions.
type FleetConfigResource struct {
	client *Client
}

// FleetConfigResourceModel is the openobserve_fleet_config state.
type FleetConfigResourceModel struct {
	ID            types.String `tfsdk:"id"`
	OrgID         types.String `tfsdk:"org_id"`
	ConfigID      types.String `tfsdk:"config_id"`
	Description   types.String `tfsdk:"description"`
	YAML          types.String `tfsdk:"yaml"`
	Message       types.String `tfsdk:"message"`
	LatestVersion types.Int64  `tfsdk:"latest_version"`
}

func (r *FleetConfigResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_fleet_config"
}

func (r *FleetConfigResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an OpenTelemetry collector configuration for fleet management, and publishes " +
			"its versions.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later with fleet management enabled, " +
			"which is on by default (`O2_FLEET_ENABLED=false` turns it off).** An open-source or older server is refused with a diagnostic saying so.\n\n" +
			"Published versions are immutable. Creating the resource publishes `yaml` as version 1, and every " +
			"change to `yaml` publishes it as the next version; `latest_version` is its number. Publishing does " +
			"not deploy anything: a fleet runs a version only once a rollout to it is started in the Fleet UI " +
			"or the API. The plan validates `yaml` with the server, which refuses a configuration without " +
			"pipelines, with undefined components, with URL providers, or with a component the organization " +
			"restricts (`openobserve_fleet_settings.restricted_components`); it checks against the " +
			"restrictions in force at plan time, not ones the same apply changes.\n\n" +
			"A version published outside Terraform shows as a change to `yaml`, which the next apply publishes " +
			"again as a new version. The server's draft, which the UI's editor saves, is not managed. The " +
			"server masks credentials in the YAML for a user without write access to `fleet_configs`, so " +
			"the provider's user needs it, or plans show a change to `yaml`.\n\n" +
			"The server refuses to delete a configuration that a fleet runs or is rolling out, or that a " +
			"collector is assigned.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{config_id}`.",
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
			"config_id": schema.StringAttribute{
				Required: true,
				Description: "Configuration ID, which is also its name: 1 to 63 lowercase letters, digits and " +
					"`-`, starting with a letter or digit. `new` and `validate` are reserved. Changing it " +
					"replaces the configuration.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators: []validator.String{
					stringvalidator.RegexMatches(fleetConfigIDRE,
						"must be 1 to 63 lowercase letters, digits and -, starting with a letter or digit"),
					stringvalidator.NoneOf("new", "validate"),
				},
			},
			"description": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(""),
				Description: "Description, at most 1024 characters. The server has no way to change it, so " +
					"changing it replaces the configuration, which fails while a fleet uses it.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.UTF8LengthAtMost(fleetConfigMaxTextLen)},
			},
			"yaml": schema.StringAttribute{
				Required: true,
				Description: "The OpenTelemetry collector configuration, as YAML. It is stored exactly as " +
					"written; a change publishes it as a new version.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"message": schema.StringAttribute{
				Optional: true,
				Description: "Message recorded on the version that an apply publishes, at most 1024 " +
					"characters. Changing only the message publishes nothing; it is recorded with the next " +
					"change to `yaml`. An import reads the latest version's message.",
				Validators: []validator.String{stringvalidator.UTF8LengthAtMost(fleetConfigMaxTextLen)},
			},
			"latest_version": schema.Int64Attribute{
				Computed:      true,
				Description:   "Number of the latest published version, which holds `yaml`.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *FleetConfigResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

// ModifyPlan marks latest_version unknown when the apply publishes a version,
// and validates the YAML that would be published with the server.
func (r *FleetConfigResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan FleetConfigResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	publishes := true
	if !req.State.Raw.IsNull() {
		var state FleetConfigResourceModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		publishes = fleetConfigPublishes(&plan, &state)
		if publishes {
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("latest_version"), types.Int64Unknown())...)
		}
	}
	if !publishes || r.client == nil || plan.YAML.IsUnknown() || plan.YAML.IsNull() {
		return
	}
	// On create org_id plans unknown even when it is not configured; only a
	// configured value that is not known yet leaves the org undecided.
	var configOrg types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("org_id"), &configOrg)...)
	if resp.Diagnostics.HasError() || configOrg.IsUnknown() {
		return
	}
	org := resolveOrg(r.client, configOrg)
	if !plan.OrgID.IsUnknown() && !plan.OrgID.IsNull() {
		// An existing configuration stays in the org in state.
		org = plan.OrgID.ValueString()
	}
	if org == "" {
		return
	}
	issues, err := r.client.ValidateFleetConfig(ctx, org, plan.YAML.ValueString())
	if err != nil {
		// The apply reports what is wrong; a plan does not fail on a server
		// that cannot validate yet, such as one created in the same apply.
		return
	}
	if errs := formatFleetConfigIssues(issues, "error"); len(errs) > 0 {
		resp.Diagnostics.AddAttributeError(path.Root("yaml"), "Invalid collector configuration",
			fmt.Sprintf("OpenObserve refuses to publish this configuration:\n%s", strings.Join(errs, "\n")))
	}
	warns := formatFleetConfigIssues(issues, "warning")
	key := fleetConfigWarningKey{client: r.client, org: org, yaml: plan.YAML.ValueString()}
	if len(warns) == 0 {
		fleetConfigPlanWarnings.Delete(key)
		return
	}
	fleetConfigPlanWarnings.Store(key, strings.Join(warns, "\n"))
	resp.Diagnostics.AddAttributeWarning(path.Root("yaml"), "Collector configuration warnings",
		fmt.Sprintf("OpenObserve publishes this configuration, with warnings:\n%s", strings.Join(warns, "\n")))
}

// fleetConfigPlanWarnings holds, by client, org and YAML, the validation
// warnings ModifyPlan last reported. Terraform plans again during the apply,
// in the same provider process, so the publish that follows can leave out
// warnings that apply already showed: the server validates a publish exactly
// as it validates a plan.
var fleetConfigPlanWarnings sync.Map

type fleetConfigWarningKey struct {
	client    *Client
	org, yaml string
}

// fleetConfigPublishes reports whether applying plan over state publishes a
// version: when the YAML changed, or the configuration has none yet.
func fleetConfigPublishes(plan, state *FleetConfigResourceModel) bool {
	return !plan.YAML.Equal(state.YAML) || state.LatestVersion.IsNull() || state.LatestVersion.ValueInt64() < 1
}

func (r *FleetConfigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan FleetConfigResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := plan.ConfigID.ValueString()
	if err := r.client.CreateFleetConfig(ctx, org, id, plan.Description.ValueString(), plan.YAML.ValueString()); err != nil {
		summary, detail := fleetErrorDiag("creating", "fleet configuration", err)
		var apiErr *apiError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			summary = "Fleet configuration already exists"
			detail = fmt.Sprintf("Organization %q already has a fleet configuration %q. Choose another "+
				"`config_id`, or import the existing one with `terraform import`. A replacement under "+
				"`create_before_destroy` also collides with the configuration it replaces, since the id is "+
				"user-chosen; remove that lifecycle setting.\n\n%s", org, id, err.Error())
		}
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	version, warnings, err := r.client.PublishFleetConfigVersion(ctx, org, id, plan.YAML.ValueString(), plan.Message.ValueString())
	if err != nil {
		summary, detail := fleetPublishErrorDiag(id, err)
		// Nothing references a configuration without versions, so it is
		// deleted again rather than left behind untracked.
		if derr := r.client.DeleteFleetConfig(ctx, org, id); derr != nil {
			detail += fmt.Sprintf("\n\nThe configuration was created but could not be deleted again: %s. "+
				"Delete it in the Fleet UI before applying again.", derr.Error())
		}
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	r.addPublishWarnings(org, plan.YAML.ValueString(), warnings, &resp.Diagnostics)
	plan.OrgID = types.StringValue(org)
	plan.ID = types.StringValue(org + "/" + id)
	plan.LatestVersion = types.Int64Value(version)
	r.refresh(ctx, org, &plan, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FleetConfigResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state FleetConfigResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	found := r.read(ctx, org, state.ConfigID.ValueString(), &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if found == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *FleetConfigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state FleetConfigResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ConfigID.ValueString()
	plan.OrgID = types.StringValue(org)
	plan.ID = types.StringValue(org + "/" + id)
	plan.LatestVersion = state.LatestVersion
	if fleetConfigPublishes(&plan, &state) {
		version, warnings, err := r.client.PublishFleetConfigVersion(ctx, org, id, plan.YAML.ValueString(), plan.Message.ValueString())
		if err != nil {
			summary, detail := fleetPublishErrorDiag(id, err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
		r.addPublishWarnings(org, plan.YAML.ValueString(), warnings, &resp.Diagnostics)
		plan.LatestVersion = types.Int64Value(version)
	}
	r.refresh(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *FleetConfigResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state FleetConfigResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteFleetConfig(ctx, org, state.ConfigID.ValueString()); err != nil {
		summary, detail := fleetErrorDiag("deleting", "fleet configuration", err)
		var apiErr *apiError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
			summary = "Fleet configuration is still in use"
			detail = fmt.Sprintf("OpenObserve refused to delete fleet configuration %q: %s\n\nA configuration "+
				"can be deleted only once no fleet runs it or is rolling out to it, and no collector is "+
				"assigned it. Roll the fleets that use it out to another configuration, or delete those "+
				"fleets, then try again.", state.ConfigID.ValueString(), fleetMessage(apiErr))
		}
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *FleetConfigResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, ok := fleetImportID(r.client, req.ID, "config_id", &resp.Diagnostics)
	if !ok {
		return
	}
	state := FleetConfigResourceModel{
		OrgID:    types.StringValue(org),
		ConfigID: types.StringValue(id),
		YAML:     types.StringNull(),
		Message:  types.StringNull(),
	}
	found := r.read(ctx, org, id, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if found == nil {
		resp.Diagnostics.AddError("Fleet configuration not found",
			fmt.Sprintf("Fleet configuration %q not found in org %q.", id, org))
		return
	}
	state.Message = types.StringNull()
	for _, v := range found.Versions {
		if v.Version == found.LatestVersion {
			state.Message = stringOrNull(v.Message)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// read fills m from the server: the description, the latest version and its
// YAML. A configuration without versions reads with a null yaml, so the next
// apply publishes the configured one. It returns the configuration, or nil
// when the configuration
// is gone, and nil, with an error diagnostic, when reading failed.
func (r *FleetConfigResource) read(ctx context.Context, org, id string, m *FleetConfigResourceModel, diags *diag.Diagnostics) *FleetConfigAPI {
	c, err := r.client.GetFleetConfig(ctx, org, id)
	if err != nil {
		summary, detail := fleetErrorDiag("reading", "fleet configuration", err)
		diags.AddError(summary, detail)
		return nil
	}
	if c == nil {
		return nil
	}
	m.ID = types.StringValue(org + "/" + c.ID)
	m.ConfigID = types.StringValue(c.ID)
	m.Description = types.StringValue(c.Description)
	m.LatestVersion = types.Int64Value(c.LatestVersion)
	if c.LatestVersion < 1 {
		m.YAML = types.StringNull()
		return c
	}
	v, err := r.client.GetFleetConfigVersion(ctx, org, id, c.LatestVersion)
	if err != nil {
		summary, detail := fleetErrorDiag("reading", "fleet configuration version", err)
		diags.AddError(summary, detail)
		return nil
	}
	if v == nil {
		diags.AddError("Fleet configuration version not found",
			fmt.Sprintf("Fleet configuration %q reports version %d, which was not found.", id, c.LatestVersion))
		return nil
	}
	m.YAML = types.StringValue(v.YAML)
	return c
}

func (r *FleetConfigResource) refresh(ctx context.Context, org string, m *FleetConfigResourceModel, diags *diag.Diagnostics) {
	if r.read(ctx, org, m.ConfigID.ValueString(), m, diags) == nil && !diags.HasError() {
		diags.AddError("Fleet configuration not found after write",
			fmt.Sprintf("Fleet configuration %q was not found in org %q after being written.", m.ConfigID.ValueString(), org))
	}
}

// fleetPublishErrorDiag explains a refused publish, listing the validation
// errors of a 422.
func fleetPublishErrorDiag(id string, err error) (string, string) {
	if issues, ok := fleetConfigIssuesFromError(err); ok {
		lines := formatFleetConfigIssues(issues, "error")
		return "Invalid collector configuration",
			fmt.Sprintf("OpenObserve refused to publish fleet configuration %q:\n%s\n\nFix `yaml` and apply again.",
				id, strings.Join(lines, "\n"))
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
		return "Fleet configuration published concurrently",
			fmt.Sprintf("Another version of fleet configuration %q was published at the same time. Apply "+
				"again.\n\n%s", id, err.Error())
	}
	return fleetErrorDiag("publishing", "fleet configuration", err)
}

// addPublishWarnings reports the warnings of a publish, unless the plan of
// the same apply already reported exactly these for the same YAML.
func (r *FleetConfigResource) addPublishWarnings(org, yaml string, warnings FleetConfigIssues, diags *diag.Diagnostics) {
	lines := formatFleetConfigIssues(warnings, "warning")
	if len(lines) == 0 {
		return
	}
	joined := strings.Join(lines, "\n")
	if planned, ok := fleetConfigPlanWarnings.Load(fleetConfigWarningKey{client: r.client, org: org, yaml: yaml}); ok && planned == joined {
		return
	}
	diags.AddAttributeWarning(path.Root("yaml"), "Collector configuration published with warnings", joined)
}
