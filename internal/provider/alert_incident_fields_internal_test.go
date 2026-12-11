package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

func stringSet(v ...string) types.Set {
	values := make([]attr.Value, 0, len(v))
	for _, s := range v {
		values = append(values, types.StringValue(s))
	}
	return types.SetValueMust(types.StringType, values)
}

// A configured setting is sent as written, overriding what the server holds,
// and `""` clears a string setting: the field is left out of the PUT, and
// state keeps `""` so the next plan is clean.
func TestAlertUpdateSendsConfiguredIncidentFields(t *testing.T) {
	t.Parallel()
	fake, srv := newReplacingServer(t)
	fake.put(testAlertPath, storedRecoveringAlert())
	r := &AlertResource{client: newClient(srv.URL, "u", "p", "default")}

	configured := func(description string) AlertResourceModel {
		m := alertModel(description, types.BoolValue(true))
		m.RecoveryDestinations = stringSet("d3")
		m.WarningDestinations = stringSet("dw2")
		m.KeepFiringFor = types.Int64Value(300)
		m.SuppressRepeats = types.BoolValue(false)
		m.RunbookURL = types.StringValue("https://runbooks.example/new")
		m.OncallTeam = types.StringValue("")
		return m
	}
	prior := alertModel("before", types.BoolValue(true))
	prior.RecoveryDestinations = stringSet("d2")
	prior.KeepFiringFor = types.Int64Value(120)
	prior.SuppressRepeats = types.BoolValue(true)
	prior.RunbookURL = types.StringValue("https://runbooks.example/high-errors")
	prior.OncallTeam = types.StringValue("team-1")

	req, resp := updateRequest(t, r, configured("after"), prior, configured("after"))
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %+v", resp.Diagnostics)
	}

	put := fake.lastPut
	if put["runbook_url"] != "https://runbooks.example/new" {
		t.Errorf("PUT runbook_url: got %v", put["runbook_url"])
	}
	if _, ok := put["oncall_team"]; ok {
		t.Errorf("PUT oncall_team: got %v, want the field left out to clear it", put["oncall_team"])
	}
	if put["incident_title_template"] != "{alert_name} on {host}" {
		t.Errorf("PUT incident_title_template: got %v, want the server's, which has no attribute", put["incident_title_template"])
	}
	if put["keep_firing_for"] != float64(300) {
		t.Errorf("PUT keep_firing_for: got %v, want 300", put["keep_firing_for"])
	}
	if v, ok := put["suppress_repeats"]; ok && v != false {
		t.Errorf("PUT suppress_repeats: got %v, want false", v)
	}
	if got, _ := put["warning_destinations"].([]any); len(got) != 1 || got[0] != "dw2" {
		t.Errorf("PUT warning_destinations: got %v, want [dw2]", put["warning_destinations"])
	}
	if got, _ := put["recovery_destinations"].([]any); len(got) != 1 || got[0] != "d3" {
		t.Errorf("PUT recovery_destinations: got %v, want [d3]", put["recovery_destinations"])
	}

	var state AlertResourceModel
	if diags := resp.State.Get(context.Background(), &state); diags.HasError() {
		t.Fatalf("decode state: %+v", diags)
	}
	if state.OncallTeam.IsNull() || state.OncallTeam.ValueString() != "" {
		t.Errorf("state oncall_team: got %v, want \"\" as configured", state.OncallTeam)
	}
	if state.KeepFiringFor.ValueInt64() != 300 || state.SuppressRepeats.ValueBool() {
		t.Errorf("state keep_firing_for/suppress_repeats: got %v/%v", state.KeepFiringFor, state.SuppressRepeats)
	}
	if !state.WarningDestinations.Equal(stringSet("dw2")) {
		t.Errorf("state warning_destinations: got %v", state.WarningDestinations)
	}
	if !state.RecoveryDestinations.Equal(stringSet("d3")) {
		t.Errorf("state recovery_destinations: got %v", state.RecoveryDestinations)
	}
}

