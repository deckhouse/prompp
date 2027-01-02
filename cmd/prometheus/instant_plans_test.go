package main

import (
	"testing"

	"github.com/alecthomas/kingpin/v2"
	"github.com/go-kit/log"
	"github.com/stretchr/testify/require"
)

func TestInstantPlanFlags(t *testing.T) {
	// Server-only flags record explicit use for agent-mode validation.
	previous := serverOnlyFlags
	t.Cleanup(func() { serverOnlyFlags = previous })

	for _, tc := range []struct {
		name           string
		args           []string
		plans, vectors bool
	}{
		{"default", nil, true, true},
		{"explicit", []string{"--query.instant-plans"}, true, true},
		{"legacy", []string{"--enable-feature=promql-instant-plans"}, true, true},
		{"rollback", []string{"--no-query.instant-plans"}, false, false},
		{"rollback with legacy flag", []string{"--no-query.instant-plans", "--enable-feature=promql-instant-plans"}, false, false},
		{"vectors only", []string{"--no-query.instant-plans", "--enable-feature=promql-instant-vectors"}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverOnlyFlags = nil
			app := kingpin.New("test", "")
			var cfg flagConfig
			cfg.registerInstantPlanFlag(app)
			app.Flag("enable-feature", "").StringsVar(&cfg.featureList)
			_, err := app.Parse(tc.args)
			require.NoError(t, err)
			require.NoError(t, cfg.setFeatureListOptions(log.NewNopLogger()))
			require.Equal(t, tc.plans, cfg.promqlInstantPlans)
			require.Equal(t, tc.vectors, cfg.promqlInstantVectors)
			if tc.args == nil {
				require.Empty(t, serverOnlyFlags)
			}
		})
	}
}
