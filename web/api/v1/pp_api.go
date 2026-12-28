package v1

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/prometheus/common/route"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/pp-pkg/handler/middleware"
	"github.com/prometheus/prometheus/pp-pkg/querysplit"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/promql/parser"
	"github.com/prometheus/prometheus/tsdb/chunkenc"
)

// EnableRangeQuerySplit wraps the query engine of the API with the split of range queries by
// block bounds. It does nothing if bounds is nil. The split works only for the requests with
// [querysplit.Header].
// When downsampling is enabled, queries that reach older data are not split, since storage
// selects a resolution for the original query range and the query may need a wider lookback.
func (api *API) EnableRangeQuerySplit(bounds querysplit.BoundsFunc, opts querysplit.Options) {
	if bounds == nil {
		return
	}

	if api.downsamplingLookbackDelta > 0 {
		allowSplitRange := opts.AllowSplitRange
		opts.AllowSplitRange = func(mint, maxt int64) bool {
			return mint >= api.minTimeBlocks() && (allowSplitRange == nil || allowSplitRange(mint, maxt))
		}
	}

	api.QueryEngine = querysplit.New(api.QueryEngine, bounds, opts)
}

// ApplyConfig updates the configs for opHandler and otlpWriteHandler.
func (api *API) ApplyConfig(conf *config.Config) error {
	if api.opHandler != nil {
		if err := api.opHandler.ApplyConfig(conf); err != nil {
			return fmt.Errorf("failed apply opHandler config: %w", err)
		}
	}

	return nil
}

// applyDownsamplingLookback extends the effective lookback of a prepared [parser.EvalStmt]
// when its selector ranges reach old data. It must run before [promql.Query.Exec].
func (api *API) applyDownsamplingLookback(query promql.Query) {
	if api.downsamplingLookbackDelta <= 0 {
		return
	}

	stmt, ok := query.Statement().(*parser.EvalStmt)
	if !ok {
		return
	}

	mint, _ := promql.FindMinMaxTime(stmt)
	if mint < api.minTimeBlocks() {
		stmt.LookbackDelta = max(stmt.LookbackDelta, api.downsamplingLookbackDelta)
	}
}

// Register the API's endpoints in the given router from op.
func (api *API) opRegister(r *route.Router, wrapAgent func(f apiFunc) http.HandlerFunc) {
	r.Get("/query_head", wrapAgent(api.queryHead))
	r.Post("/query_head", wrapAgent(api.queryHead))

	// RemoteWriteHandler
	r.Post("/remote_write", api.ready(api.opRemoteWrite(middleware.ResolveMetadataRemoteWriteFromHeader)))
	r.Post("/remote_write/:relabeler_id", api.ready(api.opRemoteWrite(middleware.ResolveMetadataRemoteWrite)))
	// WebsocketHandler
	r.Get("/websocket", api.ready(api.remoteWriteWebsocket(middleware.ResolveMetadataFromHeader)))
	r.Get("/websocket/:relabeler_id", api.ready(api.remoteWriteWebsocket(middleware.ResolveMetadata)))
	// RefillHandler
	r.Post("/refill", api.ready(api.remoteWriteRefill(middleware.ResolveMetadataFromHeader)))
	r.Post("/refill/:relabeler_id", api.ready(api.remoteWriteRefill(middleware.ResolveMetadata)))
}

func (api *API) queryHead(r *http.Request) apiFuncResult {
	start, err := parseTime(r.FormValue("start"))
	if err != nil {
		return invalidParamError(err, "start")
	}
	end, err := parseTime(r.FormValue("end"))
	if err != nil {
		return invalidParamError(err, "end")
	}
	if end.Before(start) {
		return invalidParamError(errors.New("end timestamp must not be before start time"), "end")
	}

	ctx := r.Context()
	if to := r.FormValue("timeout"); to != "" {
		var cancel context.CancelFunc
		timeout, errParse := parseDuration(to)
		if errParse != nil {
			return invalidParamError(errParse, "timeout")
		}

		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	expr, err := parser.ParseExpr(r.FormValue("query"))
	if err != nil {
		return apiFuncResult{nil, &apiError{errorBadData, err}, nil, nil}
	}

	selectors := parser.ExtractSelectors(expr)
	if len(selectors) < 1 {
		return apiFuncResult{nil, nil, nil, nil}
	}
	var matchers []*labels.Matcher
	for _, selector := range selectors {
		matchers = append(matchers, selector...)
	}

	q, err := api.adapter.HeadQuerier(start.UnixMilli(), end.UnixMilli())
	if err != nil {
		return apiFuncResult{nil, &apiError{errorBadData, err}, nil, nil}
	}
	defer func() { _ = q.Close() }()

	seriesSet := q.Select(ctx, false, nil, matchers...)

	var samples []promql.Sample
	for seriesSet.Next() {
		series := seriesSet.At()
		chunkIterator := series.Iterator(nil)
		for chunkIterator.Next() != chunkenc.ValNone {
			t, v := chunkIterator.At()
			labelSet := series.Labels()
			samples = append(samples, promql.Sample{
				T:      t,
				F:      v,
				Metric: labelSet,
			})
		}
	}

	res := promql.Result{
		Value: promql.Vector(samples),
	}

	return apiFuncResult{res, nil, nil, nil}
}

func (api *API) serveHeadStatus(r *http.Request) apiFuncResult {
	limit := 10
	if s := r.FormValue("limit"); s != "" {
		var err error
		if limit, err = strconv.Atoi(s); err != nil || limit < 1 {
			return apiFuncResult{nil, &apiError{errorBadData, errors.New("limit must be a positive number")}, nil, nil}
		}
	}

	hstatus, err := api.adapter.HeadStatus(r.Context(), limit)
	if err != nil {
		return apiFuncResult{nil, &apiError{errorExec, errors.New("limit must be a positive number")}, nil, nil}
	}

	return apiFuncResult{hstatus, nil, nil, nil}
}

func (api *API) opRemoteWrite(middlewares ...middleware.Middleware) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if api.opHandler != nil {
			api.opHandler.RemoteWrite(middlewares...).ServeHTTP(rw, r)
		} else {
			http.Error(rw, "remote write receiver needs to be enabled with --web.enable-remote-write-receiver", http.StatusNotFound)
		}
	}
}

func (api *API) remoteWriteWebsocket(...middleware.Middleware) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		// temporarily disabled pending further development

		// if api.opHandler != nil {
		// 	api.opHandler.Websocket(middlewares...).ServeHTTP(rw, r)
		// } else {
		// 	http.Error(rw, "remote write receiver needs to be enabled with --web.enable-remote-write-receiver", http.StatusNotFound)
		// }

		http.Error(rw, "remote write websocket is not supported", http.StatusMethodNotAllowed)
	}
}

func (api *API) remoteWriteRefill(...middleware.Middleware) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		// temporarily disabled pending further development

		// if api.opHandler != nil {
		// 	api.opHandler.Refill(middlewares...).ServeHTTP(rw, r)
		// } else {
		// 	http.Error(rw, "remote write receiver needs to be enabled with --web.enable-remote-write-receiver", http.StatusNotFound)
		// }

		http.Error(rw, "remote write refill is not supported", http.StatusMethodNotAllowed)
	}
}
