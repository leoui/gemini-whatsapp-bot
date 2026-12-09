// Package wa adapts whatsmeow (Go WhatsApp multi-device) to the bot pipeline.
// Replaces services/whatsapp.js (Baileys).
//
// Hardening: session DB lives in the 0700 data dir with 0600 perms, SQLite
// foreign keys + WAL; identities are resolved to phone numbers from the
// server-provided JID (never from pushName); media is size-checked BEFORE
// download; inbound work is bounded by a worker semaphore.
package wa

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"

	"github.com/leoui/gemini-whatsapp-bot/internal/bot"
	"github.com/leoui/gemini-whatsapp-bot/internal/llm"
	"github.com/leoui/gemini-whatsapp-bot/internal/statusapi"
)

type Client struct {
	cli      *whatsmeow.Client
	log      *slog.Logger
	maxMedia int64
	sem      chan struct{}
	inflight sync.WaitGroup
}

func New(ctx context.Context, dataDir string, maxMedia int64, log *slog.Logger) (*Client, error) {
	dbPath := filepath.Join(dataDir, "session.db")
	// Pre-create with 0600 so the session keys are never world-readable.
	if f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600); err == nil { // #nosec G304 -- operator-controlled data dir
		_ = f.Close()
	}
	_ = os.Chmod(dbPath, 0o600)
	dsn := "file:" + dbPath + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	container, err := sqlstore.New(ctx, "sqlite", dsn, nil)
	if err != nil {
		return nil, fmt.Errorf("session store: %w", err)
	}
	dev, err := container.GetFirstDevice(ctx)
	if err != nil {
		return nil, err
	}
	return &Client{cli: whatsmeow.NewClient(dev, nil), log: log, maxMedia: maxMedia, sem: make(chan struct{}, 8)}, nil
}

// Run connects (showing a QR on first login) and dispatches messages to b.
func (c *Client) Run(ctx context.Context, b *bot.Bot, pair *statusapi.Pairing) error {
	pair.SetLinked(c.cli.Store.ID != nil)
	// Handlers keep running through a shutdown (restart/update) so a reply
	// already being typed is still sent; Run waits for them below.
	work := context.WithoutCancel(ctx)
	c.cli.AddEventHandler(func(evt any) {
		switch v := evt.(type) {
		case *events.Message:
			select {
			case c.sem <- struct{}{}:
				c.inflight.Add(1)
				go func() {
					defer c.inflight.Done()
					defer func() { <-c.sem }()
					defer func() {
						if r := recover(); r != nil {
							c.log.Error("handler panic recovered", "panic", fmt.Sprint(r))
						}
					}()
					if m, ok := c.convert(work, v); ok {
						b.Handle(work, m)
					}
				}()
			default:
				c.log.Warn("worker pool saturated; message dropped")
			}
		case *events.Connected:
			// Typing indicators are only shown while we are "available".
			_ = c.cli.SendPresence(ctx, types.PresenceAvailable)
		case *events.PairSuccess:
			pair.SetLinked(true)
		case *events.JoinedGroup:
			c.log.Info("added to group; owner must send '/bot on' there to enable", "group", v.JID.String())
		case *events.LoggedOut:
			pair.SetLinked(false)
			c.log.Error("logged out by WhatsApp; re-pair required")
		}
	})

	loggedOut := make(chan struct{}, 1)
	c.cli.AddEventHandler(func(evt any) {
		switch v := evt.(type) {
		case *events.LoggedOut, *events.StreamReplaced, *events.TemporaryBan,
			*events.ConnectFailure, *events.ClientOutdated:
			// whatsmeow does not auto-reconnect after these: exit so systemd
			// restarts us instead of sitting silently offline.
			c.log.Error("fatal WhatsApp event; restarting", "event", fmt.Sprintf("%T", v))
			select {
			case loggedOut <- struct{}{}:
			default:
			}
		case *events.PushNameSetting, *events.AppStateSyncComplete:
			if err := c.cli.SendPresence(ctx, types.PresenceAvailable); err != nil {
				c.log.Debug("presence", "err", err)
			}
		}
	})

	if c.cli.Store.ID == nil {
		if err := c.pair(ctx, pair); err != nil {
			return err
		}
	} else if err := c.cli.Connect(); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		c.drain(100 * time.Second)
	case <-loggedOut:
		// The device was unlinked from the phone. Exit non-zero so systemd
		// restarts the service, which then starts a fresh QR pairing.
		c.cli.Disconnect()
		return errors.New("WhatsApp session ended; restarting")
	}
	c.cli.Disconnect()
	return nil
}

