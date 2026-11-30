package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

const testOncallTeam = "team1"

// fakeOncallPolicies stands in for /api/{org}/oncall/teams/{team}/policy with
// the behaviour the provider depends on: a PUT stores rungs, channels and
// destinations exactly as sent (order and repeats kept), keeps destinations
// and l0 when absent, and a missing team answers 404 "on-call team `x` not
// found".
type fakeOncallPolicies struct {
	t        *testing.T
	mu       sync.Mutex
	policies map[string]map[string]any
	puts     []map[string]any
	// edition answers every route with a bare 404 when "off", as a server
	// without the on-call routes (open source, older, or on-call disabled);
	// with 403 "Not Supported" when "oss", the handlers' non-enterprise
	// answer; with 404 "Organization not found" when "noorg"; and with a
	// permission 403 when "forbidden".
	edition string
}

func newFakeOncallPolicies(t *testing.T) (*fakeOncallPolicies, *Client) {
	t.Helper()
	f := &fakeOncallPolicies{t: t, policies: map[string]map[string]any{
		testOncallTeam: {
			"id": "pol1", "org_id": "default", "team_id": testOncallTeam,
			"rungs":        []any{},
			"destinations": []any{},
			"l0":           oncallPolicyL0JSON(oncallPolicyL0Defaults()),
		},
	}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func oncallPolicyL0JSON(l OncallPolicyL0API) map[string]any {
	raw, _ := json.Marshal(l)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func (f *fakeOncallPolicies) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.edition {
	case "oss":
		http.Error(w, `{"code":403,"message":"Not Supported"}`, http.StatusForbidden)
		return
	case "off":
		http.Error(w, "", http.StatusNotFound)
		return
	case "noorg":
		http.Error(w, "Organization not found", http.StatusNotFound)
		return
	case "forbidden":
		http.Error(w, `{"code":403,"message":"Forbidden"}`, http.StatusForbidden)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/default/oncall/teams/")
	team, suffix, _ := strings.Cut(rest, "/")
	if !ok || suffix != "policy" {
		http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		return
	}
	stored, found := f.policies[team]
	if !found {
		http.Error(w, `{"code":404,"message":"on-call team `+"`"+team+"`"+` not found"}`, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		out := map[string]any{"ladder_is_generated": false}
		for k, v := range stored {
			out[k] = v
		}
		_ = json.NewEncoder(w).Encode(out)
	case http.MethodPut:
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("PUT body is not JSON: %v", err)
		}
		f.puts = append(f.puts, body)
		stored["rungs"] = body["rungs"]
		if d, ok := body["destinations"]; ok {
			stored["destinations"] = d
		}
		if l, ok := body["l0"]; ok {
			stored["l0"] = l
		}
		_ = json.NewEncoder(w).Encode(stored)
	default:
		http.Error(w, "unexpected", http.StatusMethodNotAllowed)
	}
}

// ---------------------------------------------------------------------------
// Model helpers
// ---------------------------------------------------------------------------

func oncallStrings(v ...string) types.Set {
	if len(v) == 0 {
		return types.SetNull(types.StringType)
	}
	return stringSetOf(v...)
}

type oncallStepSpec struct {
	after       int64
	rotations   []string
	everyone    []string
	users       []string
	wholeTeam   bool
	wholeTeamTF types.Bool // only to make whole_team unknown
}

func oncallStep(s oncallStepSpec) attr.Value {
	whole := types.BoolValue(s.wholeTeam)
	if s.wholeTeamTF.IsUnknown() {
		whole = s.wholeTeamTF
	}
	return types.ObjectValueMust(oncallPolicyStepAttrTypes, map[string]attr.Value{
		"after_seconds":            types.Int64Value(s.after),
		"rotation_ids":             oncallStrings(s.rotations...),
		"everyone_in_rotation_ids": oncallStrings(s.everyone...),
		"user_emails":              oncallStrings(s.users...),
		"whole_team":               whole,
	})
}

func oncallRung(priority int64, channels []string, steps ...attr.Value) attr.Value {
	return types.ObjectValueMust(oncallPolicyRungAttrTypes, map[string]attr.Value{
		"priority": types.Int64Value(priority),
		"channels": oncallStrings(channels...),
		"step":     types.ListValueMust(oncallPolicyStepObjType, steps),
	})
}

// oncallPolicyPlan is a plan as Terraform builds it: defaults applied.
func oncallPolicyPlan(rungs ...attr.Value) OncallEscalationPolicyModel {
	return OncallEscalationPolicyModel{
		ID:           types.StringUnknown(),
		OrgID:        types.StringUnknown(),
		TeamID:       types.StringValue(testOncallTeam),
		Destinations: types.SetValueMust(types.StringType, []attr.Value{}),
		L0:           oncallPolicyL0Value(oncallPolicyL0Defaults()),
		Rungs:        types.ListValueMust(oncallPolicyRungObjType, rungs),
	}
}

func oncallPolicyState(t *testing.T, s tfsdk.State) OncallEscalationPolicyModel {
	t.Helper()
	var m OncallEscalationPolicyModel
	if d := s.Get(context.Background(), &m); d.HasError() {
		t.Fatalf("decode state: %v", d)
	}
	return m
}

func emptyOncallPolicyState(t *testing.T, r *OncallEscalationPolicyResource) tfsdk.State {
	t.Helper()
	schemaResp := &resource.SchemaResponse{}
	r.Schema(context.Background(), resource.SchemaRequest{}, schemaResp)
	return tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(schemaResp.Schema.Type().TerraformType(context.Background()), nil)}
}

func createOncallPolicy(t *testing.T, r *OncallEscalationPolicyResource, plan OncallEscalationPolicyModel) (OncallEscalationPolicyModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: emptyOncallPolicyState(t, r)}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	if resp.Diagnostics.HasError() {
		return OncallEscalationPolicyModel{}, resp.Diagnostics
	}
	return oncallPolicyState(t, resp.State), resp.Diagnostics
}

func readOncallPolicy(t *testing.T, r *OncallEscalationPolicyResource, state OncallEscalationPolicyModel) (*resource.ReadResponse, OncallEscalationPolicyModel) {
	t.Helper()
	st := tfValue(t, r, state)
	resp := &resource.ReadResponse{State: st}
	r.Read(context.Background(), resource.ReadRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || resp.State.Raw.IsNull() {
		return resp, OncallEscalationPolicyModel{}
	}
	return resp, oncallPolicyState(t, resp.State)
}

// fullOncallPlan is a policy using every kind of target.
func fullOncallPlan() OncallEscalationPolicyModel {
	plan := oncallPolicyPlan(
		oncallRung(1, []string{"webhook", "voice", "email"},
			oncallStep(oncallStepSpec{after: 0, rotations: []string{"rotA"}, everyone: []string{"rotB"}}),
			oncallStep(oncallStepSpec{after: 300, users: []string{"Ana@Example.com"}}),
			oncallStep(oncallStepSpec{after: 900, wholeTeam: true}),
		),
		oncallRung(4, nil),
	)
	plan.Destinations = stringSetOf("hook")
	return plan
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// Create sends the whole policy, every field present, and the result reads
// back as planned.
func TestOncallPolicyCreateSendsWholePolicy(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	plan := fullOncallPlan()

	got, diags := createOncallPolicy(t, r, plan)
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	if got.ID.ValueString() != "default/team1" || got.OrgID.ValueString() != "default" {
		t.Errorf("id/org: got %v %v", got.ID, got.OrgID)
	}
	if !got.Rungs.Equal(plan.Rungs) || !got.Destinations.Equal(plan.Destinations) || !got.L0.Equal(plan.L0) {
		t.Errorf("state differs from plan:\n got %v\nwant %v", got.Rungs, plan.Rungs)
	}

	if len(fake.puts) != 1 {
		t.Fatalf("PUTs: got %d, want 1", len(fake.puts))
	}
	raw, _ := json.Marshal(fake.puts[0])
	var sent oncallPolicyWriteAPI
	_ = json.Unmarshal(raw, &sent)
	want := oncallPolicyWriteAPI{
		Rungs: []OncallPolicyRungAPI{
			{Priority: 1, Channels: []string{"email", "voice", "webhook"}, Steps: []OncallPolicyStepAPI{
				{AfterMicros: 0, Targets: []OncallPolicyTargetAPI{
					{Kind: "rotation", RotationID: "rotA"}, {Kind: "rotation", RotationID: "rotB", Mode: "all"},
				}},
				{AfterMicros: 300_000_000, Targets: []OncallPolicyTargetAPI{{Kind: "user", Email: "Ana@Example.com"}}},
				{AfterMicros: 900_000_000, Targets: []OncallPolicyTargetAPI{{Kind: "whole_team"}}},
			}},
			{Priority: 4, Channels: []string{}, Steps: []OncallPolicyStepAPI{}},
		},
		Destinations: []string{"hook"},
		L0:           oncallPolicyL0Defaults(),
	}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("PUT body:\n got %+v\nwant %+v", sent, want)
	}
	// Absent means "unchanged" on the server, so both must always be sent.
	if _, ok := fake.puts[0]["destinations"]; !ok {
		t.Error("destinations missing from the PUT body")
	}
	if _, ok := fake.puts[0]["l0"]; !ok {
		t.Error("l0 missing from the PUT body")
	}
}

// The server keeps the order and repeats it was sent; a policy saved in the
// UI in another order, with repeated channels and destinations, is no diff.
func TestOncallPolicyReadIgnoresServerOrder(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	state, diags := createOncallPolicy(t, r, fullOncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	var shuffled []any
	_ = json.Unmarshal([]byte(`[
		{"priority":4,"steps":[],"channels":[]},
		{"priority":1,"channels":["webhook","email","voice","email"],"steps":[
			{"after_micros":900000000,"targets":[{"kind":"whole_team"}]},
			{"after_micros":0,"targets":[{"kind":"rotation","rotation_id":"rotB","mode":"all"},{"kind":"rotation","rotation_id":"rotA"},{"kind":"rotation","rotation_id":"rotA"}]},
			{"after_micros":300000000,"targets":[{"kind":"user","email":"Ana@Example.com"}]}
		]}]`), &shuffled)
	fake.policies[testOncallTeam]["rungs"] = shuffled
	fake.policies[testOncallTeam]["destinations"] = []any{"hook", "hook"}

	resp, got := readOncallPolicy(t, r, state)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %v", resp.Diagnostics)
	}
	if !got.Rungs.Equal(state.Rungs) || !got.Destinations.Equal(state.Destinations) {
		t.Errorf("read shows a diff:\n got %v\nwant %v", got.Rungs, state.Rungs)
	}
}

// A changed delay, channel or L0 setting made outside Terraform shows up.
func TestOncallPolicyReadDetectsDrift(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	state, diags := createOncallPolicy(t, r, fullOncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	l0 := oncallPolicyL0Defaults()
	l0.Mode.P1 = "off"
	fake.policies[testOncallTeam]["l0"] = oncallPolicyL0JSON(l0)
	fake.policies[testOncallTeam]["rungs"] = []any{map[string]any{
		"priority": 1, "channels": []any{"email"},
		"steps": []any{map[string]any{"after_micros": 60_000_000, "targets": []any{map[string]any{"kind": "whole_team"}}}},
	}}
	resp, got := readOncallPolicy(t, r, state)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %v", resp.Diagnostics)
	}
	want := types.ListValueMust(oncallPolicyRungObjType, []attr.Value{
		oncallRung(1, []string{"email"}, oncallStep(oncallStepSpec{after: 60, wholeTeam: true})),
	})
	if !got.Rungs.Equal(want) {
		t.Errorf("rungs: got %v, want %v", got.Rungs, want)
	}
	if !got.L0.Equal(oncallPolicyL0Value(l0)) {
		t.Errorf("l0: got %v", got.L0)
	}
}

// A team deleted outside Terraform takes its policy with it.
func TestOncallPolicyReadRemovesWhenTeamGone(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	state, diags := createOncallPolicy(t, r, fullOncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	delete(fake.policies, testOncallTeam)
	resp, _ := readOncallPolicy(t, r, state)
	if resp.Diagnostics.HasError() {
		t.Fatalf("read: %v", resp.Diagnostics)
	}
	if !resp.State.Raw.IsNull() {
		t.Error("the policy of a deleted team should be removed from state")
	}
}

// Create on a team that does not exist says to create the team first.
func TestOncallPolicyCreateMissingTeam(t *testing.T) {
	t.Parallel()
	_, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	plan := fullOncallPlan()
	plan.TeamID = types.StringValue("nope")
	_, diags := createOncallPolicy(t, r, plan)
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Detail(), "openobserve_oncall_team") {
		t.Errorf("want a missing-team error naming openobserve_oncall_team, got %v", diags)
	}
}

// Delete writes the server's whole-team ladder back, with no destinations
// and the default L0 block; a team that is already gone is no error.
func TestOncallPolicyDeleteResets(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	state, diags := createOncallPolicy(t, r, fullOncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	st := tfValue(t, r, state)
	resp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("delete: %v", resp.Diagnostics)
	}
	raw, _ := json.Marshal(fake.puts[len(fake.puts)-1])
	// EscalationPolicy::whole_team_fallback, as the server returns it for a new team without rotations.
	const fallback = `{"rungs":[` +
		`{"priority":1,"steps":[{"after_micros":0,"targets":[{"kind":"whole_team"}]},{"after_micros":300000000,"targets":[{"kind":"whole_team"}]},{"after_micros":900000000,"targets":[{"kind":"whole_team"}]}],"channels":["email"]},` +
		`{"priority":2,"steps":[{"after_micros":0,"targets":[{"kind":"whole_team"}]},{"after_micros":900000000,"targets":[{"kind":"whole_team"}]}],"channels":["email"]},` +
		`{"priority":3,"steps":[{"after_micros":0,"targets":[{"kind":"whole_team"}]},{"after_micros":1800000000,"targets":[{"kind":"whole_team"}]}],"channels":["email"]},` +
		`{"priority":4,"steps":[],"channels":[]},{"priority":5,"steps":[],"channels":[]}],` +
		`"destinations":[],` +
		`"l0":{"mode":{"P1":"parallel","P2":"gate","P3":"gate","P4":"only"},"triage_budget_seconds":90,"allow_promotion":true,"max_promotion_steps":2,"allow_downgrade":true,"allow_suppress":false}}`
	var got, want any
	_ = json.Unmarshal(raw, &got)
	_ = json.Unmarshal([]byte(fallback), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reset body:\n got %s\nwant %s", raw, fallback)
	}

	delete(fake.policies, testOncallTeam)
	resp = &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Errorf("delete with the team gone: %v", resp.Diagnostics)
	}
}

// Import takes `{org}/{team}` or a bare team ID, and reads the policy back
// in the order the configuration must use.
func TestOncallPolicyImport(t *testing.T) {
	t.Parallel()
	_, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	plan := fullOncallPlan()
	if _, diags := createOncallPolicy(t, r, plan); diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	for _, id := range []string{"default/team1", "team1"} {
		resp := &resource.ImportStateResponse{State: emptyOncallPolicyState(t, r)}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() {
			t.Fatalf("import %s: %v", id, resp.Diagnostics)
		}
		got := oncallPolicyState(t, resp.State)
		if got.ID.ValueString() != "default/team1" || got.TeamID.ValueString() != testOncallTeam ||
			!got.Rungs.Equal(plan.Rungs) || !got.Destinations.Equal(plan.Destinations) || !got.L0.Equal(plan.L0) {
			t.Errorf("import %s: got %+v", id, got)
		}
	}
	for _, id := range []string{"default/nope", "a/b/c", "/team1"} {
		resp := &resource.ImportStateResponse{State: emptyOncallPolicyState(t, r)}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if !resp.Diagnostics.HasError() {
			t.Errorf("import %s: want an error", id)
		}
	}
}

// A server without on-call is named as such, not as a missing team.
func TestOncallPolicyUnsupported(t *testing.T) {
	t.Parallel()
	for _, edition := range []string{"oss", "off"} {
		fake, client := newFakeOncallPolicies(t)
		fake.edition = edition
		r := &OncallEscalationPolicyResource{client: client}
		_, diags := createOncallPolicy(t, r, fullOncallPlan())
		if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "Enterprise v1.2.0") {
			t.Errorf("%s: want the enterprise diagnostic, got %v", edition, diags)
		}
		resp, _ := readOncallPolicy(t, r, OncallEscalationPolicyModel{
			ID: types.StringValue("default/team1"), OrgID: types.StringValue("default"),
			TeamID: types.StringValue(testOncallTeam), Destinations: types.SetNull(types.StringType),
			L0: types.ObjectNull(oncallPolicyL0AttrTypes), Rungs: types.ListNull(oncallPolicyRungObjType),
		})
		if !resp.Diagnostics.HasError() {
			t.Errorf("%s: a read must fail rather than drop the resource", edition)
		}
	}
}

