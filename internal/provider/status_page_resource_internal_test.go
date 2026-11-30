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

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeStatusPages stands in for /api/{org}/status_pages with the v1.2.0
// rules the provider depends on: a create takes only name and description;
// a PUT patches the fields present, an empty string clearing logo_img and
// favicon_img but being stored as "" for the other strings; the password is
// never returned; components are replaced as a whole, keeping the id of a
// component sent with one; custom domains are listed per page and never
// read singly.
type fakeStatusPages struct {
	t       *testing.T
	mu      sync.Mutex
	pages   map[string]map[string]any
	domains map[string]map[string]any
	nextID  int
	puts    []map[string]any
	compPut [][]any
	calls   []string
	// oss drops logo_img and favicon_img and refuses custom domains.
	oss bool
	// noRoutes answers every call with the empty 404 of an unregistered route.
	noRoutes bool
}

func newFakeStatusPages(t *testing.T) (*fakeStatusPages, *Client) {
	t.Helper()
	f := &fakeStatusPages{t: t, pages: map[string]map[string]any{}, domains: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeStatusPages) id() string {
	f.nextID++
	return fmt.Sprintf("id%d", f.nextID)
}

func statusPageWriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeStatusPages) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rest := strings.TrimPrefix(r.URL.Path, "/api/default/status_pages")
	f.calls = append(f.calls, r.Method+" "+rest)
	if f.noRoutes {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("%s %s: body is not JSON: %v", r.Method, r.URL.Path, err)
		}
	}
	notFound := func() {
		statusPageWriteJSON(w, http.StatusNotFound, map[string]any{"code": 404, "message": "not found"})
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")

	switch {
	case rest == "" && r.Method == http.MethodPost:
		for k := range body {
			if k != "name" && k != "description" {
				f.t.Errorf("create sent %q; a create takes only name and description", k)
			}
		}
		id := f.id()
		f.pages[id] = map[string]any{
			"id": id, "name": body["name"], "slug": "slug-" + id, "description": body["description"],
			"visibility": 0, "password_set": false, "noindex": true, "show_uptime_percent": true,
			"show_timeline_bars": true, "show_response_time": false, "confirm_failures": 2,
			"confirm_recovery": 2, "confirm_after_secs": nil, "brand_name": nil, "accent_color": nil,
			"logo_img": nil, "favicon_img": nil, "components": []any{},
		}
		statusPageWriteJSON(w, 200, f.pages[id])
	case len(parts) == 2 && parts[0] == "domains" && r.Method == http.MethodDelete:
		d, ok := f.domains[parts[1]]
		if !ok {
			notFound()
			return
		}
		delete(f.domains, d["id"].(string))
		statusPageWriteJSON(w, 200, map[string]any{"code": 200, "message": "deleted"})
	case len(parts) == 1:
		page, ok := f.pages[parts[0]]
		if !ok {
			notFound()
			return
		}
		switch r.Method {
		case http.MethodGet:
			statusPageWriteJSON(w, 200, page)
		case http.MethodDelete:
			delete(f.pages, parts[0])
			statusPageWriteJSON(w, 200, map[string]any{"code": 200, "message": "deleted"})
		case http.MethodPut:
			f.puts = append(f.puts, body)
			for k, v := range body {
				switch k {
				case "password":
					page["password_set"] = v != ""
				case "logo_img", "favicon_img":
					if f.oss {
						continue
					}
					if v == "" {
						page[k] = nil
					} else {
						page[k] = v
					}
				case "confirm_after_secs":
					if v != nil {
						page[k] = v
					}
				default:
					page[k] = v
				}
			}
			if page["visibility"] == float64(2) && page["password_set"] != true {
				statusPageWriteJSON(w, 400, map[string]any{"code": 400, "message": "validation: a password must be set before visibility=password"})
				return
			}
			statusPageWriteJSON(w, 200, page)
		}
	case len(parts) == 2 && parts[1] == "components" && r.Method == http.MethodPut:
		page, ok := f.pages[parts[0]]
		if !ok {
			notFound()
			return
		}
		comps := body["components"].([]any)
		f.compPut = append(f.compPut, comps)
		out := []any{}
		for _, c := range comps {
			sent := c.(map[string]any)
			c := map[string]any{}
			for k, v := range sent {
				c[k] = v
			}
			if c["id"] == nil {
				c["id"] = f.id()
			}
			for _, chk := range c["check_ids"].([]any) {
				if chk == "missing" {
					statusPageWriteJSON(w, 403, map[string]any{"code": 403, "message": "you do not have read access to check missing"})
					return
				}
			}
			out = append(out, c)
		}
		page["components"] = out
		statusPageWriteJSON(w, 200, map[string]any{"code": 200, "message": "updated"})
	case len(parts) == 2 && parts[1] == "domains":
		if f.oss {
			statusPageWriteJSON(w, 403, map[string]any{"code": 403, "message": "Notices and Custom Domains require an enterprise license"})
			return
		}
		if r.Method == http.MethodGet {
			out := []any{}
			for _, d := range f.domains {
				if d["page"] == parts[0] {
					view := map[string]any{}
					for k, v := range d {
						if k != "page" {
							view[k] = v
						}
					}
					if d["verification_state"] == 1 {
						view["txt_name"], view["verification_token"] = nil, nil
					}
					out = append(out, view)
				}
			}
			statusPageWriteJSON(w, 200, out)
			return
		}
		id := f.id()
		dom := body["domain"].(string)
		f.domains[id] = map[string]any{
			"id": id, "page": parts[0], "domain": dom, "verification_state": 0,
			"verification_failure_reason": nil, "verified_at": nil, "last_checked_at": nil, "created_at": 1,
			"txt_name": "_o2-verify." + dom, "verification_token": "o2v_tok",
		}
		statusPageWriteJSON(w, 200, map[string]any{"id": id, "domain": dom, "txt_name": "_o2-verify." + dom, "txt_value": "o2v_tok"})
	default:
		f.t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func statusPageComponent(id, name string, checks ...string) attr.Value {
	idv := types.StringUnknown()
	if id != "" {
		idv = types.StringValue(id)
	}
	checkSet := types.SetNull(types.StringType)
	if len(checks) > 0 {
		checkSet = stringSetOf(checks...)
	}
	return types.ObjectValueMust(statusPageComponentAttrTy, map[string]attr.Value{
		"id": idv, "name": types.StringValue(name), "description": types.StringNull(), "check_ids": checkSet,
	})
}

func basicStatusPage() StatusPageResourceModel {
	return StatusPageResourceModel{
		ID:                types.StringUnknown(),
		StatusPageID:      types.StringUnknown(),
		OrgID:             types.StringUnknown(),
		Name:              types.StringValue("tf_page"),
		Description:       types.StringValue("desc"),
		Visibility:        types.StringValue("public"),
		Password:          types.StringNull(),
		Noindex:           types.BoolValue(false),
		ShowUptimePercent: types.BoolValue(true),
		ShowTimelineBars:  types.BoolValue(true),
		ShowResponseTime:  types.BoolValue(true),
		ConfirmFailures:   types.Int64Value(3),
		ConfirmRecovery:   types.Int64Value(2),
		ConfirmAfterSecs:  types.Int64Value(60),
		BrandName:         types.StringValue("Brand"),
		AccentColor:       types.StringValue("#aaBB00"),
		LogoImg:           types.StringNull(),
		FaviconImg:        types.StringNull(),
		Slug:              types.StringUnknown(),
		PublicURL:         types.StringUnknown(),
		Components: types.ListValueMust(statusPageComponentObjTy, []attr.Value{
			statusPageComponent("", "API", "c1", "c2"),
			statusPageComponent("", "Web"),
		}),
	}
}

func statusPageStateOf(t *testing.T, s tfsdk.State) StatusPageResourceModel {
	t.Helper()
	var m StatusPageResourceModel
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return m
}

func statusPageEmptyState(t *testing.T, res resource.Resource) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	schemaResp := &resource.SchemaResponse{}
	res.Schema(ctx, resource.SchemaRequest{}, schemaResp)
	return tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil)}
}

