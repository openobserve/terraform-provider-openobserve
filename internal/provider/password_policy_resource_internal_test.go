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

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// fakePasswordPolicy stands in for /api/{org}/settings/password_policy: only
// _meta is served, a GET returns the stored policy or the defaults, and a PUT
// replaces the policy and reports how many users a tightening flagged.
type fakePasswordPolicy struct {
	t       *testing.T
	mu      sync.Mutex
	policy  PasswordPolicyAPI
	puts    []PasswordPolicyAPI
	users   int64
	oss     bool
	reqPath []string
}

func newFakePasswordPolicy(t *testing.T) (*fakePasswordPolicy, *Client) {
	t.Helper()
	f := &fakePasswordPolicy{t: t, policy: defaultPasswordPolicy(), users: 3}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func (f *fakePasswordPolicy) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqPath = append(f.reqPath, r.URL.Path)
	if f.oss {
		http.Error(w, "", http.StatusNotFound)
		return
	}
	if r.URL.Path != "/api/_meta/settings/password_policy" {
		http.Error(w, `{"code":403,"message":"The password policy can only be configured from the meta organization."}`, http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPut {
		var in PasswordPolicyAPI
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &in); err != nil {
			f.t.Errorf("PUT body: %v", err)
		}
		flagged := int64(0)
		if passwordPolicyStricter(in, f.policy) {
			flagged = f.users
		}
		f.policy = in
		f.puts = append(f.puts, in)
		_ = json.NewEncoder(w).Encode(map[string]any{"policy": in, "users_flagged": flagged})
		return
	}
	_ = json.NewEncoder(w).Encode(f.policy)
}

func passwordPolicyModelFrom(t *testing.T, p PasswordPolicyAPI) PasswordPolicyResourceModel {
	t.Helper()
	m := PasswordPolicyResourceModel{ResetOnDestroy: types.BoolValue(false)}
	applyPasswordPolicyToModel(&p, &m)
	return m
}

func passwordPolicyApply(t *testing.T, r *PasswordPolicyResource, plan PasswordPolicyResourceModel) (PasswordPolicyResourceModel, diag.Diagnostics) {
	t.Helper()
	p := tfValue(t, r, plan)
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: p.Schema, Raw: tftypes.NewValue(p.Schema.Type().TerraformType(context.Background()), nil)}}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(p), Config: tfsdk.Config(p)}, resp)
	var m PasswordPolicyResourceModel
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Get(context.Background(), &m)...)
	}
	return m, resp.Diagnostics
}

// Create replaces the whole policy on _meta, whatever the provider's org.
// Loosening it flags nobody. Destroy leaves the policy alone, unless
// reset_on_destroy is set: then it restores the defaults, which tightens the
// policy and warns how many users were flagged.
func TestPasswordPolicyCreateAndDelete(t *testing.T) {
	t.Parallel()
	fake, client := newFakePasswordPolicy(t)
	r := &PasswordPolicyResource{client: client}
	want := defaultPasswordPolicy()
	want.MinLength = 12
	want.RequireSpecial = false
	want.RotationDays = 90
	want.Lockout.Backoff = "linear"

	got, diags := passwordPolicyApply(t, r, passwordPolicyModelFrom(t, want))
	if diags.HasError() || diags.WarningsCount() != 0 {
		t.Fatalf("create: %v", diags)
	}
	if fake.puts[0] != want {
		t.Errorf("PUT body: got %+v, want %+v", fake.puts[0], want)
	}
	if got.ID.ValueString() != "_meta" || got.MinLength.ValueInt64() != 12 || got.RequireSpecial.ValueBool() {
		t.Errorf("state: %+v", got)
	}

	// By default destroy leaves the server's policy alone.
	st := tfValue(t, r, got)
	resp := &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() || resp.Diagnostics.WarningsCount() != 0 {
		t.Fatalf("delete: %v", resp.Diagnostics)
	}
	if len(fake.puts) != 1 || fake.policy != want {
		t.Errorf("default destroy wrote the policy: %+v", fake.policy)
	}

	got.ResetOnDestroy = types.BoolValue(true)
	st = tfValue(t, r, got)
	resp = &resource.DeleteResponse{State: st}
	r.Delete(context.Background(), resource.DeleteRequest{State: st}, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("delete: %v", resp.Diagnostics)
	}
	if fake.policy != defaultPasswordPolicy() {
		t.Errorf("not reset: %+v", fake.policy)
	}
	if resp.Diagnostics.WarningsCount() != 1 || !strings.Contains(resp.Diagnostics.Warnings()[0].Detail(), "flagged 3") {
		t.Errorf("want a flagged-users warning, got %v", resp.Diagnostics)
	}
	for _, p := range fake.reqPath {
		if p != "/api/_meta/settings/password_policy" {
			t.Errorf("request outside _meta: %s", p)
		}
	}
}

