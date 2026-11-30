# Cipher keys are imported as {org_id}/{name}, or as a bare {name} in the
# provider's organization; a name containing "/" needs the {org_id}/ prefix,
# since the first "/" separates the org. The server masks the key material and Akeyless
# credentials, so they are not imported: the first apply after an import
# sends the configured values again.
terraform import openobserve_cipher_key.app default/app_key
