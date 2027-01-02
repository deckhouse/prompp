// Copyright 2013 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package rules

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/promql/promqltest"
	"github.com/prometheus/prometheus/storage"
)

func TestGroup_Equals(t *testing.T) {
	tests := map[string]struct {
		first    *Group
		second   *Group
		expected bool
	}{
		"no query offset set on both groups": {
			first: &Group{
				name:     "group-1",
				file:     "file-1",
				interval: time.Minute,
			},
			second: &Group{
				name:     "group-1",
				file:     "file-1",
				interval: time.Minute,
			},
			expected: true,
		},
		"query offset set only on the first group": {
			first: &Group{
				name:        "group-1",
				file:        "file-1",
				interval:    time.Minute,
				queryOffset: pointerOf[time.Duration](time.Minute),
			},
			second: &Group{
				name:     "group-1",
				file:     "file-1",
				interval: time.Minute,
			},
			expected: false,
		},
		"query offset set on both groups to the same value": {
			first: &Group{
				name:        "group-1",
				file:        "file-1",
				interval:    time.Minute,
				queryOffset: pointerOf[time.Duration](time.Minute),
			},
			second: &Group{
				name:        "group-1",
				file:        "file-1",
				interval:    time.Minute,
				queryOffset: pointerOf[time.Duration](time.Minute),
			},
			expected: true,
		},
		"query offset set on both groups to different value": {
			first: &Group{
				name:        "group-1",
				file:        "file-1",
				interval:    time.Minute,
				queryOffset: pointerOf[time.Duration](time.Minute),
			},
			second: &Group{
				name:        "group-1",
				file:        "file-1",
				interval:    time.Minute,
				queryOffset: pointerOf[time.Duration](2 * time.Minute),
			},
			expected: false,
		},
	}

	for testName, testData := range tests {
		t.Run(testName, func(t *testing.T) {
			require.Equal(t, testData.expected, testData.first.Equals(testData.second))
			require.Equal(t, testData.expected, testData.second.Equals(testData.first))
		})
	}
}

func TestGroupInstantSelectCachePreservesBatchAndTemplateReads(t *testing.T) {
	// Arrange
	const metric = "rule_cache_input"
	ts := time.Unix(1, 0)
	loader, err := promqltest.NewLazyLoader(
		"load 1m\nrule_cache_seed 1",
		promqltest.LazyLoaderOpts{EnableAtModifier: true},
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, loader.Close()) })
	loader.WithSamplesTill(ts, func(err error) { require.NoError(t, err) })
	ctx := loader.Context()
	adapter := loader.Adapter()
	fanout := storage.NewFanout(log.NewNopLogger(), adapter, loader.LocalStorage())

	selector := metric + " @ 1"
	prime := NewRecordingRule("rule_cache_prime", mustExpr(t, "absent("+selector+")"), labels.EmptyLabels())
	producer := NewRecordingRule(metric, mustExpr(t, "7"), labels.EmptyLabels())
	dependent := NewRecordingRule("rule_cache_output", mustExpr(t, selector), labels.EmptyLabels())
	alert := NewAlertingRule(
		"RuleCacheTemplate", mustExpr(t, selector), 0, 0, labels.EmptyLabels(),
		labels.FromStrings("observed", `{{ with query "count(`+selector+`)" }}{{ . | first | value }}{{ end }}`),
		labels.EmptyLabels(), "", true, log.NewNopLogger(),
	)
	appendLateSample := func(ctx context.Context, ts time.Time) error {
		app := adapter.Appender(ctx)
		late := labels.FromStrings(labels.MetricName, metric, "source", "active")
		if _, errAppend := app.Append(0, late, ts.UnixMilli(), 9); errAppend != nil {
			return errAppend
		}

		return app.Commit()
	}
	group, err := NewGroup(GroupOptions{
		Name:     "active head reuse",
		Interval: time.Minute,
		Rules:    []Rule{prime, producer, dependent, alert},
		Opts: &ManagerOptions{
			Engine:                 loader.QueryEngine(),
			FanoutQueryable:        fanout,
			Batcher:                adapter,
			RuleInstantSelectCache: true,
			Logger:                 log.NewNopLogger(),
			NotifyFunc:             func(context.Context, string, ...*Alert) {},
			EngineQueryCtor: func(engine RuleQueryEngine, q storage.Queryable) RuleQueries {
				queries := engineRuleQueries(engine, q)
				eval := queries.Expr
				queries.Expr = func(
					ctx context.Context, expr parser.Expr, text string, t time.Time,
				) (promql.Vector, error) {
					if t.Equal(ts) && FromOriginContext(ctx).Name == metric {
						// Arrives after the active-head miss for metric was cached.
						if errAppend := appendLateSample(ctx, t); errAppend != nil {
							return nil, errAppend
						}
					}

					return eval(ctx, expr, text, t)
				}

				return queries
			},
		},
	})
	require.NoError(t, err)
	readOutput := EngineQueryFunc(loader.QueryEngine(), fanout)

	// Act
	group.Eval(ctx, ts)
	for _, rule := range group.Rules() {
		require.NoError(t, rule.LastError())
	}
	firstOutput, err := readOutput(ctx, dependent.Name(), ts)
	require.NoError(t, err)
	firstAlerts := alert.ActiveAlerts()
	next := ts.Add(time.Second)
	group.Eval(ctx, next)
	nextOutput, err := readOutput(ctx, dependent.Name(), next)
	require.NoError(t, err)

	// Assert
	require.Len(t, firstOutput, 1)
	require.Equal(t, float64(7), firstOutput[0].F, "the dependent rule reads the batch but not the late head row")
	require.Len(t, firstAlerts, 1)
	require.Equal(t, "2", firstAlerts[0].Annotations.Get("observed"), "the template reads both sources")
	require.Len(t, nextOutput, 2, "the next tick sees the late head row")
}

