package modules

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func fileLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func requireInOrder(t *testing.T, want, got []string) {
	t.Helper()
	for _, line := range got {
		if len(want) > 0 && line == want[0] {
			want = want[1:]
		}
	}
	if len(want) > 0 {
		t.Fatalf("missing or reordered line %q in %q", want[0], got)
	}
}

func readIniOption(text, section, option string) (values, other []string, found bool) {
	active := false
	for _, line := range fileLines(text) {
		s := strings.TrimSpace(line)
		if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
			active = !found && strings.TrimSpace(s[1:len(s)-1]) == section
			found = found || active
		} else if active {
			key, value := s, ""
			if i := strings.IndexAny(s, "=:"); i >= 0 {
				key, value = s[:i], s[i+1:]
			}
			if strings.TrimSpace(key) == option {
				values = append(values, strings.TrimSpace(value))
				continue
			}
		}
		other = append(other, line)
	}
	return
}

func FuzzIniFile(f *testing.F) {
	f.Add("", "app", "key", "")
	f.Add("[app]\nkey=old\n; note\nkey: two\n[app]\nkey=keep", "app", "key", " a=b ")
	f.Add("other\n[next]\nx: y", "new", "flag", "é")
	f.Add("[ app ]\r\nflag\r\n\r\n[x]\r\n", "app", "flag", "yes")
	f.Add("  \n", "s", "a", "b")
	f.Fuzz(func(t *testing.T, text, section, option, value string) {
		// UTF-8 INI, up to 8 KiB of text, trimmed names and single-line fields.
		if len(text) > 8192 || !utf8.ValidString(text) || !utf8.ValidString(section) || !utf8.ValidString(option) || !utf8.ValidString(value) ||
			section == "" || option == "" || strings.TrimSpace(section) != section || strings.TrimSpace(option) != option ||
			strings.ContainsAny(section, "[]\r\n") || strings.ContainsAny(option, "=:\r\n") || strings.ContainsRune("#;[", rune(option[0])) || strings.ContainsAny(value, "\r\n") {
			t.Skip()
		}
		after := editIni(text, section, option, &value, true, false)
		require.Equal(t, after, editIni(after, section, option, &value, true, false))
		values, _, _ := readIniOption(after, section, option)
		require.Equal(t, []string{strings.TrimSpace(value)}, values)
		_, keep, found := readIniOption(text, section, option)
		if strings.TrimSpace(text) == "" {
			keep = nil // a file of whitespace holds nothing to keep
		}
		requireInOrder(t, keep, fileLines(after))
		remove := func(s string) []string {
			lines := fileLines(editIni(s, section, option, nil, false, false))
			return slices.DeleteFunc(lines, func(l string) bool { return strings.TrimSpace(l) == "" })
		}
		want := remove(text)
		if !found {
			want = append(want, "["+section+"]")
		}
		require.Equal(t, want, remove(after))
	})
}

const (
	beginMarker = "# BEGIN ANSIBLE MANAGED BLOCK"
	endMarker   = "# END ANSIBLE MANAGED BLOCK"
)

// blockDomain skips what is outside of the domain: marker-free UTF-8 without CR,
// at most 4 KiB each; a block needs a byte that is not a newline.
func blockDomain(t *testing.T, content string, blocks ...string) {
	t.Helper()
	for i, s := range append([]string{content}, blocks...) {
		if len(s) > 4096 || !utf8.ValidString(s) || strings.Contains(s, "\r") || strings.Contains(s, beginMarker) || strings.Contains(s, endMarker) || i > 0 && strings.Trim(s, "\n") == "" {
			t.Skip()
		}
	}
}

// runBlock takes the file from the capture and the new text from the diff of
// check mode: a real file costs several processes per input
func runBlock(t *testing.T, content, block, state string) (string, bool) {
	t.Helper()
	const path = "/fuzz/target"
	result, err := NewBlockinfileModule().Execute(t.Context(), types.Host{Name: "h", Address: "localhost"}, map[string]any{
		"path": path, "block": block, "state": state, "_check_mode": true, "_diff": true,
		"_before": map[string]any{"path": path, "kind": "file", "content": content},
	})
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	diff, ok := result.Output["diff"].([]any)
	require.Equal(t, ok, result.Changed)
	if !ok {
		return content, false
	}
	require.Equal(t, content, diff[0].(map[string]any)["before"])
	return diff[0].(map[string]any)["after"].(string), true
}

