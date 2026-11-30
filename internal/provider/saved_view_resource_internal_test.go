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

// fakeSavedViews stands in for /api/{org}/savedviews: data is stored as
// sent, a view saved without a type has none, an update keeps the type, a
// read of a missing view is a 400 "does not exist", a delete of one succeeds,
// and names are unique per type ignoring ASCII case.
type fakeSavedViews struct {
	t       *testing.T
	mu      sync.Mutex
	rows    map[string]map[string]any
	nextID  int
	lastPut map[string]any
}

func newFakeSavedViews(t *testing.T) (*fakeSavedViews, *Client) {
	t.Helper()
	f := &fakeSavedViews{t: t, rows: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeSavedViews) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rest := strings.TrimPrefix(r.URL.Path, "/api/default/savedviews")
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("%s %s: body is not JSON: %v", r.Method, r.URL.Path, err)
		}
	}
	missing := func(id string) {
		http.Error(w, fmt.Sprintf(`{"code":400,"message":"DbError# key /organization/savedviews/default/%s does not exist"}`, id),
			http.StatusBadRequest)
	}
	typeOf := func(row map[string]any) string {
		if t, ok := row["view_type"].(string); ok {
			return t
		}
		return "logs"
	}
	taken := func(name, typ, except string) bool {
		for id, row := range f.rows {
			if id != except && typeOf(row) == typ && strings.EqualFold(row["view_name"].(string), name) {
				return true
			}
		}
		return false
	}
	if r.Method == http.MethodPost && rest == "" {
		typ := "logs"
		if t, ok := body["view_type"].(string); ok {
			typ = t
		}
		if taken(body["view_name"].(string), typ, "") {
			http.Error(w, `{"code":400,"message":"Saved view with name 'x' already exists in this organization"}`, http.StatusBadRequest)
			return
		}
		f.nextID++
		id := fmt.Sprintf("view%d", f.nextID)
		body["view_id"], body["org_id"] = id, "default"
		f.rows[id] = body
		_ = json.NewEncoder(w).Encode(map[string]any{"org_id": "default", "view_id": id, "view_name": body["view_name"]})
		return
	}
	id := strings.TrimPrefix(rest, "/")
	row, ok := f.rows[id]
	switch r.Method {
	case http.MethodGet:
		if !ok {
			missing(id)
			return
		}
		_ = json.NewEncoder(w).Encode(row)
	case http.MethodPut:
		if !ok {
			missing(id)
			return
		}
		f.lastPut = body
		if taken(body["view_name"].(string), typeOf(row), id) {
			http.Error(w, `{"code":400,"message":"Saved view with name 'x' already exists in this organization"}`, http.StatusBadRequest)
			return
		}
		row["data"], row["view_name"] = body["data"], body["view_name"]
		_ = json.NewEncoder(w).Encode(row)
	case http.MethodDelete:
		delete(f.rows, id)
		_, _ = fmt.Fprintf(w, `{"org_id":"default","view_id":%q}`, id)
	default:
		http.Error(w, "unexpected", http.StatusMethodNotAllowed)
	}
}

func savedViewPlan(data string) SavedViewResourceModel {
	return SavedViewResourceModel{
		ID:       types.StringUnknown(),
		ViewID:   types.StringUnknown(),
		OrgID:    types.StringUnknown(),
		Name:     types.StringValue("tf_view"),
		ViewType: types.StringValue("traces"),
		Data:     types.StringValue(data),
	}
}

func savedViewState(t *testing.T, s tfsdk.State) SavedViewResourceModel {
	t.Helper()
	var m SavedViewResourceModel
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return m
}

func createSavedView(t *testing.T, r *SavedViewResource, plan SavedViewResourceModel) (SavedViewResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		return SavedViewResourceModel{}, resp.Diagnostics
	}
	return savedViewState(t, resp.State), resp.Diagnostics
}

// The configured data survives as written, though the server returns it
// reformatted, and the type is sent on create.
func TestSavedViewCreateKeepsConfiguredData(t *testing.T) {
	t.Parallel()
	fake, client := newFakeSavedViews(t)
	r := &SavedViewResource{client: client}
	data := "{\n  \"query\": \"SELECT 1\",\n  \"cols\": [\"a\", \"b\"],\n  \"n\": 1.0\n}"
	got, diags := createSavedView(t, r, savedViewPlan(data))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.Data.ValueString() != data || got.ID.ValueString() != "default/view1" || got.ViewType.ValueString() != "traces" {
		t.Errorf("state: %+v", got)
	}
	if fake.rows["view1"]["view_type"] != "traces" {
		t.Errorf("view_type not sent: %v", fake.rows["view1"])
	}
}