func TestGroupInstantSelectCacheReservesBudgetForRepeatedSelectors(t *testing.T) {
	// Arrange
	enableRuleBenchQueryStages(t)
	registry := prometheus.NewRegistry()
	loader, adapter := loadRuleBenchHead(t, registry, 1, 1)
	engine := newRuleBenchEngine(t, nil)
	opts := ruleBenchOptions(engine, adapter, loader.LocalStorage(), ruleQueryVariant{cache: true})
	const groupName = "mixed"
	rules := newRuleBenchRules(t, groupName, 1, benchEmptySelectors)
	// A one-off info() input must not turn off the static admission filter.
	info := &parser.Call{Func: parser.Functions["info"], Args: parser.Expressions{rules[0].Query()}}
	rules[0] = NewRecordingRule(rules[0].Name(), info, labels.EmptyLabels())
	group, err := NewGroup(GroupOptions{Name: groupName, Interval: time.Second, Rules: rules, Opts: opts})
	require.NoError(t, err)

	// Act
	group.Eval(loader.Context(), time.Now())

	// Assert
	for _, rule := range group.Rules() {
		require.NoError(t, rule.LastError(), rule.Name())
	}
	want := float64(benchEmptySelectors + 1)
	require.Equal(t, map[string]float64{
		benchStageLSS:         want,
		benchStageDataStorage: want,
	}, ruleBenchStageCounts(t, registry))
}

func TestGroupInstantSelectCacheReservesBudgetForRepeatedWindows(t *testing.T) {
	// Arrange
	enableRuleBenchQueryStages(t)
	registry := prometheus.NewRegistry()
	loader, adapter := loadRuleBenchHead(t, registry, 1, 1)
	engine := promql.NewEngine(promql.EngineOpts{
		MaxSamples:           10_000,
		Timeout:              time.Second,
		EnableAtModifier:     true,
		EnableNegativeOffset: true,
	})
	t.Cleanup(func() { require.NoError(t, engine.Close()) })
	opts := ruleBenchOptions(engine, adapter, loader.LocalStorage(), ruleQueryVariant{cache: true})
	queryOffset := time.Second
	evalTime := time.Now().Truncate(time.Second).Add(time.Second)
	repeated := []string{
		benchInput + " offset 1ms",
		benchInput + " @ start() offset 1ms",
		benchInput + " @ end()",
		fmt.Sprintf("%s @ %d offset 1s", benchInput, evalTime.Add(time.Second).Unix()),
	}
	rules := make([]Rule, 0, benchEmptySelectors+len(repeated))
	addRule := func(selector string) {
		expr := mustExpr(t, "sum("+selector+")")
		name := fmt.Sprintf("rule_shifted_window_%d", len(rules))
		rules = append(rules, NewRecordingRule(name, expr, labels.EmptyLabels()))
	}

	for i := range benchEmptySelectors {
		addRule(fmt.Sprintf("%s offset -%dms", benchInput, i+1))
	}
	for _, selector := range repeated {
		addRule(selector)
	}
	group, err := NewGroup(GroupOptions{
		Name: "shifted windows", Interval: time.Second, Rules: rules, Opts: opts, QueryOffset: &queryOffset,
	})
	require.NoError(t, err)

	// Act
	group.Eval(loader.Context(), evalTime.Add(queryOffset))

	// Assert
	for _, rule := range group.Rules() {
		require.NoError(t, rule.LastError(), rule.Name())
	}
	want := float64(benchEmptySelectors + 2)
	require.Equal(t, map[string]float64{
		benchStageLSS:         want,
		benchStageDataStorage: want,
	}, ruleBenchStageCounts(t, registry))
}

