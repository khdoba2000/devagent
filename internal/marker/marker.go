// Package marker extracts the structured signals the agent puts at the end of its replies.
package marker

import (
	"encoding/json"
	"fmt"
	"regexp"
)

// Marker is the JSON inside a ```devagent fenced block.
type Marker struct {
	Ready         bool     `json:"ready"`
	AffectedRepos []string `json:"affected_repos"`
	Addendum      string   `json:"addendum"`
	APIChange     bool     `json:"api_change"`
}

var (
	blockRe    = regexp.MustCompile("(?s)```devagent[ \t]*\n(.*?)```")
	validRepos = map[string]bool{"backend": true, "web": true, "mobile": true, "devagent": true}
)

// Parse returns the last devagent block in finalText, or nil, nil when there is none.
func Parse(finalText string) (*Marker, error) {
	all := blockRe.FindAllStringSubmatch(finalText, -1)
	if len(all) == 0 {
		return nil, nil
	}
	var m Marker
	if err := json.Unmarshal([]byte(all[len(all)-1][1]), &m); err != nil {
		return nil, fmt.Errorf("devagent marker: %w", err)
	}
	for _, r := range m.AffectedRepos {
		if !validRepos[r] {
			return nil, fmt.Errorf("devagent marker: unknown repo %q", r)
		}
	}
	return &m, nil
}
