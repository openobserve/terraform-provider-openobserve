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

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeIncidentIntegrations stands in for /api/v2/{org}/incidents/integrations
// with the v1.2.0 rules the provider depends on: the list is the only read and
// it creates the built-in "default" integration, names are unique per org, a
// PATCH or an enable on a missing id succeeds without doing anything, the
// default integration cannot be deleted, and the token and URL are withheld
// from a caller who may not rotate them.
type fakeIncidentIntegrations struct {
	t      *testing.T
	mu     sync.Mutex
	rows   []map[string]any
	nextID int
	calls  []string
	bodies map[string]map[string]any
	// mode is "oss" (403 Not Supported), "disabled" (403 not enabled) or "".
	mode string
	// withhold drops the token and the URL from the list.
	withhold bool
}

func newFakeIncidentIntegrations(t *testing.T) (*fakeIncidentIntegrations, *Client) {
	t.Helper()
	f := &fakeIncidentIntegrations{t: t, bodies: map[string]map[string]any{}}
	f.rows = []map[string]any{f.row("int0", "default", "auto", map[string]any{}, []any{})}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeIncidentIntegrations) row(id, name, sourceType string, config map[string]any, dest []any) map[string]any {
	token := "o2iat_" + id + "_1"
	return map[string]any{
		"id": id, "org_id": "default", "name": name, "source_type": sourceType, "token": token,
		"enabled": true, "config": config, "destinations": dest, "created_by": "root@example.com",
		"created_at": 1, "updated_at": 1, "url": "/api/v2/default/incidents/events/" + token,
	}
}

func (f *fakeIncidentIntegrations) find(id string) (int, map[string]any) {
	for i, r := range f.rows {
		if r["id"] == id {
			return i, r
		}
	}
	return -1, nil
}

func (f *fakeIncidentIntegrations) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rest := strings.TrimPrefix(r.URL.Path, "/api/v2/default/incidents/integrations")
	f.calls = append(f.calls, r.Method+" "+rest)
	switch f.mode {
	case "oss":
		http.Error(w, `{"code":403,"message":"Not Supported"}`, http.StatusForbidden)
		return
	case "disabled":
		http.Error(w, `{"code":403,"message":"External alert sources not enabled"}`, http.StatusForbidden)
		return
	}
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("%s %s: body is not JSON: %v", r.Method, r.URL.Path, err)
		}
	}
	f.bodies[r.Method+" "+rest] = body
	switch {
	case r.Method == http.MethodGet && rest == "":
		out := []map[string]any{}
		for _, row := range f.rows {
			c := map[string]any{}
			for k, v := range row {
				c[k] = v
			}
			if f.withhold {
				delete(c, "token")
				delete(c, "url")
			}
			out = append(out, c)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"integrations": out})
	case r.Method == http.MethodPost && rest == "":
		for _, row := range f.rows {
			if row["name"] == body["name"] {
				http.Error(w, fmt.Sprintf(`{"code":400,"message":"incident integration '%s' already exists in org"}`,
					body["name"]), http.StatusBadRequest)
				return
			}
		}
		f.nextID++
		cfg, _ := body["config"].(map[string]any)
		if cfg == nil {
			cfg = map[string]any{}
		}
		st, _ := body["source_type"].(string)
		if st == "" {
			st = "auto"
		}
		dest, _ := body["destinations"].([]any)
		if dest == nil {
			dest = []any{}
		}
		row := f.row(fmt.Sprintf("int%d", f.nextID), body["name"].(string), st, cfg, dest)
		f.rows = append(f.rows, row)
		_ = json.NewEncoder(w).Encode(row)
	case r.Method == http.MethodPatch && strings.HasSuffix(rest, "/enable"):
		if _, row := f.find(strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/enable")); row != nil {
			row["enabled"] = body["enabled"]
		}
		_, _ = w.Write([]byte(`{"code":200,"message":"updated"}`))
	case r.Method == http.MethodPost && strings.HasSuffix(rest, "/rotate"):
		_, row := f.find(strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/rotate"))
		token := "o2iat_rotated"
		if row != nil {
			row["token"] = token
			row["url"] = "/api/v2/default/incidents/events/" + token
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": token})
	case r.Method == http.MethodPatch:
		if _, row := f.find(strings.TrimPrefix(rest, "/")); row != nil {
			if n, ok := body["name"]; ok {
				row["name"] = n
			}
			if d, ok := body["destinations"]; ok {
				row["destinations"] = d
			}
		}
		_, _ = w.Write([]byte(`{"code":200,"message":"updated"}`))
	case r.Method == http.MethodDelete:
		i, row := f.find(strings.TrimPrefix(rest, "/"))
		if row == nil {
			http.Error(w, `{"code":404,"message":"Integration not found"}`, http.StatusNotFound)
			return
		}
		if row["name"] == "default" {
			http.Error(w, `{"code":400,"message":"The default alert source cannot be deleted"}`, http.StatusBadRequest)
			return
		}
		f.rows = append(f.rows[:i], f.rows[i+1:]...)
		_, _ = w.Write([]byte(`{"code":200,"message":"deleted"}`))
	default:
		http.Error(w, "unexpected", http.StatusMethodNotAllowed)
	}
}

