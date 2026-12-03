package session

import (
	"encoding/binary"
	"encoding/hex"
	"sort"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/zeebo/xxh3"

	"github.com/yreidev/vernier/internal/domain"
)

const (
	// unitSep is ASCII Unit Separator (0x1f), used as a collision-resistant
	// field delimiter in chained prefix fingerprint preimages.
	unitSep = "\x1f"

	// MaxChainWindow caps the sliding prefix fingerprint window (Depth 0..W).
	MaxChainWindow = 64
)

var emptyDepth0FP = xxh3HexString(unitSep)

type canonicalMessage struct {
	role    string
	content string
}

// ExtractFingerprint parses a raw LLM request body for the given protocol and
// returns:
//   - chain: ordered shallow->deep XXH3-128 hex fingerprints (Depth 0..W, max 64)
//   - estTokens: fast estimated input token count
//   - extended1h: whether a 1-hour extended prompt cache marker is present
//   - compacted: whether the request indicates context compaction
//   - prevRespID: OpenAI Responses previous_response_id if present
func ExtractFingerprint(protocol domain.Protocol, rawBody []byte) (chain []string, estTokens int, extended1h bool, compacted bool, prevRespID string) {
	if len(rawBody) == 0 || !gjson.ValidBytes(rawBody) {
		return nil, 0, false, false, ""
	}

	root := gjson.ParseBytes(rawBody)
	prevRespID = strings.TrimSpace(root.Get("previous_response_id").String())

	// Top-level extended cache & compaction markers.
	if isExtended1hTTL(root.Get("prompt_cache_retention").String()) ||
		isExtended1hTTL(root.Get("cache_control.ttl").String()) {
		extended1h = true
	}
	if root.Get("context_compacted").Bool() ||
		root.Get("compacted").Bool() ||
		root.Get("metadata.context_compacted").Bool() {
		compacted = true
	}

	var (
		systemText string
		tools      []string
		messages   []canonicalMessage
		extFound   bool
		compFound  bool
	)

	switch protocol {
	case domain.ProtocolAnthropic:
		systemText, tools, messages, extFound, compFound = parseAnthropic(root)
	case domain.ProtocolOpenAIChat:
		systemText, tools, messages, extFound, compFound = parseOpenAIChat(root)
	case domain.ProtocolOpenAIResponses:
		systemText, tools, messages, extFound, compFound = parseOpenAIResponses(root)
	case domain.ProtocolGemini:
		systemText, tools, messages, extFound, compFound = parseGemini(root)
	default:
		// Best-effort fallback: detect OpenAI Responses vs Chat vs Anthropic vs Gemini shape.
		if root.Get("contents").Exists() {
			systemText, tools, messages, extFound, compFound = parseGemini(root)
		} else if root.Get("input").Exists() || root.Get("instructions").Exists() {
			systemText, tools, messages, extFound, compFound = parseOpenAIResponses(root)
		} else if root.Get("system").Exists() {
			systemText, tools, messages, extFound, compFound = parseAnthropic(root)
		} else {
			systemText, tools, messages, extFound, compFound = parseOpenAIChat(root)
		}
	}

	if extFound {
		extended1h = true
	}
	if compFound {
		compacted = true
	}

	// Estimate input tokens (~4 bytes per token across extracted prompt text).
	totalChars := len(systemText)
	for _, td := range tools {
		totalChars += len(td)
	}
	for _, msg := range messages {
		totalChars += len(msg.role) + len(msg.content)
	}
	if totalChars > 0 {
		estTokens = (totalChars + 3) / 4
	} else {
		estTokens = (len(rawBody) + 3) / 4
	}

	// If nothing meaningful was extracted, do not synthesize a chain.
	if systemText == "" && len(tools) == 0 && len(messages) == 0 {
		return nil, estTokens, extended1h, compacted, prevRespID
	}

	// Depth 0: XXH3-128(system + "\x1f" + join(sort(unique(tools)), "\x1f"))
	depth0Preimage := systemText + unitSep + strings.Join(tools, unitSep)
	prevFP := xxh3HexString(depth0Preimage)

	chain = make([]string, 0, 1+len(messages))
	chain = append(chain, prevFP)

	// Depth k (k >= 1): chained XXH3-128(prev_fp || role || canonical_content)
	for _, msg := range messages {
		var b strings.Builder
		b.Grow(len(prevFP) + 2 + len(msg.role) + len(msg.content))
		b.WriteString(prevFP)
		b.WriteString(unitSep)
		b.WriteString(msg.role)
		b.WriteString(unitSep)
		b.WriteString(msg.content)
		prevFP = xxh3HexString(b.String())
		chain = append(chain, prevFP)
	}

	if len(chain) > MaxChainWindow {
		chain = chain[len(chain)-MaxChainWindow:]
	}

	return chain, estTokens, extended1h, compacted, prevRespID
}

