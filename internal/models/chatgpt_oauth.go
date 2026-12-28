package models

import (
	"regexp"
	"time"
)

const ChatGPTCallback = "https://chatgpt.com/connector_platform_oauth_redirect"

var legacyChatGPT = regexp.MustCompile(`^https://(chatgpt\.com|chat\.openai\.com)/connector/oauth/[A-Za-z0-9_-]{1,160}$`)
var chatGPTPath = regexp.MustCompile(`^https://chatgpt\.com/([A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+$`)

func IsChatGPTCallback(uri string) bool {
	return uri == ChatGPTCallback || legacyChatGPT.MatchString(uri) || uri == "https://chatgpt.com/connector/oauth_callback"
}

// Only simple HTTPS paths on the exact origin may be presented for manual review.
func ReviewableChatGPTCallback(uri string) bool {
	return len(uri) <= 256 && chatGPTPath.MatchString(uri)
}

// The empty slot holds the latest proposal. Approved slots are exact additional
// callbacks. ClientID zero denotes the original project-level configuration.
type ChatGPTCallbackReview struct {
	ProjectID uint   `gorm:"primaryKey;autoIncrement:false"`
	ClientID  uint   `gorm:"primaryKey;autoIncrement:false"`
	Slot      string `gorm:"primaryKey"`
	Reference string `gorm:"uniqueIndex"`
	Original  string
	Candidate string
	UpdatedAt time.Time
}
