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
)

// serviceAccountServer is a fake OpenObserve that refuses a user update the
// way the server does when custom_role arrives without the base role.
type serviceAccountServer struct {
	mu      sync.Mutex
	puts    []map[string]any
	created bool
	failPut bool
	posts   int
	// profilePuts counts updates to the service account's names.
	profilePuts int
	// build is what /config reports; "" means enterprise.
	build string
	// noConfig makes both /config and /api/{org}/config fail.
	noConfig bool
}

func (s *serviceAccountServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == "/config" || r.URL.Path == "/api/default/config"):
		if s.noConfig {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		build := s.build
		if build == "" {
			build = "enterprise"
		}
		_, _ = w.Write([]byte(`{"build_type":"` + build + `"}`))
	case r.Method == http.MethodPost && r.URL.Path == "/api/default/service_accounts":
		s.posts++
		s.created = true
		_, _ = w.Write([]byte(`{"code":200,"token":"tok-1","user":"sa@example.com"}`))
	case r.Method == http.MethodGet && r.URL.Path == "/api/default/service_accounts":
		if !s.created {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"email":"sa@example.com","first_name":"","last_name":""}]}`))
	case r.Method == http.MethodPut && r.URL.Path == "/api/default/users/sa@example.com":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.puts = append(s.puts, body)
		if _, ok := body["role"]; !ok || s.failPut {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":400,"message":"Please specify appropriate fields to update user"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":200}`))
	case r.Method == http.MethodPut && r.URL.Path == "/api/default/service_accounts/sa@example.com":
		s.profilePuts++
		_, _ = w.Write([]byte(`{"code":200}`))
	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

func newServiceAccountFixture(t *testing.T) (*serviceAccountServer, *ServiceAccountResource) {
	t.Helper()
	s := &serviceAccountServer{}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	return s, &ServiceAccountResource{client: newClient(srv.URL, "u", "p", "default")}
}

func serviceAccountModel(roles types.Set) ServiceAccountResourceModel {
	return ServiceAccountResourceModel{
		ID:          types.StringUnknown(),
		OrgID:       types.StringNull(),
		Email:       types.StringValue("sa@example.com"),
		FirstName:   types.StringNull(),
		LastName:    types.StringNull(),
		CustomRoles: roles,
		RotateToken: types.StringNull(),
		Token:       types.StringUnknown(),
		IsSystem:    types.BoolUnknown(),
		CreatedAt:   types.Int64Unknown(),
		Description: types.StringUnknown(),
	}
}

func existingServiceAccount(roles types.Set) ServiceAccountResourceModel {
	m := serviceAccountModel(roles)
	m.ID = types.StringValue("default/sa@example.com")
	m.OrgID = types.StringValue("default")
	m.Token = types.StringValue("tok-1")
	m.FirstName = types.StringValue("")
	m.LastName = types.StringValue("")
	m.IsSystem = types.BoolValue(false)
	m.CreatedAt = types.Int64Value(0)
	m.Description = types.StringValue("")
	return m
}

func createServiceAccount(t *testing.T, r *ServiceAccountResource, roles types.Set) *resource.CreateResponse {
	t.Helper()
	plan := tfValue(t, r, serviceAccountModel(roles))
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: plan.Schema, Raw: plan.Raw.Copy()}}
	resp.State.RemoveResource(context.Background())
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(plan), Config: tfsdk.Config(plan)}, resp)
	return resp
}

// Custom roles are sent with the service account's base role, which the
// server needs to read custom_role at all.
func TestServiceAccountCreateAssignsCustomRoles(t *testing.T) {
	t.Parallel()
	s, r := newServiceAccountFixture(t)
	resp := createServiceAccount(t, r, stringSet("ops", "reader"))
	if resp.Diagnostics.HasError() {
		t.Fatalf("create: %v", resp.Diagnostics)
	}
	if len(s.puts) != 1 {
		t.Fatalf("user updates: got %d, want 1", len(s.puts))
	}
	put := s.puts[0]
	if put["role"] != "service_account" {
		t.Errorf("role: got %v, want service_account", put["role"])
	}
	roles, _ := put["custom_role"].([]any)
	if len(roles) != 2 || roles[0] != "ops" || roles[1] != "reader" {
		t.Errorf("custom_role: got %v", put["custom_role"])
	}
}

