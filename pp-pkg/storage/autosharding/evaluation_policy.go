package autosharding

import (
	"fmt"
	"math"
	"time"
)

// evaluationPercentScale converts explicit percentage points to a dimensionless ratio.
const evaluationPercentScale = 100

// EvaluationPolicy supplies experimental comparability and benefit thresholds without runtime defaults.
// Core uses the same latency, exposure and resource limits as the proposal kernel.
// Head age, cardinality and retained-head tolerances must be calibrated together; age alone is not warmup.
// MaxRateDriftPct also bounds query rates and cache-miss events per completed input sample.
type EvaluationPolicy struct {
	Core                       Policy
	MaxQueryRegressionPct      float64
	MinImprovementPct          float64
	MaxRateDriftPct            float64
	MaxSeriesDriftPct          float64
	MinHeadAge                 time.Duration
	MinHeadSeries              uint64
	MaxHeadAgeDifference       time.Duration
	MaxBaselineAge             time.Duration
	MaxRetainedHeadsDifference int
}

// validate rejects incomplete policy before any snapshots are evaluated.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (p *EvaluationPolicy) validate() error {
	if p == nil {
		return fmt.Errorf("%w: missing evaluation policy", ErrPolicy)
	}

	if err := p.Core.validate(); err != nil {
		return fmt.Errorf("evaluation core: %w", err)
	}

	for _, value := range [...]float64{
		p.MaxQueryRegressionPct, p.MinImprovementPct, p.MaxRateDriftPct, p.MaxSeriesDriftPct,
	} {
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
			return fmt.Errorf("%w: evaluation percentages must be finite and nonnegative", ErrPolicy)
		}
	}

	if p.MinImprovementPct >= evaluationPercentScale {
		return fmt.Errorf("%w: improvement must be less than 100 percent", ErrPolicy)
	}

	if p.MinHeadAge <= 0 || p.MinHeadSeries == 0 || p.MaxHeadAgeDifference <= 0 || p.MaxBaselineAge <= 0 ||
		p.MaxRetainedHeadsDifference < 0 {
		return fmt.Errorf("%w: evaluation exposure and comparability", ErrPolicy)
	}

	return nil
}
