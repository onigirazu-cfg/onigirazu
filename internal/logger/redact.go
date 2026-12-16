package logger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

// Secrets never belong in a log line: values read from a secret backend
// and the passwords of an inventory are registered here, and every logger
// replaces them before writing. Short values are not registered: masking
// "1" or "ab" would damage unrelated text.

const redacted = "***"

var (
	redactMu sync.RWMutex
	secrets  []string
	known    = map[string]bool{} // values passed to Redact, not their escaped forms
)

// Redact registers a value to hide from every log line, also as it looks
// inside JSON or %q: messages can carry either
func Redact(value string) {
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
		if !slices.Contains(secrets, form) {
			secrets = append(secrets, form)
		}
	}
	// longest first: a secret that contains another is replaced whole
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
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
// ASCII only as Python writes it) and %q write it, without the quotes
func escapedForms(value string) []string {
	forms := []string{unquoted(strconv.Quote(value))}
	for _, escapeHTML := range []bool{true, false} {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(escapeHTML)
		if err := enc.Encode(value); err == nil {
			form := unquoted(strings.TrimSuffix(buf.String(), "\n"))
			forms = append(forms, form, asciiJSON(form))
		}
	}
	return forms
}

// asciiJSON writes the non-ASCII characters of a JSON string as \uXXXX
func asciiJSON(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c < utf8.RuneSelf {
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
	scrubbed, _ := scrubValue(out).(map[string]interface{})
	return scrubbed, nil
}

func scrubValue(value interface{}) interface{} {
	switch v := value.(type) {
	case string:
		return Scrub(v)
	case json.Number:
		if s := Scrub(v.String()); s != v.String() {
			return s
		}
		return v
	case []interface{}:
		for i := range v {
			v[i] = scrubValue(v[i])
		}
		return v
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for k, item := range v {
			out[Scrub(k)] = scrubValue(item)
		}
		return out
	default: // booleans and null
		return v
	}
}

// resetRedaction forgets every registered secret (tests)
func resetRedaction() {
	redactMu.Lock()
	defer redactMu.Unlock()
	secrets, known = nil, map[string]bool{}
}
