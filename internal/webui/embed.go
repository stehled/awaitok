// Package webui renders the built-in review UI for both serve and demo.
package webui

import "embed"

//go:embed templates/*/*.html assets/css/*.css assets/js/*.js assets/*.svg assets/*.png
var resources embed.FS
