package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeFleet stands in for /api/{org}/fleet with the rules the provider
// depends on: fleet names are trimmed and unique, a fleet with live tokens
// cannot be deleted, publishing refuses YAML without pipelines with 422 and
// clears the draft, a revoked token stays listed and keeps its name, the token
// list withholds secrets when withholdSecrets is set, and org settings fill
// unset defaults and strip a leading "v" from the target version.
type fakeFleet struct {
	t     *testing.T
	mu    sync.Mutex
	calls []string
	// bodies holds the last request body by "METHOD path".
	bodies map[string]map[string]any

	fleets   map[string]map[string]any
	configs  map[string]*fakeFleetConfig
	tokens   []map[string]any
	settings map[string]any
	nextID   int

	// mode is "oss" for the plain-text 404 of a build without fleet routes,
	// "notsupported" for a handler's 403 Not Supported, "disabled" for 503
	// on writes.
	mode            string
	withholdSecrets bool
	// refuseFleetSettings makes a fleet's settings PUT answer 400.
	refuseFleetSettings bool
}

type fakeFleetConfig struct {
	description string
	draft       *string
	versions    []map[string]any
}

func newFakeFleet(t *testing.T) (*fakeFleet, *Client) {
	t.Helper()
	f := &fakeFleet{
		t:       t,
		bodies:  map[string]map[string]any{},
		fleets:  map[string]map[string]any{"default": {"id": "default", "name": "default", "settings": map[string]any{}}},
		configs: map[string]*fakeFleetConfig{},
	}
	f.settings = fakeFleetDefaults(map[string]any{})
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func fakeFleetDefaults(body map[string]any) map[string]any {
	builtin := map[string]any{
		"heartbeat_interval_secs": 30.0, "offline_heartbeats": 3.0, "retention_days": 30.0,
		"offline_ratio_percent": 20.0, "phase_timeout_secs": 1800.0,
		"gate": map[string]any{"observe_secs": 600.0, "window_secs": 300.0, "pass_percent": 95.0},
	}
	defaults, _ := body["fleet_defaults"].(map[string]any)
	for k, v := range defaults {
		if v != nil {
			builtin[k] = v
		}
	}
	target := body["target_collector_version"]
	if s, ok := target.(string); ok {
		target = strings.TrimPrefix(s, "v")
	}
	restricted := body["restricted_components"]
	if restricted == nil {
		restricted = []any{}
	}
	return map[string]any{
		"target_collector_version": target,
		"restricted_components":    restricted,
		"fleet_defaults":           builtin,
	}
}

func fakeFleetJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fakeFleetError(w http.ResponseWriter, status int, msg string) {
	fakeFleetJSON(w, status, map[string]any{"code": status, "message": msg})
}

func (f *fakeFleet) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, key)
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("%s: bad json %s", key, raw)
		}
		f.bodies[key] = body
	}
	switch f.mode {
	case "notsupported":
		fakeFleetError(w, http.StatusForbidden, "Not Supported")
		return
	case "oss":
		w.WriteHeader(http.StatusNotFound)
		return
	case "disabled":
		if r.Method != http.MethodGet {
			fakeFleetError(w, http.StatusServiceUnavailable, "fleet management is disabled")
			return
		}
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/default/fleet/")
	if !ok {
		fakeFleetError(w, http.StatusNotFound, "org not found")
		return
	}
	parts := strings.Split(rest, "/")
	switch parts[0] {
	case "fleets":
		f.serveFleets(w, r, parts[1:], body)
	case "configs":
		f.serveConfigs(w, r, parts[1:], body)
	case "tokens":
		f.serveTokens(w, r, parts[1:], body)
	case "settings":
		if r.Method == http.MethodPut {
			f.settings = fakeFleetDefaults(body)
		}
		fakeFleetJSON(w, http.StatusOK, f.settings)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeFleet) serveFleets(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	nameTaken := func(name, except string) bool {
		for id, fl := range f.fleets {
			if fl["name"] == name && id != except {
				return true
			}
		}
		return false
	}
	if len(parts) == 0 {
		name := strings.TrimSpace(body["name"].(string))
		if nameTaken(name, "") {
			fakeFleetError(w, http.StatusConflict, "a fleet with this name already exists")
			return
		}
		f.nextID++
		id := fmt.Sprintf("75%d", f.nextID)
		f.fleets[id] = map[string]any{"id": id, "name": name, "settings": map[string]any{}}
		fakeFleetJSON(w, http.StatusCreated, f.fleets[id])
		return
	}
	fl, ok := f.fleets[parts[0]]
	if !ok {
		fakeFleetError(w, http.StatusNotFound, "fleet not found")
		return
	}
	if len(parts) == 2 && parts[1] == "settings" && r.Method == http.MethodPut {
		if f.refuseFleetSettings {
			fakeFleetError(w, http.StatusBadRequest, "heartbeat_interval_secs out of range")
			return
		}
		stored := map[string]any{}
		for k, v := range body {
			if v != nil {
				stored[k] = v
			}
		}
		fl["settings"] = stored
		fakeFleetJSON(w, http.StatusOK, body)
		return
	}
	switch r.Method {
	case http.MethodGet:
		settings := map[string]any{"heartbeat_interval_secs": nil, "offline_heartbeats": nil, "retention_days": nil,
			"offline_ratio_percent": nil, "phase_timeout_secs": nil, "gate": nil}
		for k, v := range fl["settings"].(map[string]any) {
			settings[k] = v
		}
		fakeFleetJSON(w, http.StatusOK, map[string]any{"id": fl["id"], "name": fl["name"], "state": map[string]any{},
			"settings": settings})
	case http.MethodPatch:
		name := strings.TrimSpace(body["name"].(string))
		if nameTaken(name, parts[0]) {
			fakeFleetError(w, http.StatusConflict, "a fleet with this name already exists")
			return
		}
		fl["name"] = name
		fakeFleetJSON(w, http.StatusOK, fl)
	case http.MethodDelete:
		live := 0
		for _, tok := range f.tokens {
			if tok["fleet"].(map[string]any)["id"] == parts[0] && tok["revoked"] == false {
				live++
			}
		}
		if live > 0 {
			fakeFleetJSON(w, http.StatusConflict, map[string]any{"code": 409, "message": "fleet " + parts[0] +
				" is in use", "references": map[string]any{"tokens": live}})
			return
		}
		delete(f.fleets, parts[0])
		kept := f.tokens[:0]
		for _, tok := range f.tokens {
			if tok["fleet"].(map[string]any)["id"] != parts[0] {
				kept = append(kept, tok)
			}
		}
		f.tokens = kept
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeFleet) serveConfigs(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if len(parts) == 0 {
		id := body["id"].(string)
		if _, exists := f.configs[id]; exists {
			fakeFleetError(w, http.StatusConflict, "a configuration named "+id+" already exists")
			return
		}
		yaml, _ := body["yaml"].(string)
		f.configs[id] = &fakeFleetConfig{description: body["description"].(string), draft: &yaml}
		fakeFleetJSON(w, http.StatusCreated, map[string]any{"id": id})
		return
	}
	if parts[0] == "validate" {
		fakeFleetJSON(w, http.StatusOK, map[string]any{"issues": fakeFleetIssues(body["yaml"].(string))})
		return
	}
	c, ok := f.configs[parts[0]]
	if !ok {
		fakeFleetError(w, http.StatusNotFound, "configuration "+parts[0]+" not found")
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		versions := []any{}
		for i := len(c.versions) - 1; i >= 0; i-- {
			versions = append(versions, map[string]any{"version": c.versions[i]["version"],
				"message": c.versions[i]["message"]})
		}
		var draft any
		if c.draft != nil {
			draft = map[string]any{"yaml": *c.draft}
		}
		fakeFleetJSON(w, http.StatusOK, map[string]any{"id": parts[0], "description": c.description,
			"latest_version": len(c.versions), "live_version": nil, "draft": draft, "versions": versions})
	case len(parts) == 1 && r.Method == http.MethodDelete:
		delete(f.configs, parts[0])
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 2 && r.Method == http.MethodPost:
		yaml := body["yaml"].(string)
		issues := fakeFleetIssues(yaml)
		if _, bad := issues[""]; bad {
			fakeFleetJSON(w, http.StatusUnprocessableEntity, map[string]any{"code": 422,
				"message": "invalid", "issues": issues})
			return
		}
		c.versions = append(c.versions, map[string]any{"version": len(c.versions) + 1, "yaml": yaml,
			"message": body["message"]})
		c.draft = nil
		fakeFleetJSON(w, http.StatusCreated, map[string]any{"version": len(c.versions), "warnings": issues})
	case len(parts) == 3 && r.Method == http.MethodGet:
		n, _ := strconv.Atoi(parts[2])
		if n < 1 || n > len(c.versions) {
			fakeFleetError(w, http.StatusNotFound, fmt.Sprintf("configuration %s has no version %d", parts[0], n))
			return
		}
		fakeFleetJSON(w, http.StatusOK, map[string]any{"version": n, "yaml": c.versions[n-1]["yaml"], "hash": "ab"})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// fakeFleetIssues refuses YAML without "pipelines:" and warns on "debug".
func fakeFleetIssues(yaml string) map[string]any {
	issues := map[string]any{}
	if !strings.Contains(yaml, "pipelines:") {
		issues[""] = []any{map[string]any{"severity": "error",
			"text": "the configuration has no pipelines: add one under service.pipelines"}}
	}
	if strings.Contains(yaml, "debug") {
		issues["logs"] = []any{map[string]any{"severity": "warning",
			"text": "debug writes telemetry only to the collector's own log"}}
	}
	return issues
}

func (f *fakeFleet) serveTokens(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	if len(parts) == 0 && r.Method == http.MethodGet {
		items := []any{}
		for _, tok := range f.tokens {
			item := map[string]any{}
			for k, v := range tok {
				item[k] = v
			}
			if f.withholdSecrets {
				item["token"] = nil
			}
			items = append(items, item)
		}
		fakeFleetJSON(w, http.StatusOK, map[string]any{"total": len(items), "items": items})
		return
	}
	if len(parts) == 0 {
		name := strings.TrimSpace(body["name"].(string))
		for _, tok := range f.tokens {
			if tok["name"] == name {
				fakeFleetError(w, http.StatusConflict, "an enrollment token named "+name+" already exists")
				return
			}
		}
		fleet, _ := body["fleet"].(string)
		if _, ok := f.fleets[fleet]; !ok {
			fakeFleetError(w, http.StatusNotFound, "fleet "+fleet+" not found")
			return
		}
		f.nextID++
		created := int64(1_790_000_000_123)
		var expires any
		if d, ok := body["expires_in_days"].(float64); ok {
			expires = created + int64(d)*86_400_000
		}
		tok := map[string]any{"id": fmt.Sprintf("tok%d", f.nextID), "name": name, "prefix": "o2ft_abcd",
			"created_at": created, "expires_at": expires, "uses": 0, "max_uses": body["max_uses"],
			"fleet": map[string]any{"id": fleet, "name": f.fleets[fleet]["name"]}, "revoked": false,
			"token": fmt.Sprintf("o2ft_secret%d", f.nextID)}
		f.tokens = append(f.tokens, tok)
		fakeFleetJSON(w, http.StatusCreated, tok)
		return
	}
	for _, tok := range f.tokens {
		if tok["id"] == parts[0] {
			tok["revoked"] = true
			fakeFleetJSON(w, http.StatusOK, tok)
			return
		}
	}
	fakeFleetError(w, http.StatusNotFound, "enrollment token "+parts[0]+" not found")
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func emptyState(t *testing.T, r resource.Resource) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	schemaResp := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, schemaResp)
	return tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
}

func fleetCreate[M any](t *testing.T, r resource.Resource, plan M) (M, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: emptyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	var out M
	if !resp.State.Raw.IsNull() {
		if d := resp.State.Get(context.Background(), &out); d.HasError() {
			t.Fatalf("decode state: %v", d)
		}
	}
	return out, resp.Diagnostics
}

func fleetUpdate[M any](t *testing.T, r resource.Resource, plan, state M) (M, diag.Diagnostics) {
	t.Helper()
	req, resp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, resp)
	var out M
	if !resp.Diagnostics.HasError() {
		if d := resp.State.Get(context.Background(), &out); d.HasError() {
			t.Fatalf("decode state: %v", d)
		}
	}
	return out, resp.Diagnostics
}

func fleetRead[M any](t *testing.T, r resource.Resource, state M) (M, bool, diag.Diagnostics) {
	t.Helper()
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	var out M
	if resp.State.Raw.IsNull() {
		return out, false, resp.Diagnostics
	}
	if d := resp.State.Get(context.Background(), &out); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return out, true, resp.Diagnostics
}

func fleetDelete[M any](t *testing.T, r resource.Resource, state M) diag.Diagnostics {
	t.Helper()
	st := tfValue(t, r, state)
	resp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	return resp.Diagnostics
}

func fleetImport[M any](t *testing.T, r resource.ResourceWithImportState, id string) (M, diag.Diagnostics) {
	t.Helper()
	resp := &resource.ImportStateResponse{State: emptyState(t, r)}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
	var out M
	if !resp.Diagnostics.HasError() {
		if d := resp.State.Get(context.Background(), &out); d.HasError() {
			t.Fatalf("decode state: %v", d)
		}
	}
	return out, resp.Diagnostics
}

func i64(v int64) types.Int64 { return types.Int64Value(v) }

// ---------------------------------------------------------------------------
// openobserve_fleet
// ---------------------------------------------------------------------------

func fleetPlan(name string, settings *FleetSettingsModel) FleetResourceModel {
	return FleetResourceModel{
		ID: types.StringUnknown(), FleetID: types.StringUnknown(), OrgID: types.StringUnknown(),
		Name: types.StringValue(name), Settings: settings,
	}
}

func TestFleetCreateWithOverrides(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetResource{client: client}
	settings := &FleetSettingsModel{
		HeartbeatIntervalSecs: i64(15), OfflineHeartbeats: types.Int64Null(), RetentionDays: i64(0),
		OfflineRatioPercent: types.Int64Null(), PhaseTimeoutSecs: types.Int64Null(),
		Gate: &FleetGateModel{ObserveSecs: i64(0), WindowSecs: i64(30), PassPercent: i64(90)},
	}
	got, diags := fleetCreate(t, r, fleetPlan("tf_edge", settings))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.ID.ValueString() != "default/751" || got.FleetID.ValueString() != "751" || got.OrgID.ValueString() != "default" {
		t.Errorf("ids: %v %v %v", got.ID, got.FleetID, got.OrgID)
	}
	put := fake.bodies["PUT /api/default/fleet/fleets/751/settings"]
	if put["heartbeat_interval_secs"] != 15.0 || put["retention_days"] != 0.0 || put["offline_heartbeats"] != nil {
		t.Errorf("settings body: %v", put)
	}
	if _, present := put["offline_heartbeats"]; !present {
		t.Errorf("settings body must send every field, null to inherit: %v", put)
	}
	if got.Settings == nil || got.Settings.RetentionDays.ValueInt64() != 0 || got.Settings.Gate.PassPercent.ValueInt64() != 90 ||
		!got.Settings.OfflineHeartbeats.IsNull() {
		t.Errorf("settings read back: %+v", got.Settings)
	}
}

// A fleet whose overrides are refused stays in state, so it is replaced, but
// without the overrides it never got.
func TestFleetCreateOverridesRefused(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	fake.refuseFleetSettings = true
	r := &FleetResource{client: client}
	got, diags := fleetCreate(t, r, fleetPlan("tf_edge", fleetDefaultsModel(7)))
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "out of range") {
		t.Fatalf("want the settings error, got %v", diags)
	}
	if got.FleetID.ValueString() != "751" || got.Settings != nil {
		t.Errorf("state must hold the fleet without settings: %+v", got)
	}
}

// Without overrides no settings PUT is sent; an empty settings block reads
// back as an empty block, and a missing one as null.
func TestFleetSettingsNullVersusEmpty(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetResource{client: client}
	got, diags := fleetCreate(t, r, fleetPlan("tf_a", nil))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.Settings != nil {
		t.Errorf("settings: got %+v, want null", got.Settings)
	}
	empty := &FleetSettingsModel{HeartbeatIntervalSecs: types.Int64Null(), OfflineHeartbeats: types.Int64Null(),
		RetentionDays: types.Int64Null(), OfflineRatioPercent: types.Int64Null(), PhaseTimeoutSecs: types.Int64Null()}
	got2, diags := fleetCreate(t, r, fleetPlan("tf_b", empty))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got2.Settings == nil {
		t.Errorf("empty settings block read back as null")
	}
	for _, c := range fake.calls {
		if strings.HasSuffix(c, "/settings") {
			t.Errorf("unexpected settings call %s", c)
		}
	}
}

// An update renames with PATCH, and removing the settings block clears every
// override with a PUT of nulls.
func TestFleetUpdateRenamesAndClearsOverrides(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetResource{client: client}
	state, diags := fleetCreate(t, r, fleetPlan("tf_a", &FleetSettingsModel{
		HeartbeatIntervalSecs: i64(10), OfflineHeartbeats: types.Int64Null(), RetentionDays: types.Int64Null(),
		OfflineRatioPercent: types.Int64Null(), PhaseTimeoutSecs: types.Int64Null()}))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	plan := state
	plan.Name = types.StringValue("tf_b")
	plan.Settings = nil
	got, diags := fleetUpdate(t, r, plan, state)
	if diags.HasError() {
		t.Fatalf("update: %v", diags)
	}
	if fake.bodies["PATCH /api/default/fleet/fleets/751"]["name"] != "tf_b" {
		t.Errorf("rename body: %v", fake.bodies["PATCH /api/default/fleet/fleets/751"])
	}
	put := fake.bodies["PUT /api/default/fleet/fleets/751/settings"]
	if v, present := put["heartbeat_interval_secs"]; !present || v != nil {
		t.Errorf("clearing PUT: %v", put)
	}
	if got.Name.ValueString() != "tf_b" || got.Settings != nil {
		t.Errorf("state: %+v", got)
	}
}

func TestFleetReadImportAndDelete(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetResource{client: client}
	state, diags := fleetCreate(t, r, fleetPlan("tf_a", nil))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	for _, id := range []string{"default/751", "751"} {
		got, diags := fleetImport[FleetResourceModel](t, r, id)
		if diags.HasError() || got.Name.ValueString() != "tf_a" || got.ID.ValueString() != "default/751" {
			t.Errorf("import %s: %+v %v", id, got, diags)
		}
	}
	if _, diags := fleetImport[FleetResourceModel](t, r, "default"); !diags.HasError() ||
		!strings.Contains(diags.Errors()[0].Summary(), "default fleet") {
		t.Errorf("importing the default fleet: %v", diags)
	}

	// A live token blocks the delete, with a diagnostic that says what to do.
	fake.tokens = append(fake.tokens, map[string]any{"id": "x", "name": "x", "revoked": false,
		"fleet": map[string]any{"id": "751"}})
	if diags := fleetDelete(t, r, state); !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "revoked") {
		t.Errorf("delete in use: %v", diags)
	}
	fake.tokens[0]["revoked"] = true
	if diags := fleetDelete(t, r, state); diags.HasError() {
		t.Errorf("delete: %v", diags)
	}
	if _, found, diags := fleetRead(t, r, state); found || diags.HasError() {
		t.Errorf("read after delete: found %v, %v", found, diags)
	}
	if diags := fleetDelete(t, r, state); diags.HasError() {
		t.Errorf("deleting a missing fleet: %v", diags)
	}
}

