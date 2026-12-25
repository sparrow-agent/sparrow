package health

import (
	"testing"

	"github.com/sparrow-agent/sparrow-agent/session"
)

func TestCheck(t *testing.T) {
	info := Check()
	if info.Module != "github.com/sparrow-agent/sparrow" {
		t.Fatalf("unexpected module: %q", info.Module)
	}
	if info.SessionSchemaVersion != session.SchemaVersion || info.SessionSchemaVersion <= 0 {
		t.Fatalf("unexpected session schema version: %d (want %d)", info.SessionSchemaVersion, session.SchemaVersion)
	}
}
