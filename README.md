# Terraform Provider for PostStack

Manage [PostStack](https://poststack.dev) sending domains, API keys, and
webhook subscriptions as code — for the
[EU-hosted, GDPR-compliant email API](https://poststack.dev) that's up to
75% cheaper than Resend, SendGrid, and Postmark.

Works with both **Terraform** and **OpenTofu**. The source address is
`getpoststack/poststack` in either tool.

Provider docs: [poststack.dev/integrations](https://poststack.dev/integrations).

## Resources

| Resource            | API endpoint | Notes                                                       |
| ------------------- | ------------ | ----------------------------------------------------------- |
| `poststack_domain`  | `/domains`   | Sending domain; exports the DNS records to publish          |
| `poststack_api_key` | `/api-keys`  | Plaintext key returned only at create time; kept in state   |
| `poststack_webhook` | `/webhooks`  | Signed webhook subscription; secret returned at create time |

Full reference: the [Registry docs](https://registry.terraform.io/providers/getpoststack/poststack/latest/docs)
(generated into [`docs/`](./docs)).

## Quickstart

```hcl
terraform {
  required_providers {
    poststack = {
      source  = "getpoststack/poststack"
      version = "~> 0.1.1"
    }
  }
}

provider "poststack" {
  api_key = var.poststack_api_key # or POSTSTACK_API_KEY
}

resource "poststack_domain" "primary" {
  name = "mail.example.com"
}

output "dns_records" {
  value = poststack_domain.primary.dns_records
}
```

Then install the provider:

```bash
terraform init   # Terraform
tofu init        # OpenTofu
```

See [`examples/main.tf`](./examples/main.tf) for a fuller example with
all three resource types. Upgrading from 0.1.0? Read the
[changelog](./CHANGELOG.md) first.

## Development

```bash
go build ./...
go test ./... -race     # drives the Terraform CLI against a fake API; needs `terraform` on PATH
go generate ./...       # regenerates docs/ from the schema and examples/
```

To try a local build, point Terraform at it with a `dev_overrides` block in
`~/.terraformrc`:

```hcl
provider_installation {
  dev_overrides {
    "getpoststack/poststack" = "/path/to/directory/containing/the/binary"
  }
  direct {}
}
```

## Release

Pushing a `v*` tag runs [`.github/workflows/release.yml`](./.github/workflows/release.yml):
[goreleaser](https://goreleaser.com) builds every platform, signs the
checksums with the namespace's registered GPG key, and publishes a GitHub
release that the [Terraform Registry](https://registry.terraform.io/providers/getpoststack/poststack)
and the [OpenTofu Registry](https://search.opentofu.org/provider/getpoststack/poststack/latest)
pick up.

## Links

- [PostStack — EU email API](https://poststack.dev)
- [API documentation](https://poststack.dev/docs)
- [Pricing](https://poststack.dev/pricing) · [Compare providers](https://poststack.dev/pricing/compare)
- [Integrations](https://poststack.dev/integrations) — Terraform, WordPress, Vercel, CLI, Slack/Discord/Telegram
- [Status](https://poststack.dev/status) · [Security](https://poststack.dev/security)

## License

MIT — see [LICENSE](./LICENSE).