func TestFleetNameConflict(t *testing.T) {
	t.Parallel()
	_, client := newFakeFleet(t)
	r := &FleetResource{client: client}
	if _, diags := fleetCreate(t, r, fleetPlan("tf_a", nil)); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	_, diags := fleetCreate(t, r, fleetPlan("tf_a", nil))
	if !diags.HasError() || diags.Errors()[0].Summary() != "Fleet name already exists" {
		t.Errorf("want a name conflict, got %v", diags)
	}
}

// Every server that lacks the API, or has it switched off, gets a
// diagnostic that says so.
func TestFleetUnsupportedServers(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{
		"oss":          "requires OpenObserve Enterprise",
		"notsupported": "requires OpenObserve Enterprise",
		"disabled":     "disabled",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			fake, client := newFakeFleet(t)
			fake.mode = mode
			_, diags := fleetCreate(t, &FleetResource{client: client}, fleetPlan("tf_a", nil))
			if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), want) {
				t.Errorf("want %q, got %v", want, diags)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// openobserve_fleet_config
// ---------------------------------------------------------------------------

const fleetTestYAML = "receivers:\n  otlp: {}\nexporters:\n  otlphttp: {}\nservice:\n  pipelines:\n    logs:\n" +
	"      receivers: [otlp]\n      exporters: [otlphttp]\n"

func fleetConfigPlan(yaml string) FleetConfigResourceModel {
	return FleetConfigResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(), ConfigID: types.StringValue("tf-logs"),
		Description: types.StringValue("logs"), YAML: types.StringValue(yaml),
		Message: types.StringValue("first"), LatestVersion: types.Int64Unknown(),
	}
}

