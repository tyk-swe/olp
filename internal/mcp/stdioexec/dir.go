package stdioexec

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/tyk-swe/olp/internal/domain/toolidentity"
)

var (
	ErrUnknown = errors.New("executable not found in configured directory")
	ErrChanged = errors.New("executable digest does not match expected build")
)

type Directory struct {
	dir string
}

func New(dir string) *Directory {
	return &Directory{dir: dir}
}

type File struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
	Size   int64  `json:"size_bytes"`
}

func (d *Directory) List() ([]File, error) {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return nil, err
	}
	files := []File{}
	for _, entry := range entries {
		file, err := d.Describe(entry.Name())
		if errors.Is(err, ErrUnknown) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func (d *Directory) Describe(name string) (File, error) {
	path, info, err := d.lookup(name)
	if err != nil {
		return File{}, err
	}
	digest, err := fileDigest(path)
	return File{Name: name, Digest: digest, Size: info.Size()}, err
}

func (d *Directory) lookup(name string) (string, fs.FileInfo, error) {
	if !toolidentity.ValidExecutable(name) {
		return "", nil, ErrUnknown
	}
	path := filepath.Join(d.dir, name)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && (!info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0)) {
		return "", nil, ErrUnknown
	}
	return path, info, err
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err = io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
