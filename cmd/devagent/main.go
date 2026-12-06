// Command devagent is a Telegram bot that turns tasks into PRDs, specs and MRs/PRs with Claude Code.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"gitlab.com/barbertop/devagent/internal/apk"
	"gitlab.com/barbertop/devagent/internal/claude"
	"gitlab.com/barbertop/devagent/internal/config"
	"gitlab.com/barbertop/devagent/internal/engine"
	"gitlab.com/barbertop/devagent/internal/execx"
	"gitlab.com/barbertop/devagent/internal/lockfile"
	"gitlab.com/barbertop/devagent/internal/publish"
	"gitlab.com/barbertop/devagent/internal/store"
	"gitlab.com/barbertop/devagent/internal/telegram"
	"gitlab.com/barbertop/devagent/internal/workspace"
)

// engineAPI adapts the engine to what the bot needs.
type engineAPI struct{ *engine.Engine }

func (a engineAPI) NewTask(ctx context.Context, d string) (int, error) {
	t, err := a.Engine.NewTask(ctx, d)
	return t.ThreadID, err
}

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	release, err := lockfile.Acquire(filepath.Join(cfg.DataDir, "devagent.lock"))
	if err != nil {
		log.Fatal(err)
	}
	defer release()
	st, err := store.Open(filepath.Join(cfg.DataDir, "devagent.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()

	bot, err := telegram.New(cfg.BotToken, cfg.OwnerID, cfg.GroupChatID)
	if err != nil {
		log.Fatal(err)
	}
	ex := execx.OS{}
	eng := engine.New(engine.Deps{
		Store:  st,
		Claude: claude.NewCLI(cfg.ClaudeBin, cfg.AgentSettings, cfg.SuperpowersDir),
		WS:     workspace.New(cfg.DataDir, cfg.Repos, ex),
		Pub:    publish.New(ex),
		Notify: bot,
		APK:    apk.New(ex),
		Cfg:    cfg,
	})
	bot.SetEngine(engineAPI{eng})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	if err := eng.Resume(ctx); err != nil {
		log.Printf("resume: %v", err)
	}
	go func() {
		tick := time.NewTicker(cfg.Limits.PollEvery)
		defer tick.Stop()
		for {
			if err := eng.PollOnce(ctx); err != nil {
				log.Printf("poll: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	go bot.Start()
	log.Printf("devagent running; data in %s", cfg.DataDir)

	<-ctx.Done()
	log.Print("shutting down: running agents will resume on next start")
	bot.Stop()
	eng.Shutdown()
}
