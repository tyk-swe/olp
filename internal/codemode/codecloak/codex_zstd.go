package codecloak

import (
	"sync"

	"github.com/klauspost/compress/zstd"
)

var (
	codexZstdOnce sync.Once
	codexZstdEnc  *zstd.Encoder
	codexZstdErr  error
)

func initCodexZstd() {
	codexZstdEnc, codexZstdErr = zstd.NewWriter(
		nil,
		zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithEncoderCRC(false),
		zstd.WithWindowSize(2<<20),
		zstd.WithEncoderConcurrency(2),
		zstd.WithLowerEncoderMem(true),
	)
}

func compressZstd(body []byte) ([]byte, error) {
	codexZstdOnce.Do(initCodexZstd)
	if codexZstdErr != nil {
		return nil, codexZstdErr
	}
	return codexZstdEnc.EncodeAll(body, nil), nil
}
