// Package skills holds the AI agent skill that ships with the CLI.
package skills

import "embed"

// Name is the directory name agents know the skill by.
const Name = "incidentflow"

//go:embed incidentflow
var Files embed.FS
