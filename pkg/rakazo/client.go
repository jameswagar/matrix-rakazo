// Package rakazo is a small client for the Rakazo oRPC API, limited to the
// calls a Matrix bridge needs: agents, threads, messages and artifacts.
//
// It is a port of the client in FuturePresentLabs/rakazo-drawbridge
// (src/rakazo.rs), keeping its wire contract and its fail-closed checks.
package rakazo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// MaxBytes is the bridge's per-attachment limit. Rakazo artifacts travel as
// base64 inside JSON, so responses are bounded to the encoded size plus slack.
const MaxBytes = 10 * 1024 * 1024

// ErrUnauthorized means Rakazo rejected the bearer token (HTTP 401).
var ErrUnauthorized = errors.New("rakazo rejected the bearer token (HTTP 401)")

// RejectedError is a user-facing refusal: the content or target cannot be
// bridged, and retrying will not help.
type RejectedError struct{ Reason string }

func (e *RejectedError) Error() string { return e.Reason }

// Rejected builds a RejectedError.
func Rejected(reason string) error { return &RejectedError{Reason: reason} }

// IsRejected reports whether err is a RejectedError.
func IsRejected(err error) bool {
	var r *RejectedError
	return errors.As(err, &r)
}

// Client talks to one Rakazo deployment as one user in one Space.
type Client struct {
	base  *url.URL
	token string
	space string
	http  *http.Client
}

// New builds a client. space may be empty only for the calls used during
// login (Me), before the Space is known.
func New(base, token, space string) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid Rakazo URL")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("missing Rakazo token")
	}
	return &Client{
		base:  u,
		token: strings.TrimSpace(token),
		space: space,
		http: &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// WithSpace returns a copy bound to another Space.
func (c *Client) WithSpace(space string) *Client {
	cp := *c
	cp.space = space
	return &cp
}

func (c *Client) endpoint(path ...string) string {
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.Join(append([]string{"rpc"}, path...), "/")
	return u.String()
}

func (c *Client) newRequest(ctx context.Context, path []string, input any) (*http.Request, error) {
	body, err := json.Marshal(map[string]any{"json": input})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(path...), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	if c.space != "" {
		req.Header.Set("x-rakazo-space-id", c.space)
	}
	return req, nil
}

// RPC calls one oRPC procedure with the JSON serializer envelope.
func (c *Client) RPC(ctx context.Context, path []string, input any, out any) error {
	req, err := c.newRequest(ctx, path, input)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("rakazo transport failed: %w", stripURL(err))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusNotFound:
		return Rejected("That Rakazo resource is no longer available.")
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity:
		return Rejected("Rakazo rejected this message or attachment format.")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("rakazo RPC %s returned HTTP %d", strings.Join(path, "."), resp.StatusCode)
	}
	limit := int64((MaxBytes+2)/3*4 + 1024*1024)
	if resp.ContentLength > limit {
		return Rejected("Rakazo response exceeds the bridge size limit.")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return fmt.Errorf("rakazo response stream failed: %w", err)
	}
	if int64(len(data)) > limit {
		return Rejected("Rakazo response exceeds the bridge size limit.")
	}
	var envelope struct {
		JSON json.RawMessage `json:"json"`
	}
	if err = json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("invalid Rakazo response: %w", err)
	}
	if envelope.JSON == nil {
		return fmt.Errorf("missing oRPC json envelope")
	}
	if out == nil {
		return nil
	}
	if err = json.Unmarshal(envelope.JSON, out); err != nil {
		return fmt.Errorf("rakazo contract mismatch in %s: %w", strings.Join(path, "."), err)
	}
	return nil
}

func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// Me returns the signed-in user and their preferences.
func (c *Client) Me(ctx context.Context) (*Me, error) {
	var me Me
	if err := c.RPC(ctx, []string{"me"}, nil, &me); err != nil {
		return nil, err
	}
	if me.UserID == "" {
		return nil, fmt.Errorf("rakazo me response has no userId")
	}
	if me.AvatarStyle != "organic" && me.AvatarStyle != "robot" {
		return nil, fmt.Errorf("unknown Rakazo avatar style %q", me.AvatarStyle)
	}
	if me.MaxUploadSizeBytes != nil && *me.MaxUploadSizeBytes <= 0 {
		return nil, fmt.Errorf("rakazo advertised an invalid upload limit")
	}
	return &me, nil
}

