package promql_test

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-kit/log"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/promql/promqltest"
	"github.com/prometheus/prometheus/storage"
)

// instantASTSuite compares both instant constructors on the same time series.
type instantASTSuite struct {
	suite.Suite

	engine    *promql.Engine
	queryable storage.Queryable
}

func TestInstantQueryFromExpr(t *testing.T) {
	suite.Run(t, new(instantASTSuite))
}

func (s *instantASTSuite) SetupSuite() {
	t := s.T()
	s.engine = promqltest.NewTestEngine(t, false, time.Minute, 1000)
	store := promqltest.LoadedStorage(t, `
		load 1m
			metric{job="a",instance="1"} 1 3 8 13
			metric{job="a",instance="2"} 2 4 9 14
			target{job="a",env="prod"} 10 11 12 13
	`)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	s.queryable = store
}

func (s *instantASTSuite) TestConcurrentEvaluation() {
	// Arrange
	const text = `metric{instance="1"} @ start() + metric{instance="1"} @ end() + scalar(metric{instance="1"} @ 60)`
	source, err := parser.ParseExpr(text)
	s.Require().NoError(err)
	original, err := parser.ParseExpr(text)
	s.Require().NoError(err)
	ctx := s.T().Context()
	cases := []struct {
		ts       time.Time
		value    float64
		query    promql.Query
		buildErr error
		result   *promql.Result
	}{
		{ts: time.Unix(60, 0), value: 9},
		{ts: time.Unix(120, 0), value: 19},
	}

	// Act
	var prepared, evaluated sync.WaitGroup
	prepared.Add(len(cases))
	for i := range cases {
		evaluated.Go(func() {
			tc := &cases[i]
			tc.query, tc.buildErr = s.engine.NewInstantQueryFromExpr(
				s.queryable,
				nil,
				source,
				text,
				tc.ts,
			)
			prepared.Done()
			prepared.Wait()
			if tc.buildErr == nil {
				tc.result = tc.query.Exec(ctx)
			}
		})
	}
	evaluated.Wait()

	// Assert
	s.Equal(original, source)
	for _, tc := range cases {
		s.Require().NoError(tc.buildErr)
		s.T().Cleanup(tc.query.Close)
		samples, err := tc.result.Vector()
		s.Require().NoError(err)
		s.Require().Len(samples, 1)
		s.Equal(tc.value, samples[0].F)
		s.Equal(tc.ts.UnixMilli(), samples[0].T)
	}
}

func (s *instantASTSuite) TestParity() {
	tests := []struct {
		name     string
		text     string
		wantType parser.ValueType
	}{
		{name: "scalar unary expression", text: `-(2 + 3)`, wantType: parser.ValueTypeScalar},
		{
			name:     "vector selector with regex and offset",
			text:     `metric{instance=~"1|2"} offset 1m`,
			wantType: parser.ValueTypeVector,
		},
		{name: "explicit at and negative offset", text: `metric @ 60 offset -1m`, wantType: parser.ValueTypeVector},
		{name: "matrix selector at end", text: `sum_over_time(metric[2m] @ end())`, wantType: parser.ValueTypeVector},
		{
			name:     "subquery with offset at start",
			text:     `sum_over_time((metric offset 1m)[2m:1m] @ start())`,
			wantType: parser.ValueTypeVector,
		},
		{
			name:     "grouping and binary matching",
			text:     `sum by (job, instance) (metric) + on (job) group_left (env) target`,
			wantType: parser.ValueTypeVector,
		},
		{name: "comparison with bool", text: `metric > bool 5`, wantType: parser.ValueTypeVector},
		{
			name:     "function with string arguments",
			text:     `label_replace(metric, "env", "$1", "instance", "(.*)")`,
			wantType: parser.ValueTypeVector,
		},
		{name: "top level op_top", text: `op_top(1, metric)`, wantType: parser.ValueTypeVector},
	}

	for _, tc := range tests {
		s.Run(tc.name, func() {
			// Arrange
			const description = "diagnostic text, not a PromQL expression"
			ctx := s.T().Context()
			at := time.Unix(120, 0)
			expr, err := parser.ParseExpr(tc.text)
			s.Require().NoError(err)
			textQuery, err := s.engine.NewInstantQuery(
				ctx,
				s.queryable,
				nil,
				tc.text,
				at,
			)
			s.Require().NoError(err)
			defer textQuery.Close()
			want := textQuery.Exec(ctx)
			s.Require().NoError(want.Err)

			// Act
			astQuery, err := s.engine.NewInstantQueryFromExpr(
				s.queryable,
				nil,
				expr,
				description,
				at,
			)
			s.Require().NoError(err)
			defer astQuery.Close()
			got := astQuery.Exec(ctx)

			// Assert
			s.Require().NoError(got.Err)
			s.Equal(description, astQuery.String())
			s.Equal(tc.wantType, got.Value.Type())
			s.Equal(want.Value, got.Value)
			s.Equal(want.Warnings, got.Warnings)
		})
	}
}