// An l0 object with fields left null (as before defaults apply) is sent with
// the server's defaults for them.
func TestOncallPolicyL0PartialUsesDefaults(t *testing.T) {
	t.Parallel()
	m := oncallPolicyPlan()
	m.L0 = types.ObjectValueMust(oncallPolicyL0AttrTypes, map[string]attr.Value{
		"mode": types.ObjectValueMust(oncallPolicyL0ModeAttrTypes, map[string]attr.Value{
			"p1": types.StringNull(), "p2": types.StringValue("off"), "p3": types.StringNull(), "p4": types.StringNull(),
		}),
		"triage_budget_seconds": types.Int64Value(45),
		"allow_promotion":       types.BoolNull(),
		"max_promotion_steps":   types.Int64Null(),
		"allow_downgrade":       types.BoolNull(),
		"allow_suppress":        types.BoolValue(true),
	})
	var diags diag.Diagnostics
	got := oncallPolicyWriteFromModel(context.Background(), &m, &diags).L0
	if diags.HasError() {
		t.Fatalf("diags: %v", diags)
	}
	want := oncallPolicyL0Defaults()
	want.Mode.P2 = "off"
	want.TriageBudgetSeconds = 45
	want.AllowSuppress = true
	if got != want {
		t.Errorf("l0: got %+v, want %+v", got, want)
	}
}

