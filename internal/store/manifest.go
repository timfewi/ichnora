package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

const manifestFormat = "ichnora.backup/1"

// BackupManifest detects accidental damage. A local sidecar cannot
// authenticate either file to a party that does not trust its source.
type BackupManifest struct {
	Format    string `json:"format"`
	Bytes     int64  `json:"bytes"`
	SHA256    string `json:"sha256"`
	Schema    int    `json:"schema"`
	CreatedAt string `json:"created_at"`
}

func ManifestPath(snapshot string) string { return snapshot + ".manifest.json" }

func snapshotDigest(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	return size, hex.EncodeToString(h.Sum(nil)), err
}

// SealSnapshot writes a private, exclusive manifest only after the standalone
// snapshot has closed. A crash between files leaves a detectable partial pair.
func SealSnapshot(snapshot string, version int) error {
	n, digest, err := snapshotDigest(snapshot)
	if err != nil {
		return err
	}
	path := ManifestPath(snapshot)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	m := BackupManifest{manifestFormat, n, digest, version, time.Now().UTC().Format(contract.TimeFormat)}
	err = json.NewEncoder(f).Encode(m)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// VerifySnapshot checks the exact private byte copy before any migration.
// A raw legacy backup can be restored only through a recognized schema prefix.
func VerifySnapshot(ctx context.Context, source, staged string) error {
	for _, suffix := range []string{"-wal", "-journal"} {
		st, err := os.Lstat(source + suffix)
		if err == nil && st.Size() > 0 {
			return errors.New("backup must be a standalone snapshot without a live journal")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	var manifest BackupManifest
	path := ManifestPath(source)
	st, err := os.Lstat(path)
	present := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if present {
		if !st.Mode().IsRegular() || st.Size() > 4096 {
			return errors.New("invalid backup manifest")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if contract.Decode(io.LimitReader(f, 4097), &manifest) != nil || manifest.Format != manifestFormat || manifest.Bytes <= 0 || manifest.Schema <= 0 || !strings.HasSuffix(manifest.CreatedAt, "Z") {
			return errors.New("invalid backup manifest")
		}
		if _, err := time.Parse(time.RFC3339Nano, manifest.CreatedAt); err != nil {
			return errors.New("invalid backup timestamp")
		}
		n, sum, err := snapshotDigest(staged)
		if err != nil {
			return err
		}
		if n != manifest.Bytes || sum != manifest.SHA256 {
			return errors.New("backup size or checksum does not match manifest")
		}
	}
	version, err := Verify(ctx, staged)
	if err != nil {
		return err
	}
	if !present && version >= 4 {
		return errors.New("missing backup manifest")
	}
	if present && version != manifest.Schema {
		return errors.New("backup schema does not match manifest")
	}
	return nil
}
