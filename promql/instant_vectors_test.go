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

package promql_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/value"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/promqltest"
	"github.com/prometheus/prometheus/util/stats"
)

// Run the existing PromQL acceptance tests with the new evaluator enabled.
func TestInstantVectorsBuiltins(t *testing.T) {
	promqltest.RunBuiltinTests(t, promqltest.NewTestEngineWithOpts(t, promql.EngineOpts{
		EnableInstantVectors: true, EnableInstantPlans: true,
		EnableDelayedNameRemoval: true,
		EnableAtModifier:         true,
		EnableNegativeOffset:     true,
		MaxSamples:               promqltest.DefaultMaxSamplesPerQuery,
		Timeout:                  100 * time.Second,
		NoStepSubqueryIntervalFn: func(int64) int64 { return 60000 },
	}))
}

func TestInstantVectorsDifferential(t *testing.T) {
	// Force the full-grid arithmetic path and exercise its sparse fallback.
	denseInput := ""
	for i := range 40 {
		denseInput += fmt.Sprintf("  dense_a{pod=\"%d\"} 1 0 -0 NaN\n", i)
		if i%5 != 4 {
			denseInput += fmt.Sprintf("  dense_b{pod=\"%d\",node=\"x\"} 0 1 Inf 3\n", i)
		}
	}
	for i := range 40 {
		denseInput += fmt.Sprintf("  parts{pod=\"%d\",g=\"%d\"} 3 stale 2 NaN\n", i, i%4)
	}
	denseInput += "  sparse{pod=\"0\"} 1 stale 3 4\n"
	db := promqltest.LoadedStorage(t, `
load 30s
`+denseInput+`  cpu{namespace="alpha",name="vm",core="0"} 0 3 4 5
  cpu_peer{namespace="alpha",name="vm",core="0"} 1 3 5 7
  cpu{namespace="alpha",name="vm",core="1"} 1 2 4 8
  cpu{namespace="beta",name="vm",core="0"} 0 0 1 2
  cpu{namespace="beta",name="gone",core="1"} 2 3 4 stale
  cpu{name="other",core="0"} 3 4 5 _
  size{namespace="alpha",name="vm",node="x"} 8
  size{namespace="beta",name="vm",node="y"} 10
  size{name="other",node="x"} 6
  running{namespace="alpha",name="vm"} 1
  running{namespace="beta",name="vm"} 0
  twin_a{name="vm"} 1
  twin_b{name="vm"} 2
  unusual{g="bad",i="1"} NaN
  unusual{g="bad",i="2"} 1
  unusual{g="infs",i="1"} Inf
  unusual{g="infs",i="2"} -Inf
  unusual{g="huge",i="1"} 1e308
  unusual{g="huge",i="2"} 1e308
  unusual{g="sign",i="1"} -0
  unusual{g="tiny",i="1"} 1e20
  unusual{g="tiny",i="2"} 1
  unusual{g="tiny",i="3"} -1e20
  mixed{g="a",i="1"} 1
  mixed{g="a",i="2"} {{schema:1 count:5 sum:20 buckets:[1 2 1 1]}}
`)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	const join = `sum by (namespace) (max by (namespace,name) (cpu * on(namespace,name) group_left(node) size) and on(namespace,name) (max by(namespace,name) (running) == 1))`
	exprs := []string{
		join, `sum(max by(namespace,name,core) (rate(cpu[2m])))`,
		`sum(cpu * cpu_peer) / sum(cpu + cpu_peer)`, `sum(cpu > bool cpu_peer)`, `cpu + on(namespace,name) group_left(node) size`,
		`max by(namespace,name) (cpu) * on(namespace,name) group_left() (1 - max by(namespace,name) (running))`,
		`cpu or cpu_peer`, `cpu unless cpu_peer`, `cpu and on(namespace,name) (running == 1)`,
		`sum by(namespace,name) (cpu offset 10m)`, `count(cpu{name="missing"}) or vector(0)`,
		`100 * sum(cpu) / sum(size)`, `sum by(name) (1 - cpu / 4)`, `sum(cpu > 3)`,
		`max by(namespace,name) (cpu) / on(namespace,name) size`, `size * on(namespace,name) group_right(node) cpu`,
		`cpu / ignoring(core) running`, `size + on(name) group_left() running`, // Non-unique matches.
		`cpu == bool 1`, `2 < cpu`, `(cpu > 0) unless on(namespace,name) running`, `cpu or on(name) size`,
		`cpu{name="gone"}`, `cpu offset 30s`, `cpu @ 30`, `sum(absent_metric) or vector(0)`,
		`sum by(namespace,absent)(cpu)`, `max without(core)(cpu)`, `group by(__name__,name)({__name__=~"twin_.*"})`,
		`count by (namespace)(cpu{namespace=""})`, `{__name__=~"twin_.*"} * 2`, // Duplicate output labels.
		`sum by(g) (unusual)`, `max by(g) (unusual)`, `avg by(g) (unusual)`, `unusual / 0`,
		`sum by(g)(mixed)`, `max by(g)(mixed)`, `count by(g)(mixed)`, `mixed * 2`,
		`(mixed * 2) + (mixed * 2)`,
		`sum(cpu) + sum(mixed)`, `max_over_time(sum(cpu)[1m:30s])`, `scalar(sum(cpu))`,
	}

	for _, op := range []string{"sum", "count", "group", "max", "min"} {
		for _, by := range []string{"", " by (pod)", " by (g)"} {
			exprs = append(exprs, op+by+"(dense_a)", op+by+"(parts)", op+by+"(dense_a or parts)")
		}
	}
	exprs = append(exprs, "dense_a and on(pod) dense_b", "1 > dense_a", "parts == 2", "parts + on(pod) dense_b", "dense_a * on(pod) dense_b", "dense_a / ignoring(node) dense_b", "dense_a + 2", "1 - dense_a", "dense_a / time()", "(dense_a or sparse) / 2", "{__name__=~\"dense_a|sparse\"} * 2", "dense_a + on(pod) group_left(node) dense_b", "sum((dense_a * 4) / 3)")
	// Marshal while the query still owns its slices. Preserve result order, timestamps,
	// signed zeros and histogram buckets. Warning maps have no ordering guarantee.
	type outcome struct {
		kind, err       string
		wire            []byte
		warnings, infos []string
		samples         stats.QuerySamples
	}
	run := func(t *testing.T, expr string, fast, delayed bool, limit int, span time.Duration, canceled bool) outcome {
		t.Helper()
		eng := promql.NewEngine(promql.EngineOpts{
			EnableInstantVectors: fast, EnableInstantPlans: fast,
			EnableDelayedNameRemoval:   delayed,
			EnablePerStepStats:         true,
			EnableAtModifier:           true,
			MaxSamples:                 limit,
			Timeout:                    10 * time.Second,
			LabelReplaceCacheSize:      -1,
			LabelReplaceRegexCacheSize: -1,
		})
		defer func() { require.NoError(t, eng.Close()) }()
		opts := promql.NewPrometheusQueryOpts(true, 0)
		var q promql.Query
		var err error
		at := time.Unix(90, 0)
		if span < 0 {
			q, err = eng.NewInstantQuery(t.Context(), db, opts, expr, at)
		} else {
			q, err = eng.NewRangeQuery(t.Context(), db, opts, expr, at.Add(-span), at, 30*time.Second)
		}
		require.NoError(t, err)
		defer q.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if canceled {
			cancel()
		}
		r := q.Exec(ctx)
		var o outcome
		o.samples = *q.Stats().Samples
		o.samples.TotalSamplesPerStep = slices.Clone(o.samples.TotalSamplesPerStep)
		o.warnings, o.infos = r.Warnings.AsStrings(expr, 0, 0)
		slices.Sort(o.warnings)
		slices.Sort(o.infos)
		if r.Err != nil {
			o.err = fmt.Sprintf("%T: %v", r.Err, r.Err)
			return o
		}
		o.kind = string(r.Value.Type())
		o.wire, err = json.Marshal(r.Value)
		require.NoError(t, err)
		return o
	}
	for _, delayed := range []bool{false, true} {
		for _, expr := range exprs {
			t.Run(fmt.Sprintf("delayed=%t/%s", delayed, expr), func(t *testing.T) {
				check := func(limit int, span time.Duration, canceled bool) outcome {
					t.Helper()
					want := run(t, expr, false, delayed, limit, span, canceled)
					got := run(t, expr, true, delayed, limit, span, canceled)
					require.Equal(t, want, got, "limit=%d span=%s canceled=%t", limit, span, canceled)
					return want
				}
				reference := check(10000, -1, false)
				if n := reference.samples.PeakSamples; reference.err == "" && n > 1 {
					check(n, -1, false)
					check(n-1, -1, false)
				}
				if len(expr) > 0 && (strings.Contains(expr, "dense_a") || strings.Contains(expr, "parts")) {
					span := 90 * time.Second
					ref := check(10000, span, false)
					if n := ref.samples.PeakSamples; n > 1 {
						check(n, span, false)
						check(n-1, span, false)
					}
					check(10000, span, true)
				}
				if expr == join {
					require.Empty(t, reference.err)
					require.NotEmpty(t, reference.wire)
					check(10000, 0, false)
					check(10000, 90*time.Second, false)
					require.NotEmpty(t, check(10000, -1, true).err)
				}
			})
		}
	}
}

