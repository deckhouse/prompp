// Copyright The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package v1

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/prometheus/common/route"
	"github.com/stretchr/testify/require"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/relabel"
	"github.com/prometheus/prometheus/pp-pkg/scrape"
	"github.com/prometheus/prometheus/util/features"
	"github.com/prometheus/prometheus/util/notifications"
)

func TestScrapePoolConfig(t *testing.T) {
	api := &API{targetRetriever: (&testTargetRetriever{}).toFactory()}

	t.Run("returns redacted effective config", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?scrapePool=testpool", http.NoBody)
		res := api.scrapePoolConfig(req)

		require.Nil(t, res.err)
		cfg, ok := res.data.(*prometheusConfig)
		require.True(t, ok)
		require.Contains(t, cfg.YAML, "job_name: testpool")
		require.Contains(t, cfg.YAML, "credentials: <secret>")
		require.NotContains(t, cfg.YAML, "credential helper secret")
	})

	t.Run("requires scrape pool", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		res := api.scrapePoolConfig(req)

		assertAPIError(t, res.err, errorBadData)
		require.EqualError(t, res.err.err, "no scrapePool parameter provided")
	})

	t.Run("reports unknown scrape pool", func(t *testing.T) {
		api := &API{
			targetRetriever: (&testTargetRetriever{
				scrapePoolConfigErr: errors.New("scrape pool not found"),
			}).toFactory(),
		}
		req := httptest.NewRequest(http.MethodGet, "/?scrapePool=missing", http.NoBody)
		res := api.scrapePoolConfig(req)

		assertAPIError(t, res.err, errorBadData)
		require.EqualError(t, res.err.err, "error retrieving scrape config: scrape pool not found")
	})
}

func relabelStepsRequest(scrapePool string, lbls labels.Labels) *http.Request {
	q := url.Values{}
	if scrapePool != "" {
		q.Set("scrapePool", scrapePool)
	}
	if !lbls.IsEmpty() {
		b, _ := json.Marshal(lbls)
		q.Set("labels", string(b))
	}
	return httptest.NewRequest(http.MethodGet, "/?"+q.Encode(), http.NoBody)
}

func TestTargetRelabelSteps(t *testing.T) {
	api := &API{targetRetriever: (&testTargetRetriever{}).toFactory()}
	discovered := labels.FromStrings("__address__", "localhost:9090", "job", "testpool")

	t.Run("returns the label set after each rule", func(t *testing.T) {
		res := api.targetRelabelSteps(relabelStepsRequest("testpool", discovered))

		require.Nil(t, res.err)
		resp, ok := res.data.(*RelabelStepsResponse)
		require.True(t, ok)
		require.Len(t, resp.Steps, 2)

		require.True(t, resp.Steps[0].Keep)
		require.Equal(t, labels.FromStrings("__address__", "example.com:443", "job", "testpool"), resp.Steps[0].Output)
		require.False(t, resp.Steps[1].Keep)
		require.Equal(t, labels.EmptyLabels(), resp.Steps[1].Output)
	})

	t.Run("serializes rules with the configuration field names", func(t *testing.T) {
		res := api.targetRelabelSteps(relabelStepsRequest("testpool", discovered))
		require.Nil(t, res.err)

		// The API encodes responses with this codec.
		b, err := JSONCodec{}.Encode(&Response{Status: statusSuccess, Data: res.data})
		require.NoError(t, err)
		require.JSONEq(t, `{"status":"success","data":{"steps":[
			{
				"rule":{"separator":"","regex":"","target_label":"__address__","replacement":"example.com:443","action":"replace"},
				"output":{"__address__":"example.com:443","job":"testpool"},
				"keep":true
			},
			{
				"rule":{"source_labels":["__address__"],"separator":"","regex":"example\\.com:.*","replacement":"","action":"drop"},
				"output":{},
				"keep":false
			}
		]}}`, string(b))
	})

	t.Run("requires scrape pool", func(t *testing.T) {
		res := api.targetRelabelSteps(relabelStepsRequest("", discovered))

		assertAPIError(t, res.err, errorBadData)
		require.EqualError(t, res.err.err, "no scrapePool parameter provided")
	})

	t.Run("requires labels", func(t *testing.T) {
		res := api.targetRelabelSteps(relabelStepsRequest("testpool", labels.EmptyLabels()))

		assertAPIError(t, res.err, errorBadData)
		require.EqualError(t, res.err.err, "no labels parameter provided")
	})

	t.Run("rejects malformed labels", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?scrapePool=testpool&labels=notjson", http.NoBody)
		res := api.targetRelabelSteps(req)

		assertAPIError(t, res.err, errorBadData)
		require.ErrorContains(t, res.err.err, "error parsing labels")
	})

	t.Run("reports unknown scrape pool", func(t *testing.T) {
		api := &API{
			targetRetriever: (&testTargetRetriever{
				scrapePoolConfigErr: errors.New("scrape pool not found"),
			}).toFactory(),
		}
		res := api.targetRelabelSteps(relabelStepsRequest("missing", discovered))

		assertAPIError(t, res.err, errorBadData)
		require.EqualError(t, res.err.err, "error retrieving scrape config: scrape pool not found")
	})
}

