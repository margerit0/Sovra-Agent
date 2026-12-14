package provider

import (
	"strings"
	"unicode/utf8"
)

// InputFingerprint 固定准备和交接两端使用相同的文本协议。
func InputFingerprint(client, text string) (string, error) {
	if len(text) == 0 || len(text) > 32<<10 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", ErrUsageIdentity
	}
	var fingerprint string
	switch client {
	case "codex":
		fingerprint = CodexInputFingerprint(text)
	case "claude":
		fingerprint = ClaudeInputFingerprint(text)
	default:
		return "", ErrUsageIdentity
	}
	return fingerprint, nil
}