func TestFleetConfigCreatePublishesAndUpdates(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetConfigResource{client: client}
	state, diags := fleetCreate(t, r, fleetConfigPlan(fleetTestYAML))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if state.LatestVersion.ValueInt64() != 1 || state.YAML.ValueString() != fleetTestYAML ||
		state.ID.ValueString() != "default/tf-logs" || state.Message.ValueString() != "first" {
		t.Errorf("state: %+v", state)
	}
	if b := fake.bodies["POST /api/default/fleet/configs/tf-logs/versions"]; b["message"] != "first" || b["yaml"] != fleetTestYAML {
		t.Errorf("publish body: %v", b)
	}

	// Changing only the message publishes nothing.
	plan := state
	plan.Message = types.StringValue("second")
	got, diags := fleetUpdate(t, r, plan, state)
	if diags.HasError() || got.LatestVersion.ValueInt64() != 1 || len(fake.configs["tf-logs"].versions) != 1 {
		t.Errorf("message-only update: %+v %v", got, diags)
	}

	// Changing the YAML publishes the next version, with its warnings.
	plan = got
	plan.YAML = types.StringValue(fleetTestYAML + "# debug\n")
	plan.LatestVersion = types.Int64Unknown()
	got, diags = fleetUpdate(t, r, plan, got)
	if diags.HasError() || got.LatestVersion.ValueInt64() != 2 || diags.WarningsCount() != 1 {
		t.Errorf("yaml update: %+v %v", got, diags)
	}

	// A version published elsewhere reads back as drift in yaml.
	fake.configs["tf-logs"].versions = append(fake.configs["tf-logs"].versions,
		map[string]any{"version": 3, "yaml": "other", "message": "ui"})
	read, found, diags := fleetRead(t, r, got)
	if !found || diags.HasError() || read.YAML.ValueString() != "other" || read.LatestVersion.ValueInt64() != 3 {
		t.Errorf("drift read: %+v %v", read, diags)
	}
	if read.Message.ValueString() != "second" {
		t.Errorf("read must keep the configured message, got %v", read.Message)
	}

	imported, diags := fleetImport[FleetConfigResourceModel](t, r, "tf-logs")
	if diags.HasError() || imported.Message.ValueString() != "ui" || imported.Description.ValueString() != "logs" {
		t.Errorf("import: %+v %v", imported, diags)
	}

	if diags := fleetDelete(t, r, got); diags.HasError() || len(fake.configs) != 0 {
		t.Errorf("delete: %v", diags)
	}
	if _, found, _ := fleetRead(t, r, got); found {
		t.Errorf("read after delete found the configuration")
	}
}

