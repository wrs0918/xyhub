package security

import (
	"encoding/json"
	"regexp"
	"strings"
)

const Mask = "***"

var (
	pskPattern        = regexp.MustCompile(`psk_[A-Za-z0-9_\-]{6,}`)
	xyTokenPattern    = regexp.MustCompile(`xy_[A-Za-z0-9_\-]{12,}`)
	bearerPattern     = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-]{8,}`)
	sensitiveHeaderRe = regexp.MustCompile(`(?i)(auth|key|token|secret|password|cookie|sign)`)
)

// Redact replaces explicit secret strings (length >= 4) and common token
// patterns (psk_..., xy_..., Bearer ...) with "***".
func Redact(text string, secrets ...string) string {
	out := text
	for _, s := range secrets {
		if len(s) >= 4 {
			out = strings.ReplaceAll(out, s, Mask)
		}
	}
	out = pskPattern.ReplaceAllString(out, Mask)
	out = xyTokenPattern.ReplaceAllString(out, Mask)
	out = bearerPattern.ReplaceAllString(out, "${1}"+Mask)
	return out
}

// RedactConfig returns a deep copy of a supplier config map with sensitive
// static HTTP header values replaced by "***".
func RedactConfig(cfg map[string]any) map[string]any {
	out := cloneMap(cfg)
	if headers, ok := out["headers"].(map[string]any); ok {
		for k, v := range headers {
			if s, ok := v.(string); ok && sensitiveHeaderRe.MatchString(k) && !strings.Contains(s, "{api_key}") {
				headers[k] = Mask
			}
		}
	}
	return out
}

// MergeConfig merges a UI-submitted config over a stored one; header values
// equal to "***" preserve the previously stored secret.
func MergeConfig(oldCfg, newCfg map[string]any) map[string]any {
	merged := cloneMap(newCfg)
	newHeaders, okNew := merged["headers"].(map[string]any)
	oldHeaders, okOld := oldCfg["headers"].(map[string]any)
	if okNew && okOld {
		for k, v := range newHeaders {
			if s, ok := v.(string); ok && s == Mask {
				if prev, exists := oldHeaders[k]; exists {
					newHeaders[k] = prev
				}
			}
		}
	}
	return merged
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}
