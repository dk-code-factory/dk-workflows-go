// Package workflows embeds reviewed upstream contracts and native skill assets.
package workflows

import "embed"

//go:embed upstream/schemas upstream/codex/skills upstream/inventory.json upstream/docs/prose-cleanup.md upstream/runtime/dk-issue/references/field-schema.md
var Assets embed.FS
