package autosharding

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/prometheus/prometheus/pp-pkg/storage/observations/query"
	"github.com/prometheus/prometheus/pp-pkg/storage/observations/resource"
)

const (
	// estimateProfileKey selects an operator-supplied calibration for observation only.
	estimateProfileKey = "auto_sharding_estimate_profile"
	// maxEstimateProfileBytes bounds startup decoding and the number of rows scanned per sample.
	maxEstimateProfileBytes = 64 << 10

	// queryShapeResultSeriesOffset is the first result-series bound in the flattened query shape.
	queryShapeResultSeriesOffset = queryShapeBoundCount
	// queryShapeEvaluatedSamplesOffset is the first evaluated-sample bound in the flattened query shape.
	queryShapeEvaluatedSamplesOffset = queryShapeResultSeriesOffset + queryShapeBoundCount
)

//
// estimateProfile
//

// estimateProfile lists measured operating regions under one CPU budget and one set of latency ceilings.
// Each row must have independently passed the stated budgets and sustained the measured input.
type estimateProfile struct {
	ValidUntil time.Time          `json:"valid_until"`
	CPU        resource.CPUBudget `json:"cpu"`
	AppendP95  time.Duration      `json:"append_p95_ns"`
	WaitP95    time.Duration      `json:"wait_p95_ns"`
	QueryP95   time.Duration      `json:"query_p95_ns"`
	Rows       []estimateRow      `json:"rows"`
}

// estimate chooses the smallest measured shard count covering this qualified window, without extrapolating.
func (p *estimateProfile) estimate(policy *Policy, now time.Time, interval *estimateInterval) uint16 {
	if !now.Before(p.ValidUntil) || interval.current.Resource.Process().Budget != p.CPU {
		return 0
	}

	load := interval.load()
	var target uint16
	for i := range p.Rows {
		row := &p.Rows[i]
		if row.Shards < policy.MinShards || row.Shards > policy.MaxShards || (target != 0 && row.Shards >= target) {
			continue
		}

		if row.matches(&load) {
			target = row.Shards
		}
	}

	return target
}

// validate rejects incomplete calibration and ceilings weaker than the live observer's policy.
//
//revive:disable-next-line:cyclomatic // this is a complex algorithm.
func (p *estimateProfile) validate(policy *Policy) error {
	if p.ValidUntil.IsZero() || len(p.Rows) == 0 {
		return errors.New("estimate profile needs an expiry and measured rows")
	}

	if p.CPU.GOMAXPROCS <= 0 || p.CPU.AllowedCPUs == "" || p.CPU.EffectiveCPUs <= 0 || p.CPU.QuotaCPUs < 0 {
		return errors.New("invalid estimate profile CPU budget")
	}

	for _, limits := range [...]struct{ profile, observe time.Duration }{
		{profile: p.AppendP95, observe: policy.AppendP95},
		{profile: p.WaitP95, observe: policy.WaitP95},
		{profile: p.QueryP95, observe: policy.QueryP95},
	} {
		if limits.profile <= 0 || limits.profile > limits.observe {
			return errors.New("estimate profile budgets must be positive and no weaker than observe-only budgets")
		}
	}

	for i := range p.Rows {
		if !p.Rows[i].valid() {
			return fmt.Errorf("invalid estimate profile row %d", i+1)
		}
	}

	return nil
}

//
// estimateRow
//

// estimateRow describes the measured envelope for one sustained shard count.
type estimateRow struct {
	Shards                 uint16                `json:"shards"`
	AppendCallsPerSecond   estimateRange         `json:"append_calls_per_second"`
	AppendSamplesPerSecond estimateRange         `json:"append_samples_per_second"`
	CacheMissesPerSecond   estimateRange         `json:"cache_misses_per_second"`
	InputSamplesP95        estimateRange         `json:"input_samples_p95"`
	InputSeriesP95         estimateRange         `json:"input_series_p95"`
	HeadAgeSeconds         estimateRange         `json:"head_age_seconds"`
	HeadSeries             estimateRange         `json:"head_series"`
	RetainedHeads          estimateRange         `json:"retained_heads"`
	Instant                *estimateQueryProfile `json:"instant"`
	Range                  *estimateQueryProfile `json:"range"`
}

