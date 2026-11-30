package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakeOncallCore stands in for /api/{org}/oncall with the v1.2.0 rules the
// provider depends on: team updates patch (absent fields untouched, null
// description clears), member emails are trimmed and lowercased, ownership
// values are lowercased, a team channel left out falls back to the policy,
// and a missing object answers 404 with a JSON message while a missing route
// answers a bare 404.
type fakeOncallCore struct {
	t        *testing.T
	mu       sync.Mutex
	teams    map[string]map[string]any
	members  map[string][]string
	rules    map[string]map[string]any
	channels map[string][]string // nil entry: falls back to the policy
	sameRoom map[string]string
	routing  *string
	nextID   int
	// bodies records each request body by "METHOD path".
	bodies map[string][]byte
	// disabled answers every route with a bare 404, as a server without on-call.
	disabled bool
}

func newFakeOncallCore(t *testing.T) (*fakeOncallCore, *Client) {
	t.Helper()
	f := &fakeOncallCore{
		t: t, teams: map[string]map[string]any{}, members: map[string][]string{},
		rules: map[string]map[string]any{}, channels: map[string][]string{}, sameRoom: map[string]string{},
		bodies: map[string][]byte{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakeOncallCore) id(prefix string) string {
	f.nextID++
	return fmt.Sprintf("%s%d", prefix, f.nextID)
}

func oncallWriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func oncallErr(w http.ResponseWriter, code int, msg string) {
	oncallWriteJSON(w, code, map[string]any{"code": code, "message": msg})
}

// teamView is a team row with its own channel, when it has one.
func (f *fakeOncallCore) teamView(id string) map[string]any {
	out := map[string]any{}
	for k, v := range f.teams[id] {
		out[k] = v
	}
	if ch, ok := f.channels[id]; ok && ch != nil {
		out["channel_destinations"] = ch
	}
	return out
}

func (f *fakeOncallCore) channelView(teamID string) map[string]any {
	ch, own := f.channels[teamID]
	src := "team"
	if !own || ch == nil {
		src, ch = "policy", []string{"policy_dest"}
	}
	var same any
	if s := f.sameRoom[teamID]; s != "" {
		for _, d := range ch {
			if d == s {
				same = s
			}
		}
	}
	return map[string]any{"team_id": teamID, "destinations": ch, "source": src, "slack_channel_set": false,
		"slack_same_room_destination": same}
}

func (f *fakeOncallCore) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	f.bodies[key] = body
	if f.disabled || !strings.HasPrefix(r.URL.Path, "/api/default/oncall/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	rest := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/default/oncall/"), "/")
	var in map[string]any
	_ = json.Unmarshal(body, &in)
	teamGone := func(id string) bool {
		if f.teams[id] == nil {
			oncallErr(w, 404, fmt.Sprintf("on-call team `%s` not found", id))
			return true
		}
		return false
	}

	switch {
	case rest[0] == "teams" && len(rest) == 1 && r.Method == http.MethodPost:
		id := f.id("team")
		row := map[string]any{"id": id, "org_id": "default", "name": in["name"], "timezone": in["timezone"]}
		if d, ok := in["description"]; ok && d != nil {
			row["description"] = d
		}
		f.teams[id] = row
		oncallWriteJSON(w, 200, row)
	case rest[0] == "teams" && len(rest) == 1 && r.Method == http.MethodGet:
		ids := make([]string, 0, len(f.teams))
		for id := range f.teams {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		out := []any{}
		for _, id := range ids {
			out = append(out, f.teamView(id))
		}
		oncallWriteJSON(w, 200, out)
	case rest[0] == "teams" && len(rest) == 2:
		id := rest[1]
		if teamGone(id) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			oncallWriteJSON(w, 200, f.teamView(id))
		case http.MethodPut:
			row := f.teams[id]
			for _, k := range []string{"name", "timezone"} {
				if v, ok := in[k]; ok {
					row[k] = v
				}
			}
			if d, ok := in["description"]; ok {
				if d == nil {
					delete(row, "description")
				} else {
					row["description"] = d
				}
			}
			oncallWriteJSON(w, 200, row)
		case http.MethodDelete:
			if f.routing != nil && *f.routing == id {
				oncallErr(w, 409, "`x` is this organization's default on-call team")
				return
			}
			// The server deletes the team's members, channel and ownership
			// rules with it.
			delete(f.teams, id)
			delete(f.members, id)
			delete(f.channels, id)
			for rid, rule := range f.rules {
				if rule["team_id"] == id {
					delete(f.rules, rid)
				}
			}
			oncallErr(w, 200, "Team deleted")
		}
	case rest[0] == "teams" && len(rest) == 3 && rest[2] == "members":
		id := rest[1]
		if teamGone(id) {
			return
		}
		roster := func() []any {
			out := []any{}
			for i, e := range f.members[id] {
				out = append(out, map[string]any{"id": fmt.Sprint(i), "team_id": id, "user_email": e})
			}
			return out
		}
		switch r.Method {
		case http.MethodGet:
			oncallWriteJSON(w, 200, roster())
		case http.MethodPost:
			email := strings.ToLower(strings.TrimSpace(fmt.Sprint(in["user_email"])))
			found := false
			for _, e := range f.members[id] {
				found = found || e == email
			}
			if !found {
				f.members[id] = append(f.members[id], email)
			}
			oncallWriteJSON(w, 200, roster())
		case http.MethodDelete:
			email := strings.ToLower(r.URL.Query().Get("user_email"))
			kept := []string{}
			for _, e := range f.members[id] {
				if e != email {
					kept = append(kept, e)
				}
			}
			if len(kept) == len(f.members[id]) {
				oncallErr(w, 404, "not a member")
				return
			}
			f.members[id] = kept
			oncallErr(w, 200, "Member removed")
		}
	case rest[0] == "teams" && len(rest) == 3 && rest[2] == "channel":
		id := rest[1]
		if teamGone(id) {
			return
		}
		if r.Method == http.MethodPut {
			var list []string // nil: back to the policy's list
			if d, ok := in["destinations"]; ok {
				list = []string{}
				for _, v := range d.([]any) {
					list = append(list, v.(string))
				}
			}
			// A named same-room destination must be in the list being saved
			// (the policy's when destinations is left out).
			effective := list
			if effective == nil {
				effective = []string{"policy_dest"}
			}
			s, setSame := in["slack_same_room_destination"].(string)
			if setSame && s != "" {
				found := false
				for _, d := range effective {
					found = found || d == s
				}
				if !found {
					oncallErr(w, 400, fmt.Sprintf("`%s` is not one of this team's webhook destinations", s))
					return
				}
			}
			if list == nil {
				delete(f.channels, id)
			} else {
				f.channels[id] = list
			}
			if setSame {
				f.sameRoom[id] = s
			}
		}
		oncallWriteJSON(w, 200, f.channelView(id))
	case rest[0] == "routing":
		if r.Method == http.MethodPut {
			// The team is checked before anything is written.
			v, _ := in["default_team_id"].(string)
			if v != "" && teamGone(v) {
				return
			}
			f.routing = nil
			if v != "" {
				f.routing = &v
			}
		}
		out := map[string]any{"org_id": "default", "default_team_id": nil, "default_team_name": nil}
		if f.routing != nil {
			out["default_team_id"] = *f.routing
			out["default_team_name"] = f.teams[*f.routing]["name"]
		}
		oncallWriteJSON(w, 200, out)
	case rest[0] == "ownership":
		write := func(id string) map[string]any {
			dims := map[string]any{}
			for k, v := range in["dimensions"].(map[string]any) {
				dims[strings.TrimSpace(k)] = strings.ToLower(strings.TrimSpace(v.(string)))
			}
			row := map[string]any{"id": id, "org_id": "default", "team_id": in["team_id"], "dimensions": dims}
			f.rules[id] = row
			return row
		}
		switch {
		case r.Method == http.MethodGet:
			out := []any{}
			for _, row := range f.rules {
				out = append(out, row)
			}
			oncallWriteJSON(w, 200, out)
		case r.Method == http.MethodPost:
			if teamGone(fmt.Sprint(in["team_id"])) {
				return
			}
			oncallWriteJSON(w, 200, write(f.id("rule")))
		case r.Method == http.MethodPut:
			// The team is checked before the rule.
			if teamGone(fmt.Sprint(in["team_id"])) {
				return
			}
			if f.rules[rest[1]] == nil {
				oncallErr(w, 404, "Rule not found")
				return
			}
			oncallWriteJSON(w, 200, write(rest[1]))
		case f.rules[rest[1]] == nil:
			oncallErr(w, 404, "Rule not found")
		case r.Method == http.MethodDelete:
			delete(f.rules, rest[1])
			oncallErr(w, 200, "Rule deleted")
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// ---------------------------------------------------------------------------
// Generic drivers
// ---------------------------------------------------------------------------

func oncallEmptyState(t *testing.T, r resource.Resource) tfsdk.State {
	t.Helper()
	resp := &resource.SchemaResponse{}
	r.Schema(context.Background(), resource.SchemaRequest{}, resp)
	return tfsdk.State{Schema: resp.Schema, Raw: tftypes.NewValue(resp.Schema.Type().TerraformType(context.Background()), nil)}
}

func oncallCreate(t *testing.T, r resource.Resource, plan any, out any) diag.Diagnostics {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: oncallEmptyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if !resp.Diagnostics.HasError() {
		resp.State.Get(context.Background(), out)
	}
	return resp.Diagnostics
}

// oncallRead returns false when Read removed the resource.
func oncallRead(t *testing.T, r resource.Resource, state any, out any) (bool, diag.Diagnostics) {
	t.Helper()
	s := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: tfsdk.State{Schema: s.Schema, Raw: s.Raw.Copy()}}
	r.Read(context.Background(), resource.ReadRequest{State: s}, resp)
	if resp.Diagnostics.HasError() || resp.State.Raw.IsNull() {
		return false, resp.Diagnostics
	}
	resp.State.Get(context.Background(), out)
	return true, resp.Diagnostics
}

func oncallUpdate(t *testing.T, r resource.Resource, plan, state any, out any) diag.Diagnostics {
	t.Helper()
	req, resp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, resp)
	if !resp.Diagnostics.HasError() {
		resp.State.Get(context.Background(), out)
	}
	return resp.Diagnostics
}

func oncallDelete(t *testing.T, r resource.Resource, state any) diag.Diagnostics {
	t.Helper()
	s := tfValue(t, r, state)
	resp := &resource.DeleteResponse{State: s}
	r.Delete(context.Background(), resource.DeleteRequest{State: s}, resp)
	return resp.Diagnostics
}

func oncallImport(t *testing.T, r resource.Resource, id string, out any) diag.Diagnostics {
	t.Helper()
	resp := &resource.ImportStateResponse{State: oncallEmptyState(t, r)}
	r.(resource.ResourceWithImportState).ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
	if !resp.Diagnostics.HasError() {
		resp.State.Get(context.Background(), out)
	}
	return resp.Diagnostics
}

func oncallValidate(t *testing.T, r resource.ResourceWithValidateConfig, config any) diag.Diagnostics {
	t.Helper()
	c := tfValue(t, r, config)
	resp := &resource.ValidateConfigResponse{}
	r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(c)}, resp)
	return resp.Diagnostics
}

