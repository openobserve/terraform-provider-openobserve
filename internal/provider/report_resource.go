package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
)

var (
	_ resource.Resource                   = &ReportResource{}
	_ resource.ResourceWithConfigure      = &ReportResource{}
	_ resource.ResourceWithImportState    = &ReportResource{}
	_ resource.ResourceWithValidateConfig = &ReportResource{}
	_ resource.ResourceWithModifyPlan     = &ReportResource{}
)

const (
	reportDefaultPeriod = "1w"
	// reportMaxTzOffset is the server's bound on timezone_offset, exclusive of
	// a full day either way.
	reportMaxTzOffset = 1439
)

var (
	reportFrequencyTypes = []string{"once", "hours", "days", "weeks", "months", "cron"}
	reportEmailRE        = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)

	reportFrequencyAttrTy = map[string]attr.Type{
		"type":       types.StringType,
		"interval":   types.Int64Type,
		"cron":       types.StringType,
		"align_time": types.BoolType,
	}
	reportVariableAttrTy = map[string]attr.Type{
		"key":   types.StringType,
		"value": types.StringType,
		"id":    types.StringType,
	}
	reportDashboardAttrTy = map[string]attr.Type{
		"dashboard_id":          types.StringType,
		"folder_id":             types.StringType,
		"tabs":                  types.ListType{ElemType: types.StringType},
		"period":                types.StringType,
		"from":                  types.StringType,
		"to":                    types.StringType,
		"report_type":           types.StringType,
		"email_attachment_type": types.StringType,
		"attachment_width":      types.Int64Type,
		"attachment_height":     types.Int64Type,
		"variable":              types.ListType{ElemType: types.ObjectType{AttrTypes: reportVariableAttrTy}},
	}
)

// NewReportResource returns a factory for the openobserve_report resource.
func NewReportResource() resource.Resource {
	return &ReportResource{}
}

// ReportResource manages a scheduled dashboard report.
type ReportResource struct {
	client *Client
}

// ReportResourceModel holds the Terraform state for a report.
type ReportResourceModel struct {
	ID             types.String `tfsdk:"id"`
	ReportID       types.String `tfsdk:"report_id"`
	OrgID          types.String `tfsdk:"org_id"`
	FolderID       types.String `tfsdk:"folder_id"`
	Name           types.String `tfsdk:"name"`
	Title          types.String `tfsdk:"title"`
	Description    types.String `tfsdk:"description"`
	Message        types.String `tfsdk:"message"`
	Enabled        types.Bool   `tfsdk:"enabled"`
	ImagePreview   types.Bool   `tfsdk:"image_preview"`
	Start          types.String `tfsdk:"start"`
	Timezone       types.String `tfsdk:"timezone"`
	TimezoneOffset types.Int64  `tfsdk:"timezone_offset"`
	Emails         types.Set    `tfsdk:"emails"`
	Owner          types.String `tfsdk:"owner"`
	Frequency      types.Object `tfsdk:"frequency"`
	Dashboards     types.List   `tfsdk:"dashboard"`
}

// ReportFrequencyModel is the frequency block.
type ReportFrequencyModel struct {
	Type      types.String `tfsdk:"type"`
	Interval  types.Int64  `tfsdk:"interval"`
	Cron      types.String `tfsdk:"cron"`
	AlignTime types.Bool   `tfsdk:"align_time"`
}

// ReportDashboardModel is one dashboard block.
type ReportDashboardModel struct {
	DashboardID         types.String `tfsdk:"dashboard_id"`
	FolderID            types.String `tfsdk:"folder_id"`
	Tabs                types.List   `tfsdk:"tabs"`
	Period              types.String `tfsdk:"period"`
	From                types.String `tfsdk:"from"`
	To                  types.String `tfsdk:"to"`
	ReportType          types.String `tfsdk:"report_type"`
	EmailAttachmentType types.String `tfsdk:"email_attachment_type"`
	AttachmentWidth     types.Int64  `tfsdk:"attachment_width"`
	AttachmentHeight    types.Int64  `tfsdk:"attachment_height"`
	Variables           types.List   `tfsdk:"variable"`
}

// ReportVariableModel is one variable block.
type ReportVariableModel struct {
	Key   types.String `tfsdk:"key"`
	Value types.String `tfsdk:"value"`
	ID    types.String `tfsdk:"id"`
}

func (r *ReportResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_report"
}

