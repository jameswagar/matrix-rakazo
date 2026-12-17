// Command matrix-rakazo is a mautrix bridgev2 bridge between Rakazo agents
// and Matrix (including Beeper), with end-to-bridge encryption.
package main

import (
	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"

	"github.com/jameswagar/matrix-rakazo/pkg/connector"
)

// Build metadata, injected by build.sh.
var (
	Tag       = "unknown"
	Commit    = "unknown"
	BuildTime = "unknown"
	Version   = "0.1.0"
)

func main() {
	m := mxmain.BridgeMain{
		Name:        "matrix-rakazo",
		Description: "A Matrix-Rakazo bridge",
		URL:         "https://github.com/jameswagar/matrix-rakazo",
		Version:     Version,
		Connector:   &connector.RakazoConnector{},
	}
	m.InitVersion(Tag, Commit, BuildTime)
	m.Run()
}
