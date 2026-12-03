package protocol

import (
	"bytes"
	"sort"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	maxTopLevelKeys         = 24
	longContextTokenThresh  = 128000
	longContextBodyBytesMax = 450000
)

// InspectRequestShape performs a single-pass gjson scan of rawBody to extract
// structural metadata (BodyBytes, MessageCount, sorted deduplicated TopLevelKeys
// up to 24 without body values) and detected model capabilities for routing.
func InspectRequestShape(proto domain.Protocol, rawBody []byte, estInputTokens int, stream bool) domain.RequestShapeSummary {
	summary := domain.RequestShapeSummary{
		BodyBytes: len(rawBody),
		Stream:    stream,
	}

	var (
		hasVision      bool
		hasTools       bool
		hasThinking    bool
		hasWebSearch   bool
		hasJSONSchema  bool
		hasLongContext = estInputTokens > longContextTokenThresh || len(rawBody) > longContextBodyBytesMax
	)

	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) > 0 && gjson.ValidBytes(trimmed) {
		root := gjson.ParseBytes(trimmed)
		if root.IsObject() {
			keySet := make(map[string]struct{})
			root.ForEach(func(k, v gjson.Result) bool {
				keyName := k.String()
				if keyName != "" {
					keySet[keyName] = struct{}{}
				}

				switch keyName {
				case "messages":
					if v.IsArray() {
						count := 0
						v.ForEach(func(_, msg gjson.Result) bool {
							count++
							if !hasVision && hasVisionInContent(msg.Get("content")) {
								hasVision = true
							}
							return true
						})
						if summary.MessageCount == 0 || proto == domain.ProtocolAnthropic || proto == domain.ProtocolOpenAIChat {
							summary.MessageCount = count
						}
					}

				case "input":
					if v.IsArray() {
						count := 0
						v.ForEach(func(_, item gjson.Result) bool {
							count++
							if !hasVision && hasVisionInResponsesItem(item) {
								hasVision = true
							}
							return true
						})
						if summary.MessageCount == 0 || proto == domain.ProtocolOpenAIResponses {
							summary.MessageCount = count
						}
					} else if v.Type == gjson.String && v.String() != "" {
						if summary.MessageCount == 0 || proto == domain.ProtocolOpenAIResponses {
							summary.MessageCount = 1
						}
					}

				case "contents":
					if v.IsArray() {
						count := 0
						v.ForEach(func(_, item gjson.Result) bool {
							count++
							if !hasVision && hasVisionInGeminiParts(item.Get("parts")) {
								hasVision = true
							}
							return true
						})
						if summary.MessageCount == 0 || proto == domain.ProtocolGemini {
							summary.MessageCount = count
						}
					}

				case "tools":
					if v.IsArray() {
						items := v.Array()
						if len(items) > 0 {
							hasTools = true
							if !hasWebSearch && hasWebSearchInTools(items) {
								hasWebSearch = true
							}
						}
					} else if v.IsObject() && v.Raw != "{}" {
						hasTools = true
						if !hasWebSearch && hasWebSearchInToolObj(v) {
							hasWebSearch = true
						}
					}

				case "web_search_options":
					if v.Type != gjson.Null {
						hasWebSearch = true
					}

				case "thinking":
					if v.IsObject() {
						t := strings.ToLower(strings.TrimSpace(v.Get("type").String()))
						if t == "enabled" || t == "adaptive" {
							hasThinking = true
						}
					}

				case "reasoning":
					if v.Type != gjson.Null && v.Raw != "" && v.Raw != "{}" && v.Raw != "false" {
						hasThinking = true
					}

				case "reasoning_effort":
					if v.Type == gjson.String && strings.TrimSpace(v.String()) != "" {
						hasThinking = true
					}

				case "generationConfig", "generation_config":
					if v.IsObject() {
						if tc := v.Get("thinkingConfig"); tc.Exists() && tc.Type != gjson.Null {
							hasThinking = true
						} else if tc := v.Get("thinking_config"); tc.Exists() && tc.Type != gjson.Null {
							hasThinking = true
						}
						if rs := v.Get("responseSchema"); rs.Exists() && rs.Type != gjson.Null {
							hasJSONSchema = true
						} else if rs := v.Get("response_schema"); rs.Exists() && rs.Type != gjson.Null {
							hasJSONSchema = true
						} else if rs := v.Get("responseJsonSchema"); rs.Exists() && rs.Type != gjson.Null {
							hasJSONSchema = true
						} else if rs := v.Get("response_json_schema"); rs.Exists() && rs.Type != gjson.Null {
							hasJSONSchema = true
						}
					}

				case "responseSchema", "response_schema":
					if v.Type != gjson.Null {
						hasJSONSchema = true
					}

				case "response_format":
					if strings.EqualFold(strings.TrimSpace(v.Get("type").String()), "json_schema") {
						hasJSONSchema = true
					}

				case "text":
					if strings.EqualFold(strings.TrimSpace(v.Get("format.type").String()), "json_schema") {
						hasJSONSchema = true
					}

				case "output_config":
					if strings.EqualFold(strings.TrimSpace(v.Get("format.type").String()), "json_schema") {
						hasJSONSchema = true
					}
				}

				return true
			})

			if len(keySet) > 0 {
				keys := make([]string, 0, len(keySet))
				for k := range keySet {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				if len(keys) > maxTopLevelKeys {
					keys = keys[:maxTopLevelKeys]
				}
				summary.TopLevelKeys = keys
			}
		}
	}

	var caps []domain.Capability
	if hasVision {
		caps = append(caps, domain.CapVision)
	}
	if hasTools {
		caps = append(caps, domain.CapTools)
	}
	if hasThinking {
		caps = append(caps, domain.CapThinking)
	}
	if hasWebSearch {
		caps = append(caps, domain.CapWebSearch)
	}
	if hasJSONSchema {
		caps = append(caps, domain.CapJSONSchema)
	}
	if hasLongContext {
		caps = append(caps, domain.CapLongContext)
	}
	summary.Capabilities = caps

	return summary
}