func oncallMustNoErr(t *testing.T, what string, d diag.Diagnostics) {
	t.Helper()
	if d.HasError() {
		t.Fatalf("%s: %v", what, d)
	}
}

func oncallMakeTeam(t *testing.T, client *Client, name string) OncallTeamResourceModel {
	t.Helper()
	var got OncallTeamResourceModel
	oncallMustNoErr(t, "create team", oncallCreate(t, &OncallTeamResource{client: client}, OncallTeamResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(), Name: types.StringValue(name),
		Timezone: types.StringValue("UTC"), Description: types.StringNull(),
	}, &got))
	return got
}

// ---------------------------------------------------------------------------
// Teams
// ---------------------------------------------------------------------------

func TestOncallTeamLifecycle(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	r := &OncallTeamResource{client: client}
	plan := OncallTeamResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(), Name: types.StringValue("tf_team"),
		Timezone: types.StringValue("Asia/Kolkata"), Description: types.StringValue("first"),
	}
	var got OncallTeamResourceModel
	oncallMustNoErr(t, "create", oncallCreate(t, r, plan, &got))
	if got.ID.ValueString() != "team1" || got.OrgID.ValueString() != "default" || got.Description.ValueString() != "first" {
		t.Fatalf("create: got %+v", got)
	}

	// Removing description must send an explicit null, which the patch API
	// reads as "clear"; an absent field would leave it.
	next := got
	next.Description = types.StringNull()
	next.Name = types.StringValue("tf_team2")
	var updated OncallTeamResourceModel
	oncallMustNoErr(t, "update", oncallUpdate(t, r, next, got, &updated))
	var sent map[string]any
	_ = json.Unmarshal(fake.bodies["PUT /api/default/oncall/teams/team1"], &sent)
	if d, ok := sent["description"]; !ok || d != nil {
		t.Errorf("update body must carry description: null, got %v", sent)
	}
	if sent["name"] != "tf_team2" || sent["timezone"] != "Asia/Kolkata" {
		t.Errorf("update body: %v", sent)
	}
	if !updated.Description.IsNull() || updated.Name.ValueString() != "tf_team2" {
		t.Errorf("update state: %+v", updated)
	}

	var read OncallTeamResourceModel
	if ok, d := oncallRead(t, r, updated, &read); !ok || !read.Description.IsNull() {
		t.Fatalf("read: %v %v %+v", ok, d, read)
	}

	for _, id := range []string{"default/team1", "team1"} {
		var imp OncallTeamResourceModel
		oncallMustNoErr(t, "import "+id, oncallImport(t, r, id, &imp))
		if imp.ID.ValueString() != "team1" || imp.Name.ValueString() != "tf_team2" || imp.Timezone.ValueString() != "Asia/Kolkata" {
			t.Errorf("import %s: %+v", id, imp)
		}
	}
	if d := oncallImport(t, r, "a/b/c", &read); !d.HasError() {
		t.Error("import with two slashes must fail")
	}

	oncallMustNoErr(t, "delete", oncallDelete(t, r, updated))
	if ok, d := oncallRead(t, r, updated, &read); ok || d.HasError() {
		t.Errorf("read after delete must remove from state: %v %v", ok, d)
	}
	oncallMustNoErr(t, "delete again", oncallDelete(t, r, updated))
}

