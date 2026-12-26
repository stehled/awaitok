package webui

// Graph groups steps by the longest path from a root. Columns describe
// dependencies, not barriers. A step waits only for its own parents.
func (w WorkflowPage) Graph() [][]WorkflowStepPage {
	var layers [][]WorkflowStepPage
	levels := make(map[string]int, len(w.Steps))
	for len(levels) < len(w.Steps) {
		before := len(levels)
	steps:
		for _, step := range w.Steps {
			if _, ok := levels[step.Name]; ok {
				continue
			}
			level := 0
			for _, parent := range step.Depends {
				n, ok := levels[parent]
				if !ok {
					continue steps
				}
				level = max(level, n+1)
			}
			if level == len(layers) {
				layers = append(layers, nil)
			}
			levels[step.Name] = level
			layers[level] = append(layers[level], step)
		}
		if len(levels) == before {
			return nil
		}
	}
	return layers
}
