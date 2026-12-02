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
