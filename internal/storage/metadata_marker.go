package storage

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

const (
	_metadataMarkerName = "metadata-backend.json"
	_metadataMarkerTemp = ".metadata-backend.json.tmp"
	_postgresPending    = "pending"
	_postgresReady      = "ready"
)

type metadataMarker struct {
	Backend string `json:"backend"`
	StoreID string `json:"store_id"`
	State   string `json:"state"`
}

var metadataStoreID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func newStoreID() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

// identifyMetadata is called only under the data-directory lock.
func identifyMetadata(dataDir string) (*metadataMarker, bool, error) {
	markerPath := filepath.Join(dataDir, _metadataMarkerName)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("stat metadata backend marker: %w", err)
	}
	databasePath := filepath.Join(dataDir, _databaseName)
	databaseInfo, err := os.Lstat(databasePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("stat SQLite metadata database: %w", err)
	}
	if markerInfo != nil && databaseInfo != nil {
		return nil, false, errors.New("data directory contains both the metadata backend marker and metadata.db")
	}
	if markerInfo == nil {
		if databaseInfo != nil {
			if databaseInfo.Mode()&os.ModeSymlink != 0 {
				databaseInfo, err = os.Stat(databasePath)
				if err != nil {
					return nil, false, fmt.Errorf("stat SQLite metadata database: %w", err)
				}
			}
			if !databaseInfo.Mode().IsRegular() {
				return nil, false, errors.New("SQLite metadata database is not a regular file")
			}
		}
		return nil, databaseInfo != nil, nil
	}
	if !markerInfo.Mode().IsRegular() || markerInfo.Size() > 4096 {
		return nil, false, errors.New("invalid metadata backend marker file")
	}
	file, err := os.Open(markerPath)
	if err != nil {
		return nil, false, fmt.Errorf("open metadata backend marker: %w", err)
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, 4097))
	decoder.DisallowUnknownFields()
	var marker metadataMarker
	if decoder.Decode(&marker) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) ||
		marker.Backend != _metadataPostgres || !metadataStoreID.MatchString(marker.StoreID) ||
		(marker.State != _postgresPending && marker.State != _postgresReady) {
		return nil, false, errors.New("invalid metadata backend marker")
	}
	return &marker, false, nil
}

func requireEmptyMetadataLayout(dataDir string, pending bool) error {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return fmt.Errorf("inspect uninitialized data directory: %w", err)
	}
	for _, entry := range entries {
		switch entry.Name() {
		case _lockName:
			continue
		case _metadataMarkerName:
			if pending {
				continue
			}
		case _metadataMarkerTemp:
			// A crash before renaming the atomic write may leave this file.
			if entry.Type().IsRegular() {
				continue
			}
		case _objectsName, _tmpName:
			if entry.IsDir() {
				children, err := os.ReadDir(filepath.Join(dataDir, entry.Name()))
				if err != nil {
					return fmt.Errorf("inspect uninitialized %s directory: %w", entry.Name(), err)
				}
				if len(children) == 0 {
					continue
				}
			}
		}
		return errors.New("cannot initialize metadata in a non-empty data directory")
	}
	return nil
}

func writeMetadataMarker(dataDir string, marker metadataMarker) error {
	temp := filepath.Join(dataDir, _metadataMarkerTemp)
	if info, err := os.Lstat(temp); err == nil && info.Mode().IsRegular() {
		if err := os.Remove(temp); err != nil {
			return fmt.Errorf("remove interrupted metadata marker write: %w", err)
		}
	}
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temporary metadata backend marker: %w", err)
	}
	defer os.Remove(temp)
	if err := json.NewEncoder(file).Encode(marker); err != nil {
		return errors.Join(fmt.Errorf("write metadata backend marker: %w", err), file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("sync metadata backend marker: %w", err)
	}
	if err := os.Rename(temp, filepath.Join(dataDir, _metadataMarkerName)); err != nil {
		return fmt.Errorf("publish metadata backend marker: %w", err)
	}
	if err := syncDirectory(dataDir); err != nil {
		return fmt.Errorf("sync data directory after publishing metadata backend marker: %w", err)
	}
	return nil
}