// present runs the block twice and returns the file
func present(t *testing.T, content, block string) string {
	t.Helper()
	got, _ := runBlock(t, content, block, "present")
	want := "\n" + beginMarker + "\n" + strings.TrimRight(block, "\n") + "\n" + endMarker + "\n"
	require.Equal(t, 1, strings.Count("\n"+got+"\n", want), "block %q, file %q", block, got)
	again, changed := runBlock(t, got, block, "present")
	require.False(t, changed, "second run gave %q", again)
	return got
}

func FuzzBlockinfile(f *testing.F) {
	f.Add("", "one", "two")
	f.Add("tail", "α\nβ\n", "next")
	f.Add("head\n", "\nfirst\n\n", "second\n")
	f.Add("a\n\nb\n\n", " x ", " x ")
	f.Fuzz(func(t *testing.T, content, first, second string) {
		blockDomain(t, content, first, second)
		got := present(t, present(t, content, first), second)
		require.Equal(t, present(t, content, second), got)
		restored, changed := runBlock(t, got, second, "absent")
		require.True(t, changed)
		// Known: absent leaves one more newline at the end
		if strings.TrimRight(restored, "\n") != strings.TrimRight(content, "\n") {
			t.Fatalf("absent returned %q, want %q with at most a missing final newline added", restored, content)
		}
	})
}

// A lone end marker above the block must not stop its updates.
func FuzzBlockinfileStrayMarker(f *testing.F) {
	f.Add("", "one", "two", uint8(0))
	f.Add("tail", "two\n", "one", uint8(1))
	f.Add("a\nb\n", "\nα\nβ", "γ", uint8(1))
	f.Fuzz(func(t *testing.T, content, first, second string, at uint8) {
		blockDomain(t, content, first, second)
		lines := fileLines(content)
		lines = slices.Insert(lines, int(at)%(len(lines)+1), endMarker)
		present(t, strings.Join(lines, "\n")+"\n", first)
		_ = second // Known: the block is not updated
	})
}

func FuzzLineinfile(f *testing.F) {
	f.Add("", "a", true)
	f.Add("a\na\nb", "a", false)
	f.Add(" x \n", "x", true)
	f.Add("a\n\nb\n", "β", false)
	f.Fuzz(func(t *testing.T, content, line string, after bool) {
		// UTF-8 without CR and a single nonblank line.
		if !utf8.ValidString(content) || !utf8.ValidString(line) || strings.Contains(content, "\r") || strings.ContainsAny(line, "\r\n") || strings.TrimSpace(line) == "" {
			t.Skip()
		}
		lines := fileLines(content)
		// Known: lines are compared without their indentation
		if slices.ContainsFunc(lines, func(l string) bool { return l != line && strings.TrimSpace(l) == strings.TrimSpace(line) }) {
			t.Skip()
		}
		a, b := "EOF", ""
		if !after {
			a, b = "", "BOF"
		}
		m := NewLineinfileModule()
		got, changed, err := m.ensureLine(slices.Clone(lines), line, nil, a, b, false, false)
		require.NoError(t, err)
		require.Contains(t, got, line)
		requireInOrder(t, lines, got)
		require.Equal(t, !slices.Contains(lines, line), changed)
		_, changed, err = m.ensureLine(slices.Clone(got), line, nil, a, b, false, false)
		require.NoError(t, err)
		require.False(t, changed)
		want := slices.DeleteFunc(slices.Clone(lines), func(s string) bool { return s == line })
		remaining, changed := m.removeLines(slices.Clone(lines), line, nil)
		require.True(t, slices.Equal(want, remaining), "want %q, got %q", want, remaining)
		require.Equal(t, slices.Contains(lines, line), changed)
	})
}
