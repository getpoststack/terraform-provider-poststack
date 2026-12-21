resource "poststack_domain" "mail" {
  name           = "mail.example.com"
  open_tracking  = true
  click_tracking = false
}

# Publish the records at your DNS provider. PostStack verifies them on its
# own schedule; `status` becomes "verified" on a later refresh.
output "poststack_dns_records" {
  value = poststack_domain.mail.dns_records
}
