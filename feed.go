// Package sparrow exposes the build's update location to the desktop client.
package sparrow

import (
	_ "embed"
	"encoding/json"
)

//go:embed mygo.json
var config []byte

// UpdateLocation keeps the isolated rehearsal and GitHub builds on their
// respective feeds. MyGo embeds and enforces the signing key independently.
func UpdateLocation() (github, base string) {
	var c struct{ Updates struct{ GitHub, URL string } }
	if err := json.Unmarshal(config, &c); err != nil {
		panic(err)
	}
	return c.Updates.GitHub, c.Updates.URL
}
