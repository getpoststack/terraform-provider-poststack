package provider

import (
	"context"
	"fmt"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// WebhookResource manages a webhook subscription.
//
// The signing secret is only returned by the create endpoint, so it is
// captured in state on Create and carried forward from then on. An
// imported webhook has no secret in state.

var (
	_ resource.Resource                = &WebhookResource{}
	_ resource.ResourceWithConfigure   = &WebhookResource{}
	_ resource.ResourceWithImportState = &WebhookResource{}
)

type WebhookResource struct {
	client *Client
}

type WebhookResourceModel struct {
	ID      types.Int64  `tfsdk:"id"`
	URL     types.String `tfsdk:"url"`
	Events  types.Set    `tfsdk:"events"`
	Enabled types.Bool   `tfsdk:"enabled"`
	Secret  types.String `tfsdk:"secret"`
}

func NewWebhookResource() resource.Resource {
	return &WebhookResource{}
}

func (r *WebhookResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_webhook"
}

func (r *WebhookResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A PostStack webhook subscription. Each event in `events` triggers a signed POST to `url`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				Computed:      true,
				Description:   "Numeric webhook ID.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"url": schema.StringAttribute{
				Required:    true,
				Description: "HTTPS endpoint that receives the events.",
			},
			"events": schema.SetAttribute{
				Required:    true,
				ElementType: types.StringType,
				Description: "Event names to subscribe to (e.g. email.delivered, email.bounced, contact.created).",
			},
			"enabled": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Whether deliveries are sent. Defaults to true. PostStack disables a webhook after repeated delivery failures; with `enabled = true` set, the next apply turns it back on.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"secret": schema.StringAttribute{
				Computed:      true,
				Sensitive:     true,
				Description:   "HMAC signing secret. Returned only at create time; null for an imported webhook.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *WebhookResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*Client)
	if !ok {
		resp.Diagnostics.AddError("Provider data type", fmt.Sprintf("expected *Client, got %T", req.ProviderData))
		return
	}
	r.client = client
}

// webhookAPI is the API's Webhook object. GET and PATCH wrap it as
// {"webhook": {...}}; POST as {"webhook": {...}, "signingSecret": "..."}.
type webhookAPI struct {
	ID     int64    `json:"id"`
	URL    string   `json:"url"`
	Events []string `json:"events"`
	Active bool     `json:"active"`
}

type webhookEnvelope struct {
	Webhook       webhookAPI `json:"webhook"`
	SigningSecret string     `json:"signingSecret,omitempty"`
}

func (r *WebhookResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan WebhookResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var events []string
	resp.Diagnostics.Append(plan.Events.ElementsAs(ctx, &events, false)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var created webhookEnvelope
	body := map[string]interface{}{"url": plan.URL.ValueString(), "events": events}
	if err := r.client.do(ctx, "POST", "/webhooks", body, &created); err != nil {
		resp.Diagnostics.AddError("Failed to create webhook", err.Error())
		return
	}
	w := created.Webhook

	// The create endpoint has no enabled flag; a webhook declared disabled
	// is created and then switched off. Save the secret first so a failed
	// PATCH still leaves a usable resource in state.
	state, diags := modelFromWebhook(ctx, w, types.StringValue(created.SigningSecret))
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.Enabled.IsNull() && !plan.Enabled.IsUnknown() && plan.Enabled.ValueBool() != w.Active {
		var updated webhookEnvelope
		patch := map[string]interface{}{"enabled": plan.Enabled.ValueBool()}
		if err := r.client.do(ctx, "PATCH", fmt.Sprintf("/webhooks/%d", w.ID), patch, &updated); err != nil {
			resp.Diagnostics.AddError("Failed to set webhook enabled", err.Error())
			return
		}
		state, diags = modelFromWebhook(ctx, updated.Webhook, types.StringValue(created.SigningSecret))
		resp.Diagnostics.Append(diags...)
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
	}
}

func (r *WebhookResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state WebhookResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.ID.ValueInt64() == 0 {
		resp.Diagnostics.AddError(legacyZeroIDError("webhook"))
		return
	}
	var got webhookEnvelope
	err := r.client.do(ctx, "GET", fmt.Sprintf("/webhooks/%d", state.ID.ValueInt64()), nil, &got)
	if IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read webhook", err.Error())
		return
	}
	next, diags := modelFromWebhook(ctx, got.Webhook, state.Secret)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *WebhookResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state WebhookResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var events []string
	resp.Diagnostics.Append(plan.Events.ElementsAs(ctx, &events, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]interface{}{"url": plan.URL.ValueString(), "events": events}
	// Send enabled only to change it: the API treats enabled=true as
	// "re-enable" and resets the failure counter.
	if !plan.Enabled.IsNull() && !plan.Enabled.IsUnknown() && !plan.Enabled.Equal(state.Enabled) {
		body["enabled"] = plan.Enabled.ValueBool()
	}
	var updated webhookEnvelope
	if err := r.client.do(ctx, "PATCH", fmt.Sprintf("/webhooks/%d", state.ID.ValueInt64()), body, &updated); err != nil {
		resp.Diagnostics.AddError("Failed to update webhook", err.Error())
		return
	}
	next, diags := modelFromWebhook(ctx, updated.Webhook, state.Secret)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *WebhookResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state WebhookResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.ID.ValueInt64() == 0 {
		resp.Diagnostics.AddError(legacyZeroIDError("webhook"))
		return
	}
	err := r.client.do(ctx, "DELETE", fmt.Sprintf("/webhooks/%d", state.ID.ValueInt64()), nil, nil)
	if err != nil && !IsNotFound(err) {
		resp.Diagnostics.AddError("Failed to delete webhook", err.Error())
	}
}

func (r *WebhookResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("expected a numeric webhook ID, got %q", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

func modelFromWebhook(ctx context.Context, w webhookAPI, secret types.String) (WebhookResourceModel, diag.Diagnostics) {
	events, diags := types.SetValueFrom(ctx, types.StringType, w.Events)
	if secret.IsUnknown() || (!secret.IsNull() && secret.ValueString() == "") {
		secret = types.StringNull()
	}
	return WebhookResourceModel{
		ID:      types.Int64Value(w.ID),
		URL:     types.StringValue(w.URL),
		Events:  events,
		Enabled: types.BoolValue(w.Active),
		Secret:  secret,
	}, diags
}