// Without custom roles no user update is sent.
func TestServiceAccountCreateWithoutRoles(t *testing.T) {
	t.Parallel()
	s, r := newServiceAccountFixture(t)
	if resp := createServiceAccount(t, r, types.SetNull(types.StringType)); resp.Diagnostics.HasError() {
		t.Fatalf("create: %v", resp.Diagnostics)
	}
	if len(s.puts) != 0 {
		t.Errorf("user updates: got %d, want none", len(s.puts))
	}
}

// When the roles fail, the created account stays in state with its token,
// so the next apply replaces it instead of failing on "User already exists".
func TestServiceAccountCreateKeepsAccountWhenRolesFail(t *testing.T) {
	t.Parallel()
	s, r := newServiceAccountFixture(t)
	s.failPut = true
	resp := createServiceAccount(t, r, stringSet("ops"))
	if !resp.Diagnostics.HasError() {
		t.Fatal("want the role failure reported")
	}
	if resp.State.Raw.IsNull() {
		t.Fatal("the created account must stay in state")
	}
	var got ServiceAccountResourceModel
	if diags := resp.State.Get(context.Background(), &got); diags.HasError() {
		t.Fatalf("state: %v", diags)
	}
	if got.Token.ValueString() != "tok-1" || got.ID.ValueString() != "default/sa@example.com" {
		t.Errorf("state: token %v, id %v", got.Token, got.ID)
	}
	if !resp.State.Raw.IsFullyKnown() {
		t.Error("state saved on failure must not hold unknown values")
	}
	if !got.CustomRoles.Equal(stringSet("ops")) || got.Email.ValueString() != "sa@example.com" {
		t.Errorf("state: custom_roles %v, email %v", got.CustomRoles, got.Email)
	}
}

// Changing the roles sends the base role with the new list, and removing
// them from the configuration sends an empty list, which revokes them.
func TestServiceAccountUpdateCustomRoles(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		planned types.Set
		want    []any
	}{
		"changed": {stringSet("reader"), []any{"reader"}},
		"removed": {types.SetNull(types.StringType), []any{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, r := newServiceAccountFixture(t)
			s.created = true
			state := serviceAccountModel(stringSet("ops"))
			state.ID = types.StringValue("default/sa@example.com")
			state.OrgID = types.StringValue("default")
			state.Token = types.StringValue("tok-1")
			plan := state
			plan.CustomRoles = tc.planned
			req, resp := updateRequest(t, r, plan, state, plan)
			r.Update(context.Background(), req, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("update: %v", resp.Diagnostics)
			}
			if len(s.puts) != 1 {
				t.Fatalf("user updates: got %d, want 1", len(s.puts))
			}
			put := s.puts[0]
			if put["role"] != "service_account" {
				t.Errorf("role: got %v", put["role"])
			}
			roles, ok := put["custom_role"].([]any)
			if !ok || len(roles) != len(tc.want) || (len(roles) > 0 && roles[0] != tc.want[0]) {
				t.Errorf("custom_role: got %#v, want %v", put["custom_role"], tc.want)
			}
		})
	}
}

