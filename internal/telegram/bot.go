package telegram

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"strconv"
	"time"

	tele "gopkg.in/telebot.v3"
)

// EngineAPI is what the bot asks the engine to do.
type EngineAPI interface {
	NewTask(ctx context.Context, description string) (threadID int, err error)
	OnMessage(ctx context.Context, threadID int, text string) error
	Cancel(ctx context.Context, threadID int) error
	MarkDone(ctx context.Context, threadID int) error
	Status(ctx context.Context, threadID int) (string, error)
	BuildAPK(ctx context.Context, threadID int) error
	Release(ctx context.Context, threadID int) error
}

// Inline buttons. A button's data is also its telebot Unique, so each has its own handler:
// apk asks for a test APK (engine.APKButtonData), release for a store release (engine.ReleaseData).
var buttons = []string{"apk", "release"}

const usage = `In General:
/new <what you want> — start a task (it gets its own topic)
/tasks — list active tasks
/release — release the mobile app to App Store and Play Market

In a task's topic:
plain text — answer the agent or give feedback
approve — approve the PRD, spec or addendum it posted
/status, /cancel, /done
/apk — build a test Android APK (mobile tasks in review)
/release — release the mobile app (progress is reported in this topic)`

const maxLen = 4000

// Bot is the Telegram side. It implements engine.Notifier.
type Bot struct {
	b       *tele.Bot
	chat    *tele.Chat
	ownerID int64
	eng     EngineAPI
}

// New connects to Telegram. Call SetEngine before Start.
func New(token string, ownerID, groupID int64) (*Bot, error) {
	b, err := tele.NewBot(settings(token))
	if err != nil {
		return nil, err
	}
	return &Bot{b: b, chat: &tele.Chat{ID: groupID}, ownerID: ownerID}, nil
}

// settings: Synchronous so updates are handled one at a time in the order sent
// (feedback then "approve" must not be reordered). Engine calls return quickly.
func settings(token string) tele.Settings {
	return tele.Settings{Token: token, Synchronous: true, Poller: &tele.LongPoller{Timeout: 30 * time.Second}}
}

// SetEngine wires the engine (it needs the bot as its notifier, so it is built after).
func (b *Bot) SetEngine(e EngineAPI) { b.eng = e }

// Start long-polls Telegram until Stop.
func (b *Bot) Start() {
	b.b.Handle(tele.OnText, b.onText)
	for _, kind := range []string{tele.OnDocument, tele.OnPhoto, tele.OnVoice, tele.OnVideo, tele.OnSticker} {
		b.b.Handle(kind, b.onOther)
	}
	for _, u := range buttons {
		b.b.Handle(&tele.Btn{Unique: u}, b.onCallback)
	}
	b.b.Start()
}

// Stop stops polling.
func (b *Bot) Stop() { b.b.Stop() }

func threadOf(m *tele.Message) int {
	if m.TopicMessage {
		return m.ThreadID
	}
	return 0 // General
}

// update extracts what the router needs. Messages it will ignore are logged with their ids,
// so a wrong OWNER_TELEGRAM_ID or GROUP_CHAT_ID is visible instead of silent.
func (b *Bot) update(c tele.Context) Update {
	m := c.Message()
	u := Update{UserID: c.Sender().ID, ChatID: c.Chat().ID, ThreadID: threadOf(m), Text: m.Text}
	if u.UserID != b.ownerID || u.ChatID != b.chat.ID {
		log.Printf("ignoring message from user %d in chat %d (%s); configured OWNER_TELEGRAM_ID=%d GROUP_CHAT_ID=%d",
			u.UserID, u.ChatID, c.Chat().Type, b.ownerID, b.chat.ID)
	}
	return u
}

func (b *Bot) onOther(c tele.Context) error {
	if cmd, ok := Route(b.update(c), b.ownerID, b.chat.ID); ok {
		_, err := b.Send(context.Background(), cmd.ThreadID, "I only read text messages.")
		return err
	}
	return nil
}

