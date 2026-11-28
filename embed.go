// Package agora carries the repository files the server publishes as they
// are: the user-facing documentation in docs/, served at /docs (issue
// 0054), and the pipeline's worked example, Agora's own scripts/verify.sh
// and .agora/config.json. Only the files named here are in the binary, so a
// page that is not on the list (handoff.md, deploy.md, design.md, the
// specs) cannot be served by guessing its URL. internal/docsite renders
// them; its page list must name the same files (TestEmbeddedMatchesPages).
package agora

import "embed"

// Docs holds the published documents, their screenshots and the examples.
//
//go:embed docs/getting-started.md docs/kolo.md docs/hosted-agents.md docs/remote-agents.md
//go:embed docs/teams.md docs/standard-teams.md docs/pipeline-setup.md docs/broker.md docs/api.md
//go:embed docs/notifications.md docs/invites.md docs/configuration.md
//go:embed docs/screenshots/*.png
//go:embed scripts/verify.sh .agora/config.json
var Docs embed.FS

// Skills holds the agent skills the server publishes at /skills (issue
// 0056): skills/agora, the canonical copy of the Agora skill. Package
// skills serves it and builds its manifest and tarball.
//
//go:embed skills/agora
var Skills embed.FS
