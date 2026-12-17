package modelgateway

import (
	"encoding/json"
	"fmt"
	"strings"
)

// defaultPricing lists USD per million tokens for the models AegisForge ships
// with defaults for. Anything unknown is priced with the conservative
// fallback so an unknown model can never bypass budgets.
var defaultPricing = map[string]Pricing{
	"anthropic/claude-opus-5-5":   {InputPerMTok: 4.00, OutputPerMTok: 20.00},
	"anthropic/claude-sonnet-5-5": {InputPerMTok: 2.00, OutputPerMTok: 10.00},
	"anthropic/claude-haiku-5-5":  {InputPerMTok: 0.10, OutputPerMTok: 0.50},
	"anthropic/claude-fable-5-2":  {InputPerMTok: 8.00, OutputPerMTok: 40.00},
	"claude-opus-5-5":             {InputPerMTok: 4.00, OutputPerMTok: 20.00},
	"claude-sonnet-5-5":           {InputPerMTok: 2.00, OutputPerMTok: 10.00},
	"claude-haiku-5-5":            {InputPerMTok: 0.10, OutputPerMTok: 0.50},
	"claude-fable-5-2":            {InputPerMTok: 8.00, OutputPerMTok: 40.00},
}

// fallbackPricing is deliberately expensive: unknown models are charged at a
// high rate so an unlisted model cannot quietly burn through budget.
var fallbackPricing = Pricing{InputPerMTok: 10.00, OutputPerMTok: 50.00}

// PriceTable maps model ids to prices.
type PriceTable struct {
	models map[string]Pricing
}

// LoadPriceTable merges optional JSON overrides of the form
// {"model-id": {"input": 1.5, "output": 6.0}} over the built-in defaults.
func LoadPriceTable(overrideJSON string) (*PriceTable, error) {
	t := &PriceTable{models: map[string]Pricing{}}
	for k, v := range defaultPricing {
		t.models[k] = v
	}
	if strings.TrimSpace(overrideJSON) != "" {
		var over map[string]Pricing
		if err := json.Unmarshal([]byte(overrideJSON), &over); err != nil {
			return nil, fmt.Errorf("parse pricing override: %w", err)
		}
		for k, v := range over {
			if v.InputPerMTok < 0 || v.OutputPerMTok < 0 {
				return nil, fmt.Errorf("pricing for %s must be non-negative", k)
			}
			t.models[k] = v
		}
	}
	return t, nil
}

// Lookup returns the price for model, or the conservative fallback.
func (t *PriceTable) Lookup(model string) Pricing {
	if p, ok := t.models[model]; ok {
		return p
	}
	return fallbackPricing
}

// Cost computes the USD cost of a completion.
func (t *PriceTable) Cost(model string, promptTokens, completionTokens int64) float64 {
	p := t.Lookup(model)
	return (float64(promptTokens)*p.InputPerMTok + float64(completionTokens)*p.OutputPerMTok) / 1_000_000
}
