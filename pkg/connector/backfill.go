package connector

import (
	"context"
	"fmt"
	"strconv"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

func (c *Client) GetBackfillMaxBatchCount(ctx context.Context, portal *bridgev2.Portal, task *database.BackfillTask) int {
	return -1
}

func seqOf(msg *database.Message) int64 {
	if msg == nil {
		return 0
	}
	if meta, ok := msg.Metadata.(*MessageMetadata); ok {
		return meta.Seq
	}
	return 0
}

// FetchMessages serves history from Rakazo's paginated thread. Forward
// requests return messages after the newest bridged one (or the newest page
// for a new chat); backward requests page older history with Rakazo's cursor.
func (c *Client) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	botID := string(params.Portal.ID)
	if params.ThreadRoot != "" {
		return &bridgev2.FetchMessagesResponse{HasMore: false}, nil
	}
	if params.Forward {
		if params.AnchorMessage == nil {
			page, err := c.API.HistoryPage(ctx, botID, 0)
			if err != nil {
				return nil, err
			}
			resp := c.backfillResponse(ctx, params.Portal, botID, page.Messages)
			resp.Forward = true
			resp.MarkRead = true
			resp.UpdateBackfillTask = true
			resp.HasMore = page.OlderCursor != nil
			if page.OlderCursor != nil {
				resp.Cursor = networkid.PaginationCursor(strconv.FormatInt(*page.OlderCursor, 10))
			}
			return resp, nil
		}
		after := seqOf(params.AnchorMessage)
		if after <= 0 {
			return &bridgev2.FetchMessagesResponse{Forward: true}, nil
		}
		messages, err := c.API.After(ctx, botID, after)
		if err != nil {
			return nil, err
		}
		if params.Count > 0 && len(messages) > params.Count {
			messages = messages[len(messages)-params.Count:]
		}
		resp := c.backfillResponse(ctx, params.Portal, botID, messages)
		resp.Forward = true
		return resp, nil
	}
	var before int64
	if params.Cursor != "" {
		v, err := strconv.ParseInt(string(params.Cursor), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid backfill cursor")
		}
		before = v
	} else if params.AnchorMessage != nil {
		before = seqOf(params.AnchorMessage)
	}
	if before <= 0 {
		return &bridgev2.FetchMessagesResponse{HasMore: false}, nil
	}
	page, err := c.API.HistoryPage(ctx, botID, before)
	if err != nil {
		return nil, err
	}
	resp := c.backfillResponse(ctx, params.Portal, botID, page.Messages)
	resp.HasMore = page.OlderCursor != nil && len(page.Messages) > 0
	if page.OlderCursor != nil {
		resp.Cursor = networkid.PaginationCursor(strconv.FormatInt(*page.OlderCursor, 10))
	}
	return resp, nil
}

// backfillResponse converts a page. Rakazo reactions are attached to their
// target when it is in the same page; a reaction to a message outside the
// page is dropped rather than bridged as a stray emoji bubble.
func (c *Client) backfillResponse(ctx context.Context, portal *bridgev2.Portal, botID string, messages []rakazo.Message) *bridgev2.FetchMessagesResponse {
	resp := &bridgev2.FetchMessagesResponse{AggressiveDeduplication: true}
	index := map[string]*bridgev2.BackfillMessage{}
	for i := range messages {
		msg := &messages[i]
		if msg.Role != "user" && msg.Role != "bot" {
			continue
		}
		if emoji, target, ok := reactionOf(msg); ok {
			if bm, found := index[target]; found {
				bm.Reactions = append(bm.Reactions, &bridgev2.BackfillReaction{
					Timestamp: messageTime(msg),
					Sender:    c.sender(msg, botID),
					Emoji:     emoji,
				})
			}
			continue
		}
		if msg.Text() == "" && len(msg.ArtifactIDs()) == 0 {
			continue
		}
		converted, err := c.convertMessage(ctx, portal, portal.Bridge.Bot, msg)
		if err != nil {
			// History is best-effort per message; the live path retries.
			continue
		}
		var txn networkid.TransactionID
		if msg.ClientNonce != nil {
			txn = networkid.TransactionID(*msg.ClientNonce)
		}
		bm := &bridgev2.BackfillMessage{
			ConvertedMessage: converted,
			Sender:           c.sender(msg, botID),
			ID:               networkid.MessageID(msg.ID),
			TxnID:            txn,
			Timestamp:        messageTime(msg),
			StreamOrder:      msg.Seq,
		}
		index[msg.ID] = bm
		resp.Messages = append(resp.Messages, bm)
	}
	return resp
}
