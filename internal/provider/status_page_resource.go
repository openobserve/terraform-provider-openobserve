package provider

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                   = &StatusPageResource{}
	_ resource.ResourceWithConfigure      = &StatusPageResource{}
	_ resource.ResourceWithImportState    = &StatusPageResource{}
	_ resource.ResourceWithValidateConfig = &StatusPageResource{}
	_ resource.ResourceWithModifyPlan     = &StatusPageResource{}
)

// The server's encoding of a page's visibility.
var statusPageVisibilities = []string{"draft", "public", "password"}

var (
	statusPageAccentColorRE = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	statusPageNotBlankRE    = regexp.MustCompile(`\S`)

	statusPageComponentAttrTy = map[string]attr.Type{
		"id":          types.StringType,
		"name":        types.StringType,
		"description": types.StringType,
		"check_ids":   types.SetType{ElemType: types.StringType},
	}
	statusPageComponentObjTy = types.ObjectType{AttrTypes: statusPageComponentAttrTy}
)

// NewStatusPageResource returns a factory for the openobserve_status_page resource.
func NewStatusPageResource() resource.Resource {
	return &StatusPageResource{}
}

// StatusPageResource manages a public status page.
type StatusPageResource struct {
	client *Client
}

// StatusPageResourceModel holds the Terraform state for a status page.
type StatusPageResourceModel struct {
	ID                types.String `tfsdk:"id"`
	StatusPageID      types.String `tfsdk:"status_page_id"`
	OrgID             types.String `tfsdk:"org_id"`
	Name              types.String `tfsdk:"name"`
	Description       types.String `tfsdk:"description"`
	Visibility        types.String `tfsdk:"visibility"`
	Password          types.String `tfsdk:"password"`
	Noindex           types.Bool   `tfsdk:"noindex"`
	ShowUptimePercent types.Bool   `tfsdk:"show_uptime_percent"`
	ShowTimelineBars  types.Bool   `tfsdk:"show_timeline_bars"`
	ShowResponseTime  types.Bool   `tfsdk:"show_response_time"`
	ConfirmFailures   types.Int64  `tfsdk:"confirm_failures"`
	ConfirmRecovery   types.Int64  `tfsdk:"confirm_recovery"`
	ConfirmAfterSecs  types.Int64  `tfsdk:"confirm_after_secs"`
	BrandName         types.String `tfsdk:"brand_name"`
	AccentColor       types.String `tfsdk:"accent_color"`
	LogoImg           types.String `tfsdk:"logo_img"`
	FaviconImg        types.String `tfsdk:"favicon_img"`
	Slug              types.String `tfsdk:"slug"`
	PublicURL         types.String `tfsdk:"public_url"`
	Components        types.List   `tfsdk:"component"`
}

// StatusPageComponentModel is one component block.
type StatusPageComponentModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	CheckIDs    types.Set    `tfsdk:"check_ids"`
}

func (r *StatusPageResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_status_page"
}

