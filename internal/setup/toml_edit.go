package setup

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

var tomlHeaderRE = regexp.MustCompile(`^[ \t]*\[([^\[\]]+)\][ \t]*(?:#.*)?$`)

// FormatTOMLString returns a TOML double-quoted string literal.
func FormatTOMLString(s string) string {
	return strconv.Quote(s)
}

// ReadTOMLTable parses a TOML document and returns the map for a dotted table
// path (for example "features" or "mcp_servers.huddle").
func ReadTOMLTable(text, tablePath string) (map[string]any, bool, error) {
	if strings.TrimSpace(text) == "" {
		return nil, false, nil
	}
	var root map[string]any
	if _, err := toml.Decode(text, &root); err != nil {
		return nil, false, err
	}
	cur := any(root)
	for _, seg := range strings.Split(tablePath, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false, nil
		}
		next, exists := m[seg]
		if !exists {
			return nil, false, nil
		}
		cur = next
	}
	tbl, ok := cur.(map[string]any)
	if !ok {
		return nil, false, nil
	}
	return tbl, true, nil
}

// SetTOMLKey surgically sets key = formattedValue inside [tableName], creating
// the table at the end of the document if absent, while preserving comments,
// formatting, and every other table/key.
func SetTOMLKey(text, tableName, key, formattedValue string) string {
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	lines := splitLinesKeepEmpty(norm)

	startIdx, endIdx := findTOMLTableRange(lines, tableName)
	keyRE := regexp.MustCompile(`^[ \t]*` + regexp.QuoteMeta(key) + `[ \t]*=`)
	assignment := fmt.Sprintf("%s = %s", key, formattedValue)

	var out []string
	if startIdx >= 0 {
		replaced := false
		out = append(out, lines[:startIdx+1]...)
		body := lines[startIdx+1 : endIdx]
		for _, ln := range body {
			if !replaced && keyRE.MatchString(ln) {
				out = append(out, assignment)
				replaced = true
				continue
			}
			out = append(out, ln)
		}
		if !replaced {
			// Insert before any trailing blank lines at the end of the table.
			insertAt := len(out)
			for insertAt > startIdx+1 && strings.TrimSpace(out[insertAt-1]) == "" {
				insertAt--
			}
			tail := append([]string(nil), out[insertAt:]...)
			out = append(out[:insertAt], assignment)
			out = append(out, tail...)
		}
		out = append(out, lines[endIdx:]...)
	} else {
		trimmed := strings.TrimRight(norm, "\n")
		if trimmed == "" {
			out = []string{"[" + tableName + "]", assignment}
		} else {
			out = append(splitLinesKeepEmpty(trimmed), "", "["+tableName+"]", assignment)
		}
	}

	res := strings.Join(out, "\n")
	if !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	if eol == "\r\n" {
		res = strings.ReplaceAll(res, "\n", "\r\n")
	}
	return res
}

// RemoveTOMLTable removes the [tableName] table and its keys from text, leaving
// all other tables, keys, and comments untouched.
func RemoveTOMLTable(text, tableName string) (string, bool) {
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	lines := splitLinesKeepEmpty(norm)

	startIdx, endIdx := findTOMLTableRange(lines, tableName)
	if startIdx < 0 {
		return text, false
	}

	// Trim one leading blank line if removing a trailing or middle section would
	// leave consecutive blank lines.
	cutStart := startIdx
	cutEnd := endIdx
	if cutStart > 0 && strings.TrimSpace(lines[cutStart-1]) == "" {
		if cutEnd >= len(lines) || strings.TrimSpace(lines[cutEnd]) == "" {
			cutStart--
		}
	}

	out := make([]string, 0, len(lines)-(cutEnd-cutStart))
	out = append(out, lines[:cutStart]...)
	out = append(out, lines[cutEnd:]...)

	res := strings.TrimRight(strings.Join(out, "\n"), "\n")
	if res != "" {
		res += "\n"
	}
	if eol == "\r\n" {
		res = strings.ReplaceAll(res, "\n", "\r\n")
	}
	return res, true
}

func splitLinesKeepEmpty(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func findTOMLTableRange(lines []string, tableName string) (int, int) {
	want := strings.TrimSpace(tableName)
	start := -1
	for i, ln := range lines {
		m := tomlHeaderRE.FindStringSubmatch(ln)
		if m == nil {
			continue
		}
		name := strings.TrimSpace(m[1])
		if start < 0 {
			if name == want {
				start = i
			}
			continue
		}
		return start, i
	}
	if start >= 0 {
		return start, len(lines)
	}
	return -1, -1
}
