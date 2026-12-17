package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

// legacyMIMETypes is Rakazo's upload allowlist for servers whose `me`
// response does not advertise one.
var legacyMIMETypes = []string{
	"image/jpeg", "image/png", "image/webp", "image/gif", "video/mp4",
	"application/pdf", "text/plain", "text/markdown", "text/csv", "text/html",
	"application/json", "application/zip",
}

// maxRunRoutes bounds the per-chat run-to-thread map.
const maxRunRoutes = 256

func (c *Client) GetCapabilities(ctx context.Context, portal *bridgev2.Portal) *event.RoomFeatures {
	c.mu.Lock()
	me := c.me
	c.mu.Unlock()
	return roomFeatures(me)
}

// roomFeatures advertises what Rakazo accepts. Reactions, edits and deletes
// are rejected because Rakazo cannot remove or rewrite a sent message.
func roomFeatures(me *rakazo.Me) *event.RoomFeatures {
	types := legacyMIMETypes
	size := int64(rakazo.MaxBytes)
	if me != nil {
		if len(me.AttachmentMIMETypes) > 0 {
			types = me.AttachmentMIMETypes
		}
		if me.MaxUploadSizeBytes != nil && *me.MaxUploadSizeBytes < size {
			size = *me.MaxUploadSizeBytes
		}
	}
	files := event.FileFeatureMap{}
	kinds := []event.CapabilityMsgType{
		event.MsgImage, event.MsgVideo, event.MsgAudio, event.MsgFile,
		event.CapMsgSticker, event.CapMsgGIF, event.CapMsgVoice,
	}
	for _, kind := range kinds {
		mimes := map[string]event.CapabilitySupportLevel{}
		for _, mime := range types {
			var ok bool
			switch kind {
			case event.MsgFile:
				ok = true
			case event.MsgImage, event.CapMsgSticker:
				ok = len(mime) > 6 && mime[:6] == "image/"
			case event.MsgVideo:
				ok = len(mime) > 6 && mime[:6] == "video/"
			case event.CapMsgGIF:
				ok = mime == "image/gif"
			default:
				ok = len(mime) > 6 && mime[:6] == "audio/"
			}
			if ok {
				mimes[mime] = event.CapLevelFullySupported
			}
		}
		if len(mimes) > 0 {
			files[kind] = &event.FileFeatures{MimeTypes: mimes, Caption: event.CapLevelFullySupported, MaxSize: size}
		}
	}
	keys := make([]string, 0, len(types))
	keys = append(keys, types...)
	sort.Strings(keys)
	return &event.RoomFeatures{
		ID:              "com.github.jameswagar.matrix-rakazo.v1." + shortHash(append(keys, fmt.Sprint(size))...)[:12],
		File:            files,
		MaxTextLength:   64_000,
		Reply:           event.CapLevelFullySupported,
		Thread:          event.CapLevelPartialSupport,
		Reaction:        event.CapLevelRejected,
		Edit:            event.CapLevelRejected,
		Delete:          event.CapLevelRejected,
		LocationMessage: event.CapLevelRejected,
		Poll:            event.CapLevelRejected,
	}
}

// nonceFor derives Rakazo's idempotency key from the Matrix event, so a
// retried delivery of the same event cannot post twice.
func nonceFor(login networkid.UserLoginID, evt *event.Event) string {
	sum := sha256.Sum256([]byte(string(login) + "\x00" + evt.ID.String()))
	return "mxr1-" + hex.EncodeToString(sum[:])
}

func rejected(err error) error {
	return bridgev2.WrapErrorInStatus(err).
		WithIsCertain(true).
		WithSendNotice(true).
		WithErrorAsMessage().
		WithErrorReason(event.MessageStatusUnsupported)
}

