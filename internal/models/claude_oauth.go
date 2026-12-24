package models

import "strconv"

const ClaudeCallback = "https://claude.ai/api/mcp/auth_callback"
const ClaudeClientPrefix = "mcpbox-claude-"

// The public identifier is independent of the display name and the secret.
func ClaudeClientID(id uint) string {
	return ClaudeClientPrefix + strconv.FormatUint(uint64(id), 10)
}
