package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeOrgSettings stands in for /api/{org}/settings as v1.2.0 serves it: a
// POST merges the fields the server applies and ignores the others
// (streaming_aggregation_enabled, min_auto_refresh_interval, and
// claim_parser_function on an open-source build), and refuses a body with
// nothing it applies.
type fakeOrgSettings struct {
	t     *testing.T
	mu    sync.Mutex
	data  map[string]any
	posts []map[string]any
	calls []string
	oss   bool
}

func newFakeOrgSettings(t *testing.T) (*fakeOrgSettings, *Client) {
	t.Helper()
	f := &fakeOrgSettings{t: t, data: map[string]any{
		"scrape_interval": 15.0, "trace_id_field_name": "trace_id", "span_id_field_name": "span_id",
		"toggle_ingestion_logs": false, "streaming_aggregation_enabled": true, "enable_streaming_search": false,
		"min_auto_refresh_interval": 5.0, "usage_stream_enabled": false, "red_insights_enabled": false,
		"ai_rca_thread_tool_output": false, "claim_parser_function": "", "cross_links": []any{},
		"org_storage_enabled": false,
	}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeOrgSettings) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	if r.URL.Path != "/api/default/settings" {
		http.Error(w, "unexpected path", http.StatusTeapot)
		return
	}
	if f.oss {
		delete(f.data, "claim_parser_function")
	}
	if r.Method == http.MethodPost {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("POST body: %v", err)
		}
		f.posts = append(f.posts, body)
		applied := false
		for k, v := range body {
			switch k {
			case "streaming_aggregation_enabled", "min_auto_refresh_interval":
				continue
			case "claim_parser_function":
				if f.oss {
					continue
				}
			}
			f.data[k] = v
			applied = true
		}
		if !applied {
			http.Error(w, `{"code":400,"message":"No valid field found"}`, http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"successful":"true"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": f.data})
}

var orgSettingsCrossLinkObjType = types.ObjectType{AttrTypes: orgSettingsCrossLinkAttrTypes}

// orgSettingsConfig is a configuration that sets nothing; tests set fields.
func orgSettingsConfig() OrgSettingsResourceModel {
	return OrgSettingsResourceModel{
		ID: types.StringNull(), OrgID: types.StringNull(), ScrapeInterval: types.Int64Null(),
		TraceIDFieldName: types.StringNull(), SpanIDFieldName: types.StringNull(),
		ToggleIngestionLogs: types.BoolNull(), EnableStreamingSearch: types.BoolNull(),
		LightModeThemeColor: types.StringNull(), DarkModeThemeColor: types.StringNull(),
		MaxSeriesPerQuery: types.Int64Null(), UsageStreamEnabled: types.BoolNull(),
		RedInsightsEnabled: types.BoolNull(), AIRCAThreadToolOutput: types.BoolNull(),
		ClaimParserFunction: types.StringNull(), CrossLinks: types.ListNull(orgSettingsCrossLinkObjType),
		StreamingAggregationEnabled: types.BoolNull(), MinAutoRefreshInterval: types.Int64Null(),
	}
}

// orgSettingsPlanFor is the plan Terraform makes for a create from config:
// every attribute the configuration leaves out is unknown.
func orgSettingsPlanFor(c OrgSettingsResourceModel) OrgSettingsResourceModel {
	p := c
	unknownString := func(v *types.String) {
		if v.IsNull() {
			*v = types.StringUnknown()
		}
	}
	unknownBool := func(v *types.Bool) {
		if v.IsNull() {
			*v = types.BoolUnknown()
		}
	}
	unknownInt := func(v *types.Int64) {
		if v.IsNull() {
			*v = types.Int64Unknown()
		}
	}
	for _, v := range []*types.String{&p.ID, &p.OrgID, &p.TraceIDFieldName, &p.SpanIDFieldName,
		&p.LightModeThemeColor, &p.DarkModeThemeColor, &p.ClaimParserFunction} {
		unknownString(v)
	}
	for _, v := range []*types.Bool{&p.ToggleIngestionLogs, &p.EnableStreamingSearch, &p.UsageStreamEnabled,
		&p.RedInsightsEnabled, &p.AIRCAThreadToolOutput, &p.StreamingAggregationEnabled} {
		unknownBool(v)
	}
	for _, v := range []*types.Int64{&p.ScrapeInterval, &p.MaxSeriesPerQuery, &p.MinAutoRefreshInterval} {
		unknownInt(v)
	}
	if p.CrossLinks.IsNull() {
		p.CrossLinks = types.ListUnknown(orgSettingsCrossLinkObjType)
	}
	return p
}

func createOrgSettings(t *testing.T, r *OrgSettingsResource, config OrgSettingsResourceModel) (OrgSettingsResourceModel, diag.Diagnostics) {
	t.Helper()
	c := tfValue(t, r, config)
	p := tfValue(t, r, orgSettingsPlanFor(config))
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(c)}, resp)
	var m OrgSettingsResourceModel
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	}
	return m, resp.Diagnostics
}

