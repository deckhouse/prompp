package storage_test

import (
	"github.com/prometheus/prometheus/pp/go/storage/head/shard"
)

func (s *UploadOrBuildHeadSuite) TestHeadExpectedSeriesBuild() {
	// Exercise the actual disk builder. A whole-head hint must not be
	// interpreted as the full reservation on each shard.
	s.T().Setenv("PROMPP_HEAD_EXPECTED_SERIES", "8191")
	h, err := s.builder.Build(0, 2)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(h.Close()) }()
	wantTarget, wantInput := shard.NewLSSWithExpectedSeries(4096).AllocatedMemory()
	s.Require().Len(h.Shards(), 2)
	for _, part := range h.Shards() {
		target, input := part.LSS().AllocatedMemory()
		s.Require().Equal(wantTarget, target)
		s.Require().Equal(wantInput, input)
	}
	// The transaction head remains tiny even with a live-head hint.
	tx := s.builder.BuildTransactionHead()
	plainTarget, plainInput := shard.NewLSS().AllocatedMemory()
	for _, part := range tx.Shards() {
		target, input := part.LSS().AllocatedMemory()
		s.Require().Equal(plainTarget, target)
		s.Require().Equal(plainInput, input)
	}
}
