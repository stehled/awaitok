package catalog

import (
	"strconv"
	"strings"
)

// A missing final object property may be filled. Never synthesize parents
// or append array elements, which would change a different pointer.
func FieldAt(payload map[string]any, path string) (any, bool, func(any)) {
	var node any = payload
	var exists bool
	var set func(any)
	unescape := strings.NewReplacer("~1", "/", "~0", "~")
	for token := range strings.SplitSeq(path[1:], "/") {
		switch parent := node.(type) {
		case map[string]any:
			key := unescape.Replace(token)
			node, exists = parent[key]
			set = func(value any) { parent[key] = value }
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(parent) {
				return nil, false, nil
			}
			node, exists = parent[index], true
			set = func(value any) { parent[index] = value }
		default:
			return nil, false, nil
		}
	}
	return node, exists, set
}
