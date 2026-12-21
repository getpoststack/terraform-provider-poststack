# Changelog

## 0.1.1

Version 0.1.0 does not work against the current PostStack API for domains
and webhooks. Upgrade before using either.

### Fixed

- `poststack_domain`: create, read and update decoded the API response
  wrongly. Create failed with "Provider produced inconsistent result after
  apply" after the domain had already been created in PostStack, and
  `open_tracking` / `click_tracking` always read as false.
- `poststack_webhook`: the ID and the signing `secret` were never read, so
  every plan after the first failed with "Failed to read webhook".
- `poststack_api_key`: creating a `full_access` key was refused by the API.
  An update to `name` called an endpoint that does not exist; a new name
  now replaces the key.
- `poststack_domain`: changing `name` now replaces the domain, as
  documented. Before, it tried an in-place update.
- Updating a resource no longer sends `id` 0 or drops the stored `key` /
  `secret`, and an unset tracking flag is no longer reset to false.
- An object deleted outside Terraform is removed from state and planned for
  creation, instead of failing the refresh.

### Added

- `poststack_domain`: `dns_records` (the records to publish at your DNS
  provider) and `public_id`. Import by numeric ID or by `dom_…` public ID.
- `poststack_webhook`: `enabled`, and import by ID. `events` is now a set,
  so the order the API returns them in no longer shows as a change.
- `poststack_api_key`: `key_prefix`, import by ID, and validation of
  `permission` and `mode`.
- Requests rejected with 429 are retried after `Retry-After`. Reads and
  deletes are also retried on 502/503/504 and on network errors.
- Registry documentation for every resource.

### Changed

- `poststack_domain.name` must be a lowercase hostname without a trailing
  dot (`mail.example.com`). The API stores names in that form, so any
  other spelling came back different and planned a replacement.

### Upgrading from 0.1.0

If you ran `terraform apply` with 0.1.0, the domains and webhooks it
created exist in PostStack, but your state has `id = 0` for them. 0.1.1
stops with "State written by provider v0.1.0" instead of creating
duplicates. For each one, look up the ID in the dashboard and adopt it:

```shell
terraform state rm poststack_domain.mail
terraform import poststack_domain.mail dom_…

terraform state rm poststack_webhook.events
terraform import poststack_webhook.events 42
```

An imported webhook has no `secret` in state. If you need the secret,
create a new webhook instead and delete the old one in the dashboard.

## 0.1.0

- First release: `poststack_domain`, `poststack_api_key`, `poststack_webhook`.