func TestGroupInstantSelectCacheSeparatesPhases(t *testing.T) {
	// Arrange
	const input = "rule_phase_input"
	ts := time.Unix(1, 0)
	loader, err := promqltest.NewLazyLoader("load 1m\n"+input+" 1", promqltest.LazyLoaderOpts{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, loader.Close()) })
	loader.WithSamplesTill(ts, func(err error) { require.NoError(t, err) })
	ctx := loader.Context()
	adapter := loader.Adapter()
	fanout := storage.NewFanout(log.NewNopLogger(), adapter, loader.LocalStorage())
	executor := NewConcurrentRuleEvalExecuter(1)
	executor.Run()
	t.Cleanup(executor.Stop)

	const output = "rule_phase_first"
	first := NewRecordingRule(output, mustExpr(t, "count("+input+")"), labels.EmptyLabels())
	first.SetNoDependencyRules(true)
	last := NewRecordingRule(
		"rule_phase_last", mustExpr(t, "count("+input+") + scalar("+output+")"), labels.EmptyLabels(),
	)
	group, err := NewGroup(GroupOptions{
		Name:     "phase boundary",
		Interval: time.Minute,
		Rules:    []Rule{first, last},
		Opts: &ManagerOptions{
			Engine:                 loader.QueryEngine(),
			FanoutQueryable:        fanout,
			Batcher:                adapter,
			ConcurrencyExecuter:    executor,
			RuleInstantSelectCache: true,
			Logger:                 log.NewNopLogger(),
			EngineQueryCtor: func(engine RuleQueryEngine, q storage.Queryable) RuleQueries {
				queries := engineRuleQueries(engine, q)
				eval := queries.Expr
				queries.Expr = func(
					ctx context.Context, expr parser.Expr, text string, t time.Time,
				) (promql.Vector, error) {
					if FromOriginContext(ctx).Name == last.Name() {
						app := adapter.Appender(ctx)
						late := labels.FromStrings(labels.MetricName, input, "source", "late")
						if _, errAppend := app.Append(0, late, t.UnixMilli(), 1); errAppend != nil {
							return nil, errAppend
						}
						if errCommit := app.Commit(); errCommit != nil {
							return nil, errCommit
						}
					}

					return eval(ctx, expr, text, t)
				}

				return queries
			},
		},
	})
	require.NoError(t, err)

	// Act
	group.Eval(ctx, ts)
	result, err := EngineQueryFunc(loader.QueryEngine(), fanout)(ctx, last.Name(), ts)

	// Assert
	require.NoError(t, first.LastError())
	require.NoError(t, last.LastError())
	require.NoError(t, err)
	require.Len(t, result, 1)
	require.Equal(t, float64(3), result[0].F, "the sequential phase sees the new head row and the first rule's output")
}

func pointerOf[T any](value T) *T {
	return &value
}

type reservingAppender struct {
	storage.Appender
	reserved int
}

func (a *reservingAppender) ReserveRuleSamples(n int) {
	a.reserved += n
}

func TestReserveRuleSamples(t *testing.T) {
	// The production appender reserves only floats. A histogram at the
	// threshold must not trigger the large-vector allocation path.
	app := &reservingAppender{}
	samples := make(promql.Vector, 1026)
	samples[0].H = &histogram.FloatHistogram{}
	samples[1].H = &histogram.FloatHistogram{}

	reserveRuleSamples(app, samples[:1023])
	reserveRuleSamples(app, samples[:1025])
	require.Zero(t, app.reserved)

	reserveRuleSamples(app, samples)
	require.Equal(t, 1024, app.reserved)
}
