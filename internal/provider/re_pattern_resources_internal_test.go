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
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeRePatterns stands in for /api/{org}/re_patterns and the stream
// settings and schema endpoints with the v1.2.0 rules the provider depends
// on: the create answers without an id, names are unique, an update stores
// only the pattern, a pattern in use cannot be deleted, a settings update
// needs every association field, and associations are read back from the
// stream schema. oss makes it behave like an open-source build.
type fakeRePatterns struct {
	t        *testing.T
	mu       sync.Mutex
	patterns map[string]map[string]string
	nextID   int
	streams  map[string]bool
	// assocs maps "type/stream" to its associations.
	assocs map[string][]map[string]string
	calls  []string
	bodies []map[string]any
	oss    bool
	// ignoreAssocs makes the settings endpoint answer 200 and keep nothing,
	// as an open-source build does.
	ignoreAssocs bool
	// lag is how many more id-based requests answer "not found" for a pattern
	// the database holds, as while the server's registry catches up.
	lag map[string]int
	// stale is how many schema reads after the next settings update still
	// answer with the associations from before it, as a cluster node whose
	// association map has not caught up yet.
	stale    int
	snapshot map[string][]map[string]string
	// staleList, when set, is what the lagging node holds instead of the
	// associations from before the update.
	staleList []map[string]string
}

func (f *fakeRePatterns) registryLags(id string) bool {
	if f.lag[id] > 0 {
		f.lag[id]--
		return true
	}
	return false
}

