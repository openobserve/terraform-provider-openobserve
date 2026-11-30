package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeReports stands in for /api/v2/{org}/reports with the behaviour the
// provider depends on: a create answers without an ID and refuses a name the
// folder already has; a GET leaves the folder out; the list carries it, one
// row per dashboard; an update does not check names; the server stores 0 as
// the interval of once and cron, empties cron for the others, and keeps
// dashboards in an order of its own.
type fakeReports struct {
	t       *testing.T
	mu      sync.Mutex
	rows    map[string]map[string]any
	folders map[string]string
	created map[string]int64
	nextID  int
	calls   []string
	lastPut map[string]any
	// reverseDashboards makes a GET return the dashboards in reverse order.
	reverseDashboards bool
}

func newFakeReports(t *testing.T) (*fakeReports, *Client) {
	t.Helper()
	f := &fakeReports{t: t, rows: map[string]map[string]any{}, folders: map[string]string{}, created: map[string]int64{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeReports) store(body map[string]any) map[string]any {
	freq := body["frequency"].(map[string]any)
	switch freq["type"] {
	case "once", "cron":
		freq["interval"] = float64(0)
	default:
		freq["cron"] = ""
		if freq["interval"] == float64(0) {
			freq["interval"] = float64(1)
		}
	}
	body["owner"] = "root@example.com"
	return body
}

func (f *fakeReports) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rest := strings.TrimPrefix(r.URL.Path, "/api/v2/default/reports")
	f.calls = append(f.calls, r.Method+" "+rest+"?"+r.URL.RawQuery)
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("%s %s: body is not JSON: %v", r.Method, r.URL.Path, err)
		}
	}
	notFound := func() { http.Error(w, `{"code":404,"message":"Report not found"}`, http.StatusNotFound) }
	switch {
	case r.Method == http.MethodPost && rest == "":
		folder := r.URL.Query().Get("folder")
		if folder == "" {
			folder = "default"
		}
		if folder == "missing" {
			http.Error(w, `{"code":500,"message":"Report folder not found."}`, http.StatusInternalServerError)
			return
		}
		for id, row := range f.rows {
			if row["name"] == body["name"] && f.folders[id] == folder {
				http.Error(w, `{"code":400,"message":"Report already exists"}`, http.StatusBadRequest)
				return
			}
		}
		f.nextID++
		id := fmt.Sprintf("rep%d", f.nextID)
		f.rows[id] = f.store(body)
		f.folders[id] = folder
		f.created[id] = int64(f.nextID)
		_, _ = w.Write([]byte(`{"code":200,"message":"Report saved"}`))
	case r.Method == http.MethodGet && rest == "":
		folder := r.URL.Query().Get("folder")
		sub := strings.ToLower(r.URL.Query().Get("report_name_substring"))
		out := []map[string]any{}
		for id, row := range f.rows {
			name := row["name"].(string)
			if (folder != "" && f.folders[id] != folder) || !strings.Contains(strings.ToLower(name), sub) {
				continue
			}
			for range row["dashboards"].([]any) {
				out = append(out, map[string]any{"report_id": id, "folder_id": f.folders[id], "name": name,
					"created_at": f.created[id]})
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPatch && rest == "/move":
		for _, id := range body["report_ids"].([]any) {
			f.folders[id.(string)] = body["dst_folder_id"].(string)
		}
		_, _ = w.Write([]byte(`{"code":200,"message":"Reports moved"}`))
	default:
		id := strings.TrimPrefix(rest, "/")
		row, ok := f.rows[id]
		if !ok {
			notFound()
			return
		}
		switch r.Method {
		case http.MethodGet:
			out := map[string]any{}
			for k, v := range row {
				out[k] = v
			}
			if f.reverseDashboards {
				d := row["dashboards"].([]any)
				rev := make([]any, len(d))
				for i := range d {
					rev[len(d)-1-i] = d[i]
				}
				out["dashboards"] = rev
			}
			out["last_run_at"] = nil
			out["next_run_at"] = 1
			_ = json.NewEncoder(w).Encode(out)
		case http.MethodPut:
			f.lastPut = body
			if folder := r.URL.Query().Get("folder"); folder != "" {
				f.folders[id] = folder
			}
			f.rows[id] = f.store(body)
			_, _ = w.Write([]byte(`{"code":200,"message":"Report updated"}`))
		case http.MethodDelete:
			delete(f.rows, id)
			_, _ = w.Write([]byte(`{"code":200,"message":"Report deleted"}`))
		default:
			http.Error(w, "unexpected", http.StatusMethodNotAllowed)
		}
	}
}

// ---------------------------------------------------------------------------
// Model helpers
// ---------------------------------------------------------------------------

var (
	reportDashboardObjType = types.ObjectType{AttrTypes: reportDashboardAttrTy}
	reportVariableObjType  = types.ObjectType{AttrTypes: reportVariableAttrTy}
)

func reportVariable(key, value string) attr.Value {
	return types.ObjectValueMust(reportVariableAttrTy, map[string]attr.Value{
		"key": types.StringValue(key), "value": types.StringValue(value), "id": types.StringNull(),
	})
}

// reportDashboard is a dashboard block as planned: relative unless from and
// to are given.
func reportDashboard(id, period, from, to string, vars ...attr.Value) attr.Value {
	str := func(s string) types.String {
		if s == "" {
			return types.StringNull()
		}
		return types.StringValue(s)
	}
	if vars == nil {
		vars = []attr.Value{}
	}
	return types.ObjectValueMust(reportDashboardAttrTy, map[string]attr.Value{
		"dashboard_id":          types.StringValue(id),
		"folder_id":             types.StringValue("default"),
		"tabs":                  types.ListValueMust(types.StringType, []attr.Value{types.StringValue("default")}),
		"period":                str(period),
		"from":                  str(from),
		"to":                    str(to),
		"report_type":           types.StringValue("pdf"),
		"email_attachment_type": types.StringValue("standard"),
		"attachment_width":      types.Int64Null(),
		"attachment_height":     types.Int64Null(),
		"variable":              types.ListValueMust(reportVariableObjType, vars),
	})
}

func weeklyReport() ReportResourceModel {
	return ReportResourceModel{
		ID:             types.StringUnknown(),
		ReportID:       types.StringUnknown(),
		OrgID:          types.StringUnknown(),
		FolderID:       types.StringValue("reports1"),
		Name:           types.StringValue("tf_weekly"),
		Title:          types.StringValue("Weekly"),
		Description:    types.StringValue(""),
		Message:        types.StringValue("hi"),
		Enabled:        types.BoolValue(false),
		ImagePreview:   types.BoolValue(false),
		Start:          types.StringValue("2027-01-04T09:00:00+01:00"),
		Timezone:       types.StringValue("UTC"),
		TimezoneOffset: types.Int64Value(0),
		Emails:         stringSetOf("b@example.com", "a@example.com"),
		Owner:          types.StringUnknown(),
		Frequency: testFreq(ReportFrequencyModel{
			Type:      types.StringValue("weeks"),
			Interval:  types.Int64Value(1),
			Cron:      types.StringNull(),
			AlignTime: types.BoolValue(true),
		}),
		Dashboards: types.ListValueMust(reportDashboardObjType, []attr.Value{
			reportDashboard("d1", "1w", "", "", reportVariable("service", "checkout")),
			reportDashboard("d2", "", "2026-11-01T00:00:00+05:30", "2026-11-02T00:00:00Z"),
		}),
	}
}

func reportState(t *testing.T, s tfsdk.State) ReportResourceModel {
	t.Helper()
	var m ReportResourceModel
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return m
}

func createReport(t *testing.T, r *ReportResource, plan ReportResourceModel) (ReportResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		return ReportResourceModel{}, resp.Diagnostics
	}
	return reportState(t, resp.State), resp.Diagnostics
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// A created report is found by name, since the create returns no ID, and
// reads back exactly as planned: timestamps written with an offset, the
// emails as a set, and the dashboards in the configured order.
func TestReportCreateReadsBackAsConfigured(t *testing.T) {
	t.Parallel()
	fake, client := newFakeReports(t)
	fake.reverseDashboards = true
	r := &ReportResource{client: client}
	plan := weeklyReport()

	got, diags := createReport(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.ID.ValueString() != "default/rep1" || got.ReportID.ValueString() != "rep1" {
		t.Errorf("id: got %v %v", got.ID, got.ReportID)
	}
	if got.FolderID.ValueString() != "reports1" || got.Owner.ValueString() != "root@example.com" {
		t.Errorf("folder/owner: got %v %v", got.FolderID, got.Owner)
	}
	if !got.Start.Equal(plan.Start) || !got.Dashboards.Equal(plan.Dashboards) || !got.Emails.Equal(plan.Emails) {
		t.Errorf("state differs from plan:\nstart %v\ndashboards %v\nemails %v", got.Start, got.Dashboards, got.Emails)
	}

	stored := fake.rows["rep1"]
	if stored["orgId"] != "default" || stored["imagePreview"] != false || stored["timezoneOffset"] != float64(0) {
		t.Errorf("camelCase fields: %v", stored)
	}
	if stored["start"] != float64(time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC).UnixMicro()) {
		t.Errorf("start sent: %v", stored["start"])
	}
	dests := stored["destinations"].([]any)
	if len(dests) != 2 || dests[0].(map[string]any)["email"] != "a@example.com" {
		t.Errorf("destinations: %v", dests)
	}
	d2 := stored["dashboards"].([]any)[1].(map[string]any)
	tr := d2["timerange"].(map[string]any)
	if tr["type"] != "absolute" || tr["from"] != float64(time.Date(2026, 10, 31, 18, 30, 0, 0, time.UTC).UnixMicro()) {
		t.Errorf("absolute timerange: %v", tr)
	}
	if _, ok := d2["attachment_dimensions"]; ok {
		t.Errorf("attachment_dimensions sent without width and height: %v", d2)
	}
	vars := stored["dashboards"].([]any)[0].(map[string]any)["variables"].([]any)
	if v := vars[0].(map[string]any); v["key"] != "service" || v["value"] != "checkout" {
		t.Errorf("variables: %v", vars)
	}
	if _, ok := vars[0].(map[string]any)["id"]; ok {
		t.Errorf("variable id sent when unset: %v", vars[0])
	}
	if !strings.Contains(fake.calls[0], "folder=reports1") {
		t.Errorf("create not sent to the folder: %v", fake.calls)
	}
}

// A create the server refuses carries an actionable diagnostic.
func TestReportCreateErrors(t *testing.T) {
	t.Parallel()
	_, client := newFakeReports(t)
	r := &ReportResource{client: client}
	plan := weeklyReport()
	plan.FolderID = types.StringValue("missing")
	_, diags := createReport(t, r, plan)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), `folder_type = "reports"`) {
		t.Errorf("want a folder diagnostic, got %v", diags)
	}

	plan = weeklyReport()
	if _, diags := createReport(t, r, plan); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	_, diags = createReport(t, r, plan)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "name already used") {
		t.Errorf("want a duplicate-name diagnostic, got %v", diags)
	}
}