func parseAnthropic(root gjson.Result) (systemText string, tools []string, msgs []canonicalMessage, ext1h bool, compacted bool) {
	// System: string or array of content blocks.
	if sys := root.Get("system"); sys.Exists() {
		if sys.Type == gjson.String {
			systemText = sys.String()
		} else if sys.IsArray() {
			var parts []string
			sys.ForEach(func(_, block gjson.Result) bool {
				if hasExtended1hMarker(block) {
					ext1h = true
				}
				if s := canonicalizeBlock(block, &ext1h, &compacted); s != "" {
					parts = append(parts, s)
				}
				return true
			})
			systemText = strings.Join(parts, unitSep)
		}
	}

	// Tools: deduplicated & sorted by name (fallback type).
	tools = extractUniqueSortedTools(root.Get("tools"), &ext1h)

	// Messages
	if mArr := root.Get("messages"); mArr.IsArray() {
		mArr.ForEach(func(_, m gjson.Result) bool {
			role := strings.TrimSpace(m.Get("role").String())
			contentRes := m.Get("content")
			content := canonicalizeContent(contentRes, &ext1h, &compacted)
			if (role == "" || role == "system") && content == "" {
				return true
			}
			msgs = append(msgs, canonicalMessage{role: role, content: content})
			return true
		})
	}
	return systemText, tools, msgs, ext1h, compacted
}

func parseOpenAIChat(root gjson.Result) (systemText string, tools []string, msgs []canonicalMessage, ext1h bool, compacted bool) {
	tools = extractUniqueSortedTools(root.Get("tools"), &ext1h)

	var sysParts []string
	leadingSys := true
	if mArr := root.Get("messages"); mArr.IsArray() {
		mArr.ForEach(func(_, m gjson.Result) bool {
			role := strings.TrimSpace(m.Get("role").String())
			content := canonicalizeOpenAIChatMessage(m, &ext1h, &compacted)
			if leadingSys && (role == "system" || role == "developer") {
				if content != "" {
					sysParts = append(sysParts, content)
				}
				return true
			}
			leadingSys = false
			if role == "" && content == "" {
				return true
			}
			msgs = append(msgs, canonicalMessage{role: role, content: content})
			return true
		})
	}
	systemText = strings.Join(sysParts, unitSep)
	return systemText, tools, msgs, ext1h, compacted
}

func parseOpenAIResponses(root gjson.Result) (systemText string, tools []string, msgs []canonicalMessage, ext1h bool, compacted bool) {
	var sysParts []string
	if instr := root.Get("instructions"); instr.Exists() && instr.String() != "" {
		sysParts = append(sysParts, instr.String())
	}

	tools = extractUniqueSortedTools(root.Get("tools"), &ext1h)

	input := root.Get("input")
	if input.Type == gjson.String {
		if s := input.String(); s != "" {
			msgs = append(msgs, canonicalMessage{role: "user", content: s})
		}
	} else if input.IsArray() {
		leadingSys := true
		input.ForEach(func(_, item gjson.Result) bool {
			itemType := strings.TrimSpace(item.Get("type").String())
			if itemType == "compaction" {
				compacted = true
			}
			if hasExtended1hMarker(item) {
				ext1h = true
			}
			role := strings.TrimSpace(item.Get("role").String())
			if role == "" {
				if itemType != "" {
					role = itemType
				} else {
					role = "user"
				}
			}
			var content string
			if c := item.Get("content"); c.Exists() {
				content = canonicalizeContent(c, &ext1h, &compacted)
			} else {
				content = canonicalJSON(item)
			}
			if leadingSys && (role == "system" || role == "developer") {
				if content != "" {
					sysParts = append(sysParts, content)
				}
				return true
			}
			leadingSys = false
			if content == "" && itemType == "" {
				return true
			}
			msgs = append(msgs, canonicalMessage{role: role, content: content})
			return true
		})
	}

	systemText = strings.Join(sysParts, unitSep)
	return systemText, tools, msgs, ext1h, compacted
}