func TestOncallPolicyValidateConfig(t *testing.T) {
	t.Parallel()
	email := []string{"email"}
	whole := func(after int64) attr.Value { return oncallStep(oncallStepSpec{after: after, wholeTeam: true}) }
	cases := map[string]struct {
		rungs []attr.Value
		want  string
	}{
		"valid": {rungs: []attr.Value{
			oncallRung(1, []string{"email", "sms"}, whole(0), whole(300)),
			oncallRung(4, nil),
		}},
		"duplicate priority": {
			rungs: []attr.Value{oncallRung(2, email, whole(0)), oncallRung(2, email, whole(0))},
			want:  "Duplicate rung priority",
		},
		"rungs out of order": {
			rungs: []attr.Value{oncallRung(3, email, whole(0)), oncallRung(1, email, whole(0))},
			want:  "Rungs out of order",
		},
		"duplicate delay": {
			rungs: []attr.Value{oncallRung(1, email, whole(60), whole(60))},
			want:  "Duplicate step delay",
		},
		"steps out of order": {
			rungs: []attr.Value{oncallRung(1, email, whole(600), whole(60))},
			want:  "Steps out of order",
		},
		"step pages nobody": {
			rungs: []attr.Value{oncallRung(1, email, oncallStep(oncallStepSpec{after: 0}))},
			want:  "Step pages nobody",
		},
		"missing channels": {
			rungs: []attr.Value{oncallRung(1, nil, whole(0))},
			want:  "Missing channels",
		},
		"sms without email": {
			rungs: []attr.Value{oncallRung(1, []string{"sms", "voice"}, whole(0))},
			want:  "Channels need email",
		},
		"sms without email on a rung that pages nobody": {
			rungs: []attr.Value{oncallRung(5, []string{"sms"})},
		},
		"every rung is checked": {
			rungs: []attr.Value{oncallRung(3, email, whole(0)), oncallRung(1, nil, whole(0))},
			want:  "Rungs out of order|Missing channels",
		},
		"unknown target is not judged": {
			rungs: []attr.Value{oncallRung(1, email, oncallStep(oncallStepSpec{after: 0, wholeTeamTF: types.BoolUnknown()}))},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := &OncallEscalationPolicyResource{}
			cfg := tfValue(t, r, oncallPolicyPlan(tc.rungs...))
			resp := &resource.ValidateConfigResponse{}
			r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(cfg)}, resp)
			var summaries []string
			for _, d := range resp.Diagnostics.Errors() {
				summaries = append(summaries, d.Summary())
			}
			if tc.want == "" && resp.Diagnostics.HasError() {
				t.Errorf("unexpected errors: %v", summaries)
			}
			if tc.want != "" && !strings.Contains(strings.Join(summaries, "|"), tc.want) {
				t.Errorf("want %q, got %v", tc.want, summaries)
			}
		})
	}
}

