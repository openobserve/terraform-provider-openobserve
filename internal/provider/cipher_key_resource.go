package provider

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

var (
	_ resource.Resource                   = &CipherKeyResource{}
	_ resource.ResourceWithConfigure      = &CipherKeyResource{}
	_ resource.ResourceWithImportState    = &CipherKeyResource{}
	_ resource.ResourceWithValidateConfig = &CipherKeyResource{}
)

// cipherKeyNameRe matches a name the server accepts: it refuses any ':'.
var cipherKeyNameRe = regexp.MustCompile(`^[^:]+$`)

// cipherKeyAes256SivKeyLen is the length of an aes-256-siv key, in bytes.
const cipherKeyAes256SivKeyLen = 64

// NewCipherKeyResource returns a factory for openobserve_cipher_key.
func NewCipherKeyResource() resource.Resource {
	return &CipherKeyResource{}
}

// CipherKeyResource manages an encryption key used by the encrypt/decrypt
// SQL functions.
type CipherKeyResource struct {
	client *Client
}

// CipherKeyResourceModel is the Terraform state of a cipher key.
type CipherKeyResourceModel struct {
	ID        types.String             `tfsdk:"id"`
	OrgID     types.String             `tfsdk:"org_id"`
	Name      types.String             `tfsdk:"name"`
	Mechanism *CipherKeyMechanismModel `tfsdk:"mechanism"`
	Store     *CipherKeyStoreModel     `tfsdk:"store"`
}

// CipherKeyMechanismModel is how the key material is used.
type CipherKeyMechanismModel struct {
	Type            types.String `tfsdk:"type"`
	SimpleAlgorithm types.String `tfsdk:"simple_algorithm"`
}

// CipherKeyStoreModel is where the key material comes from.
type CipherKeyStoreModel struct {
	Type     types.String            `tfsdk:"type"`
	Local    types.String            `tfsdk:"local"`
	Akeyless *CipherKeyAkeylessModel `tfsdk:"akeyless"`
}

// CipherKeyAkeylessModel is an Akeyless-backed store.
type CipherKeyAkeylessModel struct {
	BaseURL  types.String                 `tfsdk:"base_url"`
	AccessID types.String                 `tfsdk:"access_id"`
	Auth     *CipherKeyAkeylessAuthModel  `tfsdk:"auth"`
	Store    *CipherKeyAkeylessStoreModel `tfsdk:"store"`
}

// CipherKeyAkeylessAuthModel is how OpenObserve authenticates to Akeyless.
type CipherKeyAkeylessAuthModel struct {
	Type      types.String        `tfsdk:"type"`
	AccessKey types.String        `tfsdk:"access_key"`
	Ldap      *CipherKeyLdapModel `tfsdk:"ldap"`
}

// CipherKeyLdapModel is LDAP credentials for Akeyless.
type CipherKeyLdapModel struct {
	Username types.String `tfsdk:"username"`
	Password types.String `tfsdk:"password"`
}

// CipherKeyAkeylessStoreModel is where in Akeyless the key lives.
type CipherKeyAkeylessStoreModel struct {
	Type         types.String          `tfsdk:"type"`
	StaticSecret types.String          `tfsdk:"static_secret"`
	Dfc          *CipherKeyAkeylessDfc `tfsdk:"dfc"`
}

// CipherKeyAkeylessDfc is an Akeyless DFC-encrypted key.
type CipherKeyAkeylessDfc struct {
	Name          types.String `tfsdk:"name"`
	IV            types.String `tfsdk:"iv"`
	EncryptedData types.String `tfsdk:"encrypted_data"`
}

func (r *CipherKeyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cipher_key"
}

