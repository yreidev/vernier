package protocol

import (
	"bytes"
	"net/http"
	"sort"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// ApplyParamOverrides mutates a JSON request payload by first deleting any paths
// listed in deletes, then applying sorted overrides:
//   - value == nil: deletes the path
//   - key prefixed with "?": default-value mode, sets only when the path does not exist
//   - otherwise: unconditionally sets the path via sjson.SetBytes
func ApplyParamOverrides(body []byte, overrides map[string]any, deletes []string) ([]byte, error) {
	if len(overrides) == 0 && len(deletes) == 0 {
		return body, nil
	}
	if len(bytes.TrimSpace(body)) == 0 || !gjson.ValidBytes(body) {
		return body, nil
	}

	out := body
	var err error

	// 1. Process explicit deletions first.
	for _, rawPath := range deletes {
		path := strings.TrimSpace(rawPath)
		if path == "" {
			continue
		}
		out, err = sjson.DeleteBytes(out, path)
		if err != nil {
			return nil, err
		}
	}

	if len(overrides) == 0 {
		return out, nil
	}

	// 2. Apply sorted overrides deterministically.
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, origKey := range keys {
		rawKey := strings.TrimSpace(origKey)
		if rawKey == "" {
			continue
		}
		val := overrides[origKey]
		if val == nil {
			delPath := strings.TrimSpace(strings.TrimPrefix(rawKey, "?"))
			if delPath == "" {
				continue
			}
			out, err = sjson.DeleteBytes(out, delPath)
			if err != nil {
				return nil, err
			}
			continue
		}

		if strings.HasPrefix(rawKey, "?") {
			path := strings.TrimSpace(rawKey[1:])
			if path == "" {
				continue
			}
			if gjson.GetBytes(out, path).Exists() {
				continue
			}
			out, err = sjson.SetBytes(out, path, val)
			if err != nil {
				return nil, err
			}
			continue
		}

		out, err = sjson.SetBytes(out, rawKey, val)
		if err != nil {
			return nil, err
		}
	}

	return out, nil
}

// ApplyHeaderOverrides applies header deletions (supporting trailing "*" prefix
// wildcards such as "x-stainless-*") and header overrides to an upstream http.Header.
// Empty override values for credential headers (Authorization, x-api-key, x-goog-api-key)
// are ignored so upstream authentication credentials are never accidentally wiped.
func ApplyHeaderOverrides(hdr http.Header, overrides map[string]string, deletes []string) {
	if hdr == nil || (len(overrides) == 0 && len(deletes) == 0) {
		return
	}

	// 1. Process deletions (case-insensitive exact or prefix wildcard).
	for _, rawPattern := range deletes {
		pattern := strings.ToLower(strings.TrimSpace(rawPattern))
		if pattern == "" {
			continue
		}
		if strings.HasSuffix(pattern, "*") {
			prefix := strings.TrimSuffix(pattern, "*")
			for k := range hdr {
				if strings.HasPrefix(strings.ToLower(k), prefix) {
					delete(hdr, k)
				}
			}
			continue
		}
		for k := range hdr {
			if strings.EqualFold(k, pattern) {
				delete(hdr, k)
			}
		}
	}

	if len(overrides) == 0 {
		return
	}

	// 2. Apply overrides deterministically while protecting credentials from empty overwrites.
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, origKey := range keys {
		name := strings.TrimSpace(origKey)
		if name == "" {
			continue
		}
		val := overrides[origKey]
		if isCredentialHeader(name) && strings.TrimSpace(val) == "" {
			continue
		}
		// Remove any existing non-canonical spelling before setting.
		for k := range hdr {
			if strings.EqualFold(k, name) {
				delete(hdr, k)
			}
		}
		hdr.Set(name, val)
	}
}

func isCredentialHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "authorization", "proxy-authorization", "x-api-key", "x-goog-api-key", "api-key":
		return true
	default:
		return false
	}
}
