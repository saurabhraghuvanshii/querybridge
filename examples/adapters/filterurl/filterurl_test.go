package filterurl

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/conformance"
)

func TestConformance(t *testing.T) { conformance.Run(t, Adapter{}) }

func TestCompile(t *testing.T) {
	f := conformance.Load(t, "shop")
	out, err := Adapter{}.Compile(context.Background(), adapter.Request{
		Query: f.Parse(t, `{"version":"qb.ir/v1","resource":"shop.orders","limit":20,
			"select":[{"field":{"column":"id"}},{"field":{"column":"status"}}],
			"where":{"op":"eq","field":{"column":"status"},"value":"paid"}}`),
		Schema: f.Schema, Now: conformance.Now,
		Tenant: &adapter.TenantScope{Column: "tenant_id", Value: "alpha_outfitters"},
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = "/shop/orders?fields=id,status&tenant_id=eq.{1}&status=eq.{2}&limit=20"
	if out.Text != want || out.Params[0].Value != "alpha_outfitters" || out.Params[1].Value != "paid" {
		t.Errorf("got %s %+v", out.Text, out.Params)
	}
}

// TestTutorialShowsThisCode: the listings in the tutorial are these files.
func TestTutorialShowsThisCode(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/adapters/tutorial.md")
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("filterurl.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "```go\n"+string(src)+"```\n") {
		t.Error("docs/adapters/tutorial.md does not contain filterurl.go; copy the file into its listing")
	}
}
