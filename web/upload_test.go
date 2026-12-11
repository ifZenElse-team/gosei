package web_test

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// importForm is the multipart form of an import: a CSV file and a value.
type importForm struct {
	File   huma.FormFile `form:"file" contentType:"text/csv" required:"true" doc:"The CSV file of the subscribers"`
	List   string        `form:"list" required:"false" doc:"The list to import into"`
	Source string        `form:"source" doc:"Where the addresses come from"`
}

type importInput struct {
	RawBody huma.MultipartFormFiles[importForm]
}

type importOutput struct {
	Body struct {
		Filename string   `json:"filename"`
		List     string   `json:"list"`
		Emails   []string `json:"emails"`
	}
}

// imports reads an uploaded CSV file as a stream.
type imports struct{}

func (imports) Name() string { return "imports" }

// importCSV is the handler of the operation and of the page alike.
func importCSV(in *importInput) (*importOutput, error) {
	form := in.RawBody.Data()
	out := &importOutput{}
	out.Body.Filename, out.Body.List = form.File.Filename, form.List
	rows := csv.NewReader(form.File)
	for line := 1; ; line++ {
		rec, err := rows.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(rec) != 1 || !strings.Contains(rec[0], "@") {
			return nil, web.Invalid(web.FieldError("body.file", "line "+itoa(line)+" is not an e-mail address", nil).WithCode("not_an_email"))
		}
		out.Body.Emails = append(out.Body.Emails, rec[0])
	}
	return out, nil
}

func (imports) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/imports"), "", func(_ context.Context, in *importInput) (*importOutput, error) {
		return importCSV(in)
	}, func(op *huma.Operation) {
		op.OperationID = "imports-create"
		op.MaxBodyBytes = 1 << 10
	}, web.FieldCodes(http.StatusUnprocessableEntity, "not_an_email"))

	// The page binds the same input, files included.
	r.Fiber().Post("/imports", func(c fiber.Ctx) error {
		var in importInput
		if err := web.Bind(c, &in); err != nil {
			return err
		}
		out, err := importCSV(&in)
		if err != nil {
			return err
		}
		return c.JSON(out.Body)
	})
}

func TestUploadAFile(t *testing.T) {
	c := webtest.New(t, []gosei.Module{imports{}})

	var out importOutput
	c.Upload("/v1/imports", map[string]string{"list": "news", "source": "fair"},
		webtest.File{Field: "file", Name: "people.csv", ContentType: "text/csv", Content: []byte("a@example.com\nb@example.com\n")}).
		RequireStatus(http.StatusOK).JSON(&out.Body)
	if out.Body.Filename != "people.csv" || out.Body.List != "news" || strings.Join(out.Body.Emails, " ") != "a@example.com b@example.com" {
		t.Fatalf("%+v", out.Body)
	}

	// Errors are field errors at body.<part>.
	csvFile := webtest.File{Field: "file", Name: "x.csv", ContentType: "text/csv", Content: []byte("a@example.com\n")}
	for name, tc := range map[string]struct {
		values   map[string]string
		files    []webtest.File
		location string
		code     string
	}{
		"missing file":  {map[string]string{"source": "fair"}, nil, "body.file", ""},
		"wrong type":    {map[string]string{"source": "fair"}, []webtest.File{{Field: "file", Name: "x.png", ContentType: "image/png", Content: []byte("\x89PNG")}}, "body.file", ""},
		"service rule":  {map[string]string{"source": "fair"}, []webtest.File{{Field: "file", Name: "x.csv", ContentType: "text/csv", Content: []byte("nobody\n")}}, "body.file", "not_an_email"},
		"missing value": {nil, []webtest.File{csvFile}, "body.source", ""},
	} {
		p := c.Upload("/v1/imports", tc.values, tc.files...).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
		if len(p.Errors) != 1 || p.Errors[0].Location != tc.location || p.Errors[0].Code != tc.code {
			t.Errorf("%s: %+v", name, p.Errors[0])
		}
	}

	// The limit of the operation holds.
	big := strings.Repeat("a@example.com\n", 200)
	c.Upload("/v1/imports", map[string]string{"source": "fair"}, webtest.File{Field: "file", Name: "big.csv", ContentType: "text/csv", Content: []byte(big)}).
		RequireProblem(http.StatusRequestEntityTooLarge, "payload_too_large")
}