func newFakeRePatterns(t *testing.T) (*fakeRePatterns, *Client) {
	t.Helper()
	f := &fakeRePatterns{
		t:        t,
		patterns: map[string]map[string]string{},
		streams:  map[string]bool{"logs/app": true},
		assocs:   map[string][]map[string]string{},
		lag:      map[string]int{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func fakeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fakeMsg(w http.ResponseWriter, code int, msg string) {
	fakeJSON(w, code, map[string]any{"code": code, "message": msg})
}

func (f *fakeRePatterns) usage(id string) []string {
	var out []string
	for k, list := range f.assocs {
		for _, a := range list {
			if a["pattern_id"] == id {
				out = append(out, "default/"+k+":"+a["field"])
			}
		}
	}
	return out
}

func (f *fakeRePatterns) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	var body map[string]any
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("%s %s: body is not JSON: %v", r.Method, r.URL.Path, err)
		}
		f.bodies = append(f.bodies, body)
	}
	if f.oss && strings.Contains(r.URL.Path, "/re_patterns") {
		// An open-source build has no such route.
		w.WriteHeader(http.StatusNotFound)
		return
	}
	switch {
	case r.URL.Path == "/api/default/re_patterns" && r.Method == http.MethodGet:
		list := []map[string]string{}
		for _, p := range f.patterns {
			list = append(list, p)
		}
		fakeJSON(w, 200, map[string]any{"patterns": list})
	case r.URL.Path == "/api/default/re_patterns" && r.Method == http.MethodPost:
		name := body["name"].(string)
		for _, p := range f.patterns {
			if p["name"] == name {
				fakeMsg(w, 400, "Pattern with given id/name already exists in the org")
				return
			}
		}
		f.nextID++
		id := fmt.Sprintf("75%d", f.nextID)
		f.patterns[id] = map[string]string{"id": id, "name": name,
			"description": body["description"].(string), "pattern": body["pattern"].(string)}
		fakeMsg(w, 200, "Pattern created successfully")
	case strings.HasPrefix(r.URL.Path, "/api/default/re_patterns/"):
		id := strings.TrimPrefix(r.URL.Path, "/api/default/re_patterns/")
		p, ok := f.patterns[id]
		if !ok || f.registryLags(id) {
			fakeMsg(w, 404, "Pattern with id "+id+" not found")
			return
		}
		switch r.Method {
		case http.MethodGet:
			fakeJSON(w, 200, p)
		case http.MethodPut:
			for _, k := range []string{"name", "description", "pattern"} {
				if _, ok := body[k].(string); !ok {
					fakeMsg(w, 422, "missing field "+k)
					return
				}
			}
			p["pattern"] = body["pattern"].(string)
			fakeMsg(w, 200, "Pattern updated successfully")
		case http.MethodDelete:
			if u := f.usage(id); len(u) > 0 {
				raw, _ := json.Marshal(u)
				fakeMsg(w, 400, "Cannot delete pattern, associated with "+string(raw))
				return
			}
			delete(f.patterns, id)
			fakeMsg(w, 200, "Pattern removed successfully")
		}
	case strings.HasPrefix(r.URL.Path, "/api/default/streams/"):
		rest := strings.TrimPrefix(r.URL.Path, "/api/default/streams/")
		stream, op, _ := strings.Cut(rest, "/")
		key := r.URL.Query().Get("type") + "/" + stream
		if !f.streams[key] {
			fakeMsg(w, 404, "stream not found")
			return
		}
		switch op {
		case "schema":
			out := map[string]any{"name": stream, "stream_type": r.URL.Query().Get("type"), "settings": map[string]any{}}
			list := f.assocs[key]
			if old, ok := f.snapshot[key]; ok && f.stale > 0 {
				f.stale--
				list = old
			}
			if len(list) > 0 {
				full := []map[string]string{}
				for _, a := range list {
					p := f.patterns[a["pattern_id"]]
					full = append(full, map[string]string{"field": a["field"], "pattern_id": a["pattern_id"],
						"policy": a["policy"], "apply_at": a["apply_at"], "pattern_name": p["name"],
						"description": p["description"], "pattern": p["pattern"]})
				}
				out["pattern_associations"] = full
			}
			fakeJSON(w, 200, out)
		case "settings":
			pa, _ := body["pattern_associations"].(map[string]any)
			if pa == nil {
				fakeMsg(w, 200, "")
				return
			}
			parse := func(v any) []map[string]string {
				var out []map[string]string
				for _, item := range v.([]any) {
					m := item.(map[string]any)
					a := map[string]string{}
					for _, k := range []string{"field", "pattern_name", "description", "pattern", "pattern_id", "policy", "apply_at"} {
						s, ok := m[k].(string)
						if !ok {
							f.t.Errorf("association is missing %q, which the server requires: %v", k, m)
						}
						a[k] = s
					}
					out = append(out, a)
				}
				return out
			}
			add, remove := parse(pa["add"]), parse(pa["remove"])
			for _, a := range append(append([]map[string]string{}, add...), remove...) {
				if _, ok := f.patterns[a["pattern_id"]]; !ok || f.registryLags(a["pattern_id"]) {
					fakeMsg(w, 400, "pattern with id "+a["pattern_id"]+" not found")
					return
				}
			}
			for _, a := range add {
				if a["policy"] == "Detect" {
					fakeMsg(w, 400, `invalid policy for field message: unsupported value "Detect": the Detect policy requires ZO_SDR_DETECT_POLICY_ENABLED=true on this node`)
					return
				}
			}
			if f.ignoreAssocs {
				fakeMsg(w, 200, "")
				return
			}
			list := f.assocs[key]
			if f.stale > 0 {
				old := make([]map[string]string, 0, len(list))
				for _, a := range list {
					c := map[string]string{}
					for k, v := range a {
						c[k] = v
					}
					old = append(old, c)
				}
				if f.staleList != nil {
					old = f.staleList
				}
				f.snapshot = map[string][]map[string]string{key: old}
			}
			for _, rm := range remove {
				kept := list[:0]
				for _, a := range list {
					if a["field"] != rm["field"] || a["pattern_id"] != rm["pattern_id"] {
						kept = append(kept, a)
					}
				}
				list = kept
			}
			for _, a := range add {
				list = append(list, map[string]string{"field": a["field"], "pattern_id": a["pattern_id"],
					"policy": a["policy"], "apply_at": a["apply_at"]})
			}
			f.assocs[key] = list
			fakeMsg(w, 200, "")
		}
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
	}
}

// ---------------------------------------------------------------------------
// Generic request helpers
// ---------------------------------------------------------------------------

