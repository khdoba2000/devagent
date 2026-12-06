package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func setRequired(t *testing.T) {
	t.Setenv("TELEGRAM_BOT_TOKEN", "tok")
	t.Setenv("OWNER_TELEGRAM_ID", "42")
	t.Setenv("GROUP_CHAT_ID", "-100123")
	t.Setenv("SUPERPOWERS_PLUGIN_DIR", "/plugins/sp")
	t.Setenv("DATA_DIR", "")
	t.Setenv("HOME", "/home/me")
}

func TestLoadDefaults(t *testing.T) {
	setRequired(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.OwnerID != 42 || c.GroupChatID != -100123 {
		t.Fatalf("ids: %d %d", c.OwnerID, c.GroupChatID)
	}
	var keys []string
	for _, r := range c.Repos {
		keys = append(keys, r.Key)
	}
	if !reflect.DeepEqual(keys, []string{"backend", "web", "mobile", "devagent"}) {
		t.Fatalf("keys %v", keys)
	}
	d, _ := c.Repo("devagent")
	if d.Base != "main" || d.Host != "github" || d.Path != "/home/me/go/src/gitlab.com/barbertop/devagent" ||
		!reflect.DeepEqual(d.Checks, [][]string{{"go", "vet", "./..."}, {"go", "test", "-count=1", "./..."}}) {
		t.Fatalf("devagent %+v", d)
	}
	b, _ := c.Repo("backend")
	if b.Base != "main" || b.Host != "gitlab" {
		t.Fatalf("backend %+v", b)
	}
	w, _ := c.Repo("web")
	want := [][]string{{"npm", "run", "lint"}, {"npm", "run", "test", "--", "--run"}, {"npm", "run", "build"}}
	if !reflect.DeepEqual(w.Checks, want) || w.Host != "github" || w.Base != "main" {
		t.Fatalf("web %+v", w)
	}
	if !reflect.DeepEqual(w.CopyFiles, []string{".env"}) {
		t.Fatalf("web copy %v", w.CopyFiles)
	}
	m, _ := c.Repo("mobile")
	if !reflect.DeepEqual(m.CopyFiles, []string{".fvmrc"}) || !reflect.DeepEqual(m.Checks, [][]string{{"fvm", "flutter", "analyze", "--no-fatal-infos"}}) {
		t.Fatalf("mobile %+v", m)
	}
	if c.Limits.MaxConcurrent != 2 || c.Limits.FixAttempts != 3 || c.Limits.PollEvery != 15*time.Minute {
		t.Fatalf("limits %+v", c.Limits)
	}
	if c.Limits.DocTimeout != 30*time.Minute || c.Limits.ImplTimeout != 90*time.Minute || c.Limits.DocTurns != 80 || c.Limits.ImplTurns != 400 {
		t.Fatalf("limits %+v", c.Limits)
	}
	if c.DataDir != filepath.Join("/home/me", ".devagent") {
		t.Fatalf("datadir %s", c.DataDir)
	}
	if c.ClaudeBin != "claude" {
		t.Fatalf("bin %s", c.ClaudeBin)
	}
	if _, ok := c.Repo("ios"); ok {
		t.Fatal("unexpected repo")
	}
}

func TestLoadPathOverride(t *testing.T) {
	setRequired(t)
	t.Setenv("WEB_PATH", "/x/web")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	w, _ := c.Repo("web")
	if w.Path != "/x/web" {
		t.Fatal(w.Path)
	}
}

func TestLoadMissingToken(t *testing.T) {
	setRequired(t)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "TELEGRAM_BOT_TOKEN") {
		t.Fatalf("err %v", err)
	}
}

// Review finding: a relative DATA_DIR would make every absolute Edit(//...) rule wrong.
func TestDataDirMadeAbsolute(t *testing.T) {
	setRequired(t)
	t.Setenv("DATA_DIR", "data")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(c.DataDir) || filepath.Base(c.DataDir) != "data" {
		t.Fatalf("datadir %q", c.DataDir)
	}
}

func TestAPKWorkflow(t *testing.T) {
	setRequired(t)
	t.Setenv("MOBILE_APK_WORKFLOW", "")
	os.Unsetenv("MOBILE_APK_WORKFLOW") // t.Setenv restores it afterwards
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	m, _ := c.Repo("mobile")
	if m.APKWorkflow != "android-apk.yml" || c.Limits.APKTimeout != 45*time.Minute {
		t.Fatalf("default %q %v", m.APKWorkflow, c.Limits.APKTimeout)
	}
	for _, k := range []string{"backend", "web", "devagent"} {
		if r, _ := c.Repo(k); r.APKWorkflow != "" {
			t.Fatalf("%s has an APK workflow", k)
		}
	}
	t.Setenv("MOBILE_APK_WORKFLOW", "") // set but empty turns the offer off
	if c, err = Load(); err != nil {
		t.Fatal(err)
	}
	if m, _ = c.Repo("mobile"); m.APKWorkflow != "" {
		t.Fatalf("not disabled: %q", m.APKWorkflow)
	}
}

// Paths in .env are often written with ~, which godotenv does not expand.
func TestTildeExpanded(t *testing.T) {
	setRequired(t)
	t.Setenv("BACKEND_PATH", "~/src/monolith")
	t.Setenv("DATA_DIR", "~/.devagent")
	t.Setenv("SUPERPOWERS_PLUGIN_DIR", "~/plugins/sp")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := c.Repo("backend")
	if b.Path != "/home/me/src/monolith" || c.DataDir != "/home/me/.devagent" || c.SuperpowersDir != "/home/me/plugins/sp" {
		t.Fatalf("%s %s %s", b.Path, c.DataDir, c.SuperpowersDir)
	}
}