// Once and cron frequencies read back with interval 0; others drop the cron.
func TestReportFrequencyNormalization(t *testing.T) {
	t.Parallel()
	_, client := newFakeReports(t)
	r := &ReportResource{client: client}
	plan := weeklyReport()
	plan.Frequency = testFreq(ReportFrequencyModel{
		Type: types.StringValue("cron"), Interval: types.Int64Value(0),
		Cron: types.StringValue("0 0 9 * * 1"), AlignTime: types.BoolValue(true),
	})
	got, diags := createReport(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if f := freqOf(got); f.Interval.ValueInt64() != 0 || f.Cron.ValueString() != "0 0 9 * * 1" {
		t.Errorf("cron frequency: %+v", f)
	}
}

// An update sends the full report, refuses a name another report in the
// folder has, and moves the report when folder_id changed.
func TestReportUpdateRenameAndMove(t *testing.T) {
	t.Parallel()
	fake, client := newFakeReports(t)
	r := &ReportResource{client: client}
	other := weeklyReport()
	other.Name = types.StringValue("tf_other")
	other.FolderID = types.StringValue("default")
	if _, diags := createReport(t, r, other); diags.HasError() {
		t.Fatalf("create other: %v", diags)
	}
	state, diags := createReport(t, r, weeklyReport())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}

	clash := state
	clash.FolderID = types.StringValue("default")
	clash.Name = types.StringValue("tf_other")
	req, resp := updateRequest(t, r, clash, state, clash)
	r.Update(context.Background(), req, resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "already used") {
		t.Fatalf("want a name clash, got %v", resp.Diagnostics)
	}
	if fake.lastPut != nil {
		t.Errorf("PUT sent despite the clash")
	}

	next := state
	next.FolderID = types.StringValue("default")
	next.Name = types.StringValue("tf_weekly_renamed")
	next.Enabled = types.BoolValue(true)
	next.Emails = types.SetNull(types.StringType)
	req, resp = updateRequest(t, r, next, state, next)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	if fake.lastPut["name"] != "tf_weekly_renamed" || fake.lastPut["enabled"] != true {
		t.Errorf("PUT body: %v", fake.lastPut)
	}
	if d, ok := fake.lastPut["destinations"].([]any); !ok || len(d) != 0 {
		t.Errorf("PUT destinations: want [], got %v", fake.lastPut["destinations"])
	}
	if fake.folders["rep2"] != "default" {
		t.Errorf("not moved: %v (%v)", fake.folders, fake.calls)
	}
	got := reportState(t, resp.State)
	if got.FolderID.ValueString() != "default" || !got.Emails.IsNull() {
		t.Errorf("state: folder %v emails %v", got.FolderID, got.Emails)
	}
}