// A refused publish lists the server's errors and deletes the configuration
// it just created, so a corrected apply can create it again.
func TestFleetConfigCreateRefusedPublishCleansUp(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetConfigResource{client: client}
	_, diags := fleetCreate(t, r, fleetConfigPlan("receivers: {}\n"))
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "no pipelines") {
		t.Fatalf("want the validation error, got %v", diags)
	}
	if len(fake.configs) != 0 {
		t.Errorf("configuration left behind: %v", fake.configs)
	}
}

// A configuration without versions reads with a null yaml, so the next
// apply publishes, and the plan marks latest_version unknown for it.
func TestFleetConfigWithoutVersions(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetConfigResource{client: client}
	draft := "draft"
	fake.configs["tf-logs"] = &fakeFleetConfig{description: "", draft: &draft}
	got, diags := fleetImport[FleetConfigResourceModel](t, r, "default/tf-logs")
	if diags.HasError() || !got.YAML.IsNull() || got.LatestVersion.ValueInt64() != 0 {
		t.Fatalf("import: %+v %v", got, diags)
	}
	plan := got
	plan.YAML = types.StringValue(fleetTestYAML)
	if !fleetConfigPublishes(&plan, &got) {
		t.Errorf("a configuration without versions must publish")
	}
	same := got
	same.YAML = types.StringValue(fleetTestYAML)
	same.LatestVersion = i64(4)
	if fleetConfigPublishes(&same, &same) {
		t.Errorf("an unchanged yaml must not publish")
	}
}