// Unset in the configuration, the settings read back from the server into
// state, so an import or a first apply after upgrading shows them.
func TestAlertReadReportsIncidentFields(t *testing.T) {
	t.Parallel()
	fake, srv := newReplacingServer(t)
	fake.put(testAlertPath, storedRecoveringAlert())
	r := &AlertResource{client: newClient(srv.URL, "u", "p", "default")}

	model := alertModel("before", types.BoolValue(true))
	r.applyAlertToModel(context.Background(), mustGetAlert(t, r), &model, &diag.Diagnostics{})
	if model.RunbookURL.ValueString() != "https://runbooks.example/high-errors" ||
		model.OncallTeam.ValueString() != "team-1" {
		t.Errorf("strings: got %v %v", model.RunbookURL, model.OncallTeam)
	}
	if model.KeepFiringFor.ValueInt64() != 120 || !model.SuppressRepeats.ValueBool() {
		t.Errorf("keep_firing_for/suppress_repeats: got %v/%v", model.KeepFiringFor, model.SuppressRepeats)
	}
	if !model.WarningDestinations.Equal(stringSet("dw")) {
		t.Errorf("warning_destinations: got %v", model.WarningDestinations)
	}
	if !model.RecoveryDestinations.Equal(stringSet("d2")) {
		t.Errorf("recovery_destinations: got %v", model.RecoveryDestinations)
	}

	plain := alertModel("before", types.BoolValue(false))
	stored := storedAlert(false)
	fake.put(testAlertPath, stored)
	r.applyAlertToModel(context.Background(), mustGetAlert(t, r), &plain, &diag.Diagnostics{})
	if !plain.RunbookURL.IsNull() || !plain.OncallTeam.IsNull() {
		t.Errorf("absent strings must read as null: %v %v", plain.RunbookURL, plain.OncallTeam)
	}
	if plain.WarningDestinations.IsNull() || len(plain.WarningDestinations.Elements()) != 0 {
		t.Errorf("absent warning_destinations must read as an empty set: %v", plain.WarningDestinations)
	}
	if plain.RecoveryDestinations.IsNull() || len(plain.RecoveryDestinations.Elements()) != 0 {
		t.Errorf("absent recovery_destinations must read as an empty set: %v", plain.RecoveryDestinations)
	}
}

// A configured promql_rule_mode is sent as written, false included, rather
// than the server's.
func TestAlertUpdateSendsConfiguredRuleMode(t *testing.T) {
	t.Parallel()
	fake, srv := newReplacingServer(t)
	stored := storedAlert(false)
	stored["stream_type"] = "metrics"
	stored["query_condition"] = map[string]any{"type": "promql", "promql": "up == 0", "promql_rule_mode": true}
	fake.put(testAlertPath, stored)
	r := &AlertResource{client: newClient(srv.URL, "u", "p", "default")}

	model := func(description string, ruleMode types.Bool) AlertResourceModel {
		m := alertModel(description, types.BoolValue(false))
		m.StreamType = types.StringValue("metrics")
		m.QueryCondition.QueryType = types.StringValue("promql")
		m.QueryCondition.SQL = types.StringNull()
		m.QueryCondition.PromQL = types.StringValue("up == 0")
		m.QueryCondition.PromQLRuleMode = ruleMode
		return m
	}
	req, resp := updateRequest(t, r, model("after", types.BoolValue(false)), model("before", types.BoolValue(true)),
		model("after", types.BoolValue(false)))
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %+v", resp.Diagnostics)
	}
	qc, _ := fake.lastPut["query_condition"].(map[string]any)
	if v, ok := qc["promql_rule_mode"]; ok && v != false {
		t.Errorf("PUT promql_rule_mode: got %v, want false", v)
	}
}

func TestRunbookURLProblem(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{
		"https://runbooks.example/checkout",
		"http://wiki.internal:8080/a?b=c#d",
		"HTTPS://example.com",
	} {
		if p := runbookURLProblem(ok); p != "" {
			t.Errorf("%q: unexpected problem %q", ok, p)
		}
	}
	for raw, want := range map[string]string{
		"wiki/runbooks/checkout":                 "must start with",
		"ftp://example.com":                      "must start with",
		"javascript://x":                         "must start with",
		"https:///runbooks":                      "no host",
		"https://?q":                             "no host",
		"https://example.com/a b":                "whitespace",
		" https://example.com":                   "whitespace",
		"   ":                                    "blank",
		"https://x/" + strings.Repeat("a", 2048): "longer than 2048",
	} {
		if p := runbookURLProblem(raw); !strings.Contains(p, want) {
			t.Errorf("%q: got problem %q, want one mentioning %q", raw, p, want)
		}
	}
}