// A report deleted outside Terraform leaves state, and a destroy of a missing
// report succeeds.
func TestReportReadRemovesMissingAndDeleteIsIdempotent(t *testing.T) {
	t.Parallel()
	fake, client := newFakeReports(t)
	r := &ReportResource{client: client}
	state, diags := createReport(t, r, weeklyReport())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	delete(fake.rows, "rep1")
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("read: diags %v, state null %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
	dresp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, dresp)
	if dresp.Diagnostics.HasError() {
		t.Errorf("delete of a missing report: %v", dresp.Diagnostics)
	}
}

// A read picks up a move made in the UI from the list, since a GET does not
// carry the folder.
func TestReportReadFindsFolder(t *testing.T) {
	t.Parallel()
	fake, client := newFakeReports(t)
	r := &ReportResource{client: client}
	state, diags := createReport(t, r, weeklyReport())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.folders["rep1"] = "elsewhere"
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if got := reportState(t, resp.State); got.FolderID.ValueString() != "elsewhere" {
		t.Errorf("folder: got %v", got.FolderID)
	}
}

func TestReportImport(t *testing.T) {
	t.Parallel()
	_, client := newFakeReports(t)
	r := &ReportResource{client: client}
	if _, diags := createReport(t, r, weeklyReport()); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	for _, id := range []string{"default/rep1", "rep1"} {
		p := tfValue(t, r, weeklyReport())
		resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("import %s: %v", id, resp.Diagnostics)
		}
		got := reportState(t, resp.State)
		if got.ID.ValueString() != "default/rep1" || got.FolderID.ValueString() != "reports1" ||
			got.Start.ValueString() != "2027-01-04T08:00:00Z" || len(got.Dashboards.Elements()) != 2 {
			t.Errorf("import %s: got %+v", id, got)
		}
	}
	p := tfValue(t, r, weeklyReport())
	resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: "a/b/c"}, resp)
	if !resp.Diagnostics.HasError() {
		t.Errorf("import of a malformed ID succeeded")
	}
}

