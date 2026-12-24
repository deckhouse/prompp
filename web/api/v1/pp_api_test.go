package v1

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/regexp"
	"github.com/prometheus/common/route"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/pp-pkg/querysplit"
)

func TestQuerySplitHeaderPreflight(t *testing.T) {
	// Arrange
	const origin = "https://grafana.example.com"
	r := route.New().WithInstrumentation(querysplit.Instrument)
	api := &API{
		ready:      func(f http.HandlerFunc) http.HandlerFunc { return f },
		CORSOrigin: regexp.MustCompile(`^https://grafana\.example\.com$`),
	}
	api.Register(r)
	s := httptest.NewServer(r)
	defer s.Close()

	req, err := http.NewRequest(http.MethodOptions, s.URL+"/query_range", nil)
	require.NoError(t, err)
	req.Header.Set("Origin", origin)
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	req.Header.Set("Access-Control-Request-Headers", strings.ToLower(querysplit.Header))

	// Act
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	// Assert
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.Equal(t, origin, resp.Header.Get("Access-Control-Allow-Origin"))
	var allowed []string
	for _, h := range strings.Split(resp.Header.Get("Access-Control-Allow-Headers"), ",") {
		allowed = append(allowed, http.CanonicalHeaderKey(strings.TrimSpace(h)))
	}
	require.Contains(t, allowed, http.CanonicalHeaderKey(querysplit.Header))
}
