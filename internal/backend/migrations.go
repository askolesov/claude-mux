package backend

import (
	"github.com/askolesov/claude-mux/internal/migrate"
)

// stateChain upgrades backend.json, one version each, from version 2, which
// v0.7.0 wrote. Never remove or change a step once released: add the next
// one, and a test with a file of the version before it.
var stateChain = migrate.Chain{First: 2, Steps: []migrate.Step{
	// 2 → 3: v0.8 tabs have a kind; every tab before ran claude, and its
	// claudeSessionId becomes agentSessionId.
	func(doc map[string]any) error {
		sessions := migrate.List(doc, "sessions")
		for _, s := range sessions {
			s["kind"] = string(KindClaude)
			if id, ok := s["claudeSessionId"]; ok {
				s["agentSessionId"] = id
				delete(s, "claudeSessionId")
			}
		}
		migrate.SetList(doc, "sessions", sessions)
		return nil
	},
	// 3 → 4: v0.8 keeps a tab's own startup message as the global one is
	// kept, {enabled, message}: resume "custom" was on, "off" off, and
	// resumeMessage the text.
	func(doc map[string]any) error {
		sessions := migrate.List(doc, "sessions")
		for _, s := range sessions {
			mode, _ := s["resume"].(string)
			msg, _ := s["resumeMessage"].(string)
			s["startupMessage"] = map[string]any{"enabled": mode == "custom", "message": msg}
			delete(s, "resume")
			delete(s, "resumeMessage")
		}
		migrate.SetList(doc, "sessions", sessions)
		return nil
	},
}}
