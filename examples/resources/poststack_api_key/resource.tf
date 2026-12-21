# A sending-only key for a CI job. The plaintext key is only available at
# create time, so it is kept in state: protect your state file.
resource "poststack_api_key" "ci" {
  name       = "CI deploy bot"
  permission = "sending_access"
}

output "ci_api_key" {
  value     = poststack_api_key.ci.key
  sensitive = true
}