func (b *Bot) onText(c tele.Context) error {
	cmd, ok := Route(b.update(c), b.ownerID, b.chat.ID)
	if !ok {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("panic handling %s: %v", cmd.Kind, r)
			_, _ = b.Send(context.Background(), cmd.ThreadID, fmt.Sprintf("Internal error: %v", r))
		}
	}()
	ctx := context.Background()
	var err error
	switch cmd.Kind {
	case "new":
		_, err = b.eng.NewTask(ctx, cmd.Arg)
	case "message":
		err = b.eng.OnMessage(ctx, cmd.ThreadID, cmd.Arg)
	case "cancel":
		err = b.eng.Cancel(ctx, cmd.ThreadID)
	case "done":
		err = b.eng.MarkDone(ctx, cmd.ThreadID)
	case "apk":
		err = b.eng.BuildAPK(ctx, cmd.ThreadID)
	case "release":
		err = b.eng.Release(ctx, cmd.ThreadID)
	case "status", "tasks":
		var s string
		if s, err = b.eng.Status(ctx, cmd.ThreadID); err == nil {
			_, err = b.Send(ctx, cmd.ThreadID, s)
		}
	default:
		_, err = b.Send(ctx, cmd.ThreadID, usage)
	}
	if err != nil {
		log.Printf("telegram %s: %v", cmd.Kind, err)
		_, _ = b.Send(ctx, cmd.ThreadID, "Error: "+err.Error())
	}
	return nil
}

// onCallback handles an inline-button tap. Only the owner, in a task topic of the group, is served.
func (b *Bot) onCallback(c tele.Context) error {
	cb := c.Callback()
	_ = c.Respond() // stop the button's spinner whatever happens next
	if cb == nil || cb.Sender == nil || cb.Message == nil || cb.Message.Chat == nil {
		return nil
	}
	u := Update{UserID: cb.Sender.ID, ChatID: cb.Message.Chat.ID, ThreadID: threadOf(cb.Message), Text: cb.Data}
	cmd, ok := RouteCallback(u, b.ownerID, b.chat.ID)
	if !ok {
		log.Printf("ignoring button %q from user %d in chat %d thread %d", cb.Data, u.UserID, u.ChatID, u.ThreadID)
		return nil
	}
	ctx := context.Background()
	var err error
	switch cmd.Kind {
	case "apk":
		err = b.eng.BuildAPK(ctx, cmd.ThreadID)
	case "release":
		err = b.eng.Release(ctx, cmd.ThreadID)
	}
	if err != nil {
		log.Printf("telegram %s button: %v", cmd.Kind, err)
		_, _ = b.Send(ctx, cmd.ThreadID, "Error: "+err.Error())
	}
	return nil
}

// SendButton implements engine.Notifier: text with one inline button whose tap sends data back.
func (b *Bot) SendButton(_ context.Context, threadID int, text, label, data string) (int, error) {
	opts := b.opts(threadID)
	opts.ReplyMarkup = &tele.ReplyMarkup{InlineKeyboard: [][]tele.InlineButton{{{Unique: data, Text: label, Data: data}}}}
	m, err := b.b.Send(b.chat, text, opts)
	if err != nil {
		return 0, err
	}
	return m.ID, nil
}

func (b *Bot) opts(threadID int) *tele.SendOptions {
	return &tele.SendOptions{ThreadID: threadID, DisableWebPagePreview: true}
}

// CreateTopic implements engine.Notifier.
func (b *Bot) CreateTopic(_ context.Context, name string) (int, error) {
	t, err := b.b.CreateTopic(b.chat, &tele.Topic{Name: name})
	if err != nil {
		return 0, err
	}
	return t.ThreadID, nil
}

// Send implements engine.Notifier. Long texts are split; it returns the last message's id.
func (b *Bot) Send(_ context.Context, threadID int, text string) (int, error) {
	var id int
	for _, part := range Split(text, maxLen) {
		m, err := b.b.Send(b.chat, part, b.opts(threadID))
		if err != nil {
			return id, err
		}
		id = m.ID
	}
	return id, nil
}

// Edit implements engine.Notifier.
func (b *Bot) Edit(_ context.Context, _ int, msgID int, text string) error {
	if len([]rune(text)) > maxLen {
		text = string([]rune(text)[:maxLen])
	}
	_, err := b.b.Edit(&tele.StoredMessage{MessageID: strconv.Itoa(msgID), ChatID: b.chat.ID}, text)
	return err
}

// SendFile implements engine.Notifier.
func (b *Bot) SendFile(_ context.Context, threadID int, path, caption string) error {
	doc := &tele.Document{File: tele.FromDisk(path), FileName: filepath.Base(path), Caption: caption}
	if _, err := b.b.Send(b.chat, doc, b.opts(threadID)); err != nil {
		return fmt.Errorf("send %s: %w", filepath.Base(path), err)
	}
	return nil
}
