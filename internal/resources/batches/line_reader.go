package batches

import (
	"bufio"
	"bytes"
	"io"
)

// ReadBoundedLine reads the next line from reader up to MaxLineBytes (allowing
// a trailing '\n', '\r\n', or a trailing '\r' at EOF), preserving raw trailing
// delimiters. It returns (nil, false, nil) at a clean EOF and ErrLineTooLarge
// if a line exceeds the limit.
func ReadBoundedLine(reader *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(line)+len(part) > MaxLineBytes+2 {
			return nil, false, ErrLineTooLarge
		}
		line = append(line, part...)
		switch err {
		case nil:
			payload := bytes.TrimSuffix(line, []byte{'\n'})
			payload = bytes.TrimSuffix(payload, []byte{'\r'})
			if len(payload) > MaxLineBytes {
				return nil, false, ErrLineTooLarge
			}
			return line, true, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if len(line) == 0 {
				return nil, false, nil
			}
			if len(bytes.TrimSuffix(line, []byte{'\r'})) > MaxLineBytes {
				return nil, false, ErrLineTooLarge
			}
			return line, true, nil
		default:
			return nil, false, err
		}
	}
}
