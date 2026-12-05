//go:build !agentdist

package agentdist

import "embed"

// Development builds carry no agent binaries (see embed.go).
var binaries embed.FS

const embedded = false
