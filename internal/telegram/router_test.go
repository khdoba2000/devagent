package telegram

import (
	"strings"
	"testing"
	"unicode/utf8"
)

const owner, group = int64(42), int64(-100777)

func TestRoute(t *testing.T) {
	cases := []struct {
		name string
		u    Update
		ok   bool
		want Command
	}{
		{"stranger", Update{UserID: 7, ChatID: group, Text: "/new x"}, false, Command{}},
		{"owner other chat", Update{UserID: owner, ChatID: 5, Text: "/new x"}, false, Command{}},
		{"new", Update{UserID: owner, ChatID: group, Text: "/new fix login\nmore"}, true, Command{Kind: "new", Arg: "fix login\nmore"}},
		{"new with bot name", Update{UserID: owner, ChatID: group, Text: "/new@devagent_bot x"}, true, Command{Kind: "new", Arg: "x"}},
		{"new without text", Update{UserID: owner, ChatID: group, Text: "/new"}, true, Command{Kind: "usage"}},
		{"tasks", Update{UserID: owner, ChatID: group, Text: "/tasks"}, true, Command{Kind: "tasks"}},
		{"status general", Update{UserID: owner, ChatID: group, Text: "/status"}, true, Command{Kind: "status"}},
		{"chatter in general", Update{UserID: owner, ChatID: group, Text: "hello"}, true, Command{Kind: "usage"}},
		{"topic message", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "answer"}, true, Command{Kind: "message", ThreadID: 55, Arg: "answer"}},
		{"topic cancel", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "/cancel"}, true, Command{Kind: "cancel", ThreadID: 55}},
		{"topic done", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "/done@devagent_bot"}, true, Command{Kind: "done", ThreadID: 55}},
		{"topic status", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "/status"}, true, Command{Kind: "status", ThreadID: 55}},
		{"new inside topic", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "/new x"}, true, Command{Kind: "usage", ThreadID: 55}},
		{"topic apk", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "/apk"}, true, Command{Kind: "apk", ThreadID: 55}},
		{"apk in general", Update{UserID: owner, ChatID: group, Text: "/apk"}, true, Command{Kind: "usage"}},
		{"release in general", Update{UserID: owner, ChatID: group, Text: "/release"}, true, Command{Kind: "release"}},
		{"topic release", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "/release@devagent_bot"}, true, Command{Kind: "release", ThreadID: 55}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := Route(c.u, owner, group)
			if ok != c.ok || (ok && got != c.want) {
				t.Fatalf("got %+v %v, want %+v %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestRouteCallback(t *testing.T) {
	cases := []struct {
		name string
		u    Update
		ok   bool
		kind string
	}{
		{"owner taps apk", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "apk"}, true, "apk"},
		{"owner taps release", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "release"}, true, "release"},
		{"stranger", Update{UserID: 7, ChatID: group, ThreadID: 55, Text: "apk"}, false, ""},
		{"stranger release", Update{UserID: 7, ChatID: group, ThreadID: 55, Text: "release"}, false, ""},
		{"other chat", Update{UserID: owner, ChatID: 5, ThreadID: 55, Text: "apk"}, false, ""},
		{"general", Update{UserID: owner, ChatID: group, Text: "apk"}, false, ""},
		{"unknown button", Update{UserID: owner, ChatID: group, ThreadID: 55, Text: "rm -rf"}, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := RouteCallback(c.u, owner, group)
			if ok != c.ok || (ok && got != (Command{Kind: c.kind, ThreadID: 55})) {
				t.Fatalf("got %+v %v", got, ok)
			}
		})
	}
}

func TestSplit(t *testing.T) {
	var b strings.Builder
	for b.Len() < 9000 {
		b.WriteString("a line of agent output that goes on for a while\n")
	}
	in := b.String()
	parts := Split(in, 4000)
	if len(parts) != 3 {
		t.Fatalf("parts %d", len(parts))
	}
	for _, p := range parts {
		if len(p) > 4000 {
			t.Fatalf("part too long: %d", len(p))
		}
		if !strings.HasSuffix(p, "\n") && p != parts[len(parts)-1] {
			t.Fatal("split mid-line")
		}
	}
	if strings.Join(parts, "") != in {
		t.Fatal("content lost")
	}
	long := strings.Repeat("x", 5000)
	parts = Split(long, 4000)
	if len(parts) != 2 || strings.Join(parts, "") != long {
		t.Fatalf("hard split %d", len(parts))
	}
	cyr := strings.Repeat("ж", 3000) // 2 bytes each; limit is in UTF-16 units / runes, never split a rune
	for _, p := range Split(cyr, 4000) {
		if !utf8Valid(p) {
			t.Fatal("split inside a rune")
		}
	}
	if got := Split("short", 4000); len(got) != 1 || got[0] != "short" {
		t.Fatalf("%v", got)
	}
}

func utf8Valid(s string) bool { return utf8.ValidString(s) }

// Review finding: a whitespace-only part makes Telegram reject it and drops the rest.
func TestSplitNeverProducesBlankParts(t *testing.T) {
	in := strings.Repeat("y", 3999) + "\n\n" + strings.Repeat("x", 5000)
	parts := Split(in, 4000)
	for i, p := range parts {
		if strings.TrimSpace(p) == "" {
			t.Fatalf("part %d is blank", i)
		}
		if len([]rune(p)) > 4000 {
			t.Fatalf("part %d too long", i)
		}
	}
	if strings.Join(parts, "") != in {
		t.Fatal("content lost")
	}
}

// Review finding 3: updates must be handled one at a time, in order.
func TestSettingsAreSynchronous(t *testing.T) {
	if !settings("tok").Synchronous {
		t.Fatal("telebot must process updates in order")
	}
}
