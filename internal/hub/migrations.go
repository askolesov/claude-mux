package hub

import (
	"github.com/askolesov/claude-mux/internal/migrate"
)

// hubChain upgrades hub.json, one version each, from version 2, which
// v0.7.0 wrote; it has no steps since. Never remove or change a step once
// released: add the next one, and a test with a file of the version before
// it.
var hubChain = migrate.Chain{First: 2}