func rpEmptyState(t *testing.T, res resource.Resource) tfsdk.State {
	t.Helper()
	ctx := context.Background()
	sr := &resource.SchemaResponse{}
	res.Schema(ctx, resource.SchemaRequest{}, sr)
	return tfsdk.State{Schema: sr.Schema, Raw: tftypes.NewValue(sr.Schema.Type().TerraformType(ctx), nil)}
}

func rpCreate(t *testing.T, res resource.Resource, plan any) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, res, plan)
	resp := &resource.CreateResponse{State: rpEmptyState(t, res)}
	res.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	return resp.State, resp.Diagnostics
}

func rpRead(t *testing.T, res resource.Resource, state any) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	s := tfValue(t, res, state)
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: s.Schema, Raw: s.Raw.Copy()}}
	res.Read(context.Background(), resource.ReadRequest{State: s}, resp)
	return resp.State, resp.Diagnostics
}

func rpUpdate(t *testing.T, res resource.Resource, plan, state any) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	req, resp := updateRequest(t, res, plan, state, plan)
	res.Update(context.Background(), req, resp)
	return resp.State, resp.Diagnostics
}

func rpDelete(t *testing.T, res resource.Resource, state any) diag.Diagnostics {
	t.Helper()
	resp := &resource.DeleteResponse{}
	res.Delete(context.Background(), resource.DeleteRequest{State: tfValue(t, res, state)}, resp)
	return resp.Diagnostics
}

func rpImport(t *testing.T, res resource.ResourceWithImportState, id string) (tfsdk.State, diag.Diagnostics) {
	t.Helper()
	resp := &resource.ImportStateResponse{State: rpEmptyState(t, res)}
	res.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
	return resp.State, resp.Diagnostics
}

func rpDecode[T any](t *testing.T, s tfsdk.State) T {
	t.Helper()
	var m T
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return m
}