// The plan validates the YAML with the server and reports its errors on yaml.
func TestFleetConfigModifyPlanValidates(t *testing.T) {
	t.Parallel()
	_, client := newFakeFleet(t)
	r := &FleetConfigResource{client: client}
	for yaml, wantErr := range map[string]bool{fleetTestYAML: false, "receivers: {}\n": true} {
		plan := fleetConfigPlan(yaml)
		plan.OrgID = types.StringNull()
		p := tfValue(t, r, plan)
		resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
		r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p),
			State: emptyState(t, r)}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("%q: diagnostics %v", yaml, resp.Diagnostics)
		}
	}
}

// The warnings the plan of an apply reported are not reported again by the
// publish that follows; ones the plan did not report are.
func TestFleetConfigPublishWarningsNotRepeated(t *testing.T) {
	t.Parallel()
	_, client := newFakeFleet(t)
	r := &FleetConfigResource{client: client}
	state, diags := fleetCreate(t, r, fleetConfigPlan(fleetTestYAML))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	plan := state
	plan.YAML = types.StringValue(fleetTestYAML + "# debug\n")
	plan.LatestVersion = types.Int64Unknown()

	p := tfValue(t, r, plan)
	mresp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p),
		State: tfValue(t, r, state)}, mresp)
	if mresp.Diagnostics.HasError() || mresp.Diagnostics.WarningsCount() != 1 {
		t.Fatalf("plan: %v", mresp.Diagnostics)
	}
	got, diags := fleetUpdate(t, r, plan, state)
	if diags.HasError() || got.LatestVersion.ValueInt64() != 2 || diags.WarningsCount() != 0 {
		t.Errorf("the publish repeated the plan's warnings: %v", diags)
	}

	// Another client (another provider process) never planned it.
	other := &FleetConfigResource{client: newClient(client.baseURL, "u", "p", "default")}
	plan, state = got, got
	plan.YAML = types.StringValue(fleetTestYAML + "# debug again\n")
	plan.LatestVersion = types.Int64Unknown()
	if _, diags := fleetUpdate(t, other, plan, state); diags.HasError() || diags.WarningsCount() != 1 {
		t.Errorf("an unplanned publish must report its warnings: %v", diags)
	}
}