func TestOncallTeamDeleteRefusedNamesTheFix(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	team := oncallMakeTeam(t, client, "tf_default")
	id := team.ID.ValueString()
	fake.routing = &id
	d := oncallDelete(t, &OncallTeamResource{client: client}, team)
	if !d.HasError() || !strings.Contains(d.Errors()[0].Detail(), "openobserve_oncall_routing_config") ||
		!strings.Contains(d.Errors()[0].Detail(), "default on-call team") {
		t.Errorf("want the server's reason and the fix, got %v", d)
	}
}

func TestOncallUnavailableServer(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	fake.disabled = true
	var got OncallTeamResourceModel
	d := oncallCreate(t, &OncallTeamResource{client: client}, OncallTeamResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(), Name: types.StringValue("x"),
		Timezone: types.StringValue("UTC"), Description: types.StringNull(),
	}, &got)
	if !d.HasError() || !strings.Contains(d.Errors()[0].Summary(), "Enterprise") {
		t.Errorf("want an Enterprise diagnostic, got %v", d)
	}
	// A bare 404 on read is a missing feature, not a missing team.
	if _, err := client.GetOncallTeam(context.Background(), "default", "t"); err == nil {
		t.Error("a bare 404 must be an error, not a missing team")
	}
	// The server's plain-text 404 for a path it does not serve is also its
	// answer for an unknown organization, so the diagnostic names both.
	err := oncallCoreUnavailableOr(&apiError{StatusCode: 404, Body: "Organization not found"})
	if _, detail := oncallCoreErrorDiag("reading", "on-call team", err); !strings.Contains(detail, "org_id") {
		t.Errorf("want a hint about org_id, got %q", detail)
	}
	// A JSON 404 from an on-call handler is a missing object.
	missing := &apiError{StatusCode: 404, Body: `{"code":404,"message":"on-call team ` + "`t`" + ` not found"}`}
	if !oncallCoreMissing(missing) || errors.Is(oncallCoreUnavailableOr(missing), errOncallCoreUnavailable) {
		t.Error("a JSON 404 must read as a missing object")
	}
}