// An unknown organization gets the same 404 as a server without on-call, so
// the diagnostic names org_id too; a permission 403 is not "unsupported".
func TestOncallPolicyErrorDiagnostics(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ summary, detail string }{
		"noorg":     {"Enterprise v1.2.0", "check `org_id`"},
		"forbidden": {"permission denied", "on-call configuration access"},
	}
	for edition, want := range cases {
		fake, client := newFakeOncallPolicies(t)
		fake.edition = edition
		r := &OncallEscalationPolicyResource{client: client}
		_, diags := createOncallPolicy(t, r, fullOncallPlan())
		if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), want.summary) ||
			!strings.Contains(diags.Errors()[0].Detail(), want.detail) {
			t.Errorf("%s: want %q / %q, got %v", edition, want.summary, want.detail, diags)
		}
	}
}

// A rung order that was unknown at validation is checked again at apply,
// before anything is sent: written out of order it would read back sorted,
// which Terraform reports as an inconsistent result.
func TestOncallPolicyApplyRechecksOrder(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	email := []string{"email"}
	whole := oncallStep(oncallStepSpec{after: 0, wholeTeam: true})
	plan := oncallPolicyPlan(oncallRung(2, email, whole), oncallRung(1, email, whole))
	_, diags := createOncallPolicy(t, r, plan)
	if !diags.HasError() || diags.Errors()[0].Summary() != "Rungs out of order" {
		t.Errorf("want Rungs out of order, got %v", diags)
	}
	if len(fake.puts) != 0 {
		t.Errorf("nothing should be sent, got %d PUTs", len(fake.puts))
	}
}