// ---------------------------------------------------------------------------
// Model helpers
// ---------------------------------------------------------------------------

func incidentIntegrationPlan(name string) IncidentIntegrationResourceModel {
	return IncidentIntegrationResourceModel{
		ID:                   types.StringUnknown(),
		IntegrationID:        types.StringUnknown(),
		OrgID:                types.StringUnknown(),
		Name:                 types.StringValue(name),
		SourceType:           types.StringValue("grafana"),
		Config:               types.StringValue(`{"team":"sre"}`),
		Destinations:         stringSetOf("sre-pages"),
		Enabled:              types.BoolValue(true),
		TokenRotationTrigger: types.StringNull(),
		Token:                types.StringUnknown(),
		URL:                  types.StringUnknown(),
	}
}

func incidentIntegrationState(t *testing.T, s tfsdk.State) IncidentIntegrationResourceModel {
	t.Helper()
	var m IncidentIntegrationResourceModel
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return m
}

func createIncidentIntegration(t *testing.T, r *IncidentIntegrationResource, plan IncidentIntegrationResourceModel) (IncidentIntegrationResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		return IncidentIntegrationResourceModel{}, resp.Diagnostics
	}
	return incidentIntegrationState(t, resp.State), resp.Diagnostics
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// A create sends name, source type, config and destinations, records the
// server's token and URL, and disables the new integration when asked.
func TestIncidentIntegrationCreate(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	plan := incidentIntegrationPlan("tf_grafana")
	plan.Enabled = types.BoolValue(false)

	got, diags := createIncidentIntegration(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	sent := fake.bodies["POST "]
	if sent["name"] != "tf_grafana" || sent["source_type"] != "grafana" ||
		sent["config"].(map[string]any)["team"] != "sre" || sent["destinations"].([]any)[0] != "sre-pages" {
		t.Errorf("create body: %v", sent)
	}
	if fake.bodies["PATCH /int1/enable"]["enabled"] != false {
		t.Errorf("enable body: %v (calls %v)", fake.bodies["PATCH /int1/enable"], fake.calls)
	}
	if got.ID.ValueString() != "default/int1" || got.Token.ValueString() != "o2iat_int1_1" ||
		got.URL.ValueString() != "/api/v2/default/incidents/events/o2iat_int1_1" || got.Enabled.ValueBool() {
		t.Errorf("state: %+v", got)
	}
	if got.Config.ValueString() != `{"team":"sre"}` {
		t.Errorf("config: %v", got.Config)
	}
}

// A create with no destinations sends an empty list, and the empty list reads
// back as an empty set rather than null.
func TestIncidentIntegrationCreateNoDestinations(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	plan := incidentIntegrationPlan("tf_bare")
	plan.Destinations = stringSetOf()
	plan.Config = types.StringValue("{}")
	got, diags := createIncidentIntegration(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if d, ok := fake.bodies["POST "]["destinations"].([]any); !ok || len(d) != 0 {
		t.Errorf("destinations sent: %#v", fake.bodies["POST "]["destinations"])
	}
	if got.Destinations.IsNull() || len(got.Destinations.Elements()) != 0 {
		t.Errorf("destinations: %v", got.Destinations)
	}
	if strings.Contains(strings.Join(fake.calls, ","), "/enable") {
		t.Errorf("enable called for an enabled integration: %v", fake.calls)
	}
}

// A taken name gets a diagnostic that says so and suggests importing.
func TestIncidentIntegrationCreateNameTaken(t *testing.T) {
	t.Parallel()
	_, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	if _, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_dup")); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	_, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_dup"))
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "name taken") {
		t.Errorf("want a name-taken diagnostic, got %v", diags)
	}
}

