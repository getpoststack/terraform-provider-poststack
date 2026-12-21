package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// DomainResource manages a sending domain.
//
// Renaming a domain is not supported by the API, so a change to `name`
// destroys and recreates it. open_tracking and click_tracking are updated
// in place.

var (
	_ resource.Resource                = &DomainResource{}
	_ resource.ResourceWithConfigure   = &DomainResource{}
	_ resource.ResourceWithImportState = &DomainResource{}
)

type DomainResource struct {
	client *Client
}

type DomainResourceModel struct {
	ID            types.Int64  `tfsdk:"id"`
	PublicID      types.String `tfsdk:"public_id"`
	Name          types.String `tfsdk:"name"`
	Status        types.String `tfsdk:"status"`
	Verified      types.Bool   `tfsdk:"verified"`
	OpenTracking  types.Bool   `tfsdk:"open_tracking"`
	ClickTracking types.Bool   `tfsdk:"click_tracking"`
	DNSRecords    types.List   `tfsdk:"dns_records"`
}

// hostnameRE is HOSTNAME_RE from the API (packages/shared/src/schemas/domain.ts),
// without its length lookahead, which RE2 lacks; LengthAtMost covers that.
var hostnameRE = regexp.MustCompile(`^([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

var dnsRecordAttrTypes = map[string]attr.Type{
	"type":     types.StringType,
	"name":     types.StringType,
	"value":    types.StringType,
	"purpose":  types.StringType,
	"verified": types.BoolType,
}

func NewDomainResource() resource.Resource {
	return &DomainResource{}
}

func (r *DomainResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_domain"
}

func (r *DomainResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A PostStack sending domain. Publish the records in `dns_records` at your DNS provider; PostStack verifies them on its own schedule.",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				Computed:      true,
				Description:   "Numeric domain ID.",
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"public_id": schema.StringAttribute{
				Computed:      true,
				Description:   "Public domain ID (`dom_…`), as shown in the dashboard.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Domain name in lowercase (e.g. mail.example.com). Forces replacement on change.",
				// The API normalises a name (lowercase, no trailing dot or
				// space) and stores that. A name it would rewrite comes back
				// different from the configuration and plans a replacement on
				// every run, so accept only names already in that form: the
				// API's own HOSTNAME_RE.
				Validators: []validator.String{
					stringvalidator.LengthAtMost(253),
					stringvalidator.RegexMatches(hostnameRE, "must be a lowercase hostname with no trailing dot, e.g. mail.example.com"),
				},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"status": schema.StringAttribute{
				Computed:      true,
				Description:   "DNS verification status: `pending`, `verified` or `failed`. Updated on refresh.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"verified": schema.BoolAttribute{
				Computed:      true,
				Description:   "True once the domain's DNS records have been verified. Updated on refresh.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"open_tracking": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Inject open tracking pixels into outgoing HTML.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"click_tracking": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				Description:   "Rewrite outgoing links to track clicks.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"dns_records": schema.ListNestedAttribute{
				Computed:      true,
				Description:   "DNS records to publish for this domain. Updated on refresh.",
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"type":     schema.StringAttribute{Computed: true, Description: "Record type: TXT, CNAME, MX or SRV."},
						"name":     schema.StringAttribute{Computed: true, Description: "Fully qualified record name."},
						"value":    schema.StringAttribute{Computed: true, Description: "Record value."},
						"purpose":  schema.StringAttribute{Computed: true, Description: "What the record is for, e.g. spf, dkim, dmarc, return_path, mx."},
						"verified": schema.BoolAttribute{Computed: true, Description: "True once PostStack has seen the record in DNS."},
					},
				},
			},
		},
	}
}

func (r *DomainResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

// domainAPI is the API's Domain object. Every domain endpoint wraps it as
// {"domain": {...}}; see domainEnvelope.
type domainAPI struct {
	ID            int64          `json:"id"`
	PublicID      string         `json:"publicId"`
	Name          string         `json:"name"`
	Status        string         `json:"status"`
	OpenTracking  bool           `json:"openTracking"`
	ClickTracking bool           `json:"clickTracking"`
	DNSRecords    []dnsRecordAPI `json:"dnsRecords"`
}

type dnsRecordAPI struct {
	RecordType string `json:"recordType"`
	Name       string `json:"name"`
	Value      string `json:"value"`
	Purpose    string `json:"purpose"`
	Verified   bool   `json:"verified"`
}

type domainEnvelope struct {
	Domain domainAPI `json:"domain"`
}

func (r *DomainResource) get(ctx context.Context, id string) (domainAPI, error) {
	var env domainEnvelope
	err := r.client.do(ctx, "GET", "/domains/"+id, nil, &env)
	return env.Domain, err
}

func (r *DomainResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan DomainResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	body := map[string]interface{}{"name": plan.Name.ValueString()}
	if !plan.OpenTracking.IsNull() && !plan.OpenTracking.IsUnknown() {
		body["open_tracking"] = plan.OpenTracking.ValueBool()
	}
	if !plan.ClickTracking.IsNull() && !plan.ClickTracking.IsUnknown() {
		body["click_tracking"] = plan.ClickTracking.ValueBool()
	}

	var created domainEnvelope
	if err := r.client.do(ctx, "POST", "/domains", body, &created); err != nil {
		resp.Diagnostics.AddError("Failed to create domain", err.Error())
		return
	}

	state, diags := modelFromDomain(created.Domain)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

func (r *DomainResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state DomainResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.ID.ValueInt64() == 0 {
		resp.Diagnostics.AddError(legacyZeroIDError("domain"))
		return
	}

	d, err := r.get(ctx, strconv.FormatInt(state.ID.ValueInt64(), 10))
	if IsNotFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Failed to read domain", err.Error())
		return
	}

	next, diags := modelFromDomain(d)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *DomainResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, config DomainResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := strconv.FormatInt(state.ID.ValueInt64(), 10)

	// Send only what the configuration sets: an omitted flag keeps the
	// value the API already has. (The plan carries the prior value for an
	// omitted flag, so read the configuration, not the plan.)
	body := map[string]interface{}{}
	if !config.OpenTracking.IsNull() && !config.OpenTracking.IsUnknown() {
		body["open_tracking"] = config.OpenTracking.ValueBool()
	}
	if !config.ClickTracking.IsNull() && !config.ClickTracking.IsUnknown() {
		body["click_tracking"] = config.ClickTracking.ValueBool()
	}
	if len(body) > 0 {
		if err := r.client.do(ctx, "PATCH", "/domains/"+id, body, nil); err != nil {
			resp.Diagnostics.AddError("Failed to update domain", err.Error())
			return
		}
	}

	// PATCH does not return dns_records, so read the domain back whole.
	d, err := r.get(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read domain after update", err.Error())
		return
	}
	next, diags := modelFromDomain(d)
	resp.Diagnostics.Append(diags...)
	// The plan promised the prior status and records (they are not unknown
	// during an update, so a for_each over dns_records keeps working).
	// Verification can move them between plan and apply; keep the promised
	// values and let the next refresh pick up the change.
	next.Status = state.Status
	next.Verified = state.Verified
	next.DNSRecords = state.DNSRecords
	resp.Diagnostics.Append(resp.State.Set(ctx, next)...)
}

func (r *DomainResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state DomainResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.ID.ValueInt64() == 0 {
		resp.Diagnostics.AddError(legacyZeroIDError("domain"))
		return
	}
	err := r.client.do(ctx, "DELETE", fmt.Sprintf("/domains/%d", state.ID.ValueInt64()), nil, nil)
	if err != nil && !IsNotFound(err) {
		resp.Diagnostics.AddError("Failed to delete domain", err.Error())
	}
}

// ImportState accepts the numeric ID or the public `dom_…` ID.
func (r *DomainResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if id, err := strconv.ParseInt(req.ID, 10, 64); err == nil {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
		return
	}
	if !strings.HasPrefix(req.ID, "dom_") {
		resp.Diagnostics.AddError("Invalid import ID", fmt.Sprintf("expected a numeric domain ID or a dom_… public ID, got %q", req.ID))
		return
	}
	d, err := r.get(ctx, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Failed to look up domain", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), d.ID)...)
}

// modelFromDomain maps the API object to state.
func modelFromDomain(d domainAPI) (DomainResourceModel, diag.Diagnostics) {
	records := make([]attr.Value, 0, len(d.DNSRecords))
	var diags diag.Diagnostics
	for _, rec := range d.DNSRecords {
		obj, objDiags := types.ObjectValue(dnsRecordAttrTypes, map[string]attr.Value{
			"type":     types.StringValue(rec.RecordType),
			"name":     types.StringValue(rec.Name),
			"value":    types.StringValue(rec.Value),
			"purpose":  types.StringValue(rec.Purpose),
			"verified": types.BoolValue(rec.Verified),
		})
		diags.Append(objDiags...)
		records = append(records, obj)
	}
	list, listDiags := types.ListValue(types.ObjectType{AttrTypes: dnsRecordAttrTypes}, records)
	diags.Append(listDiags...)

	return DomainResourceModel{
		ID:            types.Int64Value(d.ID),
		PublicID:      types.StringValue(d.PublicID),
		Name:          types.StringValue(d.Name),
		Status:        types.StringValue(d.Status),
		Verified:      types.BoolValue(d.Status == "verified"),
		OpenTracking:  types.BoolValue(d.OpenTracking),
		ClickTracking: types.BoolValue(d.ClickTracking),
		DNSRecords:    list,
	}, diags
}