// ---------------------------------------------------------------------------
// openobserve_fleet_token
// ---------------------------------------------------------------------------

func fleetTokenPlan(name string) FleetTokenResourceModel {
	return FleetTokenResourceModel{
		ID: types.StringUnknown(), TokenID: types.StringUnknown(), OrgID: types.StringUnknown(),
		Name: types.StringValue(name), FleetID: types.StringValue("default"), ExpiresInDays: i64(30),
		MaxUses: types.Int64Null(), Token: types.StringUnknown(), Prefix: types.StringUnknown(),
		ExpiresAt: types.StringUnknown(), Uses: types.Int64Unknown(),
	}
}

func TestFleetTokenLifecycle(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	fake.withholdSecrets = true
	r := &FleetTokenResource{client: client}
	state, diags := fleetCreate(t, r, fleetTokenPlan("tf_tok"))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	body := fake.bodies["POST /api/default/fleet/tokens"]
	if body["expires_in_days"] != 30.0 || body["fleet"] != "default" {
		t.Errorf("create body: %v", body)
	}
	if _, sent := body["max_uses"]; sent {
		t.Errorf("max_uses sent although unset: %v", body)
	}
	if state.Token.ValueString() != "o2ft_secret1" || state.ExpiresAt.ValueString() != "2026-10-21T14:13:20Z" ||
		state.ExpiresInDays.ValueInt64() != 30 || !state.MaxUses.IsNull() {
		t.Errorf("state: %+v", state)
	}

	// The list withholds the secret; the one from the create stays.
	read, found, diags := fleetRead(t, r, state)
	if !found || diags.HasError() || read.Token.ValueString() != "o2ft_secret1" {
		t.Errorf("read: %+v %v", read, diags)
	}

	// An import recovers expires_in_days, and the secret when it is shown.
	fake.withholdSecrets = false
	imported, diags := fleetImport[FleetTokenResourceModel](t, r, "default/tok1")
	if diags.HasError() || imported.ExpiresInDays.ValueInt64() != 30 || imported.Token.ValueString() != "o2ft_secret1" {
		t.Errorf("import: %+v %v", imported, diags)
	}

	// Destroy revokes; a revoked token reads as gone.
	if diags := fleetDelete(t, r, state); diags.HasError() {
		t.Fatalf("delete: %v", diags)
	}
	if !strings.Contains(strings.Join(fake.calls, ","), "POST /api/default/fleet/tokens/tok1/revoke") {
		t.Errorf("no revoke: %v", fake.calls)
	}
	if _, found, _ := fleetRead(t, r, state); found {
		t.Errorf("a revoked token must be removed from state")
	}

	// Its name stays taken.
	_, diags = fleetCreate(t, r, fleetTokenPlan("tf_tok"))
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "revoked token keeps its name") {
		t.Errorf("want a name conflict, got %v", diags)
	}
}

