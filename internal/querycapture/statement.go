//go:build kittest

package querycapture

import "strings"

// singleStatement accepts a single SQLite statement, optionally terminated
// by a semicolon. Comments and quoted tokens consume their own delimiters.
// Unclosed tokens, NUL and a second statement make the capture incomplete.
func singleStatement(q string) (string, bool) {
	if strings.IndexByte(q, 0) >= 0 {
		return "", false
	}
	verb := ""
	ended := false
	for i := 0; i < len(q); {
		switch {
		case strings.ContainsRune(" \t\r\n\f", rune(q[i])):
			i++
			continue
		case strings.HasPrefix(q[i:], "--"):
			end := strings.IndexByte(q[i:], '\n')
			if end < 0 {
				return verb, verb != ""
			}
			i += end + 1
			continue
		case strings.HasPrefix(q[i:], "/*"):
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return "", false
			}
			i += end + 4
			continue
		}
		if ended {
			return "", false
		}
		if verb == "" {
			start := i
			for i < len(q) && ((q[i] >= 'a' && q[i] <= 'z') || (q[i] >= 'A' && q[i] <= 'Z')) {
				i++
			}
			if i == start {
				return "", false
			}
			verb = strings.ToUpper(q[start:i])
			continue
		}
		switch q[i] {
		case ';':
			ended = true
			i++
		case ':', '@', '$':
			// SQLite also supports Tcl-style parameter suffixes. Restrict
			// observation to ordinary names so quoting inside a parameter
			// cannot be confused with quoting in SQL.
			i++
			first := i
			for i < len(q) && (q[i] == '_' || q[i] >= 'a' && q[i] <= 'z' || q[i] >= 'A' && q[i] <= 'Z' || q[i] >= '0' && q[i] <= '9') {
				i++
			}
			if first == i || i < len(q) && (q[i] == '(' || q[i] == ':' || q[i] == '$' || q[i] >= 128) {
				return "", false
			}

		case '\'', '"', 0x60, '[':
			delim := q[i]
			if delim == '[' {
				delim = ']'
			}
			i++
			for {
				end := strings.IndexByte(q[i:], delim)
				if end < 0 {
					return "", false
				}
				i += end + 1
				if delim == ']' || i == len(q) || q[i] != delim {
					break
				}
				i++
			}
		default:
			i++
		}
	}
	return verb, verb != ""
}
