package oif

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

var ErrTrailingData = errors.New("trailing data after JSON value")

func DecodeStrict(raw []byte, dst any) error {
	return decodeStrict(raw, dst, false)
}

func DecodeStrictUseNumber(raw []byte, dst any) error {
	return decodeStrict(raw, dst, true)
}

func decodeStrict(raw []byte, dst any, useNumber bool) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if useNumber {
		decoder.UseNumber()
	}
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ErrTrailingData
	}
	return nil
}