// pair shows QR codes until the phone links the device. A QR code expires
// after ~20 s and a pairing session after a few minutes; when the session
// times out we start a new one instead of leaving the bot without a QR.
func (c *Client) pair(ctx context.Context, pair *statusapi.Pairing) error {
	for c.cli.Store.ID == nil {
		qr, err := c.cli.GetQRChannel(ctx)
		if err != nil {
			return fmt.Errorf("qr channel: %w", err)
		}
		if err := c.cli.Connect(); err != nil {
			return err
		}
		linked := false
		for e := range qr {
			switch e.Event {
			case "code":
				pair.SetCode(e.Code)
				qrterminal.GenerateHalfBlock(e.Code, qrterminal.L, os.Stdout)
			case "success":
				linked = true
				pair.SetLinked(true)
				c.log.Info("pairing", "event", e.Event)
			default:
				c.log.Info("pairing", "event", e.Event)
			}
		}
		if linked {
			return nil
		}
		pair.SetCode("")
		c.cli.Disconnect()
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
		c.log.Info("pairing session expired; generating a new QR")
	}
	return nil
}

func (c *Client) convert(ctx context.Context, e *events.Message) (bot.Message, bool) {
	info := e.Info
	if info.IsFromMe || info.Chat.Server == types.BroadcastServer || e.Message == nil || info.Chat.Server == types.NewsletterServer {
		return bot.Message{}, false
	}
	if time.Since(info.Timestamp) > 10*time.Minute { // ignore replayed backlog after reconnect
		return bot.Message{}, false
	}
	sender := info.Sender.ToNonAD()
	if sender.Server == types.HiddenUserServer {
		if info.SenderAlt.Server == types.DefaultUserServer {
			sender = info.SenderAlt.ToNonAD() // resolve LID → phone number JID
		} else if pn, err := c.cli.Store.LIDs.GetPNForLID(ctx, sender); err == nil && !pn.IsEmpty() {
			sender = pn.ToNonAD()
		}
	}
	m := bot.Message{ID: info.ID, ChatID: info.Chat.String(), SenderID: info.Sender.ToNonAD().String(),
		SenderName: info.PushName, IsGroup: info.IsGroup}
	if sender.Server == types.DefaultUserServer {
		m.SenderPhone = sender.User
	} else if !info.IsGroup {
		return bot.Message{}, false // DMs must map to a phone number → deny
	}

	msg := e.Message
	own := c.cli.Store.ID
	var ctxInfo *waE2E.ContextInfo
	switch {
	case msg.GetConversation() != "":
		m.Text = msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		m.Text = msg.GetExtendedTextMessage().GetText()
		ctxInfo = msg.GetExtendedTextMessage().GetContextInfo()
	case msg.GetImageMessage() != nil:
		im := msg.GetImageMessage()
		m.Text, ctxInfo = im.GetCaption(), im.GetContextInfo()
		m.Media = c.download(ctx, im, im.GetMimetype(), im.GetFileLength())
	case msg.GetDocumentMessage() != nil:
		d := msg.GetDocumentMessage()
		m.Text, ctxInfo, m.MediaName = d.GetCaption(), d.GetContextInfo(), d.GetFileName()
		m.Media = c.download(ctx, d, d.GetMimetype(), d.GetFileLength())
	default:
		return bot.Message{}, false
	}
	if ctxInfo != nil {
		ownLID := c.cli.Store.GetLID()
		isMe := func(j types.JID) bool {
			return (own != nil && j.User == own.User) || (!ownLID.IsEmpty() && j.User == ownLID.User)
		}
		for _, j := range ctxInfo.GetMentionedJID() {
			if jid, err := types.ParseJID(j); err == nil && isMe(jid) {
				m.Mentioned = true
			}
		}
		// Replying to one of the bot's own messages also counts as a summon.
		if p := ctxInfo.GetParticipant(); p != "" && ctxInfo.GetStanzaID() != "" {
			if jid, err := types.ParseJID(p); err == nil && isMe(jid) {
				m.Mentioned = true
			}
		}
	}
	return m, true
}

func (c *Client) download(ctx context.Context, d whatsmeow.DownloadableMessage, mime string, size uint64) *llm.Media {
	if size == 0 || c.maxMedia <= 0 || size > uint64(c.maxMedia) { // #nosec G115 -- maxMedia checked > 0
		return nil // check declared size BEFORE downloading
	}
	data, err := c.cli.Download(ctx, d)
	if err != nil || int64(len(data)) > c.maxMedia {
		return nil
	}
	return &llm.Media{MIME: mime, Data: data}
}

