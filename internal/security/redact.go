package security

import (
	"bytes"
	"encoding/json"
	"net/url"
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

func isSensitiveConfigKey(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "" || strings.HasSuffix(lk, "_path") || strings.HasSuffix(lk, "_paths") {
		return false
	}
	return sensitiveHeaderRe.MatchString(lk)
}

func isHTTPURLString(s string) bool {
	ls := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(ls, "http://") || strings.HasPrefix(ls, "https://")
}

func containsMaskPlaceholder(s string) bool {
	trimmed := strings.TrimSpace(s)
	return strings.Contains(trimmed, Mask) || strings.Contains(strings.ToUpper(trimmed), "%2A%2A%2A")
}

func redactURLSecrets(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	changed := false
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass || u.User.Username() != "" {
			u.User = url.UserPassword(Mask, Mask)
			changed = true
		}
	}
	if u.RawQuery != "" {
		q := u.Query()
		for qk, qvals := range q {
			if !sensitiveHeaderRe.MatchString(qk) {
				continue
			}
			for i := range qvals {
				if strings.TrimSpace(qvals[i]) != "" && !strings.Contains(qvals[i], "{api_key}") {
					qvals[i] = Mask
					changed = true
				}
			}
			q[qk] = qvals
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	if !changed {
		return Redact(raw)
	}
	return u.String()
}

func redactValue(key string, val any) any {
	switch x := val.(type) {
	case map[string]any:
		redactMapInPlace(x)
		return x
	case []any:
		for i, item := range x {
			x[i] = redactValue(key, item)
		}
		return x
	case string:
		if strings.TrimSpace(x) == "" || strings.Contains(x, "{api_key}") {
			return x
		}
		if isHTTPURLString(x) {
			return redactURLSecrets(x)
		}
		if isSensitiveConfigKey(key) {
			return Mask
		}
		return Redact(x)
	default:
		return val
	}
}

func redactMapInPlace(m map[string]any) {
	for k, v := range m {
		m[k] = redactValue(k, v)
	}
}

// RedactConfig returns a deep copy of a supplier config map with sensitive
// keys, nested credentials, headers, query params, and URL query secrets
// replaced by "***" (preserving {api_key} template placeholders and json.Number precision).
func RedactConfig(cfg map[string]any) map[string]any {
	out := cloneMap(cfg)
	redactMapInPlace(out)
	return out
}

func mergeURLSecrets(oldRaw, newRaw string) string {
	oldU, errOld := url.Parse(strings.TrimSpace(oldRaw))
	newU, errNew := url.Parse(strings.TrimSpace(newRaw))
	if errOld != nil || errNew != nil {
		return newRaw
	}
	if !strings.EqualFold(oldU.Scheme, newU.Scheme) || !strings.EqualFold(oldU.Host, newU.Host) || oldU.Path != newU.Path {
		return newRaw
	}
	changed := false
	if newU.User != nil && oldU.User != nil {
		newPass, _ := newU.User.Password()
		if containsMaskPlaceholder(newU.User.Username()) || containsMaskPlaceholder(newPass) {
			newU.User = oldU.User
			changed = true
		}
	}
	if newU.RawQuery != "" && oldU.RawQuery != "" {
		newQ := newU.Query()
		oldQ := oldU.Query()
		for qk, qvals := range newQ {
			oldVals, ok := oldQ[qk]
			if !ok || len(oldVals) == 0 {
				continue
			}
			for i, qv := range qvals {
				if containsMaskPlaceholder(qv) && i < len(oldVals) {
					qvals[i] = oldVals[i]
					changed = true
				}
			}
			newQ[qk] = qvals
		}
		if changed {
			newU.RawQuery = newQ.Encode()
		}
	}
	if !changed {
		return newRaw
	}
	return newU.String()
}

func mergeValue(key string, oldVal, newVal any) any {
	switch nv := newVal.(type) {
	case map[string]any:
		if ov, ok := oldVal.(map[string]any); ok {
			mergeMapInPlace(ov, nv)
		}
		return nv
	case []any:
		if ov, ok := oldVal.([]any); ok {
			for i := range nv {
				if i < len(ov) {
					nv[i] = mergeValue(key, ov[i], nv[i])
				}
			}
		}
		return nv
	case string:
		os, okOld := oldVal.(string)
		if !okOld {
			return nv
		}
		if isHTTPURLString(nv) && isHTTPURLString(os) {
			return mergeURLSecrets(os, nv)
		}
		trimmed := strings.TrimSpace(nv)
		if trimmed == Mask || (isSensitiveConfigKey(key) && containsMaskPlaceholder(trimmed)) {
			return os
		}
		return nv
	default:
		return newVal
	}
}

func mergeMapInPlace(oldMap, newMap map[string]any) {
	for k, nv := range newMap {
		if ov, exists := oldMap[k]; exists {
			newMap[k] = mergeValue(k, ov, nv)
		}
	}
}

// MergeConfig merges a UI-submitted config over a stored one; masked values
// ("***", "Bearer ***", or masked URL query params) recursively preserve
// the previously stored secrets and 19-digit json.Number values.
func MergeConfig(oldCfg, newCfg map[string]any) map[string]any {
	oldCloned := cloneMap(oldCfg)
	merged := cloneMap(newCfg)
	mergeMapInPlace(oldCloned, merged)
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
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return map[string]any{}
	}
	return out
}
