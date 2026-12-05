package domain

// VendorFromProtocol derives the canonical vendor family ("anthropic" | "openai" | "gemini" | "default")
// from a Protocol identifier.
func VendorFromProtocol(p Protocol) string {
	switch p {
	case ProtocolAnthropic:
		return "anthropic"
	case ProtocolOpenAIChat, ProtocolOpenAIResponses:
		return "openai"
	case ProtocolGemini:
		return "gemini"
	default:
		return "default"
	}
}

// EstimateCostUSD computes the estimated USD spend for one completion/relay using
// normalized cache-token accounting: OpenAI and Gemini report cached prompt tokens inside
// InputTokens, whereas Anthropic reports uncached input tokens separately from cache reads.
func EstimateCostUSD(
	upstreamProto Protocol,
	price ModelPrice,
	costMultiplier float64,
	inputTokens, outputTokens, cacheReadTokens, cacheWriteTokens int64,
) float64 {
	if price.InputPerMillion <= 0 && price.OutputPerMillion <= 0 {
		return 0
	}
	mult := costMultiplier
	if mult <= 0 {
		mult = 1.0
	}

	uncachedInput := inputTokens
	if upstreamProto != "" && upstreamProto != ProtocolAnthropic {
		uncachedInput = inputTokens - cacheReadTokens
		if uncachedInput < 0 {
			uncachedInput = 0
		}
	}

	cacheReadRatio := price.CacheReadRatio
	if cacheReadRatio <= 0 {
		cacheReadRatio = 0.1
	}
	cacheWriteRatio := price.CacheWriteRatio
	if cacheWriteRatio <= 0 {
		cacheWriteRatio = 1.25
	}

	inputCost := float64(uncachedInput) * price.InputPerMillion / 1_000_000.0
	cacheReadCost := float64(cacheReadTokens) * price.InputPerMillion * cacheReadRatio / 1_000_000.0
	cacheWriteCost := float64(cacheWriteTokens) * price.InputPerMillion * cacheWriteRatio / 1_000_000.0
	outputCost := float64(outputTokens) * price.OutputPerMillion / 1_000_000.0

	return (inputCost + cacheReadCost + cacheWriteCost + outputCost) * mult
}

// PromptCacheHitRatio computes the per-request prompt cache hit ratio in [0, 1] and reports
// whether the observation carried positive total prompt tokens.
// Mirrors EstimateCostUSD: OpenAI and Gemini include cached tokens inside inputTokens,
// whereas Anthropic reports uncached inputTokens separately from cache reads/writes.
func PromptCacheHitRatio(
	upstreamProto Protocol,
	inputTokens, cacheReadTokens, cacheWriteTokens int64,
) (float64, bool) {
	inTok := max(int64(0), inputTokens)
	cacheRead := max(int64(0), cacheReadTokens)
	cacheWrite := max(int64(0), cacheWriteTokens)

	totalInput := inTok
	if upstreamProto == ProtocolAnthropic || cacheRead > inTok {
		totalInput = inTok + cacheRead + cacheWrite
	}
	if totalInput <= 0 {
		return 0, false
	}
	ratio := float64(cacheRead) / float64(totalInput)
	if ratio < 0 {
		ratio = 0
	} else if ratio > 1 {
		ratio = 1
	}
	return ratio, true
}