func crossLink(name, url string, fields ...string) attr.Value {
	f := []attr.Value{}
	for _, s := range fields {
		f = append(f, types.StringValue(s))
	}
	return types.ObjectValueMust(orgSettingsCrossLinkAttrTypes, map[string]attr.Value{
		"name": types.StringValue(name), "url": types.StringValue(url),
		"fields": types.ListValueMust(types.StringType, f),
	})
}

// A create sends only what the configuration sets, and reads everything else
// from the server, read-only attributes included.
func TestOrgSettingsCreateSendsOnlyConfigured(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOrgSettings(t)
	r := &OrgSettingsResource{client: client, readBackDelay: time.Millisecond}
	cfg := orgSettingsConfig()
	cfg.ScrapeInterval = types.Int64Value(30)
	cfg.ToggleIngestionLogs = types.BoolValue(false)
	cfg.CrossLinks = types.ListValueMust(orgSettingsCrossLinkObjType, []attr.Value{
		crossLink("trace", "https://t.example.com/{trace_id}", "trace_id"),
		crossLink("any", "https://a.example.com/"),
	})

	got, diags := createOrgSettings(t, r, cfg)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	sent := fake.posts[0]
	if len(sent) != 3 || sent["scrape_interval"] != 30.0 || sent["toggle_ingestion_logs"] != false {
		t.Errorf("POST body: %v", sent)
	}
	links := sent["cross_links"].([]any)
	if first := links[0].(map[string]any); first["name"] != "trace" ||
		first["fields"].([]any)[0].(map[string]any)["name"] != "trace_id" {
		t.Errorf("cross_links sent: %v", links)
	}
	if f, ok := links[1].(map[string]any)["fields"].([]any); !ok || len(f) != 0 {
		t.Errorf("empty fields sent as %#v", links[1].(map[string]any)["fields"])
	}
	if got.ScrapeInterval.ValueInt64() != 30 || got.TraceIDFieldName.ValueString() != "trace_id" ||
		!got.StreamingAggregationEnabled.ValueBool() || got.MinAutoRefreshInterval.ValueInt64() != 5 ||
		!got.MaxSeriesPerQuery.IsNull() || !got.LightModeThemeColor.IsNull() {
		t.Errorf("state: %+v", got)
	}
	if !got.CrossLinks.Equal(cfg.CrossLinks) {
		t.Errorf("cross_links: %v", got.CrossLinks)
	}
}

// A configuration that sets nothing adopts the settings without a POST, which
// the server would refuse.
func TestOrgSettingsCreateEmpty(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOrgSettings(t)
	r := &OrgSettingsResource{client: client, readBackDelay: time.Millisecond}
	got, diags := createOrgSettings(t, r, orgSettingsConfig())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if len(fake.posts) != 0 {
		t.Errorf("POST sent: %v", fake.posts)
	}
	if got.ID.ValueString() != "default" || got.ScrapeInterval.ValueInt64() != 15 || got.CrossLinks.IsNull() {
		t.Errorf("state: %+v", got)
	}
}

// A setting the server accepts and drops fails the apply with a diagnostic
// naming it, rather than an inconsistent result.
func TestOrgSettingsIgnoredFieldFails(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOrgSettings(t)
	fake.oss = true
	r := &OrgSettingsResource{client: client, readBackDelay: time.Millisecond}
	cfg := orgSettingsConfig()
	cfg.ClaimParserFunction = types.StringValue("map_claims")
	cfg.ScrapeInterval = types.Int64Value(10)
	_, diags := createOrgSettings(t, r, cfg)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "claim_parser_function") ||
		strings.Contains(diags.Errors()[0].Detail(), "scrape_interval") {
		t.Errorf("want a diagnostic naming claim_parser_function only, got %v", diags)
	}
}

