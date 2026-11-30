package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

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
	_ resource.Resource                = &StreamPatternAssociationResource{}
	_ resource.ResourceWithConfigure   = &StreamPatternAssociationResource{}
	_ resource.ResourceWithImportState = &StreamPatternAssociationResource{}
)

// The values the server's strict parse accepts on a write (v1.2.0,
// src/infra/src/table/re_pattern_stream_map.rs). They are case-sensitive.
var (
	patternAssociationPolicies = []string{"Redact", "Hash", "DropField", "Detect"}
	patternAssociationApplyAt  = []string{"AtIngestion", "AtSearch", "Both"}
	// The settings endpoint refuses enrichment_tables and index, and the
	// provider's stream resource has no other types with fields to redact.
	patternAssociationStreamTypes = []string{"logs", "metrics", "traces"}
)

// NewStreamPatternAssociationResource returns a factory for
// openobserve_stream_pattern_association.
func NewStreamPatternAssociationResource() resource.Resource {
	return &StreamPatternAssociationResource{}
}

// StreamPatternAssociationResource applies one regex pattern to one field of
// a stream.
type StreamPatternAssociationResource struct {
	client *Client
}

// StreamPatternAssociationResourceModel is the Terraform state of an
// association.
type StreamPatternAssociationResourceModel struct {
	ID          types.String `tfsdk:"id"`
	OrgID       types.String `tfsdk:"org_id"`
	StreamName  types.String `tfsdk:"stream_name"`
	StreamType  types.String `tfsdk:"stream_type"`
	Field       types.String `tfsdk:"field"`
	PatternID   types.String `tfsdk:"pattern_id"`
	Policy      types.String `tfsdk:"policy"`
	ApplyAt     types.String `tfsdk:"apply_at"`
	PatternName types.String `tfsdk:"pattern_name"`
}

func (r *StreamPatternAssociationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_stream_pattern_association"
}

