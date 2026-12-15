package dockerproxy

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strconv"
	"strings"
)

func (s *Server) logs(ctx context.Context, id string, tail int) (Logs, error) {
	resp, err := s.engine.request(ctx, "GET", "/containers/"+id+"/logs?stdout=true&stderr=true&tail="+strconv.Itoa(tail), nil)
	if err != nil {
		return Logs{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	const limit = 256 << 10
	var stdout, stderr strings.Builder
	var header [8]byte
	for range 8192 {
		_, err := io.ReadFull(resp.Body, header[:])
		if err == io.EOF {
			return Logs{stdout.String(), stderr.String(), false}, nil
		}
		if err != nil {
			return Logs{}, err
		}
		if (header[0] != 1 && header[0] != 2) || header[1] != 0 || header[2] != 0 || header[3] != 0 {
			return Logs{}, errors.New("invalid log frame")
		}
		stream := []*strings.Builder{&stdout, &stderr}[header[0]-1]
		size := int64(binary.BigEndian.Uint32(header[4:]))
		remaining := int64(limit - stdout.Len() - stderr.Len())
		if _, err := io.CopyN(stream, resp.Body, min(size, remaining)); err != nil {
			return Logs{}, err
		}
		if size > remaining {
			return Logs{stdout.String(), stderr.String(), true}, nil
		}
	}
	return Logs{stdout.String(), stderr.String(), true}, nil
}
