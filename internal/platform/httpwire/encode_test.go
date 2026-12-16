package httpwire

import (
	"bytes"
	"crypto/sha256"
	"testing"
)

func TestAcceptedCoding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ header, want string }{
		{"", ""},
		{"gzip, br", "br"},
		{"BR;q=0.3, gzip;q=0.6", "gzip"},
		{"br;q=0, *;q=0.8", "gzip"},
		{"gzip;q=0, br;q=0, *", ""},
		{"gzip;q=0.5, *;q=0.7", "br"},
	} {
		if got := AcceptedCoding(tc.header, true, true); got != tc.want {
			t.Errorf("Accept-Encoding %q selected %q, want %q", tc.header, got, tc.want)
		}
	}
}

func TestCompress(t *testing.T) {
	t.Parallel()
	plain := bytes.Repeat([]byte("a"), 1024)
	var noise []byte
	for i := range 32 {
		digest := sha256.Sum256([]byte{byte(i)})
		noise = append(noise, digest[:]...)
	}
	for _, coding := range []string{"br", "gzip"} {
		for _, data := range [][]byte{plain[:1023], noise} {
			got := Compress(data, coding)
			if got.Coding != "" || !bytes.Equal(got.Data, data) {
				t.Errorf("%s changed %d bytes without enough savings", coding, len(data))
			}
		}
		got := Compress(plain, coding)
		decoded, err := Decode(bytes.NewReader(got.Data), coding, int64(len(plain)))
		if err != nil || got.Coding != coding || len(got.Data) >= len(plain) || !bytes.Equal(decoded, plain) {
			t.Errorf("%s round trip failed, size %d, error %v", coding, len(got.Data), err)
		}
	}
}

func TestIfNoneMatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		header, tag string
		want        bool
	}{
		{"*", `"a"`, true},
		{"*", "", false},
		{`"old", W/"a,b"`, `"a,b"`, true},
		{`"a"`, `W/"a"`, true},
		{`"a,b"`, `"b"`, false},
		{`"A"`, `"a"`, false},
		{`a`, `"a"`, false},
		{`"a"junk`, `"a"`, false},
	} {
		if got := IfNoneMatch(tc.header, tc.tag); got != tc.want {
			t.Errorf("If-None-Match %q against %q = %t", tc.header, tc.tag, got)
		}
	}
}
