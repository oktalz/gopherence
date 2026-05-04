package store

import (
	"crypto/rand"
	"encoding/base32"
	"strconv"
	"time"
)

var b32 = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding)

// NewID returns a sortable, collision-resistant ID: zero-padded ms-since-epoch + 8 base32 random chars.
func NewID() string {
	ms := time.Now().UnixMilli()
	var rnd [5]byte
	_, _ = rand.Read(rnd[:])
	return padLeft(strconv.FormatInt(ms, 10), 14, '0') + "-" + b32.EncodeToString(rnd[:])
}

func padLeft(s string, n int, p byte) string {
	if len(s) >= n {
		return s
	}
	out := make([]byte, n)
	pad := n - len(s)
	for i := 0; i < pad; i++ {
		out[i] = p
	}
	copy(out[pad:], s)
	return string(out)
}
