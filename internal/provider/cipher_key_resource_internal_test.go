package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// cipherTestRedact is the v1.2.0 server's redact_sensitive_value.
func cipherTestRedact(v string) string {
	n := len(v)
	switch {
	case n < 5:
		return strings.Repeat("*", n)
	case n < 10:
		return v[:2] + strings.Repeat("*", n-4) + v[n-2:]
	}
	show := n/10 + 1
	return v[:show] + strings.Repeat("*", n-2*show) + v[n-show:]
}

// fakeCipherKeys stands in for /api/{org}/cipher_keys: a read masks the
// secrets, an update keeps a stored secret when its masked form is sent
// back, and a delete of a missing key succeeds.
type fakeCipherKeys struct {
	t      *testing.T
	mu     sync.Mutex
	keys   map[string]CipherKeyAPI
	bodies []CipherKeyAPI
}

func newFakeCipherKeys(t *testing.T) (*fakeCipherKeys, *Client) {
	t.Helper()
	f := &fakeCipherKeys{t: t, keys: map[string]CipherKeyAPI{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, newClient(srv.URL, "u", "p", "default")
}

func cipherMask(k CipherKeyAPI) CipherKeyAPI {
	raw, _ := json.Marshal(k)
	var out CipherKeyAPI
	_ = json.Unmarshal(raw, &out)
	s := &out.Key.Store
	if s.Local != nil {
		v := cipherTestRedact(*s.Local)
		s.Local = &v
	}
	if a := s.Akeyless; a != nil {
		a.AccessID = cipherTestRedact(a.AccessID)
		if a.Auth.AccessKey != nil {
			v := cipherTestRedact(*a.Auth.AccessKey)
			a.Auth.AccessKey = &v
		}
		if a.Auth.Ldap != nil {
			a.Auth.Ldap.Username = cipherTestRedact(a.Auth.Ldap.Username)
			a.Auth.Ldap.Password = cipherTestRedact(a.Auth.Ldap.Password)
		}
	}
	return out
}

// cipherServerConvert is the v1.2.0 server's HttpKey -> CipherData -> HttpKey
// round trip: it refuses what convert_mechanism and convert_store refuse,
// and keeps only the fields of the chosen variants.
func cipherServerConvert(in CipherKeyAPI) (CipherKeyAPI, string) {
	out := CipherKeyAPI{Name: in.Name}
	m := in.Key.Mechanism
	switch m.Type {
	case "tink_keyset":
		out.Key.Mechanism = CipherKeyMechanismAPI{Type: "tink_keyset"}
	case "simple":
		if m.SimpleAlgorithm == nil {
			return out, "store type simple object missing"
		}
		if *m.SimpleAlgorithm != "aes-256-siv" {
			return out, "unsupported algorithm provided for simple mechanism"
		}
		out.Key.Mechanism = m
	default:
		return out, "invalid mechanism"
	}
	s := in.Key.Store
	switch s.Type {
	case "local":
		if s.Local == nil || *s.Local == "" {
			return out, "no value provided for local type store"
		}
		out.Key.Store = CipherKeyStoreAPI{Type: "local", Local: s.Local}
	case "akeyless":
		a := s.Akeyless
		if a == nil || a.BaseURL == "" || a.AccessID == "" {
			return out, "akeyless type object missing for akeyless store"
		}
		ak := &CipherKeyAkeylessAPI{BaseURL: a.BaseURL, AccessID: a.AccessID}
		switch a.Auth.Type {
		case "access_key":
			if a.Auth.AccessKey == nil || *a.Auth.AccessKey == "" {
				return out, "missing access_key for authentication"
			}
			ak.Auth = CipherKeyAkeylessAuthAPI{Type: "access_key", AccessKey: a.Auth.AccessKey}
		case "ldap":
			if a.Auth.Ldap == nil || a.Auth.Ldap.Username == "" || a.Auth.Ldap.Password == "" {
				return out, "missing ldap info object for authentication"
			}
			ak.Auth = CipherKeyAkeylessAuthAPI{Type: "ldap", Ldap: a.Auth.Ldap}
		default:
			return out, "invalid authentication method for akeyless"
		}
		switch a.Store.Type {
		case "static_secret":
			if a.Store.StaticSecret == nil || *a.Store.StaticSecret == "" {
				return out, "static secret name is not provided in store"
			}
			ak.Store = CipherKeyAkeylessStoreAPI{Type: "static_secret", StaticSecret: a.Store.StaticSecret}
		case "dfc":
			if a.Store.Dfc == nil || a.Store.Dfc.Name == "" || a.Store.Dfc.EncryptedData == "" {
				return out, "dfc info object is not provided in store"
			}
			ak.Store = CipherKeyAkeylessStoreAPI{Type: "dfc", Dfc: a.Store.Dfc}
		default:
			return out, "invalid store type for akeyless store"
		}
		out.Key.Store = CipherKeyStoreAPI{Type: "akeyless", Akeyless: ak}
	default:
		return out, "invalid store"
	}
	return out, ""
}

// cipherServerMerge is the v1.2.0 merge_updates: a secret sent back in its
// masked form keeps the stored one.
func cipherServerMerge(old, in CipherKeyAPI) CipherKeyAPI {
	keep := func(stored string, incoming *string) {
		if *incoming == cipherTestRedact(stored) {
			*incoming = stored
		}
	}
	os, ns := old.Key.Store, &in.Key.Store
	switch {
	case os.Type == "local" && ns.Type == "local":
		keep(*os.Local, ns.Local)
	case os.Type == "akeyless" && ns.Type == "akeyless":
		keep(os.Akeyless.AccessID, &ns.Akeyless.AccessID)
		oa, na := os.Akeyless.Auth, &ns.Akeyless.Auth
		switch {
		case oa.Type == "access_key" && na.Type == "access_key":
			keep(*oa.AccessKey, na.AccessKey)
		case oa.Type == "ldap" && na.Type == "ldap":
			keep(oa.Ldap.Username, &na.Ldap.Username)
			keep(oa.Ldap.Password, &na.Ldap.Password)
		}
	}
	return in
}

func (f *fakeCipherKeys) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body CipherKeyAPI
	if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			f.t.Errorf("body is not JSON: %v", err)
		}
		f.bodies = append(f.bodies, body)
	}
	name := strings.TrimPrefix(r.URL.Path, "/api/default/cipher_keys/")
	switch {
	case r.URL.Path == "/api/default/cipher_keys" && r.Method == http.MethodPost:
		if _, ok := f.keys[body.Name]; ok {
			fakeMsg(w, 400, "Key with given name already exists")
			return
		}
		k, msg := cipherServerConvert(body)
		if msg != "" {
			fakeMsg(w, 400, msg)
			return
		}
		f.keys[body.Name] = k
		fakeMsg(w, 200, "Key created successfully")
	case r.Method == http.MethodGet:
		k, ok := f.keys[name]
		if !ok {
			fakeMsg(w, 404, "Key "+name+" not found")
			return
		}
		fakeJSON(w, 200, cipherMask(k))
	case r.Method == http.MethodPut:
		old, ok := f.keys[name]
		if !ok {
			fakeMsg(w, 404, "Key "+name+" not found")
			return
		}
		if body.Name != name {
			fakeMsg(w, 400, "Key name from request does not match path")
			return
		}
		k, msg := cipherServerConvert(body)
		if msg != "" {
			fakeMsg(w, 400, msg)
			return
		}
		f.keys[name] = cipherServerMerge(old, k)
		fakeMsg(w, 200, "key updated successfully")
	case r.Method == http.MethodDelete:
		delete(f.keys, name)
		fakeMsg(w, 200, "cipher key removed successfully")
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}
}

