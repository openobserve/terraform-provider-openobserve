# Cipher keys need OpenObserve Enterprise (tested against v1.2.0).
# Secrets are not read back from the server: a change made outside Terraform
# to the key material or the Akeyless credentials is not detected.
#
# Changing the key material (store.local, or the Akeyless store or secret it
# comes from) updates the key in place without re-encrypting anything: data
# encrypted with the old key material can no longer be decrypted. So can data
# encrypted under a key whose name changes, as that replaces the key.

variable "cipher_key" {
  description = "64 random bytes in base64: openssl rand -base64 64 | tr -d '\\n'"
  type        = string
  sensitive   = true
}

# A key kept in OpenObserve, used as SELECT decrypt(field, 'app_key') ...
resource "openobserve_cipher_key" "app" {
  name = "app_key"

  mechanism = {
    type             = "simple"
    simple_algorithm = "aes-256-siv"
  }

  store = {
    type  = "local"
    local = var.cipher_key
  }
}

variable "akeyless_access_key" {
  type      = string
  sensitive = true
}

# A key fetched from an Akeyless static secret holding a Tink keyset.
resource "openobserve_cipher_key" "vault" {
  name = "vault_key"

  mechanism = {
    type = "tink_keyset"
  }

  store = {
    type = "akeyless"
    akeyless = {
      base_url  = "https://api.akeyless.io"
      access_id = "p-xxxxxxxxxxxx"
      auth = {
        type       = "access_key"
        access_key = var.akeyless_access_key
      }
      store = {
        type          = "static_secret"
        static_secret = "/openobserve/tink-keyset"
      }
    }
  }
}
