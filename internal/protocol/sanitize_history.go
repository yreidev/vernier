package protocol

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/yreidev/vernier/internal/domain"
)

// SanitizeForeignSignatures strips account/channel-bound thinking signatures and
// encrypted reasoning history when a request must switch to a different upstream key.
//
//   - Anthropic: removes "thinking" and "redacted_thinking" blocks from assistant
//     message content arrays (inserting an empty text block if an assistant content
//     array becomes empty to satisfy Anthropic's non-empty content constraint), while
//     preserving the current turn's top-level "thinking" configuration intact.
//   - OpenAI Responses: deletes top-level "previous_response_id", strips
//     "encrypted_content" from input items with type == "reasoning", and removes
//     foreign "rs_*" / "msg_*" item "id" fields in the input array.
//
// The input slice rawBody is never mutated in place.
func SanitizeForeignSignatures(proto domain.Protocol, rawBody []byte) (out []byte, changed bool) {
	if len(bytes.TrimSpace(rawBody)) == 0 || !gjson.ValidBytes(rawBody) {
		return rawBody, false
	}

	switch proto {
	case domain.ProtocolAnthropic:
		return sanitizeAnthropicSignatures(rawBody)
	case domain.ProtocolOpenAIResponses:
		return sanitizeOpenAIResponsesSignatures(rawBody)
	default:
		return rawBody, false
	}
}

func sanitizeAnthropicSignatures(rawBody []byte) ([]byte, bool) {
	msgs := gjson.GetBytes(rawBody, "messages")
	if !msgs.IsArray() {
		return rawBody, false
	}

	out := rawBody
	changed := false
	msgIdx := 0

	msgs.ForEach(func(_, msg gjson.Result) bool {
		idx := msgIdx
		msgIdx++

		if msg.Get("role").String() != "assistant" {
			return true
		}
		content := msg.Get("content")
		if !content.IsArray() {
			return true
		}

		blocks := content.Array()
		kept := make([]string, 0, len(blocks))
		msgChanged := false

		for _, block := range blocks {
			typ := block.Get("type").String()
			if typ == "thinking" || typ == "redacted_thinking" {
				msgChanged = true
				continue
			}
			kept = append(kept, block.Raw)
		}

		if !msgChanged {
			return true
		}

		var buf bytes.Buffer
		buf.WriteByte('[')
		if len(kept) == 0 {
			buf.WriteString(`{"type":"text","text":""}`)
		} else {
			for i, raw := range kept {
				if i > 0 {
					buf.WriteByte(',')
				}
				buf.WriteString(raw)
			}
		}
		buf.WriteByte(']')

		updated, err := sjson.SetRawBytes(out, fmt.Sprintf("messages.%d.content", idx), buf.Bytes())
		if err == nil {
			out = updated
			changed = true
		}
		return true
	})

	if !changed {
		return rawBody, false
	}
	return out, true
}

func sanitizeOpenAIResponsesSignatures(rawBody []byte) ([]byte, bool) {
	root := gjson.ParseBytes(rawBody)
	out := rawBody
	changed := false

	// 1. Delete top-level previous_response_id bound to the original upstream account.
	if root.Get("previous_response_id").Exists() {
		if updated, err := sjson.DeleteBytes(out, "previous_response_id"); err == nil {
			out = updated
			changed = true
		}
	}

	// 2. Strip reasoning encrypted_content and foreign rs_* / msg_* item IDs in input[].
	inp := root.Get("input")
	if inp.IsArray() {
		itemIdx := 0
		inp.ForEach(func(_, item gjson.Result) bool {
			idx := itemIdx
			itemIdx++

			if !item.IsObject() {
				return true
			}

			if item.Get("type").String() == "reasoning" && item.Get("encrypted_content").Exists() {
				if updated, err := sjson.DeleteBytes(out, fmt.Sprintf("input.%d.encrypted_content", idx)); err == nil {
					out = updated
					changed = true
				}
			}

			if id := item.Get("id").String(); strings.HasPrefix(id, "rs_") || strings.HasPrefix(id, "msg_") {
				if updated, err := sjson.DeleteBytes(out, fmt.Sprintf("input.%d.id", idx)); err == nil {
					out = updated
					changed = true
				}
			}
			return true
		})
	}

	if !changed {
		return rawBody, false
	}
	return out, true
}
