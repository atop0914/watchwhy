// Package docs embeds the documentation files that automated checks read.
//
// json-schema.md is embedded so a checker run from any working directory (a
// compiled test binary, a container, a CI checkout) reads the same bytes; an
// embed directive also makes a missing file a build failure rather than a
// silently empty check.
package docs

import "embed"

// Files holds the embedded documentation.
//
//go:embed json-schema.md
var Files embed.FS
