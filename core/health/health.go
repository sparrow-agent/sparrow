package health

import "github.com/sparrow-agent/sparrow-agent/session"

// Info summarizes the sparrow/core wiring against the sparrow-agent SDK.
type Info struct {
	Module               string
	SessionSchemaVersion int
}

// Check returns baseline metadata proving core/ compiles against the public
// sparrow-agent SDK without depending on MyGo.
func Check() Info {
	return Info{
		Module:               "github.com/sparrow-agent/sparrow",
		SessionSchemaVersion: session.SchemaVersion,
	}
}
