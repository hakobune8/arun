package rdad

import (
	"encoding/json"
	"math"
	"testing"
)

func probeCostInt64(n int64) *int64 { return &n }

func linearProbeTariff() probePricing {
	return probePricing{
		Currency: "JPY", Version: "v1", Source: "synthetic test tariff",
		MaxCostMicros: probeCostInt64(100), InputMicrosPerMillion: probeCostInt64(2),
		OutputMicrosPerMillion: probeCostInt64(1), GPUMode: "not_applicable",
	}
}

func TestProbePricingValidation(t *testing.T) {
	tariff := linearProbeTariff()
	if err := tariff.validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*probePricing)
	}{
		{"malformed currency", func(p *probePricing) { p.Currency = "U$D" }},
		{"version absent", func(p *probePricing) { p.Version = " " }},
		{"source absent", func(p *probePricing) { p.Source = "" }},
		{"goal absent", func(p *probePricing) { p.MaxCostMicros = nil }},
		{"goal negative", func(p *probePricing) { p.MaxCostMicros = probeCostInt64(-1) }},
		{"input rate absent", func(p *probePricing) { p.InputMicrosPerMillion = nil }},
		{"output rate negative", func(p *probePricing) { p.OutputMicrosPerMillion = probeCostInt64(-1) }},
		{"GPU mode absent", func(p *probePricing) { p.GPUMode = "" }},
		{"GPU price inapplicable", func(p *probePricing) { p.GPUMicrosPerHour = probeCostInt64(0) }},
		{"GPU goal inapplicable", func(p *probePricing) { p.GPUGoalMillisCap = probeCostInt64(0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := tariff
			tc.edit(&p)
			if err := p.validate(); err == nil {
				t.Fatal("accepted invalid tariff")
			}
		})
	}
	var absent *probePricing
	if _, err := absent.reservation(1, 1); err == nil {
		t.Fatal("reserved without a tariff")
	}
}

func TestProbePricingExplicitZero(t *testing.T) {
	var p probePricing
	if err := json.Unmarshal([]byte(`{"currency":"USD","version":"test","source":"fixture","maxCostMicros":0,"inputMicrosPerMillion":0,"outputMicrosPerMillion":0,"gpuMode":"not_applicable"}`), &p); err != nil {
		t.Fatal(err)
	}
	if amount, err := p.reservation(100, 200); err != nil || amount != 0 {
		t.Fatalf("explicit zero rates and ceiling: amount=%d err=%v", amount, err)
	}
	if _, err := p.estimate(1, 1, probeCostInt64(0)); err == nil {
		t.Fatal("accepted GPU observation for inapplicable meter")
	}
	p.GPUMode = "separate"
	p.GPUMicrosPerHour, p.GPUCallMillisCap, p.GPUGoalMillisCap = probeCostInt64(0), probeCostInt64(1), probeCostInt64(2)
	if _, err := p.estimate(1, 1, nil); err == nil {
		t.Fatal("settled a missing applicable GPU observation at a zero rate")
	}
	if amount, err := p.estimate(1, 1, probeCostInt64(0)); err != nil || amount.Sign() != 0 {
		t.Fatalf("zero-valued applicable GPU observation: amount=%v err=%v", amount, err)
	}
}

func TestProbePricingSeparateGPU(t *testing.T) {
	p := linearProbeTariff()
	p.GPUMode = "separate"
	p.GPUMicrosPerHour, p.GPUCallMillisCap, p.GPUGoalMillisCap = probeCostInt64(1), probeCostInt64(1_080_000), probeCostInt64(1_080_000)
	// 0.6 input + 0.1 output + 0.3 GPU = 1 micro-unit exactly.
	if reserved, err := p.reservation(300_000, 100_000); err != nil || reserved != 1 {
		t.Fatalf("reserved=%d err=%v", reserved, err)
	}
	for _, tc := range []struct {
		input, output   int
		gpuMillis, want int64
	}{
		{300_000, 100_000, 1_080_000, 1},
		{300_001, 100_000, 1_080_000, 2},
		{300_000, 100_000, 1_080_001, 2}, // preserve overrun beyond both GPU caps
		{0, 0, 1, 1},
		{0, 0, 0, 0},
	} {
		amount, err := p.estimate(tc.input, tc.output, &tc.gpuMillis)
		if err != nil || !amount.IsInt64() || amount.Int64() != tc.want {
			t.Errorf("estimate(%d,%d,%d): amount=%v want=%d err=%v", tc.input, tc.output, tc.gpuMillis, amount, tc.want, err)
		}
	}
	for _, tc := range []struct {
		rate, call, goal *int64
	}{
		{nil, probeCostInt64(0), probeCostInt64(1)},
		{probeCostInt64(0), nil, probeCostInt64(1)},
		{probeCostInt64(0), probeCostInt64(1), nil},
		{probeCostInt64(1), probeCostInt64(2), probeCostInt64(1)},
		{probeCostInt64(-1), probeCostInt64(0), probeCostInt64(0)},
		{probeCostInt64(0), probeCostInt64(-1), probeCostInt64(0)},
	} {
		p.GPUMicrosPerHour, p.GPUCallMillisCap, p.GPUGoalMillisCap = tc.rate, tc.call, tc.goal
		if err := p.validate(); err == nil {
			t.Fatal("accepted invalid separate GPU tariff")
		}
	}
}

func TestProbePricingPreservesUnrepresentableReceipt(t *testing.T) {
	p := linearProbeTariff()
	p.InputMicrosPerMillion, p.MaxCostMicros = probeCostInt64(math.MaxInt64), probeCostInt64(math.MaxInt64)
	if amount, err := p.reservation(1_000_000, 0); err != nil || amount != math.MaxInt64 {
		t.Fatalf("representable reservation: amount=%d err=%v", amount, err)
	}
	if _, err := p.reservation(1_000_001, 0); err == nil {
		t.Fatal("accepted unrepresentable reservation")
	}
	amount, err := p.estimate(2_000_000, 0, nil)
	if err != nil || amount.String() != "18446744073709551614" {
		t.Fatalf("lost oversized receipt: amount=%v err=%v", amount, err)
	}
	if _, err := p.estimate(-1, 0, nil); err == nil {
		t.Fatal("accepted negative usage")
	}
}