func (r *StatusPageResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an OpenObserve status page: a public page that shows the health of synthetic " +
			"checks, grouped into components, with uptime history.\n\n" +
			"**Requires OpenObserve v1.1.0 or later.** Status pages are part of synthetics: the server must run " +
			"with `ZO_SYNTHETICS_ENABLED=true` (the default since v1.2.0-rc1), or the routes do not exist and the " +
			"provider says so. Pages and components work on open source; `logo_img` and `favicon_img` need Enterprise, as do " +
			"custom domains (`openobserve_status_page_domain`).\n\n" +
			"A page starts as a `draft`, which only signed-in users can preview. Set `visibility = \"public\"` " +
			"to publish it at `public_url`, or `\"password\"` with a `password` to publish it behind one. The " +
			"first time a page leaves `draft`, the server starts its uptime history.\n\n" +
			"The `component` blocks are the page's components, in display order, and are managed as a whole: " +
			"components added in the UI are removed on the next apply. A component keeps its `id`, and with it " +
			"its history, as long as its `name` does not change.\n\n" +
			"Notices (incidents and maintenance announcements) are operational and not managed by this resource.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{status_page_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"status_page_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned status page ID.",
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
				Required:    true,
				Description: "Page title, shown at the top of the public page.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(statusPageNotBlankRE, "must not be blank"),
				},
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Description: "Text shown under the title.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"visibility": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("draft"),
				Description: "Who can see the page: `draft` (signed-in users only, the default), `public`, or " +
					"`password` (anyone with `password`).",
				Validators: []validator.String{stringvalidator.OneOf(statusPageVisibilities...)},
			},
			"password": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				Description: "Password that unlocks the page when `visibility = \"password\"`. The server stores " +
					"only a hash and never returns it, so a password changed outside Terraform is not detected; " +
					"one added or removed outside Terraform is. Removing it from the configuration clears it.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"noindex": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Ask search engines not to index the page. Defaults to `true`.",
			},
			"show_uptime_percent": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Show each component's uptime percentage. Defaults to `true`.",
			},
			"show_timeline_bars": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Show each component's 90-day timeline. Defaults to `true`.",
			},
			"show_response_time": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "Show response times. Defaults to `false`.",
			},
			"confirm_failures": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(2),
				Description: "Consecutive failed runs of a check before the page opens an incident for it, 1 to " +
					"10. Defaults to 2.",
				Validators: []validator.Int64{int64validator.Between(1, 10)},
			},
			"confirm_recovery": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(2),
				Description: "Consecutive passing runs of a check before the page resolves its incident, 1 to 10. " +
					"Defaults to 2.",
				Validators: []validator.Int64{int64validator.Between(1, 10)},
			},
			"confirm_after_secs": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Description: "Also open an incident once a check has been failing for this many seconds, even " +
					"before `confirm_failures` runs have failed. The server cannot unset it once set, so leaving " +
					"it out of the configuration keeps whatever the page has; to switch the timer off in " +
					"practice, set a very large value such as `2147483647`.",
				Validators:    []validator.Int64{int64validator.Between(0, math.MaxInt32)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"brand_name": schema.StringAttribute{
				Optional:    true,
				Description: "Brand name shown in the page header.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"accent_color": schema.StringAttribute{
				Optional:    true,
				Description: "Accent color, as `#RRGGBB`.",
				Validators: []validator.String{
					stringvalidator.RegexMatches(statusPageAccentColorRE, "must be a color written as #RRGGBB"),
				},
			},
			"logo_img": schema.StringAttribute{
				Optional: true,
				Description: "Logo, as a base64-encoded image (for example `filebase64(\"logo.png\")`). " +
					"Enterprise only.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"favicon_img": schema.StringAttribute{
				Optional: true,
				Description: "Browser tab icon, as a base64-encoded image (for example " +
					"`filebase64(\"favicon.png\")`). Enterprise only.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"slug": schema.StringAttribute{
				Computed: true,
				Description: "Random public identifier of the page, set by the server. It only changes if the " +
					"slug is rotated in the UI.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"public_url": schema.StringAttribute{
				Computed: true,
				Description: "URL of the published page, `{endpoint}/status/{slug}`, built from the provider's " +
					"endpoint.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
		Blocks: map[string]schema.Block{
			"component": schema.ListNestedBlock{
				Description: "A component of the page, in display order: a named group of checks whose worst " +
					"status is the component's status.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Computed: true,
							Description: "Server-assigned component ID. Kept while the component's `name` stays " +
								"the same.",
						},
						"name": schema.StringAttribute{
							Required:    true,
							Description: "Component name.",
							Validators: []validator.String{
								stringvalidator.RegexMatches(statusPageNotBlankRE, "must not be blank"),
							},
						},
						"description": schema.StringAttribute{
							Optional:    true,
							Description: "Component description.",
						},
						"check_ids": schema.SetAttribute{
							Optional:    true,
							ElementType: types.StringType,
							Description: "The `synthetic_id`s of the `openobserve_synthetic` checks this component " +
								"shows. The provider's user must be able to read each check.",
						},
					},
				},
			},
		},
	}
}

