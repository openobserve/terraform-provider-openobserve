package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &StatusPageDomainResource{}
	_ resource.ResourceWithConfigure   = &StatusPageDomainResource{}
	_ resource.ResourceWithImportState = &StatusPageDomainResource{}
)

// The server's encodings of a custom domain's verification.
var (
	statusPageDomainStates   = []string{"pending", "verified", "failed"}
	statusPageDomainFailures = []string{"record_missing", "value_mismatch", "dns_resolution_failed"}
)

// NewStatusPageDomainResource returns a factory for the
// openobserve_status_page_domain resource.
func NewStatusPageDomainResource() resource.Resource {
	return &StatusPageDomainResource{}
}

// StatusPageDomainResource manages a custom domain of a status page.
type StatusPageDomainResource struct {
	client *Client
}

// StatusPageDomainResourceModel holds the Terraform state for a custom domain.
type StatusPageDomainResourceModel struct {
	ID                        types.String `tfsdk:"id"`
	DomainID                  types.String `tfsdk:"domain_id"`
	OrgID                     types.String `tfsdk:"org_id"`
	StatusPageID              types.String `tfsdk:"status_page_id"`
	Domain                    types.String `tfsdk:"domain"`
	TxtName                   types.String `tfsdk:"txt_name"`
	TxtValue                  types.String `tfsdk:"txt_value"`
	VerificationState         types.String `tfsdk:"verification_state"`
	VerificationFailureReason types.String `tfsdk:"verification_failure_reason"`
	VerifiedAt                types.String `tfsdk:"verified_at"`
	LastCheckedAt             types.String `tfsdk:"last_checked_at"`
}

func (r *StatusPageDomainResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_status_page_domain"
}

func (r *StatusPageDomainResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keep := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	resp.Schema = schema.Schema{
		Description: "Manages a custom domain of an OpenObserve status page, such as `status.example.com`.\n\n" +
			"**Requires OpenObserve Enterprise v1.1.0 or later** with synthetics enabled " +
			"(`ZO_SYNTHETICS_ENABLED=true`, the default since v1.2.0-rc1). An open-source server refuses custom " +
			"domains, and the provider says so.\n\n" +
			"Creating the resource claims the domain for the page; a domain can be claimed by only one page " +
			"across the whole deployment. To prove ownership, publish a DNS TXT record named `txt_name` with " +
			"the value `txt_value`, and point the domain at OpenObserve. The server then checks the record in " +
			"the background and serves the page on the domain once it is `verified`; " +
			"`verification_state` shows how far it got as of the last refresh. The provider never triggers a " +
			"check itself: use \"Verify now\" in the UI to check at once.\n\n" +
			"**Built-in TLS: the record is a CNAME, which this resource does not expose yet.** From OpenObserve " +
			"v1.3.0, a server running with built-in TLS (`ZO_STATUS_PAGE_DOMAIN_TLS=built_in`, the default) proves " +
			"ownership by a CNAME record at the domain pointing to a `cname_target` the server assigns, not by a " +
			"TXT record, and `txt_name` and `txt_value` are null. The resource has no `cname_target` attribute " +
			"yet: read the target from the domain in the OpenObserve UI. A server in proxy mode " +
			"(`ZO_STATUS_PAGE_DOMAIN_TLS=proxy`) uses the TXT record described above.\n\n" +
			"A domain cannot be changed in place: changing any argument releases the old claim and makes a new " +
			"one, with a new DNS record. Deleting the resource releases the claim. From OpenObserve v1.3.0, " +
			"deleting a page also releases its domain claims; older servers leave them claimed. Delete the " +
			"domain first all the same, so Terraform removes it from state instead of losing track of it; " +
			"Terraform does this when the domain refers to the page's `status_page_id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{status_page_id}/{domain_id}`.",
				PlanModifiers: keep,
			},
			"domain_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned custom domain ID.",
				PlanModifiers: keep,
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
			"status_page_id": schema.StringAttribute{
				Required:      true,
				Description:   "The `status_page_id` of the `openobserve_status_page` the domain serves.",
				PlanModifiers: replace,
			},
			"domain": schema.StringAttribute{
				Required: true,
				Description: "Host name, such as `status.example.com`: lowercase, with at least one dot and no " +
					"trailing dot, as the server stores it.",
				Validators:    []validator.String{statusPageDomainValidator{}},
				PlanModifiers: replace,
			},
			"txt_name": schema.StringAttribute{
				Computed:      true,
				Description:   "Name of the DNS TXT record that proves ownership: `_o2-verify.{domain}`. Null with built-in TLS.",
				PlanModifiers: keep,
			},
			"txt_value": schema.StringAttribute{
				Computed: true,
				Description: "Value of the DNS TXT record that proves ownership. The server stops returning it " +
					"once the domain is verified; the provider keeps the value it was given. Null with built-in TLS.",
				PlanModifiers: keep,
			},
			"verification_state": schema.StringAttribute{
				Computed:    true,
				Description: "`pending`, `verified` or `failed`, as of the last refresh.",
			},
			"verification_failure_reason": schema.StringAttribute{
				Computed: true,
				Description: "Why the last check failed: `record_missing`, `value_mismatch` or " +
					"`dns_resolution_failed`. Null unless `verification_state` is `failed`.",
			},
			"verified_at": schema.StringAttribute{
				Computed: true,
				Description: "When the server last found the TXT record, in RFC 3339. Null until it first " +
					"does. A verified domain whose record later disappears goes back to `failed`.",
			},
			"last_checked_at": schema.StringAttribute{
				Computed:    true,
				Description: "When the server last checked the TXT record, in RFC 3339. Null until the first check.",
			},
		},
	}
}