func TestOncallTeamDataSources(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	oncallMakeTeam(t, client, "tf_a")
	b := oncallMakeTeam(t, client, "tf_b")
	fake.channels[b.ID.ValueString()] = []string{"d1"}

	ds := &OncallTeamDataSource{client: client}
	sch := &datasource.SchemaResponse{}
	ds.Schema(context.Background(), datasource.SchemaRequest{}, sch)
	cfgModel := OncallTeamDataSourceModel{
		ID: types.StringNull(), OrgID: types.StringNull(), Name: types.StringValue("tf_b"),
		Timezone: types.StringNull(), Description: types.StringNull(), ChannelDestinations: types.ListNull(types.StringType),
	}
	cfg := tfsdk.Config{Schema: sch.Schema, Raw: tftypes.NewValue(sch.Schema.Type().TerraformType(context.Background()), nil)}
	st := tfsdk.State(cfg)
	st.Set(context.Background(), &cfgModel)
	resp := &datasource.ReadResponse{State: tfsdk.State{Schema: sch.Schema, Raw: st.Raw.Copy()}}
	ds.Read(context.Background(), datasource.ReadRequest{Config: tfsdk.Config(st)}, resp)
	oncallMustNoErr(t, "read by name", resp.Diagnostics)
	var got OncallTeamDataSourceModel
	resp.State.Get(context.Background(), &got)
	if got.ID.ValueString() != b.ID.ValueString() || len(got.ChannelDestinations.Elements()) != 1 {
		t.Errorf("by name: %+v", got)
	}

	list := &OncallTeamsDataSource{client: client}
	lsch := &datasource.SchemaResponse{}
	list.Schema(context.Background(), datasource.SchemaRequest{}, lsch)
	lst := tfsdk.State{Schema: lsch.Schema, Raw: tftypes.NewValue(lsch.Schema.Type().TerraformType(context.Background()), nil)}
	lst.Set(context.Background(), &OncallTeamsDataSourceModel{
		ID: types.StringNull(), OrgID: types.StringNull(),
		Teams: types.ListNull(types.ObjectType{AttrTypes: oncallTeamAttrTypes}),
	})
	lresp := &datasource.ReadResponse{State: tfsdk.State{Schema: lsch.Schema, Raw: lst.Raw.Copy()}}
	list.Read(context.Background(), datasource.ReadRequest{Config: tfsdk.Config(lst)}, lresp)
	oncallMustNoErr(t, "list", lresp.Diagnostics)
	var all OncallTeamsDataSourceModel
	lresp.State.Get(context.Background(), &all)
	if n := len(all.Teams.Elements()); n != 2 {
		t.Fatalf("list: %d teams", n)
	}
	first := all.Teams.Elements()[0].(types.Object).Attributes()
	if !first["channel_destinations"].IsNull() {
		t.Errorf("a team on its policy's channel must list null destinations, got %v", first["channel_destinations"])
	}
}

