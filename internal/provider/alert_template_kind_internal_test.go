package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const testTemplatesPath = "/api/default/alerts/templates"

// templateServer stores templates the way OpenObserve does: a write without
// kind is custom on create and keeps the stored kind on update. With old set it
// drops kind, as servers older than v1.0.0 do.
type templateServer struct {
	mu       sync.Mutex
	old      bool
	stored   map[string]map[string]any
	lastBody map[string]any
}

func newTemplateServer(t *testing.T, old bool) (*templateServer, *Client) {
	t.Helper()
	s := &templateServer{old: old, stored: map[string]map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, testTemplatesPath), "/")
		switch r.Method {
		case http.MethodGet:
			obj, ok := s.stored[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(obj)
		case http.MethodPost, http.MethodPut:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("%s %s: body is not JSON: %v", r.Method, r.URL.Path, err)
			}
			s.lastBody = body
			obj := map[string]any{}
			for k, v := range body {
				obj[k] = v
			}
			if r.Method == http.MethodPost {
				name = body["name"].(string)
			}
			switch {
			case s.old:
				delete(obj, "kind")
			case obj["kind"] == nil && r.Method == http.MethodPost:
				obj["kind"] = "custom"
			case obj["kind"] == nil:
				obj["kind"] = s.stored[name]["kind"]
			}
			s.stored[name] = obj
			_, _ = w.Write([]byte(`{"code":200}`))
		}
	}))
	t.Cleanup(srv.Close)
	return s, newClient(srv.URL, "u", "p", "default")
}

func templateModel(kind types.String) AlertTemplateResourceModel {
	return AlertTemplateResourceModel{
		ID:           types.StringValue("default/t1"),
		OrgID:        types.StringValue("default"),
		Name:         types.StringValue("t1"),
		Body:         types.StringValue(`{"title":"{alert_name}"}`),
		TemplateType: types.StringValue("http"),
		Title:        types.StringValue(""),
		IsDefault:    types.BoolValue(false),
		Kind:         kind,
	}
}

func createTemplate(t *testing.T, c *Client, kind types.String) (*resource.CreateResponse, AlertTemplateResourceModel) {
	t.Helper()
	r := &AlertTemplateResource{client: c}
	plan := templateModel(kind)
	plan.ID, plan.IsDefault = types.StringUnknown(), types.BoolUnknown()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	var got AlertTemplateResourceModel
	if !resp.Diagnostics.HasError() {
		if d := resp.State.Get(context.Background(), &got); d.HasError() {
			t.Fatalf("decode state: %v", d)
		}
	}
	return resp, got
}

// Create sends a configured kind, and an unset one resolves to the server's
// custom without being sent.
func TestAlertTemplateCreateKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		kind     types.String
		wantSent any
		want     string
	}{
		{"content", types.StringValue("content"), "content", "content"},
		{"custom", types.StringValue("custom"), "custom", "custom"},
		{"unset", types.StringUnknown(), nil, "custom"},
	} {
		fake, c := newTemplateServer(t, false)
		resp, got := createTemplate(t, c, tc.kind)
		if resp.Diagnostics.HasError() {
			t.Fatalf("%s: %v", tc.name, resp.Diagnostics)
		}
		if fake.lastBody["kind"] != tc.wantSent {
			t.Errorf("%s: POST kind %v, want %v", tc.name, fake.lastBody["kind"], tc.wantSent)
		}
		if got.Kind.ValueString() != tc.want {
			t.Errorf("%s: state kind %v, want %q", tc.name, got.Kind, tc.want)
		}
	}
}

// An update that does not know the kind leaves it out, so the server keeps a
// kind set in the UI; a configured kind replaces it.
func TestAlertTemplateUpdateKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		planned  types.String
		wantSent any
		want     string
	}{
		{"unknown keeps the stored kind", types.StringUnknown(), nil, "content"},
		{"configured replaces it", types.StringValue("custom"), "custom", "custom"},
	} {
		fake, c := newTemplateServer(t, false)
		fake.stored["t1"] = map[string]any{"name": "t1", "body": "{}", "type": "http", "title": "", "kind": "content"}
		r := &AlertTemplateResource{client: c}
		req, resp := updateRequest(t, r, templateModel(tc.planned), templateModel(types.StringValue("content")), templateModel(tc.planned))
		r.Update(context.Background(), req, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("%s: %v", tc.name, resp.Diagnostics)
		}
		if fake.lastBody["kind"] != tc.wantSent {
			t.Errorf("%s: PUT kind %v, want %v", tc.name, fake.lastBody["kind"], tc.wantSent)
		}
		var got AlertTemplateResourceModel
		if d := resp.State.Get(context.Background(), &got); d.HasError() || got.Kind.ValueString() != tc.want {
			t.Errorf("%s: state kind %v, want %q (%v)", tc.name, got.Kind, tc.want, d)
		}
	}
}

// Read reports the server's kind, so a change made in the UI shows as drift
// and an import picks it up.
func TestAlertTemplateReadKind(t *testing.T) {
	t.Parallel()
	fake, c := newTemplateServer(t, false)
	fake.stored["t1"] = map[string]any{"name": "t1", "body": "{}", "type": "http", "title": "", "kind": "content"}
	r := &AlertTemplateResource{client: c}
	st := tfValue(t, r, templateModel(types.StringValue("custom")))
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	var got AlertTemplateResourceModel
	if d := resp.State.Get(context.Background(), &got); d.HasError() || got.Kind.ValueString() != "content" {
		t.Errorf("state kind %v, want content (%v %v)", got.Kind, resp.Diagnostics, d)
	}
}

// On a server that drops kind, create warns and keeps the planned kind, so the
// template is not tainted; update fails with the same message.
func TestAlertTemplateKindOnOldServer(t *testing.T) {
	t.Parallel()
	fake, c := newTemplateServer(t, true)
	resp, got := createTemplate(t, c, types.StringValue("content"))
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 1 {
		t.Fatalf("create: %v", resp.Diagnostics)
	}
	if got.Kind.ValueString() != "content" {
		t.Errorf("create state kind %v, want the planned content", got.Kind)
	}

	r := &AlertTemplateResource{client: c}
	req, uresp := updateRequest(t, r, templateModel(types.StringValue("content")),
		templateModel(types.StringNull()), templateModel(types.StringValue("content")))
	r.Update(context.Background(), req, uresp)
	if !uresp.Diagnostics.HasError() {
		t.Error("update: want an error")
	}

	// Unset, nothing is sent and nothing is reported.
	fake.stored = map[string]map[string]any{}
	resp, got = createTemplate(t, c, types.StringUnknown())
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 0 || !got.Kind.IsNull() {
		t.Errorf("unset create: kind %v, %v", got.Kind, resp.Diagnostics)
	}
}
