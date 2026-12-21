terraform {
  required_providers {
    poststack = {
      source  = "getpoststack/poststack"
      version = "~> 0.1.1"
    }
  }
}

provider "poststack" {
  # Or set POSTSTACK_API_KEY in the environment. Managing API keys
  # requires a full_access key.
  api_key = var.poststack_api_key
}

variable "poststack_api_key" {
  type      = string
  sensitive = true
}

resource "poststack_domain" "marketing" {
  name           = "mail.example.com"
  open_tracking  = true
  click_tracking = true
}

resource "poststack_api_key" "ci" {
  name       = "CI deploy bot"
  permission = "sending_access"
}

resource "poststack_webhook" "events" {
  url    = "https://hooks.example.com/poststack"
  events = ["email.delivered", "email.bounced", "contact.created"]
}

# Feed these into your DNS provider's records.
output "dns_records" {
  value = poststack_domain.marketing.dns_records
}

output "ci_api_key" {
  value     = poststack_api_key.ci.key
  sensitive = true
}

output "webhook_secret" {
  value     = poststack_webhook.events.secret
  sensitive = true
}
