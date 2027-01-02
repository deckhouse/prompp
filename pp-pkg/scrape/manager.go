package scrape

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/client_golang/prometheus"
	common_config "github.com/prometheus/common/config"
	"github.com/prometheus/common/model"

	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/discovery/targetgroup"
	"github.com/prometheus/prometheus/model/labels"
	pp_pkg_model "github.com/prometheus/prometheus/pp-pkg/model"
	"github.com/prometheus/prometheus/pp/go/cppbridge"
	"github.com/prometheus/prometheus/util/osutil"
)

// Adapter for implementing the [Queryable] interface and append data.
type Adapter interface {
	// AppendTimeSeries append TimeSeries data to [Head].
	AppendTimeSeries(
		ctx context.Context,
		data pp_pkg_model.TimeSeriesBatch,
		state *cppbridge.StateV2,
		commitToWal bool,
	) (cppbridge.RelabelerStats, error)

	// AppendHashdex borrows the hashdex and its scrape buffer for this
	// call. All readers must finish before returning, including on errors.
	AppendHashdex(
		ctx context.Context,
		hashdex cppbridge.ShardedData,
		state *cppbridge.StateV2,
		commitToWal bool,
	) (cppbridge.RelabelerStats, error)
}

// Options are the configuration parameters to the scrape manager.
type Options struct {
	ExtraMetrics  bool
	NoDefaultPort bool
	// Option used by downstream scraper users like OpenTelemetry Collector
	// to help lookup metric metadata. Should be false for Prometheus.
	PassMetadataInContext bool
	// Option to enable appending of scraped Metadata to the TSDB/other appenders. Individual appenders
	// can decide what to do with metadata, but for practical purposes this flag exists so that metadata
	// can be written to the WAL and thus read for remote write.
	// TODO: implement some form of metadata storage
	AppendMetadata bool
	// Option to increase the interval used by scrape manager to throttle target groups updates.
	DiscoveryReloadInterval model.Duration
	// Option to enable the ingestion of the created timestamp as a synthetic zero sample.
	// See: https://github.com/prometheus/proposals/blob/main/proposals/2023-06-13_created-timestamp.md
	EnableCreatedTimestampZeroIngestion bool
	// Option to enable the ingestion of native histograms.
	EnableNativeHistogramsIngestion bool

	// Optional HTTP client options to use when scraping.
	HTTPClientOptions []common_config.HTTPClientOption

	// private option for testability.
	skipOffsetting bool
}

const DefaultNameEscapingScheme = model.ValueEncodingEscaping

// Manager maintains a set of scrape pools and manages start/stop cycles
// when receiving new target groups from the discovery manager.
type Manager struct {
	opts      *Options
	logger    log.Logger
	adapter   Adapter
	graceShut chan struct{}
	admission *scrapeAdmission

	offsetSeed uint64 // Global offsetSeed seed is used to spread scrape workload across HA setup.
	// mtxScrape guards the fields below. It is an RWMutex so that the read-only readers — the
	// /metrics collectors among them — do not serialize with each other.
	mtxScrape      sync.RWMutex
	scrapeConfigs  map[string]*config.ScrapeConfig
	scrapePools    map[string]*scrapePool
	targetSets     map[string][]*targetgroup.Group
	buffers        *scrapeBuffers
	bufferBuilders *buildersPool
	bufferBatches  *batchesPool

	newScrapeFailureLogger func(string) (log.Logger, error)
	scrapeFailureLoggers   map[string]log.Logger

	triggerReload chan struct{}

	reportStatelessRelabeler *cppbridge.StatelessRelabeler

	metrics *scrapeMetrics
}

// NewManager is the Manager constructor.
func NewManager(
	o *Options,
	logger log.Logger,
	newScrapeFailureLogger func(string) (log.Logger, error),
	adapter Adapter,
	registerer prometheus.Registerer,
) (*Manager, error) {
	if o == nil {
		o = &Options{}
	}
	if logger == nil {
		logger = log.NewNopLogger()
	}

	// Read once, before registering collectors. A reload must share the
	// same capacity with any old loops still completing their last scrape.
	admission, err := newScrapeAdmission(os.Getenv(scrapeMaxInflightEnv))
	if err != nil {
		return nil, err
	}
	sm, err := newScrapeMetrics(registerer)
	if err != nil {
		return nil, fmt.Errorf("failed to create scrape manager due to error: %w", err)
	}

	reportStatelessRelabeler, err := cppbridge.NewStatelessRelabeler([]*cppbridge.RelabelConfig{})
	if err != nil {
		sm.Unregister()
		return nil, fmt.Errorf("failed creating report stateless relabeler: %w", err)
	}
	if admission != nil {
		if err := registerer.Register(admission); err != nil {
			sm.Unregister()
			return nil, fmt.Errorf("failed registering scrape admission metrics: %w", err)
		}
	}

	m := &Manager{
		adapter:                  adapter,
		admission:                admission,
		opts:                     o,
		logger:                   logger,
		newScrapeFailureLogger:   newScrapeFailureLogger,
		scrapeConfigs:            make(map[string]*config.ScrapeConfig),
		scrapePools:              make(map[string]*scrapePool),
		graceShut:                make(chan struct{}),
		triggerReload:            make(chan struct{}, 1),
		metrics:                  sm,
		buffers:                  newScrapeBuffers(100e6),
		bufferBuilders:           newBuildersPool(),
		bufferBatches:            newbatchesPool(),
		reportStatelessRelabeler: reportStatelessRelabeler,
	}

	m.metrics.setTargetMetadataCacheGatherer(m)
	m.metrics.setRelabelingCachesGatherer(m)

	return m, nil
}