// ModifyPlan plans the interval and the period the server will store when the
// configuration leaves them out, also over a value read from the server, so
// a change made in the UI shows as drift.
func TestReportModifyPlan(t *testing.T) {
	t.Parallel()
	r := &ReportResource{}
	for name, tc := range map[string]struct {
		freqType     string
		from, to     string
		prior        bool
		wantInterval int64
		wantPeriod   types.String
	}{
		"weeks":         {"weeks", "", "", false, 1, types.StringValue("1w")},
		"weeks drifted": {"weeks", "", "", true, 1, types.StringValue("1w")},
		"once":          {"once", "", "", false, 0, types.StringValue("1w")},
		"absolute":      {"cron", "2026-11-01T00:00:00Z", "2026-11-02T00:00:00Z", false, 0, types.StringNull()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			build := func(interval types.Int64, period types.String) ReportResourceModel {
				m := weeklyReport()
				m.Start = types.StringValue("2099-01-01T00:00:00Z")
				editFreq(&m, func(f *ReportFrequencyModel) { f.Type, f.Interval = types.StringValue(tc.freqType), interval })
				attrs := reportDashboard("d1", "", tc.from, tc.to).(types.Object).Attributes()
				attrs["period"] = period
				m.Dashboards = types.ListValueMust(reportDashboardObjType,
					[]attr.Value{types.ObjectValueMust(reportDashboardAttrTy, attrs)})
				return m
			}
			plan := build(types.Int64Unknown(), types.StringUnknown())
			if tc.prior {
				// Nothing else changed: the plan carries what the last read found.
				plan = build(types.Int64Value(3), types.StringValue("6h"))
			}
			p := tfValue(t, r, plan)
			c := tfValue(t, r, build(types.Int64Null(), types.StringNull()))
			req := resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(c), State: tfsdk.State{Schema: p.Schema,
				Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
			r.ModifyPlan(context.Background(), req, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("modify plan: %v", resp.Diagnostics)
			}
			var got ReportResourceModel
			resp.Plan.Get(context.Background(), &got)
			var dashboards []ReportDashboardModel
			got.Dashboards.ElementsAs(context.Background(), &dashboards, false)
			if freqOf(got).Interval.ValueInt64() != tc.wantInterval || !dashboards[0].Period.Equal(tc.wantPeriod) {
				t.Errorf("interval %v period %v", freqOf(got).Interval, dashboards[0].Period)
			}
			if resp.Diagnostics.WarningsCount() != 0 {
				t.Errorf("unexpected warning: %v", resp.Diagnostics)
			}
		})
	}
}

