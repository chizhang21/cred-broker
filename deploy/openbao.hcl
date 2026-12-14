# Mount name "secret". Give this policy only to the combined MVP process.
path "secret/data/cred-broker/*" {
  capabilities = ["create", "update", "read"]
}
path "secret/destroy/cred-broker/*" {
  capabilities = ["update"]
}
path "secret/metadata/cred-broker/*" {
  capabilities = ["read"]
}