func testAesKey(b byte) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(rune('a'+b)), 64)))
}

func localCipherKeyPlan(name, key string) CipherKeyResourceModel {
	return CipherKeyResourceModel{
		ID:    types.StringUnknown(),
		OrgID: types.StringUnknown(),
		Name:  types.StringValue(name),
		Mechanism: &CipherKeyMechanismModel{
			Type: types.StringValue("simple"), SimpleAlgorithm: types.StringValue("aes-256-siv"),
		},
		Store: &CipherKeyStoreModel{Type: types.StringValue("local"), Local: types.StringValue(key)},
	}
}

func akeylessCipherKeyPlan(name string) CipherKeyResourceModel {
	return CipherKeyResourceModel{
		ID:    types.StringUnknown(),
		OrgID: types.StringUnknown(),
		Name:  types.StringValue(name),
		Mechanism: &CipherKeyMechanismModel{
			Type: types.StringValue("tink_keyset"), SimpleAlgorithm: types.StringNull(),
		},
		Store: &CipherKeyStoreModel{
			Type:  types.StringValue("akeyless"),
			Local: types.StringNull(),
			Akeyless: &CipherKeyAkeylessModel{
				BaseURL:  types.StringValue("https://akeyless.example.com"),
				AccessID: types.StringValue("p-abcdefghijkl"),
				Auth: &CipherKeyAkeylessAuthModel{
					Type:      types.StringValue("ldap"),
					AccessKey: types.StringNull(),
					Ldap:      &CipherKeyLdapModel{Username: types.StringValue("svc-user"), Password: types.StringValue("hunter2-long-pass")},
				},
				Store: &CipherKeyAkeylessStoreModel{
					Type:         types.StringValue("dfc"),
					StaticSecret: types.StringNull(),
					Dfc: &CipherKeyAkeylessDfc{
						Name: types.StringValue("/dfc/key"), IV: types.StringValue("iv1"), EncryptedData: types.StringValue("ENC"),
					},
				},
			},
		},
	}
}

