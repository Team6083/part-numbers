// Package audit writes audit records as structured log lines using the field
// names fixed by the standard (section 5).
package audit

import (
	"context"
	"log/slog"
	"time"
)

// Change is one entry of the changes array. Creation has From == nil and
// deletion has To == nil. Nested fields use JSON paths; never put secret
// values here.
type Change struct {
	Field string `json:"field"`
	From  any    `json:"from"`
	To    any    `json:"to"`
}

// Entry is one audit record.
type Entry struct {
	Actor      string
	Action     string
	ObjectType string
	ObjectID   string
	Changes    []Change
}

// Logger emits audit records through slog with msg=audit.
type Logger struct {
	log *slog.Logger
	now func() time.Time
}

// New returns an audit logger writing to l.
func New(l *slog.Logger) *Logger { return &Logger{log: l, now: time.Now} }

// Log records e. The at field is the current UTC time in RFC 3339.
func (a *Logger) Log(ctx context.Context, e Entry) {
	attrs := []slog.Attr{
		slog.String("actor", e.Actor),
		slog.String("action", e.Action),
		slog.String("objectType", e.ObjectType),
		slog.String("objectId", e.ObjectID),
		slog.String("at", a.now().UTC().Format(time.RFC3339Nano)),
	}
	if len(e.Changes) > 0 {
		attrs = append(attrs, slog.Any("changes", e.Changes))
	}
	a.log.LogAttrs(ctx, slog.LevelInfo, "audit", attrs...)
}
