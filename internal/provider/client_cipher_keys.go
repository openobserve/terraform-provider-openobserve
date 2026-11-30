package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// ---------------------------------------------------------------------------
// Cipher keys
// ---------------------------------------------------------------------------
//
// A cipher key is served by /api/{org_id}/cipher_keys, an OpenObserve
// Enterprise feature. An open-source build has no such routes and answers
// 404 without a body naming a key; an enterprise build without the feature
// answers 403 "not supported". The key's name is its ID.
//
// Facts the provider relies on (v1.2.0):
//   - Create and update check the key by encrypting a test string, so a key
//     that does not decode for its mechanism is refused with 400.
//   - A read masks the local key, the Akeyless access ID, access key and LDAP
//     credentials. The update merges: a masked value sent back keeps the
//     stored secret, anything else replaces it.
//   - Deleting a key that does not exist succeeds.

// CipherKeyMechanismAPI is how the key material is used.
type CipherKeyMechanismAPI struct {
	Type            string  `json:"type"`
	SimpleAlgorithm *string `json:"simple_algorithm,omitempty"`
}

// CipherKeyLdapAPI is LDAP authentication to Akeyless.
type CipherKeyLdapAPI struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// CipherKeyAkeylessAuthAPI is how OpenObserve authenticates to Akeyless.
type CipherKeyAkeylessAuthAPI struct {
	Type      string            `json:"type"`
	AccessKey *string           `json:"access_key,omitempty"`
	Ldap      *CipherKeyLdapAPI `json:"ldap,omitempty"`
}

// CipherKeyAkeylessDfcAPI is an Akeyless DFC-encrypted key.
type CipherKeyAkeylessDfcAPI struct {
	Name          string `json:"name"`
	IV            string `json:"iv"`
	EncryptedData string `json:"encrypted_data"`
}

// CipherKeyAkeylessStoreAPI is where in Akeyless the key lives.
type CipherKeyAkeylessStoreAPI struct {
	Type         string                   `json:"type"`
	StaticSecret *string                  `json:"static_secret,omitempty"`
	Dfc          *CipherKeyAkeylessDfcAPI `json:"dfc,omitempty"`
}

// CipherKeyAkeylessAPI is an Akeyless-backed key store.
type CipherKeyAkeylessAPI struct {
	BaseURL  string                    `json:"base_url"`
	AccessID string                    `json:"access_id"`
	Auth     CipherKeyAkeylessAuthAPI  `json:"auth"`
	Store    CipherKeyAkeylessStoreAPI `json:"store"`
}

// CipherKeyStoreAPI is where the key material comes from.
type CipherKeyStoreAPI struct {
	Type     string                `json:"type"`
	Local    *string               `json:"local,omitempty"`
	Akeyless *CipherKeyAkeylessAPI `json:"akeyless,omitempty"`
}

// CipherKeyDataAPI is the key definition.
type CipherKeyDataAPI struct {
	Mechanism CipherKeyMechanismAPI `json:"mechanism"`
	Store     CipherKeyStoreAPI     `json:"store"`
}

// CipherKeyAPI is a cipher key as read, and the body of a create or update.
type CipherKeyAPI struct {
	Name string           `json:"name"`
	Key  CipherKeyDataAPI `json:"key"`
}

// errCipherKeysUnsupported marks a server without cipher keys.
var errCipherKeysUnsupported = errors.New("cipher keys are not available on this server")

// cipherKeyUnsupportedOr wraps err as errCipherKeysUnsupported when it is the
// answer of a server without cipher keys: 403 "not supported", or a 404 that
// names no key.
func cipherKeyUnsupportedOr(err error) error {
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(apiErr.Body), "not supported"),
		apiErr.StatusCode == http.StatusNotFound && !isCipherKeyNotFound(err):
		return fmt.Errorf("%w: %v", errCipherKeysUnsupported, err)
	}
	return err
}

// isCipherKeyNotFound reports the 404 the server answers for a key name it
// does not hold ("Key {name} not found").
func isCipherKeyNotFound(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound &&
		strings.Contains(apiErr.Body, "Key ") && strings.Contains(apiErr.Body, "not found")
}

// cipherKeyErrorDiag turns a cipher key API error into a diagnostic.
func cipherKeyErrorDiag(action string, err error) (string, string) {
	if errors.Is(err, errCipherKeysUnsupported) {
		return "Cipher keys require OpenObserve Enterprise",
			"The server has no cipher key API. Cipher keys are an OpenObserve Enterprise feature, " +
				"so this resource cannot be used against an open-source deployment.\n\n" + err.Error()
	}
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden {
		return "Error " + action + " cipher key: permission denied",
			"OpenObserve answered 403. The provider's user needs permission on the `cipher_keys` resource.\n\n" +
				err.Error()
	}
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
		return "Error " + action + " cipher key",
			"OpenObserve refused the key. It checks every key by encrypting a test string with it, so the " +
				"key material must suit the mechanism (a base64 64-byte key for `simple`/`aes-256-siv`, a " +
				"Tink keyset for `tink_keyset`) and an Akeyless store must be reachable from the server.\n\n" +
				err.Error()
	}
	return "Error " + action + " cipher key", err.Error()
}

func cipherKeysPath(orgID string) string {
	return fmt.Sprintf("/api/%s/cipher_keys", pathEscape(orgID))
}

func cipherKeyPath(orgID, name string) string {
	return cipherKeysPath(orgID) + "/" + pathEscape(name)
}

// CreateCipherKey creates a key.
func (c *Client) CreateCipherKey(ctx context.Context, orgID string, req CipherKeyAPI) error {
	return cipherKeyUnsupportedOr(c.do(ctx, http.MethodPost, cipherKeysPath(orgID), req))
}

// GetCipherKey reads a key, with its secrets masked. It returns (nil, nil)
// when absent.
func (c *Client) GetCipherKey(ctx context.Context, orgID, name string) (*CipherKeyAPI, error) {
	var out CipherKeyAPI
	if err := c.doJSON(ctx, http.MethodGet, cipherKeyPath(orgID, name), nil, &out); err != nil {
		if isCipherKeyNotFound(err) {
			return nil, nil
		}
		return nil, cipherKeyUnsupportedOr(err)
	}
	if out.Name == "" {
		return nil, nil
	}
	return &out, nil
}

// UpdateCipherKey replaces a key's definition. The name cannot change.
func (c *Client) UpdateCipherKey(ctx context.Context, orgID string, req CipherKeyAPI) error {
	return cipherKeyUnsupportedOr(c.do(ctx, http.MethodPut, cipherKeyPath(orgID, req.Name), req))
}

// DeleteCipherKey deletes a key. The server answers success for a missing
// key too.
func (c *Client) DeleteCipherKey(ctx context.Context, orgID, name string) error {
	return cipherKeyUnsupportedOr(c.deleteIgnoreMissing(ctx, cipherKeyPath(orgID, name)))
}