// An update patches the name and the destinations, switches enabled, and
// rotates the token when the trigger changes.
func TestIncidentIntegrationUpdate(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	plan := incidentIntegrationPlan("tf_grafana")
	plan.TokenRotationTrigger = types.StringValue("0")
	state, diags := createIncidentIntegration(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if strings.Contains(strings.Join(fake.calls, ","), "/rotate") {
		t.Errorf("create rotated the token: %v", fake.calls)
	}

	next := state
	next.Name = types.StringValue("tf_grafana_2")
	next.Destinations = stringSetOf()
	next.Enabled = types.BoolValue(false)
	next.TokenRotationTrigger = types.StringValue("1")
	next.Token = types.StringUnknown()
	next.URL = types.StringUnknown()
	req, resp := updateRequest(t, r, next, state, next)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	patch := fake.bodies["PATCH /int1"]
	if patch["name"] != "tf_grafana_2" {
		t.Errorf("patch name: %v", patch)
	}
	if d, ok := patch["destinations"].([]any); !ok || len(d) != 0 {
		t.Errorf("patch destinations: want [] to clear them, got %#v", patch["destinations"])
	}
	got := incidentIntegrationState(t, resp.State)
	if got.Token.ValueString() != "o2iat_rotated" || got.URL.ValueString() != "/api/v2/default/incidents/events/o2iat_rotated" {
		t.Errorf("token/url after rotation: %v %v", got.Token, got.URL)
	}
	if got.Enabled.ValueBool() || got.Name.ValueString() != "tf_grafana_2" {
		t.Errorf("state: %+v", got)
	}

	// An update that changes nothing the PATCH carries sends no PATCH, and an
	// unchanged trigger does not rotate.
	fake.calls = nil
	again := got
	again.Enabled = types.BoolValue(true)
	req, resp = updateRequest(t, r, again, got, again)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update 2: %v", resp.Diagnostics)
	}
	calls := strings.Join(fake.calls, ",")
	if strings.Contains(calls, "PATCH /int1,") || strings.HasSuffix(calls, "PATCH /int1") || strings.Contains(calls, "/rotate") {
		t.Errorf("unexpected calls: %s", calls)
	}
	if !strings.Contains(calls, "PATCH /int1/enable") {
		t.Errorf("enable not called: %s", calls)
	}
}

// A rename onto a name another integration uses is refused before the PATCH,
// which the server would answer with a 500 and the raw database error.
func TestIncidentIntegrationUpdateNameTaken(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	if _, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_a")); diags.HasError() {
		t.Fatalf("create a: %v", diags)
	}
	state, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_b"))
	if diags.HasError() {
		t.Fatalf("create b: %v", diags)
	}
	fake.calls = nil
	next := state
	next.Name = types.StringValue("tf_a")
	req, resp := updateRequest(t, r, next, state, next)
	r.Update(context.Background(), req, resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "already used by integration int1") {
		t.Fatalf("want a name-used diagnostic, got %v", resp.Diagnostics)
	}
	for _, c := range fake.calls {
		if strings.HasPrefix(c, "PATCH") {
			t.Errorf("a refused rename must not be sent: %v", fake.calls)
		}
	}

	// Keeping the name while other attributes change is not a conflict.
	next = state
	next.Enabled = types.BoolValue(false)
	req, resp = updateRequest(t, r, next, state, next)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Errorf("update keeping the name: %v", resp.Diagnostics)
	}
}

