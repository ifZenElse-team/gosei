package data

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/ifzenelse-team/gosei/config"
)

// Config is the configuration of the database connection. Embed it as a
// section of the application config:
//
//	type Config struct {
//		App      gosei.Config
//		Database data.Config // DATABASE__HOST, DATABASE__NAME, …
//	}
//
// The connection is described either by URL or by Host, User and Name;
// URL wins when both are given.
type Config struct {
	URL string `secret:"true" doc:"connection URL, e.g. postgres://user:pass@host:5432/name?sslmode=disable; overrides the fields below"`

	Host     string `default:"localhost" doc:"database host"`
	Port     int    `default:"5432" doc:"database port"`
	User     string `doc:"database user"`
	Password string `secret:"true" doc:"database password"`
	Name     string `doc:"database name"`
	SSLMode  string `env:"SSLMODE" default:"disable" doc:"disable, require, verify-ca or verify-full"`

	MaxConns        int32         `default:"10" doc:"maximum number of connections in the pool"`
	MinConns        int32         `default:"0" doc:"number of connections kept open when idle"`
	MaxConnLifetime time.Duration `default:"30m" doc:"a connection is closed after this time"`
	MaxConnIdleTime time.Duration `default:"5m" doc:"an idle connection is closed after this time"`
	ConnectTimeout  time.Duration `default:"5s" doc:"time allowed to establish a connection"`

	Migrate bool `default:"true" doc:"apply the migrations at startup"`

	// Development marks a database that may be emptied and whose last
	// migration may be applied again: "migrate reset" and "migrate redo"
	// refuse to run without it. Only the .env of a developer sets it.
	Development bool `default:"false" doc:"development only: the database may be emptied (migrate reset) and its last migration applied again (migrate redo); never set it in production"`
}

// Validate implements config.Validator: the shape of what is given. It
// never quotes the URL, which holds the password. Whether the database is
// configured at all is checked when the connection opens — in Start, or by
// the migrate command —, so that the commands that need no database (routes,
// openapi) run without one.
func (c *Config) Validate() error {
	if c.URL != "" {
		if _, err := url.Parse(c.URL); err != nil {
			return config.Invalid("URL", "is not a valid URL")
		}
	}
	return nil
}

// configured says what is missing to connect: a URL, or a host, a user and
// a name.
func (c Config) configured() error {
	if c.URL == "" && (c.Host == "" || c.User == "" || c.Name == "") {
		return errors.New("data: the database is not configured: set DATABASE__URL, or DATABASE__HOST, DATABASE__USER and DATABASE__NAME")
	}
	return nil
}

// ConnString returns the connection URL the config describes.
func (c Config) ConnString() string {
	if c.URL != "" {
		return c.URL
	}
	query := url.Values{}
	if c.SSLMode != "" {
		query.Set("sslmode", c.SSLMode)
	}
	port := c.Port
	if port == 0 {
		port = 5432
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.User, c.Password),
		Host:     net.JoinHostPort(c.Host, strconv.Itoa(port)),
		Path:     "/" + c.Name,
		RawQuery: query.Encode(),
	}
	return u.String()
}
