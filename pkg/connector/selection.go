package connector

import (
	"strings"

	"github.com/jameswagar/matrix-rakazo/pkg/rakazo"
)

const fleetSpawnKey = "fleet-orch-v1"

// selectBots returns the selected active agents in a stable order: fleet
// roots and their children first, then names, then explicit IDs. It is the
// selection rule from rakazo-drawbridge's select_bot_ids, plus `all`.
func selectBots(bots []rakazo.Bot, sel AgentSelection) []rakazo.Bot {
	var active []rakazo.Bot
	for _, b := range bots {
		if !b.Archived() && b.ID != "" {
			active = append(active, b)
		}
	}
	if sel.All {
		return active
	}
	seen := map[string]bool{}
	var out []rakazo.Bot
	push := func(b rakazo.Bot) {
		if !seen[b.ID] {
			seen[b.ID] = true
			out = append(out, b)
		}
	}
	if sel.Fleet {
		for _, root := range active {
			if (root.SpawnKey != nil && *root.SpawnKey == fleetSpawnKey) || root.Name == "Fleet Orchestrator" {
				push(root)
				for _, child := range active {
					if child.ParentBotID != nil && *child.ParentBotID == root.ID {
						push(child)
					}
				}
			}
		}
	}
	for _, name := range sel.Names {
		for _, b := range active {
			if strings.EqualFold(b.Name, name) {
				push(b)
			}
		}
	}
	for _, id := range sel.IDs {
		for _, b := range active {
			if b.ID == id {
				push(b)
			}
		}
	}
	return out
}
