package connector

import (
	"context"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

// chatResync creates or refreshes an agent chat and runs onSuccess in the
// portal's event loop once it has been handled.
type chatResync struct {
	*simplevent.ChatResync
	onSuccess func(context.Context, *bridgev2.Portal)
}

func newChatResync(c *Client, bot rakazo.Bot, info *bridgev2.ChatInfo) *simplevent.ChatResync {
	return &simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatResync,
			PortalKey:    c.portalKey(bot.ID),
			CreatePortal: true,
			LogContext: func(lc zerolog.Context) zerolog.Context {
				return lc.Str("bot_id", bot.ID)
			},
		},
		ChatInfo: info,
	}
}

func (e *chatResync) PostHandleWithResult(ctx context.Context, portal *bridgev2.Portal, res bridgev2.EventHandlingResult) bridgev2.EventHandlingResult {
	if res.Success && e.onSuccess != nil && portal.MXID != "" {
		e.onSuccess(ctx, portal)
	}
	return res
}

// liveMessage is a Rakazo message delivered live. Its outcome moves the
// chat's delivery cursor from inside the portal event loop.
type liveMessage struct {
	*simplevent.Message[*rakazo.Message]
	done func(context.Context, *bridgev2.Portal, bool)
}

func (e *liveMessage) PostHandleWithResult(ctx context.Context, portal *bridgev2.Portal, res bridgev2.EventHandlingResult) bridgev2.EventHandlingResult {
	e.done(ctx, portal, res.Success)
	return res
}

// liveReaction is a Rakazo tapback (stored by Rakazo as a one-emoji reply).
type liveReaction struct {
	*simplevent.Reaction
	done func(context.Context, *bridgev2.Portal, bool)
}

func (e *liveReaction) PostHandleWithResult(ctx context.Context, portal *bridgev2.Portal, res bridgev2.EventHandlingResult) bridgev2.EventHandlingResult {
	e.done(ctx, portal, res.Success)
	return res
}

func messageTime(msg *rakazo.Message) time.Time {
	if msg.CreatedAt != nil {
		if t, err := time.Parse(time.RFC3339Nano, *msg.CreatedAt); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (c *Client) sender(msg *rakazo.Message, botID string) bridgev2.EventSender {
	if msg.Role == "user" {
		return bridgev2.EventSender{IsFromMe: true, SenderLogin: c.Login.ID, Sender: c.userGhostID()}
	}
	return bridgev2.EventSender{Sender: networkid.UserID(botID)}
}

// remoteEventFor maps one Rakazo message to a bridgev2 event, or nil when the
// message has nothing to bridge.
func (c *Client) remoteEventFor(ctx context.Context, portal *bridgev2.Portal, botID string, msg *rakazo.Message, st *chatState) bridgev2.RemoteEvent {
	if msg.Role != "user" && msg.Role != "bot" {
		return nil
	}
	seq := msg.Seq
	done := func(ctx context.Context, portal *bridgev2.Portal, ok bool) {
		c.advance(ctx, portal, st, seq, ok)
	}
	meta := simplevent.EventMeta{
		PortalKey:   c.portalKey(botID),
		Sender:      c.sender(msg, botID),
		Timestamp:   messageTime(msg),
		StreamOrder: msg.Seq,
		LogContext: func(lc zerolog.Context) zerolog.Context {
			return lc.Str("bot_id", botID).Str("rakazo_message_id", msg.ID).Int64("seq", msg.Seq)
		},
	}
	if emoji, target, ok := reactionOf(msg); ok {
		meta.Type = bridgev2.RemoteEventReaction
		return &liveReaction{
			Reaction: &simplevent.Reaction{
				EventMeta:     meta,
				TargetMessage: networkid.MessageID(target),
				Emoji:         emoji,
			},
			done: done,
		}
	}
	if msg.Text() == "" && len(msg.ArtifactIDs()) == 0 {
		return nil
	}
	meta.Type = bridgev2.RemoteEventMessage
	var txn networkid.TransactionID
	if msg.ClientNonce != nil {
		txn = networkid.TransactionID(*msg.ClientNonce)
	}
	return &liveMessage{
		Message: &simplevent.Message[*rakazo.Message]{
			EventMeta:          meta,
			Data:               msg,
			ID:                 networkid.MessageID(msg.ID),
			TransactionID:      txn,
			ConvertMessageFunc: c.convertMessage,
		},
		done: done,
	}
}
