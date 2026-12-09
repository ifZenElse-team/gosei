package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// clientSection stands for a section of the framework: its BaseURL is
// optional there, and checked by its Validate.
type clientSection struct {
	BaseURL string `doc:"base URL of the remote service"`
	Timeout string `default:"10s"`
}

func (c *clientSection) Validate() error {
	if c.BaseURL != "" && !strings.HasPrefix(c.BaseURL, "http") {
		return Invalid("BaseURL", "is not an absolute http or https URL")
	}
	return nil
}

func TestASectionFieldRequiresVariablesOfTheSection(t *testing.T) {
	type cfgT struct {
		Notifier clientSection `required:"BASE_URL"`
		Other    clientSection
	}
	var cfg cfgT
	err := Load(&cfg, WithFiles(), env())
	if err == nil || err.Error() != "NOTIFIER__BASE_URL is required" {
		t.Fatalf("got %v, want NOTIFIER__BASE_URL is required", err)
	}
	if got := Missing(err); !reflect.DeepEqual(got, []string{"NOTIFIER__BASE_URL"}) {
		t.Errorf("Missing = %v", got)
	}
	if err := Load(&cfg, WithFiles(), env("NOTIFIER__BASE_URL", "http://notifier")); err != nil {
		t.Fatalf("set: %v", err)
	}

	vars, err := Describe(&cfgT{})
	if err != nil {
		t.Fatal(err)
	}
	if !vars[0].Required || vars[0].Name != "NOTIFIER__BASE_URL" || vars[2].Required {
		t.Errorf("Describe: %+v", vars)
	}

	// A key the section does not read is a mistake of the program.
	var wrong struct {
		Notifier clientSection `required:"BASE_URI"`
	}
	err = Load(&wrong, WithFiles(), env())
	if err == nil || !strings.Contains(err.Error(), "NOTIFIER__BASE_URI") || Missing(err) != nil {
		t.Errorf("got %v", err)
	}
}

func TestInvalidNamesTheVariable(t *testing.T) {
	var cfg struct {
		Notifier clientSection
		Embedded struct{ ClientSection }
	}
	err := Load(&cfg, WithFiles(), env("NOTIFIER__BASE_URL", "notaurl", "EMBEDDED__BASE_URL", "ftp"))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{
		"NOTIFIER__BASE_URL is not an absolute http or https URL",
		"EMBEDDED__BASE_URL is not an absolute http or https URL",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q does not say %q", err, want)
		}
	}
	if strings.Count(err.Error(), "EMBEDDED__BASE_URL") != 1 {
		t.Errorf("the problem of the embedded section must be reported once: %v", err)
	}
	if Missing(err) != nil {
		t.Errorf("an invalid value is not a missing one: %v", Missing(err))
	}
}

func TestMissing(t *testing.T) {
	type cfgT struct {
		Name string `required:"true"`
		Port int
		Host string `required:"true"`
	}
	var cfg cfgT
	err := Load(&cfg, WithFiles(), env())
	if got := Missing(err); !reflect.DeepEqual(got, []string{"NAME", "HOST"}) {
		t.Errorf("Missing = %v", got)
	}
	err = Load(&cfg, WithFiles(), env("PORT", "eighty"))
	if got := Missing(err); got != nil {
		t.Errorf("with a value that does not parse: %v", got)
	}
	var req *RequiredError
	if !errors.As(err, &req) || req.Name != "NAME" {
		t.Errorf("errors.As: %v", req)
	}
	if Missing(nil) != nil || Missing(errors.New("x")) != nil {
		t.Error("Missing of nil or another error")
	}
}

// ClientSection is exported so that it can be embedded.
type ClientSection = clientSection
