package provider

import (
	"context"
	"fmt"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// APIKeyResource manages a PostStack API key.
//
// The plaintext key is only returned by the create endpoint, so it is
// captured in state on Create and never re-fetched on Read. The API has
// no update endpoint for keys, so every configurable attribute forces a
// replacement — which issues a new key.

var (
	_ resource.Resource                = &APIKeyResource{}
	_ resource.ResourceWithConfigure   = &APIKeyResource{}
	_ resource.ResourceWithImportState = &APIKeyResource{}
)

type APIKeyResource struct {
	client *Client
}

type APIKeyResourceModel struct {
	ID         types.Int64  `tfsdk:"id"`
	Name       types.String `tfsdk:"name"`
	Permission types.String `tfsdk:"permission"`
	Mode       types.String `tfsdk:"mode"`
	KeyPrefix  types.String `tfsdk:"key_prefix"`
	Key        types.String `tfsdk:"key"`
}

func NewAPIKeyResource() resource.Resource {
	return &APIKeyResource{}
}

func (r *APIKeyResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_api_key"
}

func (r *APIKeyResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A PostStack API key. The plaintext secret is exposed once at create time and stored in Terraform state — protect that state file. Changing any argument issues a new key.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				Computed:      true,
				Description:   "Numeric API key ID.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "Display name. Forces replacement on change.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"permission": schema.StringAttribute{
				Required:      true,
				Description:   "Either `full_access` or `sending_access`. Creating a `full_access` key requires the provider's own key to be `full_access`.",
				Validators:    []validator.String{stringvalidator.OneOf("full_access", "sending_access")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"mode": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Either `live` or `test`. Defaults to `live`.",
				Validators:  []validator.String{stringvalidator.OneOf("live", "test")},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIfConfigured(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"key_prefix": schema.StringAttribute{
				Computed:      true,
				Description:   "First characters of the key, as shown in the dashboard.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"key": schema.StringAttribute{
				Computed:      true,
				Sensitive:     true,
				Description:   "Plaintext API key. Returned only at create time; null for an imported key.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *APIKeyResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// apiKeyAPI is the API's ApiKey object. Unlike domains and webhooks it is
// not wrapped: POST returns it flat with `key` added, GET returns it flat.
type apiKeyAPI struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Permission string `json:"permission"`
	Mode       string `json:"mode"`
	KeyPrefix  string `json:"keyPrefix"`
	Key        string `json:"key,omitempty"`
}

func (r *APIKeyResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan APIKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := map[string]interface{}{
		"name":       plan.Name.ValueString(),
		"permission": plan.Permission.ValueString(),
	}
	if !plan.Mode.IsNull() && !plan.Mode.IsUnknown() {
		body["mode"] = plan.Mode.ValueString()
	}
	// The API refuses to mint a full_access key from an API key unless the
	// caller opts in explicitly. Declaring permission = "full_access" in
	// configuration is that opt-in.
	if plan.Permission.ValueString() == "full_access" {
		body["allow_full_access"] = true
	}

	var created apiKeyAPI
	if err := r.client.do(ctx, "POST", "/api-keys", body, &created); err != nil {
		resp.Diagnostics.AddError("Failed to create API key", err.Error())
		return
	}

	state := modelFromAPIKey(created, types.StringValue(created.Key))
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *APIKeyResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state APIKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.ID.ValueInt64() == 0 {
		resp.Diagnostics.AddError(legacyZeroIDError("API key"))
		return
	}
	var k apiKeyAPI
	err := r.client.do(ctx, "GET", fmt.Sprintf("/api-keys/%d", state.ID.ValueInt64()), nil, &k)
	if IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read API key", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, modelFromAPIKey(k, state.Key))...)
}

// Update is never reached with a real change: every configurable attribute
// forces replacement. It only carries the plan into state.
func (r *APIKeyResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan APIKeyResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *APIKeyResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state APIKeyResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.ID.ValueInt64() == 0 {
		resp.Diagnostics.AddError(legacyZeroIDError("API key"))
		return
	}
	err := r.client.do(ctx, "DELETE", fmt.Sprintf("/api-keys/%d", state.ID.ValueInt64()), nil, nil)
	if err != nil && !IsNotFound(err) {
		resp.Diagnostics.AddError("Failed to delete API key", err.Error())
	}
}

func (r *APIKeyResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("expected a numeric API key ID, got %q", req.ID))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

func modelFromAPIKey(k apiKeyAPI, key types.String) APIKeyResourceModel {
	if key.IsUnknown() || (!key.IsNull() && key.ValueString() == "") {
		key = types.StringNull()
	}
	return APIKeyResourceModel{
		ID:         types.Int64Value(k.ID),
		Name:       types.StringValue(k.Name),
		Permission: types.StringValue(k.Permission),
		Mode:       types.StringValue(k.Mode),
		KeyPrefix:  types.StringValue(k.KeyPrefix),
		Key:        key,
	}
}