// An enabled report with a start in the past is sent on save; the plan says so.
func TestReportModifyPlanWarnsOfPastStart(t *testing.T) {
	t.Parallel()
	r := &ReportResource{}
	for name, tc := range map[string]struct {
		enabled  bool
		freqType string
		want     bool
	}{
		"enabled":  {true, "weeks", true},
		"disabled": {false, "weeks", false},
		"cron":     {true, "cron", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := weeklyReport()
			plan.Start = types.StringValue("2020-01-01T00:00:00Z")
			plan.Enabled = types.BoolValue(tc.enabled)
			editFreq(&plan, func(f *ReportFrequencyModel) { f.Type = types.StringValue(tc.freqType) })
			p := tfValue(t, r, plan)
			req := resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p), State: tfsdk.State{Schema: p.Schema,
				Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
			r.ModifyPlan(context.Background(), req, resp)
			if got := resp.Diagnostics.WarningsCount() > 0; got != tc.want {
				t.Errorf("warning: %v, want %v (%v)", got, tc.want, resp.Diagnostics)
			}
		})
	}
	// An unchanged report is not saved, so no warning.
	plan := weeklyReport()
	plan.Start = types.StringValue("2020-01-01T00:00:00Z")
	plan.Enabled = types.BoolValue(true)
	p := tfValue(t, r, plan)
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p), State: p}, resp)
	if resp.Diagnostics.WarningsCount() != 0 {
		t.Errorf("warning on an unchanged report: %v", resp.Diagnostics)
	}
}

