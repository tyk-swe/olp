package bundles

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

const (
	MaxCompressed   = 64 << 20
	MaxUncompressed = 256 << 20
)

var errTooLarge = errors.New("bundle exceeds size limit")

type limitedWriter struct {
	dst       io.Writer
	remaining int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errTooLarge
	}
	n, err := w.dst.Write(p)
	w.remaining -= int64(n)
	return n, err
}

func safePath(name string) bool {
	return name != "." && fs.ValidPath(name) && filepath.IsLocal(name) && !strings.ContainsAny(name, "\\:\x00")
}

func checkLink(root *os.Root, name string) error {
	if rel, ok := strings.CutPrefix(name, "plugin/"); ok {
		plugin, err := root.OpenRoot("plugin")
		if err != nil {
			return err
		}
		defer func() { _ = plugin.Close() }()
		_, err = plugin.Stat(rel)
		return err
	}
	_, err := root.Stat(name)
	return err
}

func validLink(name, target string) bool {
	return (strings.HasPrefix(name, "node_modules/") || strings.HasPrefix(name, "plugin/node_modules/")) &&
		target != "" && !filepath.IsAbs(target) && !strings.ContainsAny(target, "\\:\x00")
}

func Pack(ctx context.Context, dir string) ([]byte, string, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, "", err
	}
	if !info.IsDir() {
		return nil, "", errors.New("expected bundle directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = root.Close() }()
	var out bytes.Buffer
	encoder, err := zstd.NewWriter(&limitedWriter{&out, MaxCompressed}, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, "", err
	}
	archive := tar.NewWriter(&limitedWriter{encoder, MaxUncompressed})
	walkErr := fs.WalkDir(root.FS(), ".", func(name string, _ fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if !safePath(name) {
			return fmt.Errorf("unsafe bundle path %q", name)
		}
		return packEntry(ctx, root, archive, name)
	})
	if err := errors.Join(walkErr, archive.Close(), encoder.Close()); err != nil {
		return nil, "", err
	}
	return out.Bytes(), protocol.Digest(out.Bytes()), nil
}

func packEntry(ctx context.Context, root *os.Root, archive *tar.Writer, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	h := tar.Header{Name: name, Mode: 0600 | int64(info.Mode()&0111), Format: tar.FormatPAX}
	switch {
	case info.IsDir():
		h.Typeflag = tar.TypeDir
	case info.Mode().IsRegular():
		if info.Size() > MaxUncompressed {
			return errTooLarge
		}
		h.Typeflag, h.Size = tar.TypeReg, info.Size()
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := root.Readlink(name)
		if err != nil {
			return err
		}
		if !validLink(name, target) {
			return fmt.Errorf("unsafe bundle link %q", name)
		}
		if err := checkLink(root, name); err != nil {
			return err
		}
		h.Typeflag, h.Linkname, h.Mode = tar.TypeSymlink, target, 0777
	default:
		return fmt.Errorf("unsafe bundle entry %q", name)
	}
	if err := archive.WriteHeader(&h); err != nil {
		return err
	}
	if h.Typeflag != tar.TypeReg {
		return nil
	}
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(archive, file)
	return errors.Join(copyErr, file.Close())
}

func Unpack(ctx context.Context, dir string, data []byte) error {
	if len(data) > MaxCompressed {
		return errTooLarge
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := extract(ctx, dir, data); err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}
	return nil
}

func extract(ctx context.Context, dir string, data []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var links []string
	err = walkArchive(ctx, data, func(h *tar.Header, archive *tar.Reader) error {
		if h.Typeflag == tar.TypeSymlink {
			links = append(links, h.Name)
		}
		return extractEntry(root, h, archive)
	})
	if err != nil {
		return err
	}
	for _, name := range links {
		if err := checkLink(root, name); err != nil {
			return err
		}
	}
	return nil
}

func walkArchive(ctx context.Context, data []byte, visit func(*tar.Header, *tar.Reader) error) error {
	if len(data) > MaxCompressed {
		return errTooLarge
	}
	decoder, err := zstd.NewReader(bytes.NewReader(data), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(MaxUncompressed))
	if err != nil {
		return err
	}
	defer decoder.Close()
	limited := &io.LimitedReader{R: decoder, N: MaxUncompressed + 1}
	archive := tar.NewReader(limited)
	directories := map[string]bool{".": true}
	remaining := int64(MaxUncompressed)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		before := limited.N
		h, err := archive.Next()
		if errors.Is(err, io.EOF) {
			if before-limited.N < 1024 {
				return io.ErrUnexpectedEOF
			}
			break
		}
		if err != nil {
			return err
		}
		if !safePath(h.Name) || !directories[filepath.Dir(h.Name)] {
			return fmt.Errorf("unsafe archive path %q", h.Name)
		}
		remaining -= h.Size
		if remaining < 0 || h.Size > limited.N-1 {
			return errTooLarge
		}
		if err := visit(h, archive); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			directories[h.Name] = true
		}
	}
	extra, err := io.Copy(io.Discard, io.LimitReader(limited, 1))
	if err != nil {
		return err
	}
	if limited.N == 0 {
		return errTooLarge
	}
	if extra != 0 {
		return errors.New("invalid tar ending")
	}
	return nil
}

func extractEntry(root *os.Root, h *tar.Header, archive *tar.Reader) error {
	switch h.Typeflag {
	case tar.TypeDir:
		return root.Mkdir(h.Name, 0700|fs.FileMode(h.Mode)&0111)
	case tar.TypeReg:
		file, err := root.OpenFile(h.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|fs.FileMode(h.Mode)&0111)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(file, archive)
		return errors.Join(copyErr, file.Close())
	case tar.TypeSymlink:
		if validLink(h.Name, h.Linkname) {
			return root.Symlink(h.Linkname, h.Name)
		}
	}
	return fmt.Errorf("unsafe archive entry %q", h.Name)
}
