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

	"github.com/ifzenelse-team/gosei"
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

func (imports) Routes(r *web.Router) {
	huma.Post(r.Group("/v1/imports"), "", func(_ context.Context, in *importInput) (*importOutput, error) {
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
	}, func(op *huma.Operation) {
		op.OperationID = "imports-create"
		op.MaxBodyBytes = 1 << 10
	}, web.FieldCodes(http.StatusUnprocessableEntity, "not_an_email"))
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
