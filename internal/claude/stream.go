package claude

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Result is the outcome of one run.
type Result struct {
	SessionID string
	Text      string // final text; on CLI errors, the plain-text error lines
	IsError   bool
	Turns     int    // distinct assistant message ids
	Reason    string // "", "timeout", "max_turns", "cancelled", "exit"
}

// Progress receives a short line per tool use, e.g. "Edit /t/T1/backend/x.go".
type Progress func(line string)

type event struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	IsError   bool   `json:"is_error"`
	Result    string `json:"result"`
	Message   struct {
		ID      string `json:"id"`
		Content []struct {
			Type  string                     `json:"type"`
			Name  string                     `json:"name"`
			Input map[string]json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
}

// ParseStream reads stream-json output until EOF.
func ParseStream(r io.Reader, onProgress Progress) (Result, error) {
	return parse(r, onProgress, nil)
}

func parse(r io.Reader, onProgress Progress, onTurn func(n int)) (Result, error) {
	var (
		res     Result
		plain   []string
		seen    = map[string]bool{}
		gotDone bool
	)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 64*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var e event
		if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &e) != nil {
			if s := strings.TrimSpace(string(line)); s != "" {
				plain = append(plain, s)
			}
			continue
		}
		if e.SessionID != "" {
			res.SessionID = e.SessionID
		}
		switch e.Type {
		case "assistant":
			if id := e.Message.ID; id != "" && !seen[id] {
				seen[id] = true
				res.Turns++
				if onTurn != nil {
					onTurn(res.Turns)
				}
			}
			for _, c := range e.Message.Content {
				if c.Type == "tool_use" && onProgress != nil {
					onProgress(describe(c.Name, c.Input))
				}
			}
		case "result":
			gotDone = true
			res.IsError = e.IsError
			res.Text = e.Result
		}
	}
	if err := sc.Err(); err != nil {
		return res, err
	}
	if res.Text == "" && len(plain) > 0 {
		res.Text = strings.Join(plain, "\n")
	}
	if !gotDone {
		res.IsError = true
		if res.Text == "" {
			res.Text = "claude exited without a result"
		}
	}
	return res, nil
}

func describe(tool string, in map[string]json.RawMessage) string {
	for _, k := range []string{"file_path", "command", "pattern", "path", "skill", "description"} {
		if raw, ok := in[k]; ok {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				if len(s) > 120 {
					s = s[:120] + "…"
				}
				return fmt.Sprintf("%s %s", tool, s)
			}
		}
	}
	return tool
}