// ---------------------------------------------------------------------------
// Members
// ---------------------------------------------------------------------------

func TestOncallTeamMemberKeepsSpellingAndDeletes(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	team := oncallMakeTeam(t, client, "tf_team")
	teamID := team.ID.ValueString()
	r := &OncallTeamMemberResource{client: client}
	plan := OncallTeamMemberResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(),
		TeamID: team.ID, UserEmail: types.StringValue("Jane@Example.com"),
	}
	var got OncallTeamMemberResourceModel
	oncallMustNoErr(t, "create", oncallCreate(t, r, plan, &got))
	if got.UserEmail.ValueString() != "Jane@Example.com" || got.ID.ValueString() != teamID+"/jane@example.com" {
		t.Errorf("create: %+v", got)
	}
	// A change of case alone is an in-place update whose planned ID (kept
	// from state) must come back unchanged.
	recased := got
	recased.UserEmail = types.StringValue("JANE@example.com")
	var upd OncallTeamMemberResourceModel
	oncallMustNoErr(t, "update", oncallUpdate(t, r, recased, got, &upd))
	if upd.ID != got.ID || upd.UserEmail.ValueString() != "JANE@example.com" {
		t.Errorf("update: %+v", upd)
	}
	if fake.members[teamID][0] != "jane@example.com" {
		t.Errorf("fake did not lowercase: %v", fake.members[teamID])
	}
	var read OncallTeamMemberResourceModel
	if ok, d := oncallRead(t, r, got, &read); !ok || read.UserEmail.ValueString() != "Jane@Example.com" {
		t.Errorf("read: %v %v %+v", ok, d, read)
	}

	for _, id := range []string{"default/" + teamID + "/jane@example.com", teamID + "/jane@example.com"} {
		var imp OncallTeamMemberResourceModel
		oncallMustNoErr(t, "import "+id, oncallImport(t, r, id, &imp))
		if imp.TeamID.ValueString() != teamID || imp.UserEmail.ValueString() != "jane@example.com" {
			t.Errorf("import %s: %+v", id, imp)
		}
	}
	if d := oncallImport(t, r, teamID+"/nobody@example.com", &read); !d.HasError() {
		t.Error("importing a non-member must fail")
	}

	oncallMustNoErr(t, "delete", oncallDelete(t, r, got))
	if len(fake.members[teamID]) != 0 {
		t.Errorf("member not removed: %v", fake.members[teamID])
	}
	if ok, d := oncallRead(t, r, got, &read); ok || d.HasError() {
		t.Errorf("read after delete must remove from state: %v %v", ok, d)
	}
	// Already gone, and the team gone too: both are a successful delete.
	oncallMustNoErr(t, "delete again", oncallDelete(t, r, got))
	delete(fake.teams, teamID)
	oncallMustNoErr(t, "delete with team gone", oncallDelete(t, r, got))
	if ok, d := oncallRead(t, r, got, &read); ok || d.HasError() {
		t.Errorf("read with team gone must remove from state: %v %v", ok, d)
	}
}