func TestPasswordPolicyImport(t *testing.T) {
	t.Parallel()
	_, client := newFakePasswordPolicy(t)
	r := &PasswordPolicyResource{client: client}
	st := tfValue(t, r, passwordPolicyModelFrom(t, defaultPasswordPolicy()))
	for id, wantErr := range map[string]bool{"_meta": false, "default": true, "": true} {
		resp := &resource.ImportStateResponse{State: tfsdk.State{Schema: st.Schema, Raw: tftypes.NewValue(st.Schema.Type().TerraformType(context.Background()), nil)}}
		r.ImportState(context.Background(), resource.ImportStateRequest{ID: id}, resp)
		if resp.Diagnostics.HasError() != wantErr {
			t.Errorf("import %q: %v", id, resp.Diagnostics)
		}
	}
}

func TestPasswordPolicyOnOpenSource(t *testing.T) {
	t.Parallel()
	fake, client := newFakePasswordPolicy(t)
	fake.oss = true
	r := &PasswordPolicyResource{client: client}
	_, diags := passwordPolicyApply(t, r, passwordPolicyModelFrom(t, defaultPasswordPolicy()))
	if !diags.HasError() || !strings.Contains(diags.Errors()[0].Summary(), "Enterprise") {
		t.Errorf("want an Enterprise diagnostic, got %v", diags)
	}
}

func TestPasswordPolicyValidateConfig(t *testing.T) {
	t.Parallel()
	null := func() PasswordPolicyResourceModel {
		return PasswordPolicyResourceModel{
			MinLength: types.Int64Null(), MaxLength: types.Int64Null(), RotationDays: types.Int64Null(),
			RotationWarningDays: types.Int64Null(), HistoryCount: types.Int64Null(),
			HistoryMaxRetained: types.Int64Null(), Lockout: types.ObjectNull(passwordPolicyLockoutAttrTypes),
		}
	}
	lockout := func(start, maxSecs attr.Value) types.Object {
		return types.ObjectValueMust(passwordPolicyLockoutAttrTypes, map[string]attr.Value{
			"threshold": types.Int64Null(), "bucket_size": types.Int64Null(), "start_secs": start,
			"max_secs": maxSecs, "backoff": types.StringNull(),
		})
	}
	cases := map[string]struct {
		edit func(m *PasswordPolicyResourceModel)
		want string
	}{
		"defaults":      {func(m *PasswordPolicyResourceModel) {}, ""},
		"min above max": {func(m *PasswordPolicyResourceModel) { m.MinLength = types.Int64Value(130) }, "max_length below min_length"},
		"max below min": {func(m *PasswordPolicyResourceModel) { m.MaxLength = types.Int64Value(10) }, "max_length below min_length"},
		"min unknown": {func(m *PasswordPolicyResourceModel) {
			m.MinLength = types.Int64Unknown()
			m.MaxLength = types.Int64Value(1)
		}, ""},
		"short rotation": {func(m *PasswordPolicyResourceModel) { m.RotationDays = types.Int64Value(5) }, "Warning longer than rotation"},
		"short rotation ok": {func(m *PasswordPolicyResourceModel) {
			m.RotationDays = types.Int64Value(5)
			m.RotationWarningDays = types.Int64Value(5)
		}, ""},
		"no rotation":   {func(m *PasswordPolicyResourceModel) { m.RotationWarningDays = types.Int64Value(500) }, ""},
		"history":       {func(m *PasswordPolicyResourceModel) { m.HistoryCount = types.Int64Value(31) }, "Too little password history kept"},
		"lockout start": {func(m *PasswordPolicyResourceModel) { m.Lockout = lockout(types.Int64Value(7200), types.Int64Null()) }, "Lockout starts above its maximum"},
		"lockout start ok": {func(m *PasswordPolicyResourceModel) {
			m.Lockout = lockout(types.Int64Value(7200), types.Int64Value(7200))
		}, ""},
		"lockout all absent": {func(m *PasswordPolicyResourceModel) { m.Lockout = lockout(types.Int64Null(), types.Int64Null()) }, ""},
	}
	for name, tc := range cases {
		m := null()
		tc.edit(&m)
		var diags diag.Diagnostics
		validatePasswordPolicyConfig(context.Background(), &m, &diags)
		switch {
		case tc.want == "" && diags.HasError():
			t.Errorf("%s: unexpected %v", name, diags)
		case tc.want != "" && (!diags.HasError() || diags.Errors()[0].Summary() != tc.want):
			t.Errorf("%s: want %q, got %v", name, tc.want, diags)
		}
	}
}