func createStatusPage(t *testing.T, r *StatusPageResource, plan StatusPageResourceModel) (StatusPageResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: statusPageEmptyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		return StatusPageResourceModel{}, resp.Diagnostics
	}
	return statusPageStateOf(t, resp.State), resp.Diagnostics
}

func updateStatusPage(t *testing.T, r *StatusPageResource, plan, state StatusPageResourceModel) (StatusPageResourceModel, diag.Diagnostics) {
	t.Helper()
	req, resp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		return StatusPageResourceModel{}, resp.Diagnostics
	}
	return statusPageStateOf(t, resp.State), resp.Diagnostics
}

// ---------------------------------------------------------------------------
// openobserve_status_page
// ---------------------------------------------------------------------------

// A create posts the name and description, then sets the rest with a PUT
// and the components with their own PUT, and reads back as planned.
func TestStatusPageCreate(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	got, diags := createStatusPage(t, r, basicStatusPage())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if len(fake.puts) != 1 {
		t.Fatalf("want one settings PUT, got %d", len(fake.puts))
	}
	put := fake.puts[0]
	if put["visibility"] != float64(1) || put["confirm_after_secs"] != float64(60) || put["noindex"] != false ||
		put["brand_name"] != "Brand" {
		t.Errorf("settings PUT: %v", put)
	}
	for _, k := range []string{"name", "description", "password", "logo_img", "favicon_img"} {
		if _, ok := put[k]; ok {
			t.Errorf("settings PUT after create sent %q: %v", k, put)
		}
	}
	if len(fake.compPut) != 1 || len(fake.compPut[0]) != 2 {
		t.Fatalf("components PUT: %v", fake.compPut)
	}
	if web := fake.compPut[0][1].(map[string]any); len(web["check_ids"].([]any)) != 0 {
		t.Errorf("a component without checks must send an empty list: %v", web)
	}
	if got.ID.ValueString() != "default/id1" || got.Slug.ValueString() != "slug-id1" ||
		got.PublicURL.ValueString() != client.baseURL+"/status/slug-id1" {
		t.Errorf("ids: %v %v %v", got.ID, got.Slug, got.PublicURL)
	}
	if got.Visibility.ValueString() != "public" || got.AccentColor.ValueString() != "#aaBB00" ||
		got.ConfirmAfterSecs.ValueInt64() != 60 {
		t.Errorf("settings read back: %+v", got)
	}
	var comps []StatusPageComponentModel
	got.Components.ElementsAs(context.Background(), &comps, false)
	if len(comps) != 2 || comps[0].ID.ValueString() == "" || !comps[1].CheckIDs.IsNull() ||
		len(comps[0].CheckIDs.Elements()) != 2 {
		t.Errorf("components read back: %+v", comps)
	}
}

