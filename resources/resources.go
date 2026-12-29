// Package resources embeds native desktop assets from design/assets/brand.
package resources

import _ "embed"

//go:embed tray.png
var Tray []byte
