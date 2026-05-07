package environment

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

// LoadOne reads KEY=VALUE pairs from path and sets them in the
// process environment, overwriting any pre-existing value (matching
// godotenv.Overload semantics — the rule across this codebase).
//
// Returns nil if the file doesn't exist; returns a parse error only on
// malformed lines we can't recover from. We choose recoverable parsing
// by default (skip a malformed line, keep going) so a partially broken
// .env never prevents the server from starting.
//
// Format support is the practical subset:
//
//   - Blank lines and lines starting with `#` are ignored.
//   - Optional `export ` prefix is stripped.
//   - Values may be unquoted (trailing whitespace and a trailing
//     `# comment` are trimmed), or wrapped in single or double quotes.
//   - Inside double quotes, the standard `\n`, `\r`, `\t`, `\\`, `\"`
//     escapes are honored. Single-quoted values are taken verbatim.
//   - Lines without an `=` are skipped.
//
// Unsupported (deliberately): variable expansion (`${FOO}`),
// multi-line values, YAML.
func LoadOne(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	// Default 64 KiB line cap is plenty for env files; bump to 1 MiB
	// so a stray giant value doesn't silently truncate.
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := scanner.Text()
		key, val, ok := parseEnvLine(line)
		if !ok {
			continue
		}
		if key == "" {
			return fmt.Errorf("%s:%d: empty key", path, lineNo)
		}
		if err := os.Setenv(key, val); err != nil {
			return fmt.Errorf("%s:%d: setenv %s: %w", path, lineNo, key, err)
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// parseEnvLine returns (key, value, ok). ok is false for blanks,
// comments, and any line we can't make sense of.
func parseEnvLine(line string) (string, string, bool) {
	s := strings.TrimSpace(line)
	if s == "" || strings.HasPrefix(s, "#") {
		return "", "", false
	}
	s = strings.TrimPrefix(s, "export ")
	s = strings.TrimLeft(s, " \t") // re-trim in case of "export    KEY=..."
	eq := strings.IndexByte(s, '=')
	if eq < 0 {
		return "", "", false
	}
	key := strings.TrimSpace(s[:eq])
	if key == "" {
		return "", "", true // signal "key empty" upstream so caller can error
	}
	val := s[eq+1:]
	val = parseEnvValue(val)
	return key, val, true
}

// parseEnvValue interprets the right-hand side. Strips a leading space
// (so `KEY = value` works), handles single/double quotes, and trims
// trailing inline comments on unquoted values.
func parseEnvValue(raw string) string {
	v := strings.TrimLeft(raw, " \t")
	if v == "" {
		return ""
	}
	switch v[0] {
	case '"':
		// Find the closing unescaped double-quote.
		end := indexUnescaped(v[1:], '"')
		if end < 0 {
			// Unterminated quote — return the raw remainder verbatim.
			// It's better than silently dropping the value.
			return v[1:]
		}
		return unescapeDoubleQuoted(v[1 : 1+end])
	case '\'':
		end := strings.IndexByte(v[1:], '\'')
		if end < 0 {
			return v[1:]
		}
		return v[1 : 1+end]
	}
	// Unquoted: strip trailing inline comment introduced by ` #` or
	// `\t#`, then trim surrounding whitespace.
	if i := indexInlineComment(v); i >= 0 {
		v = v[:i]
	}
	return strings.TrimRight(v, " \t")
}

// indexUnescaped returns the index of the first occurrence of c in s
// that is not preceded by a backslash, or -1.
func indexUnescaped(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++ // skip the escaped byte
			continue
		}
		if s[i] == c {
			return i
		}
	}
	return -1
}

// indexInlineComment returns the index of a ` #` or `\t#` sequence
// introducing an inline comment, or -1 when there isn't one.
func indexInlineComment(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i] == '#' && (s[i-1] == ' ' || s[i-1] == '\t') {
			return i
		}
	}
	return -1
}

// unescapeDoubleQuoted handles the standard escape sequences inside
// double-quoted env values. Unknown escapes are kept literally (with
// the backslash) — matches godotenv's behavior.
func unescapeDoubleQuoted(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i+1])
		}
		i++
	}
	return b.String()
}
