package hub

import (
	"github.com/askolesov/claude-mux/internal/migrate"
)

// hubChain upgrades hub.json, one version each, from version 2, which
// v0.7.0 wrote. Never remove or change a step once released: add the next
// one, and a test with a file of the version before it.
var hubChain = migrate.Chain{First: 2, Steps: []migrate.Step{
	// 2 → 3: v0.8 keys environments by an id, and a name is only their
	// label. Each gets an id, local the fixed localID. The page's last
	// directory and address, which it keeps by environment (lastCwd and
	// lastUrl in settings.page), move from the names to the ids here rather
	// than in a step of the page's own: here the names and the ids are in
	// the same file, so the move is exact and done once, whichever window
	// opens first.
	func(doc map[string]any) error {
		envs := migrate.List(doc, "environments")
		ids := map[string]string{} // by name
		for _, e := range envs {
			id := newEnvID()
			if e["kind"] == string(KindLocal) {
				id = localID
			}
			e["id"] = id
			if name, ok := e["name"].(string); ok {
				ids[name] = id
			}
		}
		migrate.SetList(doc, "environments", envs)
		settings, _ := doc["settings"].(map[string]any)
		page, _ := settings["page"].(map[string]any)
		for _, k := range []string{"lastCwd", "lastUrl"} {
			byName, ok := page[k].(map[string]any)
			if !ok {
				continue
			}
			byID := map[string]any{}
			for name, v := range byName {
				if id, ok := ids[name]; ok {
					byID[id] = v
				}
			}
			page[k] = byID
		}
		return nil
	},
}}