func TestCipherKeyCreateLocalKeepsSecret(t *testing.T) {
	t.Parallel()
	fake, client := newFakeCipherKeys(t)
	r := &CipherKeyResource{client: client}
	key := testAesKey(0)
	st, d := rpCreate(t, r, localCipherKeyPlan("tf_k", key))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	got := rpDecode[CipherKeyResourceModel](t, st)
	if got.Store.Local.ValueString() != key {
		t.Errorf("the secret must be kept from the plan, got %v", got.Store.Local)
	}
	if got.ID.ValueString() != "default/tf_k" || got.Mechanism.SimpleAlgorithm.ValueString() != "aes-256-siv" {
		t.Errorf("state: %+v", got)
	}
	b := fake.bodies[0]
	if *b.Key.Store.Local != key || b.Key.Store.Akeyless != nil || *b.Key.Mechanism.SimpleAlgorithm != "aes-256-siv" {
		t.Errorf("create body: %+v", b)
	}

	// A refresh keeps the secret too.
	st, d = rpRead(t, r, got)
	if d.HasError() {
		t.Fatalf("read: %s", rpDiagText(d))
	}
	if again := rpDecode[CipherKeyResourceModel](t, st); again.Store.Local.ValueString() != key {
		t.Errorf("read replaced the secret with %v", again.Store.Local)
	}
}

func TestCipherKeyUpdateSendsRealSecrets(t *testing.T) {
	t.Parallel()
	fake, client := newFakeCipherKeys(t)
	r := &CipherKeyResource{client: client}
	st, d := rpCreate(t, r, localCipherKeyPlan("tf_k", testAesKey(0)))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	state := rpDecode[CipherKeyResourceModel](t, st)
	plan := localCipherKeyPlan("tf_k", testAesKey(1))
	plan.ID, plan.OrgID = state.ID, state.OrgID
	st, d = rpUpdate(t, r, plan, state)
	if d.HasError() {
		t.Fatalf("update: %s", rpDiagText(d))
	}
	if *fake.keys["tf_k"].Key.Store.Local != testAesKey(1) {
		t.Errorf("server kept %v", *fake.keys["tf_k"].Key.Store.Local)
	}
	if got := rpDecode[CipherKeyResourceModel](t, st); got.Store.Local.ValueString() != testAesKey(1) {
		t.Errorf("state: %v", got.Store.Local)
	}
}

