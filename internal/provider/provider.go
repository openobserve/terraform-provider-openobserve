package provider

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/function"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var _ provider.Provider = &OpenObserveProvider{}
var _ provider.ProviderWithFunctions = &OpenObserveProvider{}

// OpenObserveProvider implements the Terraform provider.
type OpenObserveProvider struct {
	version string
}

// OpenObserveProviderModel maps provider schema attributes to Go types.
type OpenObserveProviderModel struct {
	Endpoint types.String `tfsdk:"endpoint"`
	Username types.String `tfsdk:"username"`
	Password types.String `tfsdk:"password"`
	OrgID    types.String `tfsdk:"org_id"`

	MaxRequestsPerSecond types.Int64 `tfsdk:"max_requests_per_second"`
	MaxRetries           types.Int64 `tfsdk:"max_retries"`
}

// New returns a provider factory for the given version string.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &OpenObserveProvider{version: version}
	}
}

func (p *OpenObserveProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "openobserve"
	resp.Version = p.version
}

func (p *OpenObserveProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The OpenObserve provider manages streams, dashboards, users, and other resources via the OpenObserve REST API.",
		Attributes: map[string]schema.Attribute{
			"endpoint": schema.StringAttribute{
				Description: "Base URL of the OpenObserve instance (e.g. https://openobserve.example.com). May also be set via OPENOBSERVE_ENDPOINT.",
				Optional:    true,
			},
			"username": schema.StringAttribute{
				Description: "OpenObserve login email. May also be set via OPENOBSERVE_USERNAME.",
				Optional:    true,
				Sensitive:   true,
			},
			"password": schema.StringAttribute{
				Description: "OpenObserve password. May also be set via OPENOBSERVE_PASSWORD.",
				Optional:    true,
				Sensitive:   true,
			},
			"org_id": schema.StringAttribute{
				Description: "Default organization identifier used when a resource does not set org_id explicitly. May also be set via OPENOBSERVE_ORG_ID.",
				Optional:    true,
			},
			"max_requests_per_second": schema.Int64Attribute{
				Description: "Upper bound on the API requests the provider starts per second, across all resources, " +
					"from 0 to 10000. Unset or 0 means no bound. Set it when the server rate limits the organization (HTTP 429 " +
					"`rate_limit_exceeded`): a plan refreshes every resource at once, up to Terraform's " +
					"`-parallelism` (10) at a time, and OpenObserve counts requests per second by default. May also " +
					"be set via OPENOBSERVE_MAX_REQUESTS_PER_SECOND.",
				Optional: true,
			},
			"max_retries": schema.Int64Attribute{
				Description: "How many times a request refused by OpenObserve's rate limiter (HTTP 429 " +
					"`rate_limit_exceeded`) is sent again before the error is reported, from 0 (no retries) to " +
					"100. Defaults to 5. The wait starts at about a second and doubles up to 30 seconds; a " +
					"Retry-After from the server is followed when it is a minute or less, and a longer one is " +
					"reported at once. Other 429 responses, such as a login lockout, are reported at once. May " +
					"also be set via OPENOBSERVE_MAX_RETRIES.",
				Optional: true,
			},
		},
	}
}

