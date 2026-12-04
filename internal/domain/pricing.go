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