func TestCipherKeyAkeylessRoundTrip(t *testing.T) {
	t.Parallel()
	fake, client := newFakeCipherKeys(t)
	r := &CipherKeyResource{client: client}
	plan := akeylessCipherKeyPlan("tf_ak")
	st, d := rpCreate(t, r, plan)
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	got := rpDecode[CipherKeyResourceModel](t, st)
	ak := got.Store.Akeyless
	if ak.AccessID.ValueString() != "p-abcdefghijkl" || ak.Auth.Ldap.Password.ValueString() != "hunter2-long-pass" ||
		ak.Store.Dfc.EncryptedData.ValueString() != "ENC" || !got.Mechanism.SimpleAlgorithm.IsNull() {
		t.Errorf("state: %+v %+v %+v", ak, ak.Auth.Ldap, ak.Store.Dfc)
	}
	b := fake.bodies[0].Key.Store.Akeyless
	if b.Auth.Type != "ldap" || b.Auth.AccessKey != nil || b.Store.StaticSecret != nil || b.Store.Dfc.IV != "iv1" {
		t.Errorf("create body: %+v", b)
	}

	// Import cannot know the secrets; the rest reads back.
	st, d = rpImport(t, r, "tf_ak")
	if d.HasError() {
		t.Fatalf("import: %s", rpDiagText(d))
	}
	imp := rpDecode[CipherKeyResourceModel](t, st)
	if !imp.Store.Akeyless.AccessID.IsNull() || !imp.Store.Akeyless.Auth.Ldap.Password.IsNull() {
		t.Errorf("import must not put masked secrets in state: %+v", imp.Store.Akeyless)
	}
	if imp.Store.Akeyless.BaseURL.ValueString() != "https://akeyless.example.com" || imp.Store.Akeyless.Store.Dfc.Name.ValueString() != "/dfc/key" {
		t.Errorf("import: %+v", imp.Store.Akeyless)
	}
}

func TestCipherKeyReadStoreSwitchedOutside(t *testing.T) {
	t.Parallel()
	fake, client := newFakeCipherKeys(t)
	r := &CipherKeyResource{client: client}
	st, d := rpCreate(t, r, localCipherKeyPlan("tf_k", testAesKey(0)))
	if d.HasError() {
		t.Fatalf("create: %s", rpDiagText(d))
	}
	state := rpDecode[CipherKeyResourceModel](t, st)
	ak := cipherKeyFromModel(ptrTo(akeylessCipherKeyPlan("tf_k")))
	fake.keys["tf_k"] = ak
	st, d = rpRead(t, r, state)
	if d.HasError() {
		t.Fatalf("read: %s", rpDiagText(d))
	}
	got := rpDecode[CipherKeyResourceModel](t, st)
	if got.Store.Type.ValueString() != "akeyless" || !got.Store.Local.IsNull() || !got.Store.Akeyless.AccessID.IsNull() {
		t.Errorf("store switch not reported: %+v", got.Store)
	}

	delete(fake.keys, "tf_k")
	st, d = rpRead(t, r, got)
	if d.HasError() || !st.Raw.IsNull() {
		t.Errorf("a missing key must leave state: %s", rpDiagText(d))
	}
}

func ptrTo[T any](v T) *T { return &v }

func cipherKeyValidate(t *testing.T, m CipherKeyResourceModel) string {
	t.Helper()
	r := &CipherKeyResource{}
	st := tfValue(t, r, m)
	resp := &resource.ValidateConfigResponse{}
	r.ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: tfsdk.Config(st)}, resp)
	return rpDiagText(resp.Diagnostics)
}

