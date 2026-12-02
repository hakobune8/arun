package rdad

import (
	"errors"
	"math/big"
	"strings"
)

// probePricing contains operator-approved upper prices across all applicable
// input and output classes, including any stacked cache charges. Rates are micro-units
// of Currency per million tokens or per hour of separately allocated GPU.
// Only disjoint charges belong here: a token price already including GPU use
// must not be combined with a charge for those same GPU resources.
type probePricing struct {
	Currency               string `json:"currency"`
	Version                string `json:"version"`
	Source                 string `json:"source"`
	MaxCostMicros          *int64 `json:"maxCostMicros"`
	InputMicrosPerMillion  *int64 `json:"inputMicrosPerMillion"`
	OutputMicrosPerMillion *int64 `json:"outputMicrosPerMillion"`
	GPUMode                string `json:"gpuMode"`
	GPUMicrosPerHour       *int64 `json:"gpuMicrosPerHour,omitempty"`
	GPUCallMillisCap       *int64 `json:"gpuCallMillisCap,omitempty"`
	GPUGoalMillisCap       *int64 `json:"gpuGoalMillisCap,omitempty"`
}

func (p *probePricing) validate() error {
	if p == nil || strings.TrimSpace(p.Version) == "" || strings.TrimSpace(p.Source) == "" {
		return errors.New("probe pricing requires an identified tariff version and source")
	}
	if len(p.Currency) != 3 || strings.Trim(p.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
		return errors.New("probe pricing requires a three-letter uppercase currency code")
	}
	if p.MaxCostMicros == nil || *p.MaxCostMicros < 0 ||
		p.InputMicrosPerMillion == nil || *p.InputMicrosPerMillion < 0 ||
		p.OutputMicrosPerMillion == nil || *p.OutputMicrosPerMillion < 0 {
		return errors.New("probe pricing requires explicit nonnegative goal ceiling and token prices")
	}
	switch p.GPUMode {
	case "not_applicable":
		if p.GPUMicrosPerHour != nil || p.GPUCallMillisCap != nil || p.GPUGoalMillisCap != nil {
			return errors.New("GPU tariff and ceilings conflict with not_applicable")
		}
	case "separate":
		if p.GPUMicrosPerHour == nil || *p.GPUMicrosPerHour < 0 || p.GPUCallMillisCap == nil ||
			*p.GPUCallMillisCap < 0 || p.GPUGoalMillisCap == nil || *p.GPUGoalMillisCap < *p.GPUCallMillisCap {
			return errors.New("separate GPU metering requires an explicit price and per-call and goal GPU ceilings")
		}
	default:
		return errors.New("probe pricing requires gpuMode not_applicable or separate")
	}
	return nil
}

// reservation returns the maximum tariff charge for one call. Admission also
// needs the remaining shared goal balance and the applicable GPU millisecond
// balance. A cost that cannot fit any int64 goal ceiling is never admissible.
func (p *probePricing) reservation(inputCap, outputCap int) (int64, error) {
	if p == nil {
		return 0, errors.New("probe tariff unavailable")
	}
	amount, err := p.estimate(inputCap, outputCap, p.GPUCallMillisCap)
	if err != nil {
		return 0, err
	}
	if !amount.IsInt64() {
		return 0, errors.New("probe reservation exceeds the representable goal ceiling")
	}
	return amount.Int64(), nil
}

// estimate prices measured usage even when it exceeds all configured limits.
// An absent GPU observation in separate mode is unknown, including when its
// price is zero. A wall-clock duration cannot stand in for allocated GPU time.
// The approved upper-price formula sums fractional charges and rounds up once per
// call to a whole micro-unit. It does not infer taxes, discounts or flat fees.
func (p *probePricing) estimate(inputTokens, outputTokens int, gpuMillis *int64) (*big.Int, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if inputTokens < 0 || outputTokens < 0 {
		return nil, errors.New("negative probe token usage")
	}
	if (p.GPUMode == "separate") != (gpuMillis != nil) || (gpuMillis != nil && *gpuMillis < 0) {
		return nil, errors.New("GPU usage must match the tariff and be explicitly nonnegative when separately metered")
	}

	const tokensPerMillion int64 = 1_000_000
	const millisPerHour int64 = 3_600_000
	// Use the common denominator for all terms so no conversion rounds early.
	input := new(big.Int).Mul(big.NewInt(int64(inputTokens)), big.NewInt(*p.InputMicrosPerMillion))
	output := new(big.Int).Mul(big.NewInt(int64(outputTokens)), big.NewInt(*p.OutputMicrosPerMillion))
	numerator := new(big.Int).Add(input, output)
	numerator.Mul(numerator, big.NewInt(millisPerHour))
	if gpuMillis != nil {
		gpu := new(big.Int).Mul(big.NewInt(*gpuMillis), big.NewInt(*p.GPUMicrosPerHour))
		numerator.Add(numerator, gpu.Mul(gpu, big.NewInt(tokensPerMillion)))
	}
	denominator := big.NewInt(tokensPerMillion * millisPerHour)
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(numerator, denominator, remainder)
	if remainder.Sign() != 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	return quotient, nil
}
