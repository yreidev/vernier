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

func TestPromptCacheHitRatio(t *testing.T) {
	cases := []struct {
		name      string
		proto     Protocol
		in, r, w  int64
		wantRatio float64
		wantOK    bool
	}{
		{
			name:      "anthropic cache_read <= uncached input uses total prompt denominator",
			proto:     ProtocolAnthropic,
			in:        600,
			r:         400,
			w:         0,
			wantRatio: 0.4,
			wantOK:    true,
		},
		{
			name:      "anthropic includes cache_write in total prompt denominator",
			proto:     ProtocolAnthropic,
			in:        100,
			r:         800,
			w:         100,
			wantRatio: 0.8,
			wantOK:    true,
		},
		{
			name:      "anthropic pure cache_write first turn records cold 0 ratio",
			proto:     ProtocolAnthropic,
			in:        0,
			r:         0,
			w:         2000,
			wantRatio: 0.0,
			wantOK:    true,
		},
		{
			name:      "openai input already includes cached tokens",
			proto:     ProtocolOpenAIResponses,
			in:        1000,
			r:         400,
			w:         0,
			wantRatio: 0.4,
			wantOK:    true,
		},
		{
			name:      "unset protocol falls back to additive denominator when cache_read exceeds input",
			proto:     "",
			in:        100,
			r:         400,
			w:         0,
			wantRatio: 0.8,
			wantOK:    true,
		},
		{
			name:   "zero prompt tokens returns false",
			proto:  ProtocolOpenAIChat,
			in:     0,
			r:      0,
			w:      0,
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PromptCacheHitRatio(tc.proto, tc.in, tc.r, tc.w)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && math.Abs(got-tc.wantRatio) > 1e-9 {
				t.Fatalf("ratio = %.9f, want %.9f", got, tc.wantRatio)
			}
		})
	}
}