func TestCipherKeyValidateConfig(t *testing.T) {
	t.Parallel()
	if msg := cipherKeyValidate(t, localCipherKeyPlan("k", testAesKey(0))); msg != "" {
		t.Errorf("valid local key: %s", msg)
	}
	if msg := cipherKeyValidate(t, akeylessCipherKeyPlan("k")); msg != "" {
		t.Errorf("valid akeyless key: %s", msg)
	}

	cases := map[string]struct {
		mutate func(*CipherKeyResourceModel)
		want   string
	}{
		"simple without algorithm": {func(m *CipherKeyResourceModel) { m.Mechanism.SimpleAlgorithm = types.StringNull() }, "mechanism.simple_algorithm"},
		"tink with algorithm": {func(m *CipherKeyResourceModel) {
			m.Mechanism.Type = types.StringValue("tink_keyset")
			m.Store.Local = types.StringValue("{}")
		}, "mechanism.simple_algorithm"},
		"local without value":    {func(m *CipherKeyResourceModel) { m.Store.Local = types.StringNull() }, "store.local"},
		"local key with newline": {func(m *CipherKeyResourceModel) { m.Store.Local = types.StringValue(testAesKey(0) + "\n") }, "line break"},
		"local key not base64":   {func(m *CipherKeyResourceModel) { m.Store.Local = types.StringValue("not base64!") }, "standard base64"},
		"local key too short": {func(m *CipherKeyResourceModel) {
			m.Store.Local = types.StringValue(base64.StdEncoding.EncodeToString([]byte("short")))
		}, "decodes to 5 bytes"},
		"local with akeyless": {func(m *CipherKeyResourceModel) {
			m.Store.Akeyless = akeylessCipherKeyPlan("k").Store.Akeyless
		}, "store.akeyless"},
	}
	for name, tc := range cases {
		m := localCipherKeyPlan("k", testAesKey(0))
		tc.mutate(&m)
		if msg := cipherKeyValidate(t, m); !strings.Contains(msg, tc.want) {
			t.Errorf("%s: want %q in %q", name, tc.want, msg)
		}
	}

	akCases := map[string]struct {
		mutate func(*CipherKeyResourceModel)
		want   string
	}{
		"akeyless missing": {func(m *CipherKeyResourceModel) { m.Store.Akeyless = nil }, "store.akeyless"},
		"ldap without ldap": {func(m *CipherKeyResourceModel) {
			m.Store.Akeyless.Auth.Ldap = nil
		}, "store.akeyless.auth.ldap"},
		"access key with ldap": {func(m *CipherKeyResourceModel) {
			m.Store.Akeyless.Auth.Type = types.StringValue("access_key")
			m.Store.Akeyless.Auth.AccessKey = types.StringValue("k")
		}, "store.akeyless.auth.ldap"},
		"dfc with static secret": {func(m *CipherKeyResourceModel) {
			m.Store.Akeyless.Store.StaticSecret = types.StringValue("/s")
		}, "store.akeyless.store.static_secret"},
		"static secret missing": {func(m *CipherKeyResourceModel) {
			m.Store.Akeyless.Store.Type = types.StringValue("static_secret")
			m.Store.Akeyless.Store.Dfc = nil
		}, "store.akeyless.store.static_secret"},
	}
	for name, tc := range akCases {
		m := akeylessCipherKeyPlan("k")
		tc.mutate(&m)
		if msg := cipherKeyValidate(t, m); !strings.Contains(msg, tc.want) {
			t.Errorf("%s: want %q in %q", name, tc.want, msg)
		}
	}

	// Unknown values are left alone.
	m := localCipherKeyPlan("k", "")
	m.Store.Local = types.StringUnknown()
	m.Store.Type = types.StringUnknown()
	if msg := cipherKeyValidate(t, m); msg != "" {
		t.Errorf("unknowns must not be validated: %s", msg)
	}
}

func TestCipherKeyCreateDuplicateSaysImport(t *testing.T) {
	t.Parallel()
	fake, client := newFakeCipherKeys(t)
	fake.keys["tf_k"] = CipherKeyAPI{Name: "tf_k"}
	r := &CipherKeyResource{client: client}
	_, d := rpCreate(t, r, localCipherKeyPlan("tf_k", testAesKey(0)))
	if !d.HasError() || !strings.Contains(rpDiagText(d), "default/tf_k") {
		t.Fatalf("got %s", rpDiagText(d))
	}
}