type scrapeConfigRetriever struct {
	DummyTargetRetriever
	cfg *config.ScrapeConfig
}

func (r scrapeConfigRetriever) ScrapePoolConfig(string) (*config.ScrapeConfig, error) {
	return r.cfg, nil
}

// TestTargetRelabelStepsMatchScrapeManager checks the endpoint against scrape.PopulateLabels,
// which is the function that relabels the targets of a scrape pool.
func TestTargetRelabelStepsMatchScrapeManager(t *testing.T) {
	target := labels.FromStrings(
		"__address__", "10.0.0.7:9100",
		"__meta_kubernetes_namespace", "Monitoring",
		"__meta_kubernetes_pod_name", "node-exporter-abcde",
		"__meta_kubernetes_pod_label_app", "node-exporter",
		"__meta_kubernetes_pod_label_tier", "infra",
		"__meta_kubernetes_pod_container_port_name", "metrics",
		"__meta_kubernetes_pod_annotation_prometheus_io_port", "9100",
	)

	testCases := []struct {
		name  string
		rules []*relabel.Config
	}{
		{
			name: "no rules",
		},
		{
			name: "keep and replace",
			rules: []*relabel.Config{
				{
					Action:       relabel.Keep,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_container_port_name"},
					Regex:        relabel.MustNewRegexp("metrics|http"),
				},
				{
					Action:       relabel.Replace,
					SourceLabels: model.LabelNames{"__meta_kubernetes_namespace", "__meta_kubernetes_pod_name"},
					Separator:    "/",
					Regex:        relabel.MustNewRegexp("(.+)/(.+)"),
					TargetLabel:  "pod",
					Replacement:  "$2.$1",
				},
				{
					Action:       relabel.Replace,
					SourceLabels: model.LabelNames{"__address__", "__meta_kubernetes_pod_annotation_prometheus_io_port"},
					Separator:    ";",
					Regex:        relabel.MustNewRegexp(`([^:]+)(?::\d+)?;(\d+)`),
					TargetLabel:  "__address__",
					Replacement:  "$1:$2",
				},
			},
		},
		{
			name: "keep that does not match",
			rules: []*relabel.Config{
				{
					Action:       relabel.Keep,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_container_port_name"},
					Regex:        relabel.MustNewRegexp("https"),
				},
				{
					Action:      relabel.Replace,
					Regex:       relabel.MustNewRegexp("(.*)"),
					TargetLabel: "unreachable",
					Replacement: "value",
				},
			},
		},
		{
			name: "drop in the middle",
			rules: []*relabel.Config{
				{
					Action:       relabel.Replace,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_label_tier"},
					Regex:        relabel.MustNewRegexp("(.*)"),
					TargetLabel:  "tier",
					Replacement:  "$1",
				},
				{
					Action:       relabel.Drop,
					SourceLabels: model.LabelNames{"tier"},
					Regex:        relabel.MustNewRegexp("infra"),
				},
				{
					Action: relabel.LabelMap,
					Regex:  relabel.MustNewRegexp("__meta_kubernetes_pod_label_(.+)"),
				},
			},
		},
		{
			name: "labelmap, labeldrop and labelkeep",
			rules: []*relabel.Config{
				{
					Action:      relabel.LabelMap,
					Regex:       relabel.MustNewRegexp("__meta_kubernetes_pod_label_(.+)"),
					Replacement: "label_$1",
				},
				{
					Action: relabel.LabelDrop,
					Regex:  relabel.MustNewRegexp("label_tier"),
				},
				{
					Action: relabel.LabelKeep,
					Regex:  relabel.MustNewRegexp("__.*|job|label_.*"),
				},
			},
		},
		{
			name: "hashmod, lowercase and uppercase",
			rules: []*relabel.Config{
				{
					Action:       relabel.HashMod,
					SourceLabels: model.LabelNames{"__address__"},
					Separator:    ";",
					Modulus:      8,
					TargetLabel:  "__tmp_hash",
				},
				{
					Action:       relabel.Lowercase,
					SourceLabels: model.LabelNames{"__meta_kubernetes_namespace"},
					TargetLabel:  "namespace",
				},
				{
					Action:       relabel.Uppercase,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_label_app"},
					TargetLabel:  "app",
				},
			},
		},
		{
			name: "keepequal that matches",
			rules: []*relabel.Config{
				{
					Action:       relabel.Replace,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_annotation_prometheus_io_port"},
					Regex:        relabel.MustNewRegexp("(.*)"),
					TargetLabel:  "__tmp_port",
					Replacement:  "$1",
				},
				{
					Action:       relabel.KeepEqual,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_annotation_prometheus_io_port"},
					TargetLabel:  "__tmp_port",
				},
			},
		},
		{
			name: "dropequal that matches",
			rules: []*relabel.Config{
				{
					Action:       relabel.Replace,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_annotation_prometheus_io_port"},
					Regex:        relabel.MustNewRegexp("(.*)"),
					TargetLabel:  "__tmp_port",
					Replacement:  "$1",
				},
				{
					Action:       relabel.DropEqual,
					SourceLabels: model.LabelNames{"__meta_kubernetes_pod_annotation_prometheus_io_port"},
					TargetLabel:  "__tmp_port",
				},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.ScrapeConfig{
				JobName:        "kubernetes-pods",
				ScrapeInterval: model.Duration(30 * time.Second),
				ScrapeTimeout:  model.Duration(10 * time.Second),
				MetricsPath:    "/metrics",
				Scheme:         "http",
				Params:         url.Values{"module": []string{"default"}},
				RelabelConfigs: tc.rules,
			}
			api := &API{
				targetRetriever: func(context.Context) TargetRetriever { return scrapeConfigRetriever{cfg: cfg} },
			}

			// The scrape manager: res is empty for a dropped target, discovered is what
			// /api/v1/targets returns as discoveredLabels.
			res, discovered, err := scrape.PopulateLabels(labels.NewBuilder(target), cfg, false)
			require.NoError(t, err)
			require.False(t, discovered.IsEmpty())

			// The endpoint.
			apiRes := api.targetRelabelSteps(relabelStepsRequest(cfg.JobName, discovered))
			require.Nil(t, apiRes.err)
			steps := apiRes.data.(*RelabelStepsResponse).Steps
			require.Len(t, steps, len(tc.rules))

			keep, output := true, discovered
			if len(steps) > 0 {
				keep, output = steps[len(steps)-1].Keep, steps[len(steps)-1].Output
			}
			require.Equal(t, !res.IsEmpty(), keep)
			if !keep {
				require.True(t, output.IsEmpty())
				return
			}

			// After relabeling the scrape manager removes the meta labels and sets
			// the default instance label. The endpoint does not show these steps.
			lb := labels.NewBuilder(output)
			output.Range(func(l labels.Label) {
				if strings.HasPrefix(l.Name, model.MetaLabelPrefix) {
					lb.Del(l.Name)
				}
			})
			if lb.Get(model.InstanceLabel) == "" {
				lb.Set(model.InstanceLabel, lb.Get(model.AddressLabel))
			}
			require.Equal(t, res, lb.Labels())
		})
	}
}

