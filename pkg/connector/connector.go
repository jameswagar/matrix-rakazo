// Package connector implements the mautrix bridgev2 network connector for
// Rakazo: each selected Rakazo agent becomes a DM with a ghost user. End-to-
// bridge encryption, double puppeting, backfill and the Matrix side of media
// are provided by mautrix-go; this package only speaks Rakazo.
package connector

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"go.mau.fi/util/configupgrade"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
)

//go:embed example-config.yaml
var ExampleConfig string

// Config is the `network:` section of the bridge config.
type Config struct {
	// PollInterval is how often each agent thread is checked for new
	// completed messages, as a Go duration ("5s").
	PollInterval string `yaml:"poll_interval"`
	// ResyncInterval is how often agent names, colors and the agent list are
	// re-read, as a Go duration ("5m").
	ResyncInterval string `yaml:"resync_interval"`
	// Agents chooses which Rakazo agents become chats.
	Agents AgentSelection `yaml:"agents"`

	pollInterval   time.Duration
	resyncInterval time.Duration
}

// AgentSelection mirrors rakazo-drawbridge's selection rules. All selects
// every active agent; otherwise the union of IDs, Names and (if Fleet) the
// fleet orchestrator with its direct children is selected.
type AgentSelection struct {
	All   bool     `yaml:"all"`
	IDs   []string `yaml:"ids"`
	Names []string `yaml:"names"`
	Fleet bool     `yaml:"fleet"`
}

func (c *Config) validate() error {
	var err error
	if c.pollInterval, err = parseInterval(c.PollInterval, 5*time.Second, time.Second); err != nil {
		return fmt.Errorf("network.poll_interval: %w", err)
	}
	if c.resyncInterval, err = parseInterval(c.ResyncInterval, 5*time.Minute, 30*time.Second); err != nil {
		return fmt.Errorf("network.resync_interval: %w", err)
	}
	return nil
}

func parseInterval(value string, def, minimum time.Duration) (time.Duration, error) {
	if value == "" {
		return def, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, err
	}
	if d < minimum {
		return 0, fmt.Errorf("must be at least %s", minimum)
	}
	return d, nil
}

func upgradeConfig(helper configupgrade.Helper) {
	helper.Copy(configupgrade.Str, "poll_interval")
	helper.Copy(configupgrade.Str, "resync_interval")
	helper.Copy(configupgrade.Bool, "agents", "all")
	helper.Copy(configupgrade.List, "agents", "ids")
	helper.Copy(configupgrade.List, "agents", "names")
	helper.Copy(configupgrade.Bool, "agents", "fleet")
}

// RakazoConnector is the bridgev2.NetworkConnector.
type RakazoConnector struct {
	Bridge *bridgev2.Bridge
	Config Config
}

var _ bridgev2.NetworkConnector = (*RakazoConnector)(nil)

func (rc *RakazoConnector) Init(bridge *bridgev2.Bridge) { rc.Bridge = bridge }

func (rc *RakazoConnector) Start(ctx context.Context) error { return rc.Config.validate() }

func (rc *RakazoConnector) GetName() bridgev2.BridgeName {
	return bridgev2.BridgeName{
		DisplayName:      "Rakazo",
		NetworkURL:       "https://rakazo.com",
		NetworkID:        "rakazo",
		BeeperBridgeType: "github.com/jameswagar/matrix-rakazo",
		DefaultPort:      29360,
	}
}

func (rc *RakazoConnector) GetConfig() (string, any, configupgrade.Upgrader) {
	return ExampleConfig, &rc.Config, configupgrade.SimpleUpgrader(upgradeConfig)
}

func (rc *RakazoConnector) GetCapabilities() *bridgev2.NetworkGeneralCapabilities {
	return &bridgev2.NetworkGeneralCapabilities{}
}

func (rc *RakazoConnector) GetBridgeInfoVersion() (info, capabilities int) { return 1, 1 }

func (rc *RakazoConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal:    func() any { return &PortalMetadata{} },
		Message:   func() any { return &MessageMetadata{} },
		UserLogin: func() any { return &UserLoginMetadata{} },
	}
}

func (rc *RakazoConnector) LoadUserLogin(ctx context.Context, login *bridgev2.UserLogin) error {
	client, err := newClient(rc, login)
	if err != nil {
		return err
	}
	login.Client = client
	return nil
}

// UserLoginMetadata is the persisted Rakazo session.
type UserLoginMetadata struct {
	URL     string `json:"url"`
	Token   string `json:"token"`
	SpaceID string `json:"space_id"`
	UserID  string `json:"user_id"`
}

// PortalMetadata is per-agent bridge state.
type PortalMetadata struct {
	// Cursor is the highest Rakazo sequence handled in this chat.
	Cursor int64 `json:"cursor,omitempty"`
	// Runs maps a Rakazo run started from Matrix to the Matrix thread it was
	// started in, so the agent's reply lands in the same thread.
	Runs map[string]RunRoute `json:"runs,omitempty"`
}

// RunRoute is where an agent run's replies belong.
type RunRoute struct {
	ThreadRoot string `json:"thread_root,omitempty"`
	Created    int64  `json:"created"`
}

// MessageMetadata is per-message bridge state.
type MessageMetadata struct {
	Seq int64 `json:"seq,omitempty"`
}

// CopyFrom satisfies bridgev2's metadata merging for edits.
func (m *MessageMetadata) CopyFrom(other any) {
	if o, ok := other.(*MessageMetadata); ok && o != nil && o.Seq != 0 {
		m.Seq = o.Seq
	}
}