func hasVisionInContent(content gjson.Result) bool {
	if !content.IsArray() {
		return false
	}
	found := false
	content.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() {
			return true
		}
		typ := strings.ToLower(strings.TrimSpace(part.Get("type").String()))
		if typ == "image" || typ == "image_url" || typ == "input_image" {
			found = true
			return false
		}
		if part.Get("image_url").Exists() && part.Get("image_url").Type != gjson.Null {
			found = true
			return false
		}
		if nested := part.Get("content"); nested.IsArray() && hasVisionInContent(nested) {
			found = true
			return false
		}
		return true
	})
	return found
}

func hasVisionInResponsesItem(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	if typ == "input_image" || typ == "image_url" || typ == "image" {
		return true
	}
	if hasVisionInContent(item.Get("content")) {
		return true
	}
	if out := item.Get("output"); out.IsArray() && hasVisionInContent(out) {
		return true
	}
	return false
}

func hasVisionInGeminiParts(parts gjson.Result) bool {
	if !parts.IsArray() {
		return false
	}
	found := false
	parts.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() {
			return true
		}
		for _, field := range []string{"inlineData", "fileData", "inline_data", "file_data"} {
			if f := part.Get(field); f.Exists() && f.Type != gjson.Null {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func hasWebSearchInTools(items []gjson.Result) bool {
	for _, item := range items {
		if hasWebSearchInToolObj(item) {
			return true
		}
	}
	return false
}

func hasWebSearchInToolObj(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	if typ := strings.ToLower(strings.TrimSpace(item.Get("type").String())); strings.Contains(typ, "web_search") {
		return true
	}
	for _, field := range []string{"googleSearch", "google_search", "googleSearchRetrieval", "google_search_retrieval"} {
		if f := item.Get(field); f.Exists() && f.Type != gjson.Null {
			return true
		}
	}
	return false
}