// Removing optional settings from the configuration clears them on the
// server, which only changes the fields a PUT carries.
func TestStatusPageUpdateClearsRemovedFields(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	plan := basicStatusPage()
	plan.Visibility = types.StringValue("password")
	plan.Password = types.StringValue("s3cret")
	plan.LogoImg = types.StringValue("aW1n")
	state, diags := createStatusPage(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if fake.puts[0]["password"] != "s3cret" || fake.pages["id1"]["password_set"] != true {
		t.Fatalf("create did not set the password: %v", fake.puts[0])
	}

	next := state
	next.Description = types.StringNull()
	next.BrandName = types.StringNull()
	next.AccentColor = types.StringNull()
	next.LogoImg = types.StringNull()
	next.Password = types.StringNull()
	next.Visibility = types.StringValue("public")
	got, diags := updateStatusPage(t, r, next, state)
	if diags.HasError() {
		t.Fatalf("update: %v", diags)
	}
	put := fake.puts[len(fake.puts)-1]
	for _, k := range []string{"description", "brand_name", "accent_color", "logo_img", "favicon_img", "password"} {
		if put[k] != "" {
			t.Errorf("update must clear %s with \"\", sent %v", k, put[k])
		}
	}
	page := fake.pages["id1"]
	if page["description"] != "" || page["logo_img"] != nil || page["password_set"] != false {
		t.Errorf("server not cleared: %v", page)
	}
	if !got.Description.IsNull() || !got.BrandName.IsNull() || !got.LogoImg.IsNull() || !got.Password.IsNull() {
		t.Errorf("cleared fields must read back null: %+v", got)
	}
	// Nothing changed in the components, so they are not sent again.
	if len(fake.compPut) != 1 {
		t.Errorf("components PUT on an update that did not change them: %d", len(fake.compPut))
	}
}

// The password is sent only when it changes.
func TestStatusPagePasswordSentOnlyOnChange(t *testing.T) {
	t.Parallel()
	prior := basicStatusPage()
	prior.Password = types.StringValue("a")
	plan := prior
	plan.Name = types.StringValue("renamed")
	if body := statusPageUpdateFromModel(&plan, &prior); body.Password != nil {
		t.Errorf("unchanged password sent: %v", *body.Password)
	}
	plan.Password = types.StringValue("b")
	if body := statusPageUpdateFromModel(&plan, &prior); body.Password == nil || *body.Password != "b" {
		t.Errorf("changed password not sent: %v", body.Password)
	}
	plan.Password = types.StringNull()
	if body := statusPageUpdateFromModel(&plan, &prior); body.Password == nil || *body.Password != "" {
		t.Errorf("removed password not cleared: %v", body.Password)
	}
	// A password set outside Terraform, never read back, is cleared too.
	prior.Password = types.StringNull()
	if body := statusPageUpdateFromModel(&plan, &prior); body.Password == nil || *body.Password != "" {
		t.Errorf("unmanaged password not cleared: %v", body.Password)
	}
	// The update that follows a create has nothing to clear.
	if body := statusPageUpdateFromModel(&plan, nil); body.Password != nil {
		t.Errorf("create sent a password: %v", *body.Password)
	}
}

// A component keeps its id across a reorder or an added component, matched
// by name; a renamed component gets a new one.
func TestStatusPageComponentIDMatching(t *testing.T) {
	t.Parallel()
	prior := []StatusPageComponentModel{
		{ID: types.StringValue("a"), Name: types.StringValue("API")},
		{ID: types.StringValue("w"), Name: types.StringValue("Web")},
	}
	planned := []StatusPageComponentModel{
		{ID: types.StringUnknown(), Name: types.StringValue("Web")},
		{ID: types.StringUnknown(), Name: types.StringValue("DB")},
		{ID: types.StringUnknown(), Name: types.StringValue("API")},
		{ID: types.StringUnknown(), Name: types.StringValue("API")},
	}
	got := matchStatusPageComponentIDs(planned, prior)
	want := []string{"w", "", "a", ""}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("component %d: got %q, want %q", i, got[i], want[i])
		}
	}
}