func TestOncallMemberEmailReplace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state, plan types.String
		want        bool
	}{
		{types.StringValue("a@x.com"), types.StringValue("A@X.com"), false},
		{types.StringValue("a@x.com"), types.StringValue("b@x.com"), true},
		{types.StringValue("a@x.com"), types.StringUnknown(), true},
	}
	for _, c := range cases {
		req := planmodifier.StringRequest{
			StateValue: c.state, PlanValue: c.plan,
			State: tfsdk.State{Raw: tftypes.NewValue(tftypes.String, "x")},
			Plan:  tfsdk.Plan{Raw: tftypes.NewValue(tftypes.String, "x")},
		}
		resp := &planmodifier.StringResponse{PlanValue: c.plan}
		oncallMemberEmailReplace{}.PlanModifyString(context.Background(), req, resp)
		if resp.RequiresReplace != c.want {
			t.Errorf("%v -> %v: replace=%v, want %v", c.state, c.plan, resp.RequiresReplace, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// Routing config
// ---------------------------------------------------------------------------

func TestOncallRoutingConfig(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	team := oncallMakeTeam(t, client, "tf_default")
	r := &OncallRoutingConfigResource{client: client}
	plan := OncallRoutingConfigResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(),
		DefaultTeamID: team.ID, DefaultTeamName: types.StringUnknown(),
	}
	var got OncallRoutingConfigResourceModel
	oncallMustNoErr(t, "create", oncallCreate(t, r, plan, &got))
	if got.ID.ValueString() != "default" || got.DefaultTeamName.ValueString() != "tf_default" {
		t.Errorf("create: %+v", got)
	}
	var imp OncallRoutingConfigResourceModel
	oncallMustNoErr(t, "import", oncallImport(t, r, "default", &imp))
	if imp.DefaultTeamID != team.ID {
		t.Errorf("import: %+v", imp)
	}

	oncallMustNoErr(t, "delete", oncallDelete(t, r, got))
	if string(fake.bodies["PUT /api/default/oncall/routing/config"]) != "{}\n" &&
		string(fake.bodies["PUT /api/default/oncall/routing/config"]) != "{}" {
		t.Errorf("delete must PUT {}, sent %q", fake.bodies["PUT /api/default/oncall/routing/config"])
	}
	var read OncallRoutingConfigResourceModel
	if ok, d := oncallRead(t, r, got, &read); ok || d.HasError() {
		t.Errorf("a cleared setting must be removed from state: %v %v", ok, d)
	}
	if d := oncallImport(t, r, "default", &imp); !d.HasError() {
		t.Error("importing an unset config must fail")
	}
}

// ---------------------------------------------------------------------------
// Ownership rules
// ---------------------------------------------------------------------------

func oncallDims(kv ...string) types.Map {
	m := map[string]attr.Value{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = types.StringValue(kv[i+1])
	}
	return types.MapValueMust(types.StringType, m)
}

func TestOncallOwnershipRuleLifecycle(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	a := oncallMakeTeam(t, client, "tf_a")
	b := oncallMakeTeam(t, client, "tf_b")
	r := &OncallOwnershipRuleResource{client: client}
	plan := OncallOwnershipRuleResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(), TeamID: a.ID, Dimensions: oncallDims("service", "checkout"),
	}
	var got OncallOwnershipRuleResourceModel
	oncallMustNoErr(t, "create", oncallCreate(t, r, plan, &got))
	ruleID := got.ID.ValueString()

	// A change of team plans the ID as unknown (oncallRuleIDModifier); the
	// PUT keeps the rule, so the ID resolves to the same one.
	next := got
	next.TeamID = b.ID
	next.ID = types.StringUnknown()
	next.Dimensions = oncallDims("service", "db-*", "k8s-cluster", "prod")
	var updated OncallOwnershipRuleResourceModel
	oncallMustNoErr(t, "update", oncallUpdate(t, r, next, got, &updated))
	if updated.ID.ValueString() != ruleID {
		t.Errorf("update must keep the rule ID, got %v", updated.ID)
	}
	var sent map[string]any
	_ = json.Unmarshal(fake.bodies["PUT /api/default/oncall/ownership/"+ruleID], &sent)
	if sent["team_id"] != b.ID.ValueString() || len(sent["dimensions"].(map[string]any)) != 2 {
		t.Errorf("update must send the whole rule, sent %v", sent)
	}

	var imp OncallOwnershipRuleResourceModel
	oncallMustNoErr(t, "import", oncallImport(t, r, "default/"+ruleID, &imp))
	if !imp.Dimensions.Equal(next.Dimensions) || imp.TeamID != b.ID {
		t.Errorf("import: %+v", imp)
	}

	// The owning team is replaced: deleting it takes the rule with it, and the
	// update that repoints the rule at the new team creates it again.
	oncallMustNoErr(t, "delete team b", oncallDelete(t, &OncallTeamResource{client: client}, b))
	if fake.rules[ruleID] != nil {
		t.Fatal("fake did not cascade the team delete")
	}
	again := updated
	again.TeamID = a.ID
	again.ID = types.StringUnknown()
	var recreated OncallOwnershipRuleResourceModel
	oncallMustNoErr(t, "update after the rule vanished", oncallUpdate(t, r, again, updated, &recreated))
	if recreated.ID.ValueString() == ruleID || recreated.ID.IsUnknown() || fake.rules[recreated.ID.ValueString()] == nil {
		t.Errorf("want a new rule, got %+v", recreated)
	}
	updated = recreated

	// Repointing at a team that does not exist fails with the server's reason.
	gone := updated
	gone.TeamID = types.StringValue("no_such_team")
	gone.ID = types.StringUnknown()
	if d := oncallUpdate(t, r, gone, updated, &recreated); !d.HasError() || !strings.Contains(d.Errors()[0].Detail(), "not found") {
		t.Errorf("want a team-not-found error, got %v", d)
	}

	oncallMustNoErr(t, "delete", oncallDelete(t, r, updated))
	var read OncallOwnershipRuleResourceModel
	if ok, d := oncallRead(t, r, updated, &read); ok || d.HasError() {
		t.Errorf("read after delete must remove from state: %v %v", ok, d)
	}
	oncallMustNoErr(t, "delete again", oncallDelete(t, r, updated))
}

func TestOncallOwnershipKeepsCaseOnlyDifference(t *testing.T) {
	t.Parallel()
	m := OncallOwnershipRuleResourceModel{Dimensions: oncallDims("service", "ΣΑΣ")}
	var d diag.Diagnostics
	applyOncallOwnershipRule(context.Background(), &OncallOwnershipRuleAPI{
		ID: "r", TeamID: "t", Dimensions: map[string]string{"service": "σας"},
	}, &m, &d)
	if !m.Dimensions.Equal(oncallDims("service", "ΣΑΣ")) {
		t.Errorf("a value the server lowercased its own way must keep the prior spelling, got %v", m.Dimensions)
	}
	applyOncallOwnershipRule(context.Background(), &OncallOwnershipRuleAPI{
		ID: "r", TeamID: "t", Dimensions: map[string]string{"service": "other"},
	}, &m, &d)
	if !m.Dimensions.Equal(oncallDims("service", "other")) {
		t.Errorf("a real change must come through, got %v", m.Dimensions)
	}
}

func TestOncallOwnershipValidateConfig(t *testing.T) {
	t.Parallel()
	r := &OncallOwnershipRuleResource{}
	cases := map[string]struct {
		dims    types.Map
		wantErr string
	}{
		"ok":                {oncallDims("service", "checkout"), ""},
		"prefix":            {oncallDims("host", "db-*"), ""},
		"uppercase":         {oncallDims("service", "Checkout"), "must be lowercase"},
		"padded value":      {oncallDims("service", " checkout"), "whitespace"},
		"padded name":       {oncallDims(" service", "checkout"), "Invalid dimension name"},
		"blank value":       {oncallDims("service", " "), "blank"},
		"bare star":         {oncallDims("service", "*"), "bare `*`"},
		"star in middle":    {oncallDims("host", "db-*-1"), "last character"},
		"unknown is fine":   {types.MapValueMust(types.StringType, map[string]attr.Value{"service": types.StringUnknown()}), ""},
		"whole map unknown": {types.MapUnknown(types.StringType), ""},
	}
	for name, c := range cases {
		cfg := OncallOwnershipRuleResourceModel{
			ID: types.StringNull(), OrgID: types.StringNull(), TeamID: types.StringValue("t"), Dimensions: c.dims,
		}
		d := oncallValidate(t, r, cfg)
		switch {
		case c.wantErr == "" && d.HasError():
			t.Errorf("%s: unexpected %v", name, d)
		case c.wantErr != "" && (!d.HasError() || !strings.Contains(d.Errors()[0].Summary()+d.Errors()[0].Detail(), c.wantErr)):
			t.Errorf("%s: want %q, got %v", name, c.wantErr, d)
		}
	}
}

// ---------------------------------------------------------------------------
// Team channel
// ---------------------------------------------------------------------------

func TestOncallTeamChannelLifecycle(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallCore(t)
	team := oncallMakeTeam(t, client, "tf_team")
	teamID := team.ID.ValueString()
	r := &OncallTeamChannelResource{client: client}
	plan := OncallTeamChannelResourceModel{
		ID: types.StringUnknown(), OrgID: types.StringUnknown(), TeamID: team.ID,
		Destinations: stringSetOf("hook_b", "hook_a"), SlackSameRoomDestination: types.StringValue("hook_a"),
	}
	var got OncallTeamChannelResourceModel
	oncallMustNoErr(t, "create", oncallCreate(t, r, plan, &got))
	if !got.Destinations.Equal(plan.Destinations) || got.SlackSameRoomDestination.ValueString() != "hook_a" {
		t.Errorf("create: %+v", got)
	}

	// No channel at all, and no same-room destination: [] and "" are sent,
	// not left out, since left out means "fall back" and "keep".
	next := got
	next.Destinations = stringSetOf()
	next.SlackSameRoomDestination = types.StringNull()
	var updated OncallTeamChannelResourceModel
	oncallMustNoErr(t, "update", oncallUpdate(t, r, next, got, &updated))
	path := "PUT /api/default/oncall/teams/" + teamID + "/channel"
	if s := string(fake.bodies[path]); !strings.Contains(s, `"destinations":[]`) || !strings.Contains(s, `"slack_same_room_destination":""`) {
		t.Errorf("update body: %s", s)
	}
	if len(updated.Destinations.Elements()) != 0 || updated.Destinations.IsNull() || !updated.SlackSameRoomDestination.IsNull() {
		t.Errorf("update: %+v", updated)
	}

	var imp OncallTeamChannelResourceModel
	oncallMustNoErr(t, "import", oncallImport(t, r, teamID, &imp))
	if !imp.Destinations.Equal(updated.Destinations) {
		t.Errorf("import: %+v", imp)
	}

	oncallMustNoErr(t, "delete", oncallDelete(t, r, updated))
	if s := string(fake.bodies[path]); strings.Contains(s, "destinations") || !strings.Contains(s, `"slack_same_room_destination":""`) {
		t.Errorf("delete must leave destinations out and untick the same-room one, sent %s", s)
	}
	var read OncallTeamChannelResourceModel
	if ok, d := oncallRead(t, r, updated, &read); ok || d.HasError() {
		t.Errorf("a team back on its policy must be removed from state: %v %v", ok, d)
	}
	if d := oncallImport(t, r, teamID, &imp); !d.HasError() || !strings.Contains(d.Errors()[0].Summary(), "no channel") {
		t.Errorf("importing a team on its policy must fail, got %v", d)
	}
	delete(fake.teams, teamID)
	oncallMustNoErr(t, "delete with team gone", oncallDelete(t, r, updated))
}

func TestOncallTeamChannelValidateConfig(t *testing.T) {
	t.Parallel()
	r := &OncallTeamChannelResource{}
	base := OncallTeamChannelResourceModel{
		ID: types.StringNull(), OrgID: types.StringNull(), TeamID: types.StringValue("t"),
		Destinations: stringSetOf("a", "b"), SlackSameRoomDestination: types.StringValue("c"),
	}
	if d := oncallValidate(t, r, base); !d.HasError() || !strings.Contains(d.Errors()[0].Detail(), "destinations") {
		t.Errorf("a same-room destination outside the list must fail, got %v", d)
	}
	base.SlackSameRoomDestination = types.StringValue("b")
	if d := oncallValidate(t, r, base); d.HasError() {
		t.Errorf("unexpected %v", d)
	}
	base.Destinations = types.SetUnknown(types.StringType)
	base.SlackSameRoomDestination = types.StringValue("c")
	if d := oncallValidate(t, r, base); d.HasError() {
		t.Errorf("unknown destinations must not fail, got %v", d)
	}
}
