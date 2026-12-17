package template

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/stretchr/testify/require"
)

func TestFallbackPaths(t *testing.T) {
	e := NewEngine()
	const data = "{{ upper .name }}"
	reads := 0
	bad := expression.Deferred("bad", func() (any, error) {
		reads++
		return nil, errors.New("missing sibling")
	})
	row := map[string]any{"text": data}
	ctx := expression.WithScope(t.Context(), map[string]any{
		"name": "example.com", "idx": 0, "row": row, "rows": []any{row},
		"services": []any{data, bad}, "settings": map[string]any{"good": row, "bad": bad},
	})
	for _, code := range []string{
		"{{ .row.text }}", "{{ $.row.text }}", "{{ index .services .idx }}",
		"{{ index $ `row` `text` }}", "{{ index .settings `good` `text` }}",
		"{{ with .row }}{{ .text }}{{ end }}",
		"{{ (index .rows .idx).text }}",
		"{{ range .rows }}{{ index . `text` }}{{ end }}",
		"{{ range .rows }}{{ .text }}{{ end }}",
		"{{ range .rows }}{{ $.row.text }}{{ end }}",
		"{{ define `r` }}{{ .text }}{{ end }}{{ template `r` .row }}",
		"{{ if .idx }}{{ .settings.bad }}{{ else }}{{ .settings.good.text }}{{ end }}",
	} {
		got, err := e.Render(ctx, code, nil)
		require.NoError(t, err, code)
		require.Equal(t, data, got, code)
		require.Zero(t, reads, code)
	}
	_, err := e.Render(ctx, "{{ index .settings `bad` }}", nil)
	require.ErrorContains(t, err, "missing sibling")
	require.Equal(t, 1, reads)
}

func TestFallbackOrdinaryIndex(t *testing.T) {
	e := NewEngine()
	v := map[string]any{"items": []any{"abc"}}
	for _, code := range []string{`{{ index "abc" 0 }}`, "{{ index .items 0 0 }}"} {
		got, err := e.Render(t.Context(), code, v)
		require.NoError(t, err)
		require.Equal(t, "97", got)
	}
	for key, cause := range map[string]string{"-1": "index out of range", "2": "index out of range", `"0"`: "cannot index slice/array"} {
		_, err := e.Render(t.Context(), "{{ index .items "+key+" }}", v)
		require.ErrorContains(t, err, cause)
	}
}

func TestFallbackCachedConcurrent(t *testing.T) {
	e := NewEngine()
	const code = "{{ range .rows }}{{ $.prefix }}{{ .text }}{{ end }}"
	_, err := e.Render(t.Context(), code, map[string]any{"rows": []any{}})
	require.NoError(t, err)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			want := fmt.Sprint(i)
			ctx := expression.WithScope(t.Context(), map[string]any{
				"prefix": expression.Deferred("prefix", func() (any, error) { return want, nil }),
				"rows":   []any{map[string]any{"text": "!"}},
			})
			got, err := e.Render(ctx, code, nil)
			if err != nil || got != want+"!" {
				t.Errorf("render %s: %q, %v", want, got, err)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 32, e.GetCacheStats().Hits)
}

func TestFallbackWholeScope(t *testing.T) {
	e := NewEngine()
	const data = "{{ upper .name }}"
	ctx := expression.WithScope(t.Context(), map[string]any{
		"bad":  expression.Deferred("bad", func() (any, error) { return nil, errors.New("unavailable") }),
		"item": data,
	})
	for code, want := range map[string]string{
		"{{ len . }}":                      "2",
		"{{ len $ }}":                      "2",
		"{{ with . }}{{ .item }}{{ end }}": data,
		"{{ range . }}{{ . }}{{ end }}":    data,
		`{{ printf "%v" . }}`:              "map[item:" + data + "]",
		`{{ printf "%v" $ }}`:              "map[item:" + data + "]",
	} {
		got, err := e.Render(ctx, code, nil)
		require.NoError(t, err, code)
		require.Equal(t, want, got, code)
	}
}

func TestFallbackMethods(t *testing.T) {
	date := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	v := map[string]any{"release_date": date, "nested": map[string]any{"date": date}}
	got, err := NewEngine().Render(t.Context(), `{{ .release_date.Year }} {{ .release_date.Format "2006-01-02" }} {{ .nested.date.UTC.Year }}`, v)
	require.NoError(t, err)
	require.Equal(t, "2026 2026-12-17 2026", got)
}

func TestFallbackLengths(t *testing.T) {
	reads := 0
	bad := expression.Deferred("bad", func() (any, error) {
		reads++
		return nil, errors.New("unavailable")
	})
	nested := map[string]any{"bad": bad}
	ctx := expression.WithScope(t.Context(), map[string]any{
		"hostvars": &expression.IndexedMap{Entries: func() map[string]any { return nested }},
		"nested":   nested, "bad": bad,
	})
	got, err := NewEngine().Render(ctx, "{{ len . }} {{ len .hostvars }} {{ len .nested }}", nil)
	require.Zero(t, reads)
	require.NoError(t, err)
	require.Equal(t, "3 1 1", got)
}

func TestFallbackElse(t *testing.T) {
	e := NewEngine()
	v := map[string]any{"else": "example.com", "flag": false}
	got, err := e.Render(t.Context(), "domain={{ else }}", v)
	require.NoError(t, err)
	require.Equal(t, "domain=example.com", got)
	got, err = e.Render(t.Context(), "{{ if .flag }}yes{{ else }}no{{ end }}", v)
	require.NoError(t, err)
	require.Equal(t, "no", got)
}

func TestFallbackMissingTypedKey(t *testing.T) {
	_, err := NewEngine().Render(t.Context(), "{{ .labels.missing }}", map[string]any{"labels": map[string]string{}})
	require.ErrorIs(t, err, expression.ErrUndefined)
}

func TestFallbackMethodReceivers(t *testing.T) {
	date := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	v := map[string]any{
		"dates": []any{date},
		"nested": map[string]any{"Date": date, "bad": expression.Deferred("bad", func() (any, error) {
			return nil, errors.New("unavailable")
		})},
	}
	got, err := NewEngine().Render(t.Context(), `{{ range .dates }}{{ .Year }}{{ end }} {{ .nested.Date.Year }}`, v)
	require.NoError(t, err)
	require.Equal(t, "2026 2026", got)
}