func TestClearedStringToModel(t *testing.T) {
	t.Parallel()
	value := "x"
	empty := ""
	cases := []struct {
		name   string
		prior  types.String
		server *string
		want   types.String
	}{
		{"set", types.StringNull(), &value, types.StringValue("x")},
		{"absent, never configured", types.StringNull(), nil, types.StringNull()},
		{"absent, configured empty", types.StringValue(""), nil, types.StringValue("")},
		{"empty, configured empty", types.StringValue(""), &empty, types.StringValue("")},
		{"absent, was set", types.StringValue("old"), nil, types.StringNull()},
		{"absent, unknown", types.StringUnknown(), nil, types.StringNull()},
	}
	for _, tc := range cases {
		if got := clearedStringToModel(tc.prior, tc.server); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if clearableString(types.StringValue("")) != nil || clearableString(types.StringNull()) != nil {
		t.Error("clearableString must send nothing for \"\" and null")
	}
}

func TestAlertValidateConfigIncidentFields(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		edit    func(m *AlertResourceModel)
		wantErr string
	}{
		"valid recovery setup": {func(m *AlertResourceModel) {
			m.NotifyOnRecovery = types.BoolValue(true)
			m.RecoveryDestinations = stringSet("d2")
			m.KeepFiringFor = types.Int64Value(86400)
			m.SuppressRepeats = types.BoolValue(true)
		}, ""},
		"keep_firing_for too long": {func(m *AlertResourceModel) {
			m.KeepFiringFor = types.Int64Value(86401)
		}, "out of range"},
		"keep_firing_for negative": {func(m *AlertResourceModel) {
			m.KeepFiringFor = types.Int64Value(-1)
		}, "out of range"},
		"keep_firing_for on real-time": {func(m *AlertResourceModel) {
			m.IsRealTime = types.BoolValue(true)
			m.KeepFiringFor = types.Int64Value(60)
		}, "real-time"},
		"keep_firing_for zero on real-time": {func(m *AlertResourceModel) {
			m.IsRealTime = types.BoolValue(true)
			m.KeepFiringFor = types.Int64Value(0)
		}, ""},
		"suppress_repeats on real-time": {func(m *AlertResourceModel) {
			m.IsRealTime = types.BoolValue(true)
			m.SuppressRepeats = types.BoolValue(true)
		}, "real-time"},
		"recovery_destinations with recovery off": {func(m *AlertResourceModel) {
			m.NotifyOnRecovery = types.BoolValue(false)
			m.RecoveryDestinations = stringSet("d2")
		}, "needs notify_on_recovery"},
		"empty recovery_destinations with recovery off": {func(m *AlertResourceModel) {
			m.NotifyOnRecovery = types.BoolValue(false)
			m.RecoveryDestinations = stringSet()
		}, ""},
		"warning_destinations on scheduled": {func(m *AlertResourceModel) {
			m.WarningDestinations = stringSet("dw")
		}, ""},
		"warning_destinations on real-time": {func(m *AlertResourceModel) {
			m.IsRealTime = types.BoolValue(true)
			m.WarningDestinations = stringSet("dw")
		}, "real-time"},
		"empty warning_destinations on real-time": {func(m *AlertResourceModel) {
			m.IsRealTime = types.BoolValue(true)
			m.WarningDestinations = stringSet()
		}, ""},
		"recovery_destinations on real-time": {func(m *AlertResourceModel) {
			m.IsRealTime = types.BoolValue(true)
			m.RecoveryDestinations = stringSet("d2")
		}, "real-time"},
		"bad runbook_url": {func(m *AlertResourceModel) {
			m.RunbookURL = types.StringValue("wiki/runbooks/checkout")
		}, "Invalid runbook_url"},
		"empty runbook_url clears": {func(m *AlertResourceModel) {
			m.RunbookURL = types.StringValue("")
		}, ""},
		"rule mode on sql": {func(m *AlertResourceModel) {
			m.QueryCondition.PromQLRuleMode = types.BoolValue(true)
		}, "needs a PromQL alert"},
		"rule mode on logs": {func(m *AlertResourceModel) {
			promql(m)
			m.StreamType = types.StringValue("logs")
		}, "metrics stream"},
		"rule mode with pending period": {func(m *AlertResourceModel) {
			promql(m)
			m.PendingPeriodSec = types.Int64Value(60)
		}, "multi-alert"},
		"rule mode with pending period and multi-alert": {func(m *AlertResourceModel) {
			promql(m)
			m.PendingPeriodSec = types.Int64Value(60)
			m.QueryCondition.PromQLMultiAlert = types.BoolValue(true)
		}, ""},
		"rule mode with = 0": {func(m *AlertResourceModel) {
			promql(m)
			m.TriggerCondition.Operator = types.StringValue("=")
			m.TriggerCondition.Threshold = types.Int64Value(0)
		}, "any returned series"},
		"rule mode": {func(m *AlertResourceModel) { promql(m) }, ""},
		"rule mode with only a threshold": {func(m *AlertResourceModel) {
			promql(m)
			m.TriggerCondition.Operator = types.StringNull()
			m.TriggerCondition.Threshold = types.Int64Value(3)
		}, "accepts only"},
		"rule mode with only an operator": {func(m *AlertResourceModel) {
			promql(m)
			m.TriggerCondition.Operator = types.StringValue(">")
			m.TriggerCondition.Threshold = types.Int64Null()
		}, "accepts only"},
		"rule mode with no trigger values": {func(m *AlertResourceModel) {
			promql(m)
			m.TriggerCondition.Operator = types.StringNull()
			m.TriggerCondition.Threshold = types.Int64Null()
		}, ""},
		"rule mode, pending period and incidents": {func(m *AlertResourceModel) {
			promql(m)
			m.PendingPeriodSec = types.Int64Value(60)
			m.QueryCondition.PromQLMultiAlert = types.BoolValue(true)
			m.CreatesIncident = types.BoolValue(true)
		}, "cannot open incidents"},
		"oncall_team with spaces": {func(m *AlertResourceModel) {
			m.OncallTeam = types.StringValue("  ")
		}, "Leading or trailing whitespace"},
		"oncall_team cleared": {func(m *AlertResourceModel) {
			m.OncallTeam = types.StringValue("")
		}, ""},
		"rule mode with > 0": {func(m *AlertResourceModel) {
			promql(m)
			m.TriggerCondition.Operator = types.StringValue(">")
			m.TriggerCondition.Threshold = types.Int64Value(0)
		}, ""},
		"rule mode with >= 3": {func(m *AlertResourceModel) {
			promql(m)
			m.TriggerCondition.Threshold = types.Int64Value(3)
		}, "accepts only"},
		"rule mode with promql_condition": {func(m *AlertResourceModel) {
			promql(m)
			m.QueryCondition.PromQLCondition = &AlertConditionModel{
				Column: types.StringValue("value"), Operator: types.StringValue(">="), Value: types.StringValue("0"),
			}
		}, "refuses `promql_condition`"},
		"rule mode with a warning value": {func(m *AlertResourceModel) {
			promql(m)
			m.QueryCondition.PromQLWarningValue = types.Float64Value(1)
		}, "refuses `promql_warning_value`"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &AlertResource{}
			m := alertModel("d", types.BoolNull())
			tc.edit(&m)
			cfg := tfValue(t, r, m)
			resp := &resource.ValidateConfigResponse{}
			r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(cfg)}, resp)
			// Attribute validators run in the framework, not in ValidateConfig.
			vr := &validator.StringResponse{}
			runbookURLValidator{}.ValidateString(context.Background(),
				validator.StringRequest{Path: path.Root("runbook_url"), ConfigValue: m.RunbookURL}, vr)
			clearableTrimmedValidator{}.ValidateString(context.Background(),
				validator.StringRequest{Path: path.Root("oncall_team"), ConfigValue: m.OncallTeam}, vr)
			resp.Diagnostics.Append(vr.Diagnostics...)
			// Value checks run at plan time; plan a create of this config.
			plan := m
			if m.TriggerCondition != nil {
				tc := *m.TriggerCondition
				if tc.Operator.IsNull() {
					tc.Operator = types.StringUnknown()
				}
				if tc.Threshold.IsNull() {
					tc.Threshold = types.Int64Unknown()
				}
				plan.TriggerCondition = &tc
			}
			if !resp.Diagnostics.HasError() {
				resp.Diagnostics.Append(runAlertModifyPlan(t, &plan, &m, nil).Diagnostics...)
			}
			got := ""
			for _, d := range resp.Diagnostics.Errors() {
				got += d.Summary() + ": " + d.Detail() + "\n"
			}
			switch {
			case tc.wantErr == "" && got != "":
				t.Errorf("unexpected errors:\n%s", got)
			case tc.wantErr != "" && !strings.Contains(got, tc.wantErr):
				t.Errorf("want an error mentioning %q, got:\n%s", tc.wantErr, got)
			}
		})
	}
}