func (r *StreamPatternAssociationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Applies an `openobserve_regex_pattern` to one field of a stream, so matching text is " +
			"redacted, hashed, dropped or counted at ingestion, at search, or both (sensitive data " +
			"redaction).\n\n" +
			"**Requires OpenObserve Enterprise** (tested against v1.2.0).\n\n" +
			"Each resource owns one (stream, field, pattern) association, and leaves every other association " +
			"of the stream alone, including ones made in the UI. The stream must exist: create it with " +
			"`openobserve_stream`, or ingest data into it first. Changing `policy` or `apply_at` updates the " +
			"association in place; anything else replaces it. Destroying the resource removes the " +
			"association; deleting the stream removes all of its associations.\n\n" +
			"Write the association after any `openobserve_stream` of the same stream, by setting " +
			"`stream_name` from that resource, because both update the stream's settings and the server " +
			"does not merge concurrent updates.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true,
				Description: "Resource ID in the format " +
					"`{org_id}/{stream_type}/{stream_name}/{field}/{pattern_id}`.",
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
			"stream_name": schema.StringAttribute{
				Required:      true,
				Description:   "Name of the stream whose field the pattern applies to. The stream must exist.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"stream_type": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString("logs"),
				Description:   "Stream type: `logs` (default), `metrics` or `traces`.",
				Validators:    []validator.String{stringvalidator.OneOf(patternAssociationStreamTypes...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"field": schema.StringAttribute{
				Required: true,
				Description: "Field of the stream the pattern scans, as it appears in the stream's schema. The " +
					"server does not check that the field exists.",
				Validators:    []validator.String{stringvalidator.LengthBetween(1, 1024)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"pattern_id": schema.StringAttribute{
				Required:      true,
				Description:   "ID of the regex pattern to apply: the `pattern_id` of an `openobserve_regex_pattern`.",
				Validators:    []validator.String{stringvalidator.LengthAtLeast(1)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"policy": schema.StringAttribute{
				Required: true,
				Description: "What happens to matching text: `Redact` (replaced with `[REDACTED]`), `Hash` " +
					"(replaced with a hash), `DropField` (the whole field is dropped) or `Detect` (counted only, " +
					"nothing changed; the server must run with `ZO_SDR_DETECT_POLICY_ENABLED=true`). " +
					"Case-sensitive.",
				Validators: []validator.String{stringvalidator.OneOf(patternAssociationPolicies...)},
			},
			"apply_at": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("AtIngestion"),
				Description: "When the policy applies: `AtIngestion` (default; stored data is changed), " +
					"`AtSearch` (stored data is kept and results are changed) or `Both`. Case-sensitive.",
				Validators: []validator.String{stringvalidator.OneOf(patternAssociationApplyAt...)},
			},
			"pattern_name": schema.StringAttribute{
				Computed:      true,
				Description:   "Name of the applied pattern, as the server reports it.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *StreamPatternAssociationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

func patternAssociationResourceID(org, streamType, stream, field, patternID string) string {
	return strings.Join([]string{org, streamType, stream, field, patternID}, "/")
}

func patternAssociationFromModel(m *StreamPatternAssociationResourceModel) PatternAssociationAPI {
	return PatternAssociationAPI{
		Field:     m.Field.ValueString(),
		PatternID: m.PatternID.ValueString(),
		Policy:    m.Policy.ValueString(),
		ApplyAt:   m.ApplyAt.ValueString(),
	}
}

func findPatternAssociation(list []PatternAssociationAPI, field, patternID string) *PatternAssociationAPI {
	for i := range list {
		if list[i].Field == field && list[i].PatternID == patternID {
			return &list[i]
		}
	}
	return nil
}

func (m *StreamPatternAssociationResourceModel) streamLabel() string {
	return fmt.Sprintf("%s stream %q", m.StreamType.ValueString(), m.StreamName.ValueString())
}

// lookup reads the association from the stream. found reports whether the
// stream itself exists.
func (r *StreamPatternAssociationResource) lookup(ctx context.Context, org string, m *StreamPatternAssociationResourceModel) (assoc *PatternAssociationAPI, streamFound bool, err error) {
	list, found, err := r.client.GetStreamPatternAssociations(ctx, org, m.StreamType.ValueString(), m.StreamName.ValueString())
	if err != nil || !found {
		return nil, found, err
	}
	return findPatternAssociation(list, m.Field.ValueString(), m.PatternID.ValueString()), true, nil
}

// lookupSettled is lookup for an association that should be there: while the
// stream exists, does not report it, and its pattern is still stored, it
// reads again until settle runs out. The schema endpoint answers from the
// node's own association map, which on a cluster can lag behind a write
// another node handled. With want set, it also reads again while the
// association it finds is not the one want accepts, such as the old policy
// still held by a node that has not seen an update yet.
func (r *StreamPatternAssociationResource) lookupSettled(ctx context.Context, org string, m *StreamPatternAssociationResourceModel, settle time.Duration, want func(*PatternAssociationAPI) bool) (*PatternAssociationAPI, bool, error) {
	deadline := time.Now().Add(settle)
	for {
		got, streamFound, err := r.lookup(ctx, org, m)
		if err != nil || !streamFound || time.Now().After(deadline) {
			return got, streamFound, err
		}
		if got != nil {
			if want == nil || want(got) {
				return got, streamFound, nil
			}
		} else {
			stored, lerr := r.client.StoredRegexPattern(ctx, org, m.PatternID.ValueString())
			if lerr != nil || stored == nil {
				return got, streamFound, nil
			}
		}
		select {
		case <-ctx.Done():
			return got, streamFound, nil
		case <-time.After(regexPatternPoll):
		}
	}
}

// patternAssociationWriteDiag explains an error from the settings endpoint.
func patternAssociationWriteDiag(action string, m *StreamPatternAssociationResourceModel, err error) (string, string) {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.StatusCode == http.StatusNotFound:
			return "Stream not found",
				fmt.Sprintf("The %s does not exist. Create it with `openobserve_stream` (and set `stream_name` "+
					"from that resource so it is created first), or ingest data into it.\n\n%s",
					m.streamLabel(), err.Error())
		case apiErr.StatusCode == http.StatusBadRequest && strings.Contains(apiErr.Body, "ZO_SDR_DETECT_POLICY_ENABLED"):
			return "The Detect policy is disabled on this server",
				"The server only accepts `policy = \"Detect\"` when it runs with " +
					"ZO_SDR_DETECT_POLICY_ENABLED=true. Enable it, or pick another policy.\n\n" + err.Error()
		case isAssociationPatternNotFound(err):
			return "Regex pattern not found",
				fmt.Sprintf("No regex pattern with ID %q exists. Set `pattern_id` from an "+
					"`openobserve_regex_pattern` resource's `pattern_id`.\n\n%s", m.PatternID.ValueString(), err.Error())
		}
	}
	return regexPatternErrorDiag(action, "stream pattern association", err)
}

func (r *StreamPatternAssociationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan StreamPatternAssociationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.OrgID = types.StringValue(org)

	existing, streamFound, err := r.lookup(ctx, org, &plan)
	if err != nil {
		summary, detail := regexPatternErrorDiag("reading", "stream", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if !streamFound {
		resp.Diagnostics.AddError("Stream not found",
			fmt.Sprintf("The %s does not exist in org %q. Create it with `openobserve_stream` (and set "+
				"`stream_name` from that resource so it is created first), or ingest data into it.",
				plan.streamLabel(), org))
		return
	}
	id := patternAssociationResourceID(org, plan.StreamType.ValueString(), plan.StreamName.ValueString(),
		plan.Field.ValueString(), plan.PatternID.ValueString())
	if existing != nil {
		// It was made outside this resource. Adopting it silently would hide
		// that; an import makes the takeover explicit.
		resp.Diagnostics.AddError("Pattern association already exists",
			fmt.Sprintf("Pattern %q is already applied to field %q of the %s (policy %s, %s). Import it "+
				"with `terraform import <address> %s`, or remove it in the UI first.",
				plan.PatternID.ValueString(), plan.Field.ValueString(), plan.streamLabel(),
				existing.Policy, existing.ApplyAt, id))
		return
	}

	if err := r.client.UpdateStreamPatternAssociations(ctx, org, plan.StreamType.ValueString(),
		plan.StreamName.ValueString(), plan.PatternID.ValueString(), []PatternAssociationAPI{patternAssociationFromModel(&plan)}, nil); err != nil {
		summary, detail := patternAssociationWriteDiag("creating", &plan, err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.ID = types.StringValue(id)
	// A stale read-back is a warning here: the association is stored with
	// the planned values, and failing would taint it, so the next apply
	// would remove it and add it again, leaving a gap in its redaction.
	r.refresh(ctx, org, &plan, true, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// refresh reads the association back after a write, until it reports the
// planned policy and apply_at. An association the server accepted but does
// not report is an error: an open-source server accepts the settings update
// and ignores pattern associations. So is one that keeps another policy or
// apply_at for the whole wait, or with staleIsWarning a warning, and m keeps
// the planned values the server stored.
func (r *StreamPatternAssociationResource) refresh(ctx context.Context, org string, m *StreamPatternAssociationResourceModel, staleIsWarning bool, diags *diag.Diagnostics) {
	policy, applyAt := m.Policy.ValueString(), m.ApplyAt.ValueString()
	matches := func(a *PatternAssociationAPI) bool { return a.Policy == policy && a.ApplyAt == applyAt }
	got, _, err := r.lookupSettled(ctx, org, m, regexPatternSettle, matches)
	if err != nil {
		summary, detail := regexPatternErrorDiag("reading", "stream pattern association", err)
		diags.AddError(summary, detail)
		return
	}
	if got == nil {
		diags.AddError("Pattern association not kept by the server",
			fmt.Sprintf("OpenObserve accepted the association of pattern %q with field %q of the %s, but the "+
				"stream does not report it. Pattern associations need OpenObserve Enterprise; an open-source "+
				"server accepts the settings update and ignores them. On an Enterprise cluster, the node that "+
				"answered may not have caught up yet, in which case the association does exist: the next apply "+
				"reports it as already existing and gives the ID to import it with.",
				m.PatternID.ValueString(), m.Field.ValueString(), m.streamLabel()))
		return
	}
	if !matches(got) {
		m.PatternName = types.StringValue(got.PatternName)
		summary := "Pattern association does not read back as planned"
		detail := fmt.Sprintf("OpenObserve accepted policy %s, %s for pattern %q on field %q of the %s, but after "+
			"waiting %s the node that answered still reports policy %s, %s: on a cluster, it has not applied "+
			"the change yet.", policy, applyAt, m.PatternID.ValueString(), m.Field.ValueString(), m.streamLabel(),
			regexPatternSettle, got.Policy, got.ApplyAt)
		if staleIsWarning {
			diags.AddWarning(summary, detail+" The association is stored with the planned values and recorded "+
				"in state; the next refresh shows whether every node has caught up.")
			return
		}
		diags.AddError(summary, detail+" Run `terraform apply` again once the cluster has caught up.")
		return
	}
	applyPatternAssociationToModel(got, m)
}

func applyPatternAssociationToModel(a *PatternAssociationAPI, m *StreamPatternAssociationResourceModel) {
	m.Policy = types.StringValue(a.Policy)
	m.ApplyAt = types.StringValue(a.ApplyAt)
	m.PatternName = types.StringValue(a.PatternName)
}

func (r *StreamPatternAssociationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state StreamPatternAssociationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	got, _, err := r.lookupSettled(ctx, org, &state, regexPatternReadSettle, nil)
	if err != nil {
		summary, detail := regexPatternErrorDiag("reading", "stream pattern association", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if got == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.OrgID = types.StringValue(org)
	state.ID = types.StringValue(patternAssociationResourceID(org, state.StreamType.ValueString(),
		state.StreamName.ValueString(), state.Field.ValueString(), state.PatternID.ValueString()))
	applyPatternAssociationToModel(got, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *StreamPatternAssociationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state StreamPatternAssociationResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// The server reads an edit as the old association removed and the new one
	// added in the same update; an add alone would store a second row.
	if err := r.client.UpdateStreamPatternAssociations(ctx, org, plan.StreamType.ValueString(), plan.StreamName.ValueString(), plan.PatternID.ValueString(),
		[]PatternAssociationAPI{patternAssociationFromModel(&plan)},
		[]PatternAssociationAPI{patternAssociationFromModel(&state)}); err != nil {
		summary, detail := patternAssociationWriteDiag("updating", &plan, err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ID = types.StringValue(patternAssociationResourceID(org, plan.StreamType.ValueString(),
		plan.StreamName.ValueString(), plan.Field.ValueString(), plan.PatternID.ValueString()))
	r.refresh(ctx, org, &plan, false, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *StreamPatternAssociationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state StreamPatternAssociationResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	err := r.client.UpdateStreamPatternAssociations(ctx, org, state.StreamType.ValueString(), state.StreamName.ValueString(), state.PatternID.ValueString(),
		nil, []PatternAssociationAPI{patternAssociationFromModel(&state)})
	if err == nil {
		return
	}
	// A deleted stream took its associations with it.
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return
	}
	// A pattern can only be deleted once it has no associations, so one that
	// is gone from the database leaves nothing to remove. One that is still
	// stored is only unknown to a lagging registry, and the error stands.
	if isAssociationPatternNotFound(err) {
		if stored, lerr := r.client.StoredRegexPattern(ctx, org, state.PatternID.ValueString()); lerr == nil && stored == nil {
			return
		}
	}
	summary, detail := patternAssociationWriteDiag("deleting", &state, err)
	resp.Diagnostics.AddError(summary, detail)
}

// ImportState accepts `{org_id}/{stream_type}/{stream_name}/{field}/{pattern_id}`,
// or the same without `{org_id}/` for the provider's organization.
func (r *StreamPatternAssociationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, "/")
	if len(parts) == 4 {
		parts = append([]string{r.client.DefaultOrgID()}, parts...)
	}
	valid := len(parts) == 5
	for _, p := range parts {
		valid = valid && p != ""
	}
	if !valid {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{stream_type}/{stream_name}/{field}/{pattern_id}`, or "+
				"`{stream_type}/{stream_name}/{field}/{pattern_id}` for the provider's organization, for "+
				"example `default/logs/app/message/7533183168287866880`.")
		return
	}
	state := StreamPatternAssociationResourceModel{
		OrgID:      types.StringValue(parts[0]),
		StreamType: types.StringValue(parts[1]),
		StreamName: types.StringValue(parts[2]),
		Field:      types.StringValue(parts[3]),
		PatternID:  types.StringValue(parts[4]),
	}
	got, streamFound, err := r.lookup(ctx, parts[0], &state)
	if err != nil {
		summary, detail := regexPatternErrorDiag("importing", "stream pattern association", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if got == nil {
		what := "has no association of pattern " + parts[4] + " with field " + parts[3]
		if !streamFound {
			what = "does not exist"
		}
		resp.Diagnostics.AddError("Pattern association not found",
			fmt.Sprintf("The %s in org %q %s.", state.streamLabel(), parts[0], what))
		return
	}
	state.ID = types.StringValue(patternAssociationResourceID(parts[0], parts[1], parts[2], parts[3], parts[4]))
	applyPatternAssociationToModel(got, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
