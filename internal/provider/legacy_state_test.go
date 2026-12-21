package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// A state saved by v0.1.0 holds id 0 for a domain or webhook that does
// exist in PostStack. Read and Delete must stop with instructions instead
// of dropping the resource, which would plan a duplicate or orphan it.
func TestReadRefusesV010ZeroIDState(t *testing.T) {
	ctx := context.Background()
	_, srv := newFakeAPI(t)
	client := NewClient(fakeAPIKey, srv.URL, "test")

	for _, tc := range []struct {
		kind string
		res  interface {
			resource.Resource
			resource.ResourceWithConfigure
		}
	}{
		{"domain", &DomainResource{}},
		{"webhook", &WebhookResource{}},
		{"API key", &APIKeyResource{}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			tc.res.Configure(ctx, resource.ConfigureRequest{ProviderData: client}, &resource.ConfigureResponse{})
			var schemaResp resource.SchemaResponse
			tc.res.Schema(ctx, resource.SchemaRequest{}, &schemaResp)
			s := schemaResp.Schema

			typ := s.Type().TerraformType(ctx).(tftypes.Object)
			vals := map[string]tftypes.Value{}
			for name, at := range typ.AttributeTypes {
				vals[name] = tftypes.NewValue(at, nil)
			}
			vals["id"] = tftypes.NewValue(tftypes.Number, 0)
			state := tfsdk.State{Schema: s, Raw: tftypes.NewValue(typ, vals)}

			resp := resource.ReadResponse{State: state}
			tc.res.Read(ctx, resource.ReadRequest{State: state}, &resp)

			if !resp.Diagnostics.HasError() {
				t.Fatal("Read accepted id 0")
			}
			if detail := resp.Diagnostics.Errors()[0].Detail(); !strings.Contains(detail, "terraform import") {
				t.Fatalf("diagnostic does not say how to recover: %s", detail)
			}
			if resp.State.Raw.IsNull() {
				t.Fatal("Read removed the resource from state; the next apply would create a duplicate")
			}

			// Nor may Delete treat the 404 for id 0 as success: that would
			// drop the real object from state and leave it running.
			delResp := resource.DeleteResponse{State: state}
			tc.res.Delete(ctx, resource.DeleteRequest{State: state}, &delResp)
			if !delResp.Diagnostics.HasError() {
				t.Fatal("Delete accepted id 0")
			}
		})
	}
}