// An update of an integration deleted outside Terraform fails rather than
// reporting a PATCH that changed nothing.
func TestIncidentIntegrationUpdateMissing(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	state, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_gone"))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.rows = fake.rows[:1]
	next := state
	next.Name = types.StringValue("tf_gone_2")
	req, resp := updateRequest(t, r, next, state, next)
	r.Update(context.Background(), req, resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Summary(), "not found") {
		t.Errorf("want a not-found diagnostic, got %v", resp.Diagnostics)
	}
}

// A read keeps the token and URL in state when the server withholds them, and
// drops an integration that is gone.
func TestIncidentIntegrationRead(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	state, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_read"))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.withhold = true
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %v", resp.Diagnostics)
	}
	got := incidentIntegrationState(t, resp.State)
	if got.Token.ValueString() != "o2iat_int1_1" || got.URL.IsNull() {
		t.Errorf("withheld token not kept: %v %v", got.Token, got.URL)
	}

	fake.rows = fake.rows[:1]
	resp = &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("read of a missing integration: diags %v, removed %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
}

// Destroy deletes the integration, and a missing one is not an error.
func TestIncidentIntegrationDelete(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	state, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_del"))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	for i := 0; i < 2; i++ {
		st := tfValue(t, r, state)
		resp := &resource.DeleteResponse{State: st}
		r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("delete %d: %v", i, resp.Diagnostics)
		}
	}
	if len(fake.rows) != 1 || fake.rows[0]["name"] != "default" {
		t.Errorf("rows after delete: %v", fake.rows)
	}
}

// Import takes {org}/{id} or a bare id, and refuses the built-in integration.
func TestIncidentIntegrationImport(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	plan := incidentIntegrationPlan("tf_imp")
	if _, diags := createIncidentIntegration(t, r, plan); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	importOne := func(id string) (IncidentIntegrationResourceModel, diag.Diagnostics) {
		p := tfValue(t, r, plan)
		resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() {
			return IncidentIntegrationResourceModel{}, resp.Diagnostics
		}
		return incidentIntegrationState(t, resp.State), resp.Diagnostics
	}
	for _, id := range []string{"default/int1", "int1"} {
		got, diags := importOne(id)
		if diags.HasError() {
			t.Fatalf("import %s: %v", id, diags)
		}
		if got.ID.ValueString() != "default/int1" || got.Name.ValueString() != "tf_imp" ||
			got.Config.ValueString() != `{"team":"sre"}` || got.Token.ValueString() != "o2iat_int1_1" ||
			!got.TokenRotationTrigger.IsNull() {
			t.Errorf("import %s: %+v", id, got)
		}
	}
	if _, diags := importOne("int0"); !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "default") {
		t.Errorf("import of the default integration: %v", diags)
	}
	fake.mu.Lock()
	fake.rows = append(fake.rows, fake.row("int9", "tf_legacy", "auto", map[string]any{"destinations": []any{"a"}}, []any{"a"}))
	fake.mu.Unlock()
	if _, diags := importOne("int9"); !diags.HasError() ||
		!strings.Contains(diags.Errors()[0].Summary(), "destinations in its config") {
		t.Errorf("import of a legacy integration: %v", diags)
	}
	if _, diags := importOne("nope"); !diags.HasError() {
		t.Errorf("import of a missing integration succeeded")
	}
	if _, diags := importOne("a/b/c"); !diags.HasError() {
		t.Errorf("import of a malformed ID succeeded")
	}
}

// The diagnostics name the missing edition and the switched-off flag.
func TestIncidentIntegrationUnavailable(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"oss": "Enterprise", "disabled": "Incidents are disabled"} {
		fake, client := newFakeIncidentIntegrations(t)
		fake.mode = mode
		r := &IncidentIntegrationResource{client: client}
		_, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_x"))
		if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), want) {
			t.Errorf("%s: want %q, got %v", mode, want, diags)
		}
	}
}

