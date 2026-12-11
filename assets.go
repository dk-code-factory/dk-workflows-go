// Package workflows embeds reviewed upstream contracts and native skill assets.
package workflows

import "embed"

//go:embed upstream/schemas upstream/codex/skills upstream/inventory.json
var Assets embed.FS