// HandleMatrixMessage sends a Beeper message to the agent's thread. The
// returned database row carries the real Rakazo message ID, so the poller
// recognises the stored copy instead of bridging it back.
func (c *Client) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	botID := string(msg.Portal.ID)
	content := msg.Content
	if content == nil {
		return nil, rejected(errors.New("empty message"))
	}
	nonce := nonceFor(c.Login.ID, msg.Event)
	var text string
	var artifacts []string
	switch {
	case msg.Event.Type == event.EventSticker || content.MsgType.IsMedia():
		data, err := c.Main.Bridge.Bot.DownloadMedia(ctx, content.URL, content.File)
		if err != nil {
			return nil, fmt.Errorf("download Matrix media: %w", err)
		}
		if len(data) > rakazo.MaxBytes {
			return nil, rejected(errors.New("attachment exceeds the bridge's 10 MiB limit"))
		}
		name := content.GetFileName()
		if name == "" {
			name = "attachment"
		}
		name, err = rakazo.Filename(name)
		if err != nil {
			return nil, rejected(err)
		}
		mimeType := "application/octet-stream"
		if content.Info != nil && content.Info.MimeType != "" {
			mimeType = content.Info.MimeType
		}
		mimeType, err = rakazo.MIMEType(mimeType)
		if err != nil {
			return nil, rejected(err)
		}
		id, err := c.API.CreateArtifact(ctx, botID, &rakazo.Media{Name: name, MIME: mimeType, Data: data}, nonce)
		if rakazo.IsRejected(err) {
			return nil, rejected(err)
		} else if err != nil {
			return nil, err
		}
		artifacts = []string{id}
		if content.FileName != "" && content.Body != content.FileName {
			text = content.Body
		}
	case content.MsgType == event.MsgText || content.MsgType == event.MsgNotice || content.MsgType == event.MsgEmote:
		content.RemoveReplyFallback()
		text = content.Body
	default:
		return nil, rejected(fmt.Errorf("%s messages cannot be sent to Rakazo", content.MsgType))
	}
	var replyTo string
	if msg.ReplyTo != nil {
		replyTo = string(msg.ReplyTo.ID)
	} else if msg.ThreadRoot != nil {
		replyTo = string(msg.ThreadRoot.ID)
	}
	receipt, err := c.API.Send(ctx, rakazo.SendInput{
		Bot: botID, Text: text, Artifacts: artifacts, ReplyTo: replyTo, Nonce: nonce,
	})
	if rakazo.IsRejected(err) {
		return nil, rejected(err)
	} else if err != nil {
		return nil, err
	}
	if msg.ThreadRoot != nil {
		c.recordRuns(ctx, msg.Portal, receipt.Runs(), string(msg.ThreadRoot.ID))
	}
	sent, err := c.API.MessageAt(ctx, botID, receipt.Seq)
	if err != nil {
		// The message is in Rakazo; only its ID is unknown. Let the poller's
		// copy (matched by client nonce) become the database row.
		zerolog.Ctx(ctx).Warn().Err(err).Int64("seq", receipt.Seq).Msg("Sent message not readable yet; waiting for its echo")
		msg.AddPendingToSave(nil, networkid.TransactionID(nonce), nil)
		return &bridgev2.MatrixMessageResponse{Pending: true}, nil
	}
	ts := messageTime(sent)
	if ts.IsZero() {
		ts = time.Now()
	}
	return &bridgev2.MatrixMessageResponse{
		DB: &database.Message{
			ID:        networkid.MessageID(sent.ID),
			SenderID:  c.userGhostID(),
			Timestamp: ts,
			Metadata:  &MessageMetadata{Seq: sent.Seq},
		},
		StreamOrder: sent.Seq,
	}, nil
}

// recordRuns remembers which Matrix thread a run was started from. It runs in
// the portal's event loop, which also reads the map during conversion.
func (c *Client) recordRuns(ctx context.Context, portal *bridgev2.Portal, runs []string, threadRoot string) {
	if len(runs) == 0 {
		return
	}
	meta := portal.Metadata.(*PortalMetadata)
	if meta.Runs == nil {
		meta.Runs = map[string]RunRoute{}
	}
	now := time.Now().Unix()
	for _, run := range runs {
		meta.Runs[run] = RunRoute{ThreadRoot: threadRoot, Created: now}
	}
	for len(meta.Runs) > maxRunRoutes {
		oldest, oldestAt := "", int64(1<<62)
		for id, r := range meta.Runs {
			if r.Created < oldestAt {
				oldest, oldestAt = id, r.Created
			}
		}
		delete(meta.Runs, oldest)
	}
	if err := portal.Save(ctx); err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to save thread route")
	}
}
