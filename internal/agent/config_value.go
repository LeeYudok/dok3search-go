package agent

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
)

var sensitiveField = regexp.MustCompile(`(?i)pass(word|wd|phrase)?|pwd|token|secret|key|credential|auth|cookie|bearer|signature|private|session|passwd|connectionstring|비밀번호|암호`)

func sensitiveURL(s string) bool {
	decoded, err := url.PathUnescape(s)
	if err == nil {
		s = decoded
	}
	if !strings.Contains(s, "//") {
		return false
	}
	if strings.Contains(s, "@") {
		return true
	}
	_, query, ok := strings.Cut(s, "?")
	return ok && sensitiveField.MatchString(query)
}

func configType(v json.RawMessage) string {
	switch v[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	default:
		return "number"
	}
}

func configLookup(v json.RawMessage, segments []json.RawMessage) configResult {
	redact := false
	for _, seg := range segments {
		if seg[0] == '"' {
			if v[0] != '{' {
				return configResult{Status: "type_mismatch"}
			}
			var key string
			var obj map[string]json.RawMessage
			_ = json.Unmarshal(seg, &key)
			_ = json.Unmarshal(v, &obj)
			redact = redact || sensitiveField.MatchString(key)
			v = obj[key]
			if v == nil {
				return configResult{Status: "missing"}
			}
		} else {
			if v[0] != '[' {
				return configResult{Status: "type_mismatch"}
			}
			var index int
			var arr []json.RawMessage
			_ = json.Unmarshal(seg, &index)
			_ = json.Unmarshal(v, &arr)
			if index >= len(arr) {
				return configResult{Status: "missing"}
			}
			v = arr[index]
		}
	}
	result := configResult{Status: "value", Type: configType(v)}
	if result.Type == "null" {
		result.Status = "null"
	}
	result.Value = maskedValue(v, redact, 0)
	if len(result.Value) > configLimit {
		return configResult{Status: "output_limit"}
	}
	return result
}

func maskedValue(v json.RawMessage, redact bool, depth int) json.RawMessage {
	if redact || depth >= 64 {
		return rawJSON("***")
	}
	switch v[0] {
	case '{':
		var obj map[string]json.RawMessage
		_ = json.Unmarshal(v, &obj)
		for k, item := range obj {
			obj[k] = maskedValue(item, sensitiveField.MatchString(k), depth+1)
		}
		return rawJSON(obj)
	case '[':
		var arr []json.RawMessage
		_ = json.Unmarshal(v, &arr)
		for i, item := range arr {
			arr[i] = maskedValue(item, false, depth+1)
		}
		return rawJSON(arr)
	case '"':
		var s string
		_ = json.Unmarshal(v, &s)
		if sensitiveURL(s) {
			return rawJSON("***")
		}
	}
	return v
}
