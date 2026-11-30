package provider

import (
	"context"
	"errors"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ datasource.DataSource              = &OncallSchedulePresetsDataSource{}
	_ datasource.DataSourceWithConfigure = &OncallSchedulePresetsDataSource{}
)

var oncallSchedulePresetAttrTy = map[string]attr.Type{
	"id":          types.StringType,
	"name":        types.StringType,
	"description": types.StringType,
	"layers":      types.ListType{ElemType: types.StringType},
	"inputs":      types.StringType,
}

// NewOncallSchedulePresetsDataSource returns a factory for the
// openobserve_oncall_schedule_presets data source.
func NewOncallSchedulePresetsDataSource() datasource.DataSource {
	return &OncallSchedulePresetsDataSource{}
}

// OncallSchedulePresetsDataSource reads the catalogue of schedule presets.
type OncallSchedulePresetsDataSource struct{ client *Client }

// OncallSchedulePresetsDataSourceModel holds the state for the catalogue.
type OncallSchedulePresetsDataSourceModel struct {
	ID      types.String `tfsdk:"id"`
	OrgID   types.String `tfsdk:"org_id"`
	Presets types.List   `tfsdk:"presets"`
}

func (d *OncallSchedulePresetsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_oncall_schedule_presets"
}

func (d *OncallSchedulePresetsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads the catalogue of on-call schedule presets: the ready-made schedule shapes the OpenObserve " +
			"UI offers (follow the sun, weekdays and weekend, split the week, business hours plus nights), each " +
			"with the shift rules it builds and the inputs it takes.\n\n" +
			"**Requires OpenObserve Enterprise v1.2.0 or later with on-call enabled.**\n\n" +
			"The catalogue is compiled into the server, so it only changes with the server version. A preset is a " +
			"starting point, not a stored setting: applying one writes ordinary shift rules, which the " +
			"`openobserve_oncall_schedule` resource manages directly.",
		Attributes: map[string]schema.Attribute{
			"id":     schema.StringAttribute{Computed: true, Description: "Data source ID, the organization identifier."},
			"org_id": schema.StringAttribute{Optional: true, Computed: true, Description: "Organization identifier. Defaults to the provider's `org_id`."},
			"presets": schema.ListNestedAttribute{
				Computed:    true,
				Description: "The presets, in the server's order.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id":          schema.StringAttribute{Computed: true, Description: "Preset identifier, such as `follow_the_sun`."},
						"name":        schema.StringAttribute{Computed: true, Description: "Display name."},
						"description": schema.StringAttribute{Computed: true, Description: "What applying the preset builds."},
						"layers": schema.ListAttribute{
							ElementType: types.StringType,
							Computed:    true,
							Description: "The shift rules the preset generates, highest priority first.",
						},
						"inputs": schema.StringAttribute{
							Computed: true,
							Description: "The preset's inputs as a JSON array (decode it with `jsondecode()`): each has " +
								"`field`, `kind`, `label`, `description`, `required`, and optionally `min`, `max`, " +
								"`default` and nested `fields`.",
						},
					},
				},
			},
		},
	}
}

func (d *OncallSchedulePresetsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.client = configureDataSourceClient(req, resp)
}

func (d *OncallSchedulePresetsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var data OncallSchedulePresetsDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(d.client, data.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	presets, err := d.client.ListOncallSchedulePresets(ctx, org)
	if err != nil {
		summary, detail := oncallScheduleErrorDiag("reading", err)
		if !errors.Is(err, errOncallScheduleUnavailable) {
			summary, detail = "Error reading on-call schedule presets", err.Error()
		}
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	elems := make([]attr.Value, 0, len(presets))
	for _, p := range presets {
		layers := p.Layers
		if layers == nil {
			layers = []string{}
		}
		inputs := jsonStringValue(p.Inputs, &resp.Diagnostics)
		elems = append(elems, objectValue(oncallSchedulePresetAttrTy, map[string]attr.Value{
			"id":          types.StringValue(p.ID),
			"name":        types.StringValue(p.Name),
			"description": types.StringValue(p.Description),
			"layers":      listFromStrings(ctx, layers, &resp.Diagnostics),
			"inputs":      inputs,
		}, &resp.Diagnostics))
	}
	data.ID = types.StringValue(org)
	data.OrgID = types.StringValue(org)
	data.Presets = oncallListValue(types.ObjectType{AttrTypes: oncallSchedulePresetAttrTy}, elems, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}
