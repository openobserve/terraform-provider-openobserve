package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	_ resource.Resource                = &SavedViewResource{}
	_ resource.ResourceWithConfigure   = &SavedViewResource{}
	_ resource.ResourceWithImportState = &SavedViewResource{}
)

// savedViewTypes are the kinds of view the server accepts.
var savedViewTypes = []string{"logs", "traces", "metrics_explorer"}

// NewSavedViewResource returns a factory for the openobserve_saved_view resource.
func NewSavedViewResource() resource.Resource {
	return &SavedViewResource{}
}

// SavedViewResource manages a saved view of the logs, traces or metrics page.
type SavedViewResource struct {
	client *Client
}

// SavedViewResourceModel holds the Terraform state for a saved view.
type SavedViewResourceModel struct {
	ID       types.String `tfsdk:"id"`
	ViewID   types.String `tfsdk:"view_id"`
	OrgID    types.String `tfsdk:"org_id"`
	Name     types.String `tfsdk:"name"`
	ViewType types.String `tfsdk:"view_type"`
	Data     types.String `tfsdk:"data"`
}

func (r *SavedViewResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_saved_view"
}

func (r *SavedViewResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a saved view: a named snapshot of the logs, traces or metrics explorer page (query, " +
			"time range, selected fields and layout) that users load from the UI.\n\n" +
			"Available in the open-source and Enterprise editions (verified against v1.2.0).\n\n" +
			"The view's content, `data`, is the document the UI writes, and its layout is the UI's own and " +
			"changes between releases. The practical way to write one is to save the view in the UI, import " +
			"it, and copy `data` from the state into the configuration.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{view_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"view_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned view ID.",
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
				Description: "View name, unique among the organization's views of the same type, ignoring ASCII " +
					"case. The server stores it as written.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"view_type": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("logs"),
				Description: "Page the view belongs to: `logs` (default), `traces` or `metrics_explorer`. The " +
					"server keeps the type a view was created with, so changing it replaces the view.",
				Validators:    []validator.String{stringvalidator.OneOf(savedViewTypes...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"data": schema.StringAttribute{
				Required: true,
				Description: "The view's content, as a JSON document; write it with `jsonencode()`. The server " +
					"stores it as sent and does not check it. A read keeps the configured text while the server " +
					"holds the same JSON, so the server's formatting and key order do not show as a diff.",
				Validators: []validator.String{savedViewJSONValidator{}},
			},
		},
	}
}

func (r *SavedViewResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

func (r *SavedViewResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan SavedViewResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := r.client.CreateSavedView(ctx, org, savedViewCreateAPI{
		Data:     json.RawMessage(plan.Data.ValueString()),
		ViewName: plan.Name.ValueString(),
		ViewType: plan.ViewType.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError("Error creating saved view", savedViewErrorDetail(err))
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ViewID = types.StringValue(id)
	plan.ID = types.StringValue(savedViewResourceID(org, id))
	r.refresh(ctx, org, id, &plan, &resp.Diagnostics)
	// On a failed read the view still exists: state records it, so Terraform
	// marks it tainted rather than leaving it untracked.
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *SavedViewResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state SavedViewResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	view, err := r.client.GetSavedView(ctx, org, state.ViewID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Error reading saved view", savedViewErrorDetail(err))
		return
	}
	if view == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	state.ID = types.StringValue(savedViewResourceID(org, view.ViewID))
	applySavedViewToModel(view, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *SavedViewResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state SavedViewResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ViewID.ValueString()
	err := r.client.UpdateSavedView(ctx, org, id, savedViewUpdateAPI{
		Data:     json.RawMessage(plan.Data.ValueString()),
		ViewName: plan.Name.ValueString(),
	})
	if err != nil {
		if isSavedViewMissing(err) {
			resp.Diagnostics.AddError("Saved view not found",
				fmt.Sprintf("Saved view %q was deleted from org %q outside Terraform. Run `terraform apply` again "+
					"to create it anew.", id, org))
			return
		}
		resp.Diagnostics.AddError("Error updating saved view", savedViewErrorDetail(err))
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ViewID = types.StringValue(id)
	plan.ID = types.StringValue(savedViewResourceID(org, id))
	r.refresh(ctx, org, id, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *SavedViewResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state SavedViewResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteSavedView(ctx, org, state.ViewID.ValueString()); err != nil {
		resp.Diagnostics.AddError("Error deleting saved view", savedViewErrorDetail(err))
	}
}

func (r *SavedViewResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, found := strings.Cut(req.ID, "/")
	if !found {
		org, id = r.client.DefaultOrgID(), req.ID
	}
	if org == "" || id == "" || strings.Contains(id, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{view_id}`, or a bare `{view_id}` for the provider's organization.")
		return
	}
	view, err := r.client.GetSavedView(ctx, org, id)
	if err != nil {
		resp.Diagnostics.AddError("Error importing saved view", savedViewErrorDetail(err))
		return
	}
	if view == nil {
		resp.Diagnostics.AddError("Saved view not found", fmt.Sprintf("Saved view %q not found in org %q.", id, org))
		return
	}
	state := SavedViewResourceModel{
		ID:     types.StringValue(savedViewResourceID(org, view.ViewID)),
		ViewID: types.StringValue(view.ViewID),
		OrgID:  types.StringValue(org),
	}
	applySavedViewToModel(view, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *SavedViewResource) refresh(ctx context.Context, org, id string, model *SavedViewResourceModel, diags *diag.Diagnostics) {
	view, err := r.client.GetSavedView(ctx, org, id)
	if err != nil {
		diags.AddError("Error reading saved view", savedViewErrorDetail(err))
		return
	}
	if view == nil {
		diags.AddError("Saved view not found after write",
			fmt.Sprintf("Saved view %q was not found in org %q after being written.", id, org))
		return
	}
	applySavedViewToModel(view, model, diags)
}

func savedViewResourceID(orgID, id string) string {
	return orgID + "/" + id
}

// savedViewErrorDetail adds what to do about the refusals whose message does
// not say it.
func savedViewErrorDetail(err error) string {
	if strings.Contains(err.Error(), "already exists in this organization") {
		return "Another saved view of the same type has this name, compared ignoring ASCII case. Choose another " +
			"`name`, or import the existing view.\n\n" + err.Error()
	}
	return err.Error()
}

func applySavedViewToModel(view *SavedViewAPI, m *SavedViewResourceModel, diags *diag.Diagnostics) {
	m.ViewID = types.StringValue(view.ViewID)
	m.Name = types.StringValue(view.ViewName)
	// A view saved without a type is a logs view.
	m.ViewType = types.StringValue("logs")
	if view.ViewType != nil && *view.ViewType != "" {
		m.ViewType = types.StringValue(*view.ViewType)
	}
	m.Data = savedViewDataToModel(m.Data, view.Data, diags)
}

// savedViewDataToModel keeps the prior document when the server's is the
// same JSON, so formatting and key order are not drift. Otherwise it returns
// the server's document in the form jsonencode() writes, compact with keys
// sorted, and its numbers as the server wrote them.
func savedViewDataToModel(prior types.String, raw json.RawMessage, diags *diag.Diagnostics) types.String {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage("null")
	}
	server, err := normalizeSavedViewJSON(raw)
	if err != nil {
		diags.AddError("Invalid JSON returned by OpenObserve",
			fmt.Sprintf("The saved view's data is not valid JSON: %v", err))
		return prior
	}
	// Compared as values, so 1.0 and 1 are the same number.
	if knownAndSet(prior) {
		mine, err1 := normalizeJSON([]byte(prior.ValueString()))
		theirs, err2 := normalizeJSON(raw)
		if err1 == nil && err2 == nil && mine == theirs {
			return prior
		}
	}
	return types.StringValue(server)
}

// savedViewJSONValidator refuses a data value that is not a JSON document.
type savedViewJSONValidator struct{}

func (savedViewJSONValidator) Description(context.Context) string {
	return "must be a JSON document"
}

func (v savedViewJSONValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (savedViewJSONValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !knownAndSet(req.ConfigValue) {
		return
	}
	if !json.Valid([]byte(req.ConfigValue.ValueString())) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid JSON",
			"`data` must be a JSON document. Build it with `jsonencode()`, or copy it from the state of an "+
				"imported view.")
	}
}

// normalizeSavedViewJSON re-marshals a document compactly with sorted keys,
// keeping numbers as written: a float64 round trip would change integers
// above 2^53, and the text is what an import puts in state.
func normalizeSavedViewJSON(raw []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	if dec.More() {
		return "", fmt.Errorf("trailing data after the JSON document")
	}
	out, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