// An update replaces the whole policy, including clearing destinations.
func TestOncallPolicyUpdateReplaces(t *testing.T) {
	t.Parallel()
	fake, client := newFakeOncallPolicies(t)
	r := &OncallEscalationPolicyResource{client: client}
	state, diags := createOncallPolicy(t, r, fullOncallPlan())
	if diags.HasError() {
		t.Fatalf("create: %v", diags)
	}
	plan := oncallPolicyPlan(oncallRung(2, []string{"email"}, oncallStep(oncallStepSpec{after: 60, wholeTeam: true})))
	plan.ID, plan.OrgID = state.ID, state.OrgID
	req, resp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	got := oncallPolicyState(t, resp.State)
	if !got.Rungs.Equal(plan.Rungs) || len(got.Destinations.Elements()) != 0 {
		t.Errorf("update: got %v %v", got.Rungs, got.Destinations)
	}
	last := fake.puts[len(fake.puts)-1]
	if d, ok := last["destinations"].([]any); !ok || len(d) != 0 {
		t.Errorf("destinations must be sent as [] to clear them, got %v", last["destinations"])
	}
}

// Plans are only consistent because the server's defaults are planned:
// destinations, whole_team, l0 and its fields must keep their defaults.
func TestOncallPolicySchemaDefaults(t *testing.T) {
	t.Parallel()
	resp := &resource.SchemaResponse{}
	(&OncallEscalationPolicyResource{}).Schema(context.Background(), resource.SchemaRequest{}, resp)
	s := resp.Schema
	l0 := s.Attributes["l0"].(schema.SingleNestedAttribute)
	step := s.Blocks["rung"].(schema.ListNestedBlock).NestedObject.Blocks["step"].(schema.ListNestedBlock)
	for name, has := range map[string]bool{
		"destinations":       s.Attributes["destinations"].(schema.SetAttribute).Default != nil,
		"l0":                 l0.Default != nil,
		"l0.mode":            l0.Attributes["mode"].(schema.SingleNestedAttribute).Default != nil,
		"l0.budget":          l0.Attributes["triage_budget_seconds"].(schema.Int64Attribute).Default != nil,
		"l0.allow_promotion": l0.Attributes["allow_promotion"].(schema.BoolAttribute).Default != nil,
		"step.whole_team":    step.NestedObject.Attributes["whole_team"].(schema.BoolAttribute).Default != nil,
	} {
		if !has {
			t.Errorf("%s has no default", name)
		}
	}
}
