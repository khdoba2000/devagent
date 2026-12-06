// Package telegram is the chat side of devagent: a private forum supergroup, one topic per task.
package telegram

import "strings"

// Update is the part of an incoming message the router needs.
type Update struct {
	UserID   int64
	ChatID   int64
	ThreadID int // 0 in the General topic
	Text     string
}

// Command is what the owner asked for. Kind: new, message, status, tasks, cancel, done, apk, release, usage.
type Command struct {
	Kind     string
	ThreadID int
	Arg      string
}

// Route decides what an update means. false: not from the owner in the task group; ignore it silently.
func Route(u Update, ownerID, groupID int64) (Command, bool) {
	if u.UserID != ownerID || u.ChatID != groupID {
		return Command{}, false
	}
	text := strings.TrimSpace(u.Text)
	cmd, arg := "", text
	if strings.HasPrefix(text, "/") {
		word := text
		if i := strings.IndexAny(text, " \n"); i >= 0 {
			word, arg = text[:i], strings.TrimSpace(text[i+1:])
		} else {
			arg = ""
		}
		cmd = strings.TrimPrefix(word, "/")
		if i := strings.IndexByte(cmd, '@'); i >= 0 {
			cmd = cmd[:i]
		}
	}
	c := Command{ThreadID: u.ThreadID}
	if u.ThreadID == 0 {
		switch cmd {
		case "new":
			if arg == "" {
				c.Kind = "usage"
			} else {
				c.Kind, c.Arg = "new", arg
			}
		case "tasks", "status", "release":
			c.Kind = cmd
		default:
			c.Kind = "usage"
		}
		return c, true
	}
	switch cmd {
	case "status", "cancel", "done", "apk", "release":
		c.Kind = cmd
	case "":
		c.Kind, c.Arg = "message", text
	default:
		c.Kind = "usage"
	}
	return c, true
}

// RouteCallback decides what an inline-button tap means. false: not from the owner in the
// task group, outside a task topic, or an unknown button; ignore it.
func RouteCallback(u Update, ownerID, groupID int64) (Command, bool) {
	if u.UserID != ownerID || u.ChatID != groupID || u.ThreadID == 0 {
		return Command{}, false
	}
	switch k := strings.TrimSpace(u.Text); k {
	case "apk", "release":
		return Command{Kind: k, ThreadID: u.ThreadID}, true
	}
	return Command{}, false
}