// The same query at the same evaluation time must observe each committed write.
func TestInstantVectorsFreshness(t *testing.T) {
	db := promqltest.LoadedStorage(t, `
load 30s
  gauge{instance="a"} 1
`)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	eng := promqltest.NewTestEngineWithOpts(t, promql.EngineOpts{
		EnableInstantVectors: true, EnableInstantPlans: true,
		MaxSamples: 1000,
		Timeout:    10 * time.Second,
	})
	check := func(want float64) {
		t.Helper()
		q, err := eng.NewInstantQuery(t.Context(), db, nil, "sum(max by(instance)(gauge) * 2)", time.Unix(90, 0))
		require.NoError(t, err)
		defer q.Close()
		v, err := q.Exec(t.Context()).Vector()
		require.NoError(t, err)
		require.Len(t, v, 1)
		require.Equal(t, want, v[0].F)
	}
	write := func(ts int64, instance string, f float64) {
		t.Helper()
		a := db.Appender(t.Context())
		_, err := a.Append(0, labels.FromStrings("__name__", "gauge", "instance", instance), ts*1000, f)
		require.NoError(t, err)
		require.NoError(t, a.Commit())
	}
	check(2)
	write(30, "a", 3)
	check(6)
	write(60, "b", 7)
	check(20)
	write(90, "a", math.Float64frombits(value.StaleNaN))
	check(14)
}