func TestFleetTokenUnknownFleet(t *testing.T) {
	t.Parallel()
	_, client := newFakeFleet(t)
	plan := fleetTokenPlan("tf_tok")
	plan.FleetID = types.StringValue("nope")
	_, diags := fleetCreate(t, &FleetTokenResource{client: client}, plan)
	if !diags.HasError() || diags.Errors()[0].Summary() != "Fleet not found" {
		t.Errorf("want fleet not found, got %v", diags)
	}
}

// A replacement that keeps the name is refused at plan time, unless the
// fleet is replaced too.
func TestFleetTokenModifyPlanNeedsNewName(t *testing.T) {
	t.Parallel()
	r := &FleetTokenResource{}
	state := fleetTokenPlan("tf_tok")
	state.ID, state.TokenID, state.OrgID = types.StringValue("default/t"), types.StringValue("t"), types.StringValue("default")
	state.Token, state.Prefix, state.ExpiresAt, state.Uses = types.StringValue("s"), types.StringValue("p"),
		types.StringValue("2027-01-01T00:00:00Z"), i64(0)
	state.FleetID = types.StringValue("f1")

	// Out of the default fleet, which is never deleted, it is an error.
	fromDefault := state
	fromDefault.FleetID = types.StringValue(fleetDefaultID)
	plan := fromDefault
	plan.FleetID = types.StringUnknown()
	p, s := tfValue(t, r, plan), tfValue(t, r, fromDefault)
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), State: s, Config: tfsdk.Config(p)}, resp)
	if !resp.Diagnostics.HasError() {
		t.Errorf("moving out of the default fleet into an unknown one must be an error: %v", resp.Diagnostics)
	}

	cases := map[string]struct {
		change  func(*FleetTokenResourceModel)
		wantErr bool
	}{
		"max_uses":      {func(m *FleetTokenResourceModel) { m.MaxUses = i64(5) }, true},
		"expires":       {func(m *FleetTokenResourceModel) { m.ExpiresInDays = types.Int64Null() }, true},
		"fleet":         {func(m *FleetTokenResourceModel) { m.FleetID = types.StringValue("other") }, true},
		"fleet unknown": {func(m *FleetTokenResourceModel) { m.FleetID = types.StringUnknown() }, false},
		"renamed":       {func(m *FleetTokenResourceModel) { m.MaxUses = i64(5); m.Name = types.StringValue("v2") }, false},
		"unchanged":     {func(*FleetTokenResourceModel) {}, false},
		"other org":     {func(m *FleetTokenResourceModel) { m.MaxUses = i64(5); m.OrgID = types.StringUnknown() }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plan := state
			tc.change(&plan)
			p, s := tfValue(t, r, plan), tfValue(t, r, state)
			resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
			r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), State: s, Config: tfsdk.Config(p)}, resp)
			if resp.Diagnostics.HasError() != tc.wantErr {
				t.Errorf("diagnostics: %v", resp.Diagnostics)
			}
			if wantWarn := name == "fleet unknown"; (resp.Diagnostics.WarningsCount() > 0) != wantWarn {
				t.Errorf("warnings: %v, want one: %v", resp.Diagnostics, wantWarn)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// openobserve_fleet_settings
// ---------------------------------------------------------------------------

func fleetDefaultsModel(retention int64) *FleetSettingsModel {
	return &FleetSettingsModel{
		HeartbeatIntervalSecs: i64(30), OfflineHeartbeats: i64(3), RetentionDays: i64(retention),
		OfflineRatioPercent: i64(20), PhaseTimeoutSecs: i64(1800),
		Gate: &FleetGateModel{ObserveSecs: i64(600), WindowSecs: i64(300), PassPercent: i64(95)},
	}
}

func TestFleetSettingsLifecycle(t *testing.T) {
	t.Parallel()
	fake, client := newFakeFleet(t)
	r := &FleetSettingsResource{client: client}
	plan := FleetSettingsResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(),
		TargetCollectorVersion: types.StringValue("0.163.1"),
		RestrictedComponents:   types.SetNull(types.StringType),
		FleetDefaults:          fleetDefaultsModel(7),
		ResetOnDestroy:         types.BoolValue(false),
	}
	got, diags := fleetCreate(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	body := fake.bodies["PUT /api/default/fleet/settings"]
	if body["target_collector_version"] != "0.163.1" || body["fleet_defaults"].(map[string]any)["retention_days"] != 7.0 {
		t.Errorf("body: %v", body)
	}
	if rc, ok := body["restricted_components"].([]any); !ok || len(rc) != 0 {
		t.Errorf("restricted_components must be sent as []: %v", body["restricted_components"])
	}
	if got.ID.ValueString() != "default" || !got.RestrictedComponents.IsNull() || got.FleetDefaults.RetentionDays.ValueInt64() != 7 {
		t.Errorf("state: %+v", got)
	}

	// An empty set reads back as an empty set.
	plan = got
	plan.RestrictedComponents = types.SetValueMust(types.StringType, []attr.Value{})
	got, diags = fleetUpdate(t, r, plan, got)
	if diags.HasError() || got.RestrictedComponents.IsNull() || len(got.RestrictedComponents.Elements()) != 0 {
		t.Errorf("empty set: %+v %v", got.RestrictedComponents, diags)
	}

	imported, diags := fleetImport[FleetSettingsResourceModel](t, r, "default")
	if diags.HasError() || imported.TargetCollectorVersion.ValueString() != "0.163.1" || imported.ResetOnDestroy.ValueBool() ||
		imported.FleetDefaults.Gate.WindowSecs.ValueInt64() != 300 {
		t.Errorf("import: %+v %v", imported, diags)
	}

	// By default destroy leaves the org's settings as they are.
	if diags := fleetDelete(t, r, got); diags.HasError() || fake.settings["target_collector_version"] != "0.163.1" {
		t.Fatalf("default delete: %v %v", diags, fake.settings)
	}

	// A change to reset_on_destroy alone is not sent to the server.
	calls := len(fake.calls)
	plan = got
	plan.ResetOnDestroy = types.BoolValue(true)
	got, diags = fleetUpdate(t, r, plan, got)
	if diags.HasError() || !got.ResetOnDestroy.ValueBool() || len(fake.calls) != calls {
		t.Fatalf("flag-only update: %v %v", diags, fake.calls[calls:])
	}

	// The plan of that destroy warns.
	st := tfValue(t, r, got)
	mresp := &resource.ModifyPlanResponse{}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{State: st,
		Plan: tfsdk.Plan{Schema: st.Schema, Raw: tftypes.NewValue(st.Schema.Type().TerraformType(context.Background()), nil)}}, mresp)
	if mresp.Diagnostics.WarningsCount() != 1 {
		t.Errorf("destroy plan warnings: %v", mresp.Diagnostics)
	}

	// With it, destroy resets the org to the server's defaults.
	if diags := fleetDelete(t, r, got); diags.HasError() {
		t.Fatalf("delete: %v", diags)
	}
	if fake.settings["target_collector_version"] != nil ||
		fake.settings["fleet_defaults"].(map[string]any)["retention_days"] != 30.0 {
		t.Errorf("not reset: %v", fake.settings)
	}
}