func (s *instantASTSuite) TestValidation() {
	tests := []struct {
		name     string
		text     string
		wantErr  error
		contains string
	}{
		{name: "at on vector", text: `metric @ start()`, wantErr: promql.ErrValidationAtModifierDisabled},
		{name: "at on matrix selector", text: `metric[1m] @ 60`, wantErr: promql.ErrValidationAtModifierDisabled},
		{name: "at on subquery", text: `metric[1m:1m] @ end()`, wantErr: promql.ErrValidationAtModifierDisabled},
		{name: "negative offset", text: `metric offset -1m`, wantErr: promql.ErrValidationNegativeOffsetDisabled},
		{name: "nested op_top", text: `sum(op_top(1, metric))`, contains: "invalid op_top placement"},
		{name: "invalid op_top limit", text: `op_top(0, metric)`, contains: "limit value must be set"},
	}

	engine := promqltest.NewTestEngineWithOpts(s.T(), promql.EngineOpts{})
	for _, tc := range tests {
		s.Run(tc.name, func() {
			// Arrange
			at := time.Unix(120, 0)
			expr, err := parser.ParseExpr(tc.text)
			s.Require().NoError(err)
			_, wantErr := engine.NewInstantQuery(
				s.T().Context(),
				s.queryable,
				nil,
				tc.text,
				at,
			)

			// Act
			_, gotErr := engine.NewInstantQueryFromExpr(
				s.queryable,
				nil,
				expr,
				tc.text,
				at,
			)

			// Assert
			if tc.wantErr != nil {
				s.Require().ErrorIs(wantErr, tc.wantErr)
				s.Require().ErrorIs(gotErr, tc.wantErr)
				return
			}

			s.Require().ErrorContains(wantErr, tc.contains)
			s.EqualError(gotErr, wantErr.Error())
		})
	}
}

func TestInstantQueryFromExprTracking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Arrange
		tracker, err := promql.NewActiveQueryTracker(t.TempDir(), 1, log.NewNopLogger())
		require.NoError(t, err)
		engine := promqltest.NewTestEngineWithOpts(t, promql.EngineOpts{
			ActiveQueryTracker: tracker,
			Timeout:            time.Minute,
			MaxSamples:         10,
		})
		slot, err := tracker.Insert(t.Context(), "occupying the only slot")
		require.NoError(t, err)
		defer tracker.Delete(slot)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		at := time.Unix(120, 0)
		queryable := storage.QueryableFunc(func(_, _ int64) (storage.Querier, error) {
			return storage.NoopQuerier(), nil
		})
		expr, err := parser.ParseExpr("1")
		require.NoError(t, err)

		// Act
		prepared := make(chan struct{})
		var query promql.Query
		var prepareErr error
		go func() {
			defer close(prepared)
			query, prepareErr = engine.NewInstantQueryFromExpr(
				queryable,
				nil,
				expr,
				"rule query",
				at,
			)
		}()
		synctest.Wait()

		// Assert
		select {
		case <-prepared:
		default:
			t.Fatal("AST query preparation waited for a tracker slot")
		}
		require.NoError(t, prepareErr)
		defer query.Close()

		// Act
		textDone := make(chan struct{})
		var textErr error
		go func() {
			defer close(textDone)
			_, textErr = engine.NewInstantQuery(ctx, queryable, nil, "(", at)
		}()
		execDone := make(chan struct{})
		var result *promql.Result
		go func() {
			defer close(execDone)
			result = query.Exec(ctx)
		}()
		synctest.Wait()

		// Assert
		select {
		case <-textDone:
			t.Error("text query preparation did not wait for a tracker slot before parsing")
		default:
		}
		select {
		case <-execDone:
			t.Error("AST query execution did not wait for a tracker slot")
		default:
		}

		cancel()
		<-textDone
		<-execDone
		require.ErrorIs(t, textErr, context.Canceled)
		require.ErrorIs(t, result.Err, context.Canceled)
	})
}