// An update sends the matched component ids so the server updates those
// components in place.
func TestStatusPageUpdateComponentsKeepsIDs(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	state, diags := createStatusPage(t, r, basicStatusPage())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	var comps []StatusPageComponentModel
	state.Components.ElementsAs(context.Background(), &comps, false)
	webID := comps[1].ID.ValueString()

	next := state
	next.Components = types.ListValueMust(statusPageComponentObjTy, []attr.Value{
		statusPageComponent(webID, "Web", "c3"),
		statusPageComponent("", "New"),
	})
	got, diags := updateStatusPage(t, r, next, state)
	if diags.HasError() {
		t.Fatalf("update: %v", diags)
	}
	sent := fake.compPut[len(fake.compPut)-1]
	if sent[0].(map[string]any)["id"] != webID {
		t.Errorf("components PUT: %v", sent)
	}
	if _, has := sent[1].(map[string]any)["id"]; has {
		t.Errorf("a new component must be sent without an id: %v", sent[1])
	}
	got.Components.ElementsAs(context.Background(), &comps, false)
	if len(comps) != 2 || comps[0].ID.ValueString() != webID || comps[1].ID.ValueString() == "" {
		t.Errorf("components read back: %+v", comps)
	}
}

// Read removes a deleted page from state.
func TestStatusPageReadRemovesMissing(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	state, diags := createStatusPage(t, r, basicStatusPage())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	delete(fake.pages, "id1")
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("read: diags %v, state null %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
}

// Read notices a password removed outside Terraform.
func TestStatusPageReadDropsRemovedPassword(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	plan := basicStatusPage()
	plan.Visibility = types.StringValue("password")
	plan.Password = types.StringValue("s3cret")
	state, diags := createStatusPage(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if state.Password.ValueString() != "s3cret" {
		t.Fatalf("password not kept in state: %v", state.Password)
	}
	fake.pages["id1"]["password_set"] = false
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if got := statusPageStateOf(t, resp.State); !got.Password.IsNull() {
		t.Errorf("password removed on the server must read back null, got %v", got.Password)
	}
}

// A server without the routes answers an empty 404; the diagnostic names the
// version and the synthetics switch.
func TestStatusPageRoutesMissing(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	fake.noRoutes = true
	r := &StatusPageResource{client: client}
	_, diags := createStatusPage(t, r, basicStatusPage())
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "ZO_SYNTHETICS_ENABLED") {
		t.Errorf("want a diagnostic naming ZO_SYNTHETICS_ENABLED, got %v", diags)
	}
}

// An open-source server drops a logo; the provider says so instead of
// reporting an inconsistent result. The page stays in state, to be replaced.
func TestStatusPageLogoOnOpenSource(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	fake.oss = true
	r := &StatusPageResource{client: client}
	plan := basicStatusPage()
	plan.LogoImg = types.StringValue("aW1n")
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: statusPageEmptyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "Enterprise") {
		t.Fatalf("want an Enterprise diagnostic, got %v", resp.Diagnostics)
	}
	if resp.State.Raw.IsNull() {
		t.Errorf("the created page must stay in state")
	}
}

