package web

import (
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
)

type localRef struct{}

func TestSchemaName(t *testing.T) {
	for want, typ := range map[string]reflect.Type{
		"Problem":          reflect.TypeFor[Problem](),
		"PageInt":          reflect.TypeFor[Page[int]](),
		"PageWebLocalRef":  reflect.TypeFor[Page[localRef]](),
		"PageListFiberMap": reflect.TypeFor[Page[[]fiber.Map]](),
		"ErrorDetail":      reflect.TypeFor[huma.ErrorDetail](),
		"FiberError":       reflect.TypeFor[*fiber.Error](),
		"String":           reflect.TypeFor[string](),
	} {
		if got := schemaName(typ, "hint"); got != want {
			t.Errorf("schemaName(%s) = %q, want %q", typ, got, want)
		}
	}
}

func TestGenericSchemaName(t *testing.T) {
	for name, want := range map[string]string{
		"Page[example.com/x/items.Ref,int]":                  "PageItemsRefInt",
		"Page[[]*example.com/shop/v2.Order]":                 "PageListShopOrder",
		"Pair[example.com/a.Ref,example.com/b.Ref]":          "PairARefBRef",
		"Box[example.com/x/items.Page[example.com/y.Thing]]": "BoxItemsPageYThing",
		"Plain": "Plain",
	} {
		if got := genericSchemaName(name); got != want {
			t.Errorf("genericSchemaName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPackageNameOfAClosedPart(t *testing.T) {
	for pkgPath, want := range map[string]string{
		"example.com/shop/internal/orders":                   "orders",
		"example.com/shop/internal/orders/internal/core":     "orders",
		"example.com/shop/internal/orders/internal/core/sub": "orders",
		"example.com/shop/internal/orders/sub":               "sub",
		"example.com/shop/internal/orders/internal":          "orders",
		"github.com/gofiber/fiber/v3":                        "fiber",
		"example.com/internal/a/internal/b/internal/c":       "a",
		"example.com/shop/internal/orders/internal/core/v2":  "orders",
		"example.com/shop/pkg/orders/internal/core":          "core",
	} {
		if got := packageName(pkgPath); got != want {
			t.Errorf("packageName(%q) = %q, want %q", pkgPath, got, want)
		}
	}
	// The generic arguments follow the same rule.
	if got := genericSchemaName("Page[example.com/shop/internal/orders/internal/core.OrderResponse]"); got != "PageOrdersOrderResponse" {
		t.Errorf("generic: %q", got)
	}
}

// The package name is a prefix of a schema name only on a word boundary:
// spelt as the package name capitalised (or all upper-case, as acronyms
// are), followed by an upper-case letter or nothing.
func TestPackagePrefixIsAWord(t *testing.T) {
	for _, tc := range []struct{ pkg, name, want string }{
		{"orders", "OrdersCreateRequest", "OrdersCreateRequest"},
		{"orders", "Orders", "Orders"},
		{"orders", "OrderResponse", "OrdersOrderResponse"},
		{"forms", "FormSummaryResponse", "FormsFormSummaryResponse"},
		{"forms", "FormResponse", "FormsFormResponse"},
		{"recipients", "RecipientSubscriptionResponse", "RecipientsRecipientSubscriptionResponse"},
		{"forms", "Formsy", "FormsFormsy"},
		{"forms", "FORMSResponse", "FORMSResponse"},
		{"forms", "FORMSresponse", "FormsFORMSresponse"},
		{"template", "TemplateResponse", "TemplateResponse"},
		{"hello", "HelloResponse", "HelloResponse"},
		{"hello", "CreateHelloRequest", "HelloCreateHelloRequest"},
		{"api", "APIResponse", "APIResponse"},
		{"api", "ApiKey", "ApiKey"},
		{"api", "Apiary", "ApiApiary"},
		{"billing3", "Billing3Invoice", "Billing3Invoice"},
		{"v1", "V1Thing", "V1Thing"},
	} {
		if got := withPackage(tc.pkg, tc.name); got != tc.want {
			t.Errorf("withPackage(%q, %q) = %q, want %q", tc.pkg, tc.name, got, tc.want)
		}
	}
}
