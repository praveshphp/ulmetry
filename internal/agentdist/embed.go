//go:build agentdist

package agentdist

import "embed"

// Release builds (`make release`, build tag agentdist) carry the Linux
// agents, copied into bin/ just before the build, so a server can hand
// them to install.sh and nothing else needs hosting.
//
//go:embed bin/ulm-agent-linux-amd64 bin/ulm-agent-linux-arm64
var binaries embed.FS

const embedded = true
