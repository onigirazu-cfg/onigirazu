package logger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"

	"gopkg.in/yaml.v3"

	"github.com/onigirazu-cfg/onigirazu/pkg/utils"
)

// Secrets never belong in a log line: values read from a secret backend
// and the passwords of an inventory are registered here, and every logger
// replaces them before writing. Short values are not registered: masking
// "1" or "ab" would damage unrelated text.

const redacted = "***"

// minSecretLine is the length from which a line of a multi-line secret is
// hidden on its own
const minSecretLine = 16

var (
	redactMu sync.RWMutex
	secrets  []string
	forms    = map[string]bool{} // what secrets holds
	known    = map[string]bool{} // values passed to Redact, not their escaped forms
)

// Redact registers a value to hide from every log line, also as it looks
// inside JSON or %q: messages can carry either
func Redact(value string) {
	// A value read from a file often ends in a newline that is gone where it is used
	if trimmed := strings.TrimRight(value, "\r\n"); trimmed != value {
		Redact(trimmed)
	}
	// Output is often split into lines, so the lines of a longer secret count
	// too. Short ones and PEM headers do not: they are in ordinary text as well.
	if lines := strings.Split(value, "\n"); len(lines) > 1 {
		for _, line := range lines {
			if line = strings.TrimSuffix(line, "\r"); len(line) >= minSecretLine && !strings.HasPrefix(line, "-----") {
				Redact(line)
			}
		}
	}
	if len(value) < 4 || strings.TrimSpace(value) == "" {
		return
	}
	redactMu.Lock()
	defer redactMu.Unlock()
	if known[value] {
		return
	}
	known[value] = true
	for _, form := range append([]string{value}, escapedForms(value)...) {
		if forms[form] {
			continue
		}
		forms[form] = true
		// longest first: a secret that contains another is replaced whole
		at := sort.Search(len(secrets), func(i int) bool { return len(secrets[i]) < len(form) })
		secrets = slices.Insert(secrets, at, form)
	}
}

// Scrub returns the text with every registered secret replaced. The
// result is assembled from slices of the text and the marker only: the
// secret itself never flows into what is written
func Scrub(text string) string {
	redactMu.RLock()
	defer redactMu.RUnlock()
	for _, s := range secrets {
		for {
			i := strings.Index(text, s)
			if i < 0 {
				break
			}
			text = text[:i] + redacted + text[i+len(s):]
		}
	}
	return text
}

// escapedForms returns value as JSON (with and without HTML escaping, and
// ASCII only as Python writes it), Python's repr, quoted YAML and %q write it,
// without the quotes
func escapedForms(value string) []string {
	forms := []string{unquoted(strconv.Quote(value)), utils.PyEscape(value, '\''), utils.PyEscape(value, 0)}
	for _, escapeHTML := range []bool{true, false} {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(escapeHTML)
		if err := enc.Encode(value); err == nil {
			form := unquoted(strings.TrimSuffix(buf.String(), "\n"))
			forms = append(forms, form, asciiJSON(form))
		}
	}
	// yaml.v3 escapes every character when the scalar starts with a BOM.
	// Register both spellings, independent of where the value occurs.
	for _, prefix := range []string{"x", "\ufeff"} {
		for _, style := range []yaml.Style{yaml.SingleQuotedStyle, yaml.DoubleQuotedStyle} {
			out, err := yaml.Marshal(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: style, Value: prefix + value})
			text := strings.TrimSuffix(string(out), "\n")
			if err != nil || len(text) < 2 {
				continue
			}
			written := prefix
			if prefix == "\ufeff" {
				written = `\uFEFF`
			}
			if form, ok := strings.CutPrefix(unquoted(text), written); ok && form != "" {
				forms = append(forms, form)
			}
		}
	}
	return forms
}