// A check the user cannot read (or that does not exist) gets a diagnostic
// that says what check_ids must hold.
func TestStatusPageUnreadableCheck(t *testing.T) {
	t.Parallel()
	_, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	plan := basicStatusPage()
	plan.Components = types.ListValueMust(statusPageComponentObjTy, []attr.Value{statusPageComponent("", "API", "missing")})
	_, diags := createStatusPage(t, r, plan)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "synthetic_id") {
		t.Errorf("want a check_ids diagnostic, got %v", diags)
	}
}

func TestStatusPageImport(t *testing.T) {
	t.Parallel()
	_, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	if _, diags := createStatusPage(t, r, basicStatusPage()); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	for _, id := range []string{"default/id1", "id1"} {
		resp := &resource.ImportStateResponse{State: statusPageEmptyState(t, r)}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("import %s: %v", id, resp.Diagnostics)
		}
		got := statusPageStateOf(t, resp.State)
		if got.ID.ValueString() != "default/id1" || got.Name.ValueString() != "tf_page" ||
			len(got.Components.Elements()) != 2 {
			t.Errorf("import %s: %+v", id, got)
		}
	}
	resp := &resource.ImportStateResponse{State: statusPageEmptyState(t, r)}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: "a/b/c"}, resp)
	if !resp.Diagnostics.HasError() {
		t.Errorf("a malformed import ID must fail")
	}
}

