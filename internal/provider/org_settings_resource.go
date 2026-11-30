package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                = &OrgSettingsResource{}
	_ resource.ResourceWithConfigure   = &OrgSettingsResource{}
	_ resource.ResourceWithImportState = &OrgSettingsResource{}
)

// The server's limits on org settings (request/organization/settings.rs).
const (
	orgSettingsMinSeriesPerQuery = 1_000
	orgSettingsMaxSeriesPerQuery = 1_000_000
	orgSettingsMaxCrossLinkName  = 256
	orgSettingsMaxU32            = 4294967295
)

var orgSettingsCrossLinkAttrTypes = map[string]attr.Type{
	"name":   types.StringType,
	"url":    types.StringType,
	"fields": types.ListType{ElemType: types.StringType},
}

// NewOrgSettingsResource returns a factory for openobserve_org_settings.
func NewOrgSettingsResource() resource.Resource {
	return &OrgSettingsResource{}
}

// OrgSettingsResource manages an organization's settings.
type OrgSettingsResource struct {
	client *Client
	// readBackDelay overrides orgSettingsReadBackDelay, for tests.
	readBackDelay time.Duration
}

// OrgSettingsResourceModel holds the Terraform state of an org's settings.
type OrgSettingsResourceModel struct {
	ID                          types.String `tfsdk:"id"`
	OrgID                       types.String `tfsdk:"org_id"`
	ScrapeInterval              types.Int64  `tfsdk:"scrape_interval"`
	TraceIDFieldName            types.String `tfsdk:"trace_id_field_name"`
	SpanIDFieldName             types.String `tfsdk:"span_id_field_name"`
	ToggleIngestionLogs         types.Bool   `tfsdk:"toggle_ingestion_logs"`
	EnableStreamingSearch       types.Bool   `tfsdk:"enable_streaming_search"`
	LightModeThemeColor         types.String `tfsdk:"light_mode_theme_color"`
	DarkModeThemeColor          types.String `tfsdk:"dark_mode_theme_color"`
	MaxSeriesPerQuery           types.Int64  `tfsdk:"max_series_per_query"`
	UsageStreamEnabled          types.Bool   `tfsdk:"usage_stream_enabled"`
	RedInsightsEnabled          types.Bool   `tfsdk:"red_insights_enabled"`
	AIRCAThreadToolOutput       types.Bool   `tfsdk:"ai_rca_thread_tool_output"`
	ClaimParserFunction         types.String `tfsdk:"claim_parser_function"`
	CrossLinks                  types.List   `tfsdk:"cross_links"`
	StreamingAggregationEnabled types.Bool   `tfsdk:"streaming_aggregation_enabled"`
	MinAutoRefreshInterval      types.Int64  `tfsdk:"min_auto_refresh_interval"`
}

// OrgSettingsCrossLinkModel is one cross_links element.
type OrgSettingsCrossLinkModel struct {
	Name   types.String `tfsdk:"name"`
	URL    types.String `tfsdk:"url"`
	Fields types.List   `tfsdk:"fields"`
}

func (r *OrgSettingsResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_org_settings"
}