// matches requires every observed dimension, including whole p95 buckets, to fit the row.
func (r *estimateRow) matches(load *estimateLoad) bool {
	for _, match := range [...]struct {
		limits estimateRange
		values estimateRange
	}{
		{r.AppendCallsPerSecond, exactEstimateValue(load.calls)},
		{r.AppendSamplesPerSecond, exactEstimateValue(load.samples)},
		{r.CacheMissesPerSecond, exactEstimateValue(load.misses)},
		{r.InputSamplesP95, load.inputSamples},
		{r.InputSeriesP95, load.inputSeries},
		{r.HeadAgeSeconds, load.age},
		{r.HeadSeries, load.series},
		{r.RetainedHeads, load.retained},
	} {
		if !match.limits.contains(match.values) {
			return false
		}
	}

	return r.Instant.matches(&load.queries[query.Instant]) && r.Range.matches(&load.queries[query.Range])
}

// valid rejects inverted ranges and rows without measured append exposure.
func (r *estimateRow) valid() bool {
	if r.Shards == 0 || r.AppendCallsPerSecond.Min <= 0 || r.AppendSamplesPerSecond.Min <= 0 {
		return false
	}

	for _, limits := range [...]estimateRange{
		r.AppendCallsPerSecond, r.AppendSamplesPerSecond, r.CacheMissesPerSecond,
		r.InputSamplesP95, r.InputSeriesP95, r.HeadAgeSeconds, r.HeadSeries, r.RetainedHeads,
	} {
		if !limits.valid() {
			return false
		}
	}

	return r.Instant.valid() && r.Range.valid()
}

//
// estimateQueryProfile
//

// estimateQueryProfile describes one active class; nil describes zero queries of that class.
type estimateQueryProfile struct {
	CallsPerSecond      estimateRange `json:"calls_per_second"`
	EvalWindowP95NS     estimateRange `json:"eval_window_p95_ns"`
	ResultSeriesP95     estimateRange `json:"result_series_p95"`
	EvaluatedSamplesP95 estimateRange `json:"evaluated_samples_p95"`
}

// matches refuses sparse active classes and never treats them as measured idleness.
func (p *estimateQueryProfile) matches(load *estimateQueryLoad) bool {
	if p == nil {
		return load.calls == 0
	}

	return load.qualified && p.CallsPerSecond.contains(exactEstimateValue(load.calls)) &&
		p.EvalWindowP95NS.contains(load.evalWindow) && p.ResultSeriesP95.contains(load.resultSeries) &&
		p.EvaluatedSamplesP95.contains(load.evaluatedSamples)
}

// valid requires positive exposure for a class configured as active.
func (p *estimateQueryProfile) valid() bool {
	return p == nil || p.CallsPerSecond.Min > 0 && p.CallsPerSecond.valid() && p.EvalWindowP95NS.valid() &&
		p.ResultSeriesP95.valid() && p.EvaluatedSamplesP95.valid()
}

//
// estimateRange
//

// estimateRange is a closed calibration interval. Values outside it are not extrapolated.
type estimateRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// exactEstimateValue represents a scalar as an interval for range matching.
func exactEstimateValue(value float64) estimateRange {
	return estimateRange{Min: value, Max: value}
}

// loadEstimateProfile decodes a bounded regular file explicitly selected by the operator.
func loadEstimateProfile(path string, policy *Policy) (*estimateProfile, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat estimate profile: %w", err)
	}

	if !info.Mode().IsRegular() || info.Size() > maxEstimateProfileBytes {
		return nil, errors.New("estimate profile must be a regular file within the size limit")
	}

	file, err := os.Open(path) // #nosec G304 -- explicitly selected by the operator at startup.
	if err != nil {
		return nil, fmt.Errorf("open estimate profile: %w", err)
	}
	defer file.Close()

	reader := &io.LimitedReader{R: file, N: maxEstimateProfileBytes + 1}
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	var profile estimateProfile
	if err = decoder.Decode(&profile); err != nil {
		return nil, fmt.Errorf("decode estimate profile: %w", err)
	}

	if _, err = decoder.Token(); !errors.Is(err, io.EOF) || reader.N == 0 {
		return nil, errors.New("estimate profile must contain exactly one JSON object within the size limit")
	}

	if err = profile.validate(policy); err != nil {
		return nil, err
	}

	return &profile, nil
}