func TestStatusPageDelete(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	state, diags := createStatusPage(t, r, basicStatusPage())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	for i := 0; i < 2; i++ { // the second delete finds it gone, which is fine
		st := tfValue(t, r, state)
		resp := &resource.DeleteResponse{State: st}
		r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("delete %d: %v", i, resp.Diagnostics)
		}
	}
	if len(fake.pages) != 0 {
		t.Errorf("page not deleted")
	}
}

func TestStatusPageValidateConfig(t *testing.T) {
	t.Parallel()
	r := &StatusPageResource{}
	plan := basicStatusPage()
	plan.Visibility = types.StringValue("password")
	c := tfValue(t, r, plan)
	resp := &resource.ValidateConfigResponse{}
	r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(c)}, resp)
	if !resp.Diagnostics.HasError() {
		t.Errorf("visibility = password without a password must fail")
	}
	plan.Password = types.StringValue("x")
	c = tfValue(t, r, plan)
	resp = &resource.ValidateConfigResponse{}
	r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(c)}, resp)
	if resp.Diagnostics.HasError() {
		t.Errorf("valid config refused: %v", resp.Diagnostics)
	}
}

// ---------------------------------------------------------------------------
// openobserve_status_page_domain
// ---------------------------------------------------------------------------

func statusPageDomainPlan(page string) StatusPageDomainResourceModel {
	return StatusPageDomainResourceModel{
		ID: types.StringUnknown(), DomainID: types.StringUnknown(), OrgID: types.StringUnknown(),
		StatusPageID: types.StringValue(page), Domain: types.StringValue("status.example.com"),
		TxtName: types.StringUnknown(), TxtValue: types.StringUnknown(),
		VerificationState: types.StringUnknown(), VerificationFailureReason: types.StringUnknown(),
		VerifiedAt: types.StringUnknown(), LastCheckedAt: types.StringUnknown(),
	}
}

func createStatusPageDomain(t *testing.T, r *StatusPageDomainResource, plan StatusPageDomainResourceModel) (StatusPageDomainResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: statusPageEmptyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		return StatusPageDomainResourceModel{}, resp.Diagnostics
	}
	var m StatusPageDomainResourceModel
	resp.State.Get(context.Background(), &m)
	return m, resp.Diagnostics
}

// A domain is claimed, read back from the page's list, keeps its TXT value
// once the server stops returning it, and is removed from state when
// released outside Terraform.
func TestStatusPageDomainLifecycle(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	fake.pages["p1"] = map[string]any{"id": "p1"}
	r := &StatusPageDomainResource{client: client}
	got, diags := createStatusPageDomain(t, r, statusPageDomainPlan("p1"))
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.ID.ValueString() != "default/p1/id1" || got.TxtValue.ValueString() != "o2v_tok" ||
		got.TxtName.ValueString() != "_o2-verify.status.example.com" || got.VerificationState.ValueString() != "pending" ||
		!got.VerifiedAt.IsNull() {
		t.Errorf("created: %+v", got)
	}

	ts := int64(1_800_000_000_000_000)
	fake.domains["id1"]["verification_state"] = 1
	fake.domains["id1"]["verified_at"] = ts
	st := tfValue(t, r, got)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	var read StatusPageDomainResourceModel
	resp.State.Get(context.Background(), &read)
	if read.VerificationState.ValueString() != "verified" || read.TxtValue.ValueString() != "o2v_tok" ||
		read.VerifiedAt.ValueString() != "2027-01-15T08:00:00Z" {
		t.Errorf("verified read: %+v", read)
	}

	for _, id := range []string{"default/p1/id1", "p1/id1"} {
		iresp := &resource.ImportStateResponse{State: statusPageEmptyState(t, r)}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, iresp)
		if iresp.Diagnostics.HasError() {
			t.Fatalf("import %s: %v", id, iresp.Diagnostics)
		}
	}

	delete(fake.domains, "id1")
	resp = &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Errorf("read of a released domain: %v %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
	dresp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, dresp)
	if dresp.Diagnostics.HasError() {
		t.Errorf("delete of a released domain: %v", dresp.Diagnostics)
	}
}

