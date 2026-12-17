package connector

import (
	"context"
	"fmt"
	"strings"

	"go.mau.fi/util/l10n"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

const tokenFlowID = "token"

func (rc *RakazoConnector) GetLoginFlows() []bridgev2.LoginFlow {
	return []bridgev2.LoginFlow{{
		Name:        l10n.Unlocalized("Rakazo token"),
		Description: l10n.Unlocalized("Log in with your Rakazo server URL and an API bearer token"),
		ID:          tokenFlowID,
	}}
}

func (rc *RakazoConnector) CreateLogin(ctx context.Context, user *bridgev2.User, flowID string) (bridgev2.LoginProcess, error) {
	if flowID != tokenFlowID {
		return nil, fmt.Errorf("unknown login flow %q", flowID)
	}
	return &TokenLogin{User: user, Connector: rc}, nil
}

// TokenLogin asks for the server URL, a bearer token and an optional Space.
type TokenLogin struct {
	User      *bridgev2.User
	Connector *RakazoConnector
}

var _ bridgev2.LoginProcessUserInput = (*TokenLogin)(nil)

func (tl *TokenLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeUserInput,
		StepID:       "com.github.jameswagar.matrix-rakazo.token",
		Instructions: l10n.Unlocalized("Enter your Rakazo server URL and bearer token. Leave the Space empty to use the token's default Space."),
		UserInputParams: &bridgev2.LoginUserInputParams{
			Fields: []bridgev2.LoginInputDataField{
				{Type: bridgev2.LoginInputFieldTypeURL, ID: "url", Name: l10n.Unlocalized("Rakazo server URL")},
				{Type: bridgev2.LoginInputFieldTypeToken, ID: "token", Name: l10n.Unlocalized("Bearer token")},
				{Type: bridgev2.LoginInputFieldTypeUsername, ID: "space_id", Name: l10n.Unlocalized("Space ID (optional)")},
			},
		},
	}, nil
}

func (tl *TokenLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	meta, space, err := verifyLogin(ctx, input["url"], input["token"], strings.TrimSpace(input["space_id"]))
	if err != nil {
		return nil, err
	}
	login, err := tl.User.NewLogin(ctx, &database.UserLogin{
		ID:         makeLoginID(meta.UserID, meta.SpaceID),
		RemoteName: fmt.Sprintf("%s (%s)", space.Name, meta.UserID),
		Metadata:   meta,
	}, &bridgev2.NewLoginParams{
		DeleteOnConflict: true,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to save login: %w", err)
	}
	login.Client.Connect(login.Log.WithContext(context.WithoutCancel(ctx)))
	return &bridgev2.LoginStep{
		Type:         bridgev2.LoginStepTypeComplete,
		StepID:       "com.github.jameswagar.matrix-rakazo.complete",
		Instructions: l10n.Unlocalized(fmt.Sprintf("Logged in to the Rakazo Space %q.", space.Name)),
		CompleteParams: &bridgev2.LoginCompleteParams{
			UserLoginID: login.ID,
			UserLogin:   login,
		},
	}, nil
}

func (tl *TokenLogin) Cancel() {}

// verifyLogin checks the token against Rakazo and resolves the Space. A token
// that resolves to a different Space than requested is refused.
func verifyLogin(ctx context.Context, url, token, space string) (*UserLoginMetadata, *rakazo.Space, error) {
	client, err := rakazo.New(url, token, space)
	if err != nil {
		return nil, nil, err
	}
	me, err := client.Me(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("token check failed: %w", err)
	}
	if space == "" {
		space = me.SpaceID
	}
	if space == "" {
		return nil, nil, fmt.Errorf("rakazo did not report a Space for this token; enter a Space ID")
	}
	current, err := client.WithSpace(space).CurrentSpace(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("space check failed: %w", err)
	}
	if current.ID != space {
		return nil, nil, fmt.Errorf("the token resolved to a different Space")
	}
	return &UserLoginMetadata{
		URL:     strings.TrimRight(strings.TrimSpace(url), "/"),
		Token:   strings.TrimSpace(token),
		SpaceID: space,
		UserID:  me.UserID,
	}, current, nil
}

func makeLoginID(userID, spaceID string) networkid.UserLoginID {
	return networkid.UserLoginID(userID + "/" + spaceID)
}
