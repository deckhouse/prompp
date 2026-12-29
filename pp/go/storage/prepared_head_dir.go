package storage

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/prometheus/prometheus/pp/go/logger"
	"github.com/prometheus/prometheus/pp/go/storage/catalog"
	"github.com/prometheus/prometheus/tsdb/fileutil"
)

const (
	// preparedHeadMarkerPrefix identifies a head that has not been made available for appends.
	preparedHeadMarkerPrefix = ".prompp-preparing-"
	// preparedHeadLockName serializes startup cleanup with preparation in the same data directory.
	preparedHeadLockName = ".prompp-head-preparation.lock"
	// preparedHeadMarkerMode limits marker access to the storage owner.
	preparedHeadMarkerMode = 0o600
)

// preparedHeadDir holds the cleanup marker and the filesystem lock until registration or discard.
type preparedHeadDir struct {
	path   string
	marker string
	lock   fileutil.Releaser
}

// newPreparedHeadDir records cleanup intent before creating the WAL directory.
func newPreparedHeadDir(dataDir, id string) (preparedHeadDir, error) {
	lock, _, err := fileutil.Flock(filepath.Join(dataDir, preparedHeadLockName))
	if err != nil {
		return preparedHeadDir{}, fmt.Errorf("lock head preparation: %w", err)
	}

	dir := preparedHeadDir{
		path:   filepath.Join(dataDir, id),
		marker: filepath.Join(dataDir, preparedHeadMarkerPrefix+id),
		lock:   lock,
	}
	if _, statErr := os.Lstat(dir.path); !errors.Is(statErr, os.ErrNotExist) {
		if statErr == nil {
			statErr = os.ErrExist
		}

		return preparedHeadDir{}, errors.Join(fmt.Errorf("prepare head directory %s: %w", id, statErr), lock.Release())
	}

	marker, err := os.OpenFile( //nolint:gosec // name contains a catalog UUID
		dir.marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, preparedHeadMarkerMode,
	)
	if err != nil {
		return preparedHeadDir{}, errors.Join(fmt.Errorf("create preparation marker: %w", err), lock.Release())
	}
	if err := errors.Join(marker.Close(), syncPreparationDir(dataDir)); err != nil {
		return preparedHeadDir{}, errors.Join(fmt.Errorf("persist preparation marker: %w", err), dir.retireMarker())
	}

	//revive:disable-next-line:add-constant // directory permissions
	if err := os.Mkdir(dir.path, 0o777); err != nil { //nolint:gosec // preserve head directory permissions
		return preparedHeadDir{}, errors.Join(fmt.Errorf("create head directory: %w", err), dir.retireMarker())
	}

	return dir, nil
}

// discard removes the WAL and its marker. A failed removal leaves the marker for startup cleanup.
func (d preparedHeadDir) discard() error {
	if err := os.RemoveAll(d.path); err != nil {
		return errors.Join(fmt.Errorf("remove prepared head directory: %w", err), d.lock.Release())
	}

	return d.retireMarker()
}

// retireMarker makes the directory ineligible for cleanup before releasing the preparation lock.
func (d preparedHeadDir) retireMarker() error {
	return errors.Join(removePreparationMarker(d.marker), d.lock.Release())
}

// reclaimPreparedHeads runs before any head is loaded or built. A catalog miss alone is not proof of abandonment.
func reclaimPreparedHeads(dataDir string, hcatalog *catalog.Catalog) (err error) {
	lock, _, err := fileutil.Flock(filepath.Join(dataDir, preparedHeadLockName))
	if err != nil {
		return fmt.Errorf("lock prepared head cleanup: %w", err)
	}
	defer func() { err = errors.Join(err, lock.Release()) }()

	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return fmt.Errorf("open prepared head data directory: %w", err)
	}
	defer func() { err = errors.Join(err, root.Close()) }()

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("list preparation markers: %w", err)
	}

	for _, entry := range entries {
		id, ok := preparedHeadID(entry)
		if !ok {
			continue
		}

		cataloged := hcatalog.HasHeadRecord(id)
		if !cataloged {
			if err := removeAbandonedHead(root, id); err != nil {
				logger.Warnf("Failed to remove abandoned head directory %s: %v", id, err)
				continue
			}
		}

		if err := removePreparationMarker(filepath.Join(dataDir, entry.Name())); err != nil {
			if cataloged {
				return fmt.Errorf("retire preparation marker for head %s: %w", id, err)
			}

			logger.Warnf("Failed to remove preparation marker for abandoned head %s: %v", id, err)
		}
	}

	return nil
}

// preparedHeadID recognizes only regular markers for canonical head directory names.
func preparedHeadID(entry fs.DirEntry) (string, bool) {
	id, ok := strings.CutPrefix(entry.Name(), preparedHeadMarkerPrefix)
	if !ok || !entry.Type().IsRegular() {
		return "", false
	}

	parsed, err := uuid.Parse(id)
	return id, err == nil && parsed.String() == id
}

// removeAbandonedHead leaves non-directory entries alone even if a marker points to them.
func removeAbandonedHead(root *os.Root, id string) error {
	info, err := root.Lstat(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	if !info.IsDir() {
		return fmt.Errorf("prepared head path %s is not a directory", id)
	}

	return root.RemoveAll(id)
}

// removePreparationMarker syncs the parent even if the marker is already absent.
func removePreparationMarker(marker string) error {
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove preparation marker: %w", err)
	}

	return syncPreparationDir(filepath.Dir(marker))
}

// syncPreparationDir persists changes to the marker's parent directory.
func syncPreparationDir(path string) error {
	dir, err := fileutil.OpenDir(path)
	if err != nil {
		return err
	}

	return errors.Join(dir.Sync(), dir.Close())
}
