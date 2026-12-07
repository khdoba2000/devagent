// Package config loads devagent settings from the environment.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Repo is one code repository the agent may work on.
type Repo struct {
	Key       string // backend | web | mobile | devagent; also the worktree dir name
	Path      string // the owner's normal checkout
	Base      string // branch worktrees start from and MRs/PRs target
	Host      string // gitlab | github
	Checks    [][]string
	Setup     [][]string
	CopyFiles []string // untracked files copied from the checkout into worktrees
	// APKWorkflow is the GitHub Actions workflow file that builds a test APK of a branch
	// (mobile only). Empty: devagent doesn't offer test APKs.
	APKWorkflow string
	// ReleaseWorkflows are the GitHub Actions workflow files a release tag starts, one per store
	// (mobile only). Empty: devagent doesn't offer store releases.
	ReleaseWorkflows []string
}

// Limits bounds what agent runs may consume.
type Limits struct {
	MaxConcurrent int
	DocTimeout    time.Duration
	ImplTimeout   time.Duration
	DocTurns      int
	ImplTurns     int
	FixAttempts   int
	PollEvery     time.Duration
	APKTimeout    time.Duration // a test APK build, from start to file in hand
	ReleaseWatch  time.Duration // how long store workflows are watched after tagging
	ReleasePoll   time.Duration // how often an active release is checked; 0: only on PollEvery
}

// APKShare says where test APKs too big for Telegram are uploaded (see package apkshare).
// An empty Bucket means they are not uploaded.
type APKShare struct {
	Bucket    string
	Region    string
	Endpoint  string
	AccessKey string
	SecretKey string
	TTL       time.Duration
}

// Config is the whole runtime configuration.
type Config struct {
	BotToken       string
	OwnerID        int64
	GroupChatID    int64
	DataDir        string
	AgentSettings  string
	SuperpowersDir string
	ClaudeBin      string
	Repos          []Repo
	Limits         Limits
	APKShare       APKShare
}

// apkShareSecrets are removed from the process environment once read: agent runs inherit the
// bot's environment, and they must never see these.
var apkShareSecrets = []string{"APK_S3_ACCESS_KEY_ID", "APK_S3_SECRET_ACCESS_KEY"}

// Load reads configuration from the environment, loading .env first if present.
func Load() (Config, error) {
	_ = godotenv.Load()
	home := os.Getenv("HOME")
	src := filepath.Join(home, "go", "src", "gitlab.com", "barbertop")

	c := Config{
		BotToken:       os.Getenv("TELEGRAM_BOT_TOKEN"),
		DataDir:        envOr("DATA_DIR", filepath.Join(home, ".devagent")),
		AgentSettings:  envOr("AGENT_SETTINGS", "agent-settings.json"),
		SuperpowersDir: envOr("SUPERPOWERS_PLUGIN_DIR", ""),
		ClaudeBin:      envOr("CLAUDE_BIN", "claude"),
		Limits: Limits{
			MaxConcurrent: 2,
			DocTimeout:    30 * time.Minute,
			ImplTimeout:   90 * time.Minute,
			DocTurns:      80,
			ImplTurns:     400,
			FixAttempts:   3,
			PollEvery:     15 * time.Minute,
			APKTimeout:    45 * time.Minute,
			ReleaseWatch:  2 * time.Hour,
			ReleasePoll:   time.Minute,
		},
		Repos: []Repo{
			{
				Key: "backend", Path: envOr("BACKEND_PATH", filepath.Join(src, "monolith")),
				Base: "main", Host: "gitlab",
				Checks: [][]string{{"make", "unit-tests"}},
			},
			{
				Key: "web", Path: envOr("WEB_PATH", filepath.Join(src, "topmaster-web")),
				Base: "main", Host: "github",
				Checks:    [][]string{{"npm", "run", "lint"}, {"npm", "run", "test", "--", "--run"}, {"npm", "run", "build"}},
				Setup:     [][]string{{"npm", "ci"}},
				CopyFiles: []string{".env"},
			},
			{
				Key: "mobile", Path: envOr("MOBILE_PATH", filepath.Join(src, "topmaster_mobile")),
				Base: "main", Host: "github",
				Checks:           [][]string{{"fvm", "flutter", "analyze", "--no-fatal-infos"}},
				Setup:            [][]string{{"fvm", "flutter", "pub", "get"}},
				CopyFiles:        []string{".fvmrc"},
				APKWorkflow:      envDefault("MOBILE_APK_WORKFLOW", "android-apk.yml"),
				ReleaseWorkflows: list(envDefault("MOBILE_RELEASE_WORKFLOWS", "ios-release.yml,android-release.yml")),
			},
			{
				// devagent itself. A change takes effect only after the owner merges it and restarts the bot.
				Key: "devagent", Path: envOr("DEVAGENT_PATH", filepath.Join(src, "devagent")),
				Base: "main", Host: "github",
				Checks: [][]string{{"go", "vet", "./..."}, {"go", "test", "-count=1", "./..."}},
			},
		},
	}
	c.APKShare = APKShare{
		Bucket:    strings.TrimSpace(os.Getenv("APK_S3_BUCKET")),
		Region:    strings.TrimSpace(os.Getenv("APK_S3_REGION")),
		Endpoint:  strings.TrimSpace(os.Getenv("APK_S3_ENDPOINT")),
		AccessKey: strings.TrimSpace(os.Getenv("APK_S3_ACCESS_KEY_ID")),
		SecretKey: strings.TrimSpace(os.Getenv("APK_S3_SECRET_ACCESS_KEY")),
		TTL:       7 * 24 * time.Hour,
	}
	for _, k := range apkShareSecrets {
		_ = os.Unsetenv(k)
	}
	if v := strings.TrimSpace(os.Getenv("APK_LINK_TTL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return c, fmt.Errorf("APK_LINK_TTL: want a duration like 168h, got %q", v)
		}
		c.APKShare.TTL = d
	}
	// Both must be absolute: claude runs with the task dir as cwd, and permission rules use absolute paths.
	for _, p := range []*string{&c.AgentSettings, &c.DataDir} {
		if abs, err := filepath.Abs(*p); err == nil {
			*p = abs
		}
	}
	if c.BotToken == "" {
		return c, fmt.Errorf("TELEGRAM_BOT_TOKEN is required")
	}
	var err error
	if c.OwnerID, err = envInt("OWNER_TELEGRAM_ID"); err != nil {
		return c, err
	}
	if c.GroupChatID, err = envInt("GROUP_CHAT_ID"); err != nil {
		return c, err
	}
	if c.SuperpowersDir == "" {
		return c, fmt.Errorf("SUPERPOWERS_PLUGIN_DIR is required")
	}
	return c, nil
}

// Repo returns the repo with the given key.
func (c Config) Repo(key string) (Repo, bool) {
	for _, r := range c.Repos {
		if r.Key == key {
			return r, true
		}
	}
	return Repo{}, false
}

// envOr returns the variable (with a leading ~ expanded to $HOME) or def.
func envOr(k, def string) string {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	if v == "~" || strings.HasPrefix(v, "~/") {
		v = filepath.Join(os.Getenv("HOME"), v[1:])
	}
	return v
}

// envDefault returns the variable if it is set (even to ""), else def.
func envDefault(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return strings.TrimSpace(v)
	}
	return def
}

// list splits a comma-separated value, dropping blanks.
func list(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func envInt(k string) (int64, error) {
	v := os.Getenv(k)
	if v == "" {
		return 0, fmt.Errorf("%s is required", k)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", k, err)
	}
	return n, nil
}