func (c *Client) SendText(ctx context.Context, chatID, text string) error {
	jid, err := types.ParseJID(chatID)
	if err != nil {
		return err
	}
	_, err = c.cli.SendMessage(ctx, jid, &waE2E.Message{Conversation: proto.String(text)})
	return err
}

// SendFile sends a document or image. Captions are plain text.
func (c *Client) SendFile(ctx context.Context, chatID, name, mime string, data []byte, caption string) error {
	jid, err := types.ParseJID(chatID)
	if err != nil {
		return err
	}
	isImage := strings.HasPrefix(mime, "image/")
	mt := whatsmeow.MediaDocument
	if isImage {
		mt = whatsmeow.MediaImage
	}
	up, err := c.cli.Upload(ctx, data, mt)
	if err != nil {
		return err
	}
	var msg *waE2E.Message
	if isImage {
		msg = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String(caption), Mimetype: proto.String(mime),
			URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey, FileEncSHA256: up.FileEncSHA256,
			FileSHA256: up.FileSHA256, FileLength: &up.FileLength}}
	} else {
		msg = &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: proto.String(caption), Mimetype: proto.String(mime),
			FileName: proto.String(name), Title: proto.String(name), URL: &up.URL, DirectPath: &up.DirectPath, MediaKey: up.MediaKey,
			FileEncSHA256: up.FileEncSHA256, FileSHA256: up.FileSHA256, FileLength: &up.FileLength}}
	}
	_, err = c.cli.SendMessage(ctx, jid, msg)
	return err
}

// ReplyMention sends text in a group, quoting the trigger message and
// @mentioning the member who summoned the bot.
func (c *Client) ReplyMention(ctx context.Context, chatID, quotedID, senderID, quotedText, text string) error {
	chat, err := types.ParseJID(chatID)
	if err != nil {
		return err
	}
	sender, err := types.ParseJID(senderID)
	if err != nil {
		return c.SendText(ctx, chatID, text)
	}
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("@" + sender.User + " " + text),
		ContextInfo: &waE2E.ContextInfo{
			StanzaID: proto.String(quotedID), Participant: proto.String(sender.String()),
			QuotedMessage: &waE2E.Message{Conversation: proto.String(quotedText)},
			MentionedJID:  []string{sender.String()},
		},
	}}
	_, err = c.cli.SendMessage(ctx, chat, msg)
	return err
}

// JoinGroup accepts a chat.whatsapp.com invite link (owner-only, enforced by bot).
func (c *Client) JoinGroup(ctx context.Context, link string) (string, error) {
	code, ok := strings.CutPrefix(link, "https://chat.whatsapp.com/")
	if !ok || !inviteCode.MatchString(code) {
		return "", errors.New("invalid invite link")
	}
	jid, err := c.cli.JoinGroupWithLink(ctx, code)
	if err != nil {
		return "", err
	}
	return jid.String(), nil
}

// GroupName returns a group's subject (for the admin web app).
func (c *Client) GroupName(ctx context.Context, chatID string) string {
	jid, err := types.ParseJID(chatID)
	if err != nil {
		return ""
	}
	gi, err := c.cli.GetGroupInfo(ctx, jid)
	if err != nil {
		return ""
	}
	return gi.Name
}

var inviteCode = regexp.MustCompile(`^[A-Za-z0-9]{10,40}$`)

// MarkRead sends a read receipt (blue ticks), as a human reading would.
func (c *Client) MarkRead(ctx context.Context, chatID, senderID, msgID string) {
	chat, err := types.ParseJID(chatID)
	if err != nil {
		return
	}
	sender, _ := types.ParseJID(senderID)
	_ = c.cli.MarkRead(ctx, []types.MessageID{msgID}, time.Now(), chat, sender)
}

// Typing toggles the "typing…" indicator.
func (c *Client) Typing(ctx context.Context, chatID string, on bool) {
	chat, err := types.ParseJID(chatID)
	if err != nil {
		return
	}
	st := types.ChatPresencePaused
	if on {
		st = types.ChatPresenceComposing
	}
	_ = c.cli.SendChatPresence(ctx, chat, st, types.ChatPresenceMediaText)
}

func (c *Client) SendToPhone(ctx context.Context, phone, text string) error {
	return c.SendText(ctx, types.NewJID(phone, types.DefaultUserServer).String(), text)
}

// drain waits (bounded) for replies still in progress before disconnecting.
func (c *Client) drain(max time.Duration) {
	done := make(chan struct{})
	go func() { c.inflight.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(max):
		c.log.Warn("shutdown: some replies did not finish in time")
	}
}