// Run receives and saves target set updates and triggers the scraping loops reloading.
// Reloading happens in the background so that it doesn't block receiving targets updates.
func (m *Manager) Run(tsets <-chan map[string][]*targetgroup.Group) error {
	go m.reloader()
	for {
		select {
		case ts := <-tsets:
			m.updateTsets(ts)

			select {
			case m.triggerReload <- struct{}{}:
			default:
			}

		case <-m.graceShut:
			return nil
		}
	}
}

// UnregisterMetrics unregisters manager metrics.
func (m *Manager) UnregisterMetrics() {
	if m.admission != nil {
		m.metrics.reg.Unregister(m.admission)
	}
	m.metrics.Unregister()
}

func (m *Manager) reloader() {
	reloadIntervalDuration := m.opts.DiscoveryReloadInterval
	if reloadIntervalDuration == model.Duration(0) {
		reloadIntervalDuration = model.Duration(5 * time.Second)
	}

	ticker := time.NewTicker(time.Duration(reloadIntervalDuration))

	defer ticker.Stop()

	for {
		select {
		case <-m.graceShut:
			return
		case <-ticker.C:
			select {
			case <-m.triggerReload:
				m.reload()
			case <-m.graceShut:
				return
			}
		}
	}
}

func (m *Manager) reload() {
	m.mtxScrape.Lock()
	var wg sync.WaitGroup
	for setName, groups := range m.targetSets {
		if _, ok := m.scrapePools[setName]; !ok {
			scrapeConfig, ok := m.scrapeConfigs[setName]
			if !ok {
				level.Error(m.logger).Log("msg", "error reloading target set", "err", "invalid config id:"+setName)
				continue
			}
			m.metrics.targetScrapePools.Inc()
			sp, err := newScrapePool(
				scrapeConfig,
				m.adapter,
				m.reportStatelessRelabeler,
				m.offsetSeed,
				log.With(m.logger, "scrape_pool", setName),
				m.buffers,
				m.bufferBuilders,
				m.bufferBatches,
				m.opts,
				m.metrics,
				m.admission,
			)
			if err != nil {
				m.metrics.targetScrapePoolsFailed.Inc()
				level.Error(m.logger).Log("msg", "error creating new scrape pool", "err", err, "scrape_pool", setName)
				continue
			}
			m.scrapePools[setName] = sp

			if l, ok := m.scrapeFailureLoggers[scrapeConfig.ScrapeFailureLogFile]; ok {
				sp.SetScrapeFailureLogger(l)
			} else {
				level.Error(sp.logger).Log(
					"msg", "No logger found. This is a bug in Prometheus that should be reported upstream.",
					"scrape_pool", setName,
				)
			}
		}

		wg.Add(1)
		// Run the sync in parallel as these take a while and at high load can't catch up.
		go func(sp *scrapePool, groups []*targetgroup.Group) {
			sp.Sync(groups)
			wg.Done()
		}(m.scrapePools[setName], groups)
	}
	m.mtxScrape.Unlock()
	wg.Wait()
}

// setOffsetSeed calculates a global offsetSeed per server relying on extra label set.
func (m *Manager) setOffsetSeed(labels labels.Labels) error {
	h := fnv.New64a()
	hostname, err := osutil.GetFQDN()
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(h, "%s%s", hostname, labels.String()); err != nil {
		return err
	}
	m.offsetSeed = h.Sum64()
	return nil
}

// Stop cancels all running scrape pools and blocks until all have exited.
func (m *Manager) Stop() {
	m.mtxScrape.Lock()
	defer m.mtxScrape.Unlock()

	for _, sp := range m.scrapePools {
		sp.stop()
	}
	close(m.graceShut)
}

func (m *Manager) updateTsets(tsets map[string][]*targetgroup.Group) {
	m.mtxScrape.Lock()
	m.targetSets = tsets
	m.mtxScrape.Unlock()
}