// The plan warns before a change that raises the complexity requirements.
func TestPasswordPolicyModifyPlanWarnsOnTightening(t *testing.T) {
	t.Parallel()
	_, client := newFakePasswordPolicy(t)
	r := &PasswordPolicyResource{client: client}
	loose := defaultPasswordPolicy()
	loose.MinLength = 10
	strict := defaultPasswordPolicy()
	rotate := loose
	rotate.RotationDays = 30

	reset := false
	run := func(plan, state *PasswordPolicyAPI) diag.Diagnostics {
		var p, s tfsdk.State
		base := tfValue(t, r, passwordPolicyModelFrom(t, loose))
		p = tfsdk.State{Schema: base.Schema, Raw: tftypes.NewValue(base.Schema.Type().TerraformType(context.Background()), nil)}
		s = p
		if plan != nil {
			p = tfValue(t, r, passwordPolicyModelFrom(t, *plan))
		}
		if state != nil {
			m := passwordPolicyModelFrom(t, *state)
			m.ResetOnDestroy = types.BoolValue(reset)
			s = tfValue(t, r, m)
		}
		resp := &resource.ModifyPlanResponse{Plan: tfsdk.Plan(p)}
		r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{Plan: tfsdk.Plan(p), State: s, Config: tfsdk.Config(p)}, resp)
		return resp.Diagnostics
	}
	if d := run(&strict, &loose); d.WarningsCount() != 1 {
		t.Errorf("tightening update: %v", d)
	}
	if d := run(&rotate, &loose); d.WarningsCount() != 0 {
		t.Errorf("rotation-only update: %v", d)
	}
	if d := run(nil, &loose); d.WarningsCount() != 0 {
		t.Errorf("destroy without reset_on_destroy: %v", d)
	}
	reset = true
	if d := run(nil, &loose); d.WarningsCount() != 1 {
		t.Errorf("destroy over a loose policy: %v", d)
	}
	if d := run(nil, &strict); d.WarningsCount() != 0 {
		t.Errorf("destroy over the defaults: %v", d)
	}
	reset = false
	// The fake holds the defaults, so creating a looser policy flags nobody
	// and creating a stricter one does.
	if d := run(&loose, nil); d.WarningsCount() != 0 {
		t.Errorf("loosening create: %v", d)
	}
	stricter := strict
	stricter.MinLength = 20
	if d := run(&stricter, nil); d.WarningsCount() != 1 {
		t.Errorf("tightening create: %v", d)
	}
}