func promql(m *AlertResourceModel) {
	m.StreamType = types.StringValue("metrics")
	m.QueryCondition.QueryType = types.StringValue("promql")
	m.QueryCondition.SQL = types.StringNull()
	m.QueryCondition.PromQL = types.StringValue("rate(errors[5m]) > 0.1")
	m.QueryCondition.PromQLRuleMode = types.BoolValue(true)
}

func mustGetAlert(t *testing.T, r *AlertResource) *AlertAPI {
	t.Helper()
	alert, err := r.client.GetAlert(context.Background(), "default", "a1")
	if err != nil || alert == nil {
		t.Fatalf("get alert: %v, %v", alert, err)
	}
	return alert
}

func runAlertModifyPlan(t *testing.T, plan, config *AlertResourceModel, state *AlertResourceModel) *resource.ModifyPlanResponse {
	t.Helper()
	r := &AlertResource{}
	p, c := tfValue(t, r, *plan), tfValue(t, r, *config)
	st := tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}
	if state != nil {
		st = tfValue(t, r, *state)
	}
	req := resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(c), State: st}
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
	r.ModifyPlan(context.Background(), req, resp)
	return resp
}

func errorsText(diags diag.Diagnostics) string {
	out := ""
	for _, d := range diags.Errors() {
		out += d.Summary() + ": " + d.Detail() + "\n"
	}
	return out
}