func TestFleetSettingsValidateConfigRefusesAliases(t *testing.T) {
	t.Parallel()
	r := &FleetSettingsResource{}
	for set, wantErr := range map[string]bool{"otlp_http,OTLPHTTP": true, "exec,file": false, "file_log,filelog": true} {
		var elems []attr.Value
		for _, s := range strings.Split(set, ",") {
			elems = append(elems, types.StringValue(s))
		}
		m := FleetSettingsResourceModel{
			ID: types.StringNull(), OrgID: types.StringNull(), TargetCollectorVersion: types.StringNull(),
			RestrictedComponents: types.SetValueMust(types.StringType, elems), FleetDefaults: fleetDefaultsModel(30),
		}
		resp := &resource.ValidateConfigResponse{}
		r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(tfValue(t, r, m))}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("%s: %v", set, resp.Diagnostics)
		}
	}
}

// The schema bounds and defaults match the server's FleetSettings.
func TestFleetSettingsSchemaDefaults(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := &FleetSettingsResource{}
	sr := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, sr)
	a, diags := sr.Schema.AttributeAtPath(ctx, path.Root("fleet_defaults"))
	if diags.HasError() {
		t.Fatalf("%v", diags)
	}
	if !a.IsOptional() || !a.IsComputed() {
		t.Errorf("fleet_defaults must be optional and computed")
	}
	obj := fleetBuiltinDefaultsObject()
	want := fleetSettingsToAPI(fleetDefaultsModel(30))
	var m FleetSettingsModel
	if d := obj.As(ctx, &m, basetypes.ObjectAsOptions{}); d.HasError() {
		t.Fatalf("%v", d)
	}
	if got := fleetSettingsToAPI(&m); *got.HeartbeatIntervalSecs != *want.HeartbeatIntervalSecs ||
		*got.PhaseTimeoutSecs != 1800 || got.Gate.PassPercent != 95 {
		t.Errorf("builtin defaults: %+v", got)
	}
}
