package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// staleUserServer answers the user list with role "editor" for the first
// staleReads reads and "user" after, the way an OpenObserve node does while
// its organization-user cache lags a role change.
func staleUserServer(t *testing.T, staleReads int64) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var reads atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		role := "user"
		if reads.Add(1) <= staleReads {
			role = "editor"
		}
		_ = json.NewEncoder(w).Encode(UserListAPI{Data: []UserAPI{{Email: "jane@example.com", Role: role}}})
	}))
	t.Cleanup(srv.Close)
	return srv, &reads
}

// plannedUser is a plan that changes only the role.
func plannedUser() UserResourceModel {
	return UserResourceModel{
		Email:     types.StringValue("jane@example.com"),
		Role:      types.StringValue("user"),
		FirstName: types.StringNull(),
		LastName:  types.StringNull(),
	}
}

func shortenUserReadBack(t *testing.T, timeout time.Duration) {
	t.Helper()
	oldTimeout, oldInterval := userReadBackTimeout, userReadBackInterval
	userReadBackTimeout, userReadBackInterval = timeout, time.Millisecond
	t.Cleanup(func() { userReadBackTimeout, userReadBackInterval = oldTimeout, oldInterval })
}

// Not parallel: these tests change the package-level read-back bounds.

func TestUserReadIntoWaitsForStaleRole(t *testing.T) {
	shortenUserReadBack(t, 5*time.Second)
	srv, reads := staleUserServer(t, 2)
	r := &UserResource{client: newClient(srv.URL, "u", "p", "default")}

	model := plannedUser()
	var diags diag.Diagnostics
	r.readInto(context.Background(), "default", "jane@example.com", &model, &diags)

	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if got := model.Role.ValueString(); got != "user" {
		t.Fatalf("role: got %q, want the role written (user)", got)
	}
	if got := reads.Load(); got != 3 {
		t.Fatalf("reads: got %d, want 3 (two stale, one fresh)", got)
	}
}

func TestUserReadIntoFailsClearlyWhenRoleNeverShowsUp(t *testing.T) {
	shortenUserReadBack(t, 500*time.Millisecond)
	srv, reads := staleUserServer(t, 1<<62)
	r := &UserResource{client: newClient(srv.URL, "u", "p", "default")}

	model := plannedUser()
	var diags diag.Diagnostics
	r.readInto(context.Background(), "default", "jane@example.com", &model, &diags)

	if !diags.HasError() {
		t.Fatal("want an error when the planned role never shows up")
	}
	if detail := diags.Errors()[0].Detail(); !strings.Contains(detail, `role "editor" instead of "user"`) {
		t.Fatalf("error should name the stale role, got: %s", detail)
	}
	if reads.Load() < 2 {
		t.Fatalf("reads: got %d, want at least one retry", reads.Load())
	}
}

// A failed read is retried like a stale one.
func TestUserReadIntoRetriesFailedRead(t *testing.T) {
	shortenUserReadBack(t, 5*time.Second)
	var reads atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		role := "user"
		switch reads.Add(1) {
		case 1:
			role = "editor"
		case 2:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(UserListAPI{Data: []UserAPI{{Email: "jane@example.com", Role: role}}})
	}))
	t.Cleanup(srv.Close)
	r := &UserResource{client: newClient(srv.URL, "u", "p", "default")}

	model := plannedUser()
	var diags diag.Diagnostics
	r.readInto(context.Background(), "default", "jane@example.com", &model, &diags)

	if diags.HasError() || diags.WarningsCount() != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if got := model.Role.ValueString(); got != "user" {
		t.Fatalf("role: got %q, want user", got)
	}
	if got := reads.Load(); got != 3 {
		t.Fatalf("reads: got %d, want 3 (stale, failed, fresh)", got)
	}
}

func TestUserPlanMismatchesIgnoresUnset(t *testing.T) {
	t.Parallel()
	planned := plannedUser()
	got := planned
	got.FirstName = types.StringValue("Jane")
	if m := userPlanMismatches(planned, got); len(m) != 0 {
		t.Fatalf("values not set in the plan must not block a match, got %v", m)
	}
	got.Role = types.StringValue("editor")
	if m := userPlanMismatches(planned, got); len(m) != 1 {
		t.Fatalf("a planned role that differs must be reported, got %v", m)
	}
}

// missingUserServer leaves the user out of the list for the first missingReads
// reads, the way a node does before its cache picks up a new membership.
func missingUserServer(t *testing.T, missingReads int64) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var reads atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		users := []UserAPI{{Email: "jane@example.com", Role: "user"}}
		if reads.Add(1) <= missingReads {
			users = nil
		}
		_ = json.NewEncoder(w).Encode(UserListAPI{Data: users})
	}))
	t.Cleanup(srv.Close)
	return srv, &reads
}

func TestUserReadIntoWaitsForNewUser(t *testing.T) {
	shortenUserReadBack(t, 5*time.Second)
	srv, reads := missingUserServer(t, 2)
	r := &UserResource{client: newClient(srv.URL, "u", "p", "default")}

	model := plannedUser()
	var diags diag.Diagnostics
	r.readInto(context.Background(), "default", "jane@example.com", &model, &diags)

	if diags.HasError() {
		t.Fatalf("unexpected diagnostics: %v", diags)
	}
	if got := model.Role.ValueString(); got != "user" {
		t.Fatalf("role: got %q, want user", got)
	}
	if got := reads.Load(); got != 3 {
		t.Fatalf("reads: got %d, want 3 (two misses, one hit)", got)
	}
}

func TestUserReadIntoFailsWhenUserNeverShowsUp(t *testing.T) {
	shortenUserReadBack(t, 500*time.Millisecond)
	srv, reads := missingUserServer(t, 1<<62)
	r := &UserResource{client: newClient(srv.URL, "u", "p", "default")}

	model := plannedUser()
	var diags diag.Diagnostics
	r.readInto(context.Background(), "default", "jane@example.com", &model, &diags)

	if !diags.HasError() {
		t.Fatal("want an error when the user never appears")
	}
	if reads.Load() < 2 {
		t.Fatalf("reads: got %d, want at least one retry", reads.Load())
	}
}
