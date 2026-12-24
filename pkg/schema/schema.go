// Package schema provides the exact offline JSON Schemas shipped with AwaitOK.
package schema

import (
	"embed"
	"io/fs"
)

//go:embed deployment-v1.json contract-v1.json notification-v1.json rule-test-v1.json manifest-v1.json
var files embed.FS

// Read returns the current schema for deployment, contract, notification, rule-test or manifest.
func Read(kind string) ([]byte, error) {
	switch kind {
	case "deployment", "contract", "notification", "manifest", "rule-test":
		return files.ReadFile(kind + "-v1.json")
	default:
		return nil, fs.ErrNotExist
	}
}