// CurrentSpace returns the Space the token resolves to. Rakazo requires an
// object input here; null is rejected with HTTP 400 (rakazo-drawbridge#39).
func (c *Client) CurrentSpace(ctx context.Context) (*Space, error) {
	var nav struct {
		Current Space `json:"current"`
	}
	if err := c.RPC(ctx, []string{"spaces", "list"}, map[string]any{}, &nav); err != nil {
		return nil, err
	}
	if strings.TrimSpace(nav.Current.Name) == "" || nav.Current.ID == "" {
		return nil, fmt.Errorf("rakazo Space is unnamed or missing")
	}
	return &nav.Current, nil
}

// Bots lists the agents visible in the Space.
func (c *Client) Bots(ctx context.Context) ([]Bot, error) {
	var bots []Bot
	err := c.RPC(ctx, []string{"bots", "list"}, nil, &bots)
	return bots, err
}

// Snapshot returns the agent's thread with its run state.
func (c *Client) Snapshot(ctx context.Context, bot string) (*Snapshot, error) {
	var s Snapshot
	if err := c.RPC(ctx, []string{"threads", "get"}, map[string]any{"botId": bot}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// HistoryPage returns one page of committed messages strictly before `before`.
// A zero before returns the newest page.
func (c *Client) HistoryPage(ctx context.Context, bot string, before int64) (*Page, error) {
	input := map[string]any{"botId": bot}
	if before > 0 {
		input["before"] = before
	}
	var page Page
	if err := c.RPC(ctx, []string{"threads", "messages"}, input, &page); err != nil {
		return nil, err
	}
	for _, m := range page.Messages {
		if before > 0 && m.Seq >= before {
			return nil, fmt.Errorf("rakazo history crossed its frozen boundary")
		}
		if page.OlderCursor != nil && m.Seq < *page.OlderCursor {
			return nil, fmt.Errorf("rakazo history pagination did not progress")
		}
	}
	if page.OlderCursor != nil && before > 0 && *page.OlderCursor >= before {
		return nil, fmt.Errorf("rakazo history pagination did not progress")
	}
	sort.Slice(page.Messages, func(i, j int) bool { return page.Messages[i].Seq < page.Messages[j].Seq })
	return &page, nil
}

// After pages backwards until it reaches seq and returns every committed
// message with a higher sequence, oldest first. It never skips a gap: if the
// page budget runs out, it fails instead of returning a partial range.
func (c *Client) After(ctx context.Context, bot string, seq int64) ([]Message, error) {
	var before int64
	var result []Message
	for range 1000 {
		page, err := c.HistoryPage(ctx, bot, before)
		if err != nil {
			return nil, err
		}
		reached := false
		for _, m := range page.Messages {
			if m.Seq <= seq {
				reached = true
			} else {
				result = append(result, m)
			}
		}
		if reached || page.OlderCursor == nil {
			sort.Slice(result, func(i, j int) bool { return result[i].Seq < result[j].Seq })
			dedup := result[:0]
			for i, m := range result {
				if i == 0 || m.Seq != result[i-1].Seq {
					dedup = append(dedup, m)
				}
			}
			return dedup, nil
		}
		if *page.OlderCursor == before {
			return nil, fmt.Errorf("rakazo pagination did not progress")
		}
		before = *page.OlderCursor
	}
	return nil, fmt.Errorf("rakazo history exceeds pagination limit")
}

// MessageAt finds the committed message with exactly this sequence.
func (c *Client) MessageAt(ctx context.Context, bot string, seq int64) (*Message, error) {
	page, err := c.HistoryPage(ctx, bot, seq+1)
	if err != nil {
		return nil, err
	}
	for i := range page.Messages {
		if page.Messages[i].Seq == seq {
			return &page.Messages[i], nil
		}
	}
	return nil, fmt.Errorf("rakazo message %d not found", seq)
}

// MessageByID finds a message in the agent's thread by ID, paging backwards.
func (c *Client) MessageByID(ctx context.Context, bot, id string) (*Message, error) {
	var before int64
	for range 1000 {
		page, err := c.HistoryPage(ctx, bot, before)
		if err != nil {
			return nil, err
		}
		for i := range page.Messages {
			if page.Messages[i].ID == id {
				return &page.Messages[i], nil
			}
		}
		if page.OlderCursor == nil || *page.OlderCursor == before {
			break
		}
		before = *page.OlderCursor
	}
	return nil, Rejected("The quoted message is not in this agent's thread.")
}

// SendInput is a user message to an agent's thread.
type SendInput struct {
	Bot       string
	Text      string
	Artifacts []string
	ReplyTo   string
	Nonce     string
}

// Send posts a user message and starts the agent's run.
func (c *Client) Send(ctx context.Context, in SendInput) (*SendReceipt, error) {
	if in.Nonce == "" || len(in.Nonce) > 200 {
		return nil, fmt.Errorf("invalid client nonce")
	}
	input := map[string]any{
		"botId":       in.Bot,
		"text":        in.Text,
		"artifactIds": nonNil(in.Artifacts),
		"clientNonce": in.Nonce,
	}
	if in.ReplyTo != "" {
		input["replyToMessageId"] = in.ReplyTo
	}
	var receipt SendReceipt
	if err := c.RPC(ctx, []string{"threads", "send"}, input, &receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Media is one attachment's bytes and metadata.
type Media struct {
	Name string
	MIME string
	Data []byte
}

// CreateArtifact uploads an attachment for a later Send.
func (c *Client) CreateArtifact(ctx context.Context, bot string, media *Media, nonce string) (string, error) {
	var result struct {
		ID string `json:"id"`
	}
	err := c.RPC(ctx, []string{"artifacts", "create"}, map[string]any{
		"botId":         bot,
		"name":          media.Name,
		"mimeType":      media.MIME,
		"contentBase64": base64.StdEncoding.EncodeToString(media.Data),
		"clientNonce":   nonce,
	}, &result)
	if err != nil {
		return "", err
	}
	if result.ID == "" {
		return "", fmt.Errorf("rakazo artifact missing id")
	}
	return result.ID, nil
}

// Artifact downloads an attachment and validates its declared size and type.
func (c *Client) Artifact(ctx context.Context, bot, id string) (*Media, error) {
	var result struct {
		Name          string `json:"name"`
		MIMEType      string `json:"mimeType"`
		ContentBase64 string `json:"contentBase64"`
		Size          *int64 `json:"size"`
	}
	if err := c.RPC(ctx, []string{"artifacts", "get"}, map[string]any{"botId": bot, "artifactId": id}, &result); err != nil {
		return nil, err
	}
	if len(result.ContentBase64) > (MaxBytes+2)/3*4 {
		return nil, Rejected("Attachment exceeds the bridge's 10 MiB limit.")
	}
	data, err := base64.StdEncoding.DecodeString(result.ContentBase64)
	if err != nil {
		return nil, fmt.Errorf("invalid artifact content: %w", err)
	}
	if len(data) > MaxBytes {
		return nil, Rejected("Attachment exceeds the bridge's 10 MiB limit.")
	}
	if result.Size == nil || *result.Size != int64(len(data)) {
		return nil, fmt.Errorf("invalid artifact size")
	}
	name, err := Filename(result.Name)
	if err != nil {
		return nil, err
	}
	mime, err := MIMEType(result.MIMEType)
	if err != nil {
		return nil, err
	}
	return &Media{Name: name, MIME: mime, Data: data}, nil
}

// Filename keeps the last path component and rejects unsafe names.
func Filename(value string) (string, error) {
	name := value
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name == "" || len(name) > 255 || name == "." || name == ".." || strings.IndexFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", Rejected("Invalid attachment filename.")
	}
	return name, nil
}

// MIMEType normalizes a content type and rejects anything that is not a bare
// type/subtype.
func MIMEType(value string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(strings.SplitN(value, ";", 2)[0]))
	ok := len(v) <= 128 && strings.Count(v, "/") == 1 && !strings.HasPrefix(v, "/") && !strings.HasSuffix(v, "/")
	for _, b := range []byte(v) {
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || strings.IndexByte("/.-+", b) >= 0) {
			ok = false
		}
	}
	if !ok {
		return "", Rejected("Invalid attachment MIME type.")
	}
	return v, nil
}