// contains requires the full observed bound to be inside the calibrated range.
func (r estimateRange) contains(value estimateRange) bool {
	return value.Min >= r.Min && value.Max <= r.Max
}

// valid checks nonnegative finite bounds in ascending order.
func (r estimateRange) valid() bool {
	return r.Min >= 0 && r.Max >= r.Min && !math.IsInf(r.Max, 1)
}

//
// estimateSample
//

// estimateSample carries an optional calibration lookup and its output for one observation.
type estimateSample struct {
	profile *estimateProfile
	now     time.Time
	shards  uint16
}

//
// estimateInterval
//

// estimateInterval borrows the same qualified window and snapshots used for the neighbor decision.
type estimateInterval struct {
	previous *Observation
	current  *Observation
	window   *window
}

// load builds the calibration lookup once, regardless of the number of rows.
func (i *estimateInterval) load() estimateLoad {
	w := i.window
	seconds := w.duration / float64(time.Second)
	beforeHead, head := i.previous.Resource.Head(), i.current.Resource.Head()
	load := estimateLoad{
		calls:        float64(w.current.Offered.Calls-w.before.Offered.Calls) / seconds,
		samples:      float64(w.current.Offered.Samples-w.before.Offered.Samples) / seconds,
		misses:       float64(w.current.CacheMissSeries-w.before.CacheMissSeries) / seconds,
		inputSamples: estimateRange{Min: w.profile.samplesLower, Max: w.profile.samplesUpper},
		inputSeries:  estimateRange{Min: w.profile.seriesLower, Max: w.profile.seriesUpper},
		age: estimateRange{
			Min: i.previous.Resource.Age().Seconds(),
			Max: i.current.Resource.Age().Seconds(),
		},
		series: estimateRange{
			Min: float64(beforeHead.Series),
			Max: float64(head.Series),
		},
		retained: estimateRange{
			Min: float64(min(beforeHead.RetainedHeads, head.RetainedHeads)),
			Max: float64(max(beforeHead.RetainedHeads, head.RetainedHeads)),
		},
	}

	for _, kind := range [...]query.Type{query.Instant, query.Range} {
		before, after := i.previous.Queries.Profile(kind), i.current.Queries.Profile(kind)
		shape := &w.profile.queries[kind]
		load.queries[kind] = estimateQueryLoad{
			calls:     float64(after.Completed()-before.Completed()) / seconds,
			qualified: w.profile.queryTypes&(1<<kind) != 0,
			evalWindow: estimateRange{
				Min: shape[0],
				Max: shape[1],
			},
			resultSeries: estimateRange{
				Min: shape[queryShapeResultSeriesOffset],
				Max: shape[queryShapeResultSeriesOffset+1],
			},
			evaluatedSamples: estimateRange{
				Min: shape[queryShapeEvaluatedSamplesOffset],
				Max: shape[queryShapeEvaluatedSamplesOffset+1],
			},
		}
	}

	return load
}

//
// estimateLoad
//

// estimateLoad describes the measured append and head dimensions of a single observation window.
type estimateLoad struct {
	calls, samples, misses    float64
	inputSamples, inputSeries estimateRange
	age, series, retained     estimateRange
	queries                   [query.TypeCount]estimateQueryLoad
}

//
// estimateQueryLoad
//

// estimateQueryLoad preserves the observed call rate even when the shape is unqualified.
type estimateQueryLoad struct {
	calls            float64
	qualified        bool
	evalWindow       estimateRange
	resultSeries     estimateRange
	evaluatedSamples estimateRange
}