// An open-source server would make the account an administrator if asked to
// assign roles, so nothing is sent: no account on create, no write at all on
// update. Removing roles there is skipped rather than refused.
func TestServiceAccountRolesRefusedOnOpenSource(t *testing.T) {
	t.Parallel()
	s, r := newServiceAccountFixture(t)
	s.build = "opensource"
	resp := createServiceAccount(t, r, stringSet("ops"))
	if got := errorsText(resp.Diagnostics); !strings.Contains(got, "require OpenObserve Enterprise") {
		t.Fatalf("want the Enterprise refusal, got %q", got)
	}
	if s.posts != 0 || len(s.puts) != 0 {
		t.Errorf("requests sent: %d creates, %d updates", s.posts, len(s.puts))
	}
	// Without custom roles an open-source server is fine.
	if resp := createServiceAccount(t, r, types.SetNull(types.StringType)); resp.Diagnostics.HasError() {
		t.Fatalf("create without roles: %v", resp.Diagnostics)
	}

	state := existingServiceAccount(stringSet("ops"))
	plan := state
	plan.FirstName = types.StringValue("CI")
	plan.CustomRoles = stringSet("reader")
	req, uresp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, uresp)
	if got := errorsText(uresp.Diagnostics); !strings.Contains(got, "require OpenObserve Enterprise") {
		t.Errorf("update: want the Enterprise refusal, got %q", got)
	}
	if len(s.puts) != 0 || s.profilePuts != 0 {
		t.Errorf("update wrote: %d user updates, %d profile updates", len(s.puts), s.profilePuts)
	}

	plan.CustomRoles = types.SetNull(types.StringType)
	req, uresp = updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, uresp)
	if uresp.Diagnostics.HasError() {
		t.Fatalf("removing roles on open source: %v", uresp.Diagnostics)
	}
	if len(s.puts) != 0 {
		t.Errorf("removing roles on open source sent %d user updates", len(s.puts))
	}
}

// Cloud has custom roles.
func TestServiceAccountRolesOnCloud(t *testing.T) {
	t.Parallel()
	s, r := newServiceAccountFixture(t)
	s.build = "cloud"
	if resp := createServiceAccount(t, r, stringSet("ops")); resp.Diagnostics.HasError() {
		t.Fatalf("create: %v", resp.Diagnostics)
	}
	if len(s.puts) != 1 {
		t.Errorf("user updates: got %d, want 1", len(s.puts))
	}
}

// When the edition cannot be read, roles are refused rather than risk an
// open-source server making the account an administrator.
func TestServiceAccountRolesRefusedWhenEditionUnknown(t *testing.T) {
	t.Parallel()
	s, r := newServiceAccountFixture(t)
	s.noConfig = true
	resp := createServiceAccount(t, r, stringSet("ops"))
	if got := errorsText(resp.Diagnostics); !strings.Contains(got, "Cannot tell the OpenObserve edition") {
		t.Fatalf("want the edition error, got %q", got)
	}
	if s.posts != 0 || len(s.puts) != 0 {
		t.Errorf("requests sent: %d creates, %d updates", s.posts, len(s.puts))
	}
}

// A failure after the account is created, here the read-back, leaves it in
// state, whether or not it has roles.
func TestServiceAccountCreateKeepsAccountWhenReadFails(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"code":200,"token":"tok-1"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	r := &ServiceAccountResource{client: newClient(srv.URL, "u", "p", "default")}
	resp := createServiceAccount(t, r, types.SetNull(types.StringType))
	if !resp.Diagnostics.HasError() {
		t.Fatal("want the read failure reported")
	}
	if resp.State.Raw.IsNull() || !resp.State.Raw.IsFullyKnown() {
		t.Error("the created account must stay in state, fully known")
	}
}

// Unchanged roles send no user update.
func TestServiceAccountUpdateUnchangedRoles(t *testing.T) {
	t.Parallel()
	s, r := newServiceAccountFixture(t)
	s.created = true
	state := existingServiceAccount(stringSet("ops"))
	plan := state
	plan.FirstName = types.StringValue("CI")
	req, resp := updateRequest(t, r, plan, state, plan)
	r.Update(context.Background(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("update: %v", resp.Diagnostics)
	}
	if len(s.puts) != 0 {
		t.Errorf("user updates: got %d, want none", len(s.puts))
	}
}
