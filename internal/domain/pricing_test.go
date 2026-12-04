package domain

import (
	"math"
	"testing"
)

func TestVendorFromProtocol(t *testing.T) {
	cases := map[Protocol]string{
		ProtocolAnthropic:       "anthropic",
		ProtocolOpenAIChat:      "openai",
		ProtocolOpenAIResponses: "openai",
		ProtocolGemini:          "gemini",
		Protocol("custom"):      "default",
	}
	for proto, want := range cases {
		if got := VendorFromProtocol(proto); got != want {
			t.Fatalf("VendorFromProtocol(%q) = %q, want %q", proto, got, want)
		}
	}
}

func TestEstimateCostUSD(t *testing.T) {
	price := ModelPrice{
		InputPerMillion:  3.0,
		OutputPerMillion: 15.0,
	}

	// Anthropic: uncached=1000, cache_read=500 (default 0.1x), output=200
	// = (1000*3 + 500*0.3 + 200*15)/1e6 * 2.0 = 0.00615 * 2 = 0.0123
	antCost := EstimateCostUSD(ProtocolAnthropic, price, 2.0, 1000, 200, 500, 0)
	if math.Abs(antCost-0.0123) > 1e-9 {
		t.Fatalf("anthropic cost = %.9f, want 0.0123", antCost)
	}

	// OpenAI: InputTokens=1000 already includes cache_read=500 -> uncached=500
	// = (500*3 + 500*0.3 + 200*15)/1e6 = 0.00465
	oaiCost := EstimateCostUSD(ProtocolOpenAIChat, price, 1.0, 1000, 200, 500, 0)
	if math.Abs(oaiCost-0.00465) > 1e-9 {
		t.Fatalf("openai cost = %.9f, want 0.00465", oaiCost)
	}
}
