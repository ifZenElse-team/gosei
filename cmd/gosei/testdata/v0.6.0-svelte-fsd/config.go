package main

import (
	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/web"
)

// Config is the configuration of the application. Every field is read from
// an environment variable named after its path: App.Name is APP__NAME,
// Web.Port is WEB__PORT. See .env.example for the full list.
type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Auth     session.Config
}
