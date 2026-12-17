package template

import (
	"context"
	"strings"
)

type fileTextKey struct{}

// WithFileText selects Jinja escape decoding for template sources and their loop bodies.
func WithFileText(ctx context.Context) context.Context {
	return context.WithValue(ctx, fileTextKey{}, true)
}

// WalkInterpolations visits expression source without rendering statements,
// comments or raw text. The offset points at the opening braces.
func WalkInterpolations(text string, visit func(int, string)) {
	for i := 0; i+1 < len(text); i++ {
		if text[i] != '{' {
			continue
		}
		switch text[i+1] {
		case '#':
			end := strings.Index(text[i+2:], "#}")
			if end < 0 {
				return
			}
			i += end + 3
		case '%', '{':
			if loc := rawBlock.FindStringIndex(text[i:]); loc != nil {
				i += loc[1] - 1
				continue
			}
			end := exprBlockEnd(text, i+2)
			if end < 0 {
				return
			}
			if text[i+1] == '{' {
				visit(i, text[i+2:end-2])
			}
			i = end - 1
		}
	}
}
