package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"

	"github.com/jameswagar/matrix-rakazo/pkg/avatar"
	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

// Client is the bridgev2.NetworkAPI for one Rakazo login.
type Client struct {
	Main  *RakazoConnector
	Login *bridgev2.UserLogin
	API   *rakazo.Client
	Meta  *UserLoginMetadata

	stop context.CancelFunc
	wg   sync.WaitGroup

	mu          sync.Mutex
	me          *rakazo.Me
	bots        map[string]rakazo.Bot
	selected    map[string]bool
	chats       map[string]*chatState
	lastResync  time.Time
	resyncedFor map[string]string
}

// chatState tracks delivery progress for one agent chat. cursor is the
// highest sequence known to be handled; queued is the highest sequence handed
// to the portal queue; failedAt is the lowest sequence whose handling failed
// since the last retry. The cursor never moves past a failure, so a message
// that failed is retried before anything after it is considered delivered.
type chatState struct {
	mu       sync.Mutex
	cursor   int64
	queued   int64
	failedAt int64
	loaded   bool
}

// record applies one handling outcome and reports whether the cursor moved.
// A failure pins the cursor below it until the next retry; a success only
// moves the cursor forward and never past a recorded failure.
func (st *chatState) record(seq int64, ok bool) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !ok {
		if st.failedAt == 0 || seq < st.failedAt {
			st.failedAt = seq
		}
		return false
	}
	if (st.failedAt != 0 && seq > st.failedAt) || seq <= st.cursor {
		return false
	}
	st.cursor = seq
	return true
}

var (
	_ bridgev2.NetworkAPI                      = (*Client)(nil)
	_ bridgev2.BackfillingNetworkAPI           = (*Client)(nil)
	_ bridgev2.BackfillingNetworkAPIWithLimits = (*Client)(nil)
)

func newClient(rc *RakazoConnector, login *bridgev2.UserLogin) (*Client, error) {
	meta, ok := login.Metadata.(*UserLoginMetadata)
	if !ok || meta == nil || meta.Token == "" {
		return nil, fmt.Errorf("login has no Rakazo session")
	}
	api, err := rakazo.New(meta.URL, meta.Token, meta.SpaceID)
	if err != nil {
		return nil, err
	}
	return &Client{
		Main:        rc,
		Login:       login,
		API:         api,
		Meta:        meta,
		bots:        map[string]rakazo.Bot{},
		selected:    map[string]bool{},
		chats:       map[string]*chatState{},
		resyncedFor: map[string]string{},
	}, nil
}

func (c *Client) Connect(ctx context.Context) {
	c.Login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})
	if c.stop != nil {
		c.stop()
		c.wg.Wait()
	}
	ctx, c.stop = context.WithCancel(context.WithoutCancel(ctx))
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.run(ctx)
	}()
}

func (c *Client) Disconnect() {
	if c.stop != nil {
		c.stop()
		c.wg.Wait()
		c.stop = nil
	}
}

func (c *Client) IsLoggedIn() bool { return c.Meta != nil && c.Meta.Token != "" }

func (c *Client) LogoutRemote(ctx context.Context) {
	// Rakazo bearer tokens are managed in Rakazo; logging out only forgets it.
	c.Disconnect()
}

func (c *Client) IsThisUser(ctx context.Context, userID networkid.UserID) bool {
	return userID == c.userGhostID()
}

func (c *Client) userGhostID() networkid.UserID {
	return networkid.UserID("user:" + c.Meta.UserID)
}

func (c *Client) portalKey(botID string) networkid.PortalKey {
	return networkid.PortalKey{ID: networkid.PortalID(botID), Receiver: c.Login.ID}
}

func (c *Client) state(botID string) *chatState {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.chats[botID]
	if !ok {
		s = &chatState{}
		c.chats[botID] = s
	}
	return s
}

func (c *Client) run(ctx context.Context) {
	log := zerolog.Ctx(ctx).With().Str("component", "rakazo poller").Logger()
	ctx = log.WithContext(ctx)
	backoff := c.Main.Config.pollInterval
	connected := false
	for {
		err := c.tick(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, rakazo.ErrUnauthorized):
			log.Err(err).Msg("Rakazo token rejected")
			c.Login.BridgeState.Send(status.BridgeState{
				StateEvent: status.StateBadCredentials,
				Error:      "rakazo-unauthorized",
				Message:    "Rakazo rejected the bearer token; log in again with a new token.",
			})
			connected = false
			backoff = min(backoff*2, 5*time.Minute)
		case err != nil:
			log.Err(err).Msg("Rakazo sync failed")
			c.Login.BridgeState.Send(status.BridgeState{
				StateEvent: status.StateTransientDisconnect,
				Error:      "rakazo-sync-failed",
				Message:    err.Error(),
			})
			connected = false
			backoff = min(backoff*2, 2*time.Minute)
		default:
			if !connected {
				c.Login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnected})
				connected = true
			}
			backoff = c.Main.Config.pollInterval
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