func (r *StatusPageDomainResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

func (r *StatusPageDomainResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan StatusPageDomainResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	pageID := plan.StatusPageID.ValueString()
	created, err := r.client.CreateStatusPageDomain(ctx, org, pageID, plan.Domain.ValueString())
	if err != nil {
		summary, detail := statusPageErrorDiag("claiming", "custom domain", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.DomainID = types.StringValue(created.ID)
	plan.ID = types.StringValue(org + "/" + pageID + "/" + created.ID)
	plan.TxtName = types.StringValue(created.TxtName)
	plan.TxtValue = types.StringValue(created.TxtValue)

	d, err := r.client.GetStatusPageDomain(ctx, org, pageID, created.ID)
	if err == nil && d == nil {
		err = fmt.Errorf("custom domain %q was not found on status page %q after being created", created.ID, pageID)
	}
	if err != nil {
		summary, detail := statusPageErrorDiag("reading", "custom domain", err)
		resp.Diagnostics.AddError(summary, detail)
		// Record the claim, so Terraform taints and replaces it rather than
		// leaving it untracked on the server.
		plan.VerificationState = types.StringNull()
		plan.VerificationFailureReason = types.StringNull()
		plan.VerifiedAt = types.StringNull()
		plan.LastCheckedAt = types.StringNull()
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	applyStatusPageDomainToModel(d, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *StatusPageDomainResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state StatusPageDomainResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	d, err := r.client.GetStatusPageDomain(ctx, org, state.StatusPageID.ValueString(), state.DomainID.ValueString())
	if err != nil {
		summary, detail := statusPageErrorDiag("reading", "custom domain", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if d == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	applyStatusPageDomainToModel(d, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never called: every argument requires replacement.
func (r *StatusPageDomainResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.State.Raw = req.Plan.Raw
}

func (r *StatusPageDomainResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state StatusPageDomainResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteStatusPageDomain(ctx, org, state.DomainID.ValueString()); err != nil {
		summary, detail := statusPageErrorDiag("releasing", "custom domain", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *StatusPageDomainResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	var org, pageID, id string
	switch len(parts) {
	case 3:
		org, pageID, id = parts[0], parts[1], parts[2]
	case 2:
		org, pageID, id = r.client.DefaultOrgID(), parts[0], parts[1]
	}
	if org == "" || pageID == "" || id == "" {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{status_page_id}/{domain_id}`, or `{status_page_id}/{domain_id}` for "+
				"the provider's organization.")
		return
	}
	d, err := r.client.GetStatusPageDomain(ctx, org, pageID, id)
	if err != nil {
		summary, detail := statusPageErrorDiag("importing", "custom domain", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if d == nil {
		resp.Diagnostics.AddError("Custom domain not found",
			fmt.Sprintf("Custom domain %q not found on status page %q in org %q.", id, pageID, org))
		return
	}
	state := StatusPageDomainResourceModel{
		ID:           types.StringValue(org + "/" + pageID + "/" + id),
		DomainID:     types.StringValue(id),
		OrgID:        types.StringValue(org),
		StatusPageID: types.StringValue(pageID),
		TxtName:      types.StringValue("_o2-verify." + d.Domain),
		TxtValue:     types.StringNull(),
	}
	applyStatusPageDomainToModel(d, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// applyStatusPageDomainToModel writes a domain as read into m. The TXT
// record is only returned while the domain is unverified; otherwise m keeps
// what it has.
func applyStatusPageDomainToModel(d *StatusPageDomainAPI, m *StatusPageDomainResourceModel) {
	m.DomainID = types.StringValue(d.ID)
	m.Domain = types.StringValue(d.Domain)
	if d.TxtName != nil {
		m.TxtName = types.StringValue(*d.TxtName)
	}
	if d.VerificationToken != nil {
		m.TxtValue = types.StringValue(*d.VerificationToken)
	}
	m.VerificationState = types.StringValue(statusPageDomainCodeName(statusPageDomainStates, d.VerificationState))
	m.VerificationFailureReason = types.StringNull()
	if d.VerificationFailureReason != nil {
		m.VerificationFailureReason = types.StringValue(
			statusPageDomainCodeName(statusPageDomainFailures, *d.VerificationFailureReason))
	}
	m.VerifiedAt = statusPageDomainTime(d.VerifiedAt)
	m.LastCheckedAt = statusPageDomainTime(d.LastCheckedAt)
}

func statusPageDomainCodeName(names []string, code int64) string {
	if code >= 0 && int(code) < len(names) {
		return names[code]
	}
	return fmt.Sprintf("%d", code)
}

func statusPageDomainTime(micros *int64) types.String {
	if micros == nil {
		return types.StringNull()
	}
	return types.StringValue(time.UnixMicro(*micros).UTC().Format(time.RFC3339))
}

// statusPageDomainValidator accepts a host name in the form the server
// stores it: lowercase, no trailing dot, at least two labels of letters,
// digits and hyphens, at most 253 characters.
type statusPageDomainValidator struct{}

func (statusPageDomainValidator) Description(context.Context) string {
	return "must be a lowercase host name with at least one dot and no trailing dot"
}

func (v statusPageDomainValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (statusPageDomainValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !knownAndSet(req.ConfigValue) {
		return
	}
	s := req.ConfigValue.ValueString()
	normalized := strings.ToLower(strings.TrimRight(strings.TrimSpace(s), "."))
	if s != normalized {
		resp.Diagnostics.AddAttributeError(req.Path, "Domain not in stored form",
			fmt.Sprintf("The server stores %q as %q; write it that way.", s, normalized))
		return
	}
	if msg := statusPageDomainProblem(s); msg != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid domain", fmt.Sprintf("%q %s.", s, msg))
	}
}

// statusPageDomainProblem says what the server would reject in a
// normalized domain, or "" when it accepts it.
func statusPageDomainProblem(d string) string {
	switch {
	case d == "":
		return "is empty"
	case len(d) > 253:
		return "is longer than 253 characters"
	case !strings.Contains(d, "."):
		return "needs at least one dot, as in status.example.com"
	}
	for _, label := range strings.Split(d, ".") {
		if label == "" {
			return "has an empty label (two dots in a row)"
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return fmt.Sprintf("has the character %q; only letters, digits, hyphens and dots are allowed", c)
			}
		}
	}
	return ""
}
