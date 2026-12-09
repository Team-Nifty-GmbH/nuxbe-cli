package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"unicode"
)

const maxCell = 60

// printJSON writes v indented.
func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// printTable renders a result for humans: a list of objects as table, an
// object as key/value lines, anything else as is. A wrapper object with a
// "data" list (database-query, API answers) shows the list.
func printTable(w io.Writer, raw json.RawMessage) error {
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		_, err = w.Write(append(raw, '\n'))
		return err
	}
	if m, ok := v.(map[string]any); ok {
		if list, ok := m["data"].([]any); ok {
			v = list
		} else if inner, ok := m["data"].(map[string]any); ok && len(m) <= 3 {
			v = inner
		}
	}
	switch t := v.(type) {
	case []any:
		return rows(w, t, firstRowKeys(raw))
	case map[string]any:
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		for _, k := range sortedKeys(t) {
			fmt.Fprintf(tw, "%s\t%s\n", k, cell(t[k], 0))
		}
		return tw.Flush()
	case string:
		_, err := fmt.Fprintln(w, t)
		return err
	default:
		_, err := fmt.Fprintln(w, cell(t, 0))
		return err
	}
}

func rows(w io.Writer, list []any, first []string) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, "(no rows)")
		return err
	}
	var cols []string
	seen := map[string]bool{}
	for _, r := range list {
		m, ok := r.(map[string]any)
		if !ok {
			for _, r := range list {
				fmt.Fprintln(w, cell(r, 0))
			}
			return nil
		}
		// Column order of the first row as sent, later keys appended.
		keys := sortedKeys(m)
		if len(cols) == 0 && len(first) > 0 {
			keys = append(first, keys...)
		}
		for _, k := range keys {
			if !seen[k] {
				seen[k] = true
				cols = append(cols, k)
			}
		}
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, strings.ToUpper(strings.Join(cols, "\t")))
	for _, r := range list {
		m := r.(map[string]any)
		vals := make([]string, len(cols))
		for i, c := range cols {
			vals[i] = cell(m[c], maxCell)
		}
		fmt.Fprintln(tw, strings.Join(vals, "\t"))
	}
	return tw.Flush()
}

// safeWriter drops control characters except tab and newline: C0, DEL and
// the UTF-8 encoded C1 range (U+0080 to U+009F), also across writes.
type safeWriter struct {
	w       io.Writer
	pending bool // last byte was 0xC2
}

func (s *safeWriter) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p))
	for _, b := range p {
		if s.pending {
			s.pending = false
			if b >= 0x80 && b <= 0x9f {
				continue
			}
			out = append(out, 0xc2)
		}
		switch {
		case b == 0xc2:
			s.pending = true
			continue
		case (b < 0x20 && b != '\n' && b != '\t') || b == 0x7f:
			continue
		}
		out = append(out, b)
	}
	if _, err := s.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

func cell(v any, limit int) string {
	var s string
	switch t := v.(type) {
	case nil:
		s = ""
	case string:
		s = t
	case json.Number:
		s = t.String()
	case bool:
		s = fmt.Sprint(t)
	default:
		b, _ := json.Marshal(t)
		s = string(b)
	}
	// Instance data is untrusted: no terminal escape sequences.
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if limit > 0 && len([]rune(s)) > limit {
		s = string([]rune(s)[:limit-1]) + "…"
	}
	return s
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// firstRowKeys returns the keys of the first object inside the first array of
// raw in the order the server sent them (Go maps lose it).
func firstRowKeys(raw json.RawMessage) []string {
	d := json.NewDecoder(bytes.NewReader(raw))
	inArray := false
	for {
		t, err := d.Token()
		if err != nil {
			return nil
		}
		switch t {
		case json.Delim('['):
			inArray = true
			continue
		case json.Delim('{'):
			if !inArray {
				continue
			}
			var keys []string
			depth := 0
			for {
				t, err := d.Token()
				if err != nil {
					return keys
				}
				switch t {
				case json.Delim('{'), json.Delim('['):
					depth++
				case json.Delim('}'), json.Delim(']'):
					if depth == 0 {
						return keys
					}
					depth--
				default:
					if k, ok := t.(string); ok && depth == 0 {
						keys = append(keys, k)
						// skip the value
						var skip json.RawMessage
						if d.Decode(&skip) != nil {
							return keys
						}
					}
				}
			}
		}
		inArray = false
	}
}
