// Package check reports what's wrong with a record field by field, so
// the domain packages can refuse bad input and the admin forms can show
// each problem beside its field (NFR-2).
package check

import (
	"sort"
	"strings"
)

// Problems maps a field name to what's wrong with it, in words a
// person can act on.
type Problems map[string]string

// Add records a problem with a field, keeping the first one.
func (p Problems) Add(field, msg string) {
	if _, ok := p[field]; !ok {
		p[field] = msg
	}
}

// Err returns nil if there are no problems, or an *Error holding them.
func (p Problems) Err() error {
	if len(p) == 0 {
		return nil
	}
	return &Error{Problems: p}
}

// Error is a record refused for the problems it holds. Use errors.As to
// get at them.
type Error struct{ Problems Problems }

func (e *Error) Error() string {
	keys := make([]string, 0, len(e.Problems))
	for k := range e.Problems {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + ": " + e.Problems[k]
	}
	return "invalid: " + strings.Join(parts, "; ")
}

// Field returns a refusal of one field.
func Field(field, msg string) error { return Problems{field: msg}.Err() }