func TestReportValidateConfig(t *testing.T) {
	t.Parallel()
	dash := func(mod func(map[string]attr.Value)) types.List {
		attrs := reportDashboard("d1", "", "", "").(types.Object).Attributes()
		attrs["report_type"] = types.StringNull()
		attrs["email_attachment_type"] = types.StringNull()
		attrs["folder_id"] = types.StringNull()
		if mod != nil {
			mod(attrs)
		}
		return types.ListValueMust(reportDashboardObjType, []attr.Value{types.ObjectValueMust(reportDashboardAttrTy, attrs)})
	}
	cases := map[string]struct {
		mod  func(*ReportResourceModel)
		want string
	}{
		"valid":             {func(*ReportResourceModel) {}, ""},
		"no frequency":      {func(m *ReportResourceModel) { m.Frequency = types.ObjectNull(reportFrequencyAttrTy) }, "Missing frequency"},
		"unknown frequency": {func(m *ReportResourceModel) { m.Frequency = types.ObjectUnknown(reportFrequencyAttrTy) }, ""},
		"no type": {func(m *ReportResourceModel) {
			editFreq(m, func(f *ReportFrequencyModel) { f.Type = types.StringNull() })
		}, "Missing frequency type"},
		"cron missing": {func(m *ReportResourceModel) {
			editFreq(m, func(f *ReportFrequencyModel) { f.Type = types.StringValue("cron") })
		}, "Missing cron"},
		"cron five fields": {func(m *ReportResourceModel) {
			editFreqCron(m, "0 9 * * 1")
		}, "Invalid cron"},
		"cron star second": {func(m *ReportResourceModel) {
			editFreqCron(m, "*/5 0 9 * * 1")
		}, "Invalid cron"},
		"cron on weeks": {func(m *ReportResourceModel) {
			editFreq(m, func(f *ReportFrequencyModel) { f.Cron = types.StringValue("0 0 9 * * 1") })
		}, "cron applies"},
		"interval on once": {func(m *ReportResourceModel) {
			editFreq(m, func(f *ReportFrequencyModel) { f.Type, f.Interval = types.StringValue("once"), types.Int64Value(2) })
		}, "interval does not apply"},
		"no dashboards": {func(m *ReportResourceModel) {
			m.Dashboards = types.ListValueMust(reportDashboardObjType, []attr.Value{})
		}, "Missing dashboard"},
		"dashboard twice": {func(m *ReportResourceModel) {
			d := dash(nil).Elements()[0]
			m.Dashboards = types.ListValueMust(reportDashboardObjType, []attr.Value{d, d})
		}, "Dashboard listed twice"},
		"from without to": {func(m *ReportResourceModel) {
			m.Dashboards = dash(func(a map[string]attr.Value) { a["from"] = types.StringValue("2026-01-01T00:00:00Z") })
		}, "Incomplete fixed period"},
		"period and range": {func(m *ReportResourceModel) {
			m.Dashboards = dash(func(a map[string]attr.Value) {
				a["from"], a["to"], a["period"] = types.StringValue("2026-01-01T00:00:00Z"),
					types.StringValue("2026-01-02T00:00:00Z"), types.StringValue("1d")
			})
		}, "Both a period"},
		"range backwards": {func(m *ReportResourceModel) {
			m.Dashboards = dash(func(a map[string]attr.Value) {
				a["from"], a["to"] = types.StringValue("2026-01-02T00:00:00Z"), types.StringValue("2026-01-01T00:00:00Z")
			})
		}, "End before start"},
		"width only": {func(m *ReportResourceModel) {
			m.Dashboards = dash(func(a map[string]attr.Value) { a["attachment_width"] = types.Int64Value(800) })
		}, "Incomplete attachment"},
		"inline pdf by default": {func(m *ReportResourceModel) {
			m.Dashboards = dash(func(a map[string]attr.Value) { a["email_attachment_type"] = types.StringValue("inline") })
		}, "A PDF cannot be inline"},
		"inline png": {func(m *ReportResourceModel) {
			m.Dashboards = dash(func(a map[string]attr.Value) {
				a["email_attachment_type"], a["report_type"] = types.StringValue("inline"), types.StringValue("png")
			})
		}, ""},
		"unknown dashboards": {func(m *ReportResourceModel) { m.Dashboards = types.ListUnknown(reportDashboardObjType) }, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := weeklyReport()
			editFreq(&m, func(f *ReportFrequencyModel) { f.Interval = types.Int64Null() })
			m.Dashboards = dash(nil)
			tc.mod(&m)
			var diags diag.Diagnostics
			validateReportConfig(context.Background(), &m, &diags)
			if tc.want == "" {
				if diags.HasError() {
					t.Errorf("unexpected: %v", diags)
				}
				return
			}
			if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), tc.want) {
				t.Errorf("want %q, got %v", tc.want, diags)
			}
		})
	}
}

func TestOrderReportDashboards(t *testing.T) {
	t.Parallel()
	server := []ReportDashboardAPI{{Dashboard: "c"}, {Dashboard: "a"}, {Dashboard: "x"}, {Dashboard: "b"}}
	prior := []ReportDashboardModel{{DashboardID: types.StringValue("a")}, {DashboardID: types.StringValue("b")},
		{DashboardID: types.StringValue("c")}}
	var got []string
	for _, d := range orderReportDashboards(server, prior) {
		got = append(got, d.Dashboard)
	}
	if strings.Join(got, ",") != "a,b,c,x" {
		t.Errorf("order: %v", got)
	}
}