// An update sends what is configured; an attribute removed from the
// configuration is not sent, so the server keeps it.
func TestOrgSettingsUpdateKeepsUnmanaged(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOrgSettings(t)
	r := &OrgSettingsResource{client: client, readBackDelay: time.Millisecond}
	cfg := orgSettingsConfig()
	cfg.ScrapeInterval = types.Int64Value(30)
	cfg.MaxSeriesPerQuery = types.Int64Value(5000)
	state, diags := createOrgSettings(t, r, cfg)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	next := orgSettingsConfig()
	next.EnableStreamingSearch = types.BoolValue(true)
	plan := state
	plan.EnableStreamingSearch = types.BoolValue(true)
	req, resp := updateRequest(t, r, plan, state, next)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	if last := fake.posts[len(fake.posts)-1]; len(last) != 1 || last["enable_streaming_search"] != true {
		t.Errorf("update body: %v", last)
	}
	var got OrgSettingsResourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &got)...)
	if got.ScrapeInterval.ValueInt64() != 30 || got.MaxSeriesPerQuery.ValueInt64() != 5000 || !got.EnableStreamingSearch.ValueBool() {
		t.Errorf("state: %+v", got)
	}
}

// Destroy changes nothing on the server.
func TestOrgSettingsDeleteForgets(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOrgSettings(t)
	r := &OrgSettingsResource{client: client, readBackDelay: time.Millisecond}
	cfg := orgSettingsConfig()
	cfg.ScrapeInterval = types.Int64Value(30)
	state, diags := createOrgSettings(t, r, cfg)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.calls = nil
	st := tfValue(t, r, state)
	resp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || len(fake.calls) != 0 {
		t.Errorf("delete: %v, calls %v", resp.Diagnostics, fake.calls)
	}
}

func TestOrgSettingsImport(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOrgSettings(t)
	fake.data["cross_links"] = []any{map[string]any{"name": "x", "url": "https://x.example.com",
		"fields": []any{map[string]any{"name": "f", "alias": "f_alias"}}}}
	fake.data["light_mode_theme_color"] = "#3F7994"
	r := &OrgSettingsResource{client: client, readBackDelay: time.Millisecond}
	st := tfValue(t, r, orgSettingsConfig())
	for id, wantErr := range map[string]bool{"default": false, "": true, "a/b": true} {
		resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: st.Schema, Raw: tftypes.NewValue(st.Schema.Type().TerraformType(context.Background()), nil)}}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("import %q: %v", id, resp.Diagnostics)
			continue
		}
		if wantErr {
			continue
		}
		var got OrgSettingsResourceModel
		resp.Diagnostics.Append(resp.State.Get(context.Background(), &got)...)
		want := types.ListValueMust(orgSettingsCrossLinkObjType, []attr.Value{crossLink("x", "https://x.example.com", "f")})
		if !got.CrossLinks.Equal(want) || got.LightModeThemeColor.ValueString() != "#3F7994" || got.OrgID.ValueString() != "default" {
			t.Errorf("import: %+v", got)
		}
	}
}

// On an open-source server a write of only claim_parser_function applies
// nothing; the diagnostic says it needs Enterprise.
func TestOrgSettingsOnlyEnterpriseFieldOnOpenSource(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOrgSettings(t)
	fake.oss = true
	r := &OrgSettingsResource{client: client, readBackDelay: time.Millisecond}
	cfg := orgSettingsConfig()
	cfg.ClaimParserFunction = types.StringValue("map_claims")
	_, diags := createOrgSettings(t, r, cfg)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "Enterprise") {
		t.Errorf("want an Enterprise diagnostic, got %v", diags)
	}
}

// A read-back that lags the write, as from another node's cache, is retried.
func TestOrgSettingsReadBackRetries(t *testing.T) {
	t.Parallel()
	fake, _ := newFakeOrgSettings(t)
	var mu sync.Mutex
	stale := 2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fake.mu.Lock()
		posted := len(fake.posts) > 0
		fake.mu.Unlock()
		mu.Lock()
		serveStale := req.Method == http.MethodGet && posted && stale > 0
		if serveStale {
			stale--
		}
		mu.Unlock()
		if serveStale {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"scrape_interval": 15.0}})
			return
		}
		fake.serve(w, req)
	}))
	t.Cleanup(srv.Close)
	r := &OrgSettingsResource{client: newClient(srv.URL, "u", "p", "default"), readBackDelay: time.Millisecond}
	cfg := orgSettingsConfig()
	cfg.ScrapeInterval = types.Int64Value(30)
	got, diags := createOrgSettings(t, r, cfg)
	mu.Lock()
	left := stale
	mu.Unlock()
	if diags.HasError() || got.ScrapeInterval.ValueInt64() != 30 || left != 0 {
		t.Errorf("create: %v, scrape_interval %v, stale reads left %d", diags, got.ScrapeInterval, left)
	}
}