func orgSettingsString(desc string, validators ...validator.String) schema.StringAttribute {
	return schema.StringAttribute{
		Optional: true, Computed: true,
		Description:   desc,
		Validators:    validators,
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

func orgSettingsBool(desc string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional: true, Computed: true,
		Description:   desc,
		PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
	}
}

func (r *OrgSettingsResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an organization's settings: trace field names, scrape interval, query limits, " +
			"ingestion and streaming toggles, theme colors and cross links. Works on open-source and " +
			"Enterprise servers.\n\n" +
			"Every organization has exactly one set of settings, so this resource adopts it. The server " +
			"merges each write into what it holds, and so does this resource: only the attributes set in the " +
			"configuration are written, and every other setting keeps its current value, which is read into " +
			"state. **Removing an attribute from the configuration stops managing it and leaves the server's " +
			"value as it is**; set it explicitly to change it back. `light_mode_theme_color`, " +
			"`dark_mode_theme_color` and `max_series_per_query` cannot be unset on the server once set.\n\n" +
			"Destroying the resource only removes it from state and changes nothing on the server: the " +
			"server has no way to reset the settings, and several of their defaults come from the server's " +
			"own environment (`ZO_DEFAULT_SCRAPE_INTERVAL`, the default theme colors). Until something " +
			"is written to an organization's settings, the server does not store them and they follow its " +
			"environment; the first write stores every setting, those included, and from then on they keep " +
			"the stored value.\n\n" +
			"`streaming_aggregation_enabled` and `min_auto_refresh_interval` are read-only: OpenObserve " +
			"v1.2.0 ignores them on write. They come from the server's environment until the first write " +
			"stores them as they were then.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The organization identifier, as there is one set of settings per organization.",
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
			"scrape_interval": schema.Int64Attribute{
				Optional: true, Computed: true,
				Description: "Prometheus scrape interval, in seconds, used to align metrics queries; ideally the " +
					"same as the scrape interval of what sends the metrics. At least 1.",
				Validators:    []validator.Int64{int64validator.Between(1, orgSettingsMaxU32)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"trace_id_field_name": orgSettingsString(
				"Name of the field holding the trace ID in logs, used to link logs to traces. The server "+
					"default is `trace_id`.",
				stringvalidator.LengthAtLeast(1)),
			"span_id_field_name": orgSettingsString(
				"Name of the field holding the span ID in logs. The server default is `span_id`.",
				stringvalidator.LengthAtLeast(1)),
			"toggle_ingestion_logs": orgSettingsBool("Show the ingestion logs toggle in the UI. The server default is `false`."),
			"enable_streaming_search": orgSettingsBool(
				"Stream search results to the UI as they arrive. The server default is `false`."),
			"light_mode_theme_color": orgSettingsString(
				"Accent color of the UI's light theme, such as `#3F7994`. Cannot be unset once set."),
			"dark_mode_theme_color": orgSettingsString(
				"Accent color of the UI's dark theme, such as `#5B9BD5`. Cannot be unset once set."),
			"max_series_per_query": schema.Int64Attribute{
				Optional: true, Computed: true,
				Description: "Most series a metrics query may return, from 1000 to 1000000. Unset on the server " +
					"means the server-wide limit applies. Cannot be unset once set.",
				Validators:    []validator.Int64{int64validator.Between(orgSettingsMinSeriesPerQuery, orgSettingsMaxSeriesPerQuery)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"usage_stream_enabled": orgSettingsBool(
				"Write the organization's own usage data to its `usage` stream, which the Usage page charts. " +
					"The server default is `false`."),
			"red_insights_enabled": orgSettingsBool(
				"Show RED (rate, errors, duration) insights for services. The server default is `false`."),
			"ai_rca_thread_tool_output": orgSettingsBool(
				"Show raw tool input and output in incident investigation threads. The server default is `false`."),
			"claim_parser_function": orgSettingsString(
				"Enterprise only: name of the VRL function that maps SSO token claims to roles. Empty, the " +
					"server default, uses none. An open-source server does not store it, and setting it there " +
					"fails the apply."),
			"cross_links": schema.ListNestedAttribute{
				Optional: true, Computed: true,
				Description: "Links shown next to log records, opening another tool with values from the record, " +
					"in display order. Set it to `[]` to remove every link.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							Required:    true,
							Description: "Name shown for the link, 1 to 256 bytes.",
							Validators:  []validator.String{stringvalidator.LengthBetween(1, orgSettingsMaxCrossLinkName)},
						},
						"url": schema.StringAttribute{
							Required: true,
							Description: "URL template, with `{field_name}` placeholders filled from the record, " +
								"such as `https://tracing.example.com/trace/{trace_id}`.",
							Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"fields": schema.ListAttribute{
							Optional:    true,
							Computed:    true,
							ElementType: types.StringType,
							Default:     listdefault.StaticValue(types.ListValueMust(types.StringType, nil)),
							Description: "Fields of which at least one must be in a record for the link to show. " +
								"Empty, the default, always shows it.",
							Validators: []validator.List{listvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1))},
						},
					},
				},
			},
			"streaming_aggregation_enabled": schema.BoolAttribute{
				Computed: true,
				Description: "Whether streaming aggregation is on. Read-only: OpenObserve v1.2.0 takes it from " +
					"its environment and ignores writes.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"min_auto_refresh_interval": schema.Int64Attribute{
				Computed: true,
				Description: "Shortest dashboard auto-refresh interval, in seconds. Read-only: OpenObserve " +
					"v1.2.0 takes it from its environment (`ZO_MIN_AUTO_REFRESH_INTERVAL`) and ignores writes.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *OrgSettingsResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c := configureResourceClient(req, resp); c != nil {
		r.client = c
	}
}

func (r *OrgSettingsResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config OrgSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, org, &plan, &config, "setting", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *OrgSettingsResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state OrgSettingsResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	got, err := r.client.GetOrgSettings(ctx, org)
	if err != nil {
		resp.Diagnostics.AddError("Error reading organization settings", orgSettingsErrorDetail(org, err))
		return
	}
	applyOrgSettingsToModel(ctx, org, got, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *OrgSettingsResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, config OrgSettingsResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, org, &plan, &config, "updating", &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete only forgets the settings. The server cannot reset them, some cannot
// be unset at all, and several defaults come from the server's environment.
func (r *OrgSettingsResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
}

func (r *OrgSettingsResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org := req.ID
	if org == "" || strings.Contains(org, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be the organization identifier, such as `default`.")
		return
	}
	got, err := r.client.GetOrgSettings(ctx, org)
	if err != nil {
		resp.Diagnostics.AddError("Error importing organization settings", orgSettingsErrorDetail(org, err))
		return
	}
	state := OrgSettingsResourceModel{CrossLinks: types.ListNull(types.ObjectType{AttrTypes: orgSettingsCrossLinkAttrTypes})}
	applyOrgSettingsToModel(ctx, org, got, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func orgSettingsErrorDetail(org string, err error) string {
	if isForbiddenOrgSettings(err) {
		return fmt.Sprintf("OpenObserve answered 403 for org %q. The provider's user needs permission to "+
			"manage the organization's settings (an admin of the organization).\n\n%s", org, err.Error())
	}
	return err.Error()
}

func isForbiddenOrgSettings(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

// write sends the configured attributes, reads the settings back, and checks
// that the server kept every value it was sent.
func (r *OrgSettingsResource) write(ctx context.Context, org string, plan, config *OrgSettingsResourceModel, action string, diags *diag.Diagnostics) {
	body := orgSettingsFromConfig(ctx, config, diags)
	if diags.HasError() {
		return
	}
	// The server refuses a write with nothing in it.
	if !reflect.DeepEqual(body, OrgSettingsAPI{}) {
		if err := r.client.UpdateOrgSettings(ctx, org, body); err != nil {
			var apiErr *apiError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest &&
				strings.Contains(apiErr.Body, "No valid field found") {
				// An open-source server compiles claim_parser_function out of
				// the write, so a body holding only that has nothing it applies.
				diags.AddError("OpenObserve applied none of the organization settings",
					"The server found no setting it supports in the write. claim_parser_function needs "+
						"OpenObserve Enterprise; remove it from the configuration on an open-source server.\n\n"+
						err.Error())
				return
			}
			diags.AddError("Error "+action+" organization settings", orgSettingsErrorDetail(org, err))
			return
		}
	}
	// Each node serves the settings from its own cache and learns of a write
	// made through another node shortly after, so a read-back that disagrees
	// is retried before it is taken as a dropped setting.
	var got *OrgSettingsAPI
	var ignored []string
	for attempt := 0; ; attempt++ {
		var err error
		got, err = r.client.GetOrgSettings(ctx, org)
		if err != nil {
			diags.AddError("Error reading organization settings", orgSettingsErrorDetail(org, err))
			return
		}
		ignored = orgSettingsIgnored(body, got)
		if len(ignored) == 0 || attempt >= orgSettingsReadBackRetries {
			break
		}
		select {
		case <-ctx.Done():
			diags.AddError("Error reading organization settings", ctx.Err().Error())
			return
		case <-time.After(r.readBackWait()):
		}
	}
	if len(ignored) > 0 {
		diags.AddError("OpenObserve did not keep some organization settings",
			fmt.Sprintf("The server accepted the write but still reads back other values for: %s. A setting "+
				"the server's edition or version does not support (claim_parser_function needs Enterprise) is "+
				"accepted and dropped; remove those attributes from the configuration. On a cluster, a node "+
				"that has not yet seen the write can also answer with the old values; run the apply again.",
				strings.Join(ignored, ", ")))
		return
	}
	applyOrgSettingsToModel(ctx, org, got, plan, diags)
}

// How long the read-back after a write waits for the settings to show up.
const (
	orgSettingsReadBackRetries = 5
	orgSettingsReadBackDelay   = 400 * time.Millisecond
)

func (r *OrgSettingsResource) readBackWait() time.Duration {
	if r.readBackDelay > 0 {
		return r.readBackDelay
	}
	return orgSettingsReadBackDelay
}

// orgSettingsIgnored names the fields of sent that the server holds with
// another value.
func orgSettingsIgnored(sent OrgSettingsAPI, got *OrgSettingsAPI) []string {
	var out []string
	check := func(name string, want, have any) {
		w := reflect.ValueOf(want)
		if w.IsNil() {
			return
		}
		h := reflect.ValueOf(have)
		if h.IsNil() || !reflect.DeepEqual(w.Elem().Interface(), h.Elem().Interface()) {
			out = append(out, name)
		}
	}
	check("scrape_interval", sent.ScrapeInterval, got.ScrapeInterval)
	check("trace_id_field_name", sent.TraceIDFieldName, got.TraceIDFieldName)
	check("span_id_field_name", sent.SpanIDFieldName, got.SpanIDFieldName)
	check("toggle_ingestion_logs", sent.ToggleIngestionLogs, got.ToggleIngestionLogs)
	check("enable_streaming_search", sent.EnableStreamingSearch, got.EnableStreamingSearch)
	check("light_mode_theme_color", sent.LightModeThemeColor, got.LightModeThemeColor)
	check("dark_mode_theme_color", sent.DarkModeThemeColor, got.DarkModeThemeColor)
	check("max_series_per_query", sent.MaxSeriesPerQuery, got.MaxSeriesPerQuery)
	check("usage_stream_enabled", sent.UsageStreamEnabled, got.UsageStreamEnabled)
	check("red_insights_enabled", sent.RedInsightsEnabled, got.RedInsightsEnabled)
	check("ai_rca_thread_tool_output", sent.AIRCAThreadToolOutput, got.AIRCAThreadToolOutput)
	check("claim_parser_function", sent.ClaimParserFunction, got.ClaimParserFunction)
	if sent.CrossLinks != nil {
		if got.CrossLinks == nil || !sameOrgSettingsCrossLinks(*sent.CrossLinks, *got.CrossLinks) {
			out = append(out, "cross_links")
		}
	}
	return out
}

func sameOrgSettingsCrossLinks(a, b []OrgSettingsCrossLinkAPI) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].URL != b[i].URL || len(a[i].Fields) != len(b[i].Fields) {
			return false
		}
		for j := range a[i].Fields {
			if a[i].Fields[j].Name != b[i].Fields[j].Name {
				return false
			}
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

// orgSettingsFromConfig builds a write of the attributes the configuration
// sets. One it leaves out stays nil, so the server keeps its value.
func orgSettingsFromConfig(ctx context.Context, c *OrgSettingsResourceModel, diags *diag.Diagnostics) OrgSettingsAPI {
	out := OrgSettingsAPI{
		ScrapeInterval:        optInt64(c.ScrapeInterval),
		TraceIDFieldName:      optString(c.TraceIDFieldName),
		SpanIDFieldName:       optString(c.SpanIDFieldName),
		ToggleIngestionLogs:   optBool(c.ToggleIngestionLogs),
		EnableStreamingSearch: optBool(c.EnableStreamingSearch),
		LightModeThemeColor:   optString(c.LightModeThemeColor),
		DarkModeThemeColor:    optString(c.DarkModeThemeColor),
		MaxSeriesPerQuery:     optInt64(c.MaxSeriesPerQuery),
		UsageStreamEnabled:    optBool(c.UsageStreamEnabled),
		RedInsightsEnabled:    optBool(c.RedInsightsEnabled),
		AIRCAThreadToolOutput: optBool(c.AIRCAThreadToolOutput),
		ClaimParserFunction:   optString(c.ClaimParserFunction),
	}
	if c.CrossLinks.IsNull() || c.CrossLinks.IsUnknown() {
		return out
	}
	var links []OrgSettingsCrossLinkModel
	diags.Append(c.CrossLinks.ElementsAs(ctx, &links, false)...)
	apiLinks := make([]OrgSettingsCrossLinkAPI, 0, len(links))
	for _, l := range links {
		fields := []OrgSettingsCrossLinkFieldAPI{}
		for _, f := range stringsFromList(ctx, l.Fields, diags) {
			fields = append(fields, OrgSettingsCrossLinkFieldAPI{Name: f})
		}
		apiLinks = append(apiLinks, OrgSettingsCrossLinkAPI{
			Name:   l.Name.ValueString(),
			URL:    l.URL.ValueString(),
			Fields: fields,
		})
	}
	out.CrossLinks = &apiLinks
	return out
}

func applyOrgSettingsToModel(ctx context.Context, org string, in *OrgSettingsAPI, m *OrgSettingsResourceModel, diags *diag.Diagnostics) {
	m.ID = types.StringValue(org)
	m.OrgID = types.StringValue(org)
	m.ScrapeInterval = int64FromPtr(in.ScrapeInterval)
	m.TraceIDFieldName = stringFromPtr(in.TraceIDFieldName)
	m.SpanIDFieldName = stringFromPtr(in.SpanIDFieldName)
	m.ToggleIngestionLogs = boolFromPtr(in.ToggleIngestionLogs)
	m.EnableStreamingSearch = boolFromPtr(in.EnableStreamingSearch)
	m.LightModeThemeColor = stringFromPtr(in.LightModeThemeColor)
	m.DarkModeThemeColor = stringFromPtr(in.DarkModeThemeColor)
	m.MaxSeriesPerQuery = int64FromPtr(in.MaxSeriesPerQuery)
	m.UsageStreamEnabled = boolFromPtr(in.UsageStreamEnabled)
	m.RedInsightsEnabled = boolFromPtr(in.RedInsightsEnabled)
	m.AIRCAThreadToolOutput = boolFromPtr(in.AIRCAThreadToolOutput)
	m.ClaimParserFunction = stringFromPtr(in.ClaimParserFunction)
	m.StreamingAggregationEnabled = boolFromPtr(in.StreamingAggregationEnabled)
	m.MinAutoRefreshInterval = int64FromPtr(in.MinAutoRefreshInterval)

	links := []OrgSettingsCrossLinkAPI{}
	if in.CrossLinks != nil {
		links = *in.CrossLinks
	}
	elems := make([]attr.Value, 0, len(links))
	for _, l := range links {
		names := make([]string, 0, len(l.Fields))
		for _, f := range l.Fields {
			names = append(names, f.Name)
		}
		elems = append(elems, objectValue(orgSettingsCrossLinkAttrTypes, map[string]attr.Value{
			"name":   types.StringValue(l.Name),
			"url":    types.StringValue(l.URL),
			"fields": listFromStrings(ctx, names, diags),
		}, diags))
	}
	list, d := types.ListValue(types.ObjectType{AttrTypes: orgSettingsCrossLinkAttrTypes}, elems)
	diags.Append(d...)
	m.CrossLinks = list
}
