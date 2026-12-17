package logger_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/stretchr/testify/require"
)

func seedSecrets(f *testing.F) {
	for _, s := range []string{"\ufeff0", "plum", "fig'jam", "m\"int\\leaf", "lime<&>", "café😀", "pear\nrose", "kiwi\t\x01"} {
		f.Add(s)
	}
}

func redactText(t *testing.T, secret string) string {
	// Nonblank UTF-8 of 4–4096 bytes, excluding the delimiters and mask.
	if len(secret) < 4 || len(secret) > 4096 || !utf8.ValidString(secret) || strings.TrimSpace(secret) == "" || strings.ContainsAny(secret, "()*") {
		t.Skip()
	}
	logger.Redact(secret)
	return "(" + secret + ")"
}

func FuzzRedactRendered(f *testing.F) {
	seedSecrets(f)
	f.Fuzz(func(t *testing.T, secret string) {
		logger.ResetRedaction()
		defer logger.ResetRedaction()
		text := redactText(t, secret)
		check := func(name, rendered string) {
			t.Helper()
			require.Contains(t, logger.Scrub(rendered), "(***)", name)
		}
		check("plain", text)
		b, err := json.Marshal(text)
		require.NoError(t, err)
		check("json.Marshal", string(b))
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		require.NoError(t, enc.Encode(text))
		check("JSON without HTML escaping", buf.String())
		check("fmt %q", fmt.Sprintf("%q", text))
		v := map[string]any{"k": text}
		check("PyStr", expression.PyStr(v))
		for _, expr := range []string{"v | to_json", "v | to_nice_json"} {
			got, err := expression.Eval(expr, map[string]any{"v": v})
			require.NoError(t, err, expr)
			check(expr, got.(string))
		}
		// YAML writes a value with line breaks as an indented block
		if !strings.ContainsAny(secret, "\r\n\u0085\u2028\u2029") {
			for _, expr := range []string{"v | to_nice_yaml", "v | to_yaml"} {
				got, err := expression.Eval(expr, map[string]any{"v": v})
				require.NoError(t, err)
				check(expr, got.(string))
				got, err = expression.Eval(expr, map[string]any{"v": map[string]any{"k": "\ufeff" + text}})
				require.NoError(t, err)
				require.Contains(t, logger.Scrub(got.(string)), `\x28***\x29`, expr)
			}
		}
	})
}

func FuzzRedactLogEntry(f *testing.F) {
	seedSecrets(f)
	f.Fuzz(func(t *testing.T, secret string) {
		logger.ResetRedaction()
		defer logger.ResetRedaction()
		text := redactText(t, secret)
		b, err := json.Marshal(map[string]string{"k": text})
		require.NoError(t, err)
		var buf bytes.Buffer
		logger.NewEnhanced("info", logger.FormatJSON, &buf).WithFields(map[string]any{
			"plain": text, "nested": map[string]any{"list": []string{"a", text}}, "json": string(b),
		}).Info("%s", text)
		var entry logger.LogEntry
		require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
		require.Equal(t, "(***)", entry.Message)
		require.Equal(t, "(***)", entry.Fields["plain"])
		require.Equal(t, map[string]any{"list": []any{"a", "(***)"}}, entry.Fields["nested"])
		var inner map[string]string
		require.IsType(t, "", entry.Fields["json"])
		require.NoError(t, json.Unmarshal([]byte(entry.Fields["json"].(string)), &inner))
		require.Equal(t, map[string]string{"k": "(***)"}, inner)
		require.NotContains(t, entry.Fields["json"], secret)
	})
}
