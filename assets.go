// Package workflows embeds reviewed upstream contracts and native skill assets.
package workflows

import "embed"

//go:embed upstream/schemas upstream/codex/skills upstream/inventory.json upstream/docs/prose-cleanup.md upstream/docs/pr/default-completion.md upstream/runtime/dk-issue/references/field-schema.md upstream/runtime/dk-pr-description/references upstream/runtime/dk-pr-decisions/references
var Assets embed.FS
