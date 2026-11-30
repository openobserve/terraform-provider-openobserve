package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &RegexPatternResource{}
	_ resource.ResourceWithConfigure   = &RegexPatternResource{}
	_ resource.ResourceWithImportState = &RegexPatternResource{}
)

// regexPatternNameRe matches a name the server accepts: it refuses any ':'.
var regexPatternNameRe = regexp.MustCompile(`^[^:]+$`)

// NewRegexPatternResource returns a factory for openobserve_regex_pattern.
func NewRegexPatternResource() resource.Resource {
	return &RegexPatternResource{}
}

// RegexPatternResource manages a regex pattern used for sensitive data
// redaction.
type RegexPatternResource struct {
	client *Client
}

// RegexPatternResourceModel is the Terraform state of a regex pattern.
type RegexPatternResourceModel struct {
	ID          types.String `tfsdk:"id"`
	PatternID   types.String `tfsdk:"pattern_id"`
	OrgID       types.String `tfsdk:"org_id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	Pattern     types.String `tfsdk:"pattern"`
}

func (r *RegexPatternResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_regex_pattern"
}

func (r *RegexPatternResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an OpenObserve regex pattern, the building block of sensitive data redaction. " +
			"A pattern does nothing by itself: apply it to a stream field with " +
			"`openobserve_stream_pattern_association`.\n\n" +
			"**Requires OpenObserve Enterprise** (tested against v1.2.0). An open-source server is refused " +
			"with a diagnostic saying so.\n\n" +
			"The server only lets the regular expression change in place, so a new `name` or `description` " +
			"replaces the pattern. A pattern that is still applied to a stream field cannot be deleted, and " +
			"so cannot be replaced either: remove its associations first. Referencing `pattern_id` from the " +
			"associations makes Terraform do that in the right order.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{pattern_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"pattern_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned pattern ID. Reference this from `openobserve_stream_pattern_association`.",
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
				Description: "Pattern name, unique within the organization. It cannot contain `:`. The server " +
					"does not rename a pattern, so changing it replaces the pattern.",
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 256),
					stringvalidator.RegexMatches(regexPatternNameRe, "must not contain ':'; the server refuses it in a pattern name"),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"description": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(""),
				Description: "Free-form description. The server does not change it on update, so changing " +
					"it replaces the pattern.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"pattern": schema.StringAttribute{
				Required: true,
				Description: "The regular expression, in the Hyperscan (Vectorscan) dialect, a subset of PCRE: " +
					"no backreferences or lookaround. The server compiles it with DOTALL and MULTILINE, so `.` " +
					"matches newlines and `^`/`$` match at line ends. It is checked by the server, not in " +
					"plan, because that dialect differs from Go's. Changes apply in place.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
		},
	}
}

func (r *RegexPatternResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

func regexPatternWriteFromModel(m *RegexPatternResourceModel) regexPatternWriteAPI {
	return regexPatternWriteAPI{
		Name:        m.Name.ValueString(),
		Description: m.Description.ValueString(),
		Pattern:     m.Pattern.ValueString(),
	}
}

func applyRegexPatternToModel(org string, p *RegexPatternAPI, m *RegexPatternResourceModel) {
	m.OrgID = types.StringValue(org)
	m.PatternID = types.StringValue(p.ID)
	m.ID = types.StringValue(org + "/" + p.ID)
	m.Name = types.StringValue(p.Name)
	m.Description = types.StringValue(p.Description)
	m.Pattern = types.StringValue(p.Pattern)
}

func (r *RegexPatternResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan RegexPatternResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	created, err := r.client.CreateRegexPattern(ctx, org, regexPatternWriteFromModel(&plan))
	if err != nil {
		if isAlreadyExists(err) {
			resp.Diagnostics.AddError("Regex pattern already exists",
				fmt.Sprintf("A regex pattern named %q already exists in org %q. Pick another name, or import "+
					"the existing one with `terraform import` (its ID is `%s/<pattern_id>`; the pattern_id is "+
					"listed by GET /api/%s/re_patterns).\n\n%s", plan.Name.ValueString(), org, org, org, err.Error()))
			return
		}
		summary, detail := regexPatternErrorDiag("creating", "regex pattern", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	applyRegexPatternToModel(org, created, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *RegexPatternResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state RegexPatternResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.client.GetRegexPattern(ctx, org, state.PatternID.ValueString())
	if err != nil {
		summary, detail := regexPatternErrorDiag("reading", "regex pattern", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if p == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	applyRegexPatternToModel(org, p, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *RegexPatternResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state RegexPatternResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.PatternID.ValueString()
	if err := r.client.UpdateRegexPattern(ctx, org, id, regexPatternWriteFromModel(&plan)); err != nil {
		if isRegexPatternNotFound(err) {
			resp.Diagnostics.AddError("Regex pattern not found",
				fmt.Sprintf("Regex pattern %q was deleted from org %q outside Terraform. Run `terraform apply` "+
					"again to create it anew.", id, org))
			return
		}
		summary, detail := regexPatternErrorDiag("updating", "regex pattern", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	r.refresh(ctx, org, id, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *RegexPatternResource) refresh(ctx context.Context, org, id string, m *RegexPatternResourceModel, diags *diag.Diagnostics) {
	p, err := r.client.GetRegexPattern(ctx, org, id)
	if err != nil {
		summary, detail := regexPatternErrorDiag("reading", "regex pattern", err)
		diags.AddError(summary, detail)
		return
	}
	if p == nil {
		diags.AddError("Regex pattern not found after write",
			fmt.Sprintf("Regex pattern %q was not found in org %q after being written.", id, org))
		return
	}
	applyRegexPatternToModel(org, p, m)
}

func (r *RegexPatternResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state RegexPatternResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.PatternID.ValueString()
	if err := r.client.DeleteRegexPattern(ctx, org, id); err != nil {
		if isRegexPatternInUse(err) {
			resp.Diagnostics.AddError("Regex pattern is still applied to stream fields",
				fmt.Sprintf("OpenObserve refuses to delete regex pattern %q (%s) while it is associated with a "+
					"stream field. Remove those associations first: destroy the "+
					"`openobserve_stream_pattern_association` resources that use it, or remove them in the UI "+
					"(stream settings, Sensitive Data Redaction). When the associations are in the same "+
					"configuration, set their `pattern_id` from this resource's `pattern_id` so Terraform "+
					"removes them before the pattern.\n\n%s", state.Name.ValueString(), id, err.Error()))
			return
		}
		summary, detail := regexPatternErrorDiag("deleting", "regex pattern", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

// ImportState accepts `{org_id}/{pattern_id}` or a bare `{pattern_id}`.
func (r *RegexPatternResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, found := strings.Cut(req.ID, "/")
	if !found {
		org, id = r.client.DefaultOrgID(), req.ID
	}
	if org == "" || id == "" || strings.Contains(id, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{pattern_id}`, or a bare `{pattern_id}` for the provider's organization. "+
				"Pattern IDs are listed by GET /api/{org_id}/re_patterns.")
		return
	}
	p, err := r.client.GetRegexPattern(ctx, org, id)
	if err != nil {
		summary, detail := regexPatternErrorDiag("importing", "regex pattern", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if p == nil {
		resp.Diagnostics.AddError("Regex pattern not found", fmt.Sprintf("Regex pattern %q not found in org %q.", id, org))
		return
	}
	var state RegexPatternResourceModel
	applyRegexPatternToModel(org, p, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