func parseGemini(root gjson.Result) (systemText string, tools []string, msgs []canonicalMessage, ext1h bool, compacted bool) {
	sysRes := root.Get("systemInstruction")
	if !sysRes.Exists() {
		sysRes = root.Get("system_instruction")
	}
	if sysRes.Exists() {
		if sysRes.Type == gjson.String {
			systemText = sysRes.String()
		} else {
			systemText = canonicalizeGeminiParts(sysRes.Get("parts"), &ext1h, &compacted)
		}
	}

	// Gemini tools: array of {functionDeclarations: [...]} or {function_declarations: [...]}
	toolMap := make(map[string]string)
	if tArr := root.Get("tools"); tArr.IsArray() {
		tArr.ForEach(func(_, t gjson.Result) bool {
			decls := t.Get("functionDeclarations")
			if !decls.Exists() {
				decls = t.Get("function_declarations")
			}
			if decls.IsArray() {
				decls.ForEach(func(_, fn gjson.Result) bool {
					name := strings.TrimSpace(fn.Get("name").String())
					if name == "" {
						return true
					}
					if _, exists := toolMap[name]; !exists {
						desc := fn.Get("description").String()
						params := canonicalJSON(fn.Get("parameters"))
						toolMap[name] = name + ":" + desc + ":" + params
					}
					return true
				})
			} else if t.IsObject() {
				canon := canonicalJSON(t)
				if canon != "" {
					toolMap[canon] = canon
				}
			}
			return true
		})
	}
	tools = sortedToolValues(toolMap)

	if cArr := root.Get("contents"); cArr.IsArray() {
		cArr.ForEach(func(_, c gjson.Result) bool {
			role := strings.TrimSpace(c.Get("role").String())
			if role == "" {
				role = "user"
			}
			content := canonicalizeGeminiParts(c.Get("parts"), &ext1h, &compacted)
			if content == "" {
				return true
			}
			msgs = append(msgs, canonicalMessage{role: role, content: content})
			return true
		})
	}

	return systemText, tools, msgs, ext1h, compacted
}

func extractUniqueSortedTools(tArr gjson.Result, ext1h *bool) []string {
	if !tArr.IsArray() {
		return nil
	}
	toolMap := make(map[string]string)
	tArr.ForEach(func(_, t gjson.Result) bool {
		if hasExtended1hMarker(t) {
			*ext1h = true
		}
		fn := t.Get("function")
		var key, desc string
		var schemaRes gjson.Result
		if fn.IsObject() {
			key = strings.TrimSpace(fn.Get("name").String())
			desc = fn.Get("description").String()
			schemaRes = fn.Get("parameters")
		} else {
			key = strings.TrimSpace(t.Get("name").String())
			desc = t.Get("description").String()
			if s := t.Get("input_schema"); s.Exists() {
				schemaRes = s
			} else {
				schemaRes = t.Get("parameters")
			}
		}
		if key == "" {
			key = strings.TrimSpace(t.Get("type").String())
		}
		if key == "" {
			return true
		}
		if _, exists := toolMap[key]; !exists {
			toolMap[key] = key + ":" + desc + ":" + canonicalJSON(schemaRes)
		}
		return true
	})
	return sortedToolValues(toolMap)
}

func sortedToolValues(toolMap map[string]string) []string {
	if len(toolMap) == 0 {
		return nil
	}
	keys := make([]string, 0, len(toolMap))
	for k := range toolMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = toolMap[k]
	}
	return out
}

func canonicalizeOpenAIChatMessage(m gjson.Result, ext1h *bool, compacted *bool) string {
	var parts []string
	if c := m.Get("content"); c.Exists() && c.Type != gjson.Null {
		if s := canonicalizeContent(c, ext1h, compacted); s != "" {
			parts = append(parts, s)
		}
	}
	if rc := m.Get("reasoning_content"); rc.Exists() && rc.String() != "" {
		parts = append(parts, "reasoning:"+rc.String())
	}
	if tc := m.Get("tool_calls"); tc.IsArray() {
		tc.ForEach(func(_, call gjson.Result) bool {
			id := call.Get("id").String()
			name := call.Get("function.name").String()
			args := call.Get("function.arguments").String()
			parts = append(parts, "tool_call:"+id+":"+name+":"+args)
			return true
		})
	}
	if tcid := m.Get("tool_call_id"); tcid.Exists() && tcid.String() != "" {
		parts = append(parts, "tool_call_id:"+tcid.String())
	}
	if name := m.Get("name"); name.Exists() && name.String() != "" {
		parts = append(parts, "name:"+name.String())
	}
	return strings.Join(parts, unitSep)
}

func canonicalizeContent(c gjson.Result, ext1h *bool, compacted *bool) string {
	if !c.Exists() || c.Type == gjson.Null {
		return ""
	}
	if c.Type == gjson.String {
		return c.String()
	}
	if c.IsArray() {
		var parts []string
		c.ForEach(func(_, block gjson.Result) bool {
			if s := canonicalizeBlock(block, ext1h, compacted); s != "" {
				parts = append(parts, s)
			}
			return true
		})
		return strings.Join(parts, unitSep)
	}
	return canonicalJSON(c)
}

