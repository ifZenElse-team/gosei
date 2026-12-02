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
