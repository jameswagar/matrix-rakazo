package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/format"

	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

// AllowedReactions is Rakazo's server-side tapback allowlist.
var AllowedReactions = []string{"👍", "👎", "❤️", "😂", "🎉", "😮"}

func stripVariation(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\uFE0E' || r == '\uFE0F' {
			return -1
		}
		return r
	}, s)
}

// canonicalReaction maps an emoji to its allowlisted form, ignoring
// variation selectors.
func canonicalReaction(s string) (string, bool) {
	s = stripVariation(strings.TrimSpace(s))
	for _, allowed := range AllowedReactions {
		if s == stripVariation(allowed) {
			return allowed, true
		}
	}
	return "", false
}

// reactionOf detects Rakazo's native reaction shape: an owner reply whose
// only block is one allowlisted emoji.
func reactionOf(msg *rakazo.Message) (emoji, target string, ok bool) {
	if msg.Role != "user" || msg.ReplyToMessageID == nil || *msg.ReplyToMessageID == "" || len(msg.Blocks) != 1 {
		return "", "", false
	}
	emoji, ok = canonicalReaction(msg.Text())
	if !ok {
		return "", "", false
	}
	return emoji, *msg.ReplyToMessageID, true
}

// contentLimit bounds one event's JSON content, as in the Rust bridge.
const contentLimit = 48_000

var imgTag = regexp.MustCompile(`<img\s+src="([^"]*)"(?:\s+alt="([^"]*)")?[^>]*>`)

// renderMarkdown renders agent Markdown as Matrix HTML. Raw HTML is escaped
// and external images become links, so agent output cannot embed remote
// content. The original Markdown stays as the plain-text body.
func renderMarkdown(text string) *event.MessageEventContent {
	content := format.RenderMarkdown(text, true, false)
	if content.FormattedBody != "" {
		content.FormattedBody = imgTag.ReplaceAllStringFunc(content.FormattedBody, func(tag string) string {
			m := imgTag.FindStringSubmatch(tag)
			label := m[2]
			if label == "" {
				label = m[1]
			}
			return fmt.Sprintf(`<a href="%s">%s</a>`, m[1], label)
		})
	}
	content.MsgType = event.MsgText
	content.Body = text
	content.Mentions = &event.Mentions{}
	return &content
}

func contentSize(c *event.MessageEventContent) int {
	data, _ := json.Marshal(c)
	return len(data)
}

// openFenceAt returns the opening line of the fenced code block that is open
// at byte offset pos, or "".
func openFenceAt(text string, pos int) string {
	open := ""
	offset := 0
	for _, line := range strings.SplitAfter(text, "\n") {
		if offset >= pos {
			break
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			if open == "" {
				open = trimmed
			} else if strings.HasPrefix(trimmed, open[:3]) && strings.Trim(trimmed, open[:1]) == "" {
				open = ""
			}
		}
		offset += len(line)
	}
	return open
}

// markdownChunks splits text into events that fit the size budget, cutting
// at line boundaries and reopening a code fence that spans a cut.
func markdownChunks(text string) []*event.MessageEventContent {
	var out []*event.MessageEventContent
	var split func(start, end int)
	split = func(start, end int) {
		segment := text[start:end]
		fence := openFenceAt(text, start)
		render := segment
		if fence != "" {
			render = fence + "\n" + segment
		}
		content := renderMarkdown(render)
		content.Body = segment
		if contentSize(content) <= contentLimit || end-start < 2 {
			out = append(out, content)
			return
		}
		mid := start + (end-start)/2
		for mid > start && !utf8Boundary(text, mid) {
			mid--
		}
		if nl := strings.LastIndexByte(text[start:mid], '\n'); nl > 0 {
			mid = start + nl + 1
		}
		if mid <= start {
			mid = start + (end-start)/2
			for mid < end && !utf8Boundary(text, mid) {
				mid++
			}
		}
		split(start, mid)
		split(mid, end)
	}
	if text != "" {
		split(0, len(text))
	}
	return out
}

func utf8Boundary(s string, i int) bool {
	return i <= 0 || i >= len(s) || s[i]&0xC0 != 0x80
}

func msgTypeFor(mime string) event.MessageType {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return event.MsgImage
	case strings.HasPrefix(mime, "audio/"):
		return event.MsgAudio
	case strings.HasPrefix(mime, "video/"):
		return event.MsgVideo
	default:
		return event.MsgFile
	}
}

// convertMessage turns one Rakazo message into Matrix parts: Markdown text
// chunks followed by attachments. An attachment Rakazo refuses becomes a
// visible notice instead of blocking the chat.
func (c *Client) convertMessage(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *rakazo.Message) (*bridgev2.ConvertedMessage, error) {
	botID := string(portal.ID)
	cm := &bridgev2.ConvertedMessage{}
	for i, chunk := range markdownChunks(msg.Text()) {
		cm.Parts = append(cm.Parts, &bridgev2.ConvertedMessagePart{
			ID:         networkid.PartID(fmt.Sprintf("text:%d", i)),
			Type:       event.EventMessage,
			Content:    chunk,
			DBMetadata: &MessageMetadata{Seq: msg.Seq},
		})
	}
	for _, id := range msg.ArtifactIDs() {
		part, err := c.convertArtifact(ctx, portal, intent, botID, id)
		if err != nil {
			return nil, err
		}
		part.DBMetadata = &MessageMetadata{Seq: msg.Seq}
		cm.Parts = append(cm.Parts, part)
	}
	if msg.ReplyToMessageID != nil && *msg.ReplyToMessageID != "" {
		cm.ReplyTo = &networkid.MessageOptionalPartID{MessageID: networkid.MessageID(*msg.ReplyToMessageID)}
	}
	if msg.Role == "bot" && msg.RunID != nil {
		if route, ok := portal.Metadata.(*PortalMetadata).Runs[*msg.RunID]; ok && route.ThreadRoot != "" {
			root := networkid.MessageID(route.ThreadRoot)
			cm.ThreadRoot = &root
		}
	}
	return cm, nil
}

func (c *Client) convertArtifact(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, botID, id string) (*bridgev2.ConvertedMessagePart, error) {
	partID := networkid.PartID("artifact:" + id)
	media, err := c.API.Artifact(ctx, botID, id)
	if rakazo.IsRejected(err) {
		zerolog.Ctx(ctx).Warn().Err(err).Str("artifact_id", id).Msg("Rakazo attachment not bridged")
		return &bridgev2.ConvertedMessagePart{
			ID:   partID,
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgNotice,
				Body:    "Could not bridge an attachment: " + err.Error(),
			},
		}, nil
	} else if err != nil {
		return nil, fmt.Errorf("download artifact %s: %w", id, err)
	}
	uri, file, err := intent.UploadMedia(ctx, portal.MXID, media.Data, media.Name, media.MIME)
	if err != nil {
		return nil, fmt.Errorf("upload artifact %s: %w", id, err)
	}
	content := &event.MessageEventContent{
		MsgType:  msgTypeFor(media.MIME),
		Body:     media.Name,
		FileName: media.Name,
		Info:     &event.FileInfo{MimeType: media.MIME, Size: len(media.Data)},
	}
	if file != nil {
		content.File = file
	} else {
		content.URL = uri
	}
	return &bridgev2.ConvertedMessagePart{ID: partID, Type: event.EventMessage, Content: content}, nil
}
