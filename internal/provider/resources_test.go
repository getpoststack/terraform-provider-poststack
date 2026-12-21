package provider

import (
	"fmt"
	"os"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/compare"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
)

// These tests drive the real Terraform CLI (plan, apply, refresh, import,
// destroy) against fakeAPI. terraform-plugin-testing finds `terraform` on
// PATH, or at TF_ACC_TERRAFORM_PATH.

var testProviders = map[string]func() (tfprotov6.ProviderServer, error){
	"poststack": providerserver.NewProtocol6WithError(New("test")()),
}

func providerBlock(url string) string {
	return fmt.Sprintf(`
provider "poststack" {
  api_key  = %q
  base_url = %q
}
`, fakeAPIKey, url)
}

func TestMain(m *testing.M) {
	// Never let a stray real key reach the fake, or the fake's key reach
	// the real API.
	os.Unsetenv("POSTSTACK_API_KEY")
	os.Unsetenv("POSTSTACK_BASE_URL")
	os.Exit(m.Run())
}

func TestDomainResource(t *testing.T) {
	fake, srv := newFakeAPI(t)
	p := providerBlock(srv.URL)
	sameID := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviders,
		Steps: []resource.TestStep{
			{
				Config: p + `
resource "poststack_domain" "d" {
  name          = "mail.example.com"
  open_tracking = true
}`,
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue("poststack_domain.d", tfjsonpath.New("id")),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("id"), knownvalue.Int64Func(func(v int64) error {
						if v == 0 {
							return fmt.Errorf("id is 0: the create response was not decoded")
						}
						return nil
					})),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("public_id"), knownvalue.StringRegexp(regexp.MustCompile(`^dom_`))),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("name"), knownvalue.StringExact("mail.example.com")),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("status"), knownvalue.StringExact("pending")),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("verified"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("open_tracking"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("click_tracking"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("dns_records"), knownvalue.ListPartial(map[int]knownvalue.Check{
						0: knownvalue.ObjectExact(map[string]knownvalue.Check{
							"type":     knownvalue.StringExact("TXT"),
							"name":     knownvalue.StringExact("mail.example.com"),
							"value":    knownvalue.StringExact("v=spf1 include:spf.poststack.dev ~all"),
							"purpose":  knownvalue.StringExact("spf"),
							"verified": knownvalue.Bool(false),
						}),
					})),
				},
			},
			{
				// Toggling a flag updates in place and keeps the ID; the
				// unconfigured open_tracking keeps its value.
				Config: p + `
resource "poststack_domain" "d" {
  name           = "mail.example.com"
  click_tracking = true
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("poststack_domain.d", plancheck.ResourceActionUpdate),
						// Still known in the plan, so a for_each over the
						// records does not break during an update.
						plancheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("dns_records"), knownvalue.ListSizeExact(3)),
						plancheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("status"), knownvalue.StringExact("pending")),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue("poststack_domain.d", tfjsonpath.New("id")),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("click_tracking"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("open_tracking"), knownvalue.Bool(true)),
					statecheck.ExpectKnownValue("poststack_domain.d", tfjsonpath.New("dns_records"), knownvalue.ListSizeExact(3)),
				},
				Check: func(*terraform.State) error {
					last := fake.domainPatches[len(fake.domainPatches)-1]
					if _, sent := last["open_tracking"]; sent {
						return fmt.Errorf("PATCH sent open_tracking although it is not configured: %v", last)
					}
					return nil
				},
			},
			{
				// Import by public ID.
				ResourceName:      "poststack_domain.d",
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					return s.RootModule().Resources["poststack_domain.d"].Primary.Attributes["public_id"], nil
				},
			},
			{
				// Import by numeric ID.
				ResourceName:      "poststack_domain.d",
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				// A rename replaces the domain.
				Config: p + `
resource "poststack_domain" "d" {
  name           = "news.example.com"
  click_tracking = true
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("poststack_domain.d", plancheck.ResourceActionDestroyBeforeCreate),
					},
				},
			},
			{
				// Deleted outside Terraform: refresh drops it and the plan
				// recreates it, instead of failing on a 404.
				PreConfig: func() {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					for id := range fake.domains {
						delete(fake.domains, id)
					}
				},
				Config: p + `
resource "poststack_domain" "d" {
  name           = "news.example.com"
  click_tracking = true
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("poststack_domain.d", plancheck.ResourceActionCreate),
					},
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			if n := len(fake.domains); n != 0 {
				return fmt.Errorf("%d domain(s) left after destroy", n)
			}
			return nil
		},
	})
}

func TestWebhookResource(t *testing.T) {
	fake, srv := newFakeAPI(t)
	p := providerBlock(srv.URL)
	sameID := statecheck.CompareValue(compare.ValuesSame())
	sameSecret := statecheck.CompareValue(compare.ValuesSame())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviders,
		Steps: []resource.TestStep{
			{
				// The API returns the events in another order; a set keeps
				// that from showing as a diff (the harness re-plans after
				// apply and fails on any change).
				Config: p + `
resource "poststack_webhook" "w" {
  url     = "https://hooks.example.com/poststack"
  events  = ["email.bounced", "email.delivered", "contact.created"]
  enabled = false
}`,
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue("poststack_webhook.w", tfjsonpath.New("id")),
					sameSecret.AddStateValue("poststack_webhook.w", tfjsonpath.New("secret")),
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("secret"), knownvalue.StringRegexp(regexp.MustCompile(`^whsec_`))),
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("url"), knownvalue.StringExact("https://hooks.example.com/poststack")),
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("enabled"), knownvalue.Bool(false)),
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("events"), knownvalue.SetExact([]knownvalue.Check{
						knownvalue.StringExact("contact.created"),
						knownvalue.StringExact("email.bounced"),
						knownvalue.StringExact("email.delivered"),
					})),
				},
			},
			{
				// URL, events and enabled update in place; ID and secret stay.
				Config: p + `
resource "poststack_webhook" "w" {
  url    = "https://hooks.example.com/v2"
  events = ["email.delivered"]
  enabled = true
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("poststack_webhook.w", plancheck.ResourceActionUpdate),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue("poststack_webhook.w", tfjsonpath.New("id")),
					sameSecret.AddStateValue("poststack_webhook.w", tfjsonpath.New("secret")),
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("url"), knownvalue.StringExact("https://hooks.example.com/v2")),
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("enabled"), knownvalue.Bool(true)),
				},
			},
			{
				// A URL change on an enabled webhook must not send
				// enabled=true: the API reads that as "re-enable" and resets
				// the failure counter.
				Config: p + `
resource "poststack_webhook" "w" {
  url     = "https://hooks.example.com/v3"
  events  = ["email.delivered"]
  enabled = true
}`,
				Check: func(*terraform.State) error {
					last := fake.webhookPatches[len(fake.webhookPatches)-1]
					if _, sent := last["enabled"]; sent {
						return fmt.Errorf("PATCH sent enabled although it did not change: %v", last)
					}
					if last["url"] != "https://hooks.example.com/v3" {
						return fmt.Errorf("PATCH did not send the new url: %v", last)
					}
					return nil
				},
			},
			{
				ResourceName:            "poststack_webhook.w",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"secret"},
			},
			{
				// PostStack auto-disabled it after failures. With enabled
				// unset, Terraform follows the API and plans nothing...
				PreConfig: func() {
					fake.mu.Lock()
					defer fake.mu.Unlock()
					for _, wh := range fake.webhooks {
						wh["active"] = false
					}
				},
				Config: p + `
resource "poststack_webhook" "w" {
  url    = "https://hooks.example.com/v3"
  events = ["email.delivered"]
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("poststack_webhook.w", plancheck.ResourceActionNoop),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("enabled"), knownvalue.Bool(false)),
				},
			},
			{
				// ...and with enabled = true it turns it back on in place.
				Config: p + `
resource "poststack_webhook" "w" {
  url     = "https://hooks.example.com/v3"
  events  = ["email.delivered"]
  enabled = true
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("poststack_webhook.w", plancheck.ResourceActionUpdate),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue("poststack_webhook.w", tfjsonpath.New("id")),
					sameSecret.AddStateValue("poststack_webhook.w", tfjsonpath.New("secret")),
					statecheck.ExpectKnownValue("poststack_webhook.w", tfjsonpath.New("enabled"), knownvalue.Bool(true)),
				},
				Check: func(*terraform.State) error {
					if last := fake.webhookPatches[len(fake.webhookPatches)-1]; last["enabled"] != true {
						return fmt.Errorf("re-enabling did not send enabled=true: %v", last)
					}
					return nil
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			if n := len(fake.webhooks); n != 0 {
				return fmt.Errorf("%d webhook(s) left after destroy", n)
			}
			return nil
		},
	})
}

