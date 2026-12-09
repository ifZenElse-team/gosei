package session_test

import (
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/config"
)

func TestAnInvalidAdminRoleNamesItsVariable(t *testing.T) {
	var cfg struct{ Auth session.Config }
	err := config.Load(&cfg, config.WithFiles(), config.WithLookup(func(name string) (string, bool) {
		if name == "AUTH__ADMIN_ROLE" {
			return "Admin", true
		}
		return "", false
	}))
	if err == nil || !strings.HasPrefix(err.Error(), `AUTH__ADMIN_ROLE "Admin" is not a valid role`) {
		t.Errorf("got %v", err)
	}
}