func TestFeatures(t *testing.T) {
	t.Run("reports registered features", func(t *testing.T) {
		registry := features.NewRegistry()
		registry.Enable(features.API, "admin")
		registry.Disable(features.API, "lifecycle")
		registry.Enable(features.PromQLOperators, ">=")
		api := &API{featureRegistry: registry}

		res := api.features(httptest.NewRequest(http.MethodGet, "/", http.NoBody))

		require.Nil(t, res.err)
		data, ok := res.data.(featuresData)
		require.True(t, ok)
		b, err := data.MarshalJSON()
		require.NoError(t, err)
		require.JSONEq(t, `{"api":{"admin":true,"lifecycle":false},"promql_operators":{">=":true}}`, string(b))
		// PromQL operators are not HTML-escaped.
		require.Contains(t, string(b), `">="`)
	})

	t.Run("fails without a registry", func(t *testing.T) {
		api := &API{}

		res := api.features(httptest.NewRequest(http.MethodGet, "/", http.NoBody))

		assertAPIError(t, res.err, errorInternal)
	})
}

func TestParseQuery(t *testing.T) {
	api := &API{}

	t.Run("returns the AST", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?query="+url.QueryEscape(`sum by (job) (up)`), http.NoBody)
		res := api.parseQuery(req)

		require.Nil(t, res.err)
		b, err := json.Marshal(res.data)
		require.NoError(t, err)
		require.JSONEq(t, `{
			"type":"aggregation",
			"op":"sum",
			"grouping":["job"],
			"without":false,
			"param":null,
			"expr":{
				"type":"vectorSelector",
				"name":"up",
				"matchers":[{"name":"__name__","type":"=","value":"up"}],
				"offset":0,
				"offsetExpr":null,
				"timestamp":null,
				"startOrEnd":null,
				"anchored":false,
				"smoothed":false
			}
		}`, string(b))
	})

	t.Run("rejects an invalid query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?query="+url.QueryEscape(`sum(`), http.NoBody)
		res := api.parseQuery(req)

		assertAPIError(t, res.err, errorBadData)
	})
}

