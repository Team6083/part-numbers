package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"
)

func TestLog(t *testing.T) {
	var buf bytes.Buffer
	a := New(slog.New(slog.NewJSONHandler(&buf, nil)))
	a.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	a.Log(context.Background(), Entry{Actor: "u1", Action: "item.rename", ObjectType: "item", ObjectID: "i1",
		Changes: []Change{{Field: "name", From: "a", To: "b"}, {Field: "description", From: nil, To: "x"}}})

	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["msg"] != "audit" || m["actor"] != "u1" || m["action"] != "item.rename" || m["objectType"] != "item" ||
		m["objectId"] != "i1" || m["at"] != "2026-01-02T03:04:05Z" {
		t.Fatalf("%v", m)
	}
	ch := m["changes"].([]any)
	if len(ch) != 2 || ch[0].(map[string]any)["to"] != "b" || ch[1].(map[string]any)["from"] != nil {
		t.Fatalf("changes = %v", ch)
	}

	buf.Reset()
	a.Log(context.Background(), Entry{Actor: "u", Action: "x", ObjectType: "o", ObjectID: "1"})
	if bytes.Contains(buf.Bytes(), []byte("changes")) {
		t.Fatal("empty changes emitted")
	}
}