// tick refreshes the agent list when due, then delivers new completed
// messages for every selected agent. The first error stops the tick so a
// broken agent is visible in the bridge state instead of silently skipped.
func (c *Client) tick(ctx context.Context) error {
	if err := c.resyncIfDue(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	var bots []rakazo.Bot
	for id := range c.selected {
		bots = append(bots, c.bots[id])
	}
	c.mu.Unlock()
	var firstErr error
	for _, bot := range bots {
		if err := c.syncBot(ctx, bot); err != nil {
			zerolog.Ctx(ctx).Err(err).Str("bot_id", bot.ID).Msg("Agent sync failed")
			if firstErr == nil {
				firstErr = fmt.Errorf("agent %s: %w", bot.Name, err)
			}
		}
	}
	return firstErr
}

func (c *Client) resyncIfDue(ctx context.Context) error {
	c.mu.Lock()
	due := c.me == nil || time.Since(c.lastResync) >= c.Main.Config.resyncInterval
	c.mu.Unlock()
	if !due {
		return nil
	}
	me, err := c.API.Me(ctx)
	if err != nil {
		return err
	}
	if me.UserID != c.Meta.UserID {
		return fmt.Errorf("rakazo token now belongs to a different user")
	}
	space, err := c.API.CurrentSpace(ctx)
	if err != nil {
		return err
	}
	if space.ID != c.Meta.SpaceID {
		return fmt.Errorf("rakazo token resolved to a different Space")
	}
	bots, err := c.API.Bots(ctx)
	if err != nil {
		return err
	}
	selected := selectBots(bots, c.Main.Config.Agents)
	c.mu.Lock()
	c.me = me
	c.bots = map[string]rakazo.Bot{}
	for _, b := range bots {
		c.bots[b.ID] = b
	}
	c.selected = map[string]bool{}
	for _, b := range selected {
		c.selected[b.ID] = true
	}
	c.lastResync = time.Now()
	c.mu.Unlock()
	for _, bot := range selected {
		if err = c.ensureChat(ctx, bot); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) avatarStyle() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.me == nil {
		return "organic"
	}
	return c.me.AvatarStyle
}

func (c *Client) profileHash(bot rakazo.Bot) string {
	return shortHash("profile-v1", bot.ID, bot.Name, bot.Color, bot.Description, c.avatarStyle())
}

// ensureChat creates the agent's chat, or resyncs it when the agent's
// profile changed. A new chat records the current thread head as its
// baseline: older messages arrive through backfill, newer ones live.
func (c *Client) ensureChat(ctx context.Context, bot rakazo.Bot) error {
	hash := c.profileHash(bot)
	c.mu.Lock()
	unchanged := c.resyncedFor[bot.ID] == hash
	c.mu.Unlock()
	portal, err := c.Main.Bridge.GetExistingPortalByKey(ctx, c.portalKey(bot.ID))
	if err != nil {
		return err
	}
	if unchanged && portal != nil && portal.MXID != "" {
		return nil
	}
	var baseline int64 = -1
	if portal == nil || portal.MXID == "" {
		snapshot, err := c.API.Snapshot(ctx, bot.ID)
		if err != nil {
			return err
		}
		if snapshot.Busy() {
			// Wait for a completed-message baseline, as the Rust bridge does.
			zerolog.Ctx(ctx).Info().Str("bot_id", bot.ID).Msg("Agent is busy; delaying chat creation")
			return nil
		}
		baseline = snapshot.MaxSeq()
	}
	info := c.chatInfo(bot)
	res := c.Login.QueueRemoteEvent(&chatResync{
		ChatResync: newChatResync(c, bot, info),
		onSuccess: func(ctx context.Context, portal *bridgev2.Portal) {
			if baseline < 0 {
				return
			}
			meta := portal.Metadata.(*PortalMetadata)
			if meta.Cursor < baseline {
				meta.Cursor = baseline
				if err := portal.Save(ctx); err != nil {
					zerolog.Ctx(ctx).Err(err).Msg("Failed to save chat baseline")
				}
			}
			st := c.state(bot.ID)
			st.mu.Lock()
			if st.cursor < baseline {
				st.cursor, st.queued, st.loaded = baseline, baseline, true
			}
			st.mu.Unlock()
		},
	})
	if !res.Success {
		return fmt.Errorf("queue chat resync: %w", res.Error)
	}
	c.mu.Lock()
	c.resyncedFor[bot.ID] = hash
	c.mu.Unlock()
	return nil
}

func (c *Client) syncBot(ctx context.Context, bot rakazo.Bot) error {
	portal, err := c.Main.Bridge.GetExistingPortalByKey(ctx, c.portalKey(bot.ID))
	if err != nil {
		return err
	}
	if portal == nil || portal.MXID == "" {
		return nil // chat creation is queued or waiting for a baseline
	}
	st := c.state(bot.ID)
	st.mu.Lock()
	if !st.loaded {
		st.cursor = portal.Metadata.(*PortalMetadata).Cursor
		st.queued = st.cursor
		st.loaded = true
	}
	if st.failedAt != 0 {
		// Retry from the last delivered message. Anything that succeeded
		// after the failure is already in the database and is deduplicated.
		st.queued, st.failedAt = st.cursor, 0
	}
	from := st.queued
	st.mu.Unlock()

	snapshot, err := c.API.Snapshot(ctx, bot.ID)
	if err != nil {
		return err
	}
	if snapshot.Busy() {
		return nil // only completed messages are bridged
	}
	through := snapshot.MaxSeq()
	if through <= from {
		return nil
	}
	messages, err := c.API.After(ctx, bot.ID, from)
	if err != nil {
		return err
	}
	for i := range messages {
		msg := messages[i]
		if msg.Seq > through {
			break
		}
		evt := c.remoteEventFor(ctx, portal, bot.ID, &msg, st)
		if evt == nil {
			// Nothing to bridge (system or tool rows). The cursor is left at
			// the last delivered message: it is only written from the
			// portal's event loop, and re-reading skipped rows after a
			// restart or retry is harmless.
			st.mu.Lock()
			st.queued = max(st.queued, msg.Seq)
			st.mu.Unlock()
			continue
		}
		res := c.Login.QueueRemoteEvent(evt)
		if !res.Success {
			return fmt.Errorf("queue message %d: %w", msg.Seq, res.Error)
		}
		st.mu.Lock()
		st.queued = max(st.queued, msg.Seq)
		st.mu.Unlock()
	}
	return nil
}

// advance records the outcome of handling one sequence.
func (c *Client) advance(ctx context.Context, portal *bridgev2.Portal, st *chatState, seq int64, ok bool) {
	if !st.record(seq, ok) {
		return
	}
	meta := portal.Metadata.(*PortalMetadata)
	if meta.Cursor < seq {
		meta.Cursor = seq
		if err := portal.Save(ctx); err != nil {
			zerolog.Ctx(ctx).Err(err).Msg("Failed to save delivery cursor")
		}
	}
}

func (c *Client) chatInfo(bot rakazo.Bot) *bridgev2.ChatInfo {
	dm := database.RoomTypeDM
	ghost := networkid.UserID(bot.ID)
	power := 50
	userInfo := c.userInfo(bot)
	var topic *string
	if bot.Description != "" {
		topic = &bot.Description
	}
	return &bridgev2.ChatInfo{
		Name:        &bot.Name,
		Topic:       topic,
		Avatar:      userInfo.Avatar,
		Type:        &dm,
		CanBackfill: true,
		Members: &bridgev2.ChatMemberList{
			IsFull:      true,
			OtherUserID: ghost,
			MemberMap: bridgev2.ChatMemberMap{
				ghost: {
					EventSender: bridgev2.EventSender{Sender: ghost},
					Membership:  event.MembershipJoin,
					UserInfo:    userInfo,
				},
				c.userGhostID(): {
					EventSender: bridgev2.EventSender{IsFromMe: true, SenderLogin: c.Login.ID, Sender: c.userGhostID()},
					Membership:  event.MembershipJoin,
					PowerLevel:  &power,
				},
			},
		},
	}
}

func (c *Client) userInfo(bot rakazo.Bot) *bridgev2.UserInfo {
	isBot := true
	style := c.avatarStyle()
	name := bot.Name
	return &bridgev2.UserInfo{
		Name:        &name,
		IsBot:       &isBot,
		Identifiers: []string{"rakazo:" + bot.ID},
		Avatar: &bridgev2.Avatar{
			ID: networkid.AvatarID(shortHash("avatar-v1", bot.ID, bot.Color, style)),
			Get: func(ctx context.Context) ([]byte, error) {
				img, err := avatar.Render(bot.ID, bot.Color, style)
				if err != nil {
					return nil, err
				}
				return img.Data, nil
			},
		},
	}
}

func (c *Client) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	bot, err := c.bot(ctx, string(portal.ID))
	if err != nil {
		return nil, err
	}
	return c.chatInfo(bot), nil
}

func (c *Client) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	if ghost.ID == c.userGhostID() {
		return nil, nil
	}
	bot, err := c.bot(ctx, string(ghost.ID))
	if err != nil {
		return nil, err
	}
	return c.userInfo(bot), nil
}

func (c *Client) bot(ctx context.Context, id string) (rakazo.Bot, error) {
	c.mu.Lock()
	bot, ok := c.bots[id]
	c.mu.Unlock()
	if ok {
		return bot, nil
	}
	bots, err := c.API.Bots(ctx)
	if err != nil {
		return rakazo.Bot{}, err
	}
	for _, b := range bots {
		if b.ID == id {
			c.mu.Lock()
			c.bots[id] = b
			c.mu.Unlock()
			return b, nil
		}
	}
	return rakazo.Bot{}, fmt.Errorf("agent %s is not visible in this Space", id)
}

func shortHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}
