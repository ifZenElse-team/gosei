package web

import (
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// anyMedia is the media type Huma gives a part without a contentType tag:
// every file is accepted.
const anyMedia = "application/octet-stream"

// acceptedMedia are the media types a file of a part must be declared as,
// for a part whose list Huma does not enforce: with text/plain or
// application/octet-stream anywhere in the list, it accepts every file.
// They are nil for a part Huma checks, and for one that accepts anything.
func acceptedMedia(e *huma.Encoding) []string {
	if e == nil || strings.TrimSpace(e.ContentType) == anyMedia {
		return nil
	}
	list := strings.Split(e.ContentType, ",")
	open := false
	for i, m := range list {
		list[i] = strings.ToLower(strings.TrimSpace(m))
		open = open || list[i] == "text/plain" || list[i] == anyMedia
	}
	if !open {
		return nil
	}
	return list
}

// uploadChecks are the parts of the multipart form of an operation whose
// files checkUploads checks: the parts that are files, with their lists.
func uploadChecks(media *huma.MediaType) map[string][]string {
	if media == nil || media.Schema == nil {
		return nil
	}
	checks := map[string][]string{}
	for part, e := range media.Encoding {
		p := media.Schema.Properties[part]
		if p != nil && p.Type == huma.TypeArray {
			p = p.Items
		}
		if p == nil || p.Format != "binary" {
			continue // a value
		}
		if list := acceptedMedia(e); list != nil {
			checks[part] = list
		}
	}
	return checks
}

// checkUploads reports the files whose declared media type is not in the
// list of their part. Like Huma it takes a file without a declared type for
// what its first bytes look like.
func checkUploads(form *multipart.Form, checks map[string][]string) []error {
	var errs []error
	for part, accepted := range checks {
		for _, fh := range form.File[part] {
			if got := declaredMedia(fh); !accepts(accepted, got) {
				errs = append(errs, &huma.ErrorDetail{Location: "body." + part, Value: got, Message: wrongMediaType(got, accepted)})
			}
		}
	}
	return errs
}

func declaredMedia(fh *multipart.FileHeader) string {
	declared := fh.Header.Get("Content-Type")
	if declared == "" {
		f, err := fh.Open()
		if err != nil {
			return ""
		}
		defer func() { _ = f.Close() }()
		head := make([]byte, 512)
		n, _ := f.Read(head)
		declared = http.DetectContentType(head[:n])
	}
	if mt, _, err := mime.ParseMediaType(declared); err == nil {
		return mt
	}
	return declared
}

// accepts reports whether a list has the media type, exactly or by a
// wildcard of its subtypes ("image/*").
func accepts(list []string, media string) bool {
	for _, m := range list {
		if m == media {
			return true
		}
		if kind, ok := strings.CutSuffix(m, "*"); ok && strings.HasSuffix(kind, "/") && strings.HasPrefix(media, kind) {
			return true
		}
	}
	return false
}
