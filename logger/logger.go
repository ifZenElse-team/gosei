// Package logger builds the *slog.Logger used across a gosei application.
//
// On top of the standard handlers it adds two things:
//
//   - correlation fields taken from the context (request_id, trace_id,
//     user_id) are attached to every record, always at the top level, even
//     after WithGroup — so records stay searchable by them;
//   - values under sensitive keys (authorization, password, token, …) are
//     masked, including when the value is a group.
//
// The logger is passed explicitly; the package never touches slog.Default.
package logger

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Format selects the output encoding.
type Format string

const (
	FormatJSON Format = "json"
	FormatText Format = "text"
)

// UnmarshalText lets Format be loaded by the config package.
func (f *Format) UnmarshalText(text []byte) error {
	switch strings.ToLower(strings.TrimSpace(string(text))) {
	case "json", "":
		*f = FormatJSON
	case "text":
		*f = FormatText
	default:
		return fmt.Errorf("unknown log format %q (want json or text)", text)
	}
	return nil
}

// timeLayout is ISO 8601 with an explicit offset and millisecond precision.
const timeLayout = "2006-01-02T15:04:05.000-07:00"

// MaskedValue replaces the value of a sensitive attribute.
const MaskedValue = "***"

// Config describes a logger.
type Config struct {
	// Service and Env are added to every record when non-empty.
	Service string
	Env     string
	Level   slog.Leveler
	Format  Format
	// Output defaults to os.Stdout.
	Output io.Writer
	// SensitiveKeys extends the built-in list of masked keys
	// (case-insensitive).
	SensitiveKeys []string
}

// New returns a logger for cfg.
func New(cfg Config) *slog.Logger {
	if cfg.Output == nil {
		cfg.Output = os.Stdout
	}
	if cfg.Level == nil {
		cfg.Level = slog.LevelInfo
	}

	sensitive := defaultSensitive
	if len(cfg.SensitiveKeys) > 0 {
		sensitive = make(keySet, len(defaultSensitive)+len(cfg.SensitiveKeys))
		for k := range defaultSensitive {
			sensitive[k] = struct{}{}
		}
		for _, k := range cfg.SensitiveKeys {
			sensitive[strings.ToLower(k)] = struct{}{}
		}
	}

	opts := &slog.HandlerOptions{
		Level: cfg.Level,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
				return slog.String(slog.TimeKey, a.Value.Time().Format(timeLayout))
			}
			return a
		},
	}

	var base slog.Handler
	if cfg.Format == FormatText {
		base = slog.NewTextHandler(cfg.Output, opts)
	} else {
		base = slog.NewJSONHandler(cfg.Output, opts)
	}

	log := slog.New(&handler{root: base, h: base, sensitive: sensitive})
	if cfg.Service != "" {
		log = log.With(slog.String("service", cfg.Service))
	}
	if cfg.Env != "" {
		log = log.With(slog.String("env", cfg.Env))
	}
	return log
}

// Discard returns a logger that drops everything. Handy in tests.
func Discard() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// handler adds correlation fields from the context and masks sensitive
// attributes.
//
// Correlation fields must stay at the top level of the record. slog nests
// everything added after WithGroup, so the handler remembers the chain of
// WithAttrs/WithGroup calls (ops) and, when the chain contains a group,
// replays it on top of the context fields. Without groups the fields are
// simply appended to the record.
type handler struct {
	root      slog.Handler // base handler without WithAttrs/WithGroup
	ops       []op         // WithAttrs/WithGroup calls in order
	h         slog.Handler // root with ops applied
	hasGroup  bool
	sensitive keySet
}

type op struct {
	group string
	attrs []slog.Attr
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.h.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	masked := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		masked.AddAttrs(h.mask(a))
		return true
	})

	ctxAttrs := contextAttrs(ctx)
	if len(ctxAttrs) == 0 {
		return h.h.Handle(ctx, masked)
	}
	if !h.hasGroup {
		masked.AddAttrs(ctxAttrs...)
		return h.h.Handle(ctx, masked)
	}
	out := h.root.WithAttrs(ctxAttrs)
	for _, o := range h.ops {
		if o.group != "" {
			out = out.WithGroup(o.group)
		} else {
			out = out.WithAttrs(o.attrs)
		}
	}
	return out.Handle(ctx, masked)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	masked := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		masked[i] = h.mask(a)
	}
	return h.with(op{attrs: masked}, h.h.WithAttrs(masked))
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return h.with(op{group: name}, h.h.WithGroup(name))
}

func (h *handler) with(o op, next slog.Handler) *handler {
	ops := make([]op, len(h.ops), len(h.ops)+1)
	copy(ops, h.ops)
	return &handler{
		root:      h.root,
		ops:       append(ops, o),
		h:         next,
		hasGroup:  h.hasGroup || o.group != "",
		sensitive: h.sensitive,
	}
}

// mask replaces a sensitive attribute as a whole and walks into groups:
// slog does not call ReplaceAttr for group attributes themselves, so
// slog.Group("authorization", …) would otherwise leak.
func (h *handler) mask(a slog.Attr) slog.Attr {
	if h.sensitive.has(a.Key) {
		return slog.String(a.Key, MaskedValue)
	}
	v := a.Value.Resolve()
	if v.Kind() != slog.KindGroup {
		return a
	}
	members := v.Group()
	masked := make([]slog.Attr, len(members))
	for i, m := range members {
		masked[i] = h.mask(m)
	}
	return slog.Attr{Key: a.Key, Value: slog.GroupValue(masked...)}
}

type keySet map[string]struct{}

func (s keySet) has(key string) bool {
	_, ok := s[strings.ToLower(key)]
	return ok
}

var defaultSensitive = keySet{
	"authorization": {},
	"password":      {},
	"token":         {},
	"access_token":  {},
	"refresh_token": {},
	"api_key":       {},
	"apikey":        {},
	"secret":        {},
	"set-cookie":    {},
	"cookie":        {},
	"x-api-key":     {},
}

// IsSensitiveKey reports whether key (case-insensitive) is in the built-in
// list of masked keys.
func IsSensitiveKey(key string) bool {
	return defaultSensitive.has(key)
}