// A new alert with recovery destinations and no notify_on_recovery is
// refused at plan: the server default is false. An existing one is not,
// because an unset notify_on_recovery keeps the server's value.
func TestAlertModifyPlanRecoveryDestinationsOnCreate(t *testing.T) {
	t.Parallel()
	m := alertModel("d", types.BoolNull())
	m.RecoveryDestinations = stringSet("d2")
	if got := errorsText(runAlertModifyPlan(t, &m, &m, nil).Diagnostics); !strings.Contains(got, "needs notify_on_recovery") {
		t.Errorf("create: want an error, got %q", got)
	}
	if got := errorsText(runAlertModifyPlan(t, &m, &m, &m).Diagnostics); got != "" {
		t.Errorf("update: want no error, got %q", got)
	}
	on := m
	on.NotifyOnRecovery = types.BoolValue(true)
	if got := errorsText(runAlertModifyPlan(t, &on, &on, nil).Diagnostics); got != "" {
		t.Errorf("create with recovery on: want no error, got %q", got)
	}
}

// Rule mode held by the server, with the attribute unset, still needs
// promql_multi_alert with a pending period.
func TestAlertModifyPlanServerHeldRuleMode(t *testing.T) {
	t.Parallel()
	config := alertModel("d", types.BoolNull())
	promql(&config)
	config.QueryCondition.PromQLRuleMode = types.BoolNull()
	config.PendingPeriodSec = types.Int64Value(60)
	plan := config
	qc := *config.QueryCondition
	qc.PromQLRuleMode = types.BoolValue(true)
	plan.QueryCondition = &qc
	if got := errorsText(runAlertModifyPlan(t, &plan, &config, &plan).Diagnostics); !strings.Contains(got, "multi-alert") {
		t.Errorf("want an error, got %q", got)
	}
	qc2 := qc
	qc2.PromQLMultiAlert = types.BoolValue(true)
	plan.QueryCondition = &qc2
	cfg2 := config
	cq := *config.QueryCondition
	cq.PromQLMultiAlert = types.BoolValue(true)
	cfg2.QueryCondition = &cq
	if got := errorsText(runAlertModifyPlan(t, &plan, &cfg2, &plan).Diagnostics); got != "" {
		t.Errorf("with promql_multi_alert: want no error, got %q", got)
	}
}

