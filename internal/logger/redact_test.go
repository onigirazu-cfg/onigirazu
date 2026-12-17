package logger

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestRedact(t *testing.T) {
	defer resetRedaction()
	Redact("s3cr3t-value")
	Redact("s3cr3t")
	Redact("ab") // too short to mask
	assert.Equal(t, "pw=*** and *** ab", Scrub("pw=s3cr3t-value and s3cr3t ab"))

	var buf bytes.Buffer
	l := NewWithWriter(true, &buf)
	l.Debug("vars: map[ansible_password:%s]", "s3cr3t-value")
	assert.Contains(t, buf.String(), "ansible_password:***")
	assert.NotContains(t, buf.String(), "s3cr3t")
}

// Values that JSON or %q write differently from the original text
var escapedSecrets = []string{`pa"ss-1`, `pa\ss-2`, "pa&ss-3", "pa<ss>-4", "pa\nss-5", "pa ss-6", `p"a&s<s-7`}

func TestRedactJSONLog(t *testing.T) {
	for _, secret := range escapedSecrets {
		t.Run(secret, func(t *testing.T) {
			defer resetRedaction()
			Redact(secret)
			nested, err := json.Marshal(map[string]string{"password": secret})
			require.NoError(t, err)

			var buf bytes.Buffer
			l := NewEnhanced("info", FormatJSON, &buf).WithFields(map[string]interface{}{
				"plain":  secret,
				"nested": map[string]interface{}{"list": []string{"a", secret}},
				"json":   string(nested),
				"count":  3,
				"ok":     true,
			})
			l.Info("value %s, as JSON %s", secret, nested)

			var got map[string]interface{}
			require.NoError(t, json.Unmarshal(buf.Bytes(), &got), buf.String())
			assert.Equal(t, `value ***, as JSON {"password":"***"}`, got["message"])
			assert.Equal(t, map[string]interface{}{
				"plain":  "***",
				"nested": map[string]interface{}{"list": []interface{}{"a", "***"}},
				"json":   `{"password":"***"}`,
				"count":  float64(3),
				"ok":     true,
			}, got["fields"])
		})
	}
}

func TestRedactJSONLogStaysValid(t *testing.T) {
	defer resetRedaction()
	Redact("true")
	Redact("12345678")
	var buf bytes.Buffer
	NewEnhanced("info", FormatJSON, &buf).WithFields(map[string]interface{}{
		"changed": true, "pin": 12345678, "big": int64(9007199254740993),
	}).Info("done")
	assert.True(t, json.Valid(buf.Bytes()), buf.String())
	assert.Contains(t, buf.String(), `"changed":true`)
	assert.Contains(t, buf.String(), `"pin":"***"`)
	assert.Contains(t, buf.String(), `"big":9007199254740993`)
}

func TestRedactEscapedInText(t *testing.T) {
	for _, secret := range escapedSecrets {
		t.Run(secret, func(t *testing.T) {
			defer resetRedaction()
			Redact(secret)
			nested, err := json.Marshal(secret)
			require.NoError(t, err)
			var buf bytes.Buffer
			l := NewEnhanced("info", FormatText, &buf)
			l.SetColors(false)
			l.Info("json %s go %q", nested, secret)
			assert.Contains(t, buf.String(), `json "***" go "***"`)
		})
	}
}

func TestRedactWrittenEntries(t *testing.T) {
	defer resetRedaction()
	Redact(`pa"ss&1`)
	for _, format := range []LogFormat{FormatText, FormatJSON} {
		var buf bytes.Buffer
		l := NewEnhanced("info", format, &buf)
		l.writeEntry(LogEntry{Level: "INFO", Message: `m pa"ss&1`, Fields: map[string]interface{}{"f": `pa"ss&1`}})
		assert.Contains(t, buf.String(), "m ***")
		assert.NotContains(t, buf.String(), "pa")
	}
}

func TestRedactFormOfAnotherSecret(t *testing.T) {
	defer resetRedaction()
	Redact("pass\nword")
	Redact(`pass\nword`) // the first one as %q writes it, yet a secret of its own
	assert.Equal(t, `"***"`, Scrub(strconv.Quote(`pass\nword`)))
}

func TestRedactASCIIJSON(t *testing.T) {
	defer resetRedaction()
	Redact("pä\"ss-😀")
	assert.Equal(t, `{"p": "***"}`, Scrub(`{"p": "p\u00e4\"ss-\ud83d\ude00"}`))
}

type failingMarshaler struct{}

func (failingMarshaler) MarshalJSON() ([]byte, error) { return nil, errors.New("bad token-A") }

