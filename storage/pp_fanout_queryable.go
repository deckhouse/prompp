package storage

import (
	tsdb_errors "github.com/prometheus/prometheus/tsdb/errors"
)

//
// fanoutQueryable
//

// fanoutQueryable handles queries against a storage.
type fanoutQueryable struct {
	primaries   []Queryable
	secondaries []Queryable
}

// NewFanoutQueryable merges rule batches with the other query sources, preserving fanout error policy.
func NewFanoutQueryable(primary Queryable, secondaries ...Queryable) Queryable {
	primaries := make([]Queryable, 0, 2)
	primaries = append(primaries, primary)

	sq := make([]Queryable, 0, len(secondaries))
	for _, q := range secondaries {
		switch f := q.(type) {
		case *fanout:
			primaries = append(primaries, f.primary)
			for _, s := range f.secondaries {
				sq = append(sq, s)
			}

		case *fanoutWithQuerierWrapper:
			// Its inner fanout already handles secondary failures. Keep it together
			// for the wrapper and propagate its primary's errors to the rule.
			primaries = append(primaries, f)
		default:
			sq = append(sq, q)
		}
	}

	return &fanoutQueryable{
		primaries:   primaries,
		secondaries: sq,
	}
}

// Querier calls f() with the given parameters. Returns a merged [Querier].
func (fq *fanoutQueryable) Querier(mint, maxt int64) (Querier, error) {
	primaries := make([]Querier, 0, len(fq.primaries))
	for _, qe := range fq.primaries {
		querier, err := qe.Querier(mint, maxt)
		if err != nil {
			// Close already open Queriers, append potential errors to returned error.
			errs := tsdb_errors.NewMulti(err)
			for _, q := range primaries {
				errs.Add(q.Close())
			}
			return nil, errs.Err()
		}
		if _, ok := querier.(noopQuerier); ok {
			continue
		}

		primaries = append(primaries, querier)
	}

	secondaries := make([]Querier, 0, len(fq.secondaries))
	for _, qe := range fq.secondaries {
		querier, err := qe.Querier(mint, maxt)
		if err != nil {
			// Close already open Queriers, append potential errors to returned error.
			errs := tsdb_errors.NewMulti(err)
			for _, q := range primaries {
				errs.Add(q.Close())
			}
			for _, q := range secondaries {
				errs.Add(q.Close())
			}
			return nil, errs.Err()
		}
		if _, ok := querier.(noopQuerier); ok {
			continue
		}

		secondaries = append(secondaries, querier)
	}

	return NewMergeQuerierConcurrent(primaries, secondaries, ChainedSeriesMerge), nil
}