// On create a dropped setting is a warning, because an error would taint the
// new alert; on update it is an error.
func TestReportSettingsNotKeptSeverity(t *testing.T) {
	t.Parallel()
	want := alertModel("d", types.BoolNull())
	want.SuppressRepeats = types.BoolValue(true)
	got := want
	got.SuppressRepeats = types.BoolValue(false)
	var create, update diag.Diagnostics
	gotCreate, gotUpdate := got, got
	reportSettingsNotKept(&want, &gotCreate, &create, true)
	reportSettingsNotKept(&want, &gotUpdate, &update, false)
	if create.HasError() || create.WarningsCount() != 1 {
		t.Errorf("create: got %v", create)
	}
	if update.ErrorsCount() != 1 {
		t.Errorf("update: got %v", update)
	}
}

// On update the trigger is planned from state and sent as the server holds
// it, so removing operator and threshold does not make a rule-mode trigger
// `>= 1`.
func TestAlertModifyPlanRuleModeTriggerFromState(t *testing.T) {
	t.Parallel()
	config := alertModel("d", types.BoolNull())
	promql(&config)
	config.TriggerCondition.Operator = types.StringNull()
	config.TriggerCondition.Threshold = types.Int64Null()
	plan := config
	tc := *config.TriggerCondition
	tc.Operator = types.StringValue(">=")
	tc.Threshold = types.Int64Value(3)
	plan.TriggerCondition = &tc
	if got := errorsText(runAlertModifyPlan(t, &plan, &config, &plan).Diagnostics); !strings.Contains(got, "`>= 3`") {
		t.Errorf("want an error naming the planned trigger, got %q", got)
	}
}