func TestRedactMarshalError(t *testing.T) {
	defer resetRedaction()
	Redact("token-A")
	var buf bytes.Buffer
	NewEnhanced("info", FormatJSON, &buf).WithField("f", failingMarshaler{}).Info("m token-A")
	var got map[string]interface{}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got), buf.String())
	assert.Equal(t, "m ***", got["message"])
	assert.Contains(t, got["fields"].(map[string]interface{})["fields_error"], "bad ***")
}

func TestScrubCopyKeepsInputAndExactNumbers(t *testing.T) {
	defer resetRedaction()
	const secret = "9007199254740993"
	Redact(secret)
	const big = int64(9007199254740995) // not exact as a float64
	input := map[string]interface{}{
		secret: []interface{}{map[string]interface{}{"text": secret, "int": big, "json": json.Number("9007199254740995")}, []string{secret}},
	}
	out := ScrubCopy(input)
	require.Equal(t, map[string]interface{}{
		secret: []interface{}{map[string]interface{}{"text": "***", "int": big, "json": json.Number("9007199254740995")}, []string{"***"}},
	}, out)
	scrubbed, ok := out[secret].([]interface{})
	require.True(t, ok)
	text, ok := scrubbed[1].([]string)
	require.True(t, ok)
	text[0] = "changed"
	require.Equal(t, map[string]interface{}{
		secret: []interface{}{map[string]interface{}{"text": secret, "int": big, "json": json.Number("9007199254740995")}, []string{secret}},
	}, input)
}

func TestScrubCopyMasksNumbersAndTypedValues(t *testing.T) {
	resetRedaction()
	defer resetRedaction()
	type row struct{ Msg string }
	Redact("12345678")
	Redact("typed-fixture")
	got := ScrubCopy(map[string]interface{}{
		"int": 12345678, "float": float64(12345678), "number": json.Number("12345678"), "other": 123456789, "nil": nil,
		"rows":  []row{{"typed-fixture"}},
		"any":   map[interface{}]interface{}{"k": "typed-fixture"},
		"lists": map[string][]string{"k": {"typed-fixture"}},
	})
	assert.Equal(t, map[string]interface{}{
		"int": "***", "float": "***", "number": "***", "other": 123456789, "nil": nil,
		"rows":  []interface{}{map[string]interface{}{"Msg": "***"}},
		"any":   map[string]interface{}{"k": "***"},
		"lists": map[string]interface{}{"k": []string{"***"}},
	}, got)
}

func TestRedactValueEndingInNewline(t *testing.T) {
	resetRedaction()
	defer resetRedaction()
	Redact("newline-fixture\n")
	assert.Equal(t, "got ***", Scrub("got newline-fixture"))
}

func TestRedactLinesOfMultilineValue(t *testing.T) {
	resetRedaction()
	defer resetRedaction()
	Redact("a-long-enough-line-one\r\nshort\na-long-enough-line-two\n")
	assert.Equal(t, "*** | short | ***", Scrub("a-long-enough-line-one | short | a-long-enough-line-two"))
}

func TestRedactKeepsPEMHeaders(t *testing.T) {
	resetRedaction()
	defer resetRedaction()
	Redact("-----BEGIN CERTIFICATE-----\nfixture-body-of-the-file\n-----END CERTIFICATE-----\n")
	assert.Equal(t, "-----BEGIN CERTIFICATE-----\nanother-body\n", Scrub("-----BEGIN CERTIFICATE-----\nanother-body\n"))
	assert.Equal(t, "key ***", Scrub("key fixture-body-of-the-file"))
}

func TestRedactPythonForms(t *testing.T) {
	defer resetRedaction()
	for _, tc := range []struct{ value, rendered string }{
		{`m"int\leaf`, `m"int\\leaf`},
		{"a'b\x01", `a\'b\x01`}, {"a'b\x01", `a'b\x01`}, {"pear\x7f", `pear\u007f`},
		{"a'b: c", "a''b: c"}, {"pear\x7f", `pear\x7F`},
	} {
		resetRedaction()
		Redact(tc.value)
		require.Equal(t, "***", Scrub(tc.rendered))
	}
}

func TestRedactYAMLBOM(t *testing.T) {
	defer resetRedaction()
	for _, tc := range []struct{ prefix, secret, want string }{
		{"", "\ufeffplum1", "\"(***)\"\n"},
		{"\ufeff", "plum1", `"\uFEFF\x28***\x29"` + "\n"},
	} {
		resetRedaction()
		Redact(tc.secret)
		out, err := yaml.Marshal(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: tc.prefix + "(" + tc.secret + ")"})
		require.NoError(t, err)
		assert.Equal(t, tc.want, Scrub(string(out)))
	}
}
