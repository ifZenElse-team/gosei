package auth_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/auth"
)

type request map[string]string

func (r request) Header(name string) string { return r[name] }
func (r request) Cookie(name string) string { return r["cookie:"+name] }
func (r request) RemoteAddr() string        { return "127.0.0.1" }

// fixed recognises the user in its header.
type fixed struct{ name, header string }

func (f fixed) Scheme() auth.Scheme {
	return auth.Scheme{Name: f.name, In: auth.InHeader, Param: f.header}
}

func (f fixed) Authenticate(_ context.Context, r auth.Request) (*auth.Identity, error) {
	switch v := r.Header(f.header); v {
	case "":
		return nil, nil
	case "refuse":
		return nil, auth.Refuse("no")
	case "fail":
		return nil, errors.New("down")
	default:
		return &auth.Identity{UserID: v, Roles: []string{"b", "a", "a"}}, nil
	}
}

func TestResolve(t *testing.T) {
	ctx := context.Background()
	as := []auth.Authenticator{fixed{"one", "A"}, fixed{"two", "B"}}

	id, _, err := auth.Resolve(ctx, as, request{})
	if id != nil || err != nil {
		t.Fatalf("anonymous: %v %v", id, err)
	}
	id, scheme, err := auth.Resolve(ctx, as, request{"B": "u"})
	if err != nil || id.UserID != "u" || id.Method != "two" || scheme.Name != "two" || strings.Join(id.Roles, ",") != "a,b" {
		t.Fatalf("second: %+v %+v %v", id, scheme, err)
	}
	id, _, _ = auth.Resolve(ctx, as, request{"A": "u", "B": "u"})
	if id.Method != "one" {
		t.Errorf("same user from both: method %q, want the first", id.Method)
	}
	if _, _, err := auth.Resolve(ctx, as, request{"A": "u", "B": "v"}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("two users: %v", err)
	}
	if _, _, err := auth.Resolve(ctx, as, request{"A": "u", "B": "refuse"}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("a refusal after an identity: %v", err)
	}
	_, _, err = auth.Resolve(ctx, as, request{"A": "fail"})
	if err == nil || errors.Is(err, auth.ErrUnauthenticated) || !strings.Contains(err.Error(), `"one"`) {
		t.Errorf("a failure: %v", err)
	}
}

func TestRolesAndSchemes(t *testing.T) {
	for _, r := range []string{"admin", "billing:read", "a.b-c_d"} {
		if !auth.ValidRole(r) {
			t.Errorf("%q should be valid", r)
		}
	}
	for _, r := range []string{"", "Admin", "a b", "a,b", "1st", strings.Repeat("a", 65)} {
		if auth.ValidRole(r) {
			t.Errorf("%q should not be valid", r)
		}
	}
	if err := (auth.Scheme{Name: "session", In: auth.InCookie, Param: "sid"}).Validate(); err != nil {
		t.Error(err)
	}
	for _, s := range []auth.Scheme{{Name: "Bad", In: auth.InHeader, Param: "x"}, {Name: "x", In: "query", Param: "x"}, {Name: "x", In: auth.InHeader}} {
		if s.Validate() == nil {
			t.Errorf("%+v should not be valid", s)
		}
	}
}