func (r *ReportResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a scheduled dashboard report: OpenObserve renders dashboard tabs on a schedule and " +
			"emails them as PDF, PNG or CSV attachments. A report with no `emails` only renders the dashboards, " +
			"which warms their cache.\n\n" +
			"Available in the open-source and Enterprise editions, v1.2.0 or later (the `/api/v2` reports " +
			"API). Rendering needs a report server (`ZO_REPORT_SERVER_URL`, set by default to " +
			"`http://localhost:5082`). A server whose `ZO_REPORT_SERVER_URL` is empty renders reports itself and " +
			"then refuses to save one unless headless Chrome (`ZO_CHROME_ENABLED`, `ZO_CHROME_PATH`) and the " +
			"report user (`ZO_REPORT_USER_NAME`, `ZO_REPORT_USER_PASSWORD`) are configured, and SMTP " +
			"(`ZO_SMTP_ENABLED`) when `emails` is set; the error names what is missing.\n\n" +
			"**Every save reschedules the report.** For any frequency but `cron`, the next run is set to " +
			"`start` whenever the report is created, updated or moved, so with a `start` in the past an " +
			"enabled report runs, and emails, right after each apply that changes it. The plan warns when that " +
			"is about to happen.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{report_id}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"report_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Server-assigned report ID (a KSUID).",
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
			"folder_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("default"),
				Description: "Reports folder that holds the report: the `folder_id` of an `openobserve_folder` with " +
					"`folder_type = \"reports\"`. Defaults to `default`, which the server creates when needed. " +
					"Changing it moves the report in place.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"name": schema.StringAttribute{
				Required: true,
				Description: "Report name, unique within the folder. It cannot contain spaces, `/`, `:`, `#`, `?`, " +
					"`&`, `%` or quotes. Renaming updates the report in place.",
				Validators: []validator.String{reportNameValidator{}},
			},
			"title": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Description: "Subject of the report email.",
			},
			"description": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Description: "Free-form description.",
			},
			"message": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Default:     stringdefault.StaticString(""),
				Description: "Text included in the body of the report email.",
			},
			"enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(true),
				Description: "Whether the report runs on its schedule. Defaults to `true`.",
			},
			"image_preview": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				Description: "For PDF reports, also capture a PNG and show it in the email body. Defaults to " +
					"`false`.",
			},
			"start": schema.StringAttribute{
				Required: true,
				Description: "When the schedule starts, as an RFC 3339 timestamp such as `2026-12-01T09:00:00Z`. " +
					"For every frequency but `cron`, the first run is at `start` and each later run `interval` " +
					"units after the one before. A `start` in the past runs the report right after each apply " +
					"that changes it.",
				Validators: []validator.String{rfc3339Validator{}},
			},
			"timezone": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString("UTC"),
				Description: "IANA timezone, such as `Europe/Berlin`, that a `cron` schedule is read in and that " +
					"`align_time` aligns runs in. Defaults to `UTC`. When the server does not know the name, it " +
					"uses `timezone_offset` instead.",
			},
			"timezone_offset": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(0),
				Description: "Fixed offset from UTC in minutes, between -1439 and 1439, used in place of " +
					"`timezone` when the server does not know that name. Defaults to 0. The UI stores the " +
					"offset of `timezone` at the time of saving.",
				Validators: []validator.Int64{int64validator.Between(-reportMaxTzOffset, reportMaxTzOffset)},
			},
			"emails": schema.SetAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Email addresses the report is sent to. Omit it for a cache-only report, which renders " +
					"the dashboards without sending anything.",
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.RegexMatches(reportEmailRE,
						"must be an email address")),
				},
			},
			"owner": schema.StringAttribute{
				Computed:      true,
				Description:   "User who created the report. The server keeps it across updates.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
		Blocks: map[string]schema.Block{
			"frequency": schema.SingleNestedBlock{
				Description: "How often the report runs. Required.",
				Attributes: map[string]schema.Attribute{
					"type": schema.StringAttribute{
						Optional: true,
						Description: "`once`, `hours`, `days`, `weeks`, `months` (counted as 30 days) or `cron`. " +
							"Required.",
						Validators: []validator.String{stringvalidator.OneOf(reportFrequencyTypes...)},
					},
					"interval": schema.Int64Attribute{
						Optional: true,
						Computed: true,
						Description: "Run every `interval` hours, days, weeks or months. Defaults to 1. The server " +
							"stores 0 for `once` and `cron`, where it must not be set.",
						Validators: []validator.Int64{int64validator.Between(1, 1<<32-1)},
					},
					"cron": schema.StringAttribute{
						Optional: true,
						Description: "For `type = \"cron\"` only, and required there: a cron expression with a " +
							"seconds field, such as `0 0 9 * * MON` (09:00 every Monday), or `@hourly`, `@daily`, " +
							"`@weekly`, `@monthly` or `@yearly`, read in `timezone`. In a " +
							"numeric day of week 1 is Sunday, so prefer the names `SUN` to `SAT`. The " +
							"seconds field must not start with `*`, which the server replaces with the current " +
							"second.",
					},
					"align_time": schema.BoolAttribute{
						Optional: true,
						Computed: true,
						Default:  booldefault.StaticBool(true),
						Description: "Round each next run down to a whole multiple of the interval in `timezone`, so " +
							"runs fall on hour, day or week boundaries. Ignored for `cron`. Defaults to `true`, the " +
							"server's default.",
					},
				},
			},
			"dashboard": schema.ListNestedBlock{
				Description: "A dashboard the report renders. At least one is required, and a dashboard can " +
					"appear once.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"dashboard_id": schema.StringAttribute{
							Required:    true,
							Description: "The `dashboard_id` of an `openobserve_dashboard`.",
							Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"folder_id": schema.StringAttribute{
							Optional: true,
							Computed: true,
							Default:  stringdefault.StaticString("default"),
							Description: "The dashboard folder holding the dashboard: the `folder_id` of the " +
								"`openobserve_dashboard`. Defaults to `default`.",
						},
						"tabs": schema.ListAttribute{
							Required:    true,
							ElementType: types.StringType,
							Description: "Tab IDs to render (`tabId` in the dashboard JSON, `default` for the " +
								"first tab of a new dashboard). The server renders only the first.",
							Validators: []validator.List{
								listvalidator.SizeAtLeast(1),
								listvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
							},
						},
						"period": schema.StringAttribute{
							Optional: true,
							Computed: true,
							Description: "Relative period of data to render, ending when the report runs, such as " +
								"`15m`, `1d`, `1w` or `1M`. Defaults to `1w` unless `from` and `to` are set.",
						},
						"from": schema.StringAttribute{
							Optional: true,
							Description: "Start of a fixed period of data to render, as an RFC 3339 timestamp. Set " +
								"it with `to`, in place of `period`.",
							Validators: []validator.String{rfc3339Validator{}},
						},
						"to": schema.StringAttribute{
							Optional:    true,
							Description: "End of a fixed period of data to render, as an RFC 3339 timestamp. Set it with `from`.",
							Validators:  []validator.String{rfc3339Validator{}},
						},
						"report_type": schema.StringAttribute{
							Optional:    true,
							Computed:    true,
							Default:     stringdefault.StaticString("pdf"),
							Description: "Attachment format: `pdf` (default), `png` or `csv`.",
							Validators:  []validator.String{stringvalidator.OneOf("pdf", "png", "csv")},
						},
						"email_attachment_type": schema.StringAttribute{
							Optional: true,
							Computed: true,
							Default:  stringdefault.StaticString("standard"),
							Description: "`standard` (default) attaches the file; `inline` embeds it in the email " +
								"body, which a `pdf` report cannot do.",
							Validators: []validator.String{stringvalidator.OneOf("standard", "inline")},
						},
						"attachment_width": schema.Int64Attribute{
							Optional: true,
							Description: "Width in pixels of the browser viewport used for the capture. Set it " +
								"with `attachment_height`; omit both for the report server's default.",
							Validators: []validator.Int64{int64validator.Between(1, 1<<32-1)},
						},
						"attachment_height": schema.Int64Attribute{
							Optional:    true,
							Description: "Height in pixels of the browser viewport used for the capture. Set it with `attachment_width`.",
							Validators:  []validator.Int64{int64validator.Between(1, 1<<32-1)},
						},
					},
					Blocks: map[string]schema.Block{
						"variable": schema.ListNestedBlock{
							Description: "A dashboard variable value to render the dashboard with.",
							NestedObject: schema.NestedBlockObject{
								Attributes: map[string]schema.Attribute{
									"key": schema.StringAttribute{
										Required:    true,
										Description: "Variable name.",
									},
									"value": schema.StringAttribute{
										Required:    true,
										Description: "Variable value.",
									},
									"id": schema.StringAttribute{
										Optional:    true,
										Description: "Variable ID, as the UI records it. Optional.",
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func (r *ReportResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

// ---------------------------------------------------------------------------
// Validation and planning
// ---------------------------------------------------------------------------

func (r *ReportResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config ReportResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	validateReportConfig(ctx, &config, &resp.Diagnostics)
}

func validateReportConfig(ctx context.Context, config *ReportResourceModel, diags *diag.Diagnostics) {
	// A dynamic frequency block over an unresolved value is unknown as a whole.
	if !config.Frequency.IsUnknown() {
		validateReportFrequency(reportFrequency(ctx, config.Frequency, diags), diags)
	}

	if config.Dashboards.IsUnknown() {
		return
	}
	if config.Dashboards.IsNull() || len(config.Dashboards.Elements()) == 0 {
		diags.AddAttributeError(path.Root("dashboard"), "Missing dashboard",
			"A report renders at least one dashboard: add a `dashboard` block.")
		return
	}
	var dashboards []ReportDashboardModel
	diags.Append(config.Dashboards.ElementsAs(ctx, &dashboards, false)...)
	seen := map[string]bool{}
	for i, d := range dashboards {
		p := path.Root("dashboard").AtListIndex(i)
		if knownAndSet(d.DashboardID) {
			if seen[d.DashboardID.ValueString()] {
				diags.AddAttributeError(p.AtName("dashboard_id"), "Dashboard listed twice",
					fmt.Sprintf("Dashboard %q has two `dashboard` blocks. A report renders a dashboard once.",
						d.DashboardID.ValueString()))
			}
			seen[d.DashboardID.ValueString()] = true
		}
		fromSet, toSet := knownAndSet(d.From), knownAndSet(d.To)
		switch {
		case d.From.IsUnknown() || d.To.IsUnknown():
		case fromSet != toSet:
			diags.AddAttributeError(p, "Incomplete fixed period",
				"Set `from` and `to` together for a fixed period, or neither for a relative `period`.")
		case fromSet && knownAndSet(d.Period):
			diags.AddAttributeError(p.AtName("period"), "Both a period and a fixed range",
				"Remove `period`, or remove `from` and `to`: a dashboard renders either a relative period "+
					"or a fixed range.")
		case fromSet:
			from, ok1 := parseRFC3339(d.From)
			to, ok2 := parseRFC3339(d.To)
			if ok1 && ok2 && !to.After(from) {
				diags.AddAttributeError(p.AtName("to"), "End before start", "`to` must be after `from`.")
			}
		}
		if knownAndSet(d.Period) && d.Period.ValueString() == "" {
			diags.AddAttributeError(p.AtName("period"), "Empty period",
				"Set `period` to a relative period such as `1w`, or remove it.")
		}
		if knownAndSet(d.EmailAttachmentType) && d.EmailAttachmentType.ValueString() == "inline" &&
			(d.ReportType.IsNull() || (knownAndSet(d.ReportType) && d.ReportType.ValueString() == "pdf")) {
			diags.AddAttributeError(p.AtName("email_attachment_type"), "A PDF cannot be inline",
				"`email_attachment_type = \"inline\"` needs `report_type = \"png\"` or `\"csv\"`; a PDF report "+
					"is always attached.")
		}
		if !d.AttachmentWidth.IsUnknown() && !d.AttachmentHeight.IsUnknown() &&
			d.AttachmentWidth.IsNull() != d.AttachmentHeight.IsNull() {
			diags.AddAttributeError(p, "Incomplete attachment dimensions",
				"Set `attachment_width` and `attachment_height` together, or neither.")
		}
	}
}

func validateReportFrequency(f *ReportFrequencyModel, diags *diag.Diagnostics) {
	root := path.Root("frequency")
	if f == nil {
		diags.AddAttributeError(root, "Missing frequency",
			"A `frequency` block is required, for example `frequency { type = \"weeks\" }`.")
		return
	}
	if f.Type.IsUnknown() {
		return
	}
	if f.Type.IsNull() {
		diags.AddAttributeError(root.AtName("type"), "Missing frequency type",
			"Set `frequency.type` to `once`, `hours`, `days`, `weeks`, `months` or `cron`.")
		return
	}
	typ := f.Type.ValueString()
	if typ == "cron" {
		if f.Cron.IsNull() {
			diags.AddAttributeError(root.AtName("cron"), "Missing cron",
				"A `cron` frequency needs `cron`, an expression with a seconds field such as `0 0 9 * * MON`.")
		} else if knownAndSet(f.Cron) {
			if err := checkReportCron(f.Cron.ValueString()); err != nil {
				diags.AddAttributeError(root.AtName("cron"), "Invalid cron", err.Error())
			}
		}
	} else if knownAndSet(f.Cron) {
		diags.AddAttributeError(root.AtName("cron"), "cron applies to cron frequencies only",
			"Remove `cron`, or set `type = \"cron\"`.")
	}
	if (typ == "once" || typ == "cron") && knownAndSet(f.Interval) {
		diags.AddAttributeError(root.AtName("interval"), "interval does not apply",
			fmt.Sprintf("A `%s` frequency has no interval. Remove `interval`.", typ))
	}
}

// checkReportCron checks what the server would refuse or rewrite in a cron
// expression: the cron library wants six or seven fields, and the server
// trims the expression and replaces a seconds field that starts with `*` with
// the current second.
func checkReportCron(cron string) error {
	if cron != strings.TrimSpace(cron) {
		return fmt.Errorf("%q has leading or trailing whitespace, which the server trims; remove it", cron)
	}
	if strings.HasPrefix(cron, "@") {
		switch cron {
		case "@yearly", "@monthly", "@weekly", "@daily", "@hourly":
			return nil
		}
		return fmt.Errorf("%q is not a shorthand the server knows: use @yearly, @monthly, @weekly, @daily or "+
			"@hourly, or six fields such as `0 0 9 * * MON`", cron)
	}
	fields := strings.Fields(cron)
	if len(fields) != 6 && len(fields) != 7 {
		return fmt.Errorf("%q has %d fields. The server needs six or seven: seconds, minutes, hours, day of "+
			"month, month, day of week and an optional year, such as `0 0 9 * * MON`", cron, len(fields))
	}
	if strings.HasPrefix(fields[0], "*") {
		return fmt.Errorf("%q starts with `*` in the seconds field, which the server replaces with the "+
			"second it saves at, so the schedule would differ from the configuration. Use a fixed second, "+
			"such as `0`", cron)
	}
	return nil
}

// ModifyPlan resolves the computed values a configuration leaves out to what
// the server will store, and warns when an apply is about to send the report.
func (r *ReportResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var plan ReportResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The defaults depend on other settings, so they are planned here rather
	// than by a static default. They are planned whenever the configuration
	// leaves the value out, so a change made in the UI shows as drift.
	var config ReportResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if f, c := reportFrequency(ctx, plan.Frequency, &resp.Diagnostics), reportFrequency(ctx, config.Frequency, &resp.Diagnostics); f != nil && c != nil && c.Interval.IsNull() && knownAndSet(f.Type) {
		interval := int64(1)
		if t := f.Type.ValueString(); t == "once" || t == "cron" {
			interval = 0
		}
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("frequency").AtName("interval"),
			types.Int64Value(interval))...)
	}

	if knownAndSet(config.Dashboards) {
		var dashboards []ReportDashboardModel
		resp.Diagnostics.Append(config.Dashboards.ElementsAs(ctx, &dashboards, false)...)
		for i, d := range dashboards {
			if !d.Period.IsNull() || d.From.IsUnknown() || d.To.IsUnknown() {
				continue
			}
			period := types.StringValue(reportDefaultPeriod)
			if knownAndSet(d.From) || knownAndSet(d.To) {
				period = types.StringNull()
			}
			resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx,
				path.Root("dashboard").AtListIndex(i).AtName("period"), period)...)
		}
	}

	// The server sets the next run to `start` on every save, for every
	// frequency but cron.
	changed := req.State.Raw.IsNull() || !resp.Plan.Raw.Equal(req.State.Raw)
	if f := reportFrequency(ctx, plan.Frequency, &resp.Diagnostics); changed && f != nil && knownAndSet(f.Type) && f.Type.ValueString() != "cron" &&
		knownAndSet(plan.Enabled) && plan.Enabled.ValueBool() {
		if start, ok := parseRFC3339(plan.Start); ok && start.Before(time.Now()) {
			action := "is updated"
			if req.State.Raw.IsNull() {
				action = "is created"
			}
			resp.Diagnostics.AddAttributeWarning(path.Root("start"), "The report will run right away",
				fmt.Sprintf("`start` (%s) is in the past. OpenObserve schedules the next run of a report at `start` "+
					"whenever it is saved, so this report runs, and emails its recipients, as soon as it %s. "+
					"Set `start` to a future time to avoid that.", plan.Start.ValueString(), action))
		}
	}
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *ReportResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan ReportResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	body := reportFromModel(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	folder := plan.FolderID.ValueString()

	if err := r.client.CreateReport(ctx, org, folder, body); err != nil {
		summary, detail := reportErrorDiag("creating", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	id, err := r.client.FindReportIDByName(ctx, org, folder, body.Name)
	if err != nil || id == "" {
		detail := fmt.Sprintf("OpenObserve created report %q in folder %q, but it returns no ID on create and the "+
			"report list does not show it, so Terraform cannot track it. On Enterprise the list shows only "+
			"reports the provider's user may list by name. Delete the report in the UI before applying again, "+
			"or grant the user access to list reports and import it with `terraform import`.", body.Name, folder)
		if err != nil {
			detail += "\n\n" + err.Error()
		}
		resp.Diagnostics.AddError("Error finding the created report", detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ReportID = types.StringValue(id)
	plan.ID = types.StringValue(reportResourceID(org, id))
	r.refresh(ctx, org, id, folder, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		// The report exists. Record it, so Terraform marks it tainted and
		// replaces it, rather than leaving it on the server untracked.
		keepCreatedReport(ctx, &plan, resp)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// keepCreatedReport writes a created report to state when reading it back
// failed, with the values that are still unknown set to null.
func keepCreatedReport(ctx context.Context, plan *ReportResourceModel, resp *resource.CreateResponse) {
	if plan.Owner.IsUnknown() {
		plan.Owner = types.StringNull()
	}
	if f := reportFrequency(ctx, plan.Frequency, &resp.Diagnostics); f != nil && f.Interval.IsUnknown() {
		f.Interval = types.Int64Null()
		plan.Frequency = reportFrequencyObject(*f, &resp.Diagnostics)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *ReportResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state ReportResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ReportID.ValueString()
	rep, err := r.client.GetReport(ctx, org, id)
	if err != nil {
		summary, detail := reportErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if rep == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	folder, err := r.client.GetReportFolder(ctx, org, id, rep.Name)
	if err != nil {
		summary, detail := reportErrorDiag("reading the folder of", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if folder != "" {
		state.FolderID = types.StringValue(folder)
	}
	state.OrgID = types.StringValue(org)
	state.ID = types.StringValue(reportResourceID(org, id))
	applyReportToModel(ctx, rep, &state, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *ReportResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state ReportResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	id := state.ReportID.ValueString()
	body := reportFromModel(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	folder := plan.FolderID.ValueString()
	moving := folder != state.FolderID.ValueString()

	// The server keeps names unique within a folder on create only, so a
	// rename or a move is checked here.
	if body.Name != state.Name.ValueString() || moving {
		taken, err := r.client.ReportNameTaken(ctx, org, folder, body.Name, id)
		if err != nil {
			summary, detail := reportErrorDiag("checking the name of", err)
			resp.Diagnostics.AddError(summary, detail)
			return
		}
		if taken {
			resp.Diagnostics.AddAttributeError(path.Root("name"), "Report name already used",
				fmt.Sprintf("Folder %q already has a report named %q. Report names are unique within a folder: "+
					"choose another `name`.", folder, body.Name))
			return
		}
	}

	// The update moves the report too, in the same call, when given a folder.
	moveTo := ""
	if moving {
		moveTo = folder
	}
	if err := r.client.UpdateReport(ctx, org, id, moveTo, body); err != nil {
		if isReportNotFound(err) {
			resp.Diagnostics.AddError("Report not found",
				fmt.Sprintf("Report %q was deleted from org %q outside Terraform. Run `terraform apply` again to "+
					"create it anew.", id, org))
			return
		}
		summary, detail := reportErrorDiag("updating", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	plan.OrgID = types.StringValue(org)
	plan.ReportID = types.StringValue(id)
	plan.ID = types.StringValue(reportResourceID(org, id))
	r.refresh(ctx, org, id, folder, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *ReportResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state ReportResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteReport(ctx, org, state.ReportID.ValueString()); err != nil {
		summary, detail := reportErrorDiag("deleting", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

func (r *ReportResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, id, found := strings.Cut(req.ID, "/")
	if !found {
		org, id = r.client.DefaultOrgID(), req.ID
	}
	if org == "" || id == "" || strings.Contains(id, "/") {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{report_id}`, or a bare `{report_id}` for the provider's organization.")
		return
	}
	rep, err := r.client.GetReport(ctx, org, id)
	if err != nil {
		summary, detail := reportErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if rep == nil {
		resp.Diagnostics.AddError("Report not found", fmt.Sprintf("Report %q not found in org %q.", id, org))
		return
	}
	folder, err := r.client.GetReportFolder(ctx, org, id, rep.Name)
	if err != nil {
		summary, detail := reportErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if folder == "" {
		resp.Diagnostics.AddError("Report folder not found",
			fmt.Sprintf("Report %q exists, but the report list does not show it, so its folder is unknown. The "+
				"provider's user needs permission to list reports.", id))
		return
	}
	state := ReportResourceModel{
		ID:         types.StringValue(reportResourceID(org, id)),
		ReportID:   types.StringValue(id),
		OrgID:      types.StringValue(org),
		FolderID:   types.StringValue(folder),
		Dashboards: types.ListNull(types.ObjectType{AttrTypes: reportDashboardAttrTy}),
	}
	applyReportToModel(ctx, rep, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// refresh reads a report back after a write. The folder is the one the write
// put it in, which a GET does not report.
func (r *ReportResource) refresh(ctx context.Context, org, id, folder string, model *ReportResourceModel, diags *diag.Diagnostics) {
	rep, err := r.client.GetReport(ctx, org, id)
	if err != nil {
		summary, detail := reportErrorDiag("reading", err)
		diags.AddError(summary, detail)
		return
	}
	if rep == nil {
		diags.AddError("Report not found after write",
			fmt.Sprintf("Report %q was not found in org %q after being written.", id, org))
		return
	}
	model.FolderID = types.StringValue(folder)
	applyReportToModel(ctx, rep, model, diags)
}

func reportResourceID(orgID, id string) string {
	return orgID + "/" + id
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

func reportFromModel(ctx context.Context, org string, m *ReportResourceModel, diags *diag.Diagnostics) ReportAPI {
	body := ReportAPI{
		Name:           m.Name.ValueString(),
		Title:          m.Title.ValueString(),
		OrgID:          org,
		Description:    m.Description.ValueString(),
		Message:        m.Message.ValueString(),
		Enabled:        m.Enabled.ValueBool(),
		ImagePreview:   m.ImagePreview.ValueBool(),
		Timezone:       m.Timezone.ValueString(),
		TimezoneOffset: m.TimezoneOffset.ValueInt64(),
		Dashboards:     []ReportDashboardAPI{},
		Destinations:   []ReportDestinationAPI{},
	}
	if start, ok := parseRFC3339(m.Start); ok {
		body.Start = start.UnixMicro()
	}
	if f := reportFrequency(ctx, m.Frequency, diags); f != nil {
		body.Frequency = ReportFrequencyAPI{
			Type:      f.Type.ValueString(),
			Interval:  f.Interval.ValueInt64(),
			Cron:      f.Cron.ValueString(),
			AlignTime: f.AlignTime.ValueBool(),
		}
	}
	for _, e := range stringsFromSet(ctx, m.Emails, diags) {
		body.Destinations = append(body.Destinations, ReportDestinationAPI{Email: e})
	}

	var dashboards []ReportDashboardModel
	if knownAndSet(m.Dashboards) {
		diags.Append(m.Dashboards.ElementsAs(ctx, &dashboards, false)...)
	}
	for _, d := range dashboards {
		tabs := stringsFromList(ctx, d.Tabs, diags)
		if tabs == nil {
			tabs = []string{}
		}
		dash := ReportDashboardAPI{
			Dashboard:           d.DashboardID.ValueString(),
			Folder:              d.FolderID.ValueString(),
			Tabs:                tabs,
			Variables:           []ReportDashboardVariableAPI{},
			Timerange:           ReportTimerangeAPI{Type: "relative", Period: reportDefaultPeriod},
			ReportType:          d.ReportType.ValueString(),
			EmailAttachmentType: d.EmailAttachmentType.ValueString(),
		}
		if knownAndSet(d.Period) {
			dash.Timerange.Period = d.Period.ValueString()
		}
		from, ok1 := parseRFC3339(d.From)
		to, ok2 := parseRFC3339(d.To)
		if ok1 && ok2 {
			dash.Timerange = ReportTimerangeAPI{Type: "absolute", From: from.UnixMicro(), To: to.UnixMicro()}
		}
		if knownAndSet(d.AttachmentWidth) && knownAndSet(d.AttachmentHeight) {
			dash.AttachmentDimensions = &ReportAttachmentDimensionsAPI{
				Width:  d.AttachmentWidth.ValueInt64(),
				Height: d.AttachmentHeight.ValueInt64(),
			}
		}
		var vars []ReportVariableModel
		if knownAndSet(d.Variables) {
			diags.Append(d.Variables.ElementsAs(ctx, &vars, false)...)
		}
		for _, v := range vars {
			dash.Variables = append(dash.Variables, ReportDashboardVariableAPI{
				Key:   v.Key.ValueString(),
				Value: v.Value.ValueString(),
				ID:    optString(v.ID),
			})
		}
		body.Dashboards = append(body.Dashboards, dash)
	}
	return body
}

// reportFrequency decodes the frequency block, or returns nil when it is
// absent or not known yet.
func reportFrequency(ctx context.Context, obj types.Object, diags *diag.Diagnostics) *ReportFrequencyModel {
	if obj.IsNull() || obj.IsUnknown() {
		return nil
	}
	var f ReportFrequencyModel
	diags.Append(obj.As(ctx, &f, basetypes.ObjectAsOptions{})...)
	return &f
}

func reportFrequencyObject(f ReportFrequencyModel, diags *diag.Diagnostics) types.Object {
	return objectValue(reportFrequencyAttrTy, map[string]attr.Value{
		"type":       f.Type,
		"interval":   f.Interval,
		"cron":       f.Cron,
		"align_time": f.AlignTime,
	}, diags)
}

func applyReportToModel(ctx context.Context, rep *ReportAPI, m *ReportResourceModel, diags *diag.Diagnostics) {
	m.Name = types.StringValue(rep.Name)
	m.Title = types.StringValue(rep.Title)
	m.Description = types.StringValue(rep.Description)
	m.Message = types.StringValue(rep.Message)
	m.Enabled = types.BoolValue(rep.Enabled)
	m.ImagePreview = types.BoolValue(rep.ImagePreview)
	m.Start = timestampToModel(m.Start, rep.Start)
	m.Timezone = types.StringValue(rep.Timezone)
	m.TimezoneOffset = types.Int64Value(rep.TimezoneOffset)
	m.Owner = types.StringValue(rep.Owner)

	m.Emails = types.SetNull(types.StringType)
	if len(rep.Destinations) > 0 {
		// The server keeps a repeated recipient; a set holds it once.
		emails := make([]string, 0, len(rep.Destinations))
		seen := map[string]bool{}
		for _, d := range rep.Destinations {
			if !seen[d.Email] {
				seen[d.Email] = true
				emails = append(emails, d.Email)
			}
		}
		m.Emails = setFromStrings(ctx, emails, diags)
	}

	m.Frequency = reportFrequencyObject(ReportFrequencyModel{
		Type:      types.StringValue(rep.Frequency.Type),
		Interval:  types.Int64Value(rep.Frequency.Interval),
		Cron:      stringOrNull(rep.Frequency.Cron),
		AlignTime: types.BoolValue(rep.Frequency.AlignTime),
	}, diags)

	var prior []ReportDashboardModel
	if knownAndSet(m.Dashboards) {
		diags.Append(m.Dashboards.ElementsAs(ctx, &prior, false)...)
	}
	priorByID := map[string]ReportDashboardModel{}
	for _, p := range prior {
		priorByID[p.DashboardID.ValueString()] = p
	}
	ordered := orderReportDashboards(rep.Dashboards, prior)
	dashboards := make([]ReportDashboardModel, 0, len(ordered))
	for _, d := range ordered {
		p := priorByID[d.Dashboard]
		dm := ReportDashboardModel{
			DashboardID:         types.StringValue(d.Dashboard),
			FolderID:            types.StringValue(d.Folder),
			Tabs:                listFromStrings(ctx, d.Tabs, diags),
			Period:              types.StringNull(),
			From:                types.StringNull(),
			To:                  types.StringNull(),
			ReportType:          types.StringValue(d.ReportType),
			EmailAttachmentType: types.StringValue(d.EmailAttachmentType),
			AttachmentWidth:     types.Int64Null(),
			AttachmentHeight:    types.Int64Null(),
		}
		if d.Timerange.Type == "absolute" {
			dm.From = timestampToModel(p.From, d.Timerange.From)
			dm.To = timestampToModel(p.To, d.Timerange.To)
		} else {
			dm.Period = types.StringValue(d.Timerange.Period)
		}
		if a := d.AttachmentDimensions; a != nil {
			dm.AttachmentWidth = types.Int64Value(a.Width)
			dm.AttachmentHeight = types.Int64Value(a.Height)
		}
		vars := make([]ReportVariableModel, 0, len(d.Variables))
		for _, v := range d.Variables {
			vars = append(vars, ReportVariableModel{
				Key:   types.StringValue(v.Key),
				Value: types.StringValue(v.Value),
				ID:    stringFromPtr(v.ID),
			})
		}
		list, d2 := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: reportVariableAttrTy}, vars)
		diags.Append(d2...)
		dm.Variables = list
		dashboards = append(dashboards, dm)
	}
	list, d3 := types.ListValueFrom(ctx, types.ObjectType{AttrTypes: reportDashboardAttrTy}, dashboards)
	diags.Append(d3...)
	m.Dashboards = list
}

// orderReportDashboards puts the server's dashboards in the order of the
// prior ones: the server keeps them as rows with no order, so the order they
// come back in is not guaranteed to be the order they were written in.
// Dashboards the prior list does not name follow, in the server's order.
func orderReportDashboards(server []ReportDashboardAPI, prior []ReportDashboardModel) []ReportDashboardAPI {
	rank := map[string]int{}
	for i, p := range prior {
		if _, ok := rank[p.DashboardID.ValueString()]; !ok {
			rank[p.DashboardID.ValueString()] = i
		}
	}
	out := append([]ReportDashboardAPI(nil), server...)
	sort.SliceStable(out, func(i, j int) bool {
		ri, iok := rank[out[i].Dashboard]
		rj, jok := rank[out[j].Dashboard]
		switch {
		case iok && jok:
			return ri < rj
		default:
			return iok && !jok
		}
	})
	return out
}

// reportNameValidator refuses what the server refuses in a name: whitespace
// (Unicode, as the server's pattern matches it), `/`, and the characters
// OpenFGA cannot carry, `:#?'"%&`.
type reportNameValidator struct{}

func (reportNameValidator) Description(context.Context) string {
	return "must not be empty, nor contain whitespace, '/', ':', '#', '?', '&', '%' or quotes"
}

func (v reportNameValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (reportNameValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !knownAndSet(req.ConfigValue) {
		return
	}
	name := req.ConfigValue.ValueString()
	bad := strings.IndexFunc(name, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(`/:#?'"%&`, r)
	})
	if name == "" || bad >= 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid report name",
			fmt.Sprintf("%q: a report name cannot be empty, nor contain whitespace, '/', ':', '#', '?', '&', '%%' "+
				"or quotes. Use '-' or '_' in place of spaces.", name))
	}
}
