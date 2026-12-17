package rakazo

import (
	"encoding/json"
	"strings"
)

// Me is the subset of the `me` procedure the bridge uses.
type Me struct {
	UserID               string   `json:"userId"`
	Email                string   `json:"email"`
	Name                 string   `json:"name"`
	SpaceID              string   `json:"spaceId"`
	AvatarStyle          string   `json:"avatarStyle"`
	MaxUploadSizeBytes   *int64   `json:"maxUploadSizeBytes"`
	AttachmentMIMETypes  []string `json:"attachmentMimeTypes"`
	MaxAttachmentsPerMsg int      `json:"maxAttachmentsPerMessage"`
}

// Space is a Rakazo Space.
type Space struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Bot is one agent.
type Bot struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Color       string  `json:"color"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	SpaceID     string  `json:"spaceId"`
	ThreadID    *string `json:"threadId"`
	ParentBotID *string `json:"parentBotId"`
	SpawnKey    *string `json:"spawnKey"`
	ArchivedAt  *string `json:"archivedAt"`
}

// Archived reports whether the agent is archived.
func (b *Bot) Archived() bool { return b.ArchivedAt != nil && *b.ArchivedAt != "" }

// Reaction is one tapback row on a message.
type Reaction struct {
	Emoji string `json:"emoji"`
	Count uint64 `json:"count"`
	Mine  bool   `json:"mine"`
}

// Block is one content block of a message.
type Block struct {
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	ArtifactID string `json:"artifactId"`
}

// Message is one committed thread message.
type Message struct {
	ID               string            `json:"id"`
	Seq              int64             `json:"seq"`
	Role             string            `json:"role"`
	Blocks           []json.RawMessage `json:"blocks"`
	CreatedAt        *string           `json:"createdAt"`
	ClientNonce      *string           `json:"clientNonce"`
	ReplyToMessageID *string           `json:"replyToMessageId"`
	ReplyQuote       *string           `json:"replyQuote"`
	RunID            *string           `json:"runId"`
	Reactions        []Reaction        `json:"reactions"`
}

// ParsedBlocks decodes the blocks, skipping any that are not objects.
func (m *Message) ParsedBlocks() []Block {
	out := make([]Block, 0, len(m.Blocks))
	for _, raw := range m.Blocks {
		var b Block
		if json.Unmarshal(raw, &b) == nil {
			out = append(out, b)
		}
	}
	return out
}

// Text joins the visible text and question blocks. Tool output and reasoning
// blocks are never bridged.
func (m *Message) Text() string {
	var parts []string
	for _, b := range m.ParsedBlocks() {
		if (b.Kind == "text" || b.Kind == "ask") && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ArtifactIDs lists the attachments in block order.
func (m *Message) ArtifactIDs() []string {
	var ids []string
	for _, b := range m.ParsedBlocks() {
		if (b.Kind == "image" || b.Kind == "file") && b.ArtifactID != "" {
			ids = append(ids, b.ArtifactID)
		}
	}
	return ids
}

// Page is one page of thread history.
type Page struct {
	Messages    []Message `json:"messages"`
	OlderCursor *int64    `json:"olderCursor"`
}

// Run is the subset of a run the bridge reads.
type Run struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// Snapshot is the thread with its current run state.
type Snapshot struct {
	ThreadID   string    `json:"threadId"`
	Cursor     int64     `json:"cursor"`
	Messages   []Message `json:"messages"`
	Run        *Run      `json:"run"`
	ActiveRuns []Run     `json:"activeRuns"`
}

// Busy reports whether any run is still producing output. Only completed
// messages are bridged, so a busy agent's partial reply is never sent.
func (s *Snapshot) Busy() bool {
	runs := s.ActiveRuns
	if s.Run != nil {
		runs = append([]Run{*s.Run}, runs...)
	}
	for _, r := range runs {
		switch r.Status {
		case "completed", "failed", "cancelled", "waiting_input", "waiting_takeover":
		default:
			return true
		}
	}
	return false
}

// MaxSeq is the highest committed sequence in the snapshot, or -1.
func (s *Snapshot) MaxSeq() int64 {
	max := int64(-1)
	for _, m := range s.Messages {
		if m.Seq > max {
			max = m.Seq
		}
	}
	return max
}

// SendReceipt is the result of threads.send.
type SendReceipt struct {
	Seq    int64    `json:"seq"`
	RunID  *string  `json:"runId"`
	RunIDs []string `json:"runIds"`
}

// Runs lists every run the send started, without duplicates.
func (r *SendReceipt) Runs() []string {
	var out []string
	seen := map[string]bool{}
	if r.RunID != nil && *r.RunID != "" {
		out = append(out, *r.RunID)
		seen[*r.RunID] = true
	}
	for _, id := range r.RunIDs {
		if id != "" && !seen[id] {
			out = append(out, id)
			seen[id] = true
		}
	}
	return out
}
