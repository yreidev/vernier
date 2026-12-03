package vernier

import _ "embed"

// EmbeddedChangelog embeds docs/CHANGELOG.md into the compiled binary so offline
// "What's New" notes and CI version assertions work without network access.
//
//go:embed docs/CHANGELOG.md
var EmbeddedChangelog string