func TestPasswordPolicyStricter(t *testing.T) {
	t.Parallel()
	d := defaultPasswordPolicy()
	cases := []struct {
		name string
		edit func(p *PasswordPolicyAPI)
		want bool
	}{
		{"same", func(p *PasswordPolicyAPI) {}, false},
		{"longer min", func(p *PasswordPolicyAPI) { p.MinLength = 16 }, true},
		{"shorter max", func(p *PasswordPolicyAPI) { p.MaxLength = 64 }, true},
		{"looser", func(p *PasswordPolicyAPI) { p.MinLength = 8; p.RequireDigit = false }, false},
		{"rotation", func(p *PasswordPolicyAPI) { p.RotationDays = 1; p.Lockout.Threshold = 1 }, false},
		{"special set", func(p *PasswordPolicyAPI) { p.SpecialCharSet = "!" }, false},
	}
	for _, c := range cases {
		next := d
		c.edit(&next)
		if got := passwordPolicyStricter(next, d); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	prev := d
	prev.RequireUppercase = false
	if !passwordPolicyStricter(d, prev) {
		t.Errorf("turning on require_uppercase is not stricter")
	}
	prev = d
	prev.MaxLength = 0
	if !passwordPolicyStricter(d, prev) {
		t.Errorf("bounding an unbounded max_length is not stricter")
	}
}

// A provider user flagged for a reset gets told so, not "permission denied".
func TestPasswordPolicyResetRequiredDiag(t *testing.T) {
	t.Parallel()
	summary, detail := passwordPolicyErrorDiag("reading", &apiError{StatusCode: http.StatusForbidden,
		Body: `{"code":"password_reset_required","message":"Password reset required"}`})
	if !strings.Contains(summary, "reset its password") || !strings.Contains(detail, "root") {
		t.Errorf("got %q / %q", summary, detail)
	}
	summary, _ = passwordPolicyErrorDiag("reading", &apiError{StatusCode: http.StatusForbidden, Body: "nope"})
	if !strings.Contains(summary, "permission denied") {
		t.Errorf("plain 403: %q", summary)
	}
}

// Changing only reset_on_destroy writes nothing to the server, and an import
// records it as false.
func TestPasswordPolicyResetOnDestroyOnly(t *testing.T) {
	t.Parallel()
	fake, client := newFakePasswordPolicy(t)
	r := &PasswordPolicyResource{client: client}
	state := passwordPolicyModelFrom(t, defaultPasswordPolicy())
	plan := state
	plan.ResetOnDestroy = types.BoolValue(true)
	req, resp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, resp)
	var got PasswordPolicyResourceModel
	resp.Diagnostics.Append(resp.State.Get(context.Background(), &got)...)
	if resp.Diagnostics.HasError() || len(fake.puts) != 0 || !got.ResetOnDestroy.ValueBool() {
		t.Errorf("update: %v, puts %d, reset_on_destroy %v", resp.Diagnostics, len(fake.puts), got.ResetOnDestroy)
	}

	st := tfValue(t, r, state)
	ir := &resource.ImportStateResponse{State: tfsdk.State{Schema: st.Schema, Raw: tftypes.NewValue(st.Schema.Type().TerraformType(context.Background()), nil)}}
	r.ImportState(context.Background(), resource.ImportStateRequest{ID: "_meta"}, ir)
	var imp PasswordPolicyResourceModel
	ir.Diagnostics.Append(ir.State.Get(context.Background(), &imp)...)
	if ir.Diagnostics.HasError() || imp.ResetOnDestroy.IsNull() || imp.ResetOnDestroy.ValueBool() {
		t.Errorf("import: %v, reset_on_destroy %v", ir.Diagnostics, imp.ResetOnDestroy)
	}
}