// asciiJSON writes DEL and non-ASCII characters of a JSON string as \uXXXX
func asciiJSON(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c < 0x7f {
			b.WriteRune(c)
			continue
		}
		for _, unit := range utf16.Encode([]rune{c}) {
			fmt.Fprintf(&b, "\\u%04x", unit)
		}
	}
	return b.String()
}

func unquoted(s string) string { return s[1 : len(s)-1] }

// scrubFields returns the fields as JSON reads them back, with secrets
// masked. Masking before encoding keeps the output valid JSON and is not
// defeated by its escaping
func scrubFields(fields map[string]interface{}) (map[string]interface{}, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	redactMu.RLock()
	nothingToMask := len(secrets) == 0
	redactMu.RUnlock()
	if nothingToMask {
		return fields, nil
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // large integers stay exact
	var out map[string]interface{}
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	scrubbed, _ := scrubValue(out, true).(map[string]interface{})
	return scrubbed, nil
}

// ScrubCopy copies maps and slices, masking strings and the numbers that are a
// registered secret. Field names and other numbers stay as they are; typed
// collections and structs inside the value come back in their JSON shape.
func ScrubCopy[T any](value T) T {
	if copy, ok := scrubValue(value, false).(T); ok {
		return copy
	}
	return value
}

func scrubValue(value interface{}, logFields bool) interface{} {
	switch v := value.(type) {
	case string:
		return Scrub(v)
	case json.Number:
		if logFields {
			if s := Scrub(v.String()); s != v.String() {
				return s
			}
		} else if isSecret(v.String()) {
			return redacted
		}
	case int, int64, uint64:
		if isSecret(fmt.Sprint(v)) {
			return redacted
		}
	case float64:
		if isSecret(strconv.FormatFloat(v, 'f', -1, 64)) {
			return redacted
		}
	case bool, nil, []byte:
		return value
	case []interface{}:
		out := slices.Clone(v)
		for i, item := range v {
			out[i] = scrubValue(item, logFields)
		}
		return out
	case []map[string]interface{}:
		out := slices.Clone(v)
		for i, item := range v {
			out[i] = ScrubCopy(item)
		}
		return out
	case []string:
		out := slices.Clone(v)
		for i, item := range v {
			out[i] = Scrub(item)
		}
		return out
	case map[string]string:
		if v != nil {
			out := make(map[string]string, len(v))
			for k, item := range v {
				out[k] = Scrub(item)
			}
			return out
		}
	case map[string]interface{}:
		if v != nil {
			out := make(map[string]interface{}, len(v))
			for k, item := range v {
				if logFields {
					k = Scrub(k)
				}
				out[k] = scrubValue(item, logFields)
			}
			return out
		}
	default:
		return scrubTyped(value, logFields)
	}
	return value
}

// scrubTyped handles the collections scrubValue has no case for
func scrubTyped(value interface{}, logFields bool) interface{} {
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.String:
		return Scrub(v.String())
	case reflect.Slice, reflect.Array:
		out := make([]interface{}, v.Len())
		for i := range out {
			out[i] = scrubValue(v.Index(i).Interface(), logFields)
		}
		return out
	case reflect.Map:
		out := make(map[string]interface{}, v.Len())
		for _, key := range v.MapKeys() {
			out[fmt.Sprint(key.Interface())] = scrubValue(v.MapIndex(key).Interface(), logFields)
		}
		return out
	case reflect.Struct, reflect.Pointer:
		data, err := json.Marshal(value)
		if err != nil {
			return Scrub(fmt.Sprintf("%+v", value))
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var out interface{}
		if err := dec.Decode(&out); err != nil {
			return redacted
		}
		return scrubValue(out, logFields)
	}
	return value
}

// isSecret reports whether text is exactly a registered value
func isSecret(text string) bool {
	redactMu.RLock()
	defer redactMu.RUnlock()
	return known[text]
}

// resetRedaction forgets every registered secret (tests)
func resetRedaction() {
	redactMu.Lock()
	defer redactMu.Unlock()
	secrets, forms, known = nil, map[string]bool{}, map[string]bool{}
}
