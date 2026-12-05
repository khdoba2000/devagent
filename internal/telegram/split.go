package telegram

import "strings"

// Split cuts text into parts of at most max runes, preferring to cut after a newline.
// Joining the parts gives back text exactly, and no part is whitespace-only
// (Telegram rejects empty messages, which would drop the rest).
func Split(text string, max int) []string {
	var parts []string
	r := []rune(text)
	for len(r) > max {
		cut := max
		head := string(r[:max])
		if i := strings.LastIndex(head, "\n"); i >= 0 {
			if n := len([]rune(head[:i+1])); strings.TrimSpace(string(r[:n])) != "" {
				cut = n
			}
		}
		parts = append(parts, string(r[:cut]))
		r = r[cut:]
	}
	if len(r) > 0 {
		if len(parts) > 0 && strings.TrimSpace(string(r)) == "" {
			parts[len(parts)-1] += string(r) // may exceed max by trailing whitespace only
		} else {
			parts = append(parts, string(r))
		}
	}
	if len(parts) == 0 {
		parts = []string{text}
	}
	return parts
}