func TestStatusPageDomainOnOpenSource(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	fake.oss = true
	r := &StatusPageDomainResource{client: client}
	_, diags := createStatusPageDomain(t, r, statusPageDomainPlan("p1"))
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "Enterprise") {
		t.Errorf("want an Enterprise diagnostic, got %v", diags)
	}
}

func TestStatusPageDomainValidator(t *testing.T) {
	t.Parallel()
	for in, ok := range map[string]bool{
		"status.example.com":              true,
		"a-b.c1.example.org":              true,
		"Status.example.com":              false,
		"status.example.com.":             false,
		" status.example.com":             false,
		"localhost":                       false,
		"a..b":                            false,
		"bad_label.com":                   false,
		strings.Repeat("a", 250) + ".com": false,
	} {
		resp := &validator.StringResponse{}
		statusPageDomainValidator{}.ValidateString(context.Background(),
			validator.StringRequest{Path: path.Root("domain"), ConfigValue: types.StringValue(in)}, resp)
		if resp.Diagnostics.HasError() == ok {
			t.Errorf("%q: ok=%v, diags %v", in, ok, resp.Diagnostics)
		}
	}
}

// An open-source server keeps a logo it was told to clear; the provider says
// so instead of reporting an inconsistent result.
func TestStatusPageLogoNotClearedOnOpenSource(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	plan := basicStatusPage()
	plan.LogoImg = types.StringValue("aW1n")
	state, diags := createStatusPage(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.oss = true
	next := state
	next.LogoImg = types.StringNull()
	_, diags = updateStatusPage(t, r, next, state)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "not cleared") {
		t.Errorf("want a not-cleared diagnostic, got %v", diags)
	}
}

// A password set outside Terraform reads back as "", so a configuration
// without one plans to clear it.
func TestStatusPageReadNoticesAddedPassword(t *testing.T) {
	t.Parallel()
	fake, client := newFakeStatusPages(t)
	r := &StatusPageResource{client: client}
	state, diags := createStatusPage(t, r, basicStatusPage())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	fake.pages["id1"]["password_set"] = true
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if got := statusPageStateOf(t, resp.State); got.Password.IsNull() || got.Password.ValueString() != "" {
		t.Errorf("an unmanaged password must read back as \"\", got %v", got.Password)
	}
}

// ModifyPlan gives each planned component the id of the prior component
// with the same name, and leaves a new one unknown.
func TestStatusPageModifyPlanCarriesComponentIDs(t *testing.T) {
	t.Parallel()
	r := &StatusPageResource{}
	state := basicStatusPage()
	state.ID, state.StatusPageID, state.OrgID = types.StringValue("default/p"), types.StringValue("p"), types.StringValue("default")
	state.Slug, state.PublicURL = types.StringValue("s"), types.StringValue("u")
	state.Components = types.ListValueMust(statusPageComponentObjTy, []attr.Value{
		statusPageComponent("a", "API", "c1"), statusPageComponent("w", "Web"),
	})
	plan := state
	plan.Components = types.ListValueMust(statusPageComponentObjTy, []attr.Value{
		statusPageComponent("", "Web"), statusPageComponent("", "DB"), statusPageComponent("", "API", "c1"),
	})
	p, s := tfValue(t, r, plan), tfValue(t, r, state)
	resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), State: s, Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("modify plan: %v", resp.Diagnostics)
	}
	var got StatusPageResourceModel
	resp.Plan.Get(context.Background(), &got)
	var comps []StatusPageComponentModel
	got.Components.ElementsAs(context.Background(), &comps, false)
	if comps[0].ID.ValueString() != "w" || !comps[1].ID.IsUnknown() || comps[2].ID.ValueString() != "a" {
		t.Errorf("planned ids: %v %v %v", comps[0].ID, comps[1].ID, comps[2].ID)
	}
}