func (r *CipherKeyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	nonEmpty := []validator.String{stringvalidator.LengthAtLeast(1)}
	resp.Schema = schema.Schema{
		Description: "Manages an OpenObserve cipher key: an encryption key the `encrypt` and `decrypt` " +
			"SQL functions refer to by name.\n\n" +
			"**Requires OpenObserve Enterprise** (tested against v1.2.0).\n\n" +
			"The key material is kept in OpenObserve (`store.type = \"local\"`) or fetched from Akeyless " +
			"(`store.type = \"akeyless\"`). The server checks every key by encrypting a test string with it, " +
			"so a create or update with key material that does not suit the mechanism, or an Akeyless store " +
			"the server cannot reach, is refused.\n\n" +
			"**Secrets are not read back.** The server masks the local key, the Akeyless access ID, the " +
			"access key and the LDAP credentials, so the provider keeps the values from the configuration and " +
			"a change made outside Terraform to any of them is not detected. An imported key has no secrets " +
			"in state, so the first apply after an import sends the configured ones again.\n\n" +
			"**Changing the key material makes data encrypted with the old key undecryptable.** Changing " +
			"`store.local`, or the Akeyless store or secret the key material comes from, updates the key in " +
			"place without re-encrypting anything, so data encrypted with the old key material can no " +
			"longer be decrypted with this key. Changing only the Akeyless credentials is safe as long as " +
			"they reach the same key material. Changing `name` replaces the key: with the same key material " +
			"the data still decrypts, but only under the new name, so queries using the old name fail.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "Resource ID in the format `{org_id}/{name}`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"org_id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Organization identifier. Defaults to the provider's `org_id`.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Required: true,
				Description: "Key name, unique within the organization; SQL functions refer to the key by it. " +
					"It cannot contain `:` and cannot be `bulk` (a server route) or `__default__` (the org's system data key). Changing it replaces the key.",
				Validators: []validator.String{
					stringvalidator.LengthBetween(1, 256),
					stringvalidator.RegexMatches(cipherKeyNameRe, "must not contain ':'; the server refuses it in a key name"),
					stringvalidator.NoneOf("bulk", "__default__"),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"mechanism": schema.SingleNestedAttribute{
				Required:    true,
				Description: "How the key material is used.",
				Attributes: map[string]schema.Attribute{
					"type": schema.StringAttribute{
						Required: true,
						Description: "`simple`: the key material is a raw key for `simple_algorithm`. " +
							"`tink_keyset`: the key material is a Tink keyset (JSON) holding an AES-SIV key.",
						Validators: []validator.String{stringvalidator.OneOf("simple", "tink_keyset")},
					},
					"simple_algorithm": schema.StringAttribute{
						Optional: true,
						Description: "Algorithm of a `simple` key; the only one the server supports is " +
							"`aes-256-siv`. Required with `type = \"simple\"`, not allowed with `tink_keyset`.",
						Validators: []validator.String{stringvalidator.OneOf("aes-256-siv")},
					},
				},
			},
			"store": schema.SingleNestedAttribute{
				Required:    true,
				Description: "Where the key material comes from.",
				Attributes: map[string]schema.Attribute{
					"type": schema.StringAttribute{
						Required:    true,
						Description: "`local` (set `local`) or `akeyless` (set `akeyless`).",
						Validators:  []validator.String{stringvalidator.OneOf("local", "akeyless")},
					},
					"local": schema.StringAttribute{
						Optional:  true,
						Sensitive: true,
						Description: "The key material, kept in OpenObserve: for `simple`/`aes-256-siv`, 64 " +
							"random bytes in standard base64 (for example `openssl rand -base64 64 | tr -d " +
							"'\\n'`); for `tink_keyset`, the keyset JSON. Required with `type = \"local\"`. " +
							"Not read back. Changing it updates the key in place, and data encrypted with the " +
							"old key material can no longer be decrypted.",
						Validators: nonEmpty,
					},
					"akeyless": schema.SingleNestedAttribute{
						Optional: true,
						Description: "Akeyless store. Required with `type = \"akeyless\"`. Pointing it at other key " +
							"material updates the key in place, and data encrypted with the old key material can no " +
							"longer be decrypted.",
						Attributes: map[string]schema.Attribute{
							"base_url": schema.StringAttribute{
								Required:    true,
								Description: "Akeyless API gateway URL. It must be reachable from the server.",
								Validators:  nonEmpty,
							},
							"access_id": schema.StringAttribute{
								Required:    true,
								Sensitive:   true,
								Description: "Akeyless access ID. Not read back.",
								Validators:  nonEmpty,
							},
							"auth": schema.SingleNestedAttribute{
								Required:    true,
								Description: "How OpenObserve authenticates to Akeyless.",
								Attributes: map[string]schema.Attribute{
									"type": schema.StringAttribute{
										Required:    true,
										Description: "`access_key` (set `access_key`) or `ldap` (set `ldap`).",
										Validators:  []validator.String{stringvalidator.OneOf("access_key", "ldap")},
									},
									"access_key": schema.StringAttribute{
										Optional:    true,
										Sensitive:   true,
										Description: "Akeyless access key. Required with `type = \"access_key\"`. Not read back.",
										Validators:  nonEmpty,
									},
									"ldap": schema.SingleNestedAttribute{
										Optional:    true,
										Description: "LDAP credentials. Required with `type = \"ldap\"`.",
										Attributes: map[string]schema.Attribute{
											"username": schema.StringAttribute{
												Required:    true,
												Sensitive:   true,
												Description: "LDAP username. Not read back.",
												Validators:  nonEmpty,
											},
											"password": schema.StringAttribute{
												Required:    true,
												Sensitive:   true,
												Description: "LDAP password. Not read back.",
												Validators:  nonEmpty,
											},
										},
									},
								},
							},
							"store": schema.SingleNestedAttribute{
								Required: true,
								Description: "Where in Akeyless the key material lives. Changing it to other key material " +
									"updates the key in place, and data encrypted with the old key material can no " +
									"longer be decrypted.",
								Attributes: map[string]schema.Attribute{
									"type": schema.StringAttribute{
										Required:    true,
										Description: "`static_secret` (set `static_secret`) or `dfc` (set `dfc`).",
										Validators:  []validator.String{stringvalidator.OneOf("static_secret", "dfc")},
									},
									"static_secret": schema.StringAttribute{
										Optional:    true,
										Description: "Name (path) of the Akeyless static secret holding the key material. Required with `type = \"static_secret\"`.",
										Validators:  nonEmpty,
									},
									"dfc": schema.SingleNestedAttribute{
										Optional:    true,
										Description: "Key material encrypted with an Akeyless DFC key. Required with `type = \"dfc\"`.",
										Attributes: map[string]schema.Attribute{
											"name": schema.StringAttribute{
												Required:    true,
												Description: "Name of the DFC key.",
												Validators:  nonEmpty,
											},
											"iv": schema.StringAttribute{
												Optional:    true,
												Computed:    true,
												Default:     stringdefault.StaticString(""),
												Description: "Initialization vector of the encryption, if the DFC key used one.",
											},
											"encrypted_data": schema.StringAttribute{
												Required:    true,
												Sensitive:   true,
												Description: "The key material, encrypted with the DFC key.",
												Validators:  nonEmpty,
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func (r *CipherKeyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureResourceClient(req, resp)
}

// ---------------------------------------------------------------------------
// Validation
// ---------------------------------------------------------------------------

// cipherKeyVariant checks a discriminated union: the attribute named by the
// type must be set and every other variant must be unset. variants maps each
// type value to the path of its attribute.
func cipherKeyVariant(ctx context.Context, cfg tfsdk.Config, typePath path.Path, variants map[string]path.Path, diags *diag.Diagnostics) {
	var typ types.String
	if d := cfg.GetAttribute(ctx, typePath, &typ); d.HasError() || !knownAndSet(typ) {
		return
	}
	for value, p := range variants {
		presence := cipherKeyPresence(ctx, cfg, p)
		if presence == blockIndeterminate {
			continue
		}
		set := presence == blockConfigured
		switch {
		case value == typ.ValueString() && !set:
			diags.AddAttributeError(p, "Missing "+p.String(),
				fmt.Sprintf("`%s = %q` needs `%s`.", typePath.String(), value, p.String()))
		case value != typ.ValueString() && set:
			diags.AddAttributeError(p, "Unexpected "+p.String(),
				fmt.Sprintf("`%s` belongs to `%s = %q`, but it is %q. Remove it, or change the type.",
					p.String(), typePath.String(), value, typ.ValueString()))
		}
	}
}

// cipherKeyPresence classifies a scalar or nested attribute of the configuration.
func cipherKeyPresence(ctx context.Context, cfg tfsdk.Config, p path.Path) blockPresence {
	var s types.String
	if d := cfg.GetAttribute(ctx, p, &s); !d.HasError() {
		return valuePresence(s)
	}
	return nestedBlockPresence(ctx, cfg, p)
}

func (r *CipherKeyResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	cfg := req.Config
	mech := path.Root("mechanism")
	// tink_keyset has no attribute of its own, so only simple is listed:
	// that still keeps simple_algorithm out of a tink_keyset mechanism, which
	// the server would drop and read back as null.
	cipherKeyVariant(ctx, cfg, mech.AtName("type"), map[string]path.Path{
		"simple": mech.AtName("simple_algorithm"),
	}, &resp.Diagnostics)

	store := path.Root("store")
	cipherKeyVariant(ctx, cfg, store.AtName("type"), map[string]path.Path{
		"local":    store.AtName("local"),
		"akeyless": store.AtName("akeyless"),
	}, &resp.Diagnostics)

	ak := store.AtName("akeyless")
	cipherKeyVariant(ctx, cfg, ak.AtName("auth").AtName("type"), map[string]path.Path{
		"access_key": ak.AtName("auth").AtName("access_key"),
		"ldap":       ak.AtName("auth").AtName("ldap"),
	}, &resp.Diagnostics)
	cipherKeyVariant(ctx, cfg, ak.AtName("store").AtName("type"), map[string]path.Path{
		"static_secret": ak.AtName("store").AtName("static_secret"),
		"dfc":           ak.AtName("store").AtName("dfc"),
	}, &resp.Diagnostics)

	// A local aes-256-siv key must decode to 64 bytes, or the server's test
	// encryption refuses it.
	var mechType, storeType, local types.String
	cfg.GetAttribute(ctx, mech.AtName("type"), &mechType)
	cfg.GetAttribute(ctx, store.AtName("type"), &storeType)
	cfg.GetAttribute(ctx, store.AtName("local"), &local)
	if knownAndSet(mechType) && mechType.ValueString() == "simple" &&
		knownAndSet(storeType) && storeType.ValueString() == "local" && knownAndSet(local) {
		if msg := checkCipherKeyAesKey(local.ValueString()); msg != "" {
			resp.Diagnostics.AddAttributeError(store.AtName("local"), "Invalid aes-256-siv key", msg)
		}
	}
}

// checkCipherKeyAesKey explains why a key is not a usable aes-256-siv key,
// or returns "".
func checkCipherKeyAesKey(key string) string {
	if strings.ContainsAny(key, "\r\n") {
		return "`store.local` contains a line break, which the server's base64 decoder refuses. Strip it, for example with `trimspace(file(...))`."
	}
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return "`store.local` must be the key in standard base64 (with padding), as `openssl rand -base64 64 " +
			"| tr -d '\\n'` prints it: " + err.Error()
	}
	if len(raw) != cipherKeyAes256SivKeyLen {
		return fmt.Sprintf("`store.local` decodes to %d bytes, but an aes-256-siv key is %d bytes. Generate "+
			"one with `openssl rand -base64 64 | tr -d '\\n'`.", len(raw), cipherKeyAes256SivKeyLen)
	}
	return ""
}

// ---------------------------------------------------------------------------
// Model <-> API
// ---------------------------------------------------------------------------

func cipherKeyFromModel(m *CipherKeyResourceModel) CipherKeyAPI {
	out := CipherKeyAPI{Name: m.Name.ValueString()}
	if m.Mechanism != nil {
		out.Key.Mechanism = CipherKeyMechanismAPI{
			Type:            m.Mechanism.Type.ValueString(),
			SimpleAlgorithm: optString(m.Mechanism.SimpleAlgorithm),
		}
	}
	if m.Store == nil {
		return out
	}
	out.Key.Store.Type = m.Store.Type.ValueString()
	switch out.Key.Store.Type {
	case "local":
		out.Key.Store.Local = optString(m.Store.Local)
	case "akeyless":
		ak := m.Store.Akeyless
		if ak == nil {
			return out
		}
		api := &CipherKeyAkeylessAPI{BaseURL: ak.BaseURL.ValueString(), AccessID: ak.AccessID.ValueString()}
		if ak.Auth != nil {
			api.Auth.Type = ak.Auth.Type.ValueString()
			switch api.Auth.Type {
			case "access_key":
				api.Auth.AccessKey = optString(ak.Auth.AccessKey)
			case "ldap":
				if ak.Auth.Ldap != nil {
					api.Auth.Ldap = &CipherKeyLdapAPI{
						Username: ak.Auth.Ldap.Username.ValueString(),
						Password: ak.Auth.Ldap.Password.ValueString(),
					}
				}
			}
		}
		if ak.Store != nil {
			api.Store.Type = ak.Store.Type.ValueString()
			switch api.Store.Type {
			case "static_secret":
				api.Store.StaticSecret = optString(ak.Store.StaticSecret)
			case "dfc":
				if ak.Store.Dfc != nil {
					api.Store.Dfc = &CipherKeyAkeylessDfcAPI{
						Name:          ak.Store.Dfc.Name.ValueString(),
						IV:            ak.Store.Dfc.IV.ValueString(),
						EncryptedData: ak.Store.Dfc.EncryptedData.ValueString(),
					}
				}
			}
		}
		out.Key.Store.Akeyless = api
	}
	return out
}

// applyCipherKeyToModel maps a key as read onto the model. The server masks
// the secrets, so each keeps the value in m when the part of the key holding
// it is unchanged, and is null otherwise (after an import, or when the key
// was switched to another kind of store outside Terraform).
func applyCipherKeyToModel(org string, k *CipherKeyAPI, m *CipherKeyResourceModel) {
	prior := m.Store
	m.OrgID = types.StringValue(org)
	m.Name = types.StringValue(k.Name)
	m.ID = types.StringValue(org + "/" + k.Name)
	m.Mechanism = &CipherKeyMechanismModel{
		Type:            types.StringValue(k.Key.Mechanism.Type),
		SimpleAlgorithm: stringFromPtr(k.Key.Mechanism.SimpleAlgorithm),
	}

	store := &CipherKeyStoreModel{Type: types.StringValue(k.Key.Store.Type), Local: types.StringNull()}
	sameStore := prior != nil && prior.Type.ValueString() == k.Key.Store.Type
	switch {
	case k.Key.Store.Type == "local" && sameStore:
		store.Local = prior.Local
	case k.Key.Store.Type == "akeyless" && k.Key.Store.Akeyless != nil:
		var priorAk *CipherKeyAkeylessModel
		if sameStore {
			priorAk = prior.Akeyless
		}
		store.Akeyless = cipherKeyAkeylessToModel(k.Key.Store.Akeyless, priorAk)
	}
	m.Store = store
}

func cipherKeyAkeylessToModel(a *CipherKeyAkeylessAPI, prior *CipherKeyAkeylessModel) *CipherKeyAkeylessModel {
	out := &CipherKeyAkeylessModel{
		BaseURL:  types.StringValue(a.BaseURL),
		AccessID: types.StringNull(),
		Auth:     &CipherKeyAkeylessAuthModel{Type: types.StringValue(a.Auth.Type), AccessKey: types.StringNull()},
		Store: &CipherKeyAkeylessStoreModel{
			Type:         types.StringValue(a.Store.Type),
			StaticSecret: stringFromPtr(a.Store.StaticSecret),
		},
	}
	if prior != nil {
		out.AccessID = prior.AccessID
	}
	sameAuth := prior != nil && prior.Auth != nil && prior.Auth.Type.ValueString() == a.Auth.Type
	switch a.Auth.Type {
	case "access_key":
		if sameAuth {
			out.Auth.AccessKey = prior.Auth.AccessKey
		}
	case "ldap":
		out.Auth.Ldap = &CipherKeyLdapModel{Username: types.StringNull(), Password: types.StringNull()}
		if sameAuth && prior.Auth.Ldap != nil {
			out.Auth.Ldap = prior.Auth.Ldap
		}
	}
	if d := a.Store.Dfc; d != nil {
		out.Store.Dfc = &CipherKeyAkeylessDfc{
			Name:          types.StringValue(d.Name),
			IV:            types.StringValue(d.IV),
			EncryptedData: types.StringValue(d.EncryptedData),
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *CipherKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan CipherKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.CreateCipherKey(ctx, org, cipherKeyFromModel(&plan)); err != nil {
		if isAlreadyExists(err) {
			resp.Diagnostics.AddError("Cipher key already exists",
				fmt.Sprintf("A cipher key named %q already exists in org %q. Pick another name, or import it "+
					"with `terraform import <address> %s/%s`.\n\n%s",
					plan.Name.ValueString(), org, org, plan.Name.ValueString(), err.Error()))
			return
		}
		summary, detail := cipherKeyErrorDiag("creating", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	r.refresh(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *CipherKeyResource) refresh(ctx context.Context, org string, m *CipherKeyResourceModel, diags *diag.Diagnostics) {
	name := m.Name.ValueString()
	k, err := r.client.GetCipherKey(ctx, org, name)
	if err != nil {
		summary, detail := cipherKeyErrorDiag("reading", err)
		diags.AddError(summary, detail)
		return
	}
	if k == nil {
		diags.AddError("Cipher key not found after write",
			fmt.Sprintf("Cipher key %q was not found in org %q after being written.", name, org))
		return
	}
	applyCipherKeyToModel(org, k, m)
}

func (r *CipherKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state CipherKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	k, err := r.client.GetCipherKey(ctx, org, state.Name.ValueString())
	if err != nil {
		summary, detail := cipherKeyErrorDiag("reading", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if k == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	applyCipherKeyToModel(org, k, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *CipherKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan CipherKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, plan.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	// The update is a full replace. Secrets are sent as configured, never
	// masked, so the server's merge replaces each stored secret with them.
	if err := r.client.UpdateCipherKey(ctx, org, cipherKeyFromModel(&plan)); err != nil {
		if isCipherKeyNotFound(err) {
			resp.Diagnostics.AddError("Cipher key not found",
				fmt.Sprintf("Cipher key %q was deleted from org %q outside Terraform. Run `terraform apply` "+
					"again to create it anew.", plan.Name.ValueString(), org))
			return
		}
		summary, detail := cipherKeyErrorDiag("updating", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	r.refresh(ctx, org, &plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *CipherKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state CipherKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	org := requireOrg(r.client, state.OrgID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.DeleteCipherKey(ctx, org, state.Name.ValueString()); err != nil {
		summary, detail := cipherKeyErrorDiag("deleting", err)
		resp.Diagnostics.AddError(summary, detail)
	}
}

// ImportState accepts `{org_id}/{name}` or a bare `{name}`.
func (r *CipherKeyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	org, name, found := strings.Cut(req.ID, "/")
	if !found {
		org, name = r.client.DefaultOrgID(), req.ID
	}
	// Only the first "/" separates the org: a key name may contain more.
	if org == "" || name == "" {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import ID must be `{org_id}/{name}`, or a bare `{name}` for the provider's organization.")
		return
	}
	k, err := r.client.GetCipherKey(ctx, org, name)
	if err != nil {
		summary, detail := cipherKeyErrorDiag("importing", err)
		resp.Diagnostics.AddError(summary, detail)
		return
	}
	if k == nil {
		resp.Diagnostics.AddError("Cipher key not found", fmt.Sprintf("Cipher key %q not found in org %q.", name, org))
		return
	}
	var state CipherKeyResourceModel
	applyCipherKeyToModel(org, k, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}
