package telegram

import "strings"

// Split cuts text into parts of at most max runes, preferring line boundaries.
// Joining the parts gives back text exactly.
func Split(text string, max int) []string {
	var parts []string
	r := []rune(text)
	for len(r) > max {
		cut := max
		if i := strings.LastIndex(string(r[:max]), "\n"); i >= 0 {
			if n := len([]rune(string(r[:max])[:i+1])); n > 0 {
				cut = n
			}
		}
		parts = append(parts, string(r[:cut]))
		r = r[cut:]
	}
	if len(r) > 0 || len(parts) == 0 {
		parts = append(parts, string(r))
	}
	return parts
}