// ApplyConfig resets the manager's target providers and job configurations as defined by the new cfg.
func (m *Manager) ApplyConfig(cfg *config.Config) error {
	m.mtxScrape.Lock()
	defer m.mtxScrape.Unlock()

	scfgs, err := cfg.GetScrapeConfigs()
	if err != nil {
		return err
	}

	c := make(map[string]*config.ScrapeConfig)
	for _, scfg := range scfgs {
		c[scfg.JobName] = scfg
	}
	scrapeFailureLoggers := map[string]log.Logger{
		"": nil, // Emptying the file name sets the scrape logger to nil.
	}
	for _, scfg := range scfgs {
		c[scfg.JobName] = scfg
		if _, ok := scrapeFailureLoggers[scfg.ScrapeFailureLogFile]; !ok {
			// We promise to reopen the file on each reload.
			var (
				l   log.Logger
				err error
			)
			if m.newScrapeFailureLogger != nil {
				if l, err = m.newScrapeFailureLogger(scfg.ScrapeFailureLogFile); err != nil {
					return err
				}
			}
			scrapeFailureLoggers[scfg.ScrapeFailureLogFile] = l
		}
	}
	m.scrapeConfigs = c

	oldScrapeFailureLoggers := m.scrapeFailureLoggers
	for _, s := range oldScrapeFailureLoggers {
		if closer, ok := s.(io.Closer); ok {
			defer closer.Close()
		}
	}

	m.scrapeFailureLoggers = scrapeFailureLoggers

	if err := m.setOffsetSeed(cfg.GlobalConfig.ExternalLabels); err != nil {
		return err
	}

	// Cleanup and reload pool if the configuration has changed.
	var failed bool
	for name, sp := range m.scrapePools {
		switch cfg, ok := m.scrapeConfigs[name]; {
		case !ok:
			sp.stop()
			delete(m.scrapePools, name)
		case !reflect.DeepEqual(sp.config, cfg):
			err := sp.reload(cfg)
			if err != nil {
				level.Error(m.logger).Log("msg", "error reloading scrape pool", "err", err, "scrape_pool", name)
				failed = true
			}
			fallthrough
		case ok:
			if l, ok := m.scrapeFailureLoggers[cfg.ScrapeFailureLogFile]; ok {
				sp.SetScrapeFailureLogger(l)
			} else {
				level.Error(sp.logger).Log(
					"msg", "No logger found. This is a bug in Prometheus that should be reported upstream.",
					"scrape_pool", name,
				)
			}
		}
	}

	if failed {
		return errors.New("failed to apply the new configuration")
	}
	return nil
}

// RangeRelabelingCachesAllocatedMemory calls fn for every scrape job with the size of memory
// allocated by the relabeling mapping caches of its scrape and report states.
//
// mtxScrape is only held for the snapshot of the pools, not for the measurement itself: the
// per-pool walk is proportional to the number of targets and must not block a reload of the
// configuration or a target group update for its whole duration.
func (m *Manager) RangeRelabelingCachesAllocatedMemory(
	fn func(scrapeJob string, scrapeState, reportState uint64),
) {
	m.mtxScrape.RLock()
	pools := make(map[string]*scrapePool, len(m.scrapePools))
	for tset, sp := range m.scrapePools {
		pools[tset] = sp
	}
	m.mtxScrape.RUnlock()

	for tset, sp := range pools {
		scrapeState, reportState := sp.relabelingCachesAllocatedMemory()
		fn(tset, scrapeState, reportState)
	}
}

// TargetsAll returns active and dropped targets grouped by job_name.
func (m *Manager) TargetsAll() map[string][]*Target {
	m.mtxScrape.RLock()
	defer m.mtxScrape.RUnlock()

	targets := make(map[string][]*Target, len(m.scrapePools))
	for tset, sp := range m.scrapePools {
		targets[tset] = append(sp.ActiveTargets(), sp.DroppedTargets()...)
	}
	return targets
}

// ScrapePools returns the list of all scrape pool names.
func (m *Manager) ScrapePools() []string {
	m.mtxScrape.RLock()
	defer m.mtxScrape.RUnlock()

	names := make([]string, 0, len(m.scrapePools))
	for name := range m.scrapePools {
		names = append(names, name)
	}
	return names
}

// TargetsActive returns the active targets currently being scraped.
func (m *Manager) TargetsActive() map[string][]*Target {
	m.mtxScrape.RLock()
	defer m.mtxScrape.RUnlock()

	targets := make(map[string][]*Target, len(m.scrapePools))
	for tset, sp := range m.scrapePools {
		targets[tset] = sp.ActiveTargets()
	}
	return targets
}

// TargetsDropped returns the dropped targets during relabelling, subject to KeepDroppedTargets limit.
func (m *Manager) TargetsDropped() map[string][]*Target {
	m.mtxScrape.RLock()
	defer m.mtxScrape.RUnlock()

	targets := make(map[string][]*Target, len(m.scrapePools))
	for tset, sp := range m.scrapePools {
		targets[tset] = sp.DroppedTargets()
	}
	return targets
}

// TargetsDroppedCounts returns the count of dropped targets from all scrape pools.
func (m *Manager) TargetsDroppedCounts() map[string]int {
	m.mtxScrape.RLock()
	defer m.mtxScrape.RUnlock()

	counts := make(map[string]int, len(m.scrapePools))
	for tset, sp := range m.scrapePools {
		counts[tset] = sp.droppedTargetsCount
	}
	return counts
}