func (r *StatusPageResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

func (r *StatusPageResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config StatusPageResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.Visibility.ValueString() == "password" && config.Password.IsNull() {
		resp.Diagnostics.AddAttributeError(path.Root("password"), "Missing password",
			"`visibility = \"password\"` publishes the page behind a password, so `password` must be set. "+
				"Set it, or choose `visibility = \"public\"`.")
	}
}

// ModifyPlan carries a component's id over from state to the planned
// component with the same name, which is the id the update sends so the
// server updates that component in place.
func (r *StatusPageResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// A replacement is planned as a create (null prior state), so its new
	// components keep unknown ids.
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() {
		return
	}
	var plan, state StatusPageResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || plan.Components.IsUnknown() || plan.Components.IsNull() {
		return
	}
	var planned, prior []StatusPageComponentModel
	resp.Diagnostics.Append(plan.Components.ElementsAs(ctx, &planned, false)...)
	if !state.Components.IsNull() && !state.Components.IsUnknown() {
		resp.Diagnostics.Append(state.Components.ElementsAs(ctx, &prior, false)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	ids := matchStatusPageComponentIDs(planned, prior)
	for i := range planned {
		if ids[i] == "" {
			planned[i].ID = types.StringUnknown()
		} else {
			planned[i].ID = types.StringValue(ids[i])
		}
	}
	list, diags := types.ListValueFrom(ctx, statusPageComponentObjTy, planned)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("component"), list)...)
}

// matchStatusPageComponentIDs pairs each planned component with the first
// unused prior component of the same name, and returns the prior ids by
// planned index ("" for a new component). A planned name that is unknown
// gets no id.
func matchStatusPageComponentIDs(planned, prior []StatusPageComponentModel) []string {
	used := make([]bool, len(prior))
	ids := make([]string, len(planned))
	for i, p := range planned {
		if p.Name.IsUnknown() || p.Name.IsNull() {
			continue
		}
		for j, s := range prior {
			if used[j] || s.ID.IsNull() || s.ID.IsUnknown() || s.Name.ValueString() != p.Name.ValueString() {
				continue
			}
			used[j] = true
			ids[i] = s.ID.ValueString()
			break
		}
	}
	return ids
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *StatusPageResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan StatusPageResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	components := statusPageComponentsFromModel(ctx, plan.Components, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	created, err := r.client.CreateStatusPage(ctx, org, statusPageCreateAPI{
		Name:        plan.Name.ValueString(),
		Description: optString(plan.Description),
	})
	if err != nil {
		summary, detail := statusPageErrorDiag("creating", "status page", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	id := created.ID
	plan.OrgID = types.StringValue(org)
	plan.StatusPageID = types.StringValue(id)
	plan.ID = types.StringValue(org + "/" + id)

	// A create only takes the name and description; the rest is set by an
	// update of the new draft.
	if err := r.client.UpdateStatusPage(ctx, org, id, statusPageUpdateFromModel(&plan, nil)); err != nil {
		summary, detail := statusPageErrorDiag("configuring", "status page", err)
		resp.Diagnostics.AddError(summary, detail)
		r.keepCreated(ctx, &plan, resp)
		return
	}
	if len(components) > 0 {
		if err := r.client.SetStatusPageComponents(ctx, org, id, components); err != nil {
			summary, detail := statusPageErrorDiag("setting components of", "status page", err)
			resp.Diagnostics.AddError(summary, detail)
			r.keepCreated(ctx, &plan, resp)
			return
		}
	}
	r.refresh(ctx, org, id, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		r.keepCreated(ctx, &plan, resp)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// keepCreated records a page whose create succeeded but whose configuration
// failed, so Terraform taints and replaces it rather than leaving it
// untracked on the server.
func (r *StatusPageResource) keepCreated(ctx context.Context, plan *StatusPageResourceModel, resp *resource.CreateResponse) {
	if plan.Slug.IsUnknown() {
		plan.Slug = types.StringNull()
	}
	if plan.PublicURL.IsUnknown() {
		plan.PublicURL = types.StringNull()
	}
	if plan.ConfirmAfterSecs.IsUnknown() {
		plan.ConfirmAfterSecs = types.Int64Null()
	}
	if !plan.Components.IsNull() && !plan.Components.IsUnknown() {
		var comps []StatusPageComponentModel
		resp.Diagnostics.Append(plan.Components.ElementsAs(ctx, &comps, false)...)
		for i := range comps {
			if comps[i].ID.IsUnknown() {
				comps[i].ID = types.StringNull()
			}
		}
		list, d := types.ListValueFrom(ctx, statusPageComponentObjTy, comps)
		resp.Diagnostics.Append(d...)
		plan.Components = list
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *StatusPageResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state StatusPageResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	p, err := r.client.GetStatusPage(ctx, org, state.StatusPageID.ValueString())
	if err != nil {
		summary, detail := statusPageErrorDiag("reading", "status page", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if p == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	state.ID = types.StringValue(org + "/" + p.ID)
	r.applyToModel(ctx, p, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *StatusPageResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state StatusPageResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	id := state.StatusPageID.ValueString()
	components := statusPageComponentsFromModel(ctx, plan.Components, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.client.UpdateStatusPage(ctx, org, id, statusPageUpdateFromModel(&plan, &state)); err != nil {
		if statusPageObjectMissing(err) {
			resp.Diagnostics.AddError("Status page not found",
				fmt.Sprintf("Status page %q was deleted from org %q outside Terraform. Run `terraform apply` "+
					"again to create it anew.", id, org))
			return
		}
		summary, detail := statusPageErrorDiag("updating", "status page", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if !plan.Components.Equal(state.Components) {
		if err := r.client.SetStatusPageComponents(ctx, org, id, components); err != nil {
			summary, detail := statusPageErrorDiag("setting components of", "status page", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
	}

	plan.OrgID = types.StringValue(org)
	plan.StatusPageID = types.StringValue(id)
	plan.ID = types.StringValue(org + "/" + id)
	r.refresh(ctx, org, id, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *StatusPageResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state StatusPageResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteStatusPage(ctx, org, state.StatusPageID.ValueString()); err != nil {
		summary, detail := statusPageErrorDiag("deleting", "status page", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *StatusPageResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, found := strings.Cut(req.ID, "/")
	if !found {
		org, id = r.client.DefaultOrgID(), req.ID
	}
	if org == "" || id == "" || strings.Contains(id, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{status_page_id}`, or a bare `{status_page_id}` for the provider's "+
				"organization.")
		return
	}
	p, err := r.client.GetStatusPage(ctx, org, id)
	if err != nil {
		summary, detail := statusPageErrorDiag("importing", "status page", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if p == nil {
		resp.Diagnostics.AddError("Status page not found", fmt.Sprintf("Status page %q not found in org %q.", id, org))
		return
	}
	state := StatusPageResourceModel{
		ID:           types.StringValue(org + "/" + id),
		StatusPageID: types.StringValue(id),
		OrgID:        types.StringValue(org),
		Password:     types.StringNull(),
		Components:   types.ListNull(statusPageComponentObjTy),
	}
	r.applyToModel(ctx, p, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if p.PasswordSet {
		resp.Diagnostics.AddWarning("Status page password not imported",
			"The page has a password, which the server never returns. Set `password` in the configuration; "+
				"the next apply then sets it on the page.")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// refresh reads the page back after a write and checks that the settings
// the server silently ignores were kept.
func (r *StatusPageResource) refresh(ctx context.Context, org, id string, model *StatusPageResourceModel, diags *diag.Diagnostics) {
	p, err := r.client.GetStatusPage(ctx, org, id)
	if err != nil {
		summary, detail := statusPageErrorDiag("reading", "status page", err)
		diags.AddError(summary, detail)
		return
	}
	if p == nil {
		diags.AddError("Status page not found after write",
			fmt.Sprintf("Status page %q was not found in org %q after being written.", id, org))
		return
	}
	// An open-source server accepts logo_img and favicon_img and drops them.
	for _, img := range []struct {
		name    string
		planned types.String
		got     *string
	}{
		{"logo_img", model.LogoImg, p.LogoImg},
		{"favicon_img", model.FaviconImg, p.FaviconImg},
	} {
		got := ""
		if img.got != nil {
			got = *img.got
		}
		switch {
		case !img.planned.IsNull() && got != img.planned.ValueString():
			diags.AddAttributeError(path.Root(img.name), "Status page "+img.name+" was not saved",
				fmt.Sprintf("OpenObserve accepted `%s` but did not store it. Page logos and favicons need "+
					"OpenObserve Enterprise; remove `%s` on an open-source server.", img.name, img.name))
		case img.planned.IsNull() && got != "":
			diags.AddAttributeError(path.Root(img.name), "Status page "+img.name+" was not cleared",
				fmt.Sprintf("OpenObserve accepted clearing `%s` but kept it. Only OpenObserve Enterprise "+
					"changes page logos and favicons; clear it in the UI of an Enterprise server, or set `%s` "+
					"to the stored value.", img.name, img.name))
		}
	}
	if diags.HasError() {
		return
	}
	r.applyToModel(ctx, p, model, diags)
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

// statusPageUpdateFromModel builds the PUT that makes the page match plan.
// The PUT changes only the fields it carries, so every setting is sent, and
// an optional one the configuration leaves out is sent empty, which clears
// it. prior is the state before the update, nil for the update that follows
// a create: the new draft has nothing to clear.
func statusPageUpdateFromModel(plan, prior *StatusPageResourceModel) statusPageUpdateAPI {
	clearable := func(v types.String) *string {
		if !v.IsNull() && !v.IsUnknown() {
			s := v.ValueString()
			return &s
		}
		if prior == nil {
			return nil
		}
		empty := ""
		return &empty
	}
	body := statusPageUpdateAPI{
		Visibility:        statusPageVisibilityCode(plan.Visibility.ValueString()),
		Noindex:           optBool(plan.Noindex),
		ShowUptimePercent: optBool(plan.ShowUptimePercent),
		ShowTimelineBars:  optBool(plan.ShowTimelineBars),
		ShowResponseTime:  optBool(plan.ShowResponseTime),
		ConfirmFailures:   optInt64(plan.ConfirmFailures),
		ConfirmRecovery:   optInt64(plan.ConfirmRecovery),
		ConfirmAfterSecs:  optInt64(plan.ConfirmAfterSecs),
		BrandName:         clearable(plan.BrandName),
		AccentColor:       clearable(plan.AccentColor),
		LogoImg:           clearable(plan.LogoImg),
		FaviconImg:        clearable(plan.FaviconImg),
	}
	if prior != nil {
		// The create already set both.
		body.Name = optString(plan.Name)
		body.Description = clearable(plan.Description)
	}
	// The password is only sent when it changes: the server hashes it anew
	// on every write.
	switch {
	case !plan.Password.IsNull() && !plan.Password.IsUnknown():
		if prior == nil || !prior.Password.Equal(plan.Password) {
			body.Password = optString(plan.Password)
		}
	case plan.Password.IsNull() && prior != nil:
		// Also clears a password set outside Terraform, which is never read.
		empty := ""
		body.Password = &empty
	}
	return body
}

func statusPageVisibilityCode(v string) *int64 {
	for i, name := range statusPageVisibilities {
		if name == v {
			code := int64(i)
			return &code
		}
	}
	return nil
}

func statusPageVisibilityName(code int64) string {
	if code >= 0 && int(code) < len(statusPageVisibilities) {
		return statusPageVisibilities[code]
	}
	return fmt.Sprintf("%d", code)
}

// statusPageComponentsFromModel builds the components PUT from the blocks.
// A component with a known id updates that component in place.
func statusPageComponentsFromModel(ctx context.Context, list types.List, diags *diag.Diagnostics) []StatusPageComponentAPI {
	out := []StatusPageComponentAPI{}
	if list.IsNull() || list.IsUnknown() {
		return out
	}
	var comps []StatusPageComponentModel
	diags.Append(list.ElementsAs(ctx, &comps, false)...)
	for _, c := range comps {
		checks := stringsFromSet(ctx, c.CheckIDs, diags)
		if checks == nil {
			checks = []string{}
		}
		out = append(out, StatusPageComponentAPI{
			ID:          optString(c.ID),
			Name:        c.Name.ValueString(),
			Description: optString(c.Description),
			CheckIDs:    checks,
		})
	}
	return out
}

// applyToModel writes a page as read into m. The password is never returned;
// it is kept from m unless the server says no password is set.
func (r *StatusPageResource) applyToModel(ctx context.Context, p *StatusPageAPI, m *StatusPageResourceModel, diags *diag.Diagnostics) {
	m.StatusPageID = types.StringValue(p.ID)
	m.Name = types.StringValue(p.Name)
	// The server cannot unset these strings; an update clears one by
	// writing "", which reads back as unset.
	m.Description = statusPageOptString(p.Description)
	m.BrandName = statusPageOptString(p.BrandName)
	m.AccentColor = statusPageOptString(p.AccentColor)
	m.LogoImg = statusPageOptString(p.LogoImg)
	m.FaviconImg = statusPageOptString(p.FaviconImg)
	m.Visibility = types.StringValue(statusPageVisibilityName(p.Visibility))
	// The password itself is never returned. One the server has but the
	// state does not (set in the UI) is recorded as "", so a configuration
	// without a password plans to clear it; one the state has but the server
	// does not is dropped, so the configuration's password is set again.
	switch {
	case !p.PasswordSet:
		m.Password = types.StringNull()
	case m.Password.IsNull():
		m.Password = types.StringValue("")
	}
	m.Noindex = types.BoolValue(p.Noindex)
	m.ShowUptimePercent = types.BoolValue(p.ShowUptimePercent)
	m.ShowTimelineBars = types.BoolValue(p.ShowTimelineBars)
	m.ShowResponseTime = types.BoolValue(p.ShowResponseTime)
	m.ConfirmFailures = types.Int64Value(p.ConfirmFailures)
	m.ConfirmRecovery = types.Int64Value(p.ConfirmRecovery)
	m.ConfirmAfterSecs = int64FromPtr(p.ConfirmAfterSecs)
	m.Slug = types.StringValue(p.Slug)
	m.PublicURL = types.StringValue(r.statusPagePublicURL(p.Slug))
	m.Components = statusPageComponentsToModel(ctx, m.Components, p.Components, diags)
}

func (r *StatusPageResource) statusPagePublicURL(slug string) string {
	base := ""
	if r.client != nil {
		base = r.client.baseURL
	}
	return base + "/status/" + slug
}

func statusPageOptString(p *string) types.String {
	if p == nil || *p == "" {
		return types.StringNull()
	}
	return types.StringValue(*p)
}

// statusPageComponentsToModel converts the components read. With no
// components the blocks stay as they were if there were none (null), and a
// component's empty check list stays null where the prior one was null.
func statusPageComponentsToModel(ctx context.Context, prior types.List, comps []StatusPageComponentAPI, diags *diag.Diagnostics) types.List {
	if len(comps) == 0 {
		if prior.IsNull() || prior.IsUnknown() {
			return types.ListNull(statusPageComponentObjTy)
		}
		return types.ListValueMust(statusPageComponentObjTy, []attr.Value{})
	}
	var priorComps []StatusPageComponentModel
	if !prior.IsNull() && !prior.IsUnknown() {
		diags.Append(prior.ElementsAs(ctx, &priorComps, false)...)
	}
	out := make([]StatusPageComponentModel, 0, len(comps))
	for i, c := range comps {
		checks := setFromStrings(ctx, c.CheckIDs, diags)
		if len(c.CheckIDs) == 0 && (i >= len(priorComps) || priorComps[i].CheckIDs.IsNull()) {
			checks = types.SetNull(types.StringType)
		}
		id := ""
		if c.ID != nil {
			id = *c.ID
		}
		out = append(out, StatusPageComponentModel{
			ID:          types.StringValue(id),
			Name:        types.StringValue(c.Name),
			Description: stringFromPtr(c.Description),
			CheckIDs:    checks,
		})
	}
	list, d := types.ListValueFrom(ctx, statusPageComponentObjTy, out)
	diags.Append(d...)
	return list
}
