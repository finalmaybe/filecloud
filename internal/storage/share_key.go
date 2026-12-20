package storage

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
)

// ShareSigningKey is read during Web startup under the exclusive store lock.
// Store it outside the metadata database so a database export cannot mint public URLs.
func (s *Store) ShareSigningKey() ([]byte, error) {
	const size = 32
	dir := filepath.Dir(s.objectsDir)
	name := filepath.Join(dir, "share-signing.key")
	info, err := os.Lstat(name)
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() != size {
			return nil, errors.New("invalid share-signing.key; restore the original key from backup")
		}
		return os.ReadFile(name)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key := make([]byte, size)
	rand.Read(key)
	f, err := os.CreateTemp(dir, ".share-signing-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(key); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return nil, err
	}
	if err := os.Rename(f.Name(), name); err != nil {
		return nil, err
	}
	return key, syncDirectory(dir)
}
