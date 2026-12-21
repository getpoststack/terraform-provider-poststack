resource "poststack_webhook" "events" {
  url     = "https://hooks.example.com/poststack"
  events  = ["email.delivered", "email.bounced", "contact.created"]
  enabled = true
}

output "webhook_signing_secret" {
  value     = poststack_webhook.events.secret
  sensitive = true
}