func TestReportErrorDiag(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`{"code":500,"message":"SMTP configuration not enabled"}`:               "ZO_SMTP_ENABLED",
		`{"code":500,"message":"Chrome not enabled"}`:                           "ZO_CHROME_PATH",
		`{"code":500,"message":"Report username and password ENVs not set"}`:    "ZO_REPORT_USER_PASSWORD",
		`{"code":500,"message":"Dashboard not found."}`:                         "openobserve_dashboard",
		`{"code":400,"message":"Some dashboards/tabs not found"}`:               "tabId",
		`{"code":500,"message":"Report folder not found."}`:                     "folder_type",
		`{"code":400,"message":"Report already exists"}`:                        "unique within a folder",
		`{"code":403,"message":"Unauthorized Access"}`:                          "permission",
		`{"code":400,"message":"Atleast one tab is required"}`:                  "Atleast one tab",
		`{"code":400,"message":"Report tz_offset must be strictly between"}`:    "tz_offset",
		`{"code":400,"message":"Report name cannot contain '/'"}`:               "cannot contain",
		`{"code":404,"message":"Report not found"}`:                             "Report not found",
		`{"code":400,"message":"Inline attachment type is only supported"}`:     "Inline",
		`{"code":400,"message":"Atleast one dashboard is required"}`:            "dashboard",
		`{"code":400,"message":"Report frequency interval cannot be negative"}`: "negative",
	} {
		status := 400
		_, _ = fmt.Sscanf(body, `{"code":%d`, &status)
		_, detail := reportErrorDiag("creating", &apiError{StatusCode: status, Body: body})
		if !strings.Contains(detail, want) {
			t.Errorf("%s: detail %q lacks %q", body, detail, want)
		}
	}
}

func TestCheckReportCron(t *testing.T) {
	t.Parallel()
	for cron, ok := range map[string]bool{
		"0 0 9 * * 1":      true,
		"0 */5 * * * *":    true,
		"0 0 0 1 1 * 2030": true,
		"0 9 * * 1":        false,
		"* 0 9 * * 1":      false,
		"*/10 * * * * *":   false,
		" 0 0 9 * * 1":     false,
		"@weekly":          true,
		"@daily":           true,
		"@dailyish":        false,
	} {
		if err := checkReportCron(cron); (err == nil) != ok {
			t.Errorf("%q: err %v, want ok %v", cron, err, ok)
		}
	}
}

func TestReportNameValidator(t *testing.T) {
	t.Parallel()
	for name, ok := range map[string]bool{
		"weekly-report_1": true, "weekly report": false, "a/b": false, "a:b": false, "it's": false,
		"a\u00a0b": false, "50%": false, "": false,
	} {
		resp := &validator.StringResponse{}
		reportNameValidator{}.ValidateString(context.Background(),
			validator.StringRequest{Path: path.Root("name"), ConfigValue: types.StringValue(name)}, resp)
		if resp.Diagnostics.HasError() == ok {
			t.Errorf("%q: error %v, want ok %v", name, resp.Diagnostics.HasError(), ok)
		}
	}
}

// A recipient the server holds twice reads back once.
func TestReportReadDeduplicatesEmails(t *testing.T) {
	t.Parallel()
	var diags diag.Diagnostics
	m := ReportResourceModel{Dashboards: types.ListNull(reportDashboardObjType)}
	applyReportToModel(context.Background(), &ReportAPI{
		Name: "r", Frequency: ReportFrequencyAPI{Type: "weeks", Interval: 1},
		Destinations: []ReportDestinationAPI{{Email: "a@example.com"}, {Email: "a@example.com"}},
	}, &m, &diags)
	if diags.HasError() || len(m.Emails.Elements()) != 1 {
		t.Errorf("emails %v, diags %v", m.Emails, diags)
	}
}

func testFreq(f ReportFrequencyModel) types.Object {
	return types.ObjectValueMust(reportFrequencyAttrTy, map[string]attr.Value{
		"type": f.Type, "interval": f.Interval, "cron": f.Cron, "align_time": f.AlignTime,
	})
}

func freqOf(m ReportResourceModel) ReportFrequencyModel {
	var diags diag.Diagnostics
	f := reportFrequency(context.Background(), m.Frequency, &diags)
	if f == nil || diags.HasError() {
		panic(fmt.Sprintf("no frequency: %v", diags))
	}
	return *f
}

func editFreq(m *ReportResourceModel, edit func(*ReportFrequencyModel)) {
	f := freqOf(*m)
	edit(&f)
	m.Frequency = testFreq(f)
}

func editFreqCron(m *ReportResourceModel, cron string) {
	editFreq(m, func(f *ReportFrequencyModel) { f.Type, f.Cron = types.StringValue("cron"), types.StringValue(cron) })
}