// Rule mode held by the server is checked against the configured fields and
// the trigger like a configured one.
func TestAlertModifyPlanServerHeldRuleModeConflicts(t *testing.T) {
	t.Parallel()
	config := alertModel("d", types.BoolNull())
	promql(&config)
	config.QueryCondition.PromQLRuleMode = types.BoolNull()
	config.QueryCondition.PromQLCondition = &AlertConditionModel{
		Column: types.StringValue("value"), Operator: types.StringValue(">="), Value: types.StringValue("0"),
	}
	config.TriggerCondition.Operator = types.StringValue("=")
	config.TriggerCondition.Threshold = types.Int64Value(0)
	plan := config
	qc := *config.QueryCondition
	qc.PromQLRuleMode = types.BoolValue(true)
	plan.QueryCondition = &qc
	got := errorsText(runAlertModifyPlan(t, &plan, &config, &plan).Diagnostics)
	for _, want := range []string{"refuses `promql_condition`", "rewrites an `= 0`", "switched on in OpenObserve"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
	// Rule mode off at the server: nothing to check.
	qc.PromQLRuleMode = types.BoolValue(false)
	if got := errorsText(runAlertModifyPlan(t, &plan, &config, &plan).Diagnostics); got != "" {
		t.Errorf("rule mode off: got %q", got)
	}
}

// An existing alert with recovery off at the server refuses recovery
// destinations at plan time too.
func TestAlertModifyPlanRecoveryDestinationsWithRecoveryOffAtServer(t *testing.T) {
	t.Parallel()
	config := alertModel("d", types.BoolNull())
	config.RecoveryDestinations = stringSet("d2")
	plan := config
	plan.NotifyOnRecovery = types.BoolValue(false)
	if got := errorsText(runAlertModifyPlan(t, &plan, &config, &plan).Diagnostics); !strings.Contains(got, "needs notify_on_recovery") {
		t.Errorf("want an error, got %q", got)
	}
	plan.NotifyOnRecovery = types.BoolValue(true)
	if got := errorsText(runAlertModifyPlan(t, &plan, &config, &plan).Diagnostics); got != "" {
		t.Errorf("recovery on at the server: got %q", got)
	}
}

// A server older than v1.3.0-rc1 drops warning_destinations: a warning naming
// the release on create, an error on update.
func TestReportSettingsNotKeptWarningDestinations(t *testing.T) {
	t.Parallel()
	want := alertModel("d", types.BoolNull())
	want.WarningDestinations = stringSet("dw")
	got := want
	got.WarningDestinations = stringSet()
	var create, update diag.Diagnostics
	gotCreate, gotUpdate := got, got
	reportSettingsNotKept(&want, &gotCreate, &create, true)
	reportSettingsNotKept(&want, &gotUpdate, &update, false)
	if create.HasError() || create.WarningsCount() != 1 || !strings.Contains(create[0].Detail(), "v1.3.0-rc1") {
		t.Errorf("create: got %v", create)
	}
	if !gotCreate.WarningDestinations.Equal(want.WarningDestinations) {
		t.Errorf("create state: got %v, want the planned value", gotCreate.WarningDestinations)
	}
	if update.ErrorsCount() != 1 {
		t.Errorf("update: got %v", update)
	}
}

// warning_destinations = [] is left out of the PUT, which replaces the whole
// alert, so the server's list is cleared.
func TestAlertUpdateClearsWarningDestinations(t *testing.T) {
	t.Parallel()
	fake, srv := newReplacingServer(t)
	fake.put(testAlertPath, storedRecoveringAlert())
	r := &AlertResource{client: newClient(srv.URL, "u", "p", "default")}
	configured := alertModel("after", types.BoolValue(true))
	configured.WarningDestinations = stringSet()
	prior := alertModel("before", types.BoolValue(true))
	prior.WarningDestinations = stringSet("dw")
	req, resp := updateRequest(t, r, configured, prior, configured)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %+v", resp.Diagnostics)
	}
	if v, ok := fake.lastPut["warning_destinations"]; ok {
		t.Errorf("PUT warning_destinations: got %v, want it left out", v)
	}
	var state AlertResourceModel
	resp.State.Get(context.Background(), &state)
	if state.WarningDestinations.IsNull() || len(state.WarningDestinations.Elements()) != 0 {
		t.Errorf("state warning_destinations: got %v, want []", state.WarningDestinations)
	}
}

// On create, a dropped setting keeps its planned value in state, so Terraform
// does not fail the create as an inconsistent result.
func TestReportSettingsNotKeptKeepsPlannedOnCreate(t *testing.T) {
	t.Parallel()
	want := alertModel("d", types.BoolNull())
	want.RunbookURL = types.StringValue("https://rb.example.com/x")
	got := want
	got.RunbookURL = types.StringNull()
	var diags diag.Diagnostics
	reportSettingsNotKept(&want, &got, &diags, true)
	if !got.RunbookURL.Equal(want.RunbookURL) {
		t.Errorf("state runbook_url: got %v, want the planned value", got.RunbookURL)
	}
}

// A create sends a configured list, and an unset one not at all, which takes
// the server default: every level to destinations.
func TestAlertCreateBodyWarningDestinations(t *testing.T) {
	t.Parallel()
	r := &AlertResource{}
	m := alertModel("d", types.BoolNull())
	m.WarningDestinations = stringSet("dw")
	var diags diag.Diagnostics
	if got := r.alertFromModel(context.Background(), &m, "default", "default", &diags).WarningDestinations; len(got) != 1 || got[0] != "dw" {
		t.Errorf("configured: got %v, want [dw]", got)
	}
	m.WarningDestinations = types.SetUnknown(types.StringType)
	if got := r.alertFromModel(context.Background(), &m, "default", "default", &diags).WarningDestinations; got != nil {
		t.Errorf("unset: got %v, want nil", got)
	}
	if diags.HasError() {
		t.Fatalf("diags: %v", diags)
	}
}