func canonicalizeBlock(block gjson.Result, ext1h *bool, compacted *bool) string {
	if block.Type == gjson.String {
		return block.String()
	}
	if hasExtended1hMarker(block) {
		*ext1h = true
	}
	bType := strings.TrimSpace(block.Get("type").String())
	switch bType {
	case "compaction":
		*compacted = true
		return "compaction:" + block.Get("content").String() + block.Get("text").String()
	case "text", "input_text", "output_text":
		return "text:" + block.Get("text").String()
	case "thinking", "reasoning":
		return "thinking:" + block.Get("thinking").String() + block.Get("text").String()
	case "tool_use":
		return "tool_use:" + block.Get("id").String() + ":" + block.Get("name").String() + ":" + canonicalJSON(block.Get("input"))
	case "tool_result":
		return "tool_result:" + block.Get("tool_use_id").String() + ":" + canonicalizeContent(block.Get("content"), ext1h, compacted)
	case "image", "document":
		src := block.Get("source")
		data := src.Get("data").String()
		if data == "" {
			data = src.Get("url").String()
		}
		return "media:" + src.Get("type").String() + ":" + src.Get("media_type").String() + ":" + xxh3HexString(data)
	case "image_url":
		u := block.Get("image_url.url").String()
		if u == "" {
			u = block.Get("image_url").String()
		}
		return "image_url:" + xxh3HexString(u)
	default:
		if bType != "" {
			return bType + ":" + canonicalJSON(block)
		}
		return canonicalJSON(block)
	}
}

func canonicalizeGeminiParts(partsRes gjson.Result, ext1h *bool, compacted *bool) string {
	if !partsRes.IsArray() {
		return ""
	}
	var parts []string
	partsRes.ForEach(func(_, p gjson.Result) bool {
		if t := p.Get("text"); t.Exists() {
			parts = append(parts, "text:"+t.String())
		} else if fc := p.Get("functionCall"); fc.Exists() {
			parts = append(parts, "fc:"+fc.Get("name").String()+":"+canonicalJSON(fc.Get("args")))
		} else if fr := p.Get("functionResponse"); fr.Exists() {
			parts = append(parts, "fr:"+fr.Get("name").String()+":"+canonicalJSON(fr.Get("response")))
		} else if inl := p.Get("inlineData"); inl.Exists() {
			parts = append(parts, "inline:"+inl.Get("mimeType").String()+":"+xxh3HexString(inl.Get("data").String()))
		} else if fd := p.Get("fileData"); fd.Exists() {
			parts = append(parts, "file:"+fd.Get("mimeType").String()+":"+fd.Get("fileUri").String())
		} else {
			if s := canonicalJSON(p); s != "" {
				parts = append(parts, s)
			}
		}
		return true
	})
	return strings.Join(parts, unitSep)
}

// canonicalJSON produces a deterministic compact JSON representation with
// sorted object keys while omitting ephemeral cache_control markers so that
// advancing cache breakpoints across turns does not break prefix hashes.
func canonicalJSON(r gjson.Result) string {
	if !r.Exists() || r.Type == gjson.Null {
		return ""
	}
	switch {
	case r.IsObject():
		type kv struct {
			k string
			v gjson.Result
		}
		var items []kv
		r.ForEach(func(k, v gjson.Result) bool {
			key := k.String()
			if key == "cache_control" {
				return true
			}
			items = append(items, kv{k: key, v: v})
			return true
		})
		sort.Slice(items, func(i, j int) bool { return items[i].k < items[j].k })
		var b strings.Builder
		b.WriteByte('{')
		for i, it := range items {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(it.k)
			b.WriteByte(':')
			b.WriteString(canonicalJSON(it.v))
		}
		b.WriteByte('}')
		return b.String()
	case r.IsArray():
		var b strings.Builder
		b.WriteByte('[')
		first := true
		r.ForEach(func(_, v gjson.Result) bool {
			if !first {
				b.WriteByte(',')
			}
			first = false
			b.WriteString(canonicalJSON(v))
			return true
		})
		b.WriteByte(']')
		return b.String()
	default:
		return r.Raw
	}
}

func hasExtended1hMarker(r gjson.Result) bool {
	if !r.IsObject() {
		return false
	}
	cc := r.Get("cache_control")
	if !cc.Exists() {
		return false
	}
	return isExtended1hTTL(cc.Get("ttl").String())
}

func isExtended1hTTL(ttl string) bool {
	switch strings.ToLower(strings.TrimSpace(ttl)) {
	case "1h", "60m", "3600s", "3600", "24h":
		return true
	default:
		return false
	}
}

func xxh3HexString(s string) string {
	u := xxh3.HashString128(s)
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[:8], u.Hi)
	binary.BigEndian.PutUint64(buf[8:], u.Lo)
	return hex.EncodeToString(buf[:])
}