func TestIncidentIntegrationValidateConfig(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		`{}`:                        "",
		`{"team":"sre"}`:            "",
		`[]`:                        "Invalid config",
		`not json`:                  "Invalid config",
		`null`:                      "Invalid config",
		`{"destinations":["a"]}`:    "Destinations in config",
		`{"destinations":[],"x":1}`: "Destinations in config",
	}
	for raw, want := range cases {
		var diags diag.Diagnostics
		validateIncidentIntegrationConfig(raw, &diags)
		switch {
		case want == "" && diags.HasError():
			t.Errorf("%s: unexpected %v", raw, diags)
		case want != "" && (!diags.HasError() || diags.Errors()[0].Summary() != want):
			t.Errorf("%s: want %q, got %v", raw, want, diags)
		}
	}
}

func TestIncidentIntegrationNameValidator(t *testing.T) {
	t.Parallel()
	for name, wantErr := range map[string]bool{"tf_ok": false, "   ": true, "default": true, "Default": false} {
		resp := &validator.StringResponse{}
		incidentIntegrationNameValidator{}.ValidateString(context.Background(),
			validator.StringRequest{Path: path.Root("name"), ConfigValue: types.StringValue(name)}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("%q: error %v, want %v", name, resp.Diagnostics.HasError(), wantErr)
		}
	}
}

func TestIncidentIntegrationRotates(t *testing.T) {
	t.Parallel()
	cases := []struct {
		plan, state types.String
		want        bool
	}{
		{types.StringNull(), types.StringNull(), false},
		{types.StringValue("1"), types.StringNull(), false},
		{types.StringValue("1"), types.StringValue("1"), false},
		{types.StringValue("2"), types.StringValue("1"), true},
		{types.StringNull(), types.StringValue("1"), false},
		{types.StringUnknown(), types.StringValue("1"), true},
		{types.StringUnknown(), types.StringNull(), false},
	}
	for _, c := range cases {
		if got := incidentIntegrationRotates(c.plan, c.state); got != c.want {
			t.Errorf("rotates(%v, %v) = %v, want %v", c.plan, c.state, got, c.want)
		}
	}
}

// A changed trigger plans the token and the URL as unknown; a first value
// does not.
func TestIncidentIntegrationModifyPlan(t *testing.T) {
	t.Parallel()
	r := &IncidentIntegrationResource{}
	state := incidentIntegrationPlan("tf_mp")
	state.ID = types.StringValue("default/int1")
	state.IntegrationID = types.StringValue("int1")
	state.OrgID = types.StringValue("default")
	state.Token = types.StringValue("o2iat_old")
	state.URL = types.StringValue("/api/v2/default/incidents/events/o2iat_old")
	for _, tc := range []struct {
		prior, next types.String
		unknown     bool
	}{
		{types.StringValue("1"), types.StringValue("2"), true},
		{types.StringValue("1"), types.StringValue("1"), false},
		{types.StringNull(), types.StringValue("1"), false},
	} {
		prior, next := state, state
		prior.TokenRotationTrigger, next.TokenRotationTrigger = tc.prior, tc.next
		p, s := tfValue(t, r, next), tfValue(t, r, prior)
		resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
		r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), State: s, Config: tfsdk.Config(p)}, resp)
		var got IncidentIntegrationResourceModel
		resp.Diagnostics.Append(resp.Plan.Get(context.Background(), &got)...)
		if resp.Diagnostics.HasError() || got.Token.IsUnknown() != tc.unknown || got.URL.IsUnknown() != tc.unknown {
			t.Errorf("%v -> %v: token %v url %v (%v)", tc.prior, tc.next, got.Token, got.URL, resp.Diagnostics)
		}
	}
}

// A refresh while incidents are switched off keeps the state with a warning.
func TestIncidentIntegrationReadWhenDisabled(t *testing.T) {
	t.Parallel()
	fake, client := newFakeIncidentIntegrations(t)
	r := &IncidentIntegrationResource{client: client}
	state, diags := createIncidentIntegration(t, r, incidentIntegrationPlan("tf_off"))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.mu.Lock()
	fake.mode = "disabled"
	fake.mu.Unlock()
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 || resp.State.Raw.IsNull() {
		t.Errorf("read: %v", resp.Diagnostics)
	}
}