func newNotificationsTestServer(t *testing.T, notifs *notifications.Notifications) *httptest.Server {
	t.Helper()

	api := &API{
		ready:               func(f http.HandlerFunc) http.HandlerFunc { return f },
		notificationsGetter: notifs.Get,
		notificationsSub:    notifs.Sub,
	}
	api.InstallCodec(JSONCodec{})
	r := route.New()
	api.Register(r)
	s := httptest.NewServer(r)
	t.Cleanup(s.Close)
	return s
}

func TestNotifications(t *testing.T) {
	notifs := notifications.NewNotifications(1, nil)
	notifs.AddNotification(notifications.StartingUp)
	s := newNotificationsTestServer(t, notifs)

	resp, err := http.Get(s.URL + "/notifications")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var body struct {
		Status string                       `json:"status"`
		Data   []notifications.Notification `json:"data"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Equal(t, "success", body.Status)
	require.Len(t, body.Data, 1)
	require.Equal(t, notifications.StartingUp, body.Data[0].Text)
	require.True(t, body.Data[0].Active)
}

func TestNotificationsSSE(t *testing.T) {
	notifs := notifications.NewNotifications(1, nil)
	s := newNotificationsTestServer(t, notifs)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+"/notifications/live", http.NoBody)
	require.NoError(t, err)

	// The handler flushes the headers when the subscription is active.
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	t.Run("denies a subscriber over the limit", func(t *testing.T) {
		second, err := http.Get(s.URL + "/notifications/live")
		require.NoError(t, err)
		defer second.Body.Close()
		_, _ = io.Copy(io.Discard, second.Body)

		require.Equal(t, http.StatusNoContent, second.StatusCode)
	})

	t.Run("streams a new notification", func(t *testing.T) {
		notifs.AddNotification(notifications.ConfigurationUnsuccessful)

		reader := bufio.NewReader(resp.Body)
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(line, "data: "), "unexpected SSE line %q", line)

		var notification notifications.Notification
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &notification))
		require.Equal(t, notifications.ConfigurationUnsuccessful, notification.Text)
		require.True(t, notification.Active)

		// An SSE event ends with an empty line.
		line, err = reader.ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, "\n", line)
	})
}
