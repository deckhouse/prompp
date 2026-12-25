package autosharding

import (
	"math"
	"testing"

	"github.com/stretchr/testify/suite"
)

// PolicySuite checks configuration at the kernel construction boundary.
type PolicySuite struct {
	suite.Suite
	policy Policy
}

func TestPolicySuite(t *testing.T) {
	suite.Run(t, new(PolicySuite))
}

func (s *PolicySuite) SetupTest() {
	s.policy = experimentalPolicy()
}

func (s *PolicySuite) TestConstructionAcceptsFullUint16Range() {
	// Arrange
	s.policy.MaxShards = math.MaxUint16

	// Act
	core, err := New(&s.policy, 0)

	// Assert
	s.Require().NoError(err)
	s.NotNil(core)
}

func (s *PolicySuite) TestInvalidParametersNeverCreateAKernel() {
	cases := []struct {
		name   string
		change func(*Policy)
	}{
		{"zero_min", func(p *Policy) { p.MinShards = 0 }},
		{"reversed_bounds", func(p *Policy) { p.MaxShards = 0 }},
		{"window_duration", func(p *Policy) { p.Window.MinDuration = 0 }},
		{"window_maximum", func(p *Policy) { p.Window.MaxDuration = 0 }},
		{"staleness", func(p *Policy) { p.Window.MaxStaleness = 0 }},
		{"calls", func(p *Policy) { p.Window.MinCalls = 0 }},
		{"samples", func(p *Policy) { p.Window.MinSamples = 0 }},
		{"queries", func(p *Policy) { p.MinQueryCalls = 0 }},
		{"query_skew", func(p *Policy) { p.MaxQuerySkew = 0 }},
		{"query_budget", func(p *Policy) { p.QueryP95 = 0 }},
		{"append_budget", func(p *Policy) { p.AppendP95 = 0 }},
		{"safety", func(p *Policy) { p.AppendSafetyP95 = p.AppendP95 - 1 }},
		{"downscale_latency", func(p *Policy) { p.DownAppendP95 = p.AppendP95 }},
		{"wait", func(p *Policy) { p.WaitP95 = 0 }},
		{"downscale_wait", func(p *Policy) { p.DownWaitP95 = p.WaitP95 }},
		{"backlog", func(p *Policy) { p.PendingSamples = 0 }},
		{"downscale_backlog", func(p *Policy) { p.DownPendingSamples = p.PendingSamples }},
		{"up_confirmations", func(p *Policy) { p.UpWindows = 0 }},
		{"down_confirmations", func(p *Policy) { p.DownWindows = p.UpWindows - 1 }},
		{"interval", func(p *Policy) { p.MinReshardInterval = 0 }},
		{"backoff", func(p *Policy) { p.Backoff = 0 }},
		{"memory", func(p *Policy) { p.MinAvailableBytes = 0 }},
		{"rss", func(p *Policy) { p.MaxRSSBytes = 0 }},
		{"fds", func(p *Policy) { p.MinFreeFDs = 0 }},
		{"retained", func(p *Policy) { p.MaxRetainedHeads = -1 }},
	}

	for _, tc := range cases {
		s.Run(tc.name, func() {
			// Arrange
			policy := s.policy
			tc.change(&policy)

			// Act
			core, err := New(&policy, 0)

			// Assert
			s.Require().ErrorIs(err, ErrPolicy)
			s.Nil(core)
		})
	}
}

func (s *PolicySuite) TestNegativeStartupClockIsRejected() {
	// Arrange
	policy := s.policy

	// Act
	core, err := New(&policy, -1)

	// Assert
	s.Require().ErrorIs(err, ErrPolicy)
	s.Nil(core)
}