func TestAPIKeyResource(t *testing.T) {
	fake, srv := newFakeAPI(t)
	p := providerBlock(srv.URL)
	sameID := statecheck.CompareValue(compare.ValuesSame())
	newID := statecheck.CompareValue(compare.ValuesDiffer())

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviders,
		Steps: []resource.TestStep{
			{
				Config: p + `
resource "poststack_api_key" "ci" {
  name       = "CI deploy bot"
  permission = "sending_access"
}
resource "poststack_api_key" "admin" {
  name       = "Provisioning"
  permission = "full_access"
  mode       = "test"
}`,
				ConfigStateChecks: []statecheck.StateCheck{
					sameID.AddStateValue("poststack_api_key.ci", tfjsonpath.New("id")),
					newID.AddStateValue("poststack_api_key.ci", tfjsonpath.New("id")),
					statecheck.ExpectKnownValue("poststack_api_key.ci", tfjsonpath.New("key"), knownvalue.StringRegexp(regexp.MustCompile(`^sk_live_`))),
					statecheck.ExpectKnownValue("poststack_api_key.ci", tfjsonpath.New("mode"), knownvalue.StringExact("live")),
					statecheck.ExpectKnownValue("poststack_api_key.ci", tfjsonpath.New("key_prefix"), knownvalue.StringExact("sk_live_fake")),
					statecheck.ExpectKnownValue("poststack_api_key.admin", tfjsonpath.New("key"), knownvalue.StringRegexp(regexp.MustCompile(`^sk_test_`))),
					statecheck.ExpectKnownValue("poststack_api_key.admin", tfjsonpath.New("permission"), knownvalue.StringExact("full_access")),
				},
				Check: func(*terraform.State) error {
					for _, b := range fake.apiKeyCreates {
						if b["permission"] == "sending_access" && b["allow_full_access"] != nil {
							return fmt.Errorf("allow_full_access sent for a sending_access key: %v", b)
						}
					}
					return nil
				},
			},
			{
				// Nothing changed: no update, no replacement, key kept.
				Config: p + `
resource "poststack_api_key" "ci" {
  name       = "CI deploy bot"
  permission = "sending_access"
}
resource "poststack_api_key" "admin" {
  name       = "Provisioning"
  permission = "full_access"
  mode       = "test"
}`,
				PlanOnly: true,
			},
			{
				ResourceName:            "poststack_api_key.ci",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"key"},
			},
			{
				// There is no rename endpoint: a new name issues a new key.
				Config: p + `
resource "poststack_api_key" "ci" {
  name       = "CI deploy bot (rotated)"
  permission = "sending_access"
}
resource "poststack_api_key" "admin" {
  name       = "Provisioning"
  permission = "full_access"
  mode       = "test"
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("poststack_api_key.ci", plancheck.ResourceActionDestroyBeforeCreate),
						plancheck.ExpectResourceAction("poststack_api_key.admin", plancheck.ResourceActionNoop),
					},
				},
				ConfigStateChecks: []statecheck.StateCheck{
					newID.AddStateValue("poststack_api_key.ci", tfjsonpath.New("id")),
				},
			},
		},
		CheckDestroy: func(*terraform.State) error {
			if n := len(fake.apiKeys); n != 0 {
				return fmt.Errorf("%d API key(s) left after destroy", n)
			}
			return nil
		},
	})
}

func TestInvalidArguments(t *testing.T) {
	_, srv := newFakeAPI(t)
	p := providerBlock(srv.URL)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviders,
		Steps: []resource.TestStep{
			{
				Config: p + `
resource "poststack_api_key" "k" {
  name       = "x"
  permission = "admin"
}`,
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
			{
				// The API lowercases names; uppercase would plan a
				// replacement after every import.
				Config: p + `
resource "poststack_domain" "d" {
  name = "Mail.Example.com"
}`,
				ExpectError: regexp.MustCompile(`must be a lowercase hostname`),
			},
			{
				// The API strips a trailing dot, which would also replace
				// the domain on every run.
				Config: p + `
resource "poststack_domain" "d" {
  name = "mail.example.com."
}`,
				ExpectError: regexp.MustCompile(`must be a lowercase hostname`),
			},
			{
				Config: p + `
resource "poststack_domain" "d" {
  name = "a.example.com"
}`,
				ResourceName:  "poststack_domain.d",
				ImportState:   true,
				ImportStateId: "not-an-id",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
		},
	})
}