func rpDiagText(d diag.Diagnostics) string {
	var b strings.Builder
	for _, x := range d {
		b.WriteString(x.Summary() + ": " + x.Detail() + "\n")
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// openobserve_regex_pattern
// ---------------------------------------------------------------------------

func regexPatternPlan(name, desc, pattern string) RegexPatternResourceModel {
	return RegexPatternResourceModel{
		ID:          types.StringUnknown(),
		PatternID:   types.StringUnknown(),
		OrgID:       types.StringUnknown(),
		Name:        types.StringValue(name),
		Description: types.StringValue(desc),
		Pattern:     types.StringValue(pattern),
	}
}

func TestRegexPatternCreateFindsIDByName(t *testing.T) {
	t.Parallel()
	fake, client := newFakeRePatterns(t)
	// Another pattern exists, so the lookup must match by name.
	fake.patterns["700"] = map[string]string{"id": "700", "name": "other", "description": "", "pattern": "x"}
	r := &RegexPatternResource{client: client}

	st, d := rpCreate(t, r, regexPatternPlan("tf_email", "emails", `\S+@\S+`))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	got := rpDecode[RegexPatternResourceModel](t, st)
	if got.PatternID.ValueString() != "751" || got.ID.ValueString() != "default/751" || got.OrgID.ValueString() != "default" {
		t.Errorf("ids: %v %v %v", got.PatternID, got.ID, got.OrgID)
	}
	if got.Pattern.ValueString() != `\S+@\S+` || got.Description.ValueString() != "emails" {
		t.Errorf("read back: %+v", got)
	}
	if b := fake.bodies[0]; b["name"] != "tf_email" || b["description"] != "emails" || b["pattern"] != `\S+@\S+` {
		t.Errorf("create body: %v", b)
	}
}

func TestRegexPatternCreateDuplicateNameSaysImport(t *testing.T) {
	t.Parallel()
	fake, client := newFakeRePatterns(t)
	fake.patterns["700"] = map[string]string{"id": "700", "name": "tf_email", "description": "", "pattern": "x"}
	r := &RegexPatternResource{client: client}
	_, d := rpCreate(t, r, regexPatternPlan("tf_email", "", "y"))
	if !d.HasError() || !strings.Contains(rpDiagText(d), "terraform import") {
		t.Fatalf("want an already-exists error naming import, got %s", rpDiagText(d))
	}
}

func TestRegexPatternUpdateSendsAllFieldsAndReadsBack(t *testing.T) {
	t.Parallel()
	fake, client := newFakeRePatterns(t)
	r := &RegexPatternResource{client: client}
	st, d := rpCreate(t, r, regexPatternPlan("tf_num", "d", `\d+`))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	state := rpDecode[RegexPatternResourceModel](t, st)
	plan := state
	plan.Pattern = types.StringValue(`[0-9]{4,}`)
	st, d = rpUpdate(t, r, plan, state)
	if d.HasError() {
		t.Fatalf("update: %s", rpDiagText(d))
	}
	got := rpDecode[RegexPatternResourceModel](t, st)
	if got.Pattern.ValueString() != `[0-9]{4,}` || fake.patterns["751"]["pattern"] != `[0-9]{4,}` {
		t.Errorf("pattern not updated: %v / %v", got.Pattern, fake.patterns["751"])
	}
	last := fake.bodies[len(fake.bodies)-1]
	if last["name"] != "tf_num" || last["description"] != "d" {
		t.Errorf("update body must carry name and description: %v", last)
	}
}

func TestRegexPatternReadRemovesMissing(t *testing.T) {
	t.Parallel()
	_, client := newFakeRePatterns(t)
	r := &RegexPatternResource{client: client}
	state := regexPatternPlan("tf_gone", "", "x")
	state.ID, state.PatternID, state.OrgID = types.StringValue("default/9"), types.StringValue("9"), types.StringValue("default")
	st, d := rpRead(t, r, state)
	if d.HasError() {
		t.Fatalf("read: %s", rpDiagText(d))
	}
	if !st.Raw.IsNull() {
		t.Errorf("a missing pattern must be removed from state")
	}
}

func TestRegexPatternDeleteInUseExplains(t *testing.T) {
	t.Parallel()
	fake, client := newFakeRePatterns(t)
	fake.patterns["700"] = map[string]string{"id": "700", "name": "tf_p", "description": "", "pattern": "x"}
	fake.assocs["logs/app"] = []map[string]string{{"field": "message", "pattern_id": "700", "policy": "Redact", "apply_at": "AtIngestion"}}
	r := &RegexPatternResource{client: client}
	state := regexPatternPlan("tf_p", "", "x")
	state.ID, state.PatternID, state.OrgID = types.StringValue("default/700"), types.StringValue("700"), types.StringValue("default")
	d := rpDelete(t, r, state)
	text := rpDiagText(d)
	if !d.HasError() || !strings.Contains(text, "openobserve_stream_pattern_association") || !strings.Contains(text, "logs/app:message") {
		t.Fatalf("want an in-use error naming the association resource and the stream field, got %s", text)
	}
	delete(fake.assocs, "logs/app")
	if d := rpDelete(t, r, state); d.HasError() {
		t.Fatalf("delete: %s", rpDiagText(d))
	}
	if d := rpDelete(t, r, state); d.HasError() {
		t.Fatalf("deleting a missing pattern must succeed: %s", rpDiagText(d))
	}
}

func TestRegexPatternOpenSourceSaysEnterprise(t *testing.T) {
	t.Parallel()
	fake, client := newFakeRePatterns(t)
	fake.oss = true
	r := &RegexPatternResource{client: client}
	_, d := rpCreate(t, r, regexPatternPlan("tf_x", "", "x"))
	if !d.HasError() || !strings.Contains(rpDiagText(d), "require OpenObserve Enterprise") {
		t.Fatalf("got %s", rpDiagText(d))
	}
}

func TestRegexPatternImport(t *testing.T) {
	t.Parallel()
	fake, client := newFakeRePatterns(t)
	fake.patterns["700"] = map[string]string{"id": "700", "name": "tf_p", "description": "dd", "pattern": "x"}
	r := &RegexPatternResource{client: client}
	for _, id := range []string{"default/700", "700"} {
		st, d := rpImport(t, r, id)
		if d.HasError() {
			t.Fatalf("import %s: %s", id, rpDiagText(d))
		}
		got := rpDecode[RegexPatternResourceModel](t, st)
		if got.ID.ValueString() != "default/700" || got.Name.ValueString() != "tf_p" || got.Description.ValueString() != "dd" {
			t.Errorf("import %s: %+v", id, got)
		}
	}
	if _, d := rpImport(t, r, "default/nope"); !d.HasError() {
		t.Errorf("importing a missing pattern must fail")
	}
}

func TestRegexPatternNameRefusesColon(t *testing.T) {
	t.Parallel()
	if regexPatternNameRe.MatchString("a:b") || !regexPatternNameRe.MatchString("tf_ok name") {
		t.Errorf("name pattern is wrong")
	}
}

// ---------------------------------------------------------------------------
// openobserve_stream_pattern_association
// ---------------------------------------------------------------------------

func assocPlan(patternID, policy, applyAt string) StreamPatternAssociationResourceModel {
	return StreamPatternAssociationResourceModel{
		ID:          types.StringUnknown(),
		OrgID:       types.StringUnknown(),
		StreamName:  types.StringValue("app"),
		StreamType:  types.StringValue("logs"),
		Field:       types.StringValue("message"),
		PatternID:   types.StringValue(patternID),
		Policy:      types.StringValue(policy),
		ApplyAt:     types.StringValue(applyAt),
		PatternName: types.StringUnknown(),
	}
}

func newAssocFake(t *testing.T) (*fakeRePatterns, *StreamPatternAssociationResource) {
	t.Helper()
	fake, client := newFakeRePatterns(t)
	fake.patterns["700"] = map[string]string{"id": "700", "name": "tf_p", "description": "", "pattern": `\d+`}
	return fake, &StreamPatternAssociationResource{client: client}
}

func settingsBodies(fake *fakeRePatterns) []map[string]any {
	var out []map[string]any
	for _, b := range fake.bodies {
		if pa, ok := b["pattern_associations"].(map[string]any); ok {
			out = append(out, pa)
		}
	}
	return out
}

func TestStreamPatternAssociationCreateAddsAndReadsBack(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	st, d := rpCreate(t, r, assocPlan("700", "Redact", "AtIngestion"))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	got := rpDecode[StreamPatternAssociationResourceModel](t, st)
	if got.ID.ValueString() != "default/logs/app/message/700" || got.PatternName.ValueString() != "tf_p" {
		t.Errorf("state: %+v", got)
	}
	bodies := settingsBodies(fake)
	if len(bodies) != 1 {
		t.Fatalf("want one settings update, got %v", bodies)
	}
	if add := bodies[0]["add"].([]any); len(add) != 1 || len(bodies[0]["remove"].([]any)) != 0 {
		t.Errorf("create must only add: %v", bodies[0])
	}
}

func TestStreamPatternAssociationCreateRefusesExisting(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	fake.assocs["logs/app"] = []map[string]string{{"field": "message", "pattern_id": "700", "policy": "Hash", "apply_at": "Both"}}
	_, d := rpCreate(t, r, assocPlan("700", "Redact", "AtIngestion"))
	if !d.HasError() || !strings.Contains(rpDiagText(d), "default/logs/app/message/700") {
		t.Fatalf("want an already-exists error with the import ID, got %s", rpDiagText(d))
	}
	if len(settingsBodies(fake)) != 0 {
		t.Errorf("an existing association must not be added again")
	}
}

func TestStreamPatternAssociationCreateMissingStream(t *testing.T) {
	t.Parallel()
	_, r := newAssocFake(t)
	plan := assocPlan("700", "Redact", "AtIngestion")
	plan.StreamName = types.StringValue("nope")
	_, d := rpCreate(t, r, plan)
	if !d.HasError() || !strings.Contains(rpDiagText(d), "Stream not found") {
		t.Fatalf("got %s", rpDiagText(d))
	}
}

func TestStreamPatternAssociationCreateDetectDisabled(t *testing.T) {
	t.Parallel()
	_, r := newAssocFake(t)
	_, d := rpCreate(t, r, assocPlan("700", "Detect", "AtIngestion"))
	if !d.HasError() || !strings.Contains(rpDiagText(d), "ZO_SDR_DETECT_POLICY_ENABLED") {
		t.Fatalf("got %s", rpDiagText(d))
	}
}

func TestStreamPatternAssociationCreateNotKeptIsAnError(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	fake.ignoreAssocs = true
	_, d := rpCreate(t, r, assocPlan("700", "Redact", "AtIngestion"))
	if !d.HasError() || !strings.Contains(rpDiagText(d), "Enterprise") {
		t.Fatalf("got %s", rpDiagText(d))
	}
}

// On a cluster the read after an update can reach a node that still holds
// the old policy; the read-back waits for the planned one, and reports a
// node that never catches up instead of storing the old values.
func TestStreamPatternAssociationUpdateWaitsForStaleNode(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	st, d := rpCreate(t, r, assocPlan("700", "Redact", "AtIngestion"))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	state := rpDecode[StreamPatternAssociationResourceModel](t, st)
	plan := state
	plan.Policy, plan.ApplyAt = types.StringValue("Hash"), types.StringValue("Both")
	fake.mu.Lock()
	fake.stale = 3
	fake.mu.Unlock()
	st, d = rpUpdate(t, r, plan, state)
	if d.HasError() {
		t.Fatalf("update must wait for the node to catch up: %s", rpDiagText(d))
	}
	if got := rpDecode[StreamPatternAssociationResourceModel](t, st); got.Policy.ValueString() != "Hash" || got.ApplyAt.ValueString() != "Both" {
		t.Errorf("state: %+v", got)
	}

	// A node that never catches up is an error, not the old policy in state.
	state = rpDecode[StreamPatternAssociationResourceModel](t, st)
	plan = state
	plan.Policy = types.StringValue("DropField")
	fake.mu.Lock()
	fake.stale = 1 << 30
	fake.mu.Unlock()
	_, d = rpUpdate(t, r, plan, state)
	if !d.HasError() || !strings.Contains(rpDiagText(d), "still reports policy Hash, Both") {
		t.Fatalf("want a not-updated error, got %s", rpDiagText(d))
	}
}

// After a create, a node that still holds an older association for the same
// field and pattern is a warning, not an error that would taint it: the
// server stored the planned values, and those are what state records.
func TestStreamPatternAssociationCreateStaleNodeWarns(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	fake.stale = 1 << 30
	fake.staleList = []map[string]string{{"field": "message", "pattern_id": "700", "policy": "Hash", "apply_at": "Both"}}
	st, d := rpCreate(t, r, assocPlan("700", "Redact", "AtIngestion"))
	if d.HasError() || d.WarningsCount() != 1 || !strings.Contains(rpDiagText(d), "still reports policy Hash, Both") {
		t.Fatalf("want one stale warning, got %s", rpDiagText(d))
	}
	got := rpDecode[StreamPatternAssociationResourceModel](t, st)
	if got.Policy.ValueString() != "Redact" || got.ApplyAt.ValueString() != "AtIngestion" || got.PatternName.ValueString() != "tf_p" {
		t.Errorf("state must hold the planned values: %+v", got)
	}
}

func TestStreamPatternAssociationUpdateRemovesOldAndAddsNew(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	st, d := rpCreate(t, r, assocPlan("700", "Redact", "AtIngestion"))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	state := rpDecode[StreamPatternAssociationResourceModel](t, st)
	plan := state
	plan.Policy, plan.ApplyAt = types.StringValue("Hash"), types.StringValue("Both")
	st, d = rpUpdate(t, r, plan, state)
	if d.HasError() {
		t.Fatalf("update: %s", rpDiagText(d))
	}
	got := rpDecode[StreamPatternAssociationResourceModel](t, st)
	if got.Policy.ValueString() != "Hash" || got.ApplyAt.ValueString() != "Both" {
		t.Errorf("state: %+v", got)
	}
	bodies := settingsBodies(fake)
	upd := bodies[len(bodies)-1]
	rm := upd["remove"].([]any)[0].(map[string]any)
	add := upd["add"].([]any)[0].(map[string]any)
	if rm["policy"] != "Redact" || rm["apply_at"] != "AtIngestion" || add["policy"] != "Hash" || add["apply_at"] != "Both" {
		t.Errorf("update must remove the old association and add the new one: %v", upd)
	}
	if n := len(fake.assocs["logs/app"]); n != 1 {
		t.Errorf("want one association after the update, got %d", n)
	}
}

func TestStreamPatternAssociationDeleteSendsRemove(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	fake.assocs["logs/app"] = []map[string]string{
		{"field": "message", "pattern_id": "700", "policy": "Redact", "apply_at": "AtIngestion"},
		{"field": "other", "pattern_id": "700", "policy": "Hash", "apply_at": "Both"},
	}
	state := assocPlan("700", "Redact", "AtIngestion")
	state.ID, state.OrgID, state.PatternName = types.StringValue("default/logs/app/message/700"), types.StringValue("default"), types.StringValue("tf_p")
	if d := rpDelete(t, r, state); d.HasError() {
		t.Fatalf("delete: %s", rpDiagText(d))
	}
	bodies := settingsBodies(fake)
	if len(bodies) != 1 || len(bodies[0]["add"].([]any)) != 0 || len(bodies[0]["remove"].([]any)) != 1 {
		t.Fatalf("delete must send exactly one remove: %v", bodies)
	}
	if list := fake.assocs["logs/app"]; len(list) != 1 || list[0]["field"] != "other" {
		t.Errorf("only the owned association may go: %v", list)
	}

	// A deleted stream took the association with it.
	state.StreamName = types.StringValue("gone")
	if d := rpDelete(t, r, state); d.HasError() {
		t.Fatalf("delete on a missing stream: %s", rpDiagText(d))
	}
}

func TestStreamPatternAssociationReadRemovesMissing(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	state := assocPlan("700", "Redact", "AtIngestion")
	state.ID, state.OrgID, state.PatternName = types.StringValue("default/logs/app/message/700"), types.StringValue("default"), types.StringValue("tf_p")
	st, d := rpRead(t, r, state)
	if d.HasError() || !st.Raw.IsNull() {
		t.Fatalf("a missing association must leave state: %s", rpDiagText(d))
	}
	// Drift in policy is reported.
	fake.assocs["logs/app"] = []map[string]string{{"field": "message", "pattern_id": "700", "policy": "Hash", "apply_at": "AtSearch"}}
	st, d = rpRead(t, r, state)
	if d.HasError() {
		t.Fatalf("read: %s", rpDiagText(d))
	}
	got := rpDecode[StreamPatternAssociationResourceModel](t, st)
	if got.Policy.ValueString() != "Hash" || got.ApplyAt.ValueString() != "AtSearch" {
		t.Errorf("drift not read: %+v", got)
	}
}

func TestStreamPatternAssociationImport(t *testing.T) {
	t.Parallel()
	fake, r := newAssocFake(t)
	fake.assocs["logs/app"] = []map[string]string{{"field": "message", "pattern_id": "700", "policy": "Redact", "apply_at": "Both"}}
	for _, id := range []string{"default/logs/app/message/700", "logs/app/message/700"} {
		st, d := rpImport(t, r, id)
		if d.HasError() {
			t.Fatalf("import %s: %s", id, rpDiagText(d))
		}
		got := rpDecode[StreamPatternAssociationResourceModel](t, st)
		if got.ID.ValueString() != "default/logs/app/message/700" || got.ApplyAt.ValueString() != "Both" || got.Field.ValueString() != "message" {
			t.Errorf("import %s: %+v", id, got)
		}
	}
	for _, id := range []string{"logs/app/700", "default/logs/app//700", "default/logs/app/other/700"} {
		if _, d := rpImport(t, r, id); !d.HasError() {
			t.Errorf("import %q must fail", id)
		}
	}
}