// A change made outside Terraform shows as the server's document, in the
// form jsonencode() writes.
func TestSavedViewReadReportsDrift(t *testing.T) {
	t.Parallel()
	fake, client := newFakeSavedViews(t)
	r := &SavedViewResource{client: client}
	state, diags := createSavedView(t, r, savedViewPlan(`{"query":"SELECT 1"}`))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.rows["view1"]["data"] = map[string]any{"query": "SELECT 2", "a": true}
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if got := savedViewState(t, resp.State); got.Data.ValueString() != `{"a":true,"query":"SELECT 2"}` {
		t.Errorf("data: got %v", got.Data)
	}

	delete(fake.rows, "view1")
	resp = &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("read of a missing view: diags %v, state null %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
}

// An update replaces the data and the name; a name another view of the type
// has is refused with what to do.
func TestSavedViewUpdate(t *testing.T) {
	t.Parallel()
	fake, client := newFakeSavedViews(t)
	r := &SavedViewResource{client: client}
	other := savedViewPlan(`{}`)
	other.Name = types.StringValue("TF_Other")
	if _, diags := createSavedView(t, r, other); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	state, diags := createSavedView(t, r, savedViewPlan(`{"q":1}`))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	next := state
	next.Name = types.StringValue("tf_view2")
	next.Data = types.StringValue(`{"q":2}`)
	req, resp := updateRequest(t, r, next, state, next)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	if fake.lastPut["view_name"] != "tf_view2" || fake.lastPut["data"].(map[string]any)["q"] != float64(2) {
		t.Errorf("PUT: %v", fake.lastPut)
	}
	if _, sent := fake.lastPut["view_type"]; sent {
		t.Errorf("PUT carries view_type, which the server ignores: %v", fake.lastPut)
	}

	clash := state
	clash.Name = types.StringValue("tf_other")
	req, resp = updateRequest(t, r, clash, state, clash)
	r.Update(context.Background(), req, resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "ignoring ASCII case") {
		t.Errorf("want a name clash, got %v", resp.Diagnostics)
	}
}

// A view saved without a type imports as a logs view; delete of a missing
// view succeeds.
func TestSavedViewImportAndDelete(t *testing.T) {
	t.Parallel()
	fake, client := newFakeSavedViews(t)
	r := &SavedViewResource{client: client}
	fake.rows["v9"] = map[string]any{"org_id": "default", "view_id": "v9", "view_name": "ui view",
		"data": map[string]any{"b": []any{1, 2}, "a": nil}}
	for _, id := range []string{"default/v9", "v9"} {
		p := tfValue(t, r, savedViewPlan(`{}`))
		resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("import %s: %v", id, resp.Diagnostics)
		}
		got := savedViewState(t, resp.State)
		if got.ViewType.ValueString() != "logs" || got.Data.ValueString() != `{"a":null,"b":[1,2]}` ||
			got.ID.ValueString() != "default/v9" || got.Name.ValueString() != "ui view" {
			t.Errorf("import %s: %+v", id, got)
		}
	}
	st := tfValue(t, r, SavedViewResourceModel{ID: types.StringValue("default/gone"), ViewID: types.StringValue("gone"),
		OrgID: types.StringValue("default"), Name: types.StringValue("x"), ViewType: types.StringValue("logs"),
		Data: types.StringValue("{}")})
	resp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Errorf("delete of a missing view: %v", resp.Diagnostics)
	}
}

func TestSavedViewDataToModel(t *testing.T) {
	t.Parallel()
	var diags diag.Diagnostics
	if got := savedViewDataToModel(types.StringValue(`{"b": 1, "a": [1.0]}`), []byte(`{"a":[1],"b":1}`), &diags); got.ValueString() != `{"b": 1, "a": [1.0]}` {
		t.Errorf("equivalent document replaced: %v", got)
	}
	if got := savedViewDataToModel(types.StringNull(), nil, &diags); got.ValueString() != "null" {
		t.Errorf("absent data: %v", got)
	}
	if got := savedViewDataToModel(types.StringValue(`"x"`), []byte(`"y"`), &diags); got.ValueString() != `"y"` {
		t.Errorf("drift hidden: %v", got)
	}
	if got := savedViewDataToModel(types.StringNull(), []byte(`{"id":9007199254740993}`), &diags); got.ValueString() != `{"id":9007199254740993}` {
		t.Errorf("large integer changed: %v", got)
	}
	if diags.HasError() {
		t.Errorf("diags: %v", diags)
	}
}

func TestSavedViewJSONValidator(t *testing.T) {
	t.Parallel()
	for value, ok := range map[string]bool{`{"a":1}`: true, `"s"`: true, `null`: true, `{a:1}`: false, ``: false} {
		resp := &validator.StringResponse{}
		savedViewJSONValidator{}.ValidateString(context.Background(),
			validator.StringRequest{Path: path.Root("data"), ConfigValue: types.StringValue(value)}, resp)
		if resp.Diagnostics.HasError() == ok {
			t.Errorf("%q: error %v, want ok %v", value, resp.Diagnostics.HasError(), ok)
		}
	}
}