func (p *OpenObserveProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var data OpenObserveProviderModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	endpoint := envOr(data.Endpoint, "OPENOBSERVE_ENDPOINT")
	username := envOr(data.Username, "OPENOBSERVE_USERNAME")
	password := envOr(data.Password, "OPENOBSERVE_PASSWORD")
	orgID := envOr(data.OrgID, "OPENOBSERVE_ORG_ID")

	if endpoint == "" {
		resp.Diagnostics.AddError(
			"Missing OpenObserve endpoint",
			"Set endpoint in the provider block or the OPENOBSERVE_ENDPOINT environment variable.",
		)
	}
	if username == "" {
		resp.Diagnostics.AddError(
			"Missing OpenObserve username",
			"Set username in the provider block or the OPENOBSERVE_USERNAME environment variable.",
		)
	}
	if password == "" {
		resp.Diagnostics.AddError(
			"Missing OpenObserve password",
			"Set password in the provider block or the OPENOBSERVE_PASSWORD environment variable.",
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	perSecond, ok := int64Setting(data.MaxRequestsPerSecond, "OPENOBSERVE_MAX_REQUESTS_PER_SECOND", "max_requests_per_second", 0, 10000, &resp.Diagnostics)
	retries, ok2 := int64Setting(data.MaxRetries, "OPENOBSERVE_MAX_RETRIES", "max_retries", defaultMaxRetries, 100, &resp.Diagnostics)
	if !ok || !ok2 {
		return
	}

	client := newClient(endpoint, username, password, orgID)
	client.pacer = newRequestPacer(perSecond)
	client.maxRetries = int(retries)
	resp.DataSourceData = client
	resp.ResourceData = client
}

func (p *OpenObserveProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewOrganizationResource,
		NewStreamResource,
		NewFolderResource,
		NewDashboardResource,
		NewUserResource,
		NewServiceAccountResource,
		NewRoleResource,
		NewGroupResource,
		NewAlertTemplateResource,
		NewAlertDestinationResource,
		NewAlertResource,
		NewCompositeAlertResource,
		NewSloResource,
		NewAnomalyAlertResource,
		NewDowntimeResource,
		NewFleetResource,
		NewFleetConfigResource,
		NewFleetTokenResource,
		NewFleetSettingsResource,
		NewOncallScheduleResource,
		NewOncallEscalationPolicyResource,
		NewFunctionResource,
		NewPipelineDestinationResource,
		NewPipelineResource,
		NewIngestionTokenResource,
		NewSyntheticResource,
		NewOncallTeamResource,
		NewOncallTeamMemberResource,
		NewOncallRoutingConfigResource,
		NewOncallOwnershipRuleResource,
		NewOncallTeamChannelResource,
		NewStatusPageResource,
		NewStatusPageDomainResource,
		NewRegexPatternResource,
		NewStreamPatternAssociationResource,
		NewCipherKeyResource,
		NewReportResource,
		NewSavedViewResource,
		NewIncidentIntegrationResource,
		NewAlertCalibrationConfigResource,
		NewPasswordPolicyResource,
		NewOrgSettingsResource,
	}
}

func (p *OpenObserveProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewOrganizationDataSource,
		NewOrganizationsDataSource,
		NewStreamDataSource,
		NewStreamsDataSource,
		NewUserDataSource,
		NewUsersDataSource,
		NewUserRolesDataSource,
		NewServiceAccountsDataSource,
		NewRoleDataSource,
		NewRolesDataSource,
		NewGroupDataSource,
		NewGroupsDataSource,
		NewResourcesDataSource,
		NewFolderDataSource,
		NewFoldersDataSource,
		NewDashboardDataSource,
		NewDashboardsDataSource,
		NewAlertTemplateDataSource,
		NewAlertTemplatesDataSource,
		NewAlertDestinationDataSource,
		NewAlertDestinationsDataSource,
		NewAlertDataSource,
		NewAlertsDataSource,
		NewCompositeAlertDataSource,
		NewCompositeAlertReferencesDataSource,
		NewSloDataSource,
		NewSlosDataSource,
		NewFunctionDataSource,
		NewFunctionsDataSource,
		NewPipelinesDataSource,
		NewSyntheticsDataSource,
		NewSyntheticLocationsDataSource,
		NewIngestionTokensDataSource,
		NewRumTokenDataSource,
		NewOncallTeamDataSource,
		NewOncallTeamsDataSource,
		NewOncallSchedulePresetsDataSource,
	}
}

func (p *OpenObserveProvider) Functions(_ context.Context) []func() function.Function {
	return []func() function.Function{}
}

// int64Setting reads a whole-number setting between 0 and maxValue from the
// provider block when it is known, else the environment variable, else def,
// like envOr does for strings. It reports a diagnostic and false for a value
// out of range or, from the environment, not a number.
func int64Setting(attr types.Int64, envVar, name string, def, maxValue int64, diags *diag.Diagnostics) (int64, bool) {
	if !attr.IsNull() && !attr.IsUnknown() {
		v := attr.ValueInt64()
		if v < 0 || v > maxValue {
			diags.AddAttributeError(path.Root(name), "Invalid "+name,
				fmt.Sprintf("`%s` must be between 0 and %d, got %d.", name, maxValue, v))
			return 0, false
		}
		return v, true
	}
	raw := strings.TrimSpace(os.Getenv(envVar))
	if raw == "" {
		return def, true
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 || v > maxValue {
		diags.AddError("Invalid "+envVar,
			fmt.Sprintf("%s must be a whole number between 0 and %d, got %q.", envVar, maxValue, raw))
		return 0, false
	}
	return v, true
}

// envOr returns the provider attribute value when set, otherwise falls back to the named env var.
func envOr(attr types.String, envVar string) string {
	if !attr.IsNull() && !attr.IsUnknown() {
		return attr.ValueString()
	}
	return os.Getenv(envVar)
}
