package logger_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/logger"
)

func newJSON(t *testing.T, cfg logger.Config) (*slog.Logger, func() map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	cfg.Output = &buf
	return logger.New(cfg), func() map[string]any {
		t.Helper()
		var rec map[string]any
		if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
			t.Fatalf("log output is not one JSON record: %v\n%s", err, buf.String())
		}
		return rec
	}
}

func TestServiceAndEnvAreAttached(t *testing.T) {
	log, read := newJSON(t, logger.Config{Service: "shop", Env: "dev"})
	log.Info("app.started")

	rec := read()
	if rec["service"] != "shop" || rec["env"] != "dev" || rec["msg"] != "app.started" {
		t.Fatalf("unexpected record: %v", rec)
	}
}

func TestContextFieldsStayAtTopLevelAfterWithGroup(t *testing.T) {
	log, read := newJSON(t, logger.Config{})
	ctx := logger.WithRequestID(context.Background(), "req-1")
	ctx = logger.WithTraceID(ctx, "trace-1")
	ctx = logger.WithUserID(ctx, "user-1")

	log.With("a", 1).WithGroup("order").With("b", 2).InfoContext(ctx, "order.created", "id", 7)

	rec := read()
	for key, want := range map[string]string{"request_id": "req-1", "trace_id": "trace-1", "user_id": "user-1"} {
		if rec[key] != want {
			t.Errorf("%s = %v, want %q at top level; record: %v", key, rec[key], want, rec)
		}
	}
	if rec["a"] != float64(1) {
		t.Errorf("attribute added before the group must stay at top level: %v", rec)
	}
	group, _ := rec["order"].(map[string]any)
	if group["b"] != float64(2) || group["id"] != float64(7) {
		t.Errorf("group attributes lost: %v", rec)
	}
	if _, leaked := group["request_id"]; leaked {
		t.Errorf("request_id must not be nested in the group: %v", rec)
	}
}

func TestSensitiveValuesAreMasked(t *testing.T) {
	log, read := newJSON(t, logger.Config{SensitiveKeys: []string{"Card_Number"}})

	log.With("Token", "t0").Info("auth.login",
		"password", "p4ss",
		"card_number", "4111",
		slog.Group("authorization", slog.String("bearer", "abc")),
		slog.Group("request", slog.String("cookie", "sid=1"), slog.String("path", "/x")),
	)

	rec := read()
	for _, key := range []string{"Token", "password", "card_number", "authorization"} {
		if rec[key] != logger.MaskedValue {
			t.Errorf("%s = %v, want masked", key, rec[key])
		}
	}
	req, _ := rec["request"].(map[string]any)
	if req["cookie"] != logger.MaskedValue || req["path"] != "/x" {
		t.Errorf("nested masking wrong: %v", req)
	}
}

func TestLevelAndTextFormat(t *testing.T) {
	var buf bytes.Buffer
	log := logger.New(logger.Config{Level: slog.LevelWarn, Format: logger.FormatText, Output: &buf})

	log.Info("hidden")
	log.Warn("shown")

	out := buf.String()
	if strings.Contains(out, "hidden") || !strings.Contains(out, "msg=shown") {
		t.Fatalf("unexpected output: %q", out)
	}
}

func TestFormatUnmarshalText(t *testing.T) {
	var f logger.Format
	if err := f.UnmarshalText([]byte(" TEXT ")); err != nil || f != logger.FormatText {
		t.Fatalf("got %q, %v", f, err)
	}
	if err := f.UnmarshalText([]byte("xml")); err == nil {
		t.Fatal("unknown format must be rejected")
	}
}

func TestNilContextDoesNotPanic(t *testing.T) {
	log, read := newJSON(t, logger.Config{})
	//lint:ignore SA1012 a nil context is exactly what is being tested
	log.Log(nil, slog.LevelInfo, "ok") //nolint:staticcheck
	if read()["msg"] != "ok" {
		t.Fatal("record lost")
	}
}