func TestAnUploadIsBinaryInTheDocument(t *testing.T) {
	doc := document(t, imports{})
	body := doc["paths"].(map[string]any)["/v1/imports"].(map[string]any)["post"].(map[string]any)["requestBody"].(map[string]any)
	media := body["content"].(map[string]any)["multipart/form-data"].(map[string]any)
	file := media["schema"].(map[string]any)["properties"].(map[string]any)["file"].(map[string]any)
	if file["type"] != "string" || file["format"] != "binary" {
		t.Fatalf("file: %v", file)
	}
	if enc := media["encoding"].(map[string]any)["file"].(map[string]any); enc["contentType"] != "text/csv" {
		t.Fatalf("encoding: %v", enc)
	}
}

// TestAPageBindsTheFilesOfTheInputOfItsOperation: web.Bind reads a
// multipart form into huma.MultipartFormFiles as the operation does, with
// the same rules and errors at the same places.
func TestAPageBindsTheFilesOfTheInputOfItsOperation(t *testing.T) {
	c := webtest.New(t, []gosei.Module{imports{}})

	var out importOutput
	c.Upload("/imports", map[string]string{"list": "news", "source": "fair"},
		webtest.File{Field: "file", Name: "people.csv", ContentType: "text/csv", Content: []byte("a@example.com\nb@example.com\n")}).
		RequireStatus(http.StatusOK).JSON(&out.Body)
	if out.Body.Filename != "people.csv" || out.Body.List != "news" || strings.Join(out.Body.Emails, " ") != "a@example.com b@example.com" {
		t.Fatalf("%+v", out.Body)
	}

	csvFile := webtest.File{Field: "file", Name: "x.csv", ContentType: "text/csv", Content: []byte("a@example.com\n")}
	for name, tc := range map[string]struct {
		values   map[string]string
		files    []webtest.File
		location string
		code     string
	}{
		"missing file":  {map[string]string{"source": "fair"}, nil, "body.file", ""},
		"wrong type":    {map[string]string{"source": "fair"}, []webtest.File{{Field: "file", Name: "x.png", ContentType: "image/png", Content: []byte("\x89PNG")}}, "body.file", ""},
		"service rule":  {map[string]string{"source": "fair"}, []webtest.File{{Field: "file", Name: "x.csv", ContentType: "text/csv", Content: []byte("nobody\n")}}, "body.file", "not_an_email"},
		"missing value": {nil, []webtest.File{csvFile}, "body.source", ""},
	} {
		page := c.Upload("/imports", tc.values, tc.files...).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
		api := c.Upload("/v1/imports", tc.values, tc.files...).RequireProblem(http.StatusUnprocessableEntity, web.CodeInvalidArgument)
		if len(page.Errors) != 1 || page.Errors[0].Location != tc.location || page.Errors[0].Code != tc.code {
			t.Errorf("%s: %+v", name, page.Errors)
			continue
		}
		if page.Errors[0].Message != api.Errors[0].Message {
			t.Errorf("%s: the page says %q, the API %q", name, page.Errors[0].Message, api.Errors[0].Message)
		}
	}
}

// TestABodyOverTheLimitSaysTheLimit: the server refuses a body over
// WEB__BODY_LIMIT before any handler sees it — the page of a form too —, so
// its answer, the error page for a person, says what the limit is.
func TestABodyOverTheLimitSaysTheLimit(t *testing.T) {
	server := web.New(web.Config{Host: "127.0.0.1", BodyLimit: 2 << 10})
	app := goseitest.New()
	app.Use(imports{}).Use(server)
	c := webtest.Run(t, app, server)

	p := c.Upload("/imports", map[string]string{"source": "fair"},
		webtest.File{Field: "file", Name: "big.csv", ContentType: "text/csv", Content: []byte(strings.Repeat("a@example.com\n", 400))}).
		RequireProblem(http.StatusRequestEntityTooLarge, "payload_too_large")
	if p.Detail != "the request is larger than this server takes: at most 2 KiB" {
		t.Fatalf("detail %q", p.Detail)
	}
}
